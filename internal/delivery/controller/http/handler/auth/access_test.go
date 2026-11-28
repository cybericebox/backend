package auth

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/model/rbac"
)

func accessRequest(t *testing.T, h *Handler, version int64, etag string, signedIn bool) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/access", func(c *gin.Context) {
		if signedIn {
			c.Request = c.Request.WithContext(rbac.ContextWithCurrentUserSession(c.Request.Context(), rbac.Claims{UserID: uuid.Must(uuid.NewV7()), AccessVersion: version}))
		}
		c.Next()
	}, h.getAccess)
	req := httptest.NewRequest(http.MethodGet, "/access", nil)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestGetAccessAnswersTheExpandedKeysWithTheVersionAsETag(t *testing.T) {
	event := uuid.Must(uuid.NewV7())
	h := &Handler{access: authz.NewEvaluator(authztest.Store{
		Platform: []authz.Grant{{Role: authz.CatalogReader}},
		Events:   map[uuid.UUID][]authz.Grant{event: {{Role: authz.EventObserver}}},
	}, nil)}
	w := accessRequest(t, h, 42, "", true)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"42-0"` || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("status %d headers %v", w.Code, w.Header())
	}
	var body struct {
		Data accessResponse
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	has := func(keys []authz.Key, k authz.Key) bool {
		for _, h := range keys {
			if h == k {
				return true
			}
		}
		return false
	}
	if body.Data.Version != 42 || !has(body.Data.Platform, authz.ExercisesRead) || has(body.Data.Platform, authz.ExercisesCreate) || !has(body.Data.Events[event], authz.EventRead) {
		t.Fatalf("body %+v", body.Data)
	}
	if again := accessRequest(t, h, 42, `"42-0"`, true); again.Code != http.StatusNotModified {
		t.Fatalf("same version: status %d", again.Code)
	}
	if changed := accessRequest(t, h, 43, `"42-0"`, true); changed.Code != http.StatusOK {
		t.Fatalf("new version: status %d", changed.Code)
	}
	if anon := accessRequest(t, h, 0, "", false); anon.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: status %d", anon.Code)
	}
}

// A grant that expires changes the set without moving the access version: the tag carries the nearest expiry, so it
// changes with it and a client that kept the old tag is not told "not modified".
func TestGetAccessETagCarriesTheNearestExpiry(t *testing.T) {
	soon, later := time.Now().Add(time.Hour).Truncate(time.Second), time.Now().Add(48*time.Hour).Truncate(time.Second)
	granted := func(grants ...authz.Grant) *Handler {
		return &Handler{access: authz.NewEvaluator(authztest.Store{Platform: grants}, nil)}
	}
	h := granted(authz.Grant{Role: authz.CatalogReader, ExpiresAt: later}, authz.Grant{Role: authz.CatalogAuthor, ExpiresAt: soon})
	tag := accessRequest(t, h, 7, "", true).Header().Get("ETag")
	if want := fmt.Sprintf(`"7-%d"`, soon.Unix()); tag != want {
		t.Fatalf("tag %s, want %s", tag, want)
	}
	if again := accessRequest(t, h, 7, tag, true); again.Code != http.StatusNotModified {
		t.Fatalf("same state: status %d", again.Code)
	}
	// The soonest grant ended: same version, the other grant is next, the old tag no longer matches.
	after := granted(authz.Grant{Role: authz.CatalogReader, ExpiresAt: later})
	if w := accessRequest(t, after, 7, tag, true); w.Code != http.StatusOK || w.Header().Get("ETag") == tag {
		t.Fatalf("after the expiry: status %d tag %s", w.Code, w.Header().Get("ETag"))
	}
}
