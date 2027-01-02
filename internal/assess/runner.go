package assess

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

// CompletionClient is the only external dependency of the runner. A fake API in
// tests implements the same interface.
type CompletionClient interface {
	Complete(ctx context.Context, s Subject, prompt string) (Completion, error)
}

// Runner executes a committed suite across a set of subjects and signs one
// record per subject. It is deliberately unaware of any task family's prompts
// or grading rules.
type Runner struct {
	Suite           Suite
	Cases           []Case // public and private, in committed order
	Client          CompletionClient
	Key             *attest.SigningKey
	RunID           string
	SuiteCommitment string
	HarnessCommit   string
	StartedAt       time.Time
	OutDir          string
	ProgressDir     string
	Concurrency     int
	Now             func() time.Time
}

type caseProgress struct {
	PublishedCase
	LatencyMs     int64  `json:"latencyMs"`
	CostMicroUSD  string `json:"costMicroUsd"`
	ReportedModel string `json:"reportedModel,omitempty"`
}

// Run executes all subjects, returning the published record for each subject in
// subjects order. One subject failing does not prevent the others from running.
func (r *Runner) Run(ctx context.Context, subjects []Subject) ([]Record, error) {
	if r.Suite == nil || r.Client == nil || r.Key == nil {
		return nil, fmt.Errorf("runner needs a suite, client and signing key")
	}
	if r.RunID == "" || r.SuiteCommitment == "" {
		return nil, fmt.Errorf("run ID and suite commitment are required")
	}
	if len(r.Cases) == 0 {
		return nil, fmt.Errorf("suite has no cases")
	}
	now := r.Now
	if now == nil {
		now = time.Now
	}
	conc := r.Concurrency
	if conc <= 0 {
		conc = 2
	}
	sem := make(chan struct{}, conc)

	results := make([][]caseProgress, len(subjects))
	var wg sync.WaitGroup
	for si, s := range subjects {
		if err := s.Validate(); err != nil {
			return nil, err
		}
		results[si] = make([]caseProgress, len(r.Cases))
		for ci, c := range r.Cases {
			wg.Add(1)
			go func(si, ci int, s Subject, c Case) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					results[si][ci] = caseProgress{
						PublishedCase: PublishedCase{CaseID: c.ID, Outcome: "error"},
						CostMicroUSD:  "unknown",
					}
					return
				}
				results[si][ci] = r.runCase(ctx, s, c)
			}(si, ci, s, c)
		}
	}
	wg.Wait()

	records := make([]Record, 0, len(subjects))
	for si, s := range subjects {
		rec, err := r.buildRecord(s, results[si], now())
		if err != nil {
			return nil, fmt.Errorf("subject %s: %w", s.PinnedModel(), err)
		}
		path := filepath.Join(r.OutDir, r.RunID+"-"+s.SubjectKey()+".json")
		b, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(path, append(b, '\n'), 0644); err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

func (r *Runner) progressPath(subjectKey, caseID string) string {
	return filepath.Join(r.ProgressDir, r.RunID, subjectKey, safeFilename(caseID)+".json")
}

func safeFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func (r *Runner) runCase(ctx context.Context, s Subject, c Case) caseProgress {
	path := r.progressPath(s.SubjectKey(), c.ID)
	if b, err := os.ReadFile(path); err == nil {
		var p caseProgress
		if json.Unmarshal(b, &p) == nil && p.CaseID == c.ID && validOutcome(p.Outcome) && p.CostMicroUSD != "" {
			return p
		}
	}

	published := PublishedCase{CaseID: c.ID}
	cost := "unknown"
	completion, err := r.Client.Complete(ctx, s, c.Prompt)
	if err != nil {
		published.Outcome = "error"
	} else {
		grade, gerr := r.Suite.Grade(c.Expected, completion.RawOutput)
		if gerr != nil || grade.Outcome == "error" {
			published.Outcome = "error"
		} else {
			published.Outcome = grade.Outcome
			if grade.Outcome == "fail" && c.Public {
				published.FailedFields = sortedFieldPaths(sortedUnique(grade.FailedFields))
			}
		}
		if c.Public {
			published.Prompt = c.Prompt
			published.RawOutput = completion.RawOutput
		}
		if completion.HasUsage {
			in := completion.PromptTokens
			out := completion.CompletionTokens
			if in < 0 {
				in = 0
			}
			if out < 0 {
				out = 0
			}
			cost = strconv.FormatInt(callCostMicroUSD(s, c.Prompt, in, out), 10)
		}
	}
	p := caseProgress{
		PublishedCase: published,
		LatencyMs:     completion.LatencyMs,
		CostMicroUSD:  cost,
		ReportedModel: completion.ModelReported,
	}
	if r.ProgressDir != "" {
		if b, err := json.MarshalIndent(p, "", "  "); err == nil {
			_ = writeFileAtomic(path, append(b, '\n'), 0600)
		}
	}
	return p
}

func validOutcome(s string) bool {
	return s == "pass" || s == "fail" || s == "error"
}

func (r *Runner) buildRecord(s Subject, progresses []caseProgress, finishedAt time.Time) (Record, error) {
	paramsDigest, err := s.ParamsDigest()
	if err != nil {
		return Record{}, err
	}
	published := make([]PublishedCase, 0, len(progresses))
	var passed, failed, errored int
	var costKnown = true
	var costTotal int64
	var latencies []int64
	modelVotes := make(map[string]int)
	for i, c := range r.Cases {
		p := progresses[i]
		if p.CaseID != c.ID || !validOutcome(p.Outcome) {
			return Record{}, fmt.Errorf("progress missing or invalid for case %s", c.ID)
		}
		switch p.Outcome {
		case "pass":
			passed++
			latencies = append(latencies, p.LatencyMs)
		case "fail":
			failed++
			latencies = append(latencies, p.LatencyMs)
		case "error":
			errored++
		}
		if p.ReportedModel != "" {
			modelVotes[p.ReportedModel]++
		}
		if p.CostMicroUSD == "unknown" {
			costKnown = false
		} else if costKnown {
			v, err := strconv.ParseInt(p.CostMicroUSD, 10, 64)
			if err != nil {
				return Record{}, fmt.Errorf("case %s has invalid cost", c.ID)
			}
			if v > int64(^uint64(0)>>1)-costTotal {
				costKnown = false
			} else {
				costTotal += v
			}
		}
		published = append(published, p.PublishedCase)
	}

	status := "complete"
	if IsIncomplete(errored, len(published)) {
		status = "incomplete"
	}
	costStr := "unknown"
	if costKnown {
		costStr = strconv.FormatInt(costTotal, 10)
	}
	a := attest.Assessment{
		RunID:           r.RunID,
		EvaluatorID:     r.Key.PublicKeyBase58(),
		SuiteID:         r.Suite.ID(),
		SuiteVersion:    r.Suite.Version(),
		SuiteCommitment: r.SuiteCommitment,
		SubjectKind:     "model",
		SubjectID:       s.ModelID,
		Provider:        s.Provider,
		ModelReported:   mostCommonReported(modelVotes),
		ParamsDigest:    paramsDigest,
		HarnessCommit:   r.HarnessCommit,
		StartedAt:       r.StartedAt.UTC().Format(time.RFC3339Nano),
		FinishedAt:      finishedAt.UTC().Format(time.RFC3339Nano),
		Status:          status,
		Passed:          passed,
		Failed:          failed,
		Errored:         errored,
		MedianLatencyMs: MedianLatency(latencies),
		CostMicroUSD:    costStr,
		CasesDigest:     CasesDigest(published),
	}
	sig, err := r.Key.SignAssessment(a, finishedAt)
	if err != nil {
		return Record{}, err
	}
	rec := Record{
		Assessment:        a,
		Signature:         sig,
		RatingRuleVersion: RatingRuleVersion,
		Cases:             published,
	}
	if status == "complete" {
		acc := Accuracy(passed, failed)
		low, high := WilsonInterval(passed, failed)
		rec.Accuracy = &acc
		rec.WilsonLow = &low
		rec.WilsonHigh = &high
	}
	return rec, nil
}

// mostCommonReported picks the model name the API returned most often, with a
// lexicographic tie-break so the signed bytes are deterministic.
func mostCommonReported(votes map[string]int) string {
	keys := make([]string, 0, len(votes))
	for k := range votes {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if votes[keys[i]] != votes[keys[j]] {
			return votes[keys[i]] > votes[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) == 0 {
		return ""
	}
	return keys[0]
}
