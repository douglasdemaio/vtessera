package assess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

type trivialSuite struct{}

func (trivialSuite) ID() string      { return "trivial-v1" }
func (trivialSuite) Version() string { return "1" }
func (trivialSuite) Generate(seed []byte, publicCount, privateCount int) ([]Case, error) {
	if len(seed) < 16 {
		return nil, fmt.Errorf("seed must be at least 16 bytes")
	}
	cases := make([]Case, 0, publicCount+privateCount)
	for _, group := range []struct {
		name  string
		count int
		pub   bool
	}{{"public", publicCount, true}, {"private", privateCount, false}} {
		for i := 0; i < group.count; i++ {
			answer := fmt.Sprintf("answer-%s-%03d", group.name, i+1)
			cases = append(cases, Case{
				ID:       "trivial-v1:" + group.name + ":" + fmt.Sprintf("%03d", i+1),
				Public:   group.pub,
				Prompt:   "SECRET_PROMPT_" + answer,
				Expected: json.RawMessage(`{"answer":"` + answer + `"}`),
			})
		}
	}
	return cases, nil
}
func (trivialSuite) Grade(expected json.RawMessage, answer string) (Grade, error) {
	return gradeJSON(expected, answer, nil)
}

type fakeClient struct {
	mu       sync.Mutex
	calls    map[string]int
	response func(subjectKey, prompt string) (Completion, error)
}

func (f *fakeClient) Complete(ctx context.Context, s Subject, prompt string) (Completion, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[prompt]++
	f.mu.Unlock()
	return f.response(s.SubjectKey(), prompt)
}

func fakeSubject(name string) Subject {
	return Subject{
		ModelID:  "model/" + name,
		Provider: "provider",
		Params:   map[string]json.RawMessage{"max_output_tokens": json.RawMessage("256")},
		Price:    SubjectPrice{InputMicroUSDPerMillion: price(1_000_000), OutputMicroUSDPerMillion: price(2_000_000)},
	}
}

func answerForPrompt(prompt string) string {
	want := strings.TrimPrefix(prompt, "SECRET_PROMPT_")
	return `{"answer":"` + want + `"}`
}

func testRunner(t *testing.T, suite Suite, cases []Case, key *attest.SigningKey, client CompletionClient) *Runner {
	t.Helper()
	root := t.TempDir()
	return &Runner{
		Suite:           suite,
		Cases:           cases,
		Client:          client,
		Key:             key,
		RunID:           "run-test-1",
		SuiteCommitment: strings.Repeat("a", 64),
		HarnessCommit:   "deadbeef",
		StartedAt:       time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC),
		OutDir:          filepath.Join(root, "out"),
		ProgressDir:     filepath.Join(root, "progress"),
		Concurrency:     3,
		Now:             func() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) },
	}
}

func TestRunnerSignsRecordsUsingASecondSuiteWithoutChangingRunner(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	client := &fakeClient{response: func(_, prompt string) (Completion, error) {
		return Completion{
			RawOutput:        answerForPrompt(prompt),
			ModelReported:    "reported/model",
			PromptTokens:     3,
			CompletionTokens: 10,
			HasUsage:         true,
			LatencyMs:        100,
		}, nil
	}}
	r := testRunner(t, suite, cases, key, client)
	subjects := []Subject{fakeSubject("a"), fakeSubject("b")}
	records, err := r.Run(context.Background(), subjects)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("got %d records", len(records))
	}
	for i, rec := range records {
		if err := VerifyRecord(rec, key.PublicKeyBase58()); err != nil {
			t.Fatalf("record %d does not verify: %v", i, err)
		}
		a := rec.Assessment
		if a.SubjectID != subjects[i].ModelID || a.RunID != r.RunID || a.SuiteID != suite.ID() || a.SuiteCommitment != r.SuiteCommitment || a.HarnessCommit != r.HarnessCommit {
			t.Fatalf("record %d has unexpected identity: %+v", i, a)
		}
		if a.Status != "complete" || a.Passed != 5 || a.Failed != 0 || a.Errored != 0 || a.CostMicroUSD != "115" {
			t.Fatalf("record %d has unexpected counts/cost: %+v", i, a)
		}
		if a.CasesDigest != CasesDigest(rec.Cases) {
			t.Fatalf("record %d casesDigest mismatch", i)
		}
		if rec.Accuracy == nil || *rec.Accuracy != 1 || rec.WilsonLow == nil || rec.WilsonHigh == nil {
			t.Fatalf("record %d missing accuracy or interval", i)
		}
		var pubCount, privCount int
		for _, c := range rec.Cases {
			if strings.HasPrefix(c.CaseID, "trivial-v1:public:") {
				pubCount++
				if !strings.Contains(c.Prompt, "SECRET_PROMPT_") || c.RawOutput == "" {
					t.Fatalf("public case %s missing prompt or raw output", c.CaseID)
				}
			} else {
				privCount++
				if c.Prompt != "" || c.RawOutput != "" || len(c.FailedFields) != 0 {
					t.Fatalf("private case %s published hidden data: %+v", c.CaseID, c)
				}
			}
		}
		if pubCount != 2 || privCount != 3 {
			t.Fatalf("public/private published = %d/%d", pubCount, privCount)
		}
		path := filepath.Join(r.OutDir, r.RunID+"-"+subjects[i].SubjectKey()+".json")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "PRIVATE-TOKEN") {
			t.Fatal("token leaked into a published record")
		}
	}
}

