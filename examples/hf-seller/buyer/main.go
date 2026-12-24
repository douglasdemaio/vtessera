package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/mr-tron/base58"
)

const usdcMint = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"

type config struct {
	BaseURL    string
	SellerURL  string
	Capability string
	Timeout    time.Duration
}

func main() {
	cfg := config{}
	flag.StringVar(&cfg.BaseURL, "base-url", envOr("VTESSERA_BASE_URL", "http://localhost:8080"), "marketplace base URL")
	flag.StringVar(&cfg.SellerURL, "seller-url", "", "HF seller base URL")
	flag.StringVar(&cfg.Capability, "capability", "llm:chat", "capability to route")
	flag.DurationVar(&cfg.Timeout, "timeout", 180*time.Second, "overall HTTP timeout")
	flag.Parse()
	if err := run(context.Background(), cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config) error {
	if strings.TrimSpace(cfg.SellerURL) == "" {
		return errors.New("--seller-url is required")
	}
	if cfg.Timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	cfg.SellerURL = strings.TrimRight(cfg.SellerURL, "/")
	httpc := &http.Client{Timeout: cfg.Timeout}

	health, err := getJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/healthz", "")
	if err != nil {
		return fmt.Errorf("health: %w", err)
	}
	sandbox, _ := health["sandbox"].(bool)
	if !sandbox {
		return errors.New("refusing to run against a non-sandbox marketplace")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	agentID := base58.Encode(pub)
	token, err := authenticate(ctx, httpc, cfg.BaseURL, agentID, priv)
	if err != nil {
		return err
	}
	card := map[string]any{
		"id":              agentID,
		"name":            "hf-buyer",
		"description":     "Buyer for the HF seller example.",
		"version":         "0.1.0",
		"url":             "https://example.invalid/hf-seller-buyer",
		"capabilities":    []string{cfg.Capability},
		"currencies":      []string{usdcMint},
		"settlementModes": []string{"offchain"},
		"publicKey":       base58.Encode(pub),
	}
	if err := putJSON(ctx, httpc, cfg.BaseURL+"/v1/agents/"+agentID+"/card", token, map[string]any{"card": card}); err != nil {
		return fmt.Errorf("put buyer card: %w", err)
	}

	routeResp, err := postJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/agp/route", token, map[string]any{
		"jsonrpc": "2.0",
		"id":      "1",
		"method":  "agp/route_task",
		"params": map[string]any{
			"target_capability": cfg.Capability,
			"payload": map[string]any{
				"input": map[string]any{"prompt": "Say hello from the HF seller example."},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("route: %w", err)
	}
	if _, ok := routeResp["error"]; ok {
		return fmt.Errorf("route error: %v", routeResp["error"])
	}
	result, _ := routeResp["result"].(map[string]any)
	route, _ := result["route"].(map[string]any)
	offerID, _ := route["offer_id"].(string)
	taskObj, _ := result["task"].(map[string]any)
	if offerID == "" || taskObj == nil {
		return fmt.Errorf("route response missing offer_id or task: %v", routeResp)
	}

	tradeResp, err := postJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/v1/trades", token, map[string]any{
		"offerId":        offerID,
		"settlementMode": "offchain",
	})
	if err != nil {
		return fmt.Errorf("open trade: %w", err)
	}
	tradeID, _ := tradeResp["id"].(string)
	if tradeID == "" {
		return fmt.Errorf("trade missing id: %v", tradeResp)
	}
	if _, err := postJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/v1/trades/"+tradeID+"/negotiate", token, map[string]any{}); err != nil {
		return fmt.Errorf("negotiate: %w", err)
	}

	acceptSig := signSellerRequest(priv, "accept", tradeID, offerID)
	if _, err := postJSON[map[string]any](ctx, httpc, cfg.SellerURL+"/accept", "", map[string]any{
		"tradeId":        tradeID,
		"offerId":        offerID,
		"buyerSignature": acceptSig,
	}); err != nil {
		return fmt.Errorf("seller accept: %w", err)
	}
	if _, err := postJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/v1/trades/"+tradeID+"/accept", token, map[string]any{}); err != nil {
		return fmt.Errorf("buyer accept: %w", err)
	}

	taskSig := signSellerRequest(priv, "task", tradeID, offerID)
	taskResp, err := postJSON[map[string]any](ctx, httpc, cfg.SellerURL+"/task", "", map[string]any{
		"tradeId":        tradeID,
		"offerId":        offerID,
		"buyerSignature": taskSig,
		"routeTask":      taskObj,
	})
	if err != nil {
		return fmt.Errorf("seller task: %w", err)
	}
	tessera, _ := taskResp["tessera"].(map[string]any)
	if tessera["jws"] == nil {
		return fmt.Errorf("task response missing tessera: %v", taskResp)
	}

	fetched, err := getJSON[map[string]any](ctx, httpc, cfg.BaseURL+"/v1/tesseras/"+tradeID, token)
	if err != nil {
		return fmt.Errorf("get tessera: %w", err)
	}
	jws, _ := fetched["jws"].(string)
	vk, _ := fetched["verificationKey"].(string)
	claims, err := verifyTessera(jws, vk)
	if err != nil {
		return fmt.Errorf("verify tessera: %w", err)
	}
	tesseraID, _ := claims["jti"].(string)
	if tesseraID == "" {
		tesseraID = tradeID
	}
	fmt.Println("verified tessera", tesseraID)
	tradeClaims, _ := claims["trade"].(map[string]any)
	amount, _ := tradeClaims["amount"].(string)
	mint, _ := tradeClaims["mint"].(string)
	mode, _ := tradeClaims["mode"].(string)
	fmt.Printf("Done. %s of %s, settled %s\n", amount, mint, mode)
	return nil
}

