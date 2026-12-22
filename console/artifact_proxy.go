package console

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"time"
)

var errPrivateOrigin = errors.New("non-public artifact origin")

// Only dial a checked IPv4 literal. This also excludes translation and tunnel
// prefixes and prevents a second DNS lookup between validation and connection.
func proxyTransport() *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, errors.New("no IPv4 address for artifact origin")
			}
			for _, ip := range ips {
				if !publicIPv4(ip.Unmap()) {
					return nil, errPrivateOrigin
				}
			}
			var dialer net.Dialer
			return dialer.DialContext(ctx, "tcp4", net.JoinHostPort(ips[0].Unmap().String(), port))
		},
		DisableCompression:     true,
		TLSHandshakeTimeout:    5 * time.Second,
		MaxResponseHeaderBytes: 32 << 10,
		IdleConnTimeout:        time.Minute,
	}
}

// These special-use addresses can pass Go's global unicast and private checks.
var reservedIPv4 = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
}

func publicIPv4(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, prefix := range reservedIPv4 {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// Transport errors can contain sensitive request paths and upstream data.
func proxyFailure(err error) string {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var network net.Error
	switch {
	case errors.Is(err, errPrivateOrigin):
		return "non_public_address"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &cert):
		return "certificate"
	case errors.As(err, &network) && network.Timeout():
		return "timeout"
	default:
		return "transport"
	}
}

func (a *Artifacts) proxy(w http.ResponseWriter, r *http.Request, origin, name string) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	target := url.URL{Scheme: "https", Host: a.origins[origin], Path: "/" + name}
	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), nil)
	if err != nil {
		http.Error(w, "Invalid path.", http.StatusBadRequest)
		return
	}
	// One round trip, with no browser headers, cookies, query or redirect handling.
	req.Header.Set("Accept-Encoding", "identity")
	res, err := a.transport.RoundTrip(req)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("Artifact origin request failed", "origin", origin, "reason", proxyFailure(err))
		}
		http.Error(w, "Artifact origin unavailable.", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		http.NotFound(w, r)
		return
	}
	if res.StatusCode != http.StatusOK || res.ContentLength > maxSiteBytes || res.Header.Get("Content-Encoding") != "" {
		slog.Warn("Rejected artifact response", "origin", origin, "status", res.StatusCode, "bytes", res.ContentLength)
		http.Error(w, "Invalid artifact response.", http.StatusBadGateway)
		return
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxSiteBytes+1))
	if err != nil || len(data) > maxSiteBytes {
		slog.Warn("Could not read artifact response", "origin", origin, "bytes", len(data))
		http.Error(w, "Invalid artifact response.", http.StatusBadGateway)
		return
	}
	typ, params, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil {
		typ = "application/octet-stream"
	} else if charset := params["charset"]; charset != "" {
		typ = mime.FormatMediaType(typ, map[string]string{"charset": charset})
	}
	w.Header().Set("Content-Type", typ)
	if r.Method == http.MethodHead {
		if res.ContentLength >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(res.ContentLength, 10))
		}
		return
	}
	w.Write(data)
}
