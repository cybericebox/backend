// Package clientAddress serves the platform admin the client addresses kept for one person. No UI uses it yet.
package clientAddress

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
	clientAddressUseCase "github.com/cybericebox/backend/internal/useCase/clientAddress"
)

type IUseCase interface {
	ListClientAddresses(context.Context, clientAddressUseCase.Filter) (clientAddressUseCase.Result, error)
}

type IProtection interface {
	RequirePermission(rbac.Permission) gin.HandlerFunc
	Route(decl authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc
}

type Handler struct {
	useCase IUseCase
	prot    IProtection
}

func New(useCase IUseCase, prot IProtection) *Handler { return &Handler{useCase, prot} }

func (h *Handler) Init(r *gin.RouterGroup) {
	// TODO(authz-p1b): declare platform.addresses.read (and its legacy permission) once it is on develop; until then the
	// closest existing admin key, the audit read, gates it. Platform admins only: no event staff key reaches it.
	read := h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.PlatformAuditRead), h.prot.RequirePermission(rbac.PermPlatformAuditRead))
	r.GET("admin/client-addresses", read, h.list)
}

type labAddressItem struct {
	Surface     string     `json:"Surface"`
	Address     string     `json:"Address"`
	EventID     *uuid.UUID `json:"EventID"`
	EventName   string     `json:"EventName"`
	TeamName    string     `json:"TeamName"`
	FirstSeenAt time.Time  `json:"FirstSeenAt"`
	LastSeenAt  time.Time  `json:"LastSeenAt"`
}

type signInItem struct {
	Method    string    `json:"Method"`
	Outcome   string    `json:"Outcome"`
	IP        string    `json:"IP"`
	CreatedAt time.Time `json:"CreatedAt"`
}

type listResponse struct {
	LabAddresses   []labAddressItem `json:"LabAddresses"`
	SignInAttempts []signInItem     `json:"SignInAttempts"`
}

// list godoc
// @Summary  Client addresses kept for one person (lab web, console, VPN and sign-in attempts), newest first
// @Description Personal data, kept 90 days. Platform admins only; the person reads the same in the data export.
// @Tags     admin
// @Produce  json
// @Param    userID   query  string  true   "the person"
// @Param    surface  query  string  false  "web, console, vpn or sign-in (empty: everything)"
// @Param    from     query  string  false  "seen not before (RFC3339)"
// @Param    to       query  string  false  "seen not after (RFC3339)"
// @Param    limit    query  int     false  "at most this many rows of each list, 1-500 (default 100)"
// @Success  200  {object}  response.Response{data=listResponse}
// @Failure  400  {object}  response.Response
// @Router   /admin/client-addresses [get]
func (h *Handler) list(c *gin.Context) {
	filter, err := parseFilter(c)
	if err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	res, err := h.useCase.ListClientAddresses(c.Request.Context(), filter)
	if err != nil {
		if errors.Is(err, clientAddressUseCase.ErrInvalidFilter) {
			response.AbortWithBadRequest(c, err)
			return
		}
		response.AbortWithError(c, err)
		return
	}
	out := listResponse{LabAddresses: make([]labAddressItem, 0, len(res.LabAddresses)), SignInAttempts: make([]signInItem, 0, len(res.SignInAttempts))}
	for _, v := range res.LabAddresses {
		out.LabAddresses = append(out.LabAddresses, labAddressItem{v.Surface, v.Address, v.EventID, v.EventName, v.TeamName, v.FirstSeenAt, v.LastSeenAt})
	}
	for _, v := range res.SignInAttempts {
		out.SignInAttempts = append(out.SignInAttempts, signInItem{v.Method, v.Outcome, v.IP, v.CreatedAt})
	}
	response.AbortWithData(c, out)
}

func parseFilter(c *gin.Context) (clientAddressUseCase.Filter, error) {
	f := clientAddressUseCase.Filter{Surface: c.Query("surface")}
	id, err := uuid.FromString(c.Query("userID"))
	if err != nil {
		return f, clientAddressUseCase.ErrInvalidFilter
	}
	f.UserID = id
	for key, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if raw := c.Query(key); raw != "" {
			at, parseErr := time.Parse(time.RFC3339, raw)
			if parseErr != nil {
				return f, clientAddressUseCase.ErrInvalidFilter
			}
			*dst = &at
		}
	}
	if raw := c.Query("limit"); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > clientAddressUseCase.MaxLimit {
			return f, clientAddressUseCase.ErrInvalidFilter
		}
		f.Limit = int32(n) //nolint:gosec // bounded above
	}
	return f, nil
}
