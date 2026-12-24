package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOfferIndexRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "offers.json")
	in := map[string]offerBinding{
		"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint},
	}
	if err := SaveOfferIndex(path, in); err != nil {
		t.Fatalf("SaveOfferIndex: %v", err)
	}
	out, err := LoadOfferIndex(path)
	if err != nil {
		t.Fatalf("LoadOfferIndex: %v", err)
	}
	if out["o1"] != in["o1"] {
		t.Fatalf("round trip = %+v", out)
	}
}

func TestOfferIndexRejectsBadAmountOrMint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "offers.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"offers":{"o1":{"model":"m","amount":"0.027300","mint":"`+usdcMint+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOfferIndex(path); err == nil {
		t.Fatal("accepted non-canonical amount")
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"offers":{"o1":{"model":"m","amount":"0.0273","mint":"bad"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOfferIndex(path); err == nil {
		t.Fatal("accepted wrong mint")
	}
}
