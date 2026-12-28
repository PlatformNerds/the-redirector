package clientip

import (
	"net"
	"net/netip"
	"testing"

	"github.com/valyala/fasthttp"
)

func TestFromRequest(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	for _, tc := range []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"no header", "10.0.0.1", nil, "10.0.0.1"},
		{"untrusted peer cannot forge", "203.0.113.9", []string{"8.8.8.8"}, "203.0.113.9"},
		{"trusted peer", "10.0.0.1", []string{"203.0.113.9"}, "203.0.113.9"},
		{"rightmost untrusted wins", "10.0.0.1", []string{"8.8.8.8, 203.0.113.9"}, "203.0.113.9"},
		{"forged trusted address", "10.0.0.1", []string{"10.9.9.9, 203.0.113.9"}, "203.0.113.9"},
		{"proxy chain", "10.0.0.1", []string{"8.8.8.8, 203.0.113.9, 10.0.0.2"}, "203.0.113.9"},
		{"split headers", "10.0.0.1", []string{"8.8.8.8", "203.0.113.9"}, "203.0.113.9"},
		{"all trusted", "10.0.0.1", []string{"10.0.0.3, 10.0.0.2"}, "10.0.0.3"},
		{"garbage", "10.0.0.1", []string{"8.8.8.8, junk"}, "10.0.0.1"},
		{"port", "10.0.0.1", []string{"203.0.113.9:5123"}, "203.0.113.9"},
		{"ipv6", "fd00::1", []string{"[2001:db8::1]:443"}, "2001:db8::1"},
		{"mapped address", "10.0.0.1", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{"mapped address with port", "10.0.0.1", []string{"[::ffff:203.0.113.9]:5123"}, "203.0.113.9"},
		{"mapped trusted proxy with port", "10.0.0.1", []string{"203.0.113.9, [::ffff:10.0.0.2]:80"}, "203.0.113.9"},
		{"mapped peer", "::ffff:10.0.0.1", []string{"203.0.113.9"}, "203.0.113.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ctx fasthttp.RequestCtx
			ctx.Init(&fasthttp.Request{}, &net.TCPAddr{IP: net.ParseIP(tc.peer)}, nil)
			for _, v := range tc.xff {
				ctx.Request.Header.Add("X-Forwarded-For", v)
			}
			if got := FromRequest(&ctx, trusted).String(); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}
