package authz

import "fmt"

// Mode says which check decides a route (AUTHZ_MODE). Both are variants of one check: the gate of today's roles and
// the check of the declared keys.
type Mode string

const (
	// ModeGate: today's role gate decides; the key check does not run.
	ModeGate Mode = "gate"
	// ModeCompare: the gate decides and the key check runs beside it; every disagreement is logged and counted.
	ModeCompare Mode = "compare"
	// ModeKeys: the key check decides.
	ModeKeys Mode = "keys"
)

// ParseMode reads an AUTHZ_MODE value; an empty value is ModeGate.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case "", ModeGate:
		return ModeGate, nil
	case ModeCompare, ModeKeys:
		return Mode(s), nil
	}
	return "", fmt.Errorf("AUTHZ_MODE %q is not gate, compare or keys", s)
}
