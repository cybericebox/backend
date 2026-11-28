// Package accessGroup serves the admin API of the access groups (access-control spec A.3.14, N9 to N14, and the grants of
// a group). No UI uses it yet.
package accessGroup

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gofrs/uuid"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/controller/http/response"
	"github.com/cybericebox/backend/internal/model/rbac"
	secondFactorModel "github.com/cybericebox/backend/internal/model/secondFactor"
	accessGroupUseCase "github.com/cybericebox/backend/internal/useCase/accessGroup"
)

type IUseCase interface {
	ListGroups(ctx context.Context, includeArchived bool) ([]accessGroupUseCase.Group, error)
	GetGroup(ctx context.Context, id uuid.UUID) (accessGroupUseCase.GroupView, error)
	CreateGroup(ctx context.Context, name, description string) (accessGroupUseCase.Group, error)
	UpdateGroup(ctx context.Context, id uuid.UUID, name, description string) (accessGroupUseCase.Group, error)
	ArchiveGroup(ctx context.Context, id uuid.UUID) error
	AddMember(ctx context.Context, groupID, userID uuid.UUID) error
	RemoveMember(ctx context.Context, groupID, userID uuid.UUID) error
	ListGroupGrants(ctx context.Context, groupID uuid.UUID) ([]accessGroupUseCase.Grant, error)
	GrantToGroup(ctx context.Context, groupID uuid.UUID, in accessGroupUseCase.GrantInput) (uuid.UUID, error)
	RevokeFromGroup(ctx context.Context, groupID, grantID uuid.UUID) error
}

type IProtection interface {
	RequirePermission(rbac.Permission) gin.HandlerFunc
	Route(decl authz.Decl, legacy gin.HandlerFunc) gin.HandlerFunc
	RequireStepUp(maxAge time.Duration, requireFactor bool) gin.HandlerFunc
}

type Handler struct {
	useCase IUseCase
	prot    IProtection
}

func New(useCase IUseCase, prot IProtection) *Handler { return &Handler{useCase, prot} }

// Init mounts the routes. Reading needs one of the platform keys that pick a group to grant (A.3.14 N9; the fourth key
// of the row, event.staff.update at any event, has no scope source yet, so event staff do not reach the list); every change needs
// access.groups.manage, a step-up (§6.6) and, for the grants, the grant keys of the scope, which the use case checks
// against the body. The legacy gate of a change is the super admin: no other role held a right over groups.
func (h *Handler) Init(r *gin.RouterGroup) {
	pick := authz.AnyOf(authz.SourcePlatform, authz.AccessGroupsManage, authz.AccessGrantsCreate, authz.EventsStaffUpdate)
	read := h.prot.Route(pick, h.prot.RequirePermission(rbac.PermUsersRoleWrite))
	manage := h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.AccessGroupsManage), h.prot.RequirePermission(rbac.PermAll))
	stepUp := h.prot.RequireStepUp(secondFactorModel.StepUpWindow, false)

	groups := r.Group("access/groups")
	groups.GET("", read, h.list)
	groups.POST("", manage, stepUp, h.create)
	groups.GET(":id", read, h.get)
	groups.PATCH(":id", manage, stepUp, h.update)
	groups.DELETE(":id", manage, stepUp, h.archive)
	groups.PUT(":id/members/:userID", manage, stepUp, h.addMember)
	groups.DELETE(":id/members/:userID", manage, stepUp, h.removeMember)
	groups.GET(":id/grants", h.prot.Route(authz.AnyOf(authz.SourcePlatform, authz.AccessGroupsManage, authz.AccessGrantsRead), h.prot.RequirePermission(rbac.PermUsersRoleWrite)), h.listGrants)
	groups.POST(":id/grants", manage, stepUp, h.grant)
	groups.DELETE(":id/grants/:grantID", manage, stepUp, h.revoke)
}

type groupItem struct {
	ID          uuid.UUID  `json:"ID"`
	Name        string     `json:"Name"`
	Description string     `json:"Description"`
	CreatedBy   *uuid.UUID `json:"CreatedBy"`
	CreatedAt   time.Time  `json:"CreatedAt"`
	UpdatedAt   time.Time  `json:"UpdatedAt"`
	ArchivedAt  *time.Time `json:"ArchivedAt"`
	MemberCount int64      `json:"MemberCount"`
}

