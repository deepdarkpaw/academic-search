// Package httpx provides bounded HTTP helpers for provider adapters.
package httpx

import (
	"context"
	"encoding/json"
	"encoding/xml"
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
	return c.decode(request, func(r io.Reader) error {
		decoder := json.NewDecoder(r)
		if err := decoder.Decode(output); err != nil {
			return err
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			if err == nil {
				return fmt.Errorf("trailing JSON value")
			}
			return err
		}
		return nil
	})
}

// DoXML executes request and decodes one bounded XML document.
func (c *Client) DoXML(request *http.Request, output any) error {
	request.Header.Set("Accept", "application/atom+xml, application/xml, text/xml")
	return c.decode(request, func(r io.Reader) error {
		decoder := xml.NewDecoder(r)
		if err := decoder.Decode(output); err != nil {
			return err
		}
		for {
			token, err := decoder.Token()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			switch v := token.(type) {
			case xml.Comment, xml.ProcInst:
				continue
			case xml.CharData:
				if strings.TrimSpace(string(v)) == "" {
					continue
				}
			}
			return fmt.Errorf("trailing XML content")
		}
	})
}

func (c *Client) decode(request *http.Request, decodeBody func(io.Reader) error) error {
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("send provider request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return &StatusError{
			StatusCode: response.StatusCode,
			Status:     response.Status,
			RetryAfter: response.Header.Get("Retry-After"),
			Body:       strings.TrimSpace(string(body)),
		}
	}
	reader := &io.LimitedReader{R: response.Body, N: c.maxBodyBytes + 1}
	if err := decodeBody(reader); err != nil {
		return fmt.Errorf("decode provider response: %w", err)
	}
	if reader.N == 0 {
		return fmt.Errorf("decode provider response: response exceeds %d bytes", c.maxBodyBytes)
	}
	return nil
}
