package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mr-tron/base58"
)

type TaskRequest struct {
	TradeID        string    `json:"tradeId"`
	OfferID        string    `json:"offerId"`
	BuyerSignature string    `json:"buyerSignature"`
	RouteTask      RouteTask `json:"routeTask,omitempty"`
}

type RouteTask struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	ID      string          `json:"id"`
	Params  RouteTaskParams `json:"params"`
}

type RouteTaskParams struct {
	Message RouteTaskMessage `json:"message"`
}

type RouteTaskMessage struct {
	Role             string            `json:"role"`
	Kind             string            `json:"kind"`
	TaskID           string            `json:"taskId"`
	ContextID        string            `json:"contextId"`
	TargetCapability string            `json:"targetCapability"`
	Payload          *RouteTaskPayload `json:"payload,omitempty"`
}

type RouteTaskPayload struct {
	Input json.RawMessage `json:"input,omitempty"`
}

func taskSignatureMessage(intent, tradeID, offerID string) string {
	return fmt.Sprintf("vtessera/task/v1\nintent:%s\ntrade:%s\noffer:%s", intent, tradeID, offerID)
}

func parseTaskRequestBody(r *http.Request, requireRoute bool) (TaskRequest, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxResponseBytes+1))
	if err != nil {
		return TaskRequest{}, fmt.Errorf("read body: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return TaskRequest{}, errors.New("request body too large")
	}
	dec := json.NewDecoder(bytesReader(raw))
	dec.DisallowUnknownFields()
	var req TaskRequest
	if err := dec.Decode(&req); err != nil {
		return TaskRequest{}, fmt.Errorf("decode body: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err == nil {
		return TaskRequest{}, errors.New("trailing data in body")
	} else if err != io.EOF {
		return TaskRequest{}, fmt.Errorf("trailing data in body: %w", err)
	}
	req.TradeID = strings.TrimSpace(req.TradeID)
	req.OfferID = strings.TrimSpace(req.OfferID)
	req.BuyerSignature = strings.TrimSpace(req.BuyerSignature)
	if req.TradeID == "" || req.OfferID == "" || req.BuyerSignature == "" {
		return TaskRequest{}, errors.New("tradeId, offerId, and buyerSignature are required")
	}
	if requireRoute {
		rt, err := parseRouteTask(req.RouteTask)
		if err != nil {
			return TaskRequest{}, err
		}
		req.RouteTask = rt
	}
	return req, nil
}

func parseRouteTask(rt RouteTask) (RouteTask, error) {
	if rt.JSONRPC != "2.0" || rt.Method != "message" {
		return RouteTask{}, errors.New("routeTask must be a JSON-RPC 2.0 message")
	}
	msg := rt.Params.Message
	if msg.Role != "agent" || msg.Kind != "task" {
		return RouteTask{}, errors.New("routeTask message must have role agent and kind task")
	}
	if strings.TrimSpace(rt.ID) == "" || strings.TrimSpace(msg.TaskID) == "" || strings.TrimSpace(msg.ContextID) == "" {
		return RouteTask{}, errors.New("routeTask id, taskId, and contextId are required")
	}
	cap, err := normalizeCapability(msg.TargetCapability)
	if err != nil {
		return RouteTask{}, fmt.Errorf("routeTask targetCapability: %w", err)
	}
	rt.Params.Message.TargetCapability = cap
	return rt, nil
}

func normalizeCapability(v string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(v))
	if err := validateCapability(n); err != nil {
		return "", err
	}
	return n, nil
}

func bytesReader(b []byte) *strings.Reader { return strings.NewReader(string(b)) }

func (s *seller) handleAccept(w http.ResponseWriter, r *http.Request) {
	req, err := parseTaskRequestBody(r, false)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	trade, binding, err := s.verifyTradeBinding(ctx, req, "accept", "negotiating")
	if err != nil {
		writeRefusal(w, err)
		return
	}
	_ = binding
	_ = trade
	if err := s.Client.AcceptTrade(ctx, req.TradeID); err != nil {
		writeRefusal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"accepted": true, "tradeId": req.TradeID, "offerId": req.OfferID})
}

func (s *seller) handleTask(w http.ResponseWriter, r *http.Request) {
	req, err := parseTaskRequestBody(r, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx := r.Context()
	trade, binding, err := s.verifyTask(ctx, req)
	if err != nil {
		writeRefusal(w, err)
		return
	}
	release, err := s.claimTask(req.TradeID)
	if err != nil {
		writeRefusal(w, err)
		return
	}
	model, ok := s.modelForBinding(binding)
	if !ok {
		release(false)
		writeErr(w, http.StatusConflict, "model is no longer available")
		return
	}
	input := json.RawMessage(`{}`)
	if req.RouteTask.Params.Message.Payload != nil && len(req.RouteTask.Params.Message.Payload.Input) > 0 {
		input = req.RouteTask.Params.Message.Payload.Input
	}
	var result json.RawMessage
	if s.Config.Stub {
		result = stubResult(model.Model, input)
	} else {
		if s.HF == nil {
			release(false)
			writeErr(w, http.StatusInternalServerError, "HF client is not configured")
			return
		}
		result, err = fulfil(ctx, s.HF, model, input, s.Config.WakeTimeout, func(d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		})
		if err != nil {
			release(false)
			writeErr(w, http.StatusBadGateway, "fulfilment failed: "+err.Error())
			return
		}
	}
	recorded, err := s.Client.RecordTrade(ctx, req.TradeID)
	if err != nil {
		release(false)
		writeRefusal(w, err)
		return
	}
	release(true)
	_ = trade
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"tradeId": req.TradeID,
		"offerId": req.OfferID,
		"result":  result,
		"trade":   recorded.Trade,
		"receipt": recorded.Receipt,
		"tessera": recorded.Tessera,
	})
}

