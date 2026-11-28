package fairplay

import (
	"fmt"
	"sort"
	"time"

	"github.com/gofrs/uuid"
)

// Kinds of finding.
const (
	KindAccountSpread  = "account_spread"
	KindTeamsShared    = "teams_shared"
	KindForeignNetwork = "foreign_network"
	KindLabTokenShared = "lab_token_shared"
)

// Strengths of a finding.
const (
	StrengthInfo    = "info"
	StrengthNotable = "notable"
	StrengthStrong  = "strong"
)

// Surfaces an address is seen on.
const (
	SurfaceSubmission = "submission"
	SurfaceWeb        = "web"
	SurfaceConsole    = "console"
	SurfaceVPN        = "vpn"
)

// Reason codes (i18n keys of the reader, never text).
const (
	ReasonAccountSpread   = "fairplay.account_spread"
	ReasonAccountSwitch   = "fairplay.account_switch"
	ReasonTeamsShared     = "fairplay.teams_shared"
	ReasonForeignNetwork  = "fairplay.foreign_network"
	ReasonLabTokenShared  = "fairplay.lab_token_shared"
	ReasonVenueNetwork    = "fairplay.venue_network"
	subjectVenue          = "venue"
	defaultClusterLabel   = "group 1"
	behaviourSharedWrong  = "shared_wrong"
	behaviourFollowsSolve = "follows_solve"
)

// Params are the thresholds of the detections: named constants with defaults, not settings.
type Params struct {
	SpreadNetworks       int           // new networks inside SpreadWindow for account_spread
	SpreadStrongNetworks int           // networks that make it strong
	SpreadWindow         time.Duration // the window of SpreadNetworks
	SwitchGap            time.Duration // A, B, A: the networks differ by more than this in time
	SharedMinTouches     int           // submissions and lab touches of two teams on one network
	SharedWindow         time.Duration // the two teams act on the network inside one window
	ForeignMinSubmits    int           // submissions of one member from a network of another team
	HomeMinMembers       int           // members of a team that make a network its home
	VenueShare           float64       // share of the active participants that makes a network a venue
	VenueMinPeople       int           // and at least this many people
	SliceLength          time.Duration // the venue rule looks at slices of the event's own activity this long
	CrowdedTeams         int           // teams on one network that make it a shared (VPN, venue-like) network
	LabMinOverlaps       int           // overlapping sightings of one credential
}

// DefaultParams are the defaults of the spec.
func DefaultParams() Params {
	return Params{
		SpreadNetworks: 4, SpreadStrongNetworks: 8, SpreadWindow: 24 * time.Hour, SwitchGap: 10 * time.Minute,
		SharedMinTouches: 3, SharedWindow: 24 * time.Hour, ForeignMinSubmits: 2, HomeMinMembers: 2,
		VenueShare: 0.30, VenueMinPeople: 6, SliceLength: 24 * time.Hour, CrowdedTeams: 4, LabMinOverlaps: 2,
	}
}

// Footprint is where one person acted from on one surface: the network and when.
type Footprint struct {
	UserID, TeamID uuid.UUID
	Surface        string
	Network        string
	First, Last    time.Time
	Touches        int
}

// LabOverlap: one credential (a person on a surface) was used from two networks at the same time Overlaps times.
type LabOverlap struct {
	UserID, TeamID uuid.UUID
	Surface        string
	NetworkA       string
	NetworkB       string
	Overlaps       int
	From, To       time.Time
}

// TeamPair is two teams, A < B in byte order.
type TeamPair struct{ A, B uuid.UUID }

// NewTeamPair orders the two teams.
func NewTeamPair(x, y uuid.UUID) TeamPair {
	if string(x.Bytes()) > string(y.Bytes()) {
		x, y = y, x
	}
	return TeamPair{A: x, B: y}
}

