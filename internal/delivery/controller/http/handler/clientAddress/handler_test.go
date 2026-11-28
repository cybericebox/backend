package clientAddress_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	clientAddressHandler "github.com/cybericebox/backend/internal/delivery/controller/http/handler/clientAddress"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
	clientAddressUseCase "github.com/cybericebox/backend/internal/useCase/clientAddress"
)

type fakeUC struct {
	got clientAddressUseCase.Filter
	res clientAddressUseCase.Result
	err error
}

func (f *fakeUC) ListClientAddresses(_ context.Context, filter clientAddressUseCase.Filter) (clientAddressUseCase.Result, error) {
	f.got = filter
	return f.res, f.err
}

type openProt struct{}

func (openProt) RequirePermission(rbac.Permission) gin.HandlerFunc          { return func(*gin.Context) {} }
func (openProt) Route(_ authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc { return legacy }

func serve(uc *fakeUC, query string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(response.WithErrorHandler)
	clientAddressHandler.New(uc, openProt{}).Init(r.Group("api"))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/client-addresses"+query, nil))
	return w
}

func TestParsesTheFilter(t *testing.T) {
	user := uuid.Must(uuid.NewV7())
	uc := &fakeUC{}
	w := serve(uc, "?userID="+user.String()+"&surface=vpn&from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z&limit=25")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	f := uc.got
	if f.UserID != user || f.Surface != "vpn" || f.Limit != 25 || f.From == nil || f.To == nil || !f.From.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("filter = %+v", f)
	}
}

func TestRefusesBadInput(t *testing.T) {
	user := uuid.Must(uuid.NewV7()).String()
	for _, query := range []string{"", "?userID=nope", "?userID=" + user + "&from=yesterday", "?userID=" + user + "&limit=0", "?userID=" + user + "&limit=501"} {
		if w := serve(&fakeUC{}, query); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", query, w.Code)
		}
	}
	if w := serve(&fakeUC{err: clientAddressUseCase.ErrInvalidFilter}, "?userID="+user+"&surface=bogus"); w.Code != http.StatusBadRequest {
		t.Errorf("a bad surface is a client error: %d", w.Code)
	}
}

func TestResponseShape(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	uc := &fakeUC{res: clientAddressUseCase.Result{
		LabAddresses:   []clientAddressUseCase.LabAddress{{Surface: "web", Address: "203.0.113.7", EventID: &event, EventName: "CTF", TeamName: "Red"}},
		SignInAttempts: []clientAddressUseCase.SignInAttempt{{Method: "password", Outcome: "success", IP: "203.0.113.8"}},
	}}
	w := serve(uc, "?userID="+uuid.Must(uuid.NewV7()).String())
	var env struct {
		Data struct {
			LabAddresses   []map[string]any
			SignInAttempts []map[string]any
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || len(env.Data.LabAddresses) != 1 || len(env.Data.SignInAttempts) != 1 {
		t.Fatalf("body %s (%v)", w.Body.String(), err)
	}
	if env.Data.LabAddresses[0]["Address"] != "203.0.113.7" || env.Data.SignInAttempts[0]["IP"] != "203.0.113.8" {
		t.Fatalf("body %s", w.Body.String())
	}
}
