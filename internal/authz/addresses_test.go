package authz

import (
	"slices"
	"testing"
)

// Client addresses are platform-only (owner decision 2026-11-28, Q7): platform.addresses.read is held by admin,
// super_admin and nobody else, and is never granted at an event, never in an event role, never platform-grantable.
func TestAddressesKeyIsPlatformOnly(t *testing.T) {
	spec, ok := Lookup(PlatformAddressesRead)
	if !ok {
		t.Fatal("platform.addresses.read is not in the catalogue")
	}
	if !slices.Equal(spec.Scopes, []ScopeType{ScopePlatform}) || spec.PlatformGrantable || spec.Allows(ScopeEvent) {
		t.Errorf("platform.addresses.read: scopes %v, platform-grantable %v: want platform only", spec.Scopes, spec.PlatformGrantable)
	}
	holders := map[RoleName]bool{}
	for _, role := range BuiltinRoles() {
		if !slices.Contains(role.Expanded(), PlatformAddressesRead) {
			continue
		}
		holders[role.Name] = true
		if role.Scope != ScopePlatform {
			t.Errorf("%s (scope %s) covers platform.addresses.read: no event role or scope may", role.Name, role.Scope)
		}
	}
	want := map[RoleName]bool{Admin: true, SuperAdmin: true}
	if len(holders) != len(want) {
		t.Errorf("holders of platform.addresses.read: %v, want admin and super_admin only", holders)
	}
	for name := range want {
		if !holders[name] {
			t.Errorf("%s does not hold platform.addresses.read", name)
		}
	}
	for _, role := range BuiltinRoles() {
		if role.Name == AdminViewer && holders[role.Name] {
			t.Error("admin_viewer holds platform.addresses.read")
		}
	}
}