// Input is everything the detections look at. Prior holds, per person, the networks they were seen at before the event.
type Input struct {
	Now        time.Time
	Venue      map[string]bool // networks already known as a venue of the event (stored by an earlier pass)
	Footprints []Footprint
	Prior      map[uuid.UUID]map[string]bool
	LabOverlap []LabOverlap
	Behaviour  map[TeamPair]bool
}

// Finding is a detection result. Networks are the evidence scope and never leave the fairplay package: they are not stored
// in the staff part.
type Finding struct {
	Kind, Strength, Reason, SubjectKey string
	TeamIDs, UserIDs                   []uuid.UUID
	Networks                           []string
	DistinctNetworks                   int
	Submissions, LabTouches            int
	From, To                           time.Time
	VenueExcluded                      bool
}

// Detect runs the four detections over the footprints. It is a pure function: the same input gives the same findings in the
// same order.
func Detect(in Input, p Params) []Finding {
	ex := excludedNetworks(in, p)
	var out []Finding
	out = append(out, venueFinding(ex)...)
	out = append(out, accountSpread(in, p)...)
	out = append(out, teamsShared(in, p, ex)...)
	out = append(out, foreignNetwork(in, p, ex)...)
	out = append(out, labTokenShared(in, p)...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].SubjectKey < out[j].SubjectKey
	})
	return out
}

type excluded struct {
	venue   map[string]bool
	crowded map[string]bool
}

func (e excluded) has(network string) bool { return e.venue[network] || e.crowded[network] }

func venueFinding(ex excluded) []Finding {
	if len(ex.venue) == 0 {
		return nil
	}
	return []Finding{{
		Kind: KindTeamsShared, Strength: StrengthInfo, Reason: ReasonVenueNetwork, SubjectKey: subjectVenue,
		VenueExcluded: true, // the staff part says only that, never how many or which networks
	}}
}

func isHome(users map[uuid.UUID]bool, p Params) bool { return len(users) >= p.HomeMinMembers }

// maxSlices bounds the venue rule's look at a very long event.
const maxSlices = 120

// VenueNetworks are the networks that are a venue at some time of the event: in one slice of the event's own activity (SliceLength
// each, from its first footprint) a network holds VenueShare or more of the people active in that slice, and at least VenueMinPeople
// of them. Measured on the event's own time, not the clock, so a multi-day event and the pass after its end find the same ones.
func VenueNetworks(in Input, p Params) []string {
	if len(in.Footprints) == 0 || p.SliceLength <= 0 {
		return nil
	}
	start, end := in.Footprints[0].First, in.Footprints[0].Last
	for _, f := range in.Footprints {
		start, end = minTime(start, f.First), maxTime(end, f.Last)
	}
	found := map[string]bool{}
	for i, from := 0, start; i < maxSlices && !from.After(end); i, from = i+1, from.Add(p.SliceLength) {
		to := from.Add(p.SliceLength)
		active := map[uuid.UUID]bool{}
		on := map[string]map[uuid.UUID]bool{}
		for _, f := range in.Footprints {
			if !f.First.Before(to) || f.Last.Before(from) {
				continue
			}
			active[f.UserID] = true
			if on[f.Network] == nil {
				on[f.Network] = map[uuid.UUID]bool{}
			}
			on[f.Network][f.UserID] = true
		}
		for n, users := range on {
			if len(active) >= p.VenueMinPeople && len(users) >= p.VenueMinPeople &&
				float64(len(users)) >= p.VenueShare*float64(len(active)) {
				found[n] = true
			}
		}
	}
	return sortedStrings(found)
}

