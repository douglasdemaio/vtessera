package main

import "testing"

func TestResolveModeRequiresRealHFOutsideSandbox(t *testing.T) {
	_, err := resolveMode(config{RealHF: false}, Health{Sandbox: false}, Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001"}}}, "", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveModeRejectsStubOnMainnet(t *testing.T) {
	_, err := resolveMode(config{Stub: true, MainnetAck: true}, Health{Sandbox: false}, Catalog{}, "", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveModeRejectsContradiction(t *testing.T) {
	_, err := resolveMode(config{Stub: true, RealHF: true}, Health{Sandbox: true}, Catalog{}, "tok", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveModeRealNeedsToken(t *testing.T) {
	_, err := resolveMode(config{RealHF: true, MainnetAck: true}, Health{Sandbox: false}, Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001"}}}, "", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveModeRealNeedsEndpointForEndpointBackedModel(t *testing.T) {
	_, err := resolveMode(config{RealHF: true, MainnetAck: true}, Health{Sandbox: false}, Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001", EndpointBacked: true}}}, "tok", "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestResolveModeStubAllowedOnlyOnSandbox(t *testing.T) {
	stub, err := resolveMode(config{}, Health{Sandbox: true}, Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001"}}}, "tok", "")
	if err != nil {
		t.Fatalf("resolveMode: %v", err)
	}
	if !stub {
		t.Fatal("expected stub mode")
	}
}

func TestResolveModeRealOK(t *testing.T) {
	stub, err := resolveMode(config{RealHF: true, MainnetAck: true}, Health{Sandbox: false}, Catalog{Models: []Model{{Model: "m", Provider: hfRouterProvider, Capability: "llm:chat", BaseUSD: "0.1", MarkupUSD: "0.0001"}}}, "tok", "")
	if err != nil {
		t.Fatalf("resolveMode: %v", err)
	}
	if stub {
		t.Fatal("expected real mode")
	}
}
