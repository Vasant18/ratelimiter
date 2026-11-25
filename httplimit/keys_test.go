package httplimit

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func request(remote string, xff ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = remote
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

func TestRemoteIP(t *testing.T) {
	cases := map[string]string{
		"203.0.113.7:443":           "203.0.113.7",
		"[2001:db8:1:2:3:4:5:6]:80": "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff::1]:80": "2001:db8:1:2::/64",
		"[::ffff:198.51.100.9]:80":  "198.51.100.9",
		"198.51.100.9":              "198.51.100.9",
	}
	for remote, want := range cases {
		got, err := RemoteIP(request(remote))
		if err != nil || got != want {
			t.Errorf("RemoteIP(%s) = %q, %v; want %q", remote, got, err, want)
		}
	}
	if _, err := RemoteIP(request("not-an-ip")); err == nil {
		t.Error("want an error for a garbage address")
	}
}

func TestForwardedForReadsFromTheRight(t *testing.T) {
	key := ForwardedFor(1)

	// The client sent a fake first hop; the load balancer appended the real one.
	got, _ := key(request("10.0.0.2:80", "1.1.1.1, 198.51.100.20"))
	if got != "198.51.100.20" {
		t.Fatalf("got %q, want the address the trusted proxy saw", got)
	}

	got, _ = key(request("10.0.0.2:80", "1.1.1.1", "198.51.100.20"))
	if got != "198.51.100.20" {
		t.Fatalf("multiple headers: got %q", got)
	}

	got, _ = ForwardedFor(2)(request("10.0.0.2:80", "203.0.113.5, 10.0.0.9"))
	if got != "203.0.113.5" {
		t.Fatalf("two hops: got %q", got)
	}

	got, _ = key(request("203.0.113.9:80"))
	if got != "203.0.113.9" {
		t.Fatalf("no header should fall back to the peer: got %q", got)
	}
}

func TestFirstOf(t *testing.T) {
	key := FirstOf(Header("X-API-Key"), RemoteIP)

	r := request("203.0.113.7:443")
	if got, _ := key(r); got != "203.0.113.7" {
		t.Fatalf("got %q, want the IP fallback", got)
	}
	r.Header.Set("X-API-Key", "abc")
	if got, _ := key(r); got != "abc" {
		t.Fatalf("got %q, want the API key", got)
	}
}
