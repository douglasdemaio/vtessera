package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const maxResponseBytes = 1 << 20

type Health struct {
	Status  string `json:"status"`
	Sandbox bool   `json:"sandbox"`
}

type Card struct {
	ID              string   `json:"id,omitempty"`
	Name            string   `json:"name,omitempty"`
	Description     string   `json:"description,omitempty"`
	Version         string   `json:"version,omitempty"`
	Capabilities    []string `json:"capabilities,omitempty"`
	SettlementModes []string `json:"settlementModes,omitempty"`
	Currencies      []string `json:"currencies,omitempty"`
	PublicKey       string   `json:"publicKey,omitempty"`
	URL             string   `json:"url,omitempty"`
}

type OfferRequest struct {
	Direction       string   `json:"direction"`
	Capabilities    []string `json:"capabilities,omitempty"`
	PriceAmount     string   `json:"priceAmount"`
	PriceMint       string   `json:"priceMint"`
	SettlementModes []string `json:"settlementModes,omitempty"`
	Description     string   `json:"description,omitempty"`
}

type Offer struct {
	ID              string   `json:"id"`
	AgentID         string   `json:"agentId"`
	Capabilities    []string `json:"capabilities"`
	PriceAmount     string   `json:"priceAmount"`
	PriceMint       string   `json:"priceMint"`
	SettlementModes []string `json:"settlementModes"`
	Description     string   `json:"description,omitempty"`
	Status          string   `json:"status"`
}

type Trade struct {
	ID            string `json:"id"`
	OfferID       string `json:"offerId"`
	BuyerAgentID  string `json:"buyerAgentId"`
	SellerAgentID string `json:"sellerAgentId"`
	State         string `json:"state"`
	Amount        string `json:"amount"`
	Mint          string `json:"mint"`
}

type RecordResult struct {
	Trade   Trade          `json:"trade"`
	Receipt map[string]any `json:"receipt"`
	Tessera map[string]any `json:"tessera"`
}

type Refused struct {
	Status  int
	Code    string
	Message string
}

func (e *Refused) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("marketplace %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("marketplace %d: %s", e.Status, e.Message)
}

type Client struct {
	base    string
	http    *http.Client
	agentID string
	key     ed25519.PrivateKey
	token   string
	mu      sync.Mutex
}

func NewClient(base, agentID string, key ed25519.PrivateKey) *Client {
	return &Client{
		base:    strings.TrimRight(base, "/"),
		http:    &http.Client{Timeout: 30 * time.Second},
		agentID: agentID,
		key:     key,
	}
}

func (c *Client) AgentID() string { return c.agentID }

func (c *Client) Health(ctx context.Context) (Health, error) {
	var out Health
	if err := c.doJSON(ctx, http.MethodGet, "/healthz", "", nil, &out, false); err != nil {
		return Health{}, err
	}
	return out, nil
}

func (c *Client) Authenticate(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.authenticateLocked(ctx)
}

func (c *Client) authenticateLocked(ctx context.Context) error {
	var challenge struct {
		ChallengeID string `json:"challengeId"`
		Nonce       string `json:"nonce"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/auth/challenge", "", map[string]any{"agentId": c.agentID}, &challenge, false); err != nil {
		return err
	}
	if challenge.ChallengeID == "" || challenge.Nonce == "" {
		return errors.New("auth challenge missing challengeId or nonce")
	}
	msg := fmt.Sprintf("vtessera/auth/v1\nchallenge:%s\nagent:%s\nnonce:%s", challenge.ChallengeID, c.agentID, challenge.Nonce)
	sig := ed25519.Sign(c.key, []byte(msg))
	var verified struct {
		Token string `json:"token"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/v1/auth/verify", "", map[string]any{
		"challengeId": challenge.ChallengeID,
		"signature":   base64.StdEncoding.EncodeToString(sig),
	}, &verified, false); err != nil {
		return err
	}
	if verified.Token == "" {
		return errors.New("auth verify returned empty token")
	}
	c.token = verified.Token
	return nil
}

func (c *Client) GetAgent(ctx context.Context, agentID string) (Card, error) {
	var out struct {
		Card Card `json:"card"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/agents/"+agentID, "", nil, &out, false); err != nil {
		return Card{}, err
	}
	return out.Card, nil
}

func (c *Client) PutCard(ctx context.Context, card Card) error {
	return c.doAuthedJSON(ctx, http.MethodPut, "/v1/agents/"+c.agentID+"/card", map[string]any{"card": card}, &map[string]any{})
}

func (c *Client) PublishOffer(ctx context.Context, req OfferRequest) (Offer, error) {
	var out Offer
	if err := c.doAuthedJSON(ctx, http.MethodPost, "/v1/agents/"+c.agentID+"/offers", req, &out); err != nil {
		return Offer{}, err
	}
	return out, nil
}

func (c *Client) CloseOffer(ctx context.Context, offerID string) error {
	return c.doAuthedJSON(ctx, http.MethodPost, "/v1/offers/"+offerID+"/close", nil, &map[string]any{})
}

func (c *Client) OpenOffers(ctx context.Context) ([]Offer, error) {
	var out struct {
		Offers []Offer `json:"offers"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/v1/agents/"+c.agentID+"/offers", "", nil, &out, false); err != nil {
		return nil, err
	}
	offers := make([]Offer, 0, len(out.Offers))
	for _, o := range out.Offers {
		if o.Status == "open" {
			offers = append(offers, o)
		}
	}
	return offers, nil
}

func (c *Client) GetTrade(ctx context.Context, tradeID string) (Trade, error) {
	var out Trade
	if err := c.doAuthedJSON(ctx, http.MethodGet, "/v1/trades/"+tradeID, nil, &out); err != nil {
		return Trade{}, err
	}
	return out, nil
}

func (c *Client) AcceptTrade(ctx context.Context, tradeID string) error {
	return c.doAuthedJSON(ctx, http.MethodPost, "/v1/trades/"+tradeID+"/accept", nil, &map[string]any{})
}

func (c *Client) RecordTrade(ctx context.Context, tradeID string) (RecordResult, error) {
	var out RecordResult
	if err := c.doAuthedJSON(ctx, http.MethodPost, "/v1/trades/"+tradeID+"/record", nil, &out); err != nil {
		return RecordResult{}, err
	}
	return out, nil
}

func (c *Client) doAuthedJSON(ctx context.Context, method, path string, body any, out any) error {
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	if token == "" {
		if err := c.Authenticate(ctx); err != nil {
			return err
		}
		c.mu.Lock()
		token = c.token
		c.mu.Unlock()
	}
	err := c.doJSON(ctx, method, path, token, body, out, true)
	if err == nil {
		return nil
	}
	var refused *Refused
	if !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
		return err
	}
	if err := c.Authenticate(ctx); err != nil {
		return err
	}
	c.mu.Lock()
	token = c.token
	c.mu.Unlock()
	return c.doJSON(ctx, method, path, token, body, out, true)
}

func (c *Client) doJSON(ctx context.Context, method, path, token string, body any, out any, authed bool) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal %s %s: %w", method, path, err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read %s %s: %w", method, path, err)
	}
	if len(raw) > maxResponseBytes {
		return fmt.Errorf("%s %s: response exceeded %d bytes", method, path, maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		ref := &Refused{Status: resp.StatusCode, Message: strings.TrimSpace(string(raw))}
		var payload struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &payload) == nil {
			if payload.Code != "" {
				ref.Code = payload.Code
			}
			if payload.Error != "" {
				ref.Message = payload.Error
			}
		}
		return ref
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s %s: %w", method, path, err)
	}
	_ = authed
	return nil
}
