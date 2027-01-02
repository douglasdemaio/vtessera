package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mr-tron/base58"
)

type fakeMarket struct {
	trade    Trade
	card     Card
	accepts  int
	records  int
	getTrade int
	getAgent int
}

func (f *fakeMarket) Health(context.Context) (Health, error) { return Health{Sandbox: true}, nil }
func (f *fakeMarket) Authenticate(context.Context) error     { return nil }
func (f *fakeMarket) GetAgent(context.Context, string) (Card, error) {
	f.getAgent++
	return f.card, nil
}
func (f *fakeMarket) PutCard(context.Context, Card) error { return nil }
func (f *fakeMarket) PublishOffer(context.Context, OfferRequest) (Offer, error) {
	return Offer{}, nil
}
func (f *fakeMarket) CloseOffer(context.Context, string) error { return nil }
func (f *fakeMarket) OpenOffers(context.Context) ([]Offer, error) {
	return nil, nil
}
func (f *fakeMarket) GetTrade(context.Context, string) (Trade, error) {
	f.getTrade++
	return f.trade, nil
}
func (f *fakeMarket) AcceptTrade(context.Context, string) error {
	f.accepts++
	f.trade.State = "accepted"
	return nil
}
func (f *fakeMarket) RecordTrade(context.Context, string) (RecordResult, error) {
	f.records++
	f.trade.State = "recorded"
	return RecordResult{Trade: f.trade, Receipt: map[string]any{"id": "r1"}, Tessera: map[string]any{"id": "z1"}}, nil
}

type panicHF struct{}

func (panicHF) ProviderInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	panic("ProviderInfer called")
}
func (panicHF) WakeEndpoint(context.Context, string) error { panic("WakeEndpoint called") }
func (panicHF) WaitEndpointReady(context.Context, string, time.Duration, func(time.Duration) error) error {
	panic("WaitEndpointReady called")
}
func (panicHF) EndpointInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	panic("EndpointInfer called")
}

type recordHF struct {
	input json.RawMessage
}

func (r *recordHF) ProviderInfer(_ context.Context, _ string, input json.RawMessage) (json.RawMessage, error) {
	r.input = append(json.RawMessage(nil), input...)
	return json.RawMessage(`{"ok":true}`), nil
}
func (r *recordHF) WakeEndpoint(context.Context, string) error { return nil }
func (r *recordHF) WaitEndpointReady(context.Context, string, time.Duration, func(time.Duration) error) error {
	return nil
}
func (r *recordHF) EndpointInfer(_ context.Context, _ string, input json.RawMessage) (json.RawMessage, error) {
	r.input = append(json.RawMessage(nil), input...)
	return json.RawMessage(`{"ok":true}`), nil
}

func signedTaskRequest(t *testing.T, buyer ed25519.PrivateKey, tradeID, offerID, capability string, input json.RawMessage) TaskRequest {
	t.Helper()
	msg := taskSignatureMessage("task", tradeID, offerID)
	sig := ed25519.Sign(buyer, []byte(msg))
	rt := RouteTask{
		JSONRPC: "2.0",
		Method:  "message",
		ID:      "1",
		Params: RouteTaskParams{
			Message: RouteTaskMessage{
				Role:             "agent",
				Kind:             "task",
				TaskID:           "task-1",
				ContextID:        "ctx-1",
				TargetCapability: capability,
				Payload:          &RouteTaskPayload{Input: input},
			},
		},
	}
	return TaskRequest{TradeID: tradeID, OfferID: offerID, BuyerSignature: base64.StdEncoding.EncodeToString(sig), RouteTask: rt}
}

func TestTaskRecordsOnlyAfterSuccessfulFulfilment(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	buyerPub := base58.Encode(buyerPriv.Public().(ed25519.PublicKey))
	fm := &fakeMarket{
		trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint},
		card:  Card{ID: "buyer-1", PublicKey: buyerPub},
	}
	s := &seller{Client: fm, Config: config{Stub: true}, Catalog: Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.0273", MarkupUSD: "0.0"}}}, Offers: map[string]offerBinding{"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint}}, AgentID: "seller-1", done: map[string]bool{}, inFlight: map[string]bool{}}
	body, _ := json.Marshal(signedTaskRequest(t, buyerPriv, "t1", "o1", "llm:chat", json.RawMessage(`{"prompt":"hi"}`)))
	req := httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleTask(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fm.records != 1 {
		t.Fatalf("records=%d", fm.records)
	}
	if !bytes.Contains(w.Body.Bytes(), []byte(`"tessera"`)) {
		t.Fatalf("body missing tessera: %s", w.Body.String())
	}
}

