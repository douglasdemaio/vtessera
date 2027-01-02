package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mr-tron/base58"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return NewClient(srv.URL, "agent-1", priv), srv
}

func readJSONBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 {
		return map[string]any{}
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode body %q: %v", raw, err)
	}
	return out
}

func TestAuthenticateSignsTheExactMarketplaceMessage(t *testing.T) {
	var verifyBody map[string]any
	var pub ed25519.PublicKey
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			body := readJSONBody(t, r)
			if body["agentId"] != "agent-1" {
				t.Fatalf("challenge agentId = %v", body["agentId"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			verifyBody = readJSONBody(t, r)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	})
	pub = c.key.Public().(ed25519.PublicKey)
	if err := c.Authenticate(context.Background()); err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if verifyBody["challengeId"] != "c1" {
		t.Fatalf("verify challengeId = %v", verifyBody["challengeId"])
	}
	if _, ok := verifyBody["agentId"]; ok {
		t.Fatalf("verify body must not include agentId: %v", verifyBody)
	}
	if _, ok := verifyBody["nonce"]; ok {
		t.Fatalf("verify body must not include nonce: %v", verifyBody)
	}
	sig, err := base64.StdEncoding.DecodeString(verifyBody["signature"].(string))
	if err != nil {
		t.Fatal(err)
	}
	msg := "vtessera/auth/v1\nchallenge:c1\nagent:agent-1\nnonce:n1"
	if !ed25519.Verify(pub, []byte(msg), sig) {
		t.Fatalf("signature did not verify expected message")
	}
}

func TestClientPublishesCardAndOfferOnOwnAgentPath(t *testing.T) {
	var cardPath, offerPath string
	var cardBody, offerBody map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		case "/v1/agents/agent-1/card":
			cardPath = r.URL.Path
			cardBody = readJSONBody(t, r)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		case "/v1/agents/agent-1/offers":
			if r.Method == http.MethodPost {
				offerPath = r.URL.Path
				offerBody = readJSONBody(t, r)
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "o1", "agentId": "agent-1", "capabilities": []string{"llm:chat"}, "status": "open"})
				return
			}
			t.Fatalf("unexpected method %s", r.Method)
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	})
	if err := c.PutCard(context.Background(), Card{ID: "agent-1", Name: "seller", Capabilities: []string{"llm:chat"}, SettlementModes: []string{"offchain"}, Currencies: []string{usdcMint}, PublicKey: "pk"}); err != nil {
		t.Fatalf("PutCard: %v", err)
	}
	offer, err := c.PublishOffer(context.Background(), OfferRequest{Direction: "ask", Capabilities: []string{"llm:chat"}, PriceAmount: "0.0273", PriceMint: usdcMint, SettlementModes: []string{"offchain"}, Description: "m"})
	if err != nil {
		t.Fatalf("PublishOffer: %v", err)
	}
	if cardPath != "/v1/agents/agent-1/card" {
		t.Fatalf("card path = %q", cardPath)
	}
	if _, ok := cardBody["card"]; !ok {
		t.Fatalf("card body missing wrapper: %v", cardBody)
	}
	if offerPath != "/v1/agents/agent-1/offers" {
		t.Fatalf("offer path = %q", offerPath)
	}
	if offerBody["priceAmount"] != "0.0273" {
		t.Fatalf("offer body = %v", offerBody)
	}
	caps, _ := offerBody["capabilities"].([]any)
	if len(caps) != 1 || caps[0] != "llm:chat" {
		t.Fatalf("offer caps = %v", offerBody["capabilities"])
	}
	if offerBody["direction"] != "ask" {
		t.Fatalf("offer direction = %v", offerBody["direction"])
	}
	if offer.ID != "o1" {
		t.Fatalf("offer.ID = %q", offer.ID)
	}
}

func TestClientListsAndClosesOwnOpenOffers(t *testing.T) {
	var closePath, closeAuth string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		case "/v1/agents/agent-1/offers":
			_ = json.NewEncoder(w).Encode(map[string]any{"offers": []map[string]any{
				{"id": "o-open", "agentId": "agent-1", "capabilities": []string{"llm:chat"}, "priceAmount": "0.0273", "priceMint": usdcMint, "settlementModes": []string{"offchain"}, "description": "m", "status": "open"},
				{"id": "o-closed", "agentId": "agent-1", "capabilities": []string{"llm:chat"}, "status": "closed"},
			}})
		case "/v1/offers/o-open/close":
			closePath = r.URL.Path
			closeAuth = r.Header.Get("Authorization")
			_ = json.NewEncoder(w).Encode(map[string]any{"offer": map[string]any{"id": "o-open", "status": "closed"}})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	offers, err := c.OpenOffers(context.Background())
	if err != nil {
		t.Fatalf("OpenOffers: %v", err)
	}
	if len(offers) != 1 || offers[0].ID != "o-open" {
		t.Fatalf("offers = %+v", offers)
	}
	if err := c.CloseOffer(context.Background(), "o-open"); err != nil {
		t.Fatalf("CloseOffer: %v", err)
	}
	if closePath != "/v1/offers/o-open/close" {
		t.Fatalf("close path = %q", closePath)
	}
	if closeAuth != "Bearer tok-1" {
		t.Fatalf("close auth = %q", closeAuth)
	}
}

