package fairplay

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	fairplayUseCase "github.com/cybericebox/backend/internal/useCase/fairplay"
)

type fakeUseCase struct {
	exists     bool
	auditErr   error
	audited    int
	evidenceRd int
}

func (f *fakeUseCase) ListFairplayFindingsForAdmin(context.Context, uuid.UUID) ([]fairplayUseCase.StaffFinding, error) {
	return nil, nil
}

func (f *fakeUseCase) ListFairplayEvidenceForAdmin(context.Context, uuid.UUID) ([]fairplayUseCase.Evidence, error) {
	f.evidenceRd++
	return []fairplayUseCase.Evidence{{Address: "203.0.113.7"}}, nil
}

func (f *fakeUseCase) FairplayFindingExists(context.Context, uuid.UUID) (bool, error) {
	return f.exists, nil
}

func (f *fakeUseCase) RecordAdminAction(context.Context, adminAuditUseCase.Entry) error {
	f.audited++
	return f.auditErr
}

func callEvidence(t *testing.T, uc *fakeUseCase) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, engine := gin.CreateTestContext(rec)
	engine.GET("/admin/fairplay/findings/:findingID/evidence", func(c *gin.Context) {
		c.Request = c.Request.WithContext(rbac.ContextWithCurrentUserSession(c.Request.Context(), rbac.Claims{UserID: uuid.Must(uuid.NewV7())}))
		(&Handler{useCase: uc}).evidence(c)
		// The error middleware of the router answers a recorded error with its status; a plain error is a 500.
		if _, failed := c.Get(response.ErrorCtxKey); failed {
			c.Status(http.StatusInternalServerError)
		}
	})
	_ = c
	req := httptest.NewRequest(http.MethodGet, "/admin/fairplay/findings/"+uuid.Must(uuid.NewV7()).String()+"/evidence", nil)
	engine.ServeHTTP(rec, req)
	return rec
}

// The read of the addresses is journaled first; when the journal fails nothing is returned, and an unknown finding is a 404
// without a journal row.
func TestEvidenceIsAuditedBeforeItIsReturned(t *testing.T) {
	ok := &fakeUseCase{exists: true}
	if rec := callEvidence(t, ok); rec.Code != http.StatusOK || ok.audited != 1 || ok.evidenceRd != 1 {
		t.Fatalf("ok: status %d audited %d read %d", rec.Code, ok.audited, ok.evidenceRd)
	}
	failing := &fakeUseCase{exists: true, auditErr: errors.New("journal down")}
	rec := callEvidence(t, failing)
	if rec.Code != http.StatusInternalServerError || failing.evidenceRd != 0 || rec.Body.String() != "" && containsAddress(rec.Body.String()) {
		t.Fatalf("audit failure: status %d read %d body %s", rec.Code, failing.evidenceRd, rec.Body.String())
	}
	missing := &fakeUseCase{exists: false}
	if rec := callEvidence(t, missing); rec.Code != http.StatusNotFound || missing.audited != 0 || missing.evidenceRd != 0 {
		t.Fatalf("unknown finding: status %d audited %d read %d", rec.Code, missing.audited, missing.evidenceRd)
	}
}

func containsAddress(s string) bool {
	for i := 0; i+len("203.0.113.7") <= len(s); i++ {
		if s[i:i+len("203.0.113.7")] == "203.0.113.7" {
			return true
		}
	}
	return false
}
