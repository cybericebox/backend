package auth

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model"
	"github.com/cybericebox/backend/internal/model/rbac"
)

type accessResponse struct {
	// Version is users.access_version: it changes with every change of the caller's grants (also the ETag).
	Version int64
	// Platform is the expanded effective set at the platform (and the event keys effective in every event).
	Platform []authz.Key
	// Events lists the events where the caller holds a grant, with the expanded keys effective there.
	Events map[uuid.UUID][]authz.Key
}

// getAccess godoc
// @Summary  The effective access keys of the caller
// @Description The expanded set the frontends test membership in; wildcards and the platform-scope rule are resolved by the server. Events reached only through a platform grant are not enumerated.
// @Tags     auth
// @Produce  json
// @Success  200  {object}  response.Response{data=accessResponse}
// @Failure  401  {object}  response.Response
// @Router   /auth/access [get]
func (h *Handler) getAccess(ctx *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(ctx)
		return
	}
	if h.access == nil {
		response.AbortWithError(ctx, model.ErrPlatform.WithMessage("Access keys are not configured").Err())
		return
	}
	eff, err := h.access.Effective(ctx.Request.Context(), authz.Subject{UserID: claims.UserID, SignedIn: true, Version: claims.AccessVersion})
	if err != nil {
		response.AbortWithError(ctx, model.ErrPlatform.WithError(err).WithMessage("Failed to read access").Err())
		return
	}
	// The version moves with every change of a grant; an expiry changes the set without it, so the next expiry is part of
	// the tag.
	etag := `"` + strconv.FormatInt(claims.AccessVersion, 10) + "-" + strconv.FormatInt(expiryStamp(eff.NextExpiry), 10) + `"`
	ctx.Header("Cache-Control", "private, no-store")
	ctx.Header("ETag", etag)
	if ctx.GetHeader("If-None-Match") == etag {
		ctx.AbortWithStatus(http.StatusNotModified)
		return
	}
	response.AbortWithData(ctx, accessResponse{Version: claims.AccessVersion, Platform: eff.Platform, Events: eff.Events})
}

// expiryStamp is the next expiry as a number; 0 when no grant expires.
func expiryStamp(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