func TestClientReadsBuyerPublicKeyFromPublicCard(t *testing.T) {
	var gotAuth string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path != "/v1/agents/buyer-1" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "buyer-1", "card": map[string]any{"publicKey": "BuyerPubKey58"}})
	})
	card, err := c.GetAgent(context.Background(), "buyer-1")
	if err != nil {
		t.Fatalf("GetAgent: %v", err)
	}
	if card.PublicKey != "BuyerPubKey58" {
		t.Fatalf("publicKey = %q", card.PublicKey)
	}
	if gotAuth != "" {
		t.Fatalf("public endpoint should not send auth, got %q", gotAuth)
	}
}

func TestClientDecodesTradeAmountAndMint(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		case "/v1/trades/t1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "t1", "offerId": "o1", "buyerAgentId": "buyer-1", "sellerAgentId": "agent-1", "state": "open", "amount": "0.0273", "mint": usdcMint})
		default:
			t.Fatalf("unexpected %s", r.URL.Path)
		}
	})
	tr, err := c.GetTrade(context.Background(), "t1")
	if err != nil {
		t.Fatalf("GetTrade: %v", err)
	}
	if tr.Amount != "0.0273" || tr.Mint != usdcMint {
		t.Fatalf("trade = %+v", tr)
	}
}

func TestClientReadsAndTransitionsTrades(t *testing.T) {
	var seen []string
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		default:
			seen = append(seen, r.Method+" "+r.URL.Path)
			if strings.HasSuffix(r.URL.Path, "/record") {
				_ = json.NewEncoder(w).Encode(map[string]any{"trade": map[string]any{"id": "t1", "state": "recorded", "amount": "0.0273", "mint": usdcMint}, "receipt": map[string]any{"id": "r1"}, "tessera": map[string]any{"id": "z1"}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "t1", "state": "accepted", "amount": "0.0273", "mint": usdcMint})
		}
	})
	if _, err := c.GetTrade(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if err := c.AcceptTrade(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	res, err := c.RecordTrade(context.Background(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Receipt["id"] != "r1" || res.Tessera["id"] != "z1" {
		t.Fatalf("record result = %+v", res)
	}
	want := []string{"GET /v1/trades/t1", "POST /v1/trades/t1/accept", "POST /v1/trades/t1/record"}
	if strings.Join(seen, ",") != strings.Join(want, ",") {
		t.Fatalf("seen = %v", seen)
	}
}

func TestClientPreservesRefusalCodeAndRetriesOnceAfter401(t *testing.T) {
	var authedCalls atomic.Int32
	var authCalls atomic.Int32
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			authCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-" + string(rune('0'+authCalls.Load()))})
		case "/v1/trades/t1/accept":
			n := authedCalls.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "SESSION_EXPIRED", "error": "expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "t1", "state": "accepted"})
		case "/v1/trades/t2/accept":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "SPEND_CAP_EXCEEDED", "error": "cap"})
		default:
			t.Fatalf("unexpected %s", r.URL.Path)
		}
	})
	if err := c.AcceptTrade(context.Background(), "t1"); err != nil {
		t.Fatalf("AcceptTrade retry: %v", err)
	}
	if authCalls.Load() != 2 {
		t.Fatalf("auth calls = %d, want 2", authCalls.Load())
	}
	err := c.AcceptTrade(context.Background(), "t2")
	var refused *Refused
	if !errors.As(err, &refused) {
		t.Fatalf("err = %T %v, want *Refused", err, err)
	}
	if refused.Code != "SPEND_CAP_EXCEEDED" || refused.Status != http.StatusConflict {
		t.Fatalf("refused = %+v", refused)
	}
}

func TestClientRefusesOversizedResponseBody(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/challenge":
			_ = json.NewEncoder(w).Encode(map[string]any{"challengeId": "c1", "nonce": "n1"})
		case "/v1/auth/verify":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "tok-1"})
		case "/v1/trades/t1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"trade":{"id":"`))
			_, _ = io.Copy(w, io.LimitReader(strings.NewReader(strings.Repeat("x", (1<<20)+10)), (1<<20)+10))
		default:
			t.Fatalf("unexpected %s", r.URL.Path)
		}
	})
	_, err := c.GetTrade(context.Background(), "t1")
	if err == nil {
		t.Fatal("expected error for oversized response")
	}
}

// ensure base58 is used in at least one place to keep import meaningful in tests? no.
var _ = base58.Encode
