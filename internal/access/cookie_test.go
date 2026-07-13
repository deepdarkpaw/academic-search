package access_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"academic-search/internal/access"
	"academic-search/internal/apperr"
)

func TestParseCookieHeaderValid(t *testing.T) {
	t.Parallel()
	cookies, err := access.ParseCookieHeader("session=abc123; token=xyz")
	if err != nil {
		t.Fatalf("ParseCookieHeader: %v", err)
	}
	if len(cookies) != 2 {
		t.Fatalf("len=%d", len(cookies))
	}
	if cookies[0].Name != "session" || cookies[0].Value != "abc123" {
		t.Fatalf("first=%+v", cookies[0])
	}
	if cookies[1].Name != "token" || cookies[1].Value != "xyz" {
		t.Fatalf("second=%+v", cookies[1])
	}
}

func TestParseCookieHeaderRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "crlf", raw: "a=b\r\nSet-Cookie: evil=1"},
		{name: "nul", raw: "a=b\x00c=d"},
		{name: "no cookies", raw: "   "},
		{name: "malformed", raw: "not-a-cookie"},
		{name: "set-cookie path", raw: "session=abc; Path=/"},
		{name: "set-cookie secure", raw: "session=abc; Secure=true"},
		{name: "oversize", raw: "a=" + strings.Repeat("x", 64<<10)},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := access.ParseCookieHeader(tc.raw)
			if err == nil {
				t.Fatal("expected error")
			}
			if apperr.CodeOf(err) != apperr.CodeInvalidArgument {
				t.Fatalf("code=%q err=%v", apperr.CodeOf(err), err)
			}
		})
	}
}

func TestApplyCookieHeaderValid(t *testing.T) {
	t.Parallel()
	req, err := http.NewRequest(http.MethodGet, "https://ieeexplore.ieee.org:443/stamp/stamp.jsp", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw := "session=abc; path_attr_not_parsed_as_setcookie=1"
	if err := access.ApplyCookieHeader(req, raw, "ieeexplore.ieee.org:443"); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if got := req.Header.Get("Cookie"); got != raw {
		t.Fatalf("Cookie header=%q want exact raw", got)
	}
}

func TestApplyCookieHeaderHostCaseInsensitive(t *testing.T) {
	t.Parallel()
	req, err := http.NewRequest(http.MethodGet, "https://Example.COM/path", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := access.ApplyCookieHeader(req, "a=1", "example.com"); err != nil {
		t.Fatalf("case fold: %v", err)
	}
}

func TestApplyCookieHeaderRejects(t *testing.T) {
	t.Parallel()

	mk := func(rawURL string) *http.Request {
		u, err := url.Parse(rawURL)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{Method: http.MethodGet, URL: u, Header: make(http.Header)}
	}

	cases := []struct {
		name        string
		req         *http.Request
		raw         string
		allowedHost string
		code        apperr.Code
	}{
		{
			name:        "nil request",
			req:         nil,
			raw:         "a=1",
			allowedHost: "example.com",
			code:        apperr.CodeInvalidArgument,
		},
		{
			name:        "empty allowed host",
			req:         mk("https://example.com/"),
			raw:         "a=1",
			allowedHost: "",
			code:        apperr.CodeInvalidArgument,
		},
		{
			name:        "cross host",
			req:         mk("https://evil.com/"),
			raw:         "a=1",
			allowedHost: "example.com",
			code:        apperr.CodePolicyDenied,
		},
		{
			name:        "port mismatch",
			req:         mk("https://example.com:8443/"),
			raw:         "a=1",
			allowedHost: "example.com",
			code:        apperr.CodePolicyDenied,
		},
		{
			name:        "userinfo",
			req:         mk("https://user:pass@example.com/"),
			raw:         "a=1",
			allowedHost: "example.com",
			code:        apperr.CodePolicyDenied,
		},
		{
			name:        "non http scheme",
			req:         mk("ftp://example.com/"),
			raw:         "a=1",
			allowedHost: "example.com",
			code:        apperr.CodePolicyDenied,
		},
		{
			name:        "malformed cookie",
			req:         mk("https://example.com/"),
			raw:         "not-a-cookie",
			allowedHost: "example.com",
			code:        apperr.CodeInvalidArgument,
		},
		{
			name:        "crlf cookie",
			req:         mk("https://example.com/"),
			raw:         "a=1\r\nb=2",
			allowedHost: "example.com",
			code:        apperr.CodeInvalidArgument,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := access.ApplyCookieHeader(tc.req, tc.raw, tc.allowedHost)
			if err == nil {
				t.Fatal("expected error")
			}
			if apperr.CodeOf(err) != tc.code {
				t.Fatalf("code=%q want %q err=%v", apperr.CodeOf(err), tc.code, err)
			}
			if tc.req != nil && tc.req.Header.Get("Cookie") != "" {
				t.Fatal("Cookie header must not be set on failure")
			}
		})
	}
}
