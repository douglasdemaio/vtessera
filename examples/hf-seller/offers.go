package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

type offerBinding struct {
	Model  string `json:"model"`
	Amount string `json:"amount"`
	Mint   string `json:"mint"`
}

type offerIndexFile struct {
	Version int                     `json:"version"`
	Offers  map[string]offerBinding `json:"offers"`
}

func LoadOfferIndex(path string) (map[string]offerBinding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]offerBinding{}, nil
		}
		return nil, fmt.Errorf("read offers index: %w", err)
	}
	var f offerIndexFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("decode offers index: %w", err)
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("offers index version = %d, want 1", f.Version)
	}
	out := make(map[string]offerBinding, len(f.Offers))
	for id, b := range f.Offers {
		if id == "" || b.Model == "" || b.Amount == "" || b.Mint == "" {
			return nil, fmt.Errorf("offers index entry %q is incomplete", id)
		}
		units, err := parseUSDC(b.Amount)
		if err != nil {
			return nil, fmt.Errorf("offers index entry %q amount: %w", id, err)
		}
		if formatUSDC(units) != b.Amount {
			return nil, fmt.Errorf("offers index entry %q amount is not canonical", id)
		}
		if b.Mint != usdcMint {
			return nil, fmt.Errorf("offers index entry %q mint %q is not supported", id, b.Mint)
		}
		out[id] = b
	}
	return out, nil
}

func SaveOfferIndex(path string, offers map[string]offerBinding) error {
	f := offerIndexFile{Version: 1, Offers: offers}
	if f.Offers == nil {
		f.Offers = map[string]offerBinding{}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode offers index: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write offers index: %w", err)
	}
	return nil
}
