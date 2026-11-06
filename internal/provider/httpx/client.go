// Package httpx provides bounded HTTP helpers for provider adapters.
package httpx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const defaultMaxResponseBytes int64 = 16 << 20

// Client builds provider requests and decodes bounded JSON responses.
type Client struct {
	baseURL      *url.URL
	httpClient   *http.Client
	userAgent    string
	maxBodyBytes int64
}

// StatusError represents a non-success upstream response.
type StatusError struct {
	StatusCode int
	Status     string
	RetryAfter string
	Body       string
}

func (e *StatusError) Error() string {
	if e.Body == "" {
		return fmt.Sprintf("upstream returned %s", e.Status)
	}
	return fmt.Sprintf("upstream returned %s: %s", e.Status, e.Body)
}

// New creates a bounded provider HTTP client.
func New(baseURL string, client *http.Client, userAgent string) (*Client, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse provider base URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("provider base URL must use http or https")
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("provider base URL requires a host")
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &Client{
		baseURL:      parsed,
		httpClient:   client,
		userAgent:    strings.TrimSpace(userAgent),
		maxBodyBytes: defaultMaxResponseBytes,
	}, nil
}

// NewRequest builds a request relative to the configured base URL.
func (c *Client) NewRequest(ctx context.Context, method, path string, query url.Values) (*http.Request, error) {
	return c.NewRequestWithHeaders(ctx, method, path, query, nil)
}

// NewRequestWithHeaders builds a request and applies extra headers after defaults.
func (c *Client) NewRequestWithHeaders(ctx context.Context, method, path string, query url.Values, headers http.Header) (*http.Request, error) {
	relative, err := url.Parse(path)
	if err != nil {
		return nil, fmt.Errorf("parse provider path: %w", err)
	}
	requestURL := c.baseURL.ResolveReference(relative)
	requestURL.RawQuery = query.Encode()
	request, err := http.NewRequestWithContext(ctx, method, requestURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	if c.userAgent != "" {
		request.Header.Set("User-Agent", c.userAgent)
	}
	request.Header.Set("Accept", "application/json")
	for key, values := range headers {
		for _, value := range values {
			request.Header.Add(key, value)
		}
	}
	return request, nil
}

// DoJSON executes request and strictly decodes one bounded JSON document.
func (c *Client) DoJSON(request *http.Request, output any) error {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("send provider request: %w", err)
	}
	defer response.Body.Close()

	reader := io.LimitReader(response.Body, c.maxBodyBytes+1)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, readErr := io.ReadAll(io.LimitReader(reader, 4096))
		if readErr != nil {
			body = nil
		}
		return &StatusError{
			StatusCode: response.StatusCode,
			Status:     response.Status,
			RetryAfter: response.Header.Get("Retry-After"),
			Body:       strings.TrimSpace(string(body)),
		}
	}

	decoder := json.NewDecoder(reader)
	if err := decoder.Decode(output); err != nil {
		return fmt.Errorf("decode provider response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode provider response: trailing JSON value")
		}
		return fmt.Errorf("decode provider response: %w", err)
	}
	return nil
}
