package fairplay

import (
	"reflect"
	"strings"
	"testing"
)

// The finding list answer carries counts and a strength, never an address, a network prefix or a hash; only the evidence
// answer does, and it is a separate route.
func TestFindingItemCarriesNoAddress(t *testing.T) {
	typ := reflect.TypeOf(findingItem{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name := strings.ToLower(f.Name)
		for _, bad := range []string{"address", "ip", "prefix", "cidr", "hash", "evidence"} {
			if name == bad || strings.HasSuffix(name, bad) && bad != "ip" {
				t.Errorf("findingItem.%s looks like an address", f.Name)
			}
		}
		if strings.Contains(name, "network") && f.Type.Kind() != reflect.Int && f.Type.Kind() != reflect.Bool {
			t.Errorf("findingItem.%s: a network field may only be a count or a flag", f.Name)
		}
	}
}
