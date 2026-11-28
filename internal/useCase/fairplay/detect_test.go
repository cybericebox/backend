package fairplay

import (
	"fmt"
	"testing"
	"time"

	"github.com/gofrs/uuid"
)

var t0 = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

func id(n byte) uuid.UUID { return uuid.UUID{15: n} }

func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

func fp(user, team byte, surface, network string, first, last, touches int) Footprint {
	return Footprint{UserID: id(user), TeamID: id(team), Surface: surface, Network: network, First: at(first), Last: at(last), Touches: touches}
}

func detect(in Input) []Finding {
	if in.Now.IsZero() {
		in.Now = at(600)
	}
	return Detect(in, DefaultParams())
}

func kinds(fs []Finding) map[string]Finding {
	out := map[string]Finding{}
	for _, f := range fs {
		out[f.Kind+"/"+f.Strength] = f
	}
	return out
}

func TestDetect_NoAddressesNoFindings(t *testing.T) {
	if got := detect(Input{}); len(got) != 0 {
		t.Fatalf("findings without footprints: %v", got)
	}
}

func TestDetect_TeamsSharedNetwork(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 60, 3),
		fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 10, 70, 2),
		fp(3, 103, SurfaceSubmission, "198.51.100.0/24", 0, 60, 5),
	}}
	got := kinds(detect(in))
	f, ok := got[KindTeamsShared+"/"+StrengthNotable]
	if !ok || len(got) != 1 {
		t.Fatalf("findings = %v, want one notable teams_shared", got)
	}
	if len(f.TeamIDs) != 2 || f.DistinctNetworks != 1 || f.Submissions != 5 {
		t.Fatalf("finding = %+v", f)
	}
}

func TestDetect_TeamsSharedStrongWithBehaviour(t *testing.T) {
	in := Input{
		Footprints: []Footprint{
			fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 60, 2),
			fp(2, 102, SurfaceVPN, "203.0.113.0/24", 10, 70, 1),
		},
		Behaviour: map[TeamPair]bool{NewTeamPair(id(101), id(102)): true},
	}
	if _, ok := kinds(detect(in))[KindTeamsShared+"/"+StrengthStrong]; !ok {
		t.Fatal("a shared wrong answer must make it strong")
	}
}

func TestDetect_OneCoincidenceDoesNothing(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 0, 1),
		fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 5, 5, 1),
	}}
	if got := detect(in); len(got) != 0 {
		t.Fatalf("two touches are not enough: %v", got)
	}
}

func TestDetect_TeamsFarApartInTimeAreNotShared(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 10, 3),
		fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 3000, 3010, 3),
	}}
	if got := detect(in); len(got) != 0 {
		t.Fatalf("different days: %v", got)
	}
}

func TestDetect_VenueNetworkIgnored(t *testing.T) {
	var fps []Footprint
	for u := byte(1); u <= 8; u++ { // 8 people of 8 teams on one network, recently active
		fps = append(fps, fp(u, 100+u, SurfaceSubmission, "203.0.113.0/24", 500, 590, 3))
	}
	fps = append(fps, fp(9, 109, SurfaceSubmission, "198.51.100.0/24", 500, 590, 3))
	got := detect(Input{Footprints: fps})
	if len(got) != 1 || got[0].Strength != StrengthInfo || !got[0].VenueExcluded || got[0].Reason != ReasonVenueNetwork {
		t.Fatalf("a venue gives one info finding and no sharing findings: %+v", got)
	}
}

func TestDetect_MixedEventComparesOnlyOutsideTheVenue(t *testing.T) {
	var fps []Footprint
	for u := byte(1); u <= 8; u++ {
		fps = append(fps, fp(u, 100+u, SurfaceSubmission, "203.0.113.0/24", 500, 590, 3))
	}
	fps = append(fps,
		fp(20, 120, SurfaceSubmission, "192.0.2.0/24", 500, 590, 2),
		fp(21, 121, SurfaceSubmission, "192.0.2.0/24", 510, 590, 2))
	got := kinds(detect(Input{Footprints: fps}))
	if _, ok := got[KindTeamsShared+"/"+StrengthNotable]; !ok || len(got) != 2 {
		t.Fatalf("the two teams outside the venue still match: %v", got)
	}
}