func (s *seller) verifyTask(ctx context.Context, req TaskRequest) (Trade, offerBinding, error) {
	trade, binding, err := s.verifyTradeBinding(ctx, req, "task", "accepted")
	if err != nil {
		return Trade{}, offerBinding{}, err
	}
	model, ok := s.modelForBinding(binding)
	if !ok {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusConflict, msg: "model is no longer available"}
	}
	wantCap, err := normalizeCapability(model.Capability)
	if err != nil {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusConflict, msg: "model capability is invalid"}
	}
	if req.RouteTask.Params.Message.TargetCapability != wantCap {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusConflict, msg: "target capability does not match offer"}
	}
	return trade, binding, nil
}

func (s *seller) modelForBinding(b offerBinding) (Model, bool) {
	for _, m := range s.Catalog.Active(s.Config.Stub) {
		if m.Model == b.Model {
			return m, true
		}
	}
	return Model{}, false
}

type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

func (s *seller) verifyTradeBinding(ctx context.Context, req TaskRequest, intent string, wantState string) (Trade, offerBinding, error) {
	binding, ok := s.bindingForOffer(req.OfferID)
	if !ok {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusForbidden, msg: "offer is not issued by this seller"}
	}
	trade, err := s.Client.GetTrade(ctx, req.TradeID)
	if err != nil {
		return Trade{}, offerBinding{}, err
	}
	if trade.SellerAgentID != s.AgentID {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusForbidden, msg: "trade seller does not match"}
	}
	if trade.OfferID != req.OfferID {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusForbidden, msg: "trade offer does not match"}
	}
	if trade.Amount != binding.Amount || trade.Mint != binding.Mint || binding.Mint != usdcMint {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusForbidden, msg: "trade terms do not match offer"}
	}
	if trade.State != wantState {
		return Trade{}, offerBinding{}, &httpError{status: http.StatusConflict, msg: "trade is in state " + trade.State}
	}
	if err := s.verifyBuyerSignature(ctx, trade.BuyerAgentID, intent, req); err != nil {
		return Trade{}, offerBinding{}, err
	}
	return trade, binding, nil
}

func (s *seller) verifyBuyerSignature(ctx context.Context, buyerAgentID, intent string, req TaskRequest) error {
	card, err := s.Client.GetAgent(ctx, buyerAgentID)
	if err != nil {
		return &httpError{status: http.StatusForbidden, msg: "buyer identity could not be verified"}
	}
	pubBytes, err := base58.Decode(card.PublicKey)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return &httpError{status: http.StatusForbidden, msg: "buyer identity could not be verified"}
	}
	sig, err := base64.StdEncoding.DecodeString(req.BuyerSignature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return &httpError{status: http.StatusForbidden, msg: "buyer signature is invalid"}
	}
	msg := taskSignatureMessage(intent, req.TradeID, req.OfferID)
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), []byte(msg), sig) {
		return &httpError{status: http.StatusForbidden, msg: "buyer signature is invalid"}
	}
	return nil
}

func (s *seller) claimTask(tradeID string) (func(bool), error) {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.done[tradeID] {
		return nil, &httpError{status: http.StatusConflict, msg: "trade already completed"}
	}
	if s.inFlight[tradeID] {
		return nil, &httpError{status: http.StatusConflict, msg: "trade is already in flight"}
	}
	s.inFlight[tradeID] = true
	return func(done bool) {
		s.taskMu.Lock()
		defer s.taskMu.Unlock()
		delete(s.inFlight, tradeID)
		if done {
			s.done[tradeID] = true
		}
	}, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeRefusal(w http.ResponseWriter, err error) {
	var he *httpError
	if errors.As(err, &he) {
		writeErr(w, he.status, he.msg)
		return
	}
	var refused *Refused
	if errors.As(err, &refused) {
		status := http.StatusBadGateway
		switch refused.Status {
		case http.StatusNotFound:
			status = http.StatusNotFound
		case http.StatusConflict:
			status = http.StatusConflict
		case http.StatusUnauthorized, http.StatusForbidden:
			status = http.StatusForbidden
		case http.StatusBadRequest:
			status = http.StatusBadRequest
		}
		msg := refused.Message
		if msg == "" {
			msg = "marketplace refusal"
		}
		writeErr(w, status, msg)
		return
	}
	writeErr(w, http.StatusBadGateway, err.Error())
}
