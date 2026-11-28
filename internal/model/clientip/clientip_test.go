package clientip_test

import (
	"testing"

	"github.com/cybericebox/backend/internal/model/clientip"
)

func TestPublic(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7",
		"::ffff:203.0.113.7": "203.0.113.7",
		"2001:db8::1":        "2001:db8::1",
		"10.1.2.3":           "",
		"192.168.0.1":        "",
		"172.16.5.5":         "",
		"100.64.1.1":         "",
		"127.0.0.1":          "",
		"169.254.1.1":        "",
		"fd00::1":            "",
		"0.0.0.0":            "",
		"fe80::1%eth0":       "",
		"203.0.113.7:443":    "",
		"not an address":     "",
		"":                   "",
		" 203.0.113.7 ":      "203.0.113.7",
	} {
		if got := clientip.Public(in); got != want {
			t.Errorf("Public(%q) = %q, want %q", in, got, want)
		}
	}
}
