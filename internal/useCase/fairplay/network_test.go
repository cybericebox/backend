package fairplay

import "testing"

func TestNetwork(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.77":           "203.0.113.0/24",
		"198.51.100.1":           "198.51.100.0/24",
		"2001:db8:1:2:3:4:5:6":   "2001:db8:1::/48",
		"::ffff:203.0.113.9":     "203.0.113.0/24",
		"fe80::1%eth0":           "fe80::/48",
		"2001:0DB8:abcd:0012::1": "2001:db8:abcd::/48",
	} {
		got, ok := Network(in)
		if !ok || got != want {
			t.Errorf("Network(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "not an address", "203.0.113", "203.0.113.0/24"} {
		if got, ok := Network(in); ok {
			t.Errorf("Network(%q) = %q, want no network", in, got)
		}
	}
}
