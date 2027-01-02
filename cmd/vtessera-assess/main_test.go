package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/assess"
)

func TestParseUSDMicroRoundsUpAndRefusesInvalidAmounts(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"0", 0},
		{"0.000001", 1},
		{"0.0000001", 1},
		{"10", 10_000_000},
		{"10.5", 10_500_000},
	} {
		got, err := parseUSDMicro(tc.in)
		if err != nil || got != tc.want {
			t.Fatalf("parseUSDMicro(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "-1", "1.", ".5", "abc", "10000000000000000"} {
		if got, err := parseUSDMicro(bad); err == nil {
			t.Fatalf("accepted invalid USD amount %q as %d", bad, got)
		}
	}
	if got := formatUSD(1_500_000); got != "1.500000 USD" {
		t.Fatalf("formatUSD = %q", got)
	}
}

func TestKeygenGenerateDryRunAndVerify(t *testing.T) {
	root := t.TempDir()
	keyPath := filepath.Join(root, "key.json")
	if err := run([]string{"keygen", "--key", keyPath}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"keygen", "--key", keyPath}); err == nil {
		t.Fatal("keygen overwrote an existing key")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("key mode = %o, want 0600", info.Mode().Perm())
	}
	key, evaluatorID, err := assess.LoadKey(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	seedPath := filepath.Join(root, "seed.txt")
	if err := os.WriteFile(seedPath, []byte(strings.Repeat("01", 32)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	publicDir := filepath.Join(root, "public")
	privateDir := filepath.Join(root, "private")
	if err := run([]string{"generate", "--suite", "invoice-json", "--cases", "4", "--public", "1",
		"--seed-file", seedPath, "--out", publicDir, "--private-out", privateDir}); err != nil {
		t.Fatal(err)
	}
	manifest, publicCases, err := assess.LoadPublicSuite(publicDir)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.CaseCount != 4 || len(publicCases) != 1 {
		t.Fatalf("manifest = %+v, public cases = %d", manifest, len(publicCases))
	}
	bundle, err := assess.LoadPrivateBundle(privateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Cases) != 3 {
		t.Fatalf("private cases = %d", len(bundle.Cases))
	}

	subjectsFile := filepath.Join(root, "subjects.json")
	subjects := assess.SubjectsFile{Subjects: []assess.Subject{{
		ModelID:  "example/model",
		Provider: "provider",
		Params:   map[string]json.RawMessage{"max_output_tokens": json.RawMessage("256")},
		Price:    assess.SubjectPrice{InputMicroUSDPerMillion: price(1_000_000), OutputMicroUSDPerMillion: price(2_000_000)},
	}}}
	b, err := json.Marshal(subjects)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subjectsFile, b, 0600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(root, "records")
	base := []string{"run", "--suite", publicDir, "--private-suite", privateDir, "--subjects", subjectsFile,
		"--key", keyPath, "--max-usd", "1", "--max-usd-per-model", "1", "--out", outDir, "--run-id", "run-dry-1"}

	if err := run(append([]string(nil), base...)); err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatalf("dry run created output files or directory: %v", err)
	}

	// A failing client in a real Runner produces a signed record the CLI can verify.
	allCases := append(append([]assess.Case(nil), publicCases...), bundle.Cases...)
	r := &assess.Runner{
		Suite:           mustSuite(manifest.SuiteID),
		Cases:           allCases,
		Client:          failingClient{},
		Key:             key,
		RunID:           "run-dry-1",
		SuiteCommitment: manifest.SuiteCommitment,
		HarnessCommit:   "deadbeef",
		StartedAt:       time.Now().UTC(),
		OutDir:          outDir,
	}
	records, err := r.Run(context.Background(), subjects.Subjects)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("got %d records", len(records))
	}
	recordPath := filepath.Join(outDir, "run-dry-1-"+subjects.Subjects[0].SubjectKey()+".json")
	if err := run([]string{"verify", "--record", recordPath, "--evaluator-key", evaluatorID}); err != nil {
		t.Fatalf("verify failed on a signed record: %v", err)
	}
	_, otherID, err := assess.LoadKey(otherKeyPath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"verify", "--record", recordPath, "--evaluator-key", otherID}); err == nil {
		t.Fatal("verify accepted an untrusted evaluator key")
	}
}

func otherKeyPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "other.json")
	if _, err := assess.GenerateKey(path, time.Now()); err != nil {
		t.Fatal(err)
	}
	return path
}

type failingClient struct{}

func (failingClient) Complete(ctx context.Context, s assess.Subject, prompt string) (assess.Completion, error) {
	return assess.Completion{}, errUnavailable
}

var errUnavailable = errors.New("unavailable")

func price(v int64) *int64 { return &v }

func TestCostCeilingsMissingPriceMissingKeyAndDirtyTreeRefuseToStart(t *testing.T) {
	root := t.TempDir()
	keyPath := filepath.Join(root, "key.json")
	if _, err := assess.GenerateKey(keyPath, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"generate", "--suite", "invoice-json", "--cases", "2", "--public", "1",
		"--out", filepath.Join(root, "public"), "--private-out", filepath.Join(root, "private")}); err != nil {
		t.Fatal(err)
	}
	subjectsFile := filepath.Join(root, "subjects.json")
	b, err := json.Marshal(assess.SubjectsFile{Subjects: []assess.Subject{{
		ModelID:  "example/model",
		Provider: "provider",
		Params:   map[string]json.RawMessage{"max_output_tokens": json.RawMessage("256")},
		Price:    assess.SubjectPrice{InputMicroUSDPerMillion: price(1_000_000), OutputMicroUSDPerMillion: price(2_000_000)},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(subjectsFile, b, 0600); err != nil {
		t.Fatal(err)
	}
	base := []string{"run", "--suite", filepath.Join(root, "public"), "--private-suite", filepath.Join(root, "private"),
		"--subjects", subjectsFile, "--key", keyPath, "--max-usd", "1", "--max-usd-per-model", "1", "--out", filepath.Join(root, "records")}

	// Missing key is refused before anything else.
	missingKey := append([]string(nil), base...)
	for i := range missingKey {
		if missingKey[i] == keyPath {
			missingKey[i] = filepath.Join(root, "missing.json")
		}
	}
	if err := run(missingKey); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("expected a missing-key error, got %v", err)
	}

	// Per-model and batch ceilings are separate refusals.
	if err := run(append(append([]string(nil), base...), "--max-usd-per-model", "0.000001")); err == nil || !strings.Contains(err.Error(), "--max-usd-per-model") {
		t.Fatalf("expected a per-model ceiling refusal, got %v", err)
	}
	if err := run(append(append([]string(nil), base...), "--max-usd", "0.000001", "--max-usd-per-model", "1")); err == nil || !strings.Contains(err.Error(), "--max-usd") {
		t.Fatalf("expected a batch ceiling refusal, got %v", err)
	}

	// A missing declared price is refused.
	noPrice := filepath.Join(root, "noprice.json")
	b, err = json.Marshal(assess.SubjectsFile{Subjects: []assess.Subject{{
		ModelID:  "example/model",
		Provider: "provider",
		Params:   map[string]json.RawMessage{"max_output_tokens": json.RawMessage("256")},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(noPrice, b, 0600); err != nil {
		t.Fatal(err)
	}
	withNoPrice := append([]string(nil), base...)
	for i := range withNoPrice {
		if withNoPrice[i] == subjectsFile {
			withNoPrice[i] = noPrice
		}
	}
	if err := run(withNoPrice); err == nil || !strings.Contains(err.Error(), "prices are required") {
		t.Fatalf("expected a missing-price refusal, got %v", err)
	}

	// --live refuses to start without HF_TOKEN, and refuses a dirty Git tree.
	t.Setenv("HF_TOKEN", "")
	if err := run(append(append([]string(nil), base...), "--live")); err == nil {
		t.Fatal("--live succeeded without HF_TOKEN")
	}
	dirty, err := gitDirty()
	if err != nil {
		t.Fatal(err)
	}
	if dirty {
		t.Setenv("HF_TOKEN", "test-token")
		if err := run(append(append([]string(nil), base...), "--live")); err == nil || !strings.Contains(err.Error(), "dirty Git tree") {
			t.Fatalf("expected a dirty-tree refusal, got %v", err)
		}
	}

}
