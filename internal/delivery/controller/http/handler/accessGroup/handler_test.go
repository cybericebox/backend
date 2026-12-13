package accessGroup_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	accessGroupHandler "github.com/cybericebox/backend/internal/delivery/controller/http/handler/accessGroup"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	accessGroupModel "github.com/cybericebox/backend/internal/model/accessGroup"
	"github.com/cybericebox/backend/internal/model/rbac"
	accessGroupUseCase "github.com/cybericebox/backend/internal/useCase/accessGroup"
)

type fakeUC struct {
	calls   []string
	grantIn accessGroupUseCase.GrantInput
	err     error
}

func (f *fakeUC) note(s string) { f.calls = append(f.calls, s) }
func (f *fakeUC) ListGroups(context.Context, bool) ([]accessGroupUseCase.Group, error) {
	f.note("list")
	return nil, f.err
}
func (f *fakeUC) GetGroup(context.Context, uuid.UUID) (accessGroupUseCase.GroupView, error) {
	f.note("get")
	return accessGroupUseCase.GroupView{}, f.err
}
func (f *fakeUC) CreateGroup(_ context.Context, name, _ string) (accessGroupUseCase.Group, error) {
	f.note("create " + name)
	return accessGroupUseCase.Group{Name: name}, f.err
}
func (f *fakeUC) UpdateGroup(context.Context, uuid.UUID, string, string) (accessGroupUseCase.Group, error) {
	f.note("update")
	return accessGroupUseCase.Group{}, f.err
}
func (f *fakeUC) ArchiveGroup(context.Context, uuid.UUID) error { f.note("archive"); return f.err }
func (f *fakeUC) AddMember(context.Context, uuid.UUID, uuid.UUID) error {
	f.note("add")
	return f.err
}
func (f *fakeUC) RemoveMember(context.Context, uuid.UUID, uuid.UUID) error {
	f.note("remove")
	return f.err
}
func (f *fakeUC) ListGroupGrants(context.Context, uuid.UUID) ([]accessGroupUseCase.Grant, error) {
	f.note("grants")
	return nil, f.err
}
func (f *fakeUC) GrantToGroup(_ context.Context, _ uuid.UUID, in accessGroupUseCase.GrantInput) (uuid.UUID, error) {
	f.note("grant")
	f.grantIn = in
	return uuid.Nil, f.err
}
func (f *fakeUC) RevokeFromGroup(context.Context, uuid.UUID, uuid.UUID) error {
	f.note("revoke")
	return f.err
}

type openProt struct{ stepUps *int }

func (openProt) RequirePermission(rbac.Permission) gin.HandlerFunc          { return func(*gin.Context) {} }
func (openProt) Route(_ authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc { return legacy }
func (p openProt) RequireStepUp(time.Duration, bool) gin.HandlerFunc {
	return func(*gin.Context) { *p.stepUps++ }
}

func serve(uc *fakeUC, method, path, body string) (*httptest.ResponseRecorder, int) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	stepUps := 0
	accessGroupHandler.New(uc, openProt{&stepUps}).Init(r.Group("api"))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, "/api/access/groups"+path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w, stepUps
}

func TestEveryChangeAsksForAStepUpAndReadsDoNot(t *testing.T) {
	g, u, gr := uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
	for _, tc := range []struct {
		method, path, body string
		stepUp             bool
		call               string
	}{
		{http.MethodGet, "", "", false, "list"},
		{http.MethodGet, "/" + g, "", false, "get"},
		{http.MethodGet, "/" + g + "/grants", "", false, "grants"},
		{http.MethodPost, "", `{"Name":"Jury"}`, true, "create Jury"},
		{http.MethodPatch, "/" + g, `{"Name":"Jury"}`, true, "update"},
		{http.MethodDelete, "/" + g, "", true, "archive"},
		{http.MethodPut, "/" + g + "/members/" + u, "", true, "add"},
		{http.MethodDelete, "/" + g + "/members/" + u, "", true, "remove"},
		{http.MethodPost, "/" + g + "/grants", `{"Role":"catalog_reader","Scope":"platform"}`, true, "grant"},
		{http.MethodDelete, "/" + g + "/grants/" + gr, "", true, "revoke"},
	} {
		uc := &fakeUC{}
		w, stepUps := serve(uc, tc.method, tc.path, tc.body)
		if w.Code != http.StatusOK {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body.String())
			continue
		}
		if len(uc.calls) != 1 || uc.calls[0] != tc.call {
			t.Errorf("%s %s: calls %v, want %q", tc.method, tc.path, uc.calls, tc.call)
		}
		if (stepUps == 1) != tc.stepUp || stepUps > 1 {
			t.Errorf("%s %s: step-up asked %d times, want %v", tc.method, tc.path, stepUps, tc.stepUp)
		}
	}
}

func TestRefusesBadInput(t *testing.T) {
	g := uuid.Must(uuid.NewV7()).String()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/nope", ""},
		{http.MethodPost, "", `{}`},
		{http.MethodPost, "", `not json`},
		{http.MethodPut, "/" + g + "/members/nope", ""},
		{http.MethodPost, "/" + g + "/grants", `{"Role":"catalog_reader","Scope":"team"}`},
		{http.MethodPost, "/" + g + "/grants", `{"Scope":"platform"}`},
	} {
		uc := &fakeUC{}
		if w, _ := serve(uc, tc.method, tc.path, tc.body); w.Code != http.StatusBadRequest || len(uc.calls) != 0 {
			t.Errorf("%s %s %q: %d, calls %v, want 400 and no call", tc.method, tc.path, tc.body, w.Code, uc.calls)
		}
	}
}

func TestGrantBodyReachesTheUseCase(t *testing.T) {
	g, e := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	uc := &fakeUC{}
	body := `{"Role":"event_observer","Scope":"event","EventID":"` + e.String() + `","ExpiresAt":"2026-12-01T00:00:00Z","Reason":"jury"}`
	if w, _ := serve(uc, http.MethodPost, "/"+g.String()+"/grants", body); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	in := uc.grantIn
	if in.Role != authz.EventObserver || in.Scope != authz.ScopeEvent || in.EventID != e || in.Reason != "jury" || in.ExpiresAt == nil {
		t.Fatalf("grant input = %+v", in)
	}
}

func TestDomainErrorsKeepTheirStatus(t *testing.T) {
	g := uuid.Must(uuid.NewV7()).String()
	for _, tc := range []struct {
		err  error
		code int
	}{
		{accessGroupModel.ErrGroupNotFound.Err(), http.StatusNotFound},
		{accessGroupModel.ErrOwnGroup.Err(), http.StatusForbidden},
		{accessGroupModel.ErrParticipantConflict.Err(), http.StatusConflict},
	} {
		if w, _ := serve(&fakeUC{err: tc.err}, http.MethodDelete, "/"+g, ""); w.Code != tc.code {
			t.Errorf("%v: %d, want %d", tc.err, w.Code, tc.code)
		}
	}
}