func TestPrivateCaseTextAndTokenNeverAppearInPublishedRecords(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	secret := "TOP_SECRET_PRIVATE_CASE_TEXT"
	for i := range cases {
		if !cases[i].Public {
			cases[i].Prompt += " " + secret
		}
	}
	key := testKey(t)
	client := &fakeClient{response: func(_, prompt string) (Completion, error) {
		return Completion{RawOutput: answerForPrompt(prompt), HasUsage: false, LatencyMs: 5}, nil
	}}
	r := testRunner(t, suite, cases, key, client)
	records, err := r.Run(context.Background(), []Subject{fakeSubject("secret")})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("got %d records", len(records))
	}
	rec := records[0]
	if err := VerifyRecord(rec, key.PublicKeyBase58()); err != nil {
		t.Fatal(err)
	}
	if rec.Assessment.CostMicroUSD != "unknown" {
		t.Fatalf("cost = %s, want unknown", rec.Assessment.CostMicroUSD)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) {
		t.Fatal("private case text appeared in a published record")
	}
}

func TestApiErrorsAreGradedAsErrorsNotFailuresAndCanHideAccuracy(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	client := &fakeClient{response: func(_, prompt string) (Completion, error) {
		if prompt == "SECRET_PROMPT_answer-public-001" {
			return Completion{}, errors.New("timeout")
		}
		return Completion{RawOutput: answerForPrompt(prompt), LatencyMs: 42}, nil
	}}
	r := testRunner(t, suite, cases, key, client)
	records, err := r.Run(context.Background(), []Subject{fakeSubject("errors")})
	if err != nil {
		t.Fatal(err)
	}
	rec := records[0]
	if err := VerifyRecord(rec, key.PublicKeyBase58()); err != nil {
		t.Fatal(err)
	}
	if rec.Assessment.Status != "complete" || rec.Assessment.Errored != 1 || rec.Assessment.Passed != 10 {
		t.Fatalf("unexpected assessment: %+v", rec.Assessment)
	}
	if rec.Accuracy == nil || *rec.Accuracy != 1 {
		t.Fatal("accuracy should ignore errors")
	}

	// More than 10% errors makes the run incomplete and removes the accuracy figure.
	cases2, err := suite.Generate(seed32(), 1, 9)
	if err != nil {
		t.Fatal(err)
	}
	r2 := testRunner(t, suite, cases2, key, &fakeClient{response: func(_, prompt string) (Completion, error) {
		return Completion{}, errors.New("429 after retry")
	}})
	records, err = r2.Run(context.Background(), []Subject{fakeSubject("down")})
	if err != nil {
		t.Fatal(err)
	}
	rec = records[0]
	if err := VerifyRecord(rec, key.PublicKeyBase58()); err != nil {
		t.Fatal(err)
	}
	if rec.Assessment.Status != "incomplete" || rec.Assessment.Errored != 10 {
		t.Fatalf("unexpected incomplete assessment: %+v", rec.Assessment)
	}
	if rec.Accuracy != nil || rec.WilsonLow != nil || rec.WilsonHigh != nil {
		t.Fatal("incomplete run published an accuracy figure")
	}
}

func TestChangingAnyPublishedCaseOutcomeBreaksVerification(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	client := &fakeClient{response: func(_, prompt string) (Completion, error) {
		return Completion{RawOutput: answerForPrompt(prompt)}, nil
	}}
	r := testRunner(t, suite, cases, key, client)
	records, err := r.Run(context.Background(), []Subject{fakeSubject("verify")})
	if err != nil {
		t.Fatal(err)
	}
	rec := records[0]
	for _, mutate := range []struct {
		name string
		f    func(*Record)
	}{
		{"outcome", func(x *Record) { x.Cases[0].Outcome = "fail" }},
		{"failed field", func(x *Record) { x.Cases[0].FailedFields = []string{"$.answer"} }},
		{"case id", func(x *Record) { x.Cases[0].CaseID = "other" }},
		{"accuracy", func(x *Record) { v := 0.5; x.Accuracy = &v }},
		{"signature", func(x *Record) { x.Signature.Value = "AAAA" }},
		{"rating rule", func(x *Record) { x.RatingRuleVersion = "2" }},
	} {
		tampered := rec
		tampered.Cases = append([]PublishedCase(nil), rec.Cases...)
		mutate.f(&tampered)
		if err := VerifyRecord(tampered, key.PublicKeyBase58()); err == nil {
			t.Errorf("verification survived changing %s", mutate.name)
		}
	}
	if err := VerifyRecord(rec, testKey(t).PublicKeyBase58()); err == nil {
		t.Fatal("verification accepted an untrusted evaluator key")
	}
}

