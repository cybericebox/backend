package fairplay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/gofrs/uuid"
)

// The staff part of a finding never carries an address, a network, a prefix or a hash: not as a field, not in what it marshals to.

var addressTokens = map[string]bool{
	"address": true, "addresses": true, "ip": true, "ips": true, "prefix": true, "cidr": true, "hash": true,
	"subnet": true, "evidence": true, "footprint": true, "country": true, "city": true, "geo": true, "asn": true,
}

func tokens(name string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		if r == '_' {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 && (unicode.IsLower(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
			flush()
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// CheckNoAddressFields fails on any field of v (a struct type) that is address-shaped. A field named after networks may only
// be a count or a flag.
func checkNoAddressFields(t *testing.T, typ reflect.Type) {
	t.Helper()
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		for _, tok := range append(tokens(f.Name), tokens(strings.Split(f.Tag.Get("json"), ",")[0])...) {
			if addressTokens[tok] {
				t.Errorf("%s.%s: the staff part of a finding carries no address-like field", typ, f.Name)
			}
			if (tok == "network" || tok == "networks") && f.Type.Kind() != reflect.Int && f.Type.Kind() != reflect.Bool {
				t.Errorf("%s.%s: a network field of the staff part may only be a count or a flag", typ, f.Name)
			}
		}
		switch f.Type.Kind() {
		case reflect.String:
			if strings.Contains(strings.ToLower(f.Name), "net") && f.Name != "ClusterLabel" {
				t.Errorf("%s.%s: a text field named after a network", typ, f.Name)
			}
		case reflect.Struct:
			if f.Type != reflect.TypeOf(time.Time{}) && f.Type != reflect.TypeOf(uuid.UUID{}) {
				t.Errorf("%s.%s: unexpected nested struct in the staff part", typ, f.Name)
			}
		}
	}
}

func TestStaffFindingHasNoAddressField(t *testing.T) {
	checkNoAddressFields(t, reflect.TypeOf(StaffFinding{}))
}

var shapedLikeAddress = regexp.MustCompile(`(\d{1,3}\.){3}\d{1,3}|[0-9a-fA-F]{0,4}:[0-9a-fA-F]{0,4}:[0-9a-fA-F:]*|/\d{1,3}\b|[0-9a-f]{32,}`)

// Every kind of finding the detections can produce, marshalled the way the staff part is served, holds nothing shaped like an
// address, a network or a hash.
func TestStaffPartOfEveryKindMarshalsWithoutAnAddress(t *testing.T) {
	findings := []Finding{
		{Kind: KindAccountSpread, Strength: StrengthStrong, Reason: ReasonAccountSpread, SubjectKey: "user:" + id(1).String(), Networks: []string{"203.0.113.0/24"}},
		{Kind: KindTeamsShared, Strength: StrengthNotable, Reason: ReasonTeamsShared, SubjectKey: "teams:" + id(1).String() + ":" + id(2).String(), Networks: []string{"2001:db8:1::/48"}},
		{Kind: KindForeignNetwork, Strength: StrengthStrong, Reason: ReasonForeignNetwork, SubjectKey: "foreign:" + id(1).String() + ":" + id(2).String()},
		{Kind: KindLabTokenShared, Strength: StrengthNotable, Reason: ReasonLabTokenShared, SubjectKey: "labtoken:" + id(1).String() + ":vpn"},
		{Kind: KindTeamsShared, Strength: StrengthInfo, Reason: ReasonVenueNetwork, SubjectKey: subjectVenue, VenueExcluded: true},
	}
	for _, f := range findings {
		staff := StaffFinding{
			ID: id(9), Kind: f.Kind, Strength: f.Strength, Reason: f.Reason, TeamIDs: f.TeamIDs, UserIDs: f.UserIDs,
			DistinctNetworks: 3, Submissions: 5, LabTouches: 1, WindowFrom: t0, WindowTo: t0, ClusterLabel: defaultClusterLabel,
			VenueNetworkExcluded: f.VenueExcluded, UpdatedAt: t0,
		}
		raw, err := json.Marshal(staff)
		if err != nil {
			t.Fatal(err)
		}
		// The ids and the times are the only digits-and-colons content; strip them before looking for address shapes.
		text := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).ReplaceAllString(string(raw), "ID")
		text = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T[0-9:.]+Z`).ReplaceAllString(text, "TIME")
		if m := shapedLikeAddress.FindString(text); m != "" {
			t.Errorf("%s: the staff part holds %q: %s", f.Kind, m, raw)
		}
		// The staff key (the subject of the dedupe) is stored in the staff part too: no address in it either.
		if m := shapedLikeAddress.FindString(regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`).ReplaceAllString(f.SubjectKey, "ID")); m != "" {
			t.Errorf("%s: the subject key holds %q", f.Kind, m)
		}
	}
}

