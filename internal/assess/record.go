package assess

import (
	"fmt"
	"math"
	"time"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

// RatingRuleVersion is the version of the build-time rating rule.
const RatingRuleVersion = "1"

// PublishedCase is the only case data that appears in a published record.
//
// Public cases carry their prompt and raw answer as escaped text. Private cases
// carry only the case ID and outcome: no failed fields, prompt or answer. The
// signed casesDigest is computed over exactly this slice, so an outside reader
// can recompute it without access to the private suite.
type PublishedCase struct {
	CaseID       string   `json:"caseId"`
	Outcome      string   `json:"outcome"`
	FailedFields []string `json:"failedFields,omitempty"`
	Prompt       string   `json:"prompt,omitempty"`
	RawOutput    string   `json:"rawOutput,omitempty"`
}

// Record is the published file for one subject's run. Rating is deliberately
// absent: it is a build-time rule over the signed counts, not a claim signed by
// the evaluator.
type Record struct {
	Assessment        attest.Assessment `json:"assessment"`
	Signature         attest.Signature  `json:"signature"`
	RatingRuleVersion string            `json:"ratingRuleVersion"`
	Accuracy          *float64          `json:"accuracy,omitempty"`
	WilsonLow         *float64          `json:"wilsonLow,omitempty"`
	WilsonHigh        *float64          `json:"wilsonHigh,omitempty"`
	Cases             []PublishedCase   `json:"cases"`
}

// Rating applies the published build-time rule to signed counts.
//
// "Not rated" takes priority: fewer than 200 attempted cases, an incomplete run,
// or a result older than 90 days. The remaining bands use the *unrounded* lower
// bound of the 95% Wilson interval, so rounding cannot turn a 74.9988% lower
// bound into 75%.
func Rating(a attest.Assessment, signedAt, now time.Time) string {
	attempted := a.Passed + a.Failed + a.Errored
	if attempted < 200 || a.Status != "complete" || now.Sub(signedAt) > 90*24*time.Hour {
		return "Not rated"
	}
	low, _ := WilsonInterval(a.Passed, a.Failed)
	switch {
	case low >= 0.90:
		return "Strong"
	case low >= 0.75:
		return "Fair"
	default:
		return "Not shown reliable"
	}
}

// VerifyRecord checks the signature and every derived claim in a record against
// an explicitly trusted evaluator key. A key found only inside the record is
// never trusted.
func VerifyRecord(rec Record, evaluatorKeyID string) error {
	if err := attest.VerifyAssessmentAttestedBy(rec.Assessment, rec.Signature, evaluatorKeyID); err != nil {
		return err
	}
	if rec.RatingRuleVersion != RatingRuleVersion {
		return fmt.Errorf("unsupported rating rule version %q", rec.RatingRuleVersion)
	}
	a := rec.Assessment
	if len(rec.Cases) != a.Passed+a.Failed+a.Errored {
		return fmt.Errorf("case list has %d entries, signed counts total %d", len(rec.Cases), a.Passed+a.Failed+a.Errored)
	}
	if CasesDigest(rec.Cases) != a.CasesDigest {
		return fmt.Errorf("casesDigest does not match the published case list")
	}
	var passed, failed, errored int
	for _, c := range rec.Cases {
		switch c.Outcome {
		case "pass":
			passed++
			if len(c.FailedFields) > 0 {
				return fmt.Errorf("passing case %s lists failed fields", c.CaseID)
			}
		case "fail":
			failed++
		case "error":
			errored++
			if len(c.FailedFields) > 0 {
				return fmt.Errorf("error case %s lists failed fields", c.CaseID)
			}
		default:
			return fmt.Errorf("case %s has unknown outcome %q", c.CaseID, c.Outcome)
		}
	}
	if passed != a.Passed || failed != a.Failed || errored != a.Errored {
		return fmt.Errorf("published outcomes do not match signed counts")
	}
	wantStatus := "complete"
	if IsIncomplete(errored, len(rec.Cases)) {
		wantStatus = "incomplete"
	}
	if a.Status != wantStatus {
		return fmt.Errorf("signed status %q does not match error rate, want %q", a.Status, wantStatus)
	}
	if wantStatus == "incomplete" {
		if rec.Accuracy != nil || rec.WilsonLow != nil || rec.WilsonHigh != nil {
			return fmt.Errorf("incomplete record must not publish an accuracy figure")
		}
		return nil
	}
	acc := Accuracy(passed, failed)
	low, high := WilsonInterval(passed, failed)
	if rec.Accuracy == nil || rec.WilsonLow == nil || rec.WilsonHigh == nil {
		return fmt.Errorf("complete record must publish accuracy and interval")
	}
	if math.Abs(*rec.Accuracy-acc) > 1e-12 || math.Abs(*rec.WilsonLow-low) > 1e-12 || math.Abs(*rec.WilsonHigh-high) > 1e-12 {
		return fmt.Errorf("published accuracy or interval does not match signed counts")
	}
	return nil
}
