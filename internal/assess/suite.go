// Package assess implements deterministic, signed assessments of AI models.
//
// It is a separate evaluator from the marketplace: it holds its own Ed25519 key,
// talks only to the configured inference API, and never writes to vtessera's
// database or routes. A signature here says who recorded an observation and that
// it was not altered; it does not make the observation correct.
package assess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// CasesDigestForm names the canonical form of a case-outcome digest.
const CasesDigestForm = "vtessera/assess/cases/v1"

// SuiteCommitmentForm names the canonical form of a suite commitment.
const SuiteCommitmentForm = "vtessera/assess/suite/v1"

// Case is one task with an answer known by construction, never from a model.
type Case struct {
	ID       string          `json:"id"`
	Public   bool            `json:"public"`
	Prompt   string          `json:"prompt"`
	Expected json.RawMessage `json:"expected"`
}

// Grade is a deterministic grading result.
//
// FailedFields holds sorted field paths when Outcome is "fail". "error" is
// assigned by the runner for ungradeable responses rather than by a suite.
type Grade struct {
	Outcome      string
	FailedFields []string
	CodeFence    bool
}

// Suite is the whole interface a task family has to implement. The runner knows
// nothing about invoices or any other task.
type Suite interface {
	ID() string
	Version() string
	Generate(seed []byte, publicCount, privateCount int) ([]Case, error)
	Grade(expected json.RawMessage, answer string) (Grade, error)
}

// SuiteByName returns a registered suite.
func SuiteByName(name string) (Suite, error) {
	switch name {
	case "invoice-json":
		return InvoiceSuite{}, nil
	default:
		return nil, fmt.Errorf("unknown suite %q", name)
	}
}

// CanonicalCases is the deterministic encoding of the case facts that go into
// CasesDigest: ordered case IDs, outcomes and published failed fields.
//
// Private cases publish only their ID and outcome, so nothing unpublished is
// needed to recompute this digest from a record's published cases array.
func CanonicalCases(cases []PublishedCase) []byte {
	var b strings.Builder
	b.WriteString(CasesDigestForm)
	b.WriteByte('\n')
	b.WriteString("cases.count:")
	b.WriteString(strconv.Itoa(len(cases)))
	b.WriteByte('\n')
	for i, c := range cases {
		prefix := "cases." + strconv.Itoa(i)
		writeField(&b, prefix+".id", c.CaseID)
		writeField(&b, prefix+".outcome", c.Outcome)
		fields := sortedUnique(c.FailedFields)
		b.WriteString(prefix + ".failed.count:")
		b.WriteString(strconv.Itoa(len(fields)))
		b.WriteByte('\n')
		for j, f := range fields {
			writeField(&b, prefix+".failed."+strconv.Itoa(j), f)
		}
	}
	return []byte(b.String())
}

// CasesDigest is the hex SHA-256 over the canonical published case facts.
func CasesDigest(cases []PublishedCase) string {
	sum := sha256.Sum256(CanonicalCases(cases))
	return hex.EncodeToString(sum[:])
}

// SuiteCommitment is SHA-256 over a random salt and the canonical full suite.
//
// The salt keeps the private cases unguessable from the published commitment
// until the suite is retired and both are revealed for checking.
func SuiteCommitment(suiteID, version string, cases []Case, salt []byte) (string, error) {
	if len(salt) != 32 {
		return "", fmt.Errorf("suite salt must be 32 bytes, got %d", len(salt))
	}
	body, err := canonicalSuite(suiteID, version, cases)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(SuiteCommitmentForm)
	b.WriteByte('\n')
	writeField(&b, "salt", hex.EncodeToString(salt))
	b.Write(body)
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:]), nil
}

// PublicDigest hashes just the published cases, so a runner can tell that the
// committed public suite has not been altered since generation.
func PublicDigest(suiteID, version string, cases []Case) (string, error) {
	body, err := canonicalSuite(suiteID, version, cases)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalSuite(suiteID, version string, cases []Case) ([]byte, error) {
	var b strings.Builder
	b.WriteString(SuiteCommitmentForm)
	b.WriteByte('\n')
	writeField(&b, "suiteId", suiteID)
	writeField(&b, "suiteVersion", version)
	b.WriteString("cases.count:")
	b.WriteString(strconv.Itoa(len(cases)))
	b.WriteByte('\n')
	for i, c := range cases {
		if strings.ContainsAny(c.ID, "\n") {
			return nil, fmt.Errorf("case id contains a newline")
		}
		expected, err := canonicalJSON(c.Expected)
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", c.ID, err)
		}
		prefix := "cases." + strconv.Itoa(i)
		writeField(&b, prefix+".id", c.ID)
		writeField(&b, prefix+".public", strconv.FormatBool(c.Public))
		writeField(&b, prefix+".prompt", c.Prompt)
		writeField(&b, prefix+".expected", expected)
	}
	return []byte(b.String()), nil
}

// SuiteManifest is the committed description of a generated suite.
type SuiteManifest struct {
	SuiteID         string `json:"suiteId"`
	SuiteVersion    string `json:"suiteVersion"`
	CaseCount       int    `json:"caseCount"`
	PublicCount     int    `json:"publicCount"`
	PrivateCount    int    `json:"privateCount"`
	SuiteCommitment string `json:"suiteCommitment"`
	PublicDigest    string `json:"publicDigest"`
}

// writeField mirrors attest's length-prefixed field encoding.
func writeField(b *strings.Builder, name, value string) {
	b.WriteString(name)
	b.WriteByte(':')
	b.WriteString(strconv.Itoa(len(value)))
	b.WriteByte(':')
	b.WriteString(value)
	b.WriteByte('\n')
}

// canonicalJSON renders JSON with object keys sorted and no insignificant
// whitespace, so the same value always produces the same bytes.
func canonicalJSON(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", fmt.Errorf("trailing data in JSON")
	}
	out, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := make(map[string]any)
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("object key is not a string")
				}
				val, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				obj[key] = val
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				val, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, fmt.Errorf("unexpected delimiter %q", t)
	default:
		return tok, nil
	}
}

func sortedUnique(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
