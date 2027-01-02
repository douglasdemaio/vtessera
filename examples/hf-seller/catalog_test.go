package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeCatalogFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCatalogRejectsNonCanonicalPrices(t *testing.T) {
	cases := []string{
		"0.0268abc", "1e-4", "+0.01", "00.10", "0.", "0.0000001",
		"12345678901234567890.0", "18446744073709.551616", "18446744073710.0",
	}
	for _, bad := range cases {
		path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"`+bad+`","markupUsd":"0.0001","endpointBacked":false}]}`)
		if _, err := LoadCatalog(path); err == nil {
			t.Fatalf("LoadCatalog accepted non-canonical price %q", bad)
		}
	}
	path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"18446744073709.0","markupUsd":"0.0","endpointBacked":false}]}`)
	if _, err := LoadCatalog(path); err != nil {
		t.Fatalf("LoadCatalog rejected a value below MaxUint64 micro-units: %v", err)
	}
}

func TestCatalogAcceptsTrailingFractionZeros(t *testing.T) {
	path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"0.0060","markupUsd":"0.0005","endpointBacked":false}]}`)
	catalog, err := LoadCatalog(path)
	if err != nil {
		t.Fatalf("LoadCatalog: %v", err)
	}
	price, err := catalog.Models[0].PriceUSD()
	if err != nil {
		t.Fatalf("PriceUSD: %v", err)
	}
	if price != "0.0065" {
		t.Fatalf("PriceUSD = %q, want 0.0065", price)
	}
}

func TestCatalogRejectsTwoEndpointBackedModels(t *testing.T) {
	path := writeCatalogFile(t, `{"models":[{"model":"a","provider":"hf-router","capability":"llm:chat","baseUsd":"0.1","markupUsd":"0.0001","endpointBacked":true},{"model":"b","provider":"hf-router","capability":"code:generate","baseUsd":"0.1","markupUsd":"0.0001","endpointBacked":true}]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted two endpoint-backed models")
	}
}

func TestCatalogRejectsNonPositiveTotal(t *testing.T) {
	path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"0","markupUsd":"0","endpointBacked":false}]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted a zero total price")
	}
	path = writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"0.1","markupUsd":"-0.0001","endpointBacked":false}]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted a negative markup")
	}
}

func TestCatalogRejectsUnknownProviderAndBadCapability(t *testing.T) {
	path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"openrouter","capability":"llm:chat","baseUsd":"0.1","markupUsd":"0.0001","endpointBacked":false}]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted provider openrouter")
	}
	for _, bad := range []string{"llmchat", "llm:", ":chat", string(make([]byte, 201))} {
		if bad == string(make([]byte, 201)) {
			bad = "a:" + string(make([]byte, 199))
		}
		path = writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"`+bad+`","baseUsd":"0.1","markupUsd":"0.0001","endpointBacked":false}]}`)
		if _, err := LoadCatalog(path); err == nil {
			t.Fatalf("LoadCatalog accepted bad capability %q", bad)
		}
	}
}

func TestCatalogRejectsUnknownFieldsAndEmptyCatalog(t *testing.T) {
	path := writeCatalogFile(t, `{"models":[{"model":"m","provider":"hf-router","capability":"llm:chat","baseUsd":"0.1","markupUsd":"0.0001","marginUsd":"0.1","endpointBacked":false}]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted an unknown field")
	}
	path = writeCatalogFile(t, `{"models":[]}`)
	if _, err := LoadCatalog(path); err == nil {
		t.Fatal("LoadCatalog accepted an empty catalog")
	}
}

func TestPriceUSDAddsExactlyInUSDCMicroUnits(t *testing.T) {
	cases := []struct{ base, markup, want string }{
		{"0.0268", "0.0005", "0.0273"},
		{"0.0034", "0.0005", "0.0039"},
		{"0.000000", "0.000001", "0.000001"},
	}
	for _, tc := range cases {
		m := Model{BaseUSD: tc.base, MarkupUSD: tc.markup}
		got, err := m.PriceUSD()
		if err != nil {
			t.Fatalf("PriceUSD(%s,%s): %v", tc.base, tc.markup, err)
		}
		if got != tc.want {
			t.Fatalf("PriceUSD(%s,%s) = %q, want %q", tc.base, tc.markup, got, tc.want)
		}
	}
}

func TestActiveFiltersEndpointBackedModelsInStubMode(t *testing.T) {
	catalog := Catalog{Models: []Model{
		{Model: "provider", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001", EndpointBacked: false},
		{Model: "endpoint", Provider: hfRouterProvider, Capability: "code:generate", BaseUSD: "0.2", MarkupUSD: "0.0001", EndpointBacked: true},
	}}
	stub := catalog.Active(true)
	if len(stub) != 1 || stub[0].Model != "provider" {
		t.Fatalf("Active(true) = %+v", stub)
	}
	real := catalog.Active(false)
	if len(real) != 2 {
		t.Fatalf("Active(false) len = %d, want 2", len(real))
	}
}
