package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// TrustedProxies is the set of reverse proxies whose X-Forwarded-For the
// server believes, from the TRUSTED_PROXIES setting. Entries are IPs,
// CIDR ranges or hostnames. Hostnames (such as a proxy container's
// service name) are resolved at start and every refresh interval, since
// container addresses change.
type TrustedProxies struct {
	static    []netip.Prefix
	hostnames []string
	resolved  atomic.Pointer[[]netip.Addr]
}

var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// ParseTrustedProxies checks entries without resolving anything.
func ParseTrustedProxies(entries []string) (*TrustedProxies, error) {
	t := &TrustedProxies{}
	for _, e := range entries {
		e = strings.TrimSpace(e)
		switch {
		case e == "":
		case strings.Contains(e, "/"):
			p, err := netip.ParsePrefix(e)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q: %w", e, err)
			}
			t.static = append(t.static, p.Masked())
		default:
			if a, err := netip.ParseAddr(e); err == nil {
				a = a.Unmap()
				t.static = append(t.static, netip.PrefixFrom(a, a.BitLen()))
			} else if hostnamePattern.MatchString(e) {
				t.hostnames = append(t.hostnames, e)
			} else {
				return nil, fmt.Errorf("trusted proxy %q is not an IP, CIDR range or hostname", e)
			}
		}
	}
	empty := []netip.Addr{}
	t.resolved.Store(&empty)
	return t, nil
}

// Resolve looks up the hostnames once now, then every interval until ctx
// ends. A name that doesn't resolve is retried at the next refresh.
func (t *TrustedProxies) Resolve(ctx context.Context, interval time.Duration) {
	if t == nil || len(t.hostnames) == 0 {
		return
	}
	t.resolve(ctx)
	go func() {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				t.resolve(ctx)
			}
		}
	}()
}

func (t *TrustedProxies) resolve(ctx context.Context) {
	var addrs []netip.Addr
	for _, h := range t.hostnames {
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		if err != nil {
			slog.DebugContext(ctx, "trusted proxy hostname didn't resolve", "host", h, "err", err)
			continue
		}
		for _, ip := range ips {
			addrs = append(addrs, ip.Unmap())
		}
	}
	t.resolved.Store(&addrs)
}

// Trusts reports whether addr is one of the trusted proxies.
func (t *TrustedProxies) Trusts(addr netip.Addr) bool {
	if t == nil || !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range t.static {
		if p.Contains(addr) {
			return true
		}
	}
	for _, a := range *t.resolved.Load() {
		if a == addr {
			return true
		}
	}
	return false
}

// RealIP works out the client's IP and stores it for ClientIP. When the
// connection comes from a trusted proxy, it walks X-Forwarded-For from
// the right, past further trusted proxies, and takes the first address
// that isn't one: entries left of it were written by the client and
// can't be believed. Otherwise the connection's own address is the
// client, and X-Forwarded-For is ignored.
func RealIP(trusted *TrustedProxies) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := clientAddr(r, trusted)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientIPCtxKey, ip)))
		})
	}
}

func clientAddr(r *http.Request, trusted *TrustedProxies) string {
	peer := peerAddr(r.RemoteAddr)
	if !trusted.Trusts(peer) {
		if peer.IsValid() {
			return peer.String()
		}
		return r.RemoteAddr
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		hop := peerAddr(strings.TrimSpace(hops[i]))
		if !hop.IsValid() {
			break // garbage: stop at the last address we could vouch for
		}
		client = hop
		if !trusted.Trusts(hop) {
			break
		}
	}
	return client.String()
}

// peerAddr parses "ip", "ip:port" or "[ipv6]:port".
func peerAddr(s string) netip.Addr {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap()
	}
	if a, err := netip.ParseAddr(strings.Trim(s, "[]")); err == nil {
		return a.Unmap()
	}
	return netip.Addr{}
}

// ClientIP is the client's IP as RealIP worked it out, or the
// connection's address when RealIP isn't in the chain.
func ClientIP(r *http.Request) string {
	if ip, ok := r.Context().Value(clientIPCtxKey).(string); ok {
		return ip
	}
	if a := peerAddr(r.RemoteAddr); a.IsValid() {
		return a.String()
	}
	return r.RemoteAddr
}