type memberItem struct {
	UserID    uuid.UUID  `json:"UserID"`
	Email     string     `json:"Email"`
	FirstName string     `json:"FirstName"`
	LastName  string     `json:"LastName"`
	AddedBy   *uuid.UUID `json:"AddedBy"`
	AddedAt   time.Time  `json:"AddedAt"`
}

type groupDetail struct {
	groupItem
	// Members is null for a caller without access.groups.manage.
	Members []memberItem `json:"Members"`
}

type grantItem struct {
	ID        uuid.UUID  `json:"ID"`
	Scope     string     `json:"Scope"`
	EventID   *uuid.UUID `json:"EventID"`
	Role      string     `json:"Role"`
	GrantedBy *uuid.UUID `json:"GrantedBy"`
	GrantedAt time.Time  `json:"GrantedAt"`
	ExpiresAt *time.Time `json:"ExpiresAt"`
	Reason    string     `json:"Reason"`
}

type groupRequest struct {
	Name        string `json:"Name" binding:"required"`
	Description string `json:"Description"`
}

type grantRequest struct {
	Role      string     `json:"Role" binding:"required"`
	Scope     string     `json:"Scope" binding:"required,oneof=platform event"`
	EventID   *uuid.UUID `json:"EventID"`
	ExpiresAt *time.Time `json:"ExpiresAt"`
	Reason    string     `json:"Reason"`
}

func toGroupItem(g accessGroupUseCase.Group) groupItem {
	return groupItem{g.ID, g.Name, g.Description, g.CreatedBy, g.CreatedAt, g.UpdatedAt, g.ArchivedAt, g.MemberCount}
}

func param(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.FromString(c.Param(name))
	if err != nil {
		response.AbortWithBadRequest(c, err)
		return uuid.Nil, false
	}
	return id, true
}

// list godoc
// @Summary  List the access groups
// @Tags     access
// @Produce  json
// @Param    archived  query  bool  false  "include the archived groups"
// @Success  200  {object}  response.Response{data=[]groupItem}
// @Router   /access/groups [get]
func (h *Handler) list(c *gin.Context) {
	groups, err := h.useCase.ListGroups(c.Request.Context(), c.Query("archived") == "true")
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	out := make([]groupItem, len(groups))
	for i, g := range groups {
		out[i] = toGroupItem(g)
	}
	response.AbortWithData(c, out)
}

// get godoc
// @Summary  One access group; the members only for a holder of access.groups.manage
// @Tags     access
// @Produce  json
// @Param    id  path  string  true  "group"
// @Success  200  {object}  response.Response{data=groupDetail}
// @Failure  404  {object}  response.Response
// @Router   /access/groups/{id} [get]
func (h *Handler) get(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	view, err := h.useCase.GetGroup(c.Request.Context(), id)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	out := groupDetail{groupItem: toGroupItem(view.Group)}
	if view.Members != nil {
		out.Members = make([]memberItem, len(view.Members))
		for i, m := range view.Members {
			out.Members[i] = memberItem{m.UserID, m.Email, m.FirstName, m.LastName, m.AddedBy, m.AddedAt}
		}
	}
	response.AbortWithData(c, out)
}

// create godoc
// @Summary  Create an access group
// @Tags     access
// @Accept   json
// @Produce  json
// @Param    body  body  groupRequest  true  "the group"
// @Success  200  {object}  response.Response{data=groupItem}
// @Failure  400  {object}  response.Response
// @Failure  409  {object}  response.Response
// @Router   /access/groups [post]
func (h *Handler) create(c *gin.Context) {
	var req groupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	g, err := h.useCase.CreateGroup(c.Request.Context(), req.Name, req.Description)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithData(c, toGroupItem(g))
}

// update godoc
// @Summary  Rename an access group or change its description; never a group the caller is in
// @Tags     access
// @Accept   json
// @Produce  json
// @Param    id    path  string        true  "group"
// @Param    body  body  groupRequest  true  "the group"
// @Success  200  {object}  response.Response{data=groupItem}
// @Failure  403  {object}  response.Response
// @Router   /access/groups/{id} [patch]
func (h *Handler) update(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	var req groupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	g, err := h.useCase.UpdateGroup(c.Request.Context(), id, req.Name, req.Description)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithData(c, toGroupItem(g))
}

