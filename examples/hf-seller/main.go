package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type vtesseraClient interface {
	Health(context.Context) (Health, error)
	Authenticate(context.Context) error
	GetAgent(context.Context, string) (Card, error)
	PutCard(context.Context, Card) error
	PublishOffer(context.Context, OfferRequest) (Offer, error)
	CloseOffer(context.Context, string) error
	OpenOffers(context.Context) ([]Offer, error)
	GetTrade(context.Context, string) (Trade, error)
	AcceptTrade(context.Context, string) error
	RecordTrade(context.Context, string) (RecordResult, error)
}

type HFClient interface {
	ProviderInfer(context.Context, string, json.RawMessage) (json.RawMessage, error)
	WakeEndpoint(context.Context, string) error
	WaitEndpointReady(context.Context, string, time.Duration, func(time.Duration) error) error
	EndpointInfer(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

type config struct {
	BaseURL       string
	CatalogPath   string
	KeyPath       string
	OffersPath    string
	Addr          string
	PublicTaskURL string
	Stub          bool
	RealHF        bool
	MainnetAck    bool
	Republish     time.Duration
	WakeTimeout   time.Duration
}

type seller struct {
	Client   vtesseraClient
	Config   config
	Catalog  Catalog
	Offers   map[string]offerBinding
	AgentID  string
	HF       HFClient
	done     map[string]bool
	inFlight map[string]bool
	ready    bool
	taskMu   sync.Mutex
	mu       sync.Mutex
}

func loadConfig(args []string) (config, error) {
	fs := flag.NewFlagSet("hf-seller", flag.ContinueOnError)
	cfg := config{}
	fs.StringVar(&cfg.BaseURL, "base-url", envOr("VTESSERA_BASE_URL", "https://vtessera.fly.dev"), "marketplace base URL")
	fs.StringVar(&cfg.CatalogPath, "catalog", "examples/hf-seller/models.json", "model catalog JSON path")
	fs.StringVar(&cfg.KeyPath, "key", envOr("HF_SELLER_KEY_FILE", "/tmp/hf-seller-key.json"), "seller key file path")
	fs.StringVar(&cfg.OffersPath, "offers", envOr("HF_SELLER_OFFERS_FILE", "/tmp/hf-seller-offers.json"), "published offers index path")
	fs.StringVar(&cfg.Addr, "addr", "127.0.0.1:8099", "listen address")
	fs.StringVar(&cfg.PublicTaskURL, "public-task-url", os.Getenv("SELLER_PUBLIC_URL"), "public HTTPS task URL advertised in the card")
	fs.BoolVar(&cfg.Stub, "stub", false, "serve deterministic stub output (sandbox only)")
	fs.BoolVar(&cfg.RealHF, "real-hf", false, "call real Hugging Face inference")
	fs.BoolVar(&cfg.MainnetAck, "mainnet-ack", false, "acknowledge that a non-sandbox marketplace is real")
	fs.DurationVar(&cfg.Republish, "republish", 10*time.Minute, "republish interval (0 disables periodic refresh)")
	fs.DurationVar(&cfg.WakeTimeout, "wake-timeout", 120*time.Second, "timeout for waking a dedicated endpoint")
	if cfg.WakeTimeout <= 0 {
		return config{}, errors.New("wake-timeout must be positive")
	}
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.BaseURL == "" {
		return config{}, errors.New("base-url is required")
	}
	if cfg.CatalogPath == "" || cfg.KeyPath == "" || cfg.OffersPath == "" {
		return config{}, errors.New("catalog, key, and offers paths are required")
	}
	return cfg, nil
}

func resolveMode(cfg config, health Health, catalog Catalog, hfToken, endpointURL string) (stub bool, err error) {
	if cfg.Stub && cfg.RealHF {
		return false, errors.New("--stub and --real-hf contradict")
	}
	effectiveStub := cfg.Stub || !cfg.RealHF
	if !health.Sandbox && effectiveStub {
		if cfg.Stub {
			return false, errors.New("--stub is only allowed against a sandbox marketplace")
		}
		return false, errors.New("refusing to run against non-sandbox marketplace without --real-hf (stub output would be fraud)")
	}
	if !health.Sandbox && !cfg.MainnetAck {
		return false, errors.New("non-sandbox marketplace requires --mainnet-ack=true")
	}
	if cfg.RealHF && hfToken == "" {
		return false, errors.New("--real-hf requires HF_TOKEN")
	}
	endpointBacked := 0
	for _, m := range catalog.Models {
		if m.EndpointBacked {
			endpointBacked++
		}
	}
	if cfg.RealHF && endpointBacked > 1 {
		return false, errors.New("catalog has more than one endpoint-backed model but only one HF_ENDPOINT_URL is supported")
	}
	if cfg.RealHF && endpointBacked > 0 && strings.TrimSpace(endpointURL) == "" {
		return false, errors.New("endpoint-backed model requires HF_ENDPOINT_URL")
	}
	if effectiveStub {
		if health.Sandbox {
			return true, nil
		}
		return false, errors.New("stub mode is not allowed on non-sandbox marketplace")
	}
	if cfg.RealHF && hfToken != "" {
		return false, nil
	}
	return false, errors.New("unable to resolve mode")
}

func cardURL(cfg config, health Health) (string, error) {
	u := strings.TrimSpace(cfg.PublicTaskURL)
	if u == "" {
		return "", errors.New("public-task-url (or SELLER_PUBLIC_URL) is required")
	}
	isHTTPS := strings.HasPrefix(u, "https://")
	isHTTP := strings.HasPrefix(u, "http://")
	if !isHTTPS && !isHTTP {
		return "", errors.New("public-task-url must be http or https")
	}
	host := u
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	host = strings.SplitN(host, "/", 2)[0]
	host = strings.Trim(host, "[]")
	lower := strings.ToLower(host)
	local := lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") || lower == "127.0.0.1" || lower == "::1"
	if !health.Sandbox {
		if !isHTTPS {
			return "", errors.New("public-task-url must be https on a non-sandbox marketplace")
		}
		if local {
			return "", errors.New("public-task-url must not be local on a non-sandbox marketplace")
		}
	}
	if isHTTP && !local && !health.Sandbox {
		return "", errors.New("public-task-url must be https on a non-sandbox marketplace")
	}
	return strings.TrimRight(u, "/"), nil
}

func (s *seller) bindingForOffer(offerID string) (offerBinding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.Offers[offerID]
	return b, ok
}

func (s *seller) setBinding(offerID string, b offerBinding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Offers == nil {
		s.Offers = map[string]offerBinding{}
	}
	s.Offers[offerID] = b
	return SaveOfferIndex(s.Config.OffersPath, s.Offers)
}

func (s *seller) publishCatalog(ctx context.Context) error {
	for _, m := range s.Catalog.Active(s.Config.Stub || !s.Config.RealHF) {
		price, err := m.PriceUSD()
		if err != nil {
			return err
		}
		offer, err := s.Client.PublishOffer(ctx, OfferRequest{
			Direction:       "ask",
			Capabilities:    []string{m.Capability},
			PriceAmount:     price,
			PriceMint:       usdcMint,
			SettlementModes: []string{"offchain"},
			Description:     "HF inference " + m.Model + " (" + m.Capability + ")",
		})
		if err != nil {
			return fmt.Errorf("publish offer for %s: %w", m.Model, err)
		}
		if err := s.setBinding(offer.ID, offerBinding{Model: m.Model, Amount: price, Mint: usdcMint}); err != nil {
			return err
		}
		log.Printf("published offer %s model=%s capability=%s price=%s", offer.ID, m.Model, m.Capability, price)
	}
	return nil
}

func (s *seller) refreshOffers(ctx context.Context) error {
	open, err := s.Client.OpenOffers(ctx)
	if err != nil {
		return err
	}
	openByModel := map[string]Offer{}
	for _, o := range open {
		// Only consider offers whose description matches our format and whose binding is known.
		b, ok := s.bindingForOffer(o.ID)
		if ok {
			openByModel[b.Model] = o
			continue
		}
		// Unknown-but-open offer: close it only if it looks like ours? conservative: ignore.
		_ = o
	}
	for _, m := range s.Catalog.Active(s.Config.Stub || !s.Config.RealHF) {
		if _, ok := openByModel[m.Model]; ok {
			continue
		}
		price, err := m.PriceUSD()
		if err != nil {
			return err
		}
		offer, err := s.Client.PublishOffer(ctx, OfferRequest{
			Direction:       "ask",
			Capabilities:    []string{m.Capability},
			PriceAmount:     price,
			PriceMint:       usdcMint,
			SettlementModes: []string{"offchain"},
			Description:     "HF inference " + m.Model + " (" + m.Capability + ")",
		})
		if err != nil {
			return fmt.Errorf("publish offer for %s: %w", m.Model, err)
		}
		if err := s.setBinding(offer.ID, offerBinding{Model: m.Model, Amount: price, Mint: usdcMint}); err != nil {
			return err
		}
		log.Printf("republished offer %s model=%s", offer.ID, m.Model)
	}
	return nil
}

func (s *seller) mux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		ready := s.ready
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      ready,
			"agentId": s.AgentID,
			"stub":    s.Config.Stub,
		})
	})
	mux.HandleFunc("POST /accept", s.handleAccept)
	mux.HandleFunc("POST /task", s.handleTask)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "hf-seller", "agentId": s.AgentID})
	})
	return mux
}

