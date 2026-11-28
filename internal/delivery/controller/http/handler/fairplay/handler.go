// Package fairplay serves the platform admin the fair play address findings. Event staff have no route here: the staff view
// of the findings is not exposed yet (shadow mode), and when it is it carries no address (see useCase/fairplay).
package fairplay

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
	adminAuditUseCase "github.com/cybericebox/backend/internal/useCase/adminAudit"
	fairplayUseCase "github.com/cybericebox/backend/internal/useCase/fairplay"
)

type IUseCase interface {
	ListFairplayFindingsForAdmin(context.Context, uuid.UUID) ([]fairplayUseCase.StaffFinding, error)
	ListFairplayEvidenceForAdmin(context.Context, uuid.UUID) ([]fairplayUseCase.Evidence, error)
	FairplayFindingExists(context.Context, uuid.UUID) (bool, error)
	RecordAdminAction(ctx context.Context, entry adminAuditUseCase.Entry) error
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
	// platform.addresses.read: admin and super_admin only; no event staff key reaches it. Its legacy gate is the audit read.
	read := h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.PlatformAddressesRead), h.prot.RequirePermission(rbac.PermPlatformAuditRead))
	r.GET("admin/fairplay/findings", read, h.list)
	r.GET("admin/fairplay/findings/:findingID/evidence", read, h.evidence)
}

type findingItem struct {
	ID                   uuid.UUID   `json:"ID"`
	Kind                 string      `json:"Kind"`
	Strength             string      `json:"Strength"`
	Reason               string      `json:"Reason"`
	TeamIDs              []uuid.UUID `json:"TeamIDs"`
	UserIDs              []uuid.UUID `json:"UserIDs"`
	DistinctNetworks     int         `json:"DistinctNetworks"`
	Submissions          int         `json:"Submissions"`
	LabTouches           int         `json:"LabTouches"`
	WindowFrom           time.Time   `json:"WindowFrom"`
	WindowTo             time.Time   `json:"WindowTo"`
	ClusterLabel         string      `json:"ClusterLabel"`
	VenueNetworkExcluded bool        `json:"VenueNetworkExcluded"`
	UpdatedAt            time.Time   `json:"UpdatedAt"`
}

type listResponse struct {
	Findings []findingItem `json:"Findings"`
}

// list godoc
// @Summary  Fair play address findings of one event (the staff part: no address)
// @Description Recorded by the address scan, shadow mode included. Platform admins only; the addresses behind a finding are a separate read.
// @Tags     admin
// @Produce  json
// @Param    eventID  query  string  true  "the event"
// @Success  200  {object}  response.Response{data=listResponse}
// @Failure  400  {object}  response.Response
// @Router   /admin/fairplay/findings [get]
func (h *Handler) list(c *gin.Context) {
	eventID, err := uuid.FromString(c.Query("eventID"))
	if err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	rows, err := h.useCase.ListFairplayFindingsForAdmin(c.Request.Context(), eventID)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	out := listResponse{Findings: make([]findingItem, 0, len(rows))}
	for _, v := range rows {
		out.Findings = append(out.Findings, findingItem{
			ID: v.ID, Kind: v.Kind, Strength: v.Strength, Reason: v.Reason, TeamIDs: nonNil(v.TeamIDs), UserIDs: nonNil(v.UserIDs),
			DistinctNetworks: v.DistinctNetworks, Submissions: v.Submissions, LabTouches: v.LabTouches,
			WindowFrom: v.WindowFrom, WindowTo: v.WindowTo, ClusterLabel: v.ClusterLabel,
			VenueNetworkExcluded: v.VenueNetworkExcluded, UpdatedAt: v.UpdatedAt,
		})
	}
	response.AbortWithData(c, out)
}

type evidenceItem struct {
	UserID      uuid.UUID `json:"UserID"`
	Surface     string    `json:"Surface"`
	Address     string    `json:"Address"`
	Network     string    `json:"Network"`
	FirstSeenAt time.Time `json:"FirstSeenAt"`
	LastSeenAt  time.Time `json:"LastSeenAt"`
	Touches     int       `json:"Touches"`
}

type evidenceResponse struct {
	Evidence []evidenceItem `json:"Evidence"`
}

// evidence godoc
// @Summary  The addresses behind one fair play finding
// @Description Personal data, kept 90 days. Platform admins with platform.addresses.read only; every read is written to the admin journal. The person reads the same rows in the data export.
// @Tags     admin
// @Produce  json
// @Param    findingID  path  string  true  "the finding"
// @Success  200  {object}  response.Response{data=evidenceResponse}
// @Failure  400  {object}  response.Response
// @Router   /admin/fairplay/findings/{findingID}/evidence [get]
func (h *Handler) evidence(c *gin.Context) {
	claims, ok := rbac.CurrentUserSessionFromContext(c.Request.Context())
	if !ok {
		response.AbortWithUnauthenticated(c)
		return
	}
	findingID, err := uuid.FromString(c.Param("findingID"))
	if err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	exists, err := h.useCase.FairplayFindingExists(c.Request.Context(), findingID)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	if !exists {
		response.AbortWithNotFound(c)
		return
	}
	// A GET is not audited by the middleware; a read of addresses is written to the journal on purpose, and BEFORE the
	// addresses are read: when the journal cannot be written nothing is returned (fail closed).
	if auditErr := h.useCase.RecordAdminAction(c.Request.Context(), adminAuditUseCase.Entry{
		ActorID: claims.UserID, Permission: string(rbac.PermPlatformAuditRead), Method: c.Request.Method, Route: c.FullPath(),
		ResponseStatus: 200, Target: "fairplay-finding:" + findingID.String(),
	}); auditErr != nil {
		response.AbortWithError(c, auditErr)
		return
	}
	rows, err := h.useCase.ListFairplayEvidenceForAdmin(c.Request.Context(), findingID)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	out := evidenceResponse{Evidence: make([]evidenceItem, 0, len(rows))}
	for _, v := range rows {
		out.Evidence = append(out.Evidence, evidenceItem{
			UserID: v.UserID, Surface: v.Surface, Address: v.Address, Network: v.Network,
			FirstSeenAt: v.FirstSeenAt, LastSeenAt: v.LastSeenAt, Touches: v.Touches,
		})
	}
	response.AbortWithData(c, out)
}

func nonNil(in []uuid.UUID) []uuid.UUID {
	if in == nil {
		return []uuid.UUID{}
	}
	return in
}
