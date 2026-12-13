// Package htmlx provides bounded HTML parsing for publisher adapters.
package htmlx

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/PuerkitoBio/goquery"
)

const DefaultMaxBytes int64 = 8 << 20

// Metadata is a case-insensitive multi-value HTML meta index.
type Metadata map[string][]string

// ReadBounded reads at most maxBytes and rejects oversized responses.
func ReadBounded(reader io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read HTML response: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("HTML response exceeds %d bytes", maxBytes)
	}
	return data, nil
}

// ParseDocument parses one HTML document.
func ParseDocument(data []byte) (*goquery.Document, error) {
	document, err := goquery.NewDocumentFromReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("parse HTML response: %w", err)
	}
	return document, nil
}

// ParseMetadata indexes meta tags by name or property.
func ParseMetadata(data []byte) (Metadata, error) {
	document, err := ParseDocument(data)
	if err != nil {
		return nil, err
	}
	return DocumentMetadata(document), nil
}

// DocumentMetadata indexes metadata without parsing a document a second time.
func DocumentMetadata(document *goquery.Document) Metadata {
	metadata := make(Metadata)
	document.Find("meta").Each(func(_ int, selection *goquery.Selection) {
		key, ok := selection.Attr("name")
		if !ok || strings.TrimSpace(key) == "" {
			key, ok = selection.Attr("property")
		}
		if !ok {
			return
		}
		value, ok := selection.Attr("content")
		if !ok {
			return
		}
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			return
		}
		metadata[key] = append(metadata[key], value)
	})
	return metadata
}

// First returns the first non-empty value for the first matching key.
func (m Metadata) First(keys ...string) string {
	for _, key := range keys {
		for _, value := range m[strings.ToLower(strings.TrimSpace(key))] {
			if value = strings.TrimSpace(value); value != "" {
				return value
			}
		}
	}
	return ""
}

// All returns a defensive copy of all non-empty values for key.
func (m Metadata) All(key string) []string {
	values := m[strings.ToLower(strings.TrimSpace(key))]
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// IsChallengePage identifies known WAF, bot-manager, and CAPTCHA marker pages.
func IsChallengePage(data []byte) bool {
	lower := strings.ToLower(string(data))
	markers := []string{
		"access verification",
		"security verification",
		"captcha",
		"bot-manager-challenge",
		"acw_sc__v2",
		"aliyun-waf-challenge",
		"请求过于频繁",
		"验证码",
	}
	for _, marker := range markers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// ResolveURL resolves ref against baseURL and requires an HTTP(S) result.
func ResolveURL(baseURL, ref string) (string, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("parse base URL: %w", err)
	}
	reference, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", fmt.Errorf("parse URL reference: %w", err)
	}
	resolved := base.ResolveReference(reference)
	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return "", fmt.Errorf("resolved URL must use http or https")
	}
	if resolved.Host == "" {
		return "", fmt.Errorf("resolved URL requires a host")
	}
	return resolved.String(), nil
}
