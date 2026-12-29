package netaddr

import (
	"net/http/httptest"
	"testing"
)

func TestName(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":              "203.0.113.7",
		"203.0.113.7:443":          "203.0.113.7",
		"::ffff:203.0.113.7":       "203.0.113.7",
		"[2001:db8:1:2:3::4]:443":  "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1%en0": "2001:db8:1:2::/64",
	} {
		if ip, ok := parse(in); !ok || Name(ip) != want {
			t.Errorf("name of %q = %q, want %q", in, Name(ip), want)
		}
	}
	if _, ok := parse("nonsense"); ok {
		t.Error("nonsense was read as an address")
	}
}

func TestCallerTrustsOnlyTheProxy(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	r.Header.Add("X-Forwarded-For", "198.51.100.1, 198.51.100.2")
	r.Header.Add("X-Forwarded-For", "203.0.113.7")
	if ip, ok := Caller(r, true); !ok || ip.String() != "203.0.113.7" {
		t.Errorf("behind a proxy: %v", ip)
	}
	if ip, ok := Caller(r, false); !ok || ip.String() != "192.0.2.1" {
		t.Errorf("without a proxy: %v", ip)
	}
	r.Header.Del("X-Forwarded-For")
	if ip, ok := Caller(r, true); !ok || ip.String() != "192.0.2.1" {
		t.Errorf("without the header: %v", ip)
	}
}
