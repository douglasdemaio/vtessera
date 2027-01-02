package assess

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const DefaultCatalogURL = "https://router.huggingface.co/v1/models"

// CatalogSubject is one model from a pinned provider, with integer prices in
// micro-USD per million tokens, ready to be copied into a subjects file.
type CatalogSubject struct {
	ModelID  string                     `json:"modelId"`
	Provider string                     `json:"provider"`
	Price    SubjectPrice               `json:"price"`
	Context  int64                      `json:"contextLength,omitempty"`
	Params   map[string]json.RawMessage `json:"params"`
}

// Catalog is the output of `catalog`. It only proposes subjects; it never runs
// a paid request.
type Catalog struct {
	Source    string           `json:"source"`
	Retrieved string           `json:"retrievedAt"`
	Subjects  []CatalogSubject `json:"subjects"`
}

// FetchCatalog reads the official /v1/models catalogue and turns live text chat
// offerings into pinned, integer-priced subject proposals.
func FetchCatalog(ctx context.Context, rawURL string) (Catalog, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return Catalog{}, err
	}
	if u.Scheme != "https" || u.Host != DefaultHost {
		return Catalog{}, fmt.Errorf("catalog URL must be https://%s/v1/models", DefaultHost)
	}
	client := &http.Client{Timeout: 20 * time.Second}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Catalog{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return Catalog{}, fmt.Errorf("catalog request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Catalog{}, fmt.Errorf("catalog answered %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return Catalog{}, fmt.Errorf("read catalog failed")
	}
	return ParseCatalog(body, rawURL, time.Now().UTC())
}

// ParseCatalog is separated from HTTP so the catalogue parser is hermetic.
func ParseCatalog(body []byte, source string, at time.Time) (Catalog, error) {
	var doc struct {
		Data []struct {
			ID           string `json:"id"`
			Architecture struct {
				InputModalities  []string `json:"input_modalities"`
				OutputModalities []string `json:"output_modalities"`
			} `json:"architecture"`
			Providers []struct {
				Provider      string                     `json:"provider"`
				Status        string                     `json:"status"`
				ContextLength int64                      `json:"context_length"`
				Pricing       map[string]json.RawMessage `json:"pricing"`
			} `json:"providers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return Catalog{}, fmt.Errorf("catalog JSON: %w", err)
	}
	out := Catalog{
		Source:    source,
		Retrieved: at.Format(time.RFC3339Nano),
	}
	for _, m := range doc.Data {
		if !isTextChat(m.Architecture.InputModalities, m.Architecture.OutputModalities) {
			continue
		}
		for _, p := range m.Providers {
			if p.Status != "live" || p.Provider == "" {
				continue
			}
			inPrice, err := parseMicroUSD(p.Pricing["input"])
			if err != nil || inPrice == nil {
				continue
			}
			outPrice, err := parseMicroUSD(p.Pricing["output"])
			if err != nil || outPrice == nil {
				continue
			}
			inMicro, outMicro := *inPrice, *outPrice
			params := map[string]json.RawMessage{"max_output_tokens": json.RawMessage("2048")}
			out.Subjects = append(out.Subjects, CatalogSubject{
				ModelID:  m.ID,
				Provider: p.Provider,
				Price:    SubjectPrice{InputMicroUSDPerMillion: &inMicro, OutputMicroUSDPerMillion: &outMicro},
				Context:  p.ContextLength,
				Params:   params,
			})
		}
	}
	sort.Slice(out.Subjects, func(i, j int) bool {
		a, b := out.Subjects[i], out.Subjects[j]
		if a.ModelID != b.ModelID {
			return a.ModelID < b.ModelID
		}
		return a.Provider < b.Provider
	})
	return out, nil
}

func isTextChat(in, out []string) bool {
	hasText := func(xs []string) bool {
		for _, x := range xs {
			if x == "text" {
				return true
			}
		}
		return false
	}
	return hasText(in) && hasText(out)
}

// parseMicroUSD converts a USD-per-million-tokens price into integer micro-USD
// per million tokens, rounding up so a declared price never understates cost.
func parseMicroUSD(raw json.RawMessage) (*int64, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	s := strings.Trim(string(raw), `"`)
	if s == "" {
		return nil, nil
	}
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if intPart == "" || !allDigits(intPart) {
		return nil, fmt.Errorf("invalid price %q", s)
	}
	if hasFrac && (fracPart == "" || !allDigits(fracPart)) {
		return nil, fmt.Errorf("invalid price %q", s)
	}
	whole, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return nil, err
	}
	if whole > math.MaxInt64/1_000_000 {
		return nil, fmt.Errorf("price %q is too large", s)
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
			return nil, err
		}
		micro += f
		// Round up any dropped sub-micro-USD digits so we never understate.
		for _, r := range fracPart[min(len(fracPart), 6):] {
			if r != '0' {
				micro++
				break
			}
		}
	}
	if neg {
		return nil, fmt.Errorf("negative price %q", s)
	}
	return &micro, nil
}
