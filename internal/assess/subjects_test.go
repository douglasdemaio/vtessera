package assess

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/douglasdemaio/vtessera/internal/attest"
)

func price(v int64) *int64 { return &v }

func testSubject() Subject {
	return Subject{
		ModelID:  "example/model",
		Provider: "provider",
		Params:   map[string]json.RawMessage{"max_output_tokens": json.RawMessage("2048")},
		Price:    SubjectPrice{InputMicroUSDPerMillion: price(1_000_000), OutputMicroUSDPerMillion: price(4_000_000)},
	}
}

func TestWilsonIntervalMatchesPublishedVectors(t *testing.T) {
	low, high := WilsonInterval(45, 5)
	if math.Abs(low-0.786) > 0.001 || math.Abs(high-0.957) > 0.001 {
		t.Fatalf("45/50 interval = %.4f..%.4f, want 0.786..0.957", low, high)
	}
	low, high = WilsonInterval(50, 0)
	if math.Abs(low-0.929) > 0.001 || math.Abs(high-1.0) > 0.001 {
		t.Fatalf("50/50 interval = %.4f..%.4f, want 0.929..1.000", low, high)
	}
	if got := Accuracy(45, 5); math.Abs(got-0.9) > 1e-12 {
		t.Fatalf("accuracy = %v", got)
	}
	if Accuracy(0, 0) != 0 {
		t.Fatal("empty accuracy should be 0")
	}
	low, high = WilsonInterval(0, 0)
	if low != 0 || high != 1 {
		t.Fatalf("empty interval = %v..%v", low, high)
	}
}

func TestIncompleteRunsHideAccuracy(t *testing.T) {
	if !IsIncomplete(11, 100) || IsIncomplete(10, 100) || !IsIncomplete(1, 9) || IsIncomplete(1, 10) || IsIncomplete(0, 0) {
		t.Fatal("incomplete threshold is wrong")
	}
	if MedianLatency([]int64{0, 10, 30, 20}) != 20 || MedianLatency([]int64{10, 30}) != 20 || MedianLatency(nil) != 0 {
		t.Fatal("median latency is wrong")
	}
}

func TestRatingUsesUnroundedLowerBoundAndAge(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	a := attest.Assessment{Status: "complete", Passed: 190, Failed: 10}
	if got := Rating(a, now, now); got != "Strong" {
		t.Fatalf("190/200 rated %q, want Strong", got)
	}
	a.Passed, a.Failed = 164, 36
	if got := Rating(a, now, now); got != "Fair" {
		t.Fatalf("164/200 rated %q, want Fair", got)
	}
	a.Passed, a.Failed = 150, 50
	if got := Rating(a, now, now); got != "Not shown reliable" {
		t.Fatalf("150/200 rated %q, want Not shown reliable", got)
	}
	a.Passed, a.Failed = 100, 100
	if got := Rating(a, now, now); got != "Not shown reliable" {
		t.Fatalf("100/200 rated %q, want Not shown reliable", got)
	}
	a.Passed, a.Failed = 199, 1
	if got := Rating(a, now, now.Add(91*24*time.Hour)); got != "Not rated" {
		t.Fatalf("91-day-old result rated %q, want Not rated", got)
	}
	a.Passed, a.Failed = 50, 0
	if got := Rating(a, now, now); got != "Not rated" {
		t.Fatalf("50-case result rated %q, want Not rated", got)
	}
	a.Passed, a.Failed = 200, 0
	a.Status = "incomplete"
	if got := Rating(a, now, now); got != "Not rated" {
		t.Fatalf("incomplete result rated %q, want Not rated", got)
	}
}

func TestSubjectValidationAndWorstCaseCost(t *testing.T) {
	s := testSubject()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.PinnedModel() != "example/model:provider" {
		t.Fatalf("pinned model = %s", s.PinnedModel())
	}
	if got := EstimatedInputTokens("123456"); got != 2 {
		t.Fatalf("estimated input tokens = %d", got)
	}
	if got := callCostMicroUSD(s, "123", 3, 1000); got != 4_003 {
		t.Fatalf("call cost = %d, want 4003", got)
	}
	cases, err := mustSuiteInvoice(t).Generate(seed32(), 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	cost, err := WorstCaseCostMicroUSD(s, cases)
	if err != nil || cost <= 0 {
		t.Fatalf("worst case cost = %d, err=%v", cost, err)
	}
	// The retry doubles each case's worst case.
	var want int64
	for _, c := range cases {
		want += 2 * callCostMicroUSD(s, c.Prompt, EstimatedInputTokens(c.Prompt), 2048)
	}
	if cost != want {
		t.Fatalf("worst case = %d, want %d", cost, want)
	}

	for _, alter := range []struct {
		name   string
		mutate func(*Subject)
	}{
		{"missing provider", func(s *Subject) { s.Provider = "" }},
		{"provider suffix in modelId", func(s *Subject) { s.ModelID = "example/model:provider" }},
		{"missing input price", func(s *Subject) { s.Price.InputMicroUSDPerMillion = nil }},
		{"missing output price", func(s *Subject) { s.Price.OutputMicroUSDPerMillion = nil }},
		{"negative price", func(s *Subject) { s.Price.OutputMicroUSDPerMillion = price(-1) }},
		{"missing max_output_tokens", func(s *Subject) { delete(s.Params, "max_output_tokens") }},
		{"zero max_output_tokens", func(s *Subject) { s.Params["max_output_tokens"] = json.RawMessage("0") }},
		{"huge max_output_tokens", func(s *Subject) { s.Params["max_output_tokens"] = json.RawMessage("99999") }},
		{"override model", func(s *Subject) { s.Params["model"] = json.RawMessage(`"x"`) }},
	} {
		bad := testSubject()
		bad.Params = map[string]json.RawMessage{"max_output_tokens": json.RawMessage("2048")}
		alter.mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("accepted a subject with %s", alter.name)
		}
	}
}