// querySections splits a sqlc query file into name -> text.
func querySections(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, part := range strings.Split(string(raw), "-- name: ")[1:] {
		name, body, _ := strings.Cut(part, " ")
		out[name] = body
	}
	return out
}

var privateTables = regexp.MustCompile(`fairplay_address_evidence|fairplay_address_footprints|fairplay_venue_networks`)

// The staff read selects the findings table only: no evidence, no footprint, no address column.
func TestStaffQueryReadsNoPrivateTable(t *testing.T) {
	sections := querySections(t, "../../delivery/repository/postgres/queries/fairplay.sql")
	body, ok := sections["ListFairplayFindingsForStaff"]
	if !ok {
		t.Fatal("ListFairplayFindingsForStaff is missing")
	}
	if privateTables.MatchString(body) {
		t.Fatal("the staff read touches a private table")
	}
	var code []string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") && !strings.HasPrefix(line, ":") {
			code = append(code, line)
		}
	}
	selected, _, _ := strings.Cut(strings.Join(code, "\n"), "FROM")
	selected = strings.TrimPrefix(strings.TrimSpace(selected), "SELECT")
	for _, col := range strings.Split(selected, ",") {
		col = strings.TrimSpace(col)
		for _, tok := range tokens(col[strings.LastIndex(col, " ")+1:]) {
			if tok == "address" || tok == "ip" || tok == "hash" || tok == "prefix" || tok == "evidence" || tok == "subject" {
				t.Errorf("the staff read selects %q", col)
			}
			if (tok == "network" || tok == "networks") && !strings.Contains(col, "distinct_networks") && col != "venue_network_excluded" {
				t.Errorf("the staff read selects %q", col)
			}
		}
	}
	if !strings.Contains(sections["ListFairplayFindingsForAdmin"], "fairplay_address_findings") || privateTables.MatchString(sections["ListFairplayFindingsForAdmin"]) {
		t.Error("the admin finding list must read the findings table only")
	}
}

// The private tables are named by the fairplay queries, the retention job, the account purge and the person's export, and by
// nothing else.
func TestPrivateTablesAreNamedOnlyWhereTheyBelong(t *testing.T) {
	queries, err := filepath.Glob("../../delivery/repository/postgres/queries/*.sql")
	if err != nil || len(queries) == 0 {
		t.Fatalf("queries not found: %v", err)
	}
	allowedFile := map[string]bool{"fairplay.sql": true}
	allowedQuery := map[string]bool{"PurgeDeletedAccountsPersonalData": true}
	for _, path := range queries {
		base := filepath.Base(path)
		if allowedFile[base] {
			continue
		}
		for name, body := range querySections(t, path) {
			if privateTables.MatchString(body) && !allowedQuery[name] {
				t.Errorf("%s: query %s reads a private fair play table", base, name)
			}
		}
	}
	// Within fairplay.sql the evidence is read by the admin evidence read and the person's export only.
	allowedEvidence := map[string]bool{
		"RefreshFairplayEvidence": true, "ListFairplayEvidenceForAdmin": true, "ExportUserFairplayEvidence": true,
		"PurgeFairplayEvidence": true, "ListFairplayFootprints": true, "PurgeFairplayFootprints": true,
		"RefreshFairplaySubmissionFootprints": true, "RefreshFairplayLabFootprints": true,
		"ListFairplayVenueNetworks": true, "AddFairplayVenueNetworks": true, "PurgeFairplayVenueNetworks": true,
	}
	for name, body := range querySections(t, "../../delivery/repository/postgres/queries/fairplay.sql") {
		if privateTables.MatchString(body) && !allowedEvidence[name] {
			t.Errorf("fairplay.sql: query %s reads a private table", name)
		}
	}
}

// Go code outside the fairplay package, the retention and export repositories and the handler reads the private queries through
// nothing: no other package names them.
func TestPrivateQueriesAreCalledOnlyWhereTheyBelong(t *testing.T) {
	private := regexp.MustCompile(`\b(ListFairplayFootprints|RefreshFairplaySubmissionFootprints|RefreshFairplayLabFootprints|ListFairplayVenueNetworks|AddFairplayVenueNetworks|PurgeFairplayVenueNetworks|RefreshFairplayEvidence|ListFairplayEvidenceForAdmin|ExportUserFairplayEvidence|PurgeFairplayEvidence|PurgeFairplayFootprints)\b`)
	allowed := []string{
		"/internal/useCase/fairplay/", "/internal/delivery/repository/retentionRepo/", "/internal/delivery/repository/userExportRepo/",
		"/internal/delivery/controller/http/handler/fairplay/", "/internal/delivery/repository/postgres/",
	}
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		slash := filepath.ToSlash(path)
		for _, a := range allowed {
			if strings.Contains("/internal/"+strings.TrimPrefix(slash, "../../"), a) {
				return nil
			}
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if m := private.FindString(string(raw)); m != "" {
			t.Errorf("%s uses %s: only the fairplay use case, the retention and export repositories and the admin handler may", slash, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
