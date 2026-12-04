package llm

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// A CUSTOM provider's base URL is user input, and the worker runs inside AWS
// next to the ECS credentials endpoint (169.254.170.2). Checking the URL once
// when it is saved is not enough — DNS can change after — so the check runs
// on every connection, against the address actually dialled.

var errPrivateAddress = errors.New("the custom AI endpoint resolves to a private address, which is not allowed")

func publicAddress(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can reach IPv4 private space
}

func safeHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil || !publicAddress(ip) {
				return errPrivateAddress
			}
			return nil
		},
	}
	transport := &http.Transport{
		// No proxy: a proxy would make the dialled address the proxy's.
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	return &http.Client{
		Transport: transport,
		// A redirect could leave https; the dial check still applies, but
		// refusing redirects outright keeps the key off other hosts.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("the custom AI endpoint tried to redirect, which is not allowed")
		},
	}
}

// checkBaseURL mirrors src/lib/ai/endpoint.ts for values already in the
// database, in case one predates a rule.
func checkBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("the custom AI base URL %q is not valid", raw)
	}
	if u.Scheme != "https" {
		return "", errors.New("the custom AI base URL must use https")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the custom AI base URL cannot carry credentials, a query or a fragment")
	}
	return strings.TrimRight(u.String(), "/"), nil
}
