package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func testSeller(t *testing.T, mux *http.ServeMux) *seller {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &seller{
		base:   srv.URL,
		id:     "agent",
		key:    ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)),
		client: srv.Client(),
	}
}

// A session that has lapsed must not fail the trade: the first authenticated
// call is refused, the seller re-authenticates, and the call succeeds.
func TestCallAuthedReauthenticatesWhenSessionLapses(t *testing.T) {
	var verifies, accepts int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/auth/challenge", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"challengeId": "c", "nonce": "n"})
	})
	mux.HandleFunc("/v1/auth/verify", func(w http.ResponseWriter, r *http.Request) {
		token := "expired"
		if atomic.AddInt64(&verifies, 1) > 1 {
			token = "fresh"
		}
		writeJSON(w, http.StatusOK, map[string]any{"token": token})
	})
	mux.HandleFunc("/v1/trades/t1/accept", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&accepts, 1)
		if r.Header.Get("authorization") == "Bearer expired" {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "token is expired"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
	})

	s := testSeller(t, mux)
	if err := s.authenticate(); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	out, err := s.callAuthed("/v1/trades/t1/accept", map[string]any{}, "POST")
	if err != nil {
		t.Fatalf("callAuthed after expiry: %v", err)
	}
	if out["accepted"] != true {
		t.Fatalf("accepted = %v, want true", out["accepted"])
	}
	if got := atomic.LoadInt64(&verifies); got != 2 {
		t.Fatalf("auth verifies = %d, want 2 (one initial, one renewal)", got)
	}
	if got := atomic.LoadInt64(&accepts); got != 2 {
		t.Fatalf("accept attempts = %d, want 2 (refused then retried)", got)
	}
}

// Only a 401 is a session lapse. Any other refusal must be returned as-is; a
// blanket retry would re-authenticate on a validation error and hide it.
func TestCallAuthedDoesNotRetryOtherRefusals(t *testing.T) {
	var verifies int64
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/auth/challenge", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"challengeId": "c", "nonce": "n"})
	})
	mux.HandleFunc("/v1/auth/verify", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&verifies, 1)
		writeJSON(w, http.StatusOK, map[string]any{"token": "tok"})
	})
	mux.HandleFunc("/v1/trades/t1/accept", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "trade is not open"})
	})

	s := testSeller(t, mux)
	if err := s.authenticate(); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if _, err := s.callAuthed("/v1/trades/t1/accept", map[string]any{}, "POST"); err == nil {
		t.Fatal("callAuthed succeeded on a 409, want the refusal")
	}
	if got := atomic.LoadInt64(&verifies); got != 1 {
		t.Fatalf("auth verifies = %d, want 1 (no renewal on a non-401)", got)
	}
}

func TestExtractTradeIDReadsSupportedTaskEnvelopes(t *testing.T) {
	tests := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "top level",
			body: map[string]any{"tradeId": "t-top"},
			want: "t-top",
		},
		{
			name: "nested task message",
			body: map[string]any{"params": map[string]any{"message": map[string]any{"payload": map[string]any{"tradeId": "t-nested"}}}},
			want: "t-nested",
		},
		{
			name: "top level takes precedence",
			body: map[string]any{
				"tradeId": "t-top",
				"params":  map[string]any{"message": map[string]any{"payload": map[string]any{"tradeId": "t-nested"}}},
			},
			want: "t-top",
		},
		{
			name: "invalid top level falls back to nested",
			body: map[string]any{
				"tradeId": 42,
				"params":  map[string]any{"message": map[string]any{"payload": map[string]any{"tradeId": "t-nested"}}},
			},
			want: "t-nested",
		},
		{
			name: "missing trade ID",
			body: map[string]any{"params": map[string]any{}},
			want: "",
		},
		{
			name: "malformed nested message",
			body: map[string]any{"params": map[string]any{"message": "not an object"}},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := extractTradeID(tt.body); got != tt.want {
				t.Fatalf("extractTradeID() = %q, want %q", got, tt.want)
			}
		})
	}
}

// The reference seller returns a placeholder rather than doing the work, so
// everything a buyer sees before and after paying has to say so.
func TestDemoSellerLabelsItselfAsADemo(t *testing.T) {
	var card, offer map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/auth/challenge", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"challengeId": "c", "nonce": "n"})
	})
	mux.HandleFunc("/v1/auth/verify", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"token": "tok"})
	})
	mux.HandleFunc("/v1/agents/agent/card", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&card)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("/v1/agents/agent/offers", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&offer)
		writeJSON(w, http.StatusOK, map[string]any{"id": "o1"})
	})
	mux.HandleFunc("/v1/trades/t1/accept", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"accepted": true})
	})

	s := testSeller(t, mux)
	s.capability = "code:explain"
	s.price = "0.10"
	if err := s.publishCard(); err != nil {
		t.Fatalf("publishCard: %v", err)
	}
	if err := s.publishOffer(); err != nil {
		t.Fatalf("publishOffer: %v", err)
	}
	publishedCard, _ := card["card"].(map[string]any)
	if !strings.Contains(strings.ToLower(fmt.Sprint(publishedCard["name"])), "demo") ||
		!strings.Contains(strings.ToLower(fmt.Sprint(publishedCard["description"])), "placeholder") {
		t.Errorf("published card does not label itself as a demo: %v", publishedCard)
	}
	if !strings.Contains(strings.ToUpper(fmt.Sprint(offer["description"])), "DEMO") {
		t.Errorf("published offer does not label itself as a demo: %v", offer)
	}

	rec := httptest.NewRecorder()
	s.mux().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/task", bytes.NewBufferString(`{"tradeId":"t1"}`)))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	result, _ := out["result"].(string)
	if !strings.Contains(result, "DEMO placeholder") || !strings.Contains(result, "no code was explained") {
		t.Errorf("task result does not say it is a placeholder: %q", result)
	}
}