func TestDetect_SharedVPNIsNotReported(t *testing.T) {
	var fps []Footprint
	for u := byte(1); u <= 4; u++ { // four teams, a few touches each, on one network among many active people
		fps = append(fps, fp(u, 100+u, SurfaceSubmission, "203.0.113.0/24", 0, 60, 2))
	}
	if got := detect(Input{Footprints: fps}); len(got) != 0 {
		t.Fatalf("a network of four unrelated teams is shared infrastructure: %v", got)
	}
}

func TestDetect_ForeignNetwork(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceWeb, "203.0.113.0/24", 0, 60, 1), // team 102 home: two members
		fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 0, 60, 1),
		fp(3, 102, SurfaceSubmission, "203.0.113.0/24", 0, 60, 1),
		fp(4, 101, SurfaceSubmission, "203.0.113.0/24", 5, 50, 3), // team 101 member, alone on it
	}}
	// users 1 and 4 are both on team 101: not foreign (a teammate is there too). Make 4 the only one of team 101.
	in.Footprints = in.Footprints[1:]
	got := kinds(detect(in))
	if _, ok := got[KindForeignNetwork+"/"+StrengthStrong]; !ok {
		t.Fatalf("findings = %v", got)
	}
}

func TestDetect_ForeignNeedsTwoSubmissionsAndHome(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 0, 60, 1), // only one member: not a home
		fp(4, 101, SurfaceSubmission, "203.0.113.0/24", 5, 50, 5),
	}}
	for _, f := range detect(in) {
		if f.Kind == KindForeignNetwork {
			t.Fatalf("one member is not a home: %+v", f)
		}
	}
}

func TestDetect_AccountSpreadNewNetworks(t *testing.T) {
	var fps []Footprint
	for i := 0; i < 5; i++ { // a phone moving through carrier networks
		fps = append(fps, fp(1, 101, SurfaceSubmission, fmt.Sprintf("10.%d.0.0/24", i), i*60, i*60+5, 1))
	}
	got := kinds(detect(Input{Footprints: fps}))
	if _, ok := got[KindAccountSpread+"/"+StrengthNotable]; !ok {
		t.Fatalf("findings = %v", got)
	}
	// The same networks, all known from before the event: nothing.
	prior := map[string]bool{}
	for _, f := range fps {
		prior[f.Network] = true
	}
	if got := detect(Input{Footprints: fps, Prior: map[uuid.UUID]map[string]bool{id(1): prior}}); len(got) != 0 {
		t.Fatalf("known networks: %v", got)
	}
}

func TestDetect_AccountSpreadStrongAtEight(t *testing.T) {
	var fps []Footprint
	for i := 0; i < 8; i++ {
		fps = append(fps, fp(1, 101, SurfaceVPN, fmt.Sprintf("10.%d.0.0/24", i), i*30, i*30+5, 1))
	}
	if _, ok := kinds(detect(Input{Footprints: fps}))[KindAccountSpread+"/"+StrengthStrong]; !ok {
		t.Fatal("eight networks are strong")
	}
}

func TestDetect_AccountSwitchABA(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 120, 4),
		fp(1, 101, SurfaceSubmission, "198.51.100.0/24", 40, 60, 2),
	}}
	f, ok := kinds(detect(in))[KindAccountSpread+"/"+StrengthNotable]
	if !ok || f.Reason != ReasonAccountSwitch {
		t.Fatalf("A, B, A on submissions: %v", ok)
	}
	// Home then school with no return: nothing.
	in = Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 30, 2),
		fp(1, 101, SurfaceSubmission, "198.51.100.0/24", 60, 120, 2),
	}}
	if got := detect(in); len(got) != 0 {
		t.Fatalf("a move is not a switch: %v", got)
	}
}

func TestDetect_LabTokenShared(t *testing.T) {
	in := Input{
		Footprints: []Footprint{fp(1, 101, SurfaceVPN, "203.0.113.0/24", 0, 60, 1), fp(1, 101, SurfaceVPN, "198.51.100.0/24", 0, 60, 1)},
		LabOverlap: []LabOverlap{{UserID: id(1), TeamID: id(101), Surface: SurfaceVPN, NetworkA: "198.51.100.0/24", NetworkB: "203.0.113.0/24", Overlaps: 2, From: at(0), To: at(60)}},
	}
	f, ok := kinds(detect(in))[KindLabTokenShared+"/"+StrengthNotable]
	if !ok || f.DistinctNetworks != 2 {
		t.Fatalf("findings = %v", kinds(detect(in)))
	}
	in.LabOverlap[0].Overlaps = 1
	for _, f := range detect(in) {
		if f.Kind == KindLabTokenShared {
			t.Fatal("once is not enough")
		}
	}
}

