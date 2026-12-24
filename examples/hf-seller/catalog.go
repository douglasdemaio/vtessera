package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
)

const (
	usdcMint             = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
	maxUSDFractionDigits = 6
	hfRouterProvider     = "hf-router"
	maxCapabilityLen     = 200
)

type Model struct {
	Model          string `json:"model"`
	Provider       string `json:"provider"`
	Capability     string `json:"capability"`
	BaseUSD        string `json:"baseUsd"`
	MarkupUSD      string `json:"markupUsd"`
	EndpointBacked bool   `json:"endpointBacked"`
}

type Catalog struct {
	Models []Model `json:"models"`
}

func LoadCatalog(path string) (Catalog, error) {
	f, err := os.Open(path)
	if err != nil {
		return Catalog{}, fmt.Errorf("open catalog: %w", err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var c Catalog
	if err := dec.Decode(&c); err != nil {
		return Catalog{}, fmt.Errorf("decode catalog: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err == nil {
		return Catalog{}, errors.New("decode catalog: trailing data")
	} else if err.Error() != "EOF" {
		return Catalog{}, fmt.Errorf("decode catalog: trailing data: %w", err)
	}
	if err := c.Validate(); err != nil {
		return Catalog{}, err
	}
	return c, nil
}

func (c Catalog) Validate() error {
	if len(c.Models) == 0 {
		return errors.New("catalog has no models")
	}
	seen := make(map[string]struct{}, len(c.Models))
	endpointBacked := 0
	for i, m := range c.Models {
		name := strings.TrimSpace(m.Model)
		if name == "" {
			return fmt.Errorf("model %d: model id is required", i)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("model %q: duplicate model id", name)
		}
		seen[name] = struct{}{}
		if m.Provider != hfRouterProvider {
			return fmt.Errorf("model %q: unsupported provider %q", name, m.Provider)
		}
		if err := validateCapability(m.Capability); err != nil {
			return fmt.Errorf("model %q: %w", name, err)
		}
		if _, err := parseUSDC(m.BaseUSD); err != nil {
			return fmt.Errorf("model %q: baseUsd: %w", name, err)
		}
		if _, err := parseUSDC(m.MarkupUSD); err != nil {
			return fmt.Errorf("model %q: markupUsd: %w", name, err)
		}
		price, err := m.PriceUSD()
		if err != nil {
			return fmt.Errorf("model %q: price: %w", name, err)
		}
		if price == "0.0" {
			return fmt.Errorf("model %q: price must be positive", name)
		}
		if m.EndpointBacked {
			endpointBacked++
		}
	}
	if endpointBacked > 1 {
		return fmt.Errorf("catalog has %d endpoint-backed models; only one HF_ENDPOINT_URL is supported", endpointBacked)
	}
	return nil
}

func (c Catalog) Active(stub bool) []Model {
	if !stub {
		out := make([]Model, len(c.Models))
		copy(out, c.Models)
		return out
	}
	out := make([]Model, 0, len(c.Models))
	for _, m := range c.Models {
		if !m.EndpointBacked {
			out = append(out, m)
		}
	}
	return out
}

func (m Model) PriceUSD() (string, error) {
	base, err := parseUSDC(m.BaseUSD)
	if err != nil {
		return "", fmt.Errorf("baseUsd: %w", err)
	}
	markup, err := parseUSDC(m.MarkupUSD)
	if err != nil {
		return "", fmt.Errorf("markupUsd: %w", err)
	}
	if base > math.MaxUint64-markup {
		return "", errors.New("price overflows uint64 micro-units")
	}
	total := base + markup
	if total == 0 {
		return "", errors.New("price must be positive")
	}
	return formatUSDC(total), nil
}

func parseUSDC(s string) (uint64, error) {
	if s == "" {
		return 0, errors.New("empty decimal")
	}
	if strings.TrimSpace(s) != s {
		return 0, errors.New("decimal has surrounding whitespace")
	}
	if strings.HasPrefix(s, "+") || strings.HasPrefix(s, "-") {
		return 0, errors.New("decimal must not have a sign")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 2 {
		return 0, errors.New("decimal has multiple points")
	}
	intPart := parts[0]
	fracPart := ""
	if len(parts) == 2 {
		fracPart = parts[1]
		if fracPart == "" {
			return 0, errors.New("decimal has empty fraction")
		}
	}
	if intPart == "" {
		return 0, errors.New("decimal has empty integer part")
	}
	if !isDigits(intPart) || !isDigits(fracPart) {
		return 0, errors.New("decimal contains non-digit characters")
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return 0, errors.New("decimal has a leading zero")
	}
	if len(intPart) > 19 {
		return 0, errors.New("decimal integer part is too large")
	}
	if len(fracPart) > maxUSDFractionDigits {
		return 0, errors.New("decimal has more than 6 fraction digits")
	}
	whole, err := parseUint64Digits(intPart)
	if err != nil {
		return 0, err
	}
	fracUnits, err := parseFractionUnits(fracPart)
	if err != nil {
		return 0, err
	}
	const scale = uint64(1_000_000)
	if whole > math.MaxUint64/scale {
		return 0, errors.New("decimal overflows uint64 micro-units")
	}
	units := whole * scale
	maxFrac := math.MaxUint64 - units
	if fracUnits > maxFrac {
		return 0, errors.New("decimal overflows uint64 micro-units")
	}
	return units + fracUnits, nil
}

func parseUint64Digits(s string) (uint64, error) {
	var n uint64
	for i := 0; i < len(s); i++ {
		d := uint64(s[i] - '0')
		if n > math.MaxUint64/10 || (n == math.MaxUint64/10 && d > math.MaxUint64%10) {
			return 0, errors.New("decimal overflows uint64")
		}
		n = n*10 + d
	}
	return n, nil
}

func parseFractionUnits(frac string) (uint64, error) {
	padded := frac + strings.Repeat("0", maxUSDFractionDigits-len(frac))
	return parseUint64Digits(padded)
}

func formatUSDC(units uint64) string {
	const scale = uint64(1_000_000)
	whole := units / scale
	frac := units % scale
	fracStr := fmt.Sprintf("%06d", frac)
	fracStr = strings.TrimRight(fracStr, "0")
	if fracStr == "" {
		fracStr = "0"
	}
	return fmt.Sprintf("%d.%s", whole, fracStr)
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func validateCapability(capability string) error {
	normalized := strings.ToLower(strings.TrimSpace(capability))
	if normalized == "" {
		return errors.New("capability is required")
	}
	if len(capability) > maxCapabilityLen {
		return fmt.Errorf("capability exceeds %d characters", maxCapabilityLen)
	}
	parts := strings.Split(normalized, ":")
	if len(parts) < 2 {
		return fmt.Errorf("capability %q must be domain:action", capability)
	}
	for _, part := range parts {
		if part == "" {
			return fmt.Errorf("capability %q has an empty segment", capability)
		}
	}
	return nil
}