func TestTaskPassesEnvelopeInputToFulfilment(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	buyerPub := base58.Encode(buyerPriv.Public().(ed25519.PublicKey))
	fm := &fakeMarket{trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint}, card: Card{ID: "buyer-1", PublicKey: buyerPub}}
	hf := &recordHF{}
	s := &seller{Client: fm, Config: config{RealHF: true, Stub: false}, Catalog: Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.0273", MarkupUSD: "0.0"}}}, Offers: map[string]offerBinding{"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint}}, AgentID: "seller-1", HF: hf, done: map[string]bool{}, inFlight: map[string]bool{}}
	body, _ := json.Marshal(signedTaskRequest(t, buyerPriv, "t1", "o1", "llm:chat", json.RawMessage(`{"prompt":"Say hello"}`)))
	req := httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleTask(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if string(hf.input) != `{"prompt":"Say hello"}` {
		t.Fatalf("input=%s", hf.input)
	}
}

func TestStubTaskNeverTouchesHFClient(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	buyerPub := base58.Encode(buyerPriv.Public().(ed25519.PublicKey))
	fm := &fakeMarket{trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint}, card: Card{ID: "buyer-1", PublicKey: buyerPub}}
	s := &seller{Client: fm, Config: config{Stub: true}, Catalog: Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.0273", MarkupUSD: "0.0"}}}, Offers: map[string]offerBinding{"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint}}, AgentID: "seller-1", HF: panicHF{}, done: map[string]bool{}, inFlight: map[string]bool{}}
	body, _ := json.Marshal(signedTaskRequest(t, buyerPriv, "t1", "o1", "llm:chat", json.RawMessage(`{"prompt":"hi"}`)))
	req := httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleTask(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fm.records != 1 {
		t.Fatalf("records=%d", fm.records)
	}
}