// excludedNetworks: a venue network (stored or found now) and a crowded network, used by CrowdedTeams or more teams that do
// not otherwise match.
func excludedNetworks(in Input, p Params) excluded {
	ex := excluded{venue: map[string]bool{}, crowded: map[string]bool{}}
	for n := range in.Venue {
		ex.venue[n] = true
	}
	for _, n := range VenueNetworks(in, p) {
		ex.venue[n] = true
	}
	teamsOn := map[string]map[uuid.UUID]bool{}
	for _, f := range in.Footprints {
		if teamsOn[f.Network] == nil {
			teamsOn[f.Network] = map[uuid.UUID]bool{}
		}
		teamsOn[f.Network][f.TeamID] = true
	}
	for n, teams := range teamsOn {
		if len(teams) < p.CrowdedTeams || ex.venue[n] {
			continue
		}
		matched := false
		ids := sortedIDs(teams)
		for i := range ids {
			for j := i + 1; j < len(ids); j++ {
				if in.Behaviour[NewTeamPair(ids[i], ids[j])] {
					matched = true
				}
			}
		}
		if !matched {
			ex.crowded[n] = true
		}
	}
	return ex
}

// accountSpread: one account acted from many networks it had never been seen at, or switched A, B, A on submissions.
func accountSpread(in Input, p Params) []Finding {
	byUser := map[uuid.UUID][]Footprint{}
	for _, f := range in.Footprints {
		byUser[f.UserID] = append(byUser[f.UserID], f)
	}
	var out []Finding
	for _, user := range sortedUserKeys(byUser) {
		fps := mergeNetworks(byUser[user])
		best, bestSet := 0, []netSpan(nil)
		for _, a := range fps {
			if in.Prior[user][a.network] {
				continue
			}
			end := a.first.Add(p.SpreadWindow)
			var set []netSpan
			for _, b := range fps {
				if in.Prior[user][b.network] {
					continue
				}
				if !b.first.After(end) && !b.last.Before(a.first) {
					set = append(set, b)
				}
			}
			if len(set) > best {
				best, bestSet = len(set), set
			}
		}
		var f *Finding
		if best >= p.SpreadNetworks {
			s := StrengthNotable
			if best >= p.SpreadStrongNetworks {
				s = StrengthStrong
			}
			f = spreadFinding(user, fps, bestSet, s, ReasonAccountSpread)
		} else if a, b, ok := switched(fps, p); ok {
			f = spreadFinding(user, fps, []netSpan{a, b}, StrengthNotable, ReasonAccountSwitch)
		}
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}

type netSpan struct {
	network           string
	team              uuid.UUID
	first, last       time.Time
	touches           int
	submits, labTouch int
	subFirst, subLast time.Time // the span of the submissions alone
}

func mergeNetworks(fps []Footprint) []netSpan {
	m := map[string]*netSpan{}
	for _, f := range fps {
		s := m[f.Network]
		if s == nil {
			s = &netSpan{network: f.Network, team: f.TeamID, first: f.First, last: f.Last}
			m[f.Network] = s
		}
		if f.First.Before(s.first) {
			s.first = f.First
		}
		if f.Last.After(s.last) {
			s.last = f.Last
		}
		s.touches += f.Touches
		if f.Surface == SurfaceSubmission {
			s.submits += f.Touches
			if s.subFirst.IsZero() || f.First.Before(s.subFirst) {
				s.subFirst = f.First
			}
			if f.Last.After(s.subLast) {
				s.subLast = f.Last
			}
		} else {
			s.labTouch += f.Touches
		}
	}
	out := make([]netSpan, 0, len(m))
	for _, s := range m {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].first.Equal(out[j].first) {
			return out[i].first.Before(out[j].first)
		}
		return out[i].network < out[j].network
	})
	return out
}

// switched: networks A and B with submissions in the order A, B, A, more than SwitchGap apart (B lies inside A's span).
func switched(fps []netSpan, p Params) (netSpan, netSpan, bool) {
	for _, a := range fps {
		if a.submits == 0 {
			continue
		}
		for _, b := range fps {
			if b.network == a.network || b.submits == 0 {
				continue
			}
			if b.subFirst.Sub(a.subFirst) > p.SwitchGap && a.subLast.Sub(b.subLast) > p.SwitchGap {
				return a, b, true
			}
		}
	}
	return netSpan{}, netSpan{}, false
}

