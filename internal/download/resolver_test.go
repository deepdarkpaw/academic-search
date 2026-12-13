package download

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"academic-search/internal/apperr"
)

func fixedLookup(ips ...string) lookupFunc {
	return func(context.Context, string) ([]net.IPAddr, error) {
		var out []net.IPAddr
		for _, ip := range ips {
			out = append(out, net.IPAddr{IP: net.ParseIP(ip)})
		}
		return out, nil
	}
}

func TestSyntheticDNSRequiresOptInAndPinsOnlyPublicAnswers(t *testing.T) {
	p := networkPolicy{system: fixedLookup("198.18.0.92")}
	target, _ := url.Parse("https://arxiv.org/pdf/1706.03762")
	if err := p.validateURL(t.Context(), target); apperr.CodeOf(err) != apperr.CodeSyntheticDNS {
		t.Fatalf("missing synthetic DNS diagnosis: %v", err)
	}
	p.doh = fixedLookup("151.101.3.42")
	got, err := p.resolve(t.Context(), target.Hostname(), true)
	if err != nil || len(got) != 1 || got[0].IP.String() != "151.101.3.42" {
		t.Fatalf("dial addresses=%v err=%v", got, err)
	}
	for _, ip := range []string{"198.18.0.92", "169.254.169.254", "::1", "10.0.0.1", "::ffff:192.168.0.1"} {
		if _, err := p.resolve(t.Context(), ip, true); apperr.CodeOf(err) != apperr.CodePolicyDenied {
			t.Fatalf("literal %s: %v", ip, err)
		}
		p.doh = fixedLookup("1.1.1.1", ip)
		if _, err := p.resolve(t.Context(), target.Hostname(), true); apperr.CodeOf(err) != apperr.CodePolicyDenied {
			t.Fatalf("DNS-JSON answer %s: %v", ip, err)
		}
	}
	p.system = fixedLookup("198.18.0.1", "127.0.0.1")
	p.doh = fixedLookup("1.1.1.1")
	if err := p.validateURL(t.Context(), target); apperr.CodeOf(err) != apperr.CodePolicyDenied {
		t.Fatalf("mixed system answer: %v", err)
	}
}

func TestDoHQueriesOnlyTheHostname(t *testing.T) {
	for _, endpoint := range []string{"http://example.org/resolve", "https://user@example.org/", "https://example.org/?key=secret"} {
		if _, err := newNetworkPolicy(Config{DoHURL: endpoint}); err == nil {
			t.Fatalf("accepted %s", endpoint)
		}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "name=arxiv.org&type=A" || r.Header.Get("Accept") != "application/dns-json" {
			t.Errorf("unexpected request: %v", r.URL)
		}
		_, _ = io.WriteString(w, `{"Status":0,"Answer":[{"type":5,"data":"cdn.example"},{"type":1,"data":"151.101.3.42"}]}`)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ips, err := lookupDNSJSON(t.Context(), srv.Client(), *u, "arxiv.org")
	if err != nil || len(ips) != 1 || ips[0].IP.String() != "151.101.3.42" {
		t.Fatalf("got %v, %v", ips, err)
	}
}
