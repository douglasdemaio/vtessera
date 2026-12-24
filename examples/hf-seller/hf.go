package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type realHFClient struct {
	token       string
	baseURL     string
	endpointURL string
	http        *http.Client
}

const defaultHFBaseURL = "https://router.huggingface.co"

func NewHFClient(token, baseURL, endpointURL string, httpClient *http.Client) HFClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultHFBaseURL
	}
	return &realHFClient{
		token:       token,
		baseURL:     strings.TrimRight(baseURL, "/"),
		endpointURL: strings.TrimRight(endpointURL, "/"),
		http:        httpClient,
	}
}

func (c *realHFClient) ProviderInfer(ctx context.Context, model string, input json.RawMessage) (json.RawMessage, error) {
	if c.token == "" {
		return nil, errors.New("HF token is required")
	}
	url := c.baseURL + "/models/" + model
	return c.postJSON(ctx, url, input)
}

func (c *realHFClient) WakeEndpoint(ctx context.Context, endpointURL string) error {
	if c.token == "" {
		return errors.New("HF token is required")
	}
	if endpointURL == "" {
		endpointURL = c.endpointURL
	}
	if endpointURL == "" {
		return errors.New("endpoint URL is required")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpointURL, "/"), bytes.NewReader([]byte(`{}`)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 500 {
		return nil
	}
	return fmt.Errorf("wake endpoint: status %d", resp.StatusCode)
}

func (c *realHFClient) WaitEndpointReady(ctx context.Context, endpointURL string, timeout time.Duration, sleep func(time.Duration) error) error {
	if c.token == "" {
		return errors.New("HF token is required")
	}
	if endpointURL == "" {
		endpointURL = c.endpointURL
	}
	if endpointURL == "" {
		return errors.New("endpoint URL is required")
	}
	deadline := time.Now().Add(timeout)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(endpointURL, "/"), nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+c.token)
			resp, doErr := c.http.Do(req)
			if doErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					return nil
				}
				err = fmt.Errorf("status %d", resp.StatusCode)
			} else {
				err = doErr
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("endpoint readiness timeout: %w", err)
		}
		if sleep == nil {
			sleep = func(d time.Duration) error {
				t := time.NewTimer(d)
				defer t.Stop()
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-t.C:
					return nil
				}
			}
		}
		if err := sleep(2 * time.Second); err != nil {
			return err
		}
	}
}

func (c *realHFClient) EndpointInfer(ctx context.Context, endpointURL string, input json.RawMessage) (json.RawMessage, error) {
	if c.token == "" {
		return nil, errors.New("HF token is required")
	}
	if endpointURL == "" {
		endpointURL = c.endpointURL
	}
	if endpointURL == "" {
		return nil, errors.New("endpoint URL is required")
	}
	return c.postJSON(ctx, strings.TrimRight(endpointURL, "/"), input)
}

func (c *realHFClient) postJSON(ctx context.Context, url string, input json.RawMessage) (json.RawMessage, error) {
	body := input
	if len(body) == 0 {
		body = json.RawMessage(`{}`)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("hf response exceeded %d bytes", maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("hf status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return json.RawMessage(raw), nil
}

func stubResult(model string, input json.RawMessage) json.RawMessage {
	sum := sha256.Sum256(input)
	out := map[string]any{
		"model":       model,
		"stub":        true,
		"echo":        json.RawMessage(input),
		"inputSHA256": hex.EncodeToString(sum[:8]),
	}
	b, _ := json.Marshal(out)
	return json.RawMessage(b)
}

func fulfil(ctx context.Context, hf HFClient, model Model, input json.RawMessage, wakeTimeout time.Duration, sleep func(time.Duration) error) (json.RawMessage, error) {
	if hf == nil {
		return nil, errors.New("HF client is nil")
	}
	if model.EndpointBacked {
		if err := hf.WakeEndpoint(ctx, ""); err != nil {
			return nil, fmt.Errorf("wake endpoint for %s: %w", model.Model, err)
		}
		if err := hf.WaitEndpointReady(ctx, "", wakeTimeout, sleep); err != nil {
			return nil, fmt.Errorf("endpoint readiness timeout for %s: %w", model.Model, err)
		}
		out, err := hf.EndpointInfer(ctx, "", input)
		if err != nil {
			return nil, fmt.Errorf("endpoint infer %s: %w", model.Model, err)
		}
		return out, nil
	}
	out, err := hf.ProviderInfer(ctx, model.Model, input)
	if err != nil {
		return nil, fmt.Errorf("provider infer %s: %w", model.Model, err)
	}
	return out, nil
}
