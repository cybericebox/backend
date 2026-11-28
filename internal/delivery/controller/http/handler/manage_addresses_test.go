package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cybericebox/backend/internal/authz"
)

// Client addresses are platform-only (owner decision 2026-11-28, Q7: platform.addresses.read): no response struct of
// the event staff area (/events/:id/manage) carries one. The handler packages that serve /manage are scanned for
// struct fields named or tagged like a client address (IP, ClientIP, RemoteAddr, ...).
var clientAddressField = regexp.MustCompile(`(?i)^(ip|ipaddress|ipaddr|clientip|clientaddr|clientaddress|remoteaddr|remoteip|peerip|sourceip|srcip|lastip)$`)

var manageHandlerPackages = []string{"event", "eventAnalytics", "messaging", "mail", "imageRegistry", "resourceCalendar", "labview"}

func TestManageResponsesCarryNoClientAddress(t *testing.T) {
	fset := token.NewFileSet()
	scanned := 0
	for _, pkg := range manageHandlerPackages {
		files, err := filepath.Glob(filepath.Join(pkg, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			scanned++
			ast.Inspect(f, func(n ast.Node) bool {
				st, ok := n.(*ast.StructType)
				if !ok {
					return true
				}
				for _, field := range st.Fields.List {
					names := []string{}
					for _, id := range field.Names {
						names = append(names, id.Name)
					}
					if field.Tag != nil {
						tag := strings.Trim(field.Tag.Value, "`")
						if i := strings.Index(tag, `json:"`); i >= 0 {
							name, _, _ := strings.Cut(tag[i+len(`json:"`):], `"`)
							name, _, _ = strings.Cut(name, ",")
							names = append(names, name)
						}
					}
					for _, name := range names {
						if clientAddressField.MatchString(name) {
							t.Errorf("%s: field %q looks like a client address; /manage answers never carry one (platform.addresses.read is platform-only)", fset.Position(field.Pos()), name)
						}
					}
				}
				return true
			})
		}
	}
	if scanned == 0 {
		t.Fatal("no handler file scanned")
	}
}

// The routes that return the recorded client address declare platform.addresses.read as their data-level key.
func TestAddressRoutesDeclareTheAddressesKey(t *testing.T) {
	want := map[string]bool{"GET /api/admin/audit-log": false, "GET /api/admin/audit-log/export": false}
	for _, s := range buildRoutePolicy(t) {
		id := s.method + " " + s.path
		if _, ok := want[id]; !ok {
			continue
		}
		if s.decl == nil {
			t.Fatalf("%s declares nothing", id)
		}
		for _, k := range s.decl.Data {
			if k == authz.PlatformAddressesRead {
				want[id] = true
			}
		}
		for _, k := range s.decl.Keys() {
			if k == authz.PlatformAddressesRead {
				want[id] = true
			}
		}
	}
	for id, ok := range want {
		if !ok {
			t.Errorf("%s returns client addresses but does not declare %s", id, authz.PlatformAddressesRead)
		}
	}
}
