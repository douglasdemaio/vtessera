package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKeyringReusesTheSameIdentityAcrossLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seller.json")
	id1, _, pub1, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("first LoadOrCreateKey: %v", err)
	}
	id2, _, pub2, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatalf("second LoadOrCreateKey: %v", err)
	}
	if id1 == "" || pub1 == "" {
		t.Fatal("empty identity")
	}
	if id1 != id2 || pub1 != pub2 {
		t.Fatalf("identity changed across loads: %q/%q vs %q/%q", id1, pub1, id2, pub2)
	}
}

func TestKeyringRefusesMalformedSeedFile(t *testing.T) {
	cases := []string{
		`{`,
		`{"agentId":"x","publicKey":"x","seedBase64":"AAAA"}`,
		`{"agentId":"x","publicKey":"x","seedBase64":"not-base64!!!"}`,
	}
	for _, contents := range cases {
		path := filepath.Join(t.TempDir(), "seller.json")
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := LoadOrCreateKey(path); err == nil {
			t.Fatalf("LoadOrCreateKey accepted malformed file %q", contents)
		}
	}
}

func TestKeyringCreatesPrivateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seller.json")
	if _, _, _, err := LoadOrCreateKey(path); err != nil {
		t.Fatalf("LoadOrCreateKey: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %v, want 0600", got)
	}
}
