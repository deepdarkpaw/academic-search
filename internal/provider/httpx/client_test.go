package httpx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDoJSONAndHeaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "academic-search/test" {
			t.Fatalf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "academic-search/test")
	if err != nil {
		t.Fatal(err)
	}
	request, err := client.NewRequest(context.Background(), http.MethodGet, "/works", nil)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		OK bool `json:"ok"`
	}
	if err := client.DoJSON(request, &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK {
		t.Fatal("response was not decoded")
	}
}

func TestDoXMLRejectsTrailingElementsAndOversize(t *testing.T) {
	for _, payload := range []string{"<feed/><feed/>", "<feed>1234567890</feed>", "<feed>", "<feed/>        "} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(payload))
		}))
		client, _ := New(srv.URL, srv.Client(), "")
		client.maxBodyBytes = 14
		req, _ := client.NewRequest(t.Context(), http.MethodGet, "/", nil)
		if err := client.DoXML(req, &struct{}{}); err == nil {
			t.Errorf("accepted %q", payload)
		}
		srv.Close()
	}
}

func TestDoJSONStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}))
	defer server.Close()

	client, err := New(server.URL, server.Client(), "")
	if err != nil {
		t.Fatal(err)
	}
	request, _ := client.NewRequest(context.Background(), http.MethodGet, "/", nil)
	err = client.DoJSON(request, &struct{}{})
	var statusErr *StatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != 429 || statusErr.RetryAfter != "5" {
		t.Fatalf("unexpected error: %#v", err)
	}
}
