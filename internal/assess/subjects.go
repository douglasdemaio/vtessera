package assess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Subject is one model served by one pinned provider, with declared prices.
//
// Prices are integers in micro-USD per million tokens: a missing price is
// distinct from a declared zero (a free promotional model), and floats never
// enter cost ceilings or signed records.
type Subject struct {
	ModelID  string                     `json:"modelId"`
	Provider string                     `json:"provider"`
	Params   map[string]json.RawMessage `json:"params"`
	Price    SubjectPrice               `json:"price"`
}

type SubjectPrice struct {
	InputMicroUSDPerMillion  *int64 `json:"inputMicroUsdPerMillion"`
	OutputMicroUSDPerMillion *int64 `json:"outputMicroUsdPerMillion"`
}

// SubjectsFile is the file passed to `run --subjects`.
type SubjectsFile struct {
	Subjects []Subject `json:"subjects"`
}

// Validate checks the fields that make a subject safe and attributable.
func (s Subject) Validate() error {
	if s.ModelID == "" || strings.ContainsAny(s.ModelID, " \t\r\n:") {
		return fmt.Errorf("modelId must be a non-empty model id without a provider suffix")
	}
	if s.Provider == "" || strings.ContainsAny(s.Provider, " \t\r\n:") {
		return fmt.Errorf("provider must be a non-empty pinned provider name")
	}
	if s.Price.InputMicroUSDPerMillion == nil || s.Price.OutputMicroUSDPerMillion == nil {
		return fmt.Errorf("both declared prices are required for %s:%s", s.ModelID, s.Provider)
	}
	if *s.Price.InputMicroUSDPerMillion < 0 || *s.Price.OutputMicroUSDPerMillion < 0 {
		return fmt.Errorf("declared prices must be non-negative for %s:%s", s.ModelID, s.Provider)
	}
	if _, err := s.MaxOutputTokens(); err != nil {
		return err
	}
	for key := range s.Params {
		if key == "model" || key == "messages" || key == "stream" {
			return fmt.Errorf("params may not override %q", key)
		}
	}
	return nil
}

// MaxOutputTokens returns the declared output-token cap for every call.
func (s Subject) MaxOutputTokens() (int, error) {
	raw, ok := s.Params["max_output_tokens"]
	if !ok {
		return 0, fmt.Errorf("params.max_output_tokens is required for %s:%s", s.ModelID, s.Provider)
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil || n <= 0 || n > 8192 {
		return 0, fmt.Errorf("params.max_output_tokens must be an integer between 1 and 8192")
	}
	return n, nil
}

// PinnedModel is the model string sent to the HF router: a provider suffix is
// mandatory so automatic routing can never silently change the subject.
func (s Subject) PinnedModel() string {
	return s.ModelID + ":" + s.Provider
}

// ParamsDigest is SHA-256 over the canonical JSON of the subject's parameters.
func (s Subject) ParamsDigest() (string, error) {
	canonical, err := canonicalJSON(mustRawJSON(s.Params))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:]), nil
}

func mustRawJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// SubjectKey is a stable filename-safe identifier for one subject's records.
func (s Subject) SubjectKey() string {
	digest, err := s.ParamsDigest()
	if err != nil {
		digest = "badparams"
	}
	h := sha256.Sum256([]byte(s.PinnedModel() + "\n" + digest))
	return hex.EncodeToString(h[:8])
}

// EstimatedInputTokens is deliberately conservative: three bytes per token,
// rounded up. A worst-case estimate must not understate spend.
func EstimatedInputTokens(prompt string) int64 {
	return int64((len(prompt) + 2) / 3)
}

// callCostMicroUSD is the integer micro-USD cost of one call, rounding up per
// component so declared prices never understate cost.
func callCostMicroUSD(s Subject, prompt string, inputTokens, outputTokens int64) int64 {
	in := ceilDiv(inputTokens*(*s.Price.InputMicroUSDPerMillion), 1000000)
	out := ceilDiv(outputTokens*(*s.Price.OutputMicroUSDPerMillion), 1000000)
	return in + out
}

// WorstCaseCostMicroUSD is the ceiling for all cases of a subject, including
// the one retry allowed on 429 or 5xx.
func WorstCaseCostMicroUSD(s Subject, cases []Case) (int64, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	maxOut, err := s.MaxOutputTokens()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, c := range cases {
		cost := callCostMicroUSD(s, c.Prompt, EstimatedInputTokens(c.Prompt), int64(maxOut))
		cost *= 2 // one retry
		if cost > math.MaxInt64-total {
			return 0, fmt.Errorf("worst-case cost overflows int64 micro-USD")
		}
		total += cost
	}
	return total, nil
}

func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a + b - 1) / b
}

// LoadSubjectsFile reads and validates a subjects JSON file.
func LoadSubjectsFile(path string) ([]Subject, error) {
	b, err := readFile(path)
	if err != nil {
		return nil, err
	}
	var f SubjectsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("subjects file: %w", err)
	}
	if len(f.Subjects) == 0 {
		return nil, fmt.Errorf("subjects file has no subjects")
	}
	seen := make(map[string]bool)
	for i, s := range f.Subjects {
		if err := s.Validate(); err != nil {
			return nil, fmt.Errorf("subject %d: %w", i, err)
		}
		key := s.SubjectKey()
		if seen[key] {
			return nil, fmt.Errorf("duplicate subject %s", s.PinnedModel())
		}
		seen[key] = true
	}
	return f.Subjects, nil
}
