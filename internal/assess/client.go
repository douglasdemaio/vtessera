package assess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultAPIURL is Hugging Face Inference Providers' OpenAI-compatible chat
	// endpoint (https://huggingface.co/docs/inference-providers/index).
	DefaultAPIURL = "https://router.huggingface.co/v1/chat/completions"
	DefaultHost   = "router.huggingface.co"
)

// Completion is one graded-attempt response. RawOutput is untrusted text.
type Completion struct {
	RawOutput        string
	ModelReported    string
	PromptTokens     int64
	CompletionTokens int64
	HasUsage         bool
	LatencyMs        int64
}

// HFClient calls the OpenAI-compatible chat endpoint with strict controls.
type HFClient struct {
	APIURL           string
	Token            string
	HTTPClient       *http.Client
	RatePerProvider  float64
	MaxResponseBytes int64
	RetryDelay       time.Duration

	mu       sync.Mutex
	limiters map[string]*providerLimiter
}

type providerLimiter struct {
	mu   sync.Mutex
	next time.Time
}

// NewLiveClient builds the only client the CLI uses for --live. It refuses any
// host other than the official router and never follows redirects.
func NewLiveClient(token string) (*HFClient, error) {
	if token == "" {
		return nil, fmt.Errorf("HF_TOKEN is required for --live")
	}
	c := &HFClient{
		APIURL:           DefaultAPIURL,
		Token:            token,
		HTTPClient:       &http.Client{Timeout: 30 * time.Second},
		RatePerProvider:  2,
		MaxResponseBytes: 1 << 20,
		RetryDelay:       time.Second,
	}
	if err := c.checkURL(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *HFClient) checkURL() error {
	u, err := url.Parse(c.APIURL)
	if err != nil {
		return err
	}
	if u.Scheme != "https" || u.Host != DefaultHost {
		return fmt.Errorf("live API must be https://%s, got %q", DefaultHost, c.APIURL)
	}
	return nil
}

// Complete makes one request, retrying once on 429 or 5xx. All failures become
// "error" outcomes in the runner, never "fail", and never contain the token.
func (c *HFClient) Complete(ctx context.Context, s Subject, prompt string) (Completion, error) {
	if err := c.checkURL(); err != nil {
		return Completion{}, err
	}
	if c.HTTPClient == nil {
		return Completion{}, fmt.Errorf("HTTP client is required")
	}
	maxOut, err := s.MaxOutputTokens()
	if err != nil {
		return Completion{}, err
	}
	params := make(map[string]json.RawMessage, len(s.Params)+3)
	for k, v := range s.Params {
		params[k] = v
	}
	params["model"], _ = json.Marshal(s.PinnedModel())
	params["messages"], _ = json.Marshal([]map[string]string{{"role": "user", "content": prompt}})
	params["stream"] = json.RawMessage("false")
	body, err := json.Marshal(params)
	if err != nil {
		return Completion{}, fmt.Errorf("encode request: %w", err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		if err := c.waitForProvider(ctx, s.Provider); err != nil {
			return Completion{}, err
		}
		start := time.Now()
		result, retryable, err := c.doOnce(ctx, body, maxOut)
		if err == nil {
			result.LatencyMs = time.Since(start).Milliseconds()
			return result, nil
		}
		if !retryable || attempt == 1 {
			return Completion{}, err
		}
		delay := c.RetryDelay
		if delay <= 0 {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return Completion{}, ctx.Err()
		case <-time.After(delay):
		}
	}
	return Completion{}, fmt.Errorf("request exhausted retries")
}

func (c *HFClient) doOnce(ctx context.Context, body []byte, maxOut int) (Completion, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.APIURL, bytes.NewReader(body))
	if err != nil {
		return Completion{}, false, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")

	client := *c.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return Completion{}, false, fmt.Errorf("transport failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return Completion{}, true, fmt.Errorf("API answered %d", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return Completion{}, false, fmt.Errorf("API answered %d", resp.StatusCode)
	}
	limit := c.MaxResponseBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return Completion{}, false, fmt.Errorf("read response failed")
	}
	if int64(len(raw)) > limit {
		return Completion{}, false, fmt.Errorf("response exceeded %d bytes", limit)
	}
	var parsed struct {
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Completion{}, false, fmt.Errorf("response JSON invalid")
	}
	if len(parsed.Choices) == 0 {
		return Completion{}, false, fmt.Errorf("response had no choices")
	}
	out := Completion{
		RawOutput:     parsed.Choices[0].Message.Content,
		ModelReported: strings.TrimSpace(parsed.Model),
	}
	if parsed.Usage != nil {
		out.HasUsage = true
		out.PromptTokens = parsed.Usage.PromptTokens
		out.CompletionTokens = parsed.Usage.CompletionTokens
	}
	return out, false, nil
}

func (c *HFClient) waitForProvider(ctx context.Context, provider string) error {
	rate := c.RatePerProvider
	if rate <= 0 {
		return nil
	}
	c.mu.Lock()
	if c.limiters == nil {
		c.limiters = make(map[string]*providerLimiter)
	}
	l := c.limiters[provider]
	if l == nil {
		l = &providerLimiter{}
		c.limiters[provider] = l
	}
	c.mu.Unlock()

	interval := time.Duration(float64(time.Second) / rate)
	l.mu.Lock()
	now := time.Now()
	if now.Before(l.next) {
		wait := l.next.Sub(now)
		l.next = l.next.Add(interval)
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return errors.New("rate limit wait cancelled")
		case <-time.After(wait):
			return nil
		}
	}
	l.next = now.Add(interval)
	l.mu.Unlock()
	return nil
}
