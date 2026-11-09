// Package safehttp builds HTTP clients for calling user-supplied URLs
// (webhooks). Console users choose those URLs, so by default the client
// refuses to connect to loopback, private, link-local (cloud metadata) and
// other non-public addresses — checked on the resolved IP at dial time, so
// DNS tricks and redirects can't reach them either.
package safehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

// ErrBlocked is returned for a connection to a non-public address.
var ErrBlocked = errors.New("webhook address is not public (set IMC_WEBHOOK_ALLOW_PRIVATE=true to allow private and local addresses)")

// Client returns an HTTP client with timeout; allowPrivate lifts the
// address check (local development, private networks you trust).
func Client(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || !Public(ip) {
				return fmt.Errorf("%w: %s", ErrBlocked, host)
			}
			return nil
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // a proxy would dial on our behalf, past the check
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, addr)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// Public reports whether ip is a globally routable unicast address.
func Public(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0, // "this network"
			v4[0] == 100 && v4[1]&0xc0 == 64,         // 100.64/10 carrier-grade NAT
			v4[0] == 192 && v4[1] == 0 && v4[2] == 0, // 192.0.0/24
			v4[0] == 198 && v4[1]&0xfe == 18,         // 198.18/15 benchmarking
			v4[0] >= 240:                             // reserved, broadcast
			return false
		}
	}
	return true
}