func TestInterruptedBatchResumesWithoutRepeatingFinishedCases(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	client := &fakeClient{response: func(_, prompt string) (Completion, error) {
		return Completion{RawOutput: answerForPrompt(prompt), HasUsage: true, PromptTokens: 3, CompletionTokens: 5, LatencyMs: 12}, nil
	}}
	r := testRunner(t, suite, cases, key, client)

	// Simulate an interruption: only the first case has a saved progress file.
	first := caseProgress{
		PublishedCase: PublishedCase{
			CaseID:    cases[0].ID,
			Outcome:   "pass",
			Prompt:    cases[0].Prompt,
			RawOutput: answerForPrompt(cases[0].Prompt),
		},
		LatencyMs:    12,
		CostMicroUSD: "10",
	}
	b, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(r.progressPath(fakeSubject("resume").SubjectKey(), cases[0].ID), b, 0600); err != nil {
		t.Fatal(err)
	}
	records, err := r.Run(context.Background(), []Subject{fakeSubject("resume")})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("got %d records", len(records))
	}
	if err := VerifyRecord(records[0], key.PublicKeyBase58()); err != nil {
		t.Fatal(err)
	}
	if _, called := client.calls[cases[0].Prompt]; called {
		t.Fatal("resume repeated a finished case")
	}
	if client.calls[cases[1].Prompt] != 1 || client.calls[cases[2].Prompt] != 1 {
		t.Fatalf("unfinished case call counts: %v", client.calls)
	}
}

