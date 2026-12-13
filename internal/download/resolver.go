package download

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"academic-search/internal/apperr"
)

type lookupFunc func(context.Context, string) ([]net.IPAddr, error)

type networkPolicy struct {
	allowPrivate bool
	system       lookupFunc
	doh          lookupFunc
}

var syntheticRange = netip.MustParsePrefix("198.18.0.0/15")

func newNetworkPolicy(cfg Config) (networkPolicy, error) {
	policy := networkPolicy{allowPrivate: cfg.AllowPrivateNetworks, system: net.DefaultResolver.LookupIPAddr}
	endpoint := strings.TrimSpace(cfg.DoHURL)
	if endpoint == "" {
		return policy, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return networkPolicy{}, apperr.New(apperr.CodeInvalidArgument, "download.doh_url must be an HTTPS DNS-JSON endpoint without credentials, query or fragment")
	}
	// Only the operator can select this trust anchor. Do not forward requests
	// to redirects, and never send the paper path, credentials or query string.
	client := &http.Client{Timeout: 6 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	policy.doh = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return lookupDNSJSON(ctx, client, *u, host)
	}
	return policy, nil
}

// resolve never returns a synthetic or private address. Only an all-Fake-IP
// answer for a hostname is eligible for re-resolution, not a literal or a
// mixed answer. Defer the explicit DNS query until the actual socket dial.
func (p networkPolicy) resolve(ctx context.Context, host string, dial bool) ([]net.IPAddr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return publicAddresses([]net.IPAddr{{IP: addr.AsSlice()}})
	}
	addresses, err := p.system(ctx, host)
	if err != nil {
		return nil, apperr.Wrap(apperr.CodeProviderUnavailable, "resolve candidate host", err)
	}
	synthetic := len(addresses) > 0
	for _, address := range addresses {
		ip, ok := netip.AddrFromSlice(address.IP)
		if !ok || !syntheticRange.Contains(ip.Unmap()) {
			synthetic = false
			break
		}
	}
	if synthetic {
		if p.doh == nil {
			return nil, apperr.New(apperr.CodeSyntheticDNS, "DNS returned a synthetic address")
		}
		if !dial {
			return nil, nil
		}
		addresses, err = p.doh(ctx, host)
		if err != nil {
			return nil, apperr.Wrap(apperr.CodeProviderUnavailable, "resolve public download host via DNS-over-HTTPS", err)
		}
	}
	return publicAddresses(addresses)
}

func publicAddresses(addresses []net.IPAddr) ([]net.IPAddr, error) {
	if len(addresses) == 0 {
		return nil, apperr.New(apperr.CodeProviderUnavailable, "candidate host has no addresses")
	}
	for _, address := range addresses {
		if !isPublicIP(address.IP) {
			return nil, apperr.New(apperr.CodePolicyDenied, "candidate URL resolves to a non-public address")
		}
	}
	return addresses, nil
}

func lookupDNSJSON(ctx context.Context, client *http.Client, endpoint url.URL, host string) ([]net.IPAddr, error) {
	endpoint.RawQuery = url.Values{"name": {host}, "type": {"A"}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var result struct {
		Status int
		TC     bool
		Answer []struct {
			Type int
			Data string
		}
	}
	const maxResponse = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if resp.StatusCode != http.StatusOK || err != nil || len(body) > maxResponse || json.Unmarshal(body, &result) != nil || result.Status != 0 || result.TC {
		return nil, apperr.New(apperr.CodeProviderUnavailable, "invalid DNS-JSON response")
	}
	var addresses []net.IPAddr
	for _, rr := range result.Answer {
		if rr.Type == 1 {
			addresses = append(addresses, net.IPAddr{IP: net.ParseIP(rr.Data).To4()})
		}
	}
	return addresses, nil
}