func spreadFinding(user uuid.UUID, all, set []netSpan, strength, reason string) *Finding {
	f := &Finding{
		Kind: KindAccountSpread, Strength: strength, Reason: reason, SubjectKey: "user:" + user.String(),
		UserIDs: []uuid.UUID{user}, DistinctNetworks: len(set),
	}
	if len(all) > 0 {
		f.TeamIDs = []uuid.UUID{all[0].team}
	}
	for i, s := range set {
		f.Networks = append(f.Networks, s.network)
		f.Submissions += s.submits
		f.LabTouches += s.labTouch
		if i == 0 || s.first.Before(f.From) {
			f.From = s.first
		}
		if s.last.After(f.To) {
			f.To = s.last
		}
	}
	return f
}

type teamNet struct {
	first, last         time.Time
	submits, labTouches int
	users               map[uuid.UUID]bool
}

// perNetwork groups the footprints by network and team. Excluded networks are left out.
func perNetwork(in Input, ex excluded, includeExcluded bool) map[string]map[uuid.UUID]*teamNet {
	out := map[string]map[uuid.UUID]*teamNet{}
	for _, f := range in.Footprints {
		if !includeExcluded && ex.has(f.Network) {
			continue
		}
		if out[f.Network] == nil {
			out[f.Network] = map[uuid.UUID]*teamNet{}
		}
		t := out[f.Network][f.TeamID]
		if t == nil {
			t = &teamNet{first: f.First, last: f.Last, users: map[uuid.UUID]bool{}}
			out[f.Network][f.TeamID] = t
		}
		if f.First.Before(t.first) {
			t.first = f.First
		}
		if f.Last.After(t.last) {
			t.last = f.Last
		}
		if f.Surface == SurfaceSubmission {
			t.submits += f.Touches
		} else {
			t.labTouches += f.Touches
		}
		t.users[f.UserID] = true
	}
	return out
}

// teamsShared: participants of two different teams act from one network inside one window, at least SharedMinTouches times.
func teamsShared(in Input, p Params, ex excluded) []Finding {
	nets := perNetwork(in, ex, false)
	type acc struct {
		f     Finding
		users map[uuid.UUID]bool
	}
	pairs := map[TeamPair]*acc{}
	for _, n := range sortedStrings(nets) {
		teams := sortedIDs(teamKeys(nets[n]))
		for i := range teams {
			for j := i + 1; j < len(teams); j++ {
				a, b := nets[n][teams[i]], nets[n][teams[j]]
				if a.submits+a.labTouches+b.submits+b.labTouches < p.SharedMinTouches {
					continue
				}
				if gap(a, b) > p.SharedWindow {
					continue
				}
				key := NewTeamPair(teams[i], teams[j])
				c := pairs[key]
				if c == nil {
					c = &acc{users: map[uuid.UUID]bool{}, f: Finding{
						Kind: KindTeamsShared, Strength: StrengthNotable, Reason: ReasonTeamsShared,
						SubjectKey: "teams:" + key.A.String() + ":" + key.B.String(), TeamIDs: []uuid.UUID{key.A, key.B},
						From: a.first,
					}}
					pairs[key] = c
				}
				c.f.Networks = append(c.f.Networks, n)
				c.f.DistinctNetworks++
				c.f.Submissions += a.submits + b.submits
				c.f.LabTouches += a.labTouches + b.labTouches
				for _, t := range []*teamNet{a, b} {
					for u := range t.users {
						c.users[u] = true
					}
					if t.first.Before(c.f.From) {
						c.f.From = t.first
					}
					if t.last.After(c.f.To) {
						c.f.To = t.last
					}
				}
			}
		}
	}
	var out []Finding
	for key, c := range pairs {
		if in.Behaviour[key] {
			c.f.Strength = StrengthStrong
		}
		c.f.UserIDs = sortedIDs(c.users)
		out = append(out, c.f)
	}
	return out
}