func signSellerRequest(priv ed25519.PrivateKey, intent, tradeID, offerID string) string {
	msg := fmt.Sprintf("vtessera/task/v1\nintent:%s\ntrade:%s\noffer:%s", intent, tradeID, offerID)
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(msg)))
}

func authenticate(ctx context.Context, httpc *http.Client, base, agentID string, priv ed25519.PrivateKey) (string, error) {
	chal, err := postJSON[map[string]any](ctx, httpc, base+"/v1/auth/challenge", "", map[string]any{"agentId": agentID})
	if err != nil {
		return "", fmt.Errorf("challenge: %w", err)
	}
	challengeID, _ := chal["challengeId"].(string)
	nonce, _ := chal["nonce"].(string)
	if challengeID == "" || nonce == "" {
		return "", errors.New("challenge missing fields")
	}
	msg := fmt.Sprintf("vtessera/auth/v1\nchallenge:%s\nagent:%s\nnonce:%s", challengeID, agentID, nonce)
	sig := ed25519.Sign(priv, []byte(msg))
	ver, err := postJSON[map[string]any](ctx, httpc, base+"/v1/auth/verify", "", map[string]any{
		"challengeId": challengeID,
		"signature":   base64.StdEncoding.EncodeToString(sig),
	})
	if err != nil {
		return "", fmt.Errorf("verify: %w", err)
	}
	token, _ := ver["token"].(string)
	if token == "" {
		return "", errors.New("empty token")
	}
	return token, nil
}

func getJSON[T any](ctx context.Context, httpc *http.Client, url, token string) (T, error) {
	var out T
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return out, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil {
		return out, err
	}
	if len(raw) > 1<<20 {
		return out, errors.New("response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, fmt.Errorf("GET %s: %d: %s", url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

func postJSON[T any](ctx context.Context, httpc *http.Client, url, token string, body any) (T, error) {
	var out T
	b, err := json.Marshal(body)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if err != nil {
		return out, err
	}
	if len(raw) > 1<<20 {
		return out, errors.New("response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, fmt.Errorf("POST %s: %d: %s", url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

func putJSON(ctx context.Context, httpc *http.Client, url, token string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20+1))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("PUT %s: %d: %s", url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func verifyTessera(jws, verificationKey string) (map[string]any, error) {
	parts := strings.Split(jws, ".")
	if len(parts) != 3 {
		return nil, errors.New("jws must have 3 parts")
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("decode header: %w", err)
	}
	var header map[string]any
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return nil, fmt.Errorf("parse header: %w", err)
	}
	if header["alg"] != "EdDSA" {
		return nil, fmt.Errorf("unexpected alg: %v", header["alg"])
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode payload: %w", err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("decode signature: %w", err)
	}
	pubBytes, err := base58.Decode(verificationKey)
	if err != nil {
		return nil, fmt.Errorf("decode verification key: %w", err)
	}
	if len(pubBytes) != ed25519.PublicKeySize {
		return nil, errors.New("bad verification key length")
	}
	signingInput := parts[0] + "." + parts[1]
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), []byte(signingInput), sig) {
		return nil, errors.New("signature verification failed")
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		return nil, fmt.Errorf("parse claims: %w", err)
	}
	return claims, nil
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
