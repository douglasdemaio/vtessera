package assess

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func readFile(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return b, nil
}

// writeFileAtomic avoids leaving a half-written record or progress file behind
// if a run is interrupted.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ensureOutsideGitRepo refuses to keep an evaluator key or private cases inside
// any Git working tree, where an accidental commit would publish them.
func ensureOutsideGitRepo(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(abs)
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return fmt.Errorf("%s is inside Git working tree %s; keep it outside both repositories", path, dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// PrivateBundle holds private cases, their seed and the salt; it is written to
// --private-out, which must be outside any repository.
type PrivateBundle struct {
	SuiteID      string `json:"suiteId"`
	SuiteVersion string `json:"suiteVersion"`
	SeedHex      string `json:"seedHex"`
	SaltHex      string `json:"saltHex"`
	Cases        []Case `json:"cases"`
}

// SavePublicSuite writes the manifest and one JSON file per public case.
func SavePublicSuite(dir string, manifest SuiteManifest, cases []Case) error {
	for _, c := range cases {
		if !c.Public {
			return fmt.Errorf("refusing to write private case %s into public suite directory", c.ID)
		}
		b, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(dir, "cases", c.ID+".json"), append(b, '\n'), 0644); err != nil {
			return err
		}
	}
	b, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "suite.json"), append(b, '\n'), 0644)
}

// LoadPublicSuite reads the committed public suite and checks its digest.
func LoadPublicSuite(dir string) (SuiteManifest, []Case, error) {
	var m SuiteManifest
	b, err := readFile(filepath.Join(dir, "suite.json"))
	if err != nil {
		return m, nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, nil, fmt.Errorf("suite.json: %w", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "cases"))
	if err != nil {
		return m, nil, err
	}
	cases := make([]Case, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := readFile(filepath.Join(dir, "cases", e.Name()))
		if err != nil {
			return m, nil, err
		}
		var c Case
		if err := json.Unmarshal(raw, &c); err != nil {
			return m, nil, fmt.Errorf("case %s: %w", e.Name(), err)
		}
		if !c.Public || c.ID+".json" != e.Name() {
			return m, nil, fmt.Errorf("case file %s does not match case %q", e.Name(), c.ID)
		}
		cases = append(cases, c)
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].ID < cases[j].ID })
	if len(cases) != m.PublicCount {
		return m, nil, fmt.Errorf("suite has %d public cases, manifest says %d", len(cases), m.PublicCount)
	}
	digest, err := PublicDigest(m.SuiteID, m.SuiteVersion, cases)
	if err != nil {
		return m, nil, err
	}
	if digest != m.PublicDigest {
		return m, nil, fmt.Errorf("public suite digest does not match suite.json")
	}
	return m, cases, nil
}

// SavePrivateBundle writes private cases and their salt/seed outside any repo.
func SavePrivateBundle(dir string, bundle PrivateBundle) error {
	if err := ensureOutsideGitRepo(dir); err != nil {
		return err
	}
	if _, err := decodeHex32(bundle.SaltHex); err != nil {
		return fmt.Errorf("private bundle salt: %w", err)
	}
	if _, err := decodeHex32(bundle.SeedHex); err != nil {
		return fmt.Errorf("private bundle seed: %w", err)
	}
	for _, c := range bundle.Cases {
		if c.Public {
			return fmt.Errorf("refusing to write public case %s into private bundle", c.ID)
		}
	}
	b, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "private.json"), append(b, '\n'), 0600)
}

// LoadPrivateBundle reads the private cases held outside the repository.
func LoadPrivateBundle(dir string) (PrivateBundle, error) {
	var bundle PrivateBundle
	b, err := readFile(filepath.Join(dir, "private.json"))
	if err != nil {
		return bundle, err
	}
	if err := json.Unmarshal(b, &bundle); err != nil {
		return bundle, fmt.Errorf("private.json: %w", err)
	}
	if _, err := decodeHex32(bundle.SaltHex); err != nil {
		return bundle, fmt.Errorf("private bundle salt: %w", err)
	}
	for _, c := range bundle.Cases {
		if c.Public {
			return bundle, fmt.Errorf("private bundle contains public case %s", c.ID)
		}
	}
	return bundle, nil
}

// VerifySuiteCommitment recomputes the commitment over public and private
// cases with the private salt, refusing to run a mismatched suite.
func VerifySuiteCommitment(m SuiteManifest, publicCases, privateCases []Case, salt []byte) error {
	all := append(append([]Case(nil), publicCases...), privateCases...)
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	got, err := SuiteCommitment(m.SuiteID, m.SuiteVersion, all, salt)
	if err != nil {
		return err
	}
	if got != m.SuiteCommitment {
		return fmt.Errorf("suite commitment mismatch: public and private cases do not match suite.json")
	}
	if len(publicCases)+len(privateCases) != m.CaseCount {
		return fmt.Errorf("suite has %d cases, manifest says %d", len(publicCases)+len(privateCases), m.CaseCount)
	}
	return nil
}

func decodeHex32(s string) ([]byte, error) {
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("expected 32 bytes, got %d", len(b))
	}
	return b, nil
}
