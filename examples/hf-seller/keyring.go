package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/mr-tron/base58"
)

type keyFile struct {
	AgentID    string `json:"agentId"`
	PublicKey  string `json:"publicKey"`
	SeedBase64 string `json:"seedBase64"`
}

// LoadOrCreateKey loads an existing seller identity or creates one on first use.
// A malformed existing file is an error so a broken key is never silently replaced.
func LoadOrCreateKey(path string) (agentID string, priv ed25519.PrivateKey, pubBase58 string, err error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		var k keyFile
		if err := json.Unmarshal(raw, &k); err != nil {
			return "", nil, "", fmt.Errorf("decode key file: %w", err)
		}
		if k.AgentID == "" || k.PublicKey == "" || k.SeedBase64 == "" {
			return "", nil, "", errors.New("key file missing required fields")
		}
		seed, err := base64.StdEncoding.DecodeString(k.SeedBase64)
		if err != nil {
			return "", nil, "", fmt.Errorf("decode seed: %w", err)
		}
		if len(seed) != ed25519.SeedSize {
			return "", nil, "", fmt.Errorf("seed length = %d, want %d", len(seed), ed25519.SeedSize)
		}
		private := ed25519.NewKeyFromSeed(seed)
		derivedPub := base58.Encode(private.Public().(ed25519.PublicKey))
		if derivedPub != k.PublicKey {
			return "", nil, "", errors.New("public key does not match seed")
		}
		return k.AgentID, private, k.PublicKey, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", nil, "", fmt.Errorf("read key file: %w", err)
	}

	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, "", fmt.Errorf("generate key: %w", err)
	}
	pubEnc := base58.Encode(pub)
	id := pubEnc
	k := keyFile{
		AgentID:    id,
		PublicKey:  pubEnc,
		SeedBase64: base64.StdEncoding.EncodeToString(private.Seed()),
	}
	data, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return "", nil, "", fmt.Errorf("encode key file: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", nil, "", fmt.Errorf("write key file: %w", err)
	}
	return id, private, pubEnc, nil
}