func run(ctx context.Context, args []string) error {
	cfg, err := loadConfig(args)
	if err != nil {
		return err
	}
	catalog, err := LoadCatalog(cfg.CatalogPath)
	if err != nil {
		return err
	}
	agentID, priv, pub, err := LoadOrCreateKey(cfg.KeyPath)
	if err != nil {
		return err
	}
	offers, err := LoadOfferIndex(cfg.OffersPath)
	if err != nil {
		return err
	}
	client := NewClient(cfg.BaseURL, agentID, priv)
	health, err := client.Health(ctx)
	if err != nil {
		return fmt.Errorf("health: %w", err)
	}
	stub, err := resolveMode(cfg, health, catalog, os.Getenv("HF_TOKEN"), os.Getenv("HF_ENDPOINT_URL"))
	if err != nil {
		return err
	}
	cfg.Stub = stub
	if stub {
		log.Printf("mode=stub sandbox=%v (real HF disabled)", health.Sandbox)
	} else {
		log.Printf("mode=real-hf sandbox=%v", health.Sandbox)
	}
	publicURL, err := cardURL(cfg, health)
	if err != nil {
		return err
	}
	s := &seller{Client: client, Config: cfg, Catalog: catalog, Offers: offers, AgentID: agentID, done: map[string]bool{}, inFlight: map[string]bool{}}
	if !stub {
		s.HF = NewHFClient(os.Getenv("HF_TOKEN"), os.Getenv("HF_BASE_URL"), os.Getenv("HF_ENDPOINT_URL"), &http.Client{Timeout: cfg.WakeTimeout + 60*time.Second})
	}
	if err := client.Authenticate(ctx); err != nil {
		return fmt.Errorf("authenticate: %w", err)
	}
	caps := map[string]struct{}{}
	for _, m := range catalog.Active(stub) {
		caps[m.Capability] = struct{}{}
	}
	capList := make([]string, 0, len(caps))
	for c := range caps {
		capList = append(capList, c)
	}
	sort.Strings(capList)
	card := Card{ID: agentID, Name: "hf-seller", Description: "Sells fixed-price Hugging Face inference.", Version: "0.1.0", Capabilities: capList, SettlementModes: []string{"offchain"}, Currencies: []string{usdcMint}, PublicKey: pub, URL: publicURL}
	if err := client.PutCard(ctx, card); err != nil {
		return fmt.Errorf("put card: %w", err)
	}
	// No WriteTimeout: a fulfilment that wakes an endpoint may legitimately run
	// longer than a fixed server write deadline. The buyer's --timeout bounds
	// the call from the other side.
	srv := &http.Server{Addr: cfg.Addr, Handler: s.mux(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: cfg.WakeTimeout}
	errCh := make(chan error, 1)
	go func() { errCh <- srv.ListenAndServe() }()

	if err := s.publishCatalog(ctx); err != nil {
		_ = srv.Close()
		return err
	}
	s.mu.Lock()
	s.ready = true
	s.mu.Unlock()
	if cfg.Republish > 0 {
		go func() {
			ticker := time.NewTicker(cfg.Republish)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := s.refreshOffers(ctx); err != nil {
						log.Printf("offer refresh failed: %v", err)
					}
				}
			}
		}()
	}
	log.Printf("hf-seller agent=%s ready on %s", agentID, cfg.Addr)
	err = <-errCh
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
