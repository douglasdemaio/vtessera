// Command vtessera-assess is the separate evaluator for independent, signed
// model assessments. It holds its own Ed25519 key and talks only to the
// configured inference API; it never writes to the marketplace.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/douglasdemaio/vtessera/internal/assess"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "vtessera-assess: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "keygen":
		return cmdKeygen(args[1:])
	case "generate":
		return cmdGenerate(args[1:])
	case "catalog":
		return cmdCatalog(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	default:
		return usage()
	}
}

func usage() error {
	return errors.New("usage: vtessera-assess keygen|generate|catalog|run|verify [flags]")
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func cmdKeygen(args []string) error {
	fs := newFlags("keygen")
	keyPath := fs.String("key", "", "path to new key file (outside any Git tree)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyPath == "" {
		return errors.New("--key is required")
	}
	id, err := assess.GenerateKey(*keyPath, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("evaluator key ID: %s\n", id)
	return nil
}

func cmdGenerate(args []string) error {
	fs := newFlags("generate")
	suiteName := fs.String("suite", "", "suite name (invoice-json)")
	caseCount := fs.Int("cases", 50, "total case count")
	publicCount := fs.Int("public", 10, "public case count")
	seedFile := fs.String("seed-file", "", "optional 32-byte seed hex file")
	outDir := fs.String("out", "", "public suite directory")
	privateOut := fs.String("private-out", "", "private bundle directory (outside any Git tree)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *suiteName == "" || *outDir == "" || *privateOut == "" {
		return errors.New("--suite, --out and --private-out are required")
	}
	suite, err := assess.SuiteByName(*suiteName)
	if err != nil {
		return err
	}
	if *caseCount <= 0 || *publicCount < 0 || *publicCount > *caseCount {
		return errors.New("--cases must be positive and --public between 0 and --cases")
	}
	seed := make([]byte, 32)
	if *seedFile != "" {
		b, err := os.ReadFile(*seedFile)
		if err != nil {
			return err
		}
		seed, err = hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(seed) != 32 {
			return errors.New("--seed-file must contain 32 hex-encoded bytes")
		}
	} else if _, err := rand.Read(seed); err != nil {
		return err
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	cases, err := suite.Generate(seed, *publicCount, *caseCount-*publicCount)
	if err != nil {
		return err
	}
	ordered := append([]assess.Case(nil), cases...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	commitment, err := assess.SuiteCommitment(suite.ID(), suite.Version(), ordered, salt)
	if err != nil {
		return err
	}
	publicCases := make([]assess.Case, 0, *publicCount)
	privateCases := make([]assess.Case, 0, *caseCount-*publicCount)
	for _, c := range cases {
		if c.Public {
			publicCases = append(publicCases, c)
		} else {
			privateCases = append(privateCases, c)
		}
	}
	sort.Slice(publicCases, func(i, j int) bool { return publicCases[i].ID < publicCases[j].ID })
	sort.Slice(privateCases, func(i, j int) bool { return privateCases[i].ID < privateCases[j].ID })
	publicDigest, err := assess.PublicDigest(suite.ID(), suite.Version(), publicCases)
	if err != nil {
		return err
	}
	manifest := assess.SuiteManifest{
		SuiteID:         suite.ID(),
		SuiteVersion:    suite.Version(),
		CaseCount:       len(cases),
		PublicCount:     len(publicCases),
		PrivateCount:    len(privateCases),
		SuiteCommitment: commitment,
		PublicDigest:    publicDigest,
	}
	if err := assess.SavePublicSuite(*outDir, manifest, publicCases); err != nil {
		return err
	}
	bundle := assess.PrivateBundle{
		SuiteID:      suite.ID(),
		SuiteVersion: suite.Version(),
		SeedHex:      hex.EncodeToString(seed),
		SaltHex:      hex.EncodeToString(salt),
		Cases:        privateCases,
	}
	if err := assess.SavePrivateBundle(*privateOut, bundle); err != nil {
		return err
	}
	fmt.Printf("suite %s v%s: %d public + %d private cases\n", suite.ID(), suite.Version(), len(publicCases), len(privateCases))
	fmt.Printf("suiteCommitment: %s\n", commitment)
	return nil
}

func cmdCatalog(args []string) error {
	fs := newFlags("catalog")
	url := fs.String("url", assess.DefaultCatalogURL, "catalog URL")
	out := fs.String("out", "", "write proposed subjects to this JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cat, err := assess.FetchCatalog(context.Background(), *url)
	if err != nil {
		return err
	}
	if *out != "" {
		b, err := json.MarshalIndent(cat, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(b, '\n'), 0644); err != nil {
			return err
		}
	}
	fmt.Printf("catalog: %d pinned live subjects from %s\n", len(cat.Subjects), cat.Source)
	return nil
}

func cmdRun(args []string) error {
	fs := newFlags("run")
	suiteDir := fs.String("suite", "", "public suite directory")
	privateDir := fs.String("private-suite", "", "private bundle directory")
	subjectsFile := fs.String("subjects", "", "subjects JSON file")
	keyPath := fs.String("key", "", "evaluator key file")
	maxUSD := fs.String("max-usd", "", "total worst-case USD ceiling (decimal)")
	maxUSDPerModel := fs.String("max-usd-per-model", "", "per-model worst-case USD ceiling (decimal)")
	outDir := fs.String("out", "", "output directory")
	live := fs.Bool("live", false, "make live API calls (otherwise dry run)")
	runIDFlag := fs.String("run-id", "", "explicit run ID")
	conc := fs.Int("concurrency", 2, "maximum concurrent requests")
	if err := fs.Parse(args); err != nil {
		return err
	}
	for name, val := range map[string]string{
		"--suite": *suiteDir, "--private-suite": *privateDir, "--subjects": *subjectsFile,
		"--key": *keyPath, "--max-usd": *maxUSD, "--max-usd-per-model": *maxUSDPerModel, "--out": *outDir,
	} {
		if val == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	totalCap, err := parseUSDMicro(*maxUSD)
	if err != nil {
		return fmt.Errorf("--max-usd: %w", err)
	}
	modelCap, err := parseUSDMicro(*maxUSDPerModel)
	if err != nil {
		return fmt.Errorf("--max-usd-per-model: %w", err)
	}

	manifest, publicCases, err := assess.LoadPublicSuite(*suiteDir)
	if err != nil {
		return err
	}
	if err := ensureOutsideGit(*privateDir); err != nil {
		return err
	}
	bundle, err := assess.LoadPrivateBundle(*privateDir)
	if err != nil {
		return err
	}
	salt, err := hex.DecodeString(bundle.SaltHex)
	if err != nil || len(salt) != 32 {
		return errors.New("private bundle salt is invalid")
	}
	if err := assess.VerifySuiteCommitment(manifest, publicCases, bundle.Cases, salt); err != nil {
		return err
	}
	allCases := append(append([]assess.Case(nil), publicCases...), bundle.Cases...)
	sort.Slice(allCases, func(i, j int) bool { return allCases[i].ID < allCases[j].ID })

	subjectsBytes, err := os.ReadFile(*subjectsFile)
	if err != nil {
		return err
	}
	subjects, err := assess.LoadSubjectsFile(*subjectsFile)
	if err != nil {
		return err
	}
	key, evaluatorID, err := assess.LoadKey(*keyPath)
	if err != nil {
		return err
	}
	harnessCommit, err := gitHead()
	if err != nil {
		return err
	}
	if *live {
		if dirty, err := gitDirty(); err != nil {
			return err
		} else if dirty {
			return errors.New("--live refuses a dirty Git tree: harnessCommit would not name the code that produced the result")
		}
		if os.Getenv("HF_TOKEN") == "" {
			return errors.New("--live requires HF_TOKEN")
		}
	}

	costs := make([]int64, len(subjects))
	var total int64
	for i, s := range subjects {
		c, err := assess.WorstCaseCostMicroUSD(s, allCases)
		if err != nil {
			return err
		}
		costs[i] = c
		if c > modelCap {
			return fmt.Errorf("subject %s worst case %s exceeds --max-usd-per-model %s",
				s.PinnedModel(), formatUSD(c), formatUSD(modelCap))
		}
		if total > totalCap-c {
			return fmt.Errorf("batch worst case exceeds --max-usd %s", formatUSD(totalCap))
		}
		total += c
	}
	if total > totalCap {
		return fmt.Errorf("batch worst case %s exceeds --max-usd %s", formatUSD(total), formatUSD(totalCap))
	}

	runID := *runIDFlag
	if runID == "" {
		// A stable identity for a resumed batch: same suite, code and subjects.
		h := sha256Hex([]byte(manifest.SuiteCommitment + "\n" + harnessCommit + "\n" + string(subjectsBytes)))
		runID = "run-" + h[:16]
	}
	fmt.Printf("runId: %s\nevaluator: %s\nsuite: %s v%s (%d cases)\n",
		runID, evaluatorID, manifest.SuiteID, manifest.SuiteVersion, manifest.CaseCount)
	for i, s := range subjects {
		fmt.Printf("  %s  worst case %s (%s micro-USD)\n", s.PinnedModel(), formatUSD(costs[i]), strconv.FormatInt(costs[i], 10))
	}
	fmt.Printf("total worst case: %s (%s micro-USD)\n", formatUSD(total), strconv.FormatInt(total, 10))
	fmt.Printf("output: %s\n", *outDir)
	if !*live {
		fmt.Println("dry run: no network calls made")
		return nil
	}

	client, err := assess.NewLiveClient(os.Getenv("HF_TOKEN"))
	if err != nil {
		return err
	}
	r := &assess.Runner{
		Suite:           mustSuite(manifest.SuiteID),
		Cases:           allCases,
		Client:          client,
		Key:             key,
		RunID:           runID,
		SuiteCommitment: manifest.SuiteCommitment,
		HarnessCommit:   harnessCommit,
		StartedAt:       time.Now().UTC(),
		OutDir:          *outDir,
		ProgressDir:     filepath.Join(*outDir, "progress"),
		Concurrency:     *conc,
	}
	records, err := r.Run(context.Background(), subjects)
	if err != nil {
		return err
	}
	for _, rec := range records {
		a := rec.Assessment
		fmt.Printf("completed %s:%s: status=%s pass=%d fail=%d error=%d cost=%s\n",
			a.SubjectID, a.Provider, a.Status, a.Passed, a.Failed, a.Errored, a.CostMicroUSD)
	}
	return nil
}

func mustSuite(id string) assess.Suite {
	s, err := assess.SuiteByName(id)
	if err != nil {
		panic(err)
	}
	return s
}

func cmdVerify(args []string) error {
	fs := newFlags("verify")
	recordPath := fs.String("record", "", "record JSON file")
	keyID := fs.String("evaluator-key", "", "trusted evaluator public key base58")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *recordPath == "" || *keyID == "" {
		return errors.New("--record and --evaluator-key are required")
	}
	b, err := os.ReadFile(*recordPath)
	if err != nil {
		return err
	}
	var rec assess.Record
	if err := json.Unmarshal(b, &rec); err != nil {
		return fmt.Errorf("record JSON: %w", err)
	}
	if err := assess.VerifyRecord(rec, *keyID); err != nil {
		return err
	}
	a := rec.Assessment
	fmt.Printf("verified: %s:%s status=%s pass=%d fail=%d error=%d casesDigest=%s\n",
		a.SubjectID, a.Provider, a.Status, a.Passed, a.Failed, a.Errored, a.CasesDigest)
	return nil
}

func ensureOutsideGit(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir := abs
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return fmt.Errorf("%s is inside Git working tree %s; private cases must stay outside both repositories", path, dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

func gitHead() (string, error) {
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitDirty() (bool, error) {
	out, err := exec.Command("git", "status", "--porcelain").Output()
	if err != nil {
		return false, fmt.Errorf("git status --porcelain: %w", err)
	}
	return len(strings.TrimSpace(string(out))) > 0, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// parseUSDMicro parses a non-negative decimal USD amount into integer micro-USD,
// rounding up so a ceiling never understates a price.
func parseUSDMicro(s string) (int64, error) {
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" || !allDigits(intPart) {
		return 0, fmt.Errorf("invalid USD amount %q", s)
	}
	if hasFrac && (fracPart == "" || !allDigits(fracPart)) {
		return 0, fmt.Errorf("invalid USD amount %q", s)
	}
	whole, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil || whole > int64(1<<62)/1_000_000 {
		return 0, fmt.Errorf("USD amount %q is too large", s)
	}
	micro := whole * 1_000_000
	if hasFrac {
		frac := fracPart
		if len(frac) > 6 {
			frac = frac[:6]
		}
		for len(frac) < 6 {
			frac += "0"
		}
		f, err := strconv.ParseInt(frac, 10, 64)
		if err != nil {
			return 0, err
		}
		micro += f
		for _, r := range fracPart[min(len(fracPart), 6):] {
			if r != '0' {
				micro++
				break
			}
		}
	}
	return micro, nil
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func formatUSD(micro int64) string {
	return fmt.Sprintf("%d.%06d USD", micro/1e6, micro%1e6)
}
