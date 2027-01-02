package attest_test

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

func assessmentFor(key *attest.SigningKey) attest.Assessment {
	return attest.Assessment{
		RunID:           "run-1",
		EvaluatorID:     key.PublicKeyBase58(),
		SuiteID:         "invoice-json",
		SuiteVersion:    "1",
		SuiteCommitment: "aaaa",
		SubjectKind:     "model",
		SubjectID:       "example/model",
		Provider:        "provider",
		ModelReported:   "example/model",
		ParamsDigest:    "bbbb",
		HarnessCommit:   "deadbeef",
		StartedAt:       "2026-12-23T11:59:00Z",
		FinishedAt:      "2026-12-23T12:00:00Z",
		Status:          "complete",
		Passed:          45,
		Failed:          5,
		Errored:         0,
		MedianLatencyMs: 840,
		CostMicroUSD:    "123456",
		CasesDigest:     "cccc",
	}
}

func TestPublishedAssessmentVectorReproducesItsSignature(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "docs", "test-vectors", "assessment.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		PrivateKeySeedHex string            `json:"privateKeySeedHex"`
		EvaluatorID       string            `json:"evaluatorId"`
		SignedAt          string            `json:"signedAt"`
		Assessment        attest.Assessment `json:"assessment"`
		CanonicalMessage  string            `json:"canonicalMessage"`
		MessageSha256     string            `json:"messageSha256"`
		Signature         string            `json:"signature"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	seed, err := hex.DecodeString(v.PrivateKeySeedHex)
	if err != nil {
		t.Fatal(err)
	}
	key, err := attest.NewSigningKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	if key.PublicKeyBase58() != v.EvaluatorID {
		t.Fatal("evaluatorId does not match the vector's key")
	}
	at, err := time.Parse(time.RFC3339Nano, v.SignedAt)
	if err != nil {
		t.Fatal(err)
	}
	msg := attest.AssessmentBytes(v.Assessment, at)
	if string(msg) != v.CanonicalMessage {
		t.Fatalf("canonical bytes differ:\n%s\nwant:\n%s", msg, v.CanonicalMessage)
	}
	if attest.Digest(msg) != v.MessageSha256 {
		t.Fatal("messageSha256 does not match the canonical bytes")
	}
	sig, err := key.SignAssessment(v.Assessment, at)
	if err != nil {
		t.Fatal(err)
	}
	if sig.Value != v.Signature {
		t.Fatal("signature does not match the vector")
	}
	if err := attest.VerifyAssessment(v.Assessment, sig); err != nil {
		t.Fatalf("the vector does not verify: %v", err)
	}
	if err := attest.VerifyAssessmentAttestedBy(v.Assessment, sig, v.EvaluatorID); err != nil {
		t.Fatalf("the vector does not verify against its trusted key: %v", err)
	}
}

func TestChangingAnySignedAssessmentFieldBreaksVerification(t *testing.T) {
	key := newKey(t)
	a := assessmentFor(key)
	sig, err := key.SignAssessment(a, signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := attest.VerifyAssessment(a, sig); err != nil {
		t.Fatalf("a freshly signed assessment does not verify: %v", err)
	}

	for _, alter := range []struct {
		name   string
		mutate func(*attest.Assessment)
	}{
		{"runId", func(x *attest.Assessment) { x.RunID = "run-2" }},
		{"evaluatorId", func(x *attest.Assessment) { x.EvaluatorID = "someone-else" }},
		{"suiteId", func(x *attest.Assessment) { x.SuiteID = "other-suite" }},
		{"suiteVersion", func(x *attest.Assessment) { x.SuiteVersion = "2" }},
		{"suiteCommitment", func(x *attest.Assessment) { x.SuiteCommitment = "dddd" }},
		{"subjectKind", func(x *attest.Assessment) { x.SubjectKind = "agent" }},
		{"subjectId", func(x *attest.Assessment) { x.SubjectID = "other/model" }},
		{"provider", func(x *attest.Assessment) { x.Provider = "other" }},
		{"modelReported", func(x *attest.Assessment) { x.ModelReported = "other/model" }},
		{"paramsDigest", func(x *attest.Assessment) { x.ParamsDigest = "eeee" }},
		{"harnessCommit", func(x *attest.Assessment) { x.HarnessCommit = "changed" }},
		{"startedAt", func(x *attest.Assessment) { x.StartedAt = "2026-12-23T11:58:00Z" }},
		{"finishedAt", func(x *attest.Assessment) { x.FinishedAt = "2026-12-23T12:01:00Z" }},
		{"status", func(x *attest.Assessment) { x.Status = "incomplete" }},
		{"passed", func(x *attest.Assessment) { x.Passed = 44 }},
		{"failed", func(x *attest.Assessment) { x.Failed = 6 }},
		{"errored", func(x *attest.Assessment) { x.Errored = 1 }},
		{"medianLatencyMs", func(x *attest.Assessment) { x.MedianLatencyMs = 841 }},
		{"costMicroUsd", func(x *attest.Assessment) { x.CostMicroUSD = "123457" }},
		{"casesDigest", func(x *attest.Assessment) { x.CasesDigest = "ffff" }},
	} {
		tampered := a
		alter.mutate(&tampered)
		if err := attest.VerifyAssessment(tampered, sig); err == nil {
			t.Errorf("a signature survived changing %s", alter.name)
		}
	}
}

func TestAnAssessmentSignedByAnotherEvaluatorIsRefused(t *testing.T) {
	victim := newKey(t)
	attacker := newKey(t)
	a := assessmentFor(victim)
	sig, err := attacker.Sign(attest.AssessmentBytes(a, signedAt), signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := attest.VerifyAssessment(a, sig); err == nil {
		t.Fatal("another evaluator's signature was accepted")
	}
	if err := attest.VerifyAssessmentAttestedBy(a, sig, victim.PublicKeyBase58()); err == nil {
		t.Fatal("another evaluator's signature was accepted as trusted")
	}
}

func TestAnAssessmentCannotClaimAnotherEvaluator(t *testing.T) {
	key := newKey(t)
	a := assessmentFor(newKey(t))
	if _, err := key.SignAssessment(a, signedAt); err == nil {
		t.Fatal("an evaluator signed an assessment claiming another evaluator")
	}
}

func TestSignAssessmentRefusesAmbiguousStatements(t *testing.T) {
	key := newKey(t)
	for _, alter := range []struct {
		name   string
		mutate func(*attest.Assessment)
	}{
		{"unknown status", func(a *attest.Assessment) { a.Status = "partial" }},
		{"negative passed", func(a *attest.Assessment) { a.Passed = -1 }},
		{"negative failed", func(a *attest.Assessment) { a.Failed = -1 }},
		{"negative errored", func(a *attest.Assessment) { a.Errored = -1 }},
		{"negative latency", func(a *attest.Assessment) { a.MedianLatencyMs = -1 }},
		{"float cost", func(a *attest.Assessment) { a.CostMicroUSD = "1.5" }},
		{"bad startedAt", func(a *attest.Assessment) { a.StartedAt = "yesterday" }},
		{"bad finishedAt", func(a *attest.Assessment) { a.FinishedAt = "tomorrow" }},
	} {
		a := assessmentFor(key)
		alter.mutate(&a)
		if _, err := key.SignAssessment(a, signedAt); err == nil {
			t.Errorf("signed an assessment with %s", alter.name)
		}
	}
	a := assessmentFor(key)
	a.CostMicroUSD = "unknown"
	if _, err := key.SignAssessment(a, signedAt); err != nil {
		t.Fatalf("unknown cost should be valid: %v", err)
	}
}

func TestASignatureOfAnotherKindCannotVerifyAsAnAssessment(t *testing.T) {
	key := newKey(t)
	a := assessmentFor(key)
	cardSig, err := key.SignCard(cardFor(key), signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := attest.VerifyAssessment(a, cardSig); err == nil {
		t.Fatal("a card signature verified as an assessment")
	}
	assessmentSig, err := key.SignAssessment(a, signedAt)
	if err != nil {
		t.Fatal(err)
	}
	if err := attest.VerifyCard(cardFor(key), assessmentSig); err == nil {
		t.Fatal("an assessment signature verified as a card")
	}
}