func TestOneFailingSubjectDoesNotStopTheOthers(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	client := &fakeClient{response: func(subjectKey, prompt string) (Completion, error) {
		if subjectKey == fakeSubject("broken").SubjectKey() {
			return Completion{}, errors.New("upstream refused")
		}
		return Completion{RawOutput: answerForPrompt(prompt)}, nil
	}}
	r := testRunner(t, suite, cases, key, client)
	records, err := r.Run(context.Background(), []Subject{fakeSubject("broken"), fakeSubject("good")})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("got %d records", len(records))
	}
	if records[0].Assessment.Status != "incomplete" || records[0].Assessment.Errored != 2 {
		t.Fatalf("broken subject assessment = %+v", records[0].Assessment)
	}
	if records[1].Assessment.Status != "complete" || records[1].Assessment.Passed != 2 {
		t.Fatalf("good subject assessment = %+v", records[1].Assessment)
	}
	for _, rec := range records {
		if err := VerifyRecord(rec, key.PublicKeyBase58()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHFClientDoOnceHandlesRetryableAndMalformedResponses(t *testing.T) {
	var status int
	var body string
	var redirects int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/redirect":
			redirects++
			http.Redirect(w, req, "/ok", http.StatusFound)
		default:
			if got := req.Header.Get("Authorization"); got != "Bearer SECRET_HF_TOKEN" {
				t.Errorf("missing authorization header")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()

	c := &HFClient{
		APIURL:           srv.URL + "/chat/completions",
		Token:            "SECRET_HF_TOKEN",
		HTTPClient:       &http.Client{Timeout: 5 * time.Second},
		MaxResponseBytes: 1024,
	}
	status, body = http.StatusOK, `{"model":"model/a:provider","choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":4}}`
	got, retryable, err := c.doOnce(context.Background(), []byte(`{}`), 256)
	if err != nil || retryable || got.RawOutput != "hi" || !got.HasUsage || got.PromptTokens != 3 || got.CompletionTokens != 4 {
		t.Fatalf("success case: %+v retryable=%v err=%v", got, retryable, err)
	}
	status, body = http.StatusTooManyRequests, `{"error":"rate limited"}`
	_, retryable, err = c.doOnce(context.Background(), []byte(`{}`), 256)
	if err == nil || !retryable {
		t.Fatalf("429 should be retryable: retryable=%v err=%v", retryable, err)
	}
	status, body = http.StatusInternalServerError, `oops`
	_, retryable, err = c.doOnce(context.Background(), []byte(`{}`), 256)
	if err == nil || !retryable {
		t.Fatalf("5xx should be retryable: retryable=%v err=%v", retryable, err)
	}
	status, body = http.StatusBadRequest, `{"error":"bad request"}`
	_, retryable, err = c.doOnce(context.Background(), []byte(`{}`), 256)
	if err == nil || retryable {
		t.Fatalf("400 should not be retryable: retryable=%v err=%v", retryable, err)
	}
	status, body = http.StatusOK, `{"choices":[]}`
	_, retryable, err = c.doOnce(context.Background(), []byte(`{}`), 256)
	if err == nil || retryable {
		t.Fatalf("no choices should not be retryable: retryable=%v err=%v", retryable, err)
	}
	status, body = http.StatusOK, strings.Repeat("x", 2048)
	_, retryable, err = c.doOnce(context.Background(), []byte(`{}`), 256)
	if err == nil || retryable || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("oversized response: retryable=%v err=%v", retryable, err)
	}

	c.APIURL = srv.URL + "/redirect"
	c.HTTPClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	_, _, _ = c.doOnce(context.Background(), []byte(`{}`), 256)
	if redirects != 1 {
		t.Fatalf("expected the redirect not to be followed, got %d follow-ups", redirects)
	}
}

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

type clientAdapter struct{ client *HFClient }

func (a clientAdapter) Complete(ctx context.Context, s Subject, prompt string) (Completion, error) {
	return a.client.Complete(ctx, s, prompt)
}

const secretToken = "SECRET_HF_TOKEN_NEVER_LOG"

func TestHFClientFailuresBecomeRunnerErrorsWithoutLeakingToken(t *testing.T) {
	suite := trivialSuite{}
	cases, err := suite.Generate(seed32(), 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	key := testKey(t)
	var status atomic.Int32
	var body atomic.Value
	var attempts atomic.Int32
	body.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		attempts.Add(1)
		if got := req.Header.Get("Authorization"); got != "Bearer "+secretToken {
			t.Errorf("unexpected authorization header %q", got)
		}
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(body.Load().(string)))
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := &HFClient{
		APIURL:           DefaultAPIURL,
		Token:            secretToken,
		HTTPClient:       &http.Client{Timeout: 5 * time.Second, Transport: rewriteTransport{target: target, base: http.DefaultTransport}},
		MaxResponseBytes: 1024,
		RetryDelay:       time.Millisecond,
	}

	runWith := func(name string) Record {
		t.Helper()
		r := testRunner(t, suite, cases, key, clientAdapter{client: c})
		records, err := r.Run(context.Background(), []Subject{fakeSubject(name)})
		if err != nil {
			if strings.Contains(err.Error(), secretToken) {
				t.Fatal("token leaked into an error message")
			}
			t.Fatalf("%s: run failed: %v", name, err)
		}
		if err := VerifyRecord(records[0], key.PublicKeyBase58()); err != nil {
			t.Fatalf("%s: record did not verify: %v", name, err)
		}
		b, err := json.Marshal(records[0])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), secretToken) {
			t.Fatalf("%s: token leaked into a published record", name)
		}
		return records[0]
	}

	status.Store(http.StatusTooManyRequests)
	body.Store(`{"error":"rate limited"}`)
	attempts.Store(0)
	if rec := runWith("rate-limited"); rec.Assessment.Errored != 2 || rec.Assessment.Status != "incomplete" {
		t.Fatalf("429 not graded as error: %+v", rec.Assessment)
	}
	if attempts.Load() != 4 {
		t.Fatalf("expected one retry per case, got %d attempts", attempts.Load())
	}

	status.Store(http.StatusServiceUnavailable)
	body.Store(`unavailable`)
	if rec := runWith("unavailable"); rec.Assessment.Errored != 2 || rec.Assessment.Status != "incomplete" {
		t.Fatalf("5xx not graded as error: %+v", rec.Assessment)
	}

	status.Store(http.StatusOK)
	body.Store(strings.Repeat("x", 2048))
	if rec := runWith("oversized"); rec.Assessment.Errored != 2 || rec.Assessment.Status != "incomplete" {
		t.Fatalf("oversized response not graded as error: %+v", rec.Assessment)
	}

	// A single retryable 429 followed by a valid answer still passes.
	var failFirst atomic.Bool
	failFirst.Store(true)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if failFirst.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
		var payload struct {
			Messages []map[string]string `json:"messages"`
		}
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		content, err := json.Marshal(answerForPrompt(payload.Messages[0]["content"]))
		if err != nil {
			t.Errorf("marshal answer: %v", err)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"model":"model/a:provider","choices":[{"message":{"content":%s}}]}`, content)
	})
	if rec := runWith("retry-then-success"); rec.Assessment.Passed != 2 || rec.Assessment.Errored != 0 {
		t.Fatalf("retry did not recover: %+v", rec.Assessment)
	}
}