// gap is the time between the activity of two teams on one network (0 when they overlap).
func gap(a, b *teamNet) time.Duration {
	d := maxTime(a.first, b.first).Sub(minTime(a.last, b.last))
	if d < 0 {
		return 0
	}
	return d
}

// foreignNetwork: a member's submissions come from a network that is the home of another team and that none of their
// teammates uses.
func foreignNetwork(in Input, p Params, ex excluded) []Finding {
	nets := perNetwork(in, ex, false)
	var out []Finding
	seen := map[string]bool{}
	for _, f := range in.Footprints {
		if f.Surface != SurfaceSubmission || f.Touches < p.ForeignMinSubmits || ex.has(f.Network) {
			continue
		}
		own := nets[f.Network][f.TeamID]
		if own == nil {
			continue
		}
		teammates := false
		for u := range own.users {
			if u != f.UserID {
				teammates = true
			}
		}
		if teammates {
			continue
		}
		for _, home := range sortedIDs(teamKeys(nets[f.Network])) {
			if home == f.TeamID || !isHome(nets[f.Network][home].users, p) {
				continue
			}
			key := fmt.Sprintf("foreign:%s:%s", f.UserID, home)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, Finding{
				Kind: KindForeignNetwork, Strength: StrengthStrong, Reason: ReasonForeignNetwork, SubjectKey: key,
				TeamIDs: []uuid.UUID{f.TeamID, home}, UserIDs: []uuid.UUID{f.UserID}, Networks: []string{f.Network},
				DistinctNetworks: 1, Submissions: f.Touches, From: f.First, To: f.Last,
			})
		}
	}
	return out
}

// labTokenShared: one credential used from two networks at once, at least LabMinOverlaps times. Strong when one of the
// networks is the home of another team.
func labTokenShared(in Input, p Params) []Finding {
	homeOf := map[string]map[uuid.UUID]bool{}
	for n, teams := range perNetwork(in, excluded{}, true) {
		for t, tn := range teams {
			if isHome(tn.users, p) {
				if homeOf[n] == nil {
					homeOf[n] = map[uuid.UUID]bool{}
				}
				homeOf[n][t] = true
			}
		}
	}
	type key struct {
		user    uuid.UUID
		surface string
	}
	acc := map[key]*Finding{}
	for _, o := range in.LabOverlap {
		k := key{o.UserID, o.Surface}
		f := acc[k]
		if f == nil {
			f = &Finding{
				Kind: KindLabTokenShared, Strength: StrengthNotable, Reason: ReasonLabTokenShared,
				SubjectKey: fmt.Sprintf("labtoken:%s:%s", o.UserID, o.Surface), TeamIDs: []uuid.UUID{o.TeamID},
				UserIDs: []uuid.UUID{o.UserID}, From: o.From, To: o.To,
			}
			acc[k] = f
		}
		f.Networks = append(f.Networks, o.NetworkA, o.NetworkB)
		f.LabTouches += o.Overlaps
		f.DistinctNetworks = len(uniq(f.Networks))
		if o.From.Before(f.From) {
			f.From = o.From
		}
		if o.To.After(f.To) {
			f.To = o.To
		}
		for _, n := range []string{o.NetworkA, o.NetworkB} {
			for t := range homeOf[n] {
				if t != o.TeamID {
					f.Strength = StrengthStrong
				}
			}
		}
	}
	var out []Finding
	for _, f := range acc {
		if f.LabTouches >= p.LabMinOverlaps {
			f.Networks = uniq(f.Networks)
			out = append(out, *f)
		}
	}
	return out
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func teamKeys[V any](m map[uuid.UUID]V) map[uuid.UUID]bool {
	out := make(map[uuid.UUID]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func sortedIDs(m map[uuid.UUID]bool) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return string(out[i].Bytes()) < string(out[j].Bytes()) })
	return out
}

func sortedUserKeys[V any](m map[uuid.UUID]V) []uuid.UUID { return sortedIDs(teamKeys(m)) }

func sortedStrings[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