func TestDetect_LabTokenStrongWhenSecondIsAnotherTeamsHome(t *testing.T) {
	in := Input{
		Footprints: []Footprint{
			fp(1, 101, SurfaceVPN, "198.51.100.0/24", 0, 60, 1),
			fp(2, 102, SurfaceWeb, "203.0.113.0/24", 0, 60, 1), // team 102 home: two members
			fp(3, 102, SurfaceWeb, "203.0.113.0/24", 0, 60, 1),
		},
		LabOverlap: []LabOverlap{{UserID: id(1), TeamID: id(101), Surface: SurfaceVPN, NetworkA: "198.51.100.0/24", NetworkB: "203.0.113.0/24", Overlaps: 3, From: at(0), To: at(60)}},
	}
	if _, ok := kinds(detect(in))[KindLabTokenShared+"/"+StrengthStrong]; !ok {
		t.Fatal("the credential shows up at another team's home")
	}
}

func TestDetect_Deterministic(t *testing.T) {
	var fps []Footprint
	for u := byte(1); u <= 6; u++ {
		for i := 0; i < 5; i++ {
			fps = append(fps, fp(u, 100+u%3, SurfaceSubmission, fmt.Sprintf("10.%d.%d.0/24", u, i), i*60, i*60+5, 2))
		}
	}
	a, b := detect(Input{Footprints: fps}), detect(Input{Footprints: fps})
	if fmt.Sprint(a) != fmt.Sprint(b) {
		t.Fatal("the same input must give the same findings")
	}
}

// A two-day offline event: eight people of eight teams on one network on day one, dispersed on day two. The pass after the end (or
// on day two) looks at the event's own slices, so the venue is still found and the teams are never compared on it.
func TestDetect_VenueSurvivesADispersedSecondDay(t *testing.T) {
	var fps []Footprint
	day := 24 * 60
	for u := byte(1); u <= 8; u++ {
		fps = append(fps, fp(u, 100+u, SurfaceSubmission, "203.0.113.0/24", 60, 600, 4))
		// day two: everyone at home, one network each, plus a few touches that two teams happen to share
		fps = append(fps, fp(u, 100+u, SurfaceSubmission, fmt.Sprintf("10.%d.0.0/24", u), day+60, day+600, 3))
	}
	in := Input{Footprints: fps, Now: at(5 * day)}
	got := detect(in)
	for _, f := range got {
		if f.Kind == KindTeamsShared && f.Strength != StrengthInfo || f.Kind == KindForeignNetwork {
			t.Fatalf("the venue must stay ignored: %+v", f)
		}
	}
	if len(got) != 1 || !got[0].VenueExcluded || got[0].DistinctNetworks != 0 {
		t.Fatalf("one venue finding without a count of networks: %+v", got)
	}
}

func TestDetect_StoredVenueIsKept(t *testing.T) {
	in := Input{
		Venue: map[string]bool{"203.0.113.0/24": true},
		Footprints: []Footprint{
			fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 60, 3),
			fp(2, 102, SurfaceSubmission, "203.0.113.0/24", 10, 70, 3),
		},
	}
	for _, f := range detect(in) {
		if f.Kind == KindTeamsShared {
			if f.Strength != StrengthInfo {
				t.Fatalf("a stored venue is not compared: %+v", f)
			}
		}
	}
}

// The switch A, B, A is judged on submissions only: lab activity inside the span does not make a switch.
func TestDetect_SwitchLooksAtSubmissionsOnly(t *testing.T) {
	in := Input{Footprints: []Footprint{
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 0, 30, 2),
		fp(1, 101, SurfaceSubmission, "203.0.113.0/24", 100, 120, 2),
		fp(1, 101, SurfaceSubmission, "198.51.100.0/24", 140, 160, 1),
		fp(1, 101, SurfaceVPN, "198.51.100.0/24", 20, 100, 1),
	}}
	for _, f := range detect(in) {
		if f.Reason == ReasonAccountSwitch {
			t.Fatalf("B's submissions come after A's: %+v", f)
		}
	}
}