// archive godoc
// @Summary  Archive an access group: its grants stop reaching the members; never a group the caller is in
// @Tags     access
// @Param    id  path  string  true  "group"
// @Success  200  {object}  response.Response
// @Failure  403  {object}  response.Response
// @Router   /access/groups/{id} [delete]
func (h *Handler) archive(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	if err := h.useCase.ArchiveGroup(c.Request.Context(), id); err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithSuccess(c)
}

// addMember godoc
// @Summary  Add a person to a group; the caller must be able to grant everything the group holds
// @Tags     access
// @Param    id      path  string  true  "group"
// @Param    userID  path  string  true  "the person"
// @Success  200  {object}  response.Response
// @Failure  403  {object}  response.Response
// @Failure  409  {object}  response.Response
// @Router   /access/groups/{id}/members/{userID} [put]
func (h *Handler) addMember(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	userID, ok := param(c, "userID")
	if !ok {
		return
	}
	if err := h.useCase.AddMember(c.Request.Context(), id, userID); err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithSuccess(c)
}

// removeMember godoc
// @Summary  Remove a person from a group; never the caller, never a group the caller is in
// @Tags     access
// @Param    id      path  string  true  "group"
// @Param    userID  path  string  true  "the person"
// @Success  200  {object}  response.Response
// @Failure  403  {object}  response.Response
// @Router   /access/groups/{id}/members/{userID} [delete]
func (h *Handler) removeMember(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	userID, ok := param(c, "userID")
	if !ok {
		return
	}
	if err := h.useCase.RemoveMember(c.Request.Context(), id, userID); err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithSuccess(c)
}

// listGrants godoc
// @Summary  The grants of a group, platform and event
// @Tags     access
// @Produce  json
// @Param    id  path  string  true  "group"
// @Success  200  {object}  response.Response{data=[]grantItem}
// @Router   /access/groups/{id}/grants [get]
func (h *Handler) listGrants(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	grants, err := h.useCase.ListGroupGrants(c.Request.Context(), id)
	if err != nil {
		response.AbortWithError(c, err)
		return
	}
	out := make([]grantItem, len(grants))
	for i, g := range grants {
		out[i] = grantItem{g.ID, string(g.Scope), g.EventID, string(g.Role), g.GrantedBy, g.GrantedAt, g.ExpiresAt, g.Reason}
	}
	response.AbortWithData(c, out)
}

// grant godoc
// @Summary  Give a built-in role to a group at the platform or at one event (delegation rule; never event_owner)
// @Tags     access
// @Accept   json
// @Produce  json
// @Param    id    path  string        true  "group"
// @Param    body  body  grantRequest  true  "the grant"
// @Success  200  {object}  response.Response
// @Failure  403  {object}  response.Response
// @Failure  409  {object}  response.Response
// @Router   /access/groups/{id}/grants [post]
func (h *Handler) grant(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	var req grantRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.AbortWithBadRequest(c, err)
		return
	}
	in := accessGroupUseCase.GrantInput{Role: authz.RoleName(req.Role), Scope: authz.ScopeType(req.Scope), ExpiresAt: req.ExpiresAt, Reason: req.Reason}
	if req.EventID != nil {
		in.EventID = *req.EventID
	}
	if _, err := h.useCase.GrantToGroup(c.Request.Context(), id, in); err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithSuccess(c)
}

// revoke godoc
// @Summary  Take a grant away from a group
// @Tags     access
// @Param    id       path  string  true  "group"
// @Param    grantID  path  string  true  "grant"
// @Success  200  {object}  response.Response
// @Failure  404  {object}  response.Response
// @Router   /access/groups/{id}/grants/{grantID} [delete]
func (h *Handler) revoke(c *gin.Context) {
	id, ok := param(c, "id")
	if !ok {
		return
	}
	grantID, ok := param(c, "grantID")
	if !ok {
		return
	}
	if err := h.useCase.RevokeFromGroup(c.Request.Context(), id, grantID); err != nil {
		response.AbortWithError(c, err)
		return
	}
	response.AbortWithSuccess(c)
}
