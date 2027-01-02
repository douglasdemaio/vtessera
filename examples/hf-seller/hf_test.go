package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type scriptHF struct {
	calls   []string
	readyAt int
	ready   int
	failAt  string
}

func (s *scriptHF) record(name string) error {
	s.calls = append(s.calls, name)
	if s.failAt == name {
		return errors.New("hf failure at " + name)
	}
	return nil
}

func (s *scriptHF) ProviderInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	if err := s.record("provider"); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"ok":true,"path":"provider"}`), nil
}
func (s *scriptHF) WakeEndpoint(context.Context, string) error { return s.record("wake") }
func (s *scriptHF) WaitEndpointReady(_ context.Context, _ string, _ time.Duration, sleep func(time.Duration) error) error {
	for s.ready < s.readyAt {
		s.ready++
		if err := s.record("wait"); err != nil {
			return err
		}
		if sleep != nil {
			if err := sleep(2 * time.Second); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *scriptHF) EndpointInfer(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	if err := s.record("endpoint"); err != nil {
		return nil, err
	}
	return json.RawMessage(`{"ok":true,"path":"endpoint"}`), nil
}

func TestFulfilWakesEndpointOnlyForEndpointBackedModels(t *testing.T) {
	cases := []struct {
		name     string
		model    Model
		wantCall []string
	}{
		{"provider model", Model{Model: "m", EndpointBacked: false}, []string{"provider"}},
		{"endpoint model", Model{Model: "m", EndpointBacked: true}, []string{"wake", "wait", "endpoint"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hf := &scriptHF{readyAt: 1}
			out, err := fulfil(context.Background(), hf, tc.model, json.RawMessage(`{"prompt":"hi"}`), time.Second, nil)
			if err != nil {
				t.Fatalf("fulfil: %v", err)
			}
			if strings.Join(hf.calls, ",") != strings.Join(tc.wantCall, ",") {
				t.Fatalf("calls=%v want=%v", hf.calls, tc.wantCall)
			}
			if !strings.Contains(string(out), `"ok":true`) {
				t.Fatalf("out=%s", out)
			}
		})
	}
}

func TestFulfilNeverFallsBackToAnotherModel(t *testing.T) {
	for _, at := range []string{"wake", "wait", "endpoint"} {
		t.Run(at, func(t *testing.T) {
			hf := &scriptHF{readyAt: 1, failAt: at}
			_, err := fulfil(context.Background(), hf, Model{Model: "m", EndpointBacked: true}, json.RawMessage(`{}`), time.Second, nil)
			if err == nil {
				t.Fatal("expected error")
			}
			for _, c := range hf.calls {
				if c == "provider" {
					t.Fatalf("fell back to provider after %s: %v", at, hf.calls)
				}
			}
		})
	}
}

func TestFulfilStopsWhenWakeTimeoutExpires(t *testing.T) {
	hf := &scriptHF{readyAt: 100}
	sleeps := 0
	sleep := func(time.Duration) error {
		sleeps++
		if sleeps >= 2 {
			return errors.New("wake timeout")
		}
		return nil
	}
	_, err := fulfil(context.Background(), hf, Model{Model: "m", EndpointBacked: true}, json.RawMessage(`{}`), time.Second, sleep)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if hf.ready != sleeps {
		t.Fatalf("waits=%d sleeps=%d", hf.ready, sleeps)
	}
	for _, c := range hf.calls {
		if c == "endpoint" || c == "provider" {
			t.Fatalf("called %s after wake timeout: %v", c, hf.calls)
		}
	}
}
