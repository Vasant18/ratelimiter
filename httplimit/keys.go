package httplimit

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

var ErrNoKey = errors.New("httplimit: no key for request")

// KeyFunc picks who a request is counted against.
type KeyFunc func(r *http.Request) (string, error)

// RemoteIP keys by the TCP peer. Use it when clients connect to you directly.
func RemoteIP(r *http.Request) (string, error) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return ipKey(host)
}

// ForwardedFor keys by the client address in X-Forwarded-For when the request
// came through trustedHops proxies you control (1 for a single load balancer).
//
// It reads from the right: each proxy appends the address it saw, so the
// leftmost entries are whatever the client chose to send.
func ForwardedFor(trustedHops int) KeyFunc {
	return func(r *http.Request) (string, error) {
		var hops []string
		for _, h := range r.Header.Values("X-Forwarded-For") {
			for _, part := range strings.Split(h, ",") {
				if part = strings.TrimSpace(part); part != "" {
					hops = append(hops, part)
				}
			}
		}
		if trustedHops < 1 || len(hops) < trustedHops {
			return RemoteIP(r)
		}
		return ipKey(hops[len(hops)-trustedHops])
	}
}

// Header keys by a request header such as an API key. valid must reject
// unknown values, or a client gets a fresh budget for every made-up key.
func Header(name string, valid func(string) bool) KeyFunc {
	if valid == nil {
		panic("httplimit: Header needs a validation func")
	}
	return func(r *http.Request) (string, error) {
		v := r.Header.Get(name)
		if v == "" || !valid(v) {
			return "", ErrNoKey
		}
		return "h:" + name + ":" + v, nil
	}
}

// FirstOf returns the first key that resolves, e.g. API key, else IP.
func FirstOf(fns ...KeyFunc) KeyFunc {
	return func(r *http.Request) (string, error) {
		for _, fn := range fns {
			if k, err := fn(r); err == nil {
				return k, nil
			}
		}
		return "", ErrNoKey
	}
}

// ipKey groups IPv6 clients by /64, the smallest block an ISP usually hands
// out. Keying by full address would let one host rotate through 2^64 keys.
func ipKey(s string) (string, error) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", ErrNoKey
	}
	addr = addr.Unmap()
	if addr.Is6() {
		p, _ := addr.Prefix(64)
		return "ip:" + p.String(), nil
	}
	return "ip:" + addr.String(), nil
}
