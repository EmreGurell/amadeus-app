package tools

import (
	"net"
	"testing"
)

func TestBlockedIPLooksInsideIPv6(t *testing.T) {
	for s, want := range map[string]bool{
		"64:ff9b::7f00:1": true, "64:ff9b::a9fe:a9fe": true, "64:ff9b::a00:1": true, "64:ff9b::808:808": false,
		"2002:7f00:1::1": true, "2002:c0a8:101::1": true, "2002:808:808::1": false,
		"64:ff9b:1::1": true, "2001:0:1::1": true, "::127.0.0.1": true, "::ffff:127.0.0.1": true, "::1": true, "::": true,
		"fec0::1": true, "fd00::1": true, "fe80::1": true, "0.1.2.3": true, "255.255.255.255": true, "240.0.0.1": true,
		"8.8.8.8": false, "2606:4700:4700::1111": false, "2001:4860:4860::8888": false, "100.64.0.1": true,
	} {
		if got := BlockedIP(net.ParseIP(s)); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
}