func TestAcceptHandoffRefusesBadState(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	buyerPub := base58.Encode(buyerPriv.Public().(ed25519.PublicKey))
	fm := &fakeMarket{trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint}, card: Card{ID: "buyer-1", PublicKey: buyerPub}}
	s := &seller{Client: fm, Config: config{Stub: true}, Catalog: Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.0273", MarkupUSD: "0.0"}}}, Offers: map[string]offerBinding{"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint}}, AgentID: "seller-1", done: map[string]bool{}, inFlight: map[string]bool{}}
	msg := taskSignatureMessage("accept", "t1", "o1")
	sig := ed25519.Sign(buyerPriv, []byte(msg))
	body, _ := json.Marshal(TaskRequest{TradeID: "t1", OfferID: "o1", BuyerSignature: base64.StdEncoding.EncodeToString(sig)})
	req := httptest.NewRequest(http.MethodPost, "/accept", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.handleAccept(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fm.accepts != 0 {
		t.Fatalf("accepts=%d", fm.accepts)
	}
}

type countingHF struct {
	provider int
	wake     int
	wait     int
	endpoint int
	fail     error
}

func (c *countingHF) ProviderInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	c.provider++
	if c.fail != nil {
		return nil, c.fail
	}
	return json.RawMessage(`{"ok":true}`), nil
}
func (c *countingHF) WakeEndpoint(context.Context, string) error {
	c.wake++
	return c.fail
}
func (c *countingHF) WaitEndpointReady(context.Context, string, time.Duration, func(time.Duration) error) error {
	c.wait++
	return c.fail
}
func (c *countingHF) EndpointInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	c.endpoint++
	if c.fail != nil {
		return nil, c.fail
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func testSeller(fm *fakeMarket, hf HFClient, stub bool) *seller {
	return &seller{
		Client:   fm,
		Config:   config{Stub: stub, RealHF: !stub},
		Catalog:  Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.0273", MarkupUSD: "0.0"}}},
		Offers:   map[string]offerBinding{"o1": {Model: "m", Amount: "0.0273", Mint: usdcMint}},
		AgentID:  "seller-1",
		HF:       hf,
		done:     map[string]bool{},
		inFlight: map[string]bool{},
	}
}

func TestTaskRefusesUnacceptedAndMismatchedTradesBeforeAnyHFWork(t *testing.T) {
	pub, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	buyerPubKey := base58.Encode(pub)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	baseTrade := func() Trade {
		return Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint}
	}
	cases := []struct {
		name       string
		trade      func() Trade
		cardPub    string
		signer     ed25519.PrivateKey
		intent     string
		offerID    string
		capability string
		wantStatus int
	}{
		{"proposed trade", func() Trade { tr := baseTrade(); tr.State = "proposed"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusConflict},
		{"negotiating trade", func() Trade { tr := baseTrade(); tr.State = "negotiating"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusConflict},
		{"recorded trade", func() Trade { tr := baseTrade(); tr.State = "recorded"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusConflict},
		{"wrong seller", func() Trade { tr := baseTrade(); tr.SellerAgentID = "seller-2"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusForbidden},
		{"wrong offer", func() Trade { tr := baseTrade(); tr.OfferID = "o2"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusForbidden},
		{"unknown offer", baseTrade, buyerPubKey, buyerPriv, "task", "o-unknown", "llm:chat", http.StatusForbidden},
		{"negotiated lower price", func() Trade { tr := baseTrade(); tr.Amount = "0.0010"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusForbidden},
		{"changed mint", func() Trade { tr := baseTrade(); tr.Mint = "other-mint"; return tr }, buyerPubKey, buyerPriv, "task", "o1", "llm:chat", http.StatusForbidden},
		{"signature from other intent", baseTrade, buyerPubKey, buyerPriv, "accept", "o1", "llm:chat", http.StatusForbidden},
		{"signature from another key", baseTrade, buyerPubKey, otherPriv, "task", "o1", "llm:chat", http.StatusForbidden},
		{"wrong capability", baseTrade, buyerPubKey, buyerPriv, "task", "o1", "code:generate", http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fm := &fakeMarket{trade: tc.trade(), card: Card{ID: "buyer-1", PublicKey: tc.cardPub}}
			hf := &countingHF{}
			s := testSeller(fm, hf, false)
			msg := taskSignatureMessage(tc.intent, "t1", tc.offerID)
			sig := ed25519.Sign(tc.signer, []byte(msg))
			rt := RouteTask{
				JSONRPC: "2.0", Method: "message", ID: "1",
				Params: RouteTaskParams{Message: RouteTaskMessage{
					Role: "agent", Kind: "task", TaskID: "task-1", ContextID: "ctx-1",
					TargetCapability: tc.capability, Payload: &RouteTaskPayload{Input: json.RawMessage(`{"prompt":"hi"}`)},
				}},
			}
			body, _ := json.Marshal(TaskRequest{TradeID: "t1", OfferID: tc.offerID, BuyerSignature: base64.StdEncoding.EncodeToString(sig), RouteTask: rt})
			w := httptest.NewRecorder()
			s.handleTask(w, httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body)))
			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if hf.provider != 0 || hf.wake != 0 || hf.wait != 0 || hf.endpoint != 0 {
				t.Fatalf("HF client was called: %+v", hf)
			}
			if fm.records != 0 {
				t.Fatalf("recorded %d trades on refusal", fm.records)
			}
		})
	}
}

func TestTaskServesOneFulfilmentPerAcceptedTrade(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	fm := &fakeMarket{
		trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint},
		card:  Card{ID: "buyer-1", PublicKey: base58.Encode(buyerPriv.Public().(ed25519.PublicKey))},
	}
	hf := &countingHF{}
	s := testSeller(fm, hf, false)
	body, _ := json.Marshal(signedTaskRequest(t, buyerPriv, "t1", "o1", "llm:chat", json.RawMessage(`{"prompt":"hi"}`)))
	for i, want := range []int{http.StatusOK, http.StatusConflict} {
		w := httptest.NewRecorder()
		s.handleTask(w, httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body)))
		if w.Code != want {
			t.Fatalf("call %d status=%d want=%d body=%s", i, w.Code, want, w.Body.String())
		}
	}
	if hf.provider != 1 || fm.records != 1 {
		t.Fatalf("provider=%d records=%d, want 1 each", hf.provider, fm.records)
	}
}

func TestFailedFulfilmentLeavesTradeAcceptedAndUnrecorded(t *testing.T) {
	_, buyerPriv, _ := ed25519.GenerateKey(rand.Reader)
	fm := &fakeMarket{
		trade: Trade{ID: "t1", OfferID: "o1", BuyerAgentID: "buyer-1", SellerAgentID: "seller-1", State: "accepted", Amount: "0.0273", Mint: usdcMint},
		card:  Card{ID: "buyer-1", PublicKey: base58.Encode(buyerPriv.Public().(ed25519.PublicKey))},
	}
	hf := &countingHF{fail: errors.New("upstream unavailable")}
	s := testSeller(fm, hf, false)
	body, _ := json.Marshal(signedTaskRequest(t, buyerPriv, "t1", "o1", "llm:chat", json.RawMessage(`{"prompt":"hi"}`)))
	w := httptest.NewRecorder()
	s.handleTask(w, httptest.NewRequest(http.MethodPost, "/task", bytes.NewReader(body)))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fm.records != 0 || fm.trade.State != "accepted" {
		t.Fatalf("records=%d state=%s", fm.records, fm.trade.State)
	}
}