func TestSuiteCommitmentAndCasesDigestAreCanonical(t *testing.T) {
	s := mustSuiteInvoice(t)
	cases, err := s.Generate(seed32(), 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	salt := make([]byte, 32)
	ordered := append([]Case(nil), cases...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	c1, err := SuiteCommitment(s.ID(), s.Version(), ordered, salt)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := SuiteCommitment(s.ID(), s.Version(), ordered, salt)
	if err != nil || c1 != c2 {
		t.Fatalf("commitment not deterministic: %s vs %s err=%v", c1, c2, err)
	}
	if _, err := SuiteCommitment(s.ID(), s.Version(), cases, salt[:31]); err == nil {
		t.Fatal("accepted a short salt")
	}
	pub := []Case{ordered[0], ordered[1]}
	priv := []Case{ordered[2], ordered[3]}
	digest, err := PublicDigest(s.ID(), s.Version(), pub)
	if err != nil {
		t.Fatal(err)
	}
	m := SuiteManifest{SuiteID: s.ID(), SuiteVersion: s.Version(), CaseCount: 4, PublicCount: 2, PrivateCount: 2, SuiteCommitment: c1, PublicDigest: digest}
	if err := VerifySuiteCommitment(m, pub, priv, salt); err != nil {
		t.Fatalf("commitment did not verify: %v", err)
	}
	bad := append([]Case(nil), priv...)
	bad[0].Prompt += " "
	if err := VerifySuiteCommitment(m, pub, bad, salt); err == nil {
		t.Fatal("commitment verified with altered private case")
	}

	p := []PublishedCase{{CaseID: "a", Outcome: "pass"}, {CaseID: "b", Outcome: "fail", FailedFields: []string{"$.tax", "$.total"}}}
	d1 := CasesDigest(p)
	p2 := []PublishedCase{{CaseID: "a", Outcome: "pass"}, {CaseID: "b", Outcome: "fail", FailedFields: []string{"$.total", "$.tax", "$.tax"}}}
	if CasesDigest(p2) != d1 {
		t.Fatal("casesDigest depends on failed field order or duplication")
	}
	p2[1].Outcome = "error"
	if CasesDigest(p2) == d1 {
		t.Fatal("casesDigest ignored an outcome change")
	}
}

func TestParseCatalogKeepsOnlyLivePinnedTextChatModels(t *testing.T) {
	body := []byte(`{"data":[
		{"id":"model/a","architecture":{"input_modalities":["text"],"output_modalities":["text"]},
		 "providers":[{"provider":"p1","status":"live","context_length":4096,"pricing":{"input":"0.000001","output":"0.000002"}},
		              {"provider":"p2","status":"staging","pricing":{"input":"0","output":"0"}}]},
		{"id":"model/image","architecture":{"input_modalities":["text"],"output_modalities":["image"]},
		 "providers":[{"provider":"p1","status":"live","pricing":{"input":"0","output":"0"}}]},
		{"id":"model/badprice","architecture":{"input_modalities":["text"],"output_modalities":["text"]},
		 "providers":[{"provider":"p1","status":"live","pricing":{"input":"-1","output":"0"}}]}
	]}`)
	cat, err := ParseCatalog(body, "https://router.huggingface.co/v1/models", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Subjects) != 1 {
		t.Fatalf("got %d subjects", len(cat.Subjects))
	}
	s := cat.Subjects[0]
	if s.ModelID != "model/a" || s.Provider != "p1" || *s.Price.InputMicroUSDPerMillion != 1 || *s.Price.OutputMicroUSDPerMillion != 2 {
		t.Fatalf("unexpected subject: %+v", s)
	}
	if s.Context != 4096 || string(s.Params["max_output_tokens"]) != "2048" {
		t.Fatalf("unexpected subject params: %+v", s)
	}
}

func TestParseMicroUSDRoundsUpAndRefusesNegativeOrHugePrices(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"0", 0},
		{"0.000001", 1},
		{"0.0000001", 1},
		{"1.5", 1_500_000},
	} {
		got, err := parseMicroUSD(json.RawMessage(`"` + tc.in + `"`))
		if err != nil || got == nil || *got != tc.want {
			t.Fatalf("parseMicroUSD(%q) = %v, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	if got, err := parseMicroUSD(json.RawMessage(`""`)); got != nil || err != nil {
		t.Fatalf("empty price should mean missing, got %v %v", got, err)
	}
	for _, bad := range []string{"-1", "abc", "1.", ".5", "10000000000000000"} {
		if got, err := parseMicroUSD(json.RawMessage(`"` + bad + `"`)); err == nil {
			t.Fatalf("accepted bad price %q as %v", bad, got)
		}
	}
}

func TestPublicAndPrivateSuiteFilesPreserveTheSplit(t *testing.T) {
	s := mustSuiteInvoice(t)
	cases, err := s.Generate(seed32(), 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	hex32 := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	salt, err := decodeHex32(hex32)
	if err != nil {
		t.Fatal(err)
	}
	ordered := append([]Case(nil), cases...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	commitment, err := SuiteCommitment(s.ID(), s.Version(), ordered, salt)
	if err != nil {
		t.Fatal(err)
	}
	var pub, priv []Case
	for _, c := range ordered {
		if c.Public {
			pub = append(pub, c)
		} else {
			priv = append(priv, c)
		}
	}
	pubDigest, err := PublicDigest(s.ID(), s.Version(), pub)
	if err != nil {
		t.Fatal(err)
	}
	m := SuiteManifest{SuiteID: s.ID(), SuiteVersion: s.Version(), CaseCount: 5, PublicCount: 2, PrivateCount: 3, SuiteCommitment: commitment, PublicDigest: pubDigest}
	root := t.TempDir()
	publicDir := filepath.Join(root, "public")
	privateDir := filepath.Join(root, "private")
	if err := SavePublicSuite(publicDir, m, pub); err != nil {
		t.Fatal(err)
	}
	bundle := PrivateBundle{SuiteID: s.ID(), SuiteVersion: s.Version(), SeedHex: "01", SaltHex: hex32, Cases: priv}
	if err := SavePrivateBundle(privateDir, bundle); err == nil {
		t.Fatal("saved a private bundle with a bad seed")
	}
	bundle.SeedHex = hex32
	if err := SavePrivateBundle(privateDir, bundle); err != nil {
		t.Fatal(err)
	}
	gotM, gotPub, err := LoadPublicSuite(publicDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotM.PublicDigest != m.PublicDigest || len(gotPub) != 2 {
		t.Fatalf("loaded public suite mismatch: %+v", gotM)
	}
	gotBundle, err := LoadPrivateBundle(privateDir)
	if err != nil {
		t.Fatal(err)
	}
	gotSalt, err := decodeHex32(gotBundle.SaltHex)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySuiteCommitment(gotM, gotPub, gotBundle.Cases, gotSalt); err != nil {
		t.Fatalf("saved suites do not match commitment: %v", err)
	}
	// A public case must not be written into the private bundle.
	badBundle := bundle
	badBundle.Cases = []Case{pub[0]}
	if err := SavePrivateBundle(filepath.Join(root, "bad"), badBundle); err == nil {
		t.Fatal("saved a public case into a private bundle")
	}
	// A private case must not be written into the public suite.
	if err := SavePublicSuite(filepath.Join(root, "badpub"), m, priv); err == nil {
		t.Fatal("saved a private case into a public suite")
	}
}

func TestGenerateKeyAndLoadKeyRefuseLoosePermissionsAndExistingFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "key.json")
	id, err := GenerateKey(path, time.Now())
	if err != nil || id == "" {
		t.Fatalf("GenerateKey: %q %v", id, err)
	}
	if _, err := GenerateKey(path, time.Now()); err == nil {
		t.Fatal("GenerateKey overwrote an existing key")
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadKey(path); err == nil {
		t.Fatal("LoadKey accepted a world-readable key")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	key, gotID, err := LoadKey(path)
	if err != nil || gotID != id || key.PublicKeyBase58() != id {
		t.Fatalf("LoadKey: %s %s %v", gotID, id, err)
	}
}

func TestKeyAndPrivateBundleStayOutsideGitTrees(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateKey(filepath.Join(root, "key.json"), time.Now()); err == nil {
		t.Fatal("generated a key inside a git tree")
	}
	if err := SavePrivateBundle(filepath.Join(root, "priv"), PrivateBundle{}); err == nil {
		t.Fatal("saved private cases inside a git tree")
	}
}

func TestHFClientHostPinAndNoRedirects(t *testing.T) {
	if _, err := NewLiveClient(""); err == nil {
		t.Fatal("accepted an empty token")
	}
	c := &HFClient{APIURL: "https://evil.example/v1/chat/completions", Token: "secret"}
	if err := c.checkURL(); err == nil || !strings.Contains(err.Error(), "router.huggingface.co") {
		t.Fatalf("accepted a foreign host: %v", err)
	}
}
