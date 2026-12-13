// Package accessGroup is the admin side of the access groups (access-control spec §5.1, §6.4, Q17): a named set of
// people that holds built-in roles at the platform or at one event, like a person. A member holds what the group
// holds while the group is not archived.
//
// The rules of §6.4 live here, not in the route gate, because they depend on the request body:
//   - the delegation rule: a group is given only what the caller holds at that scope, and a member is added only by
//     someone who could grant everything the group holds;
//   - nobody changes their own access: no change to a group the caller is in, no own membership change;
//   - the owner of an event is a person, never a group; a role that holds "*" is not given to a group;
//   - an approved participant cannot become staff of the event, so no member of a group that holds a grant at an event
//     is such a participant.
//
// The grants themselves reach the members through the evaluator (the grant queries join the memberships), and every
// change bumps users.access_version of the people it reaches in the same transaction (migration 0264).
package accessGroup

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	"github.com/cybericebox/backend/internal/model"
	accessGroupModel "github.com/cybericebox/backend/internal/model/accessGroup"
	"github.com/cybericebox/backend/internal/model/rbac"
)

const (
	maxNameLength        = 120
	maxDescriptionLength = 1000
	maxReasonLength      = 500
)

// Repository is what the use case reads and writes: a part of the sqlc queries. A transaction hands out the same
// interface bound to the transaction.
type Repository interface {
	CreateAccessGroup(ctx context.Context, arg postgres.CreateAccessGroupParams) (postgres.CreateAccessGroupRow, error)
	GetAccessGroup(ctx context.Context, id uuid.UUID) (postgres.GetAccessGroupRow, error)
	LockAccessGroup(ctx context.Context, id uuid.UUID) (postgres.LockAccessGroupRow, error)
	ListAccessGroups(ctx context.Context, includeArchived bool) ([]postgres.ListAccessGroupsRow, error)
	UpdateAccessGroup(ctx context.Context, arg postgres.UpdateAccessGroupParams) (postgres.UpdateAccessGroupRow, error)
	ArchiveAccessGroup(ctx context.Context, id uuid.UUID) (int64, error)
	ListAccessGroupMembers(ctx context.Context, groupID uuid.UUID) ([]postgres.ListAccessGroupMembersRow, error)
	IsAccessGroupMember(ctx context.Context, arg postgres.IsAccessGroupMemberParams) (bool, error)
	AddAccessGroupMember(ctx context.Context, arg postgres.AddAccessGroupMemberParams) (int64, error)
	RemoveAccessGroupMember(ctx context.Context, arg postgres.RemoveAccessGroupMemberParams) (int64, error)
	ListAccessGroupGrants(ctx context.Context, subjectID uuid.UUID) ([]postgres.ListAccessGroupGrantsRow, error)
	ListLiveAccessGroupGrants(ctx context.Context, subjectID uuid.UUID) ([]postgres.ListLiveAccessGroupGrantsRow, error)
	InsertGroupPlatformGrant(ctx context.Context, arg postgres.InsertGroupPlatformGrantParams) (uuid.UUID, error)
	InsertGroupEventGrant(ctx context.Context, arg postgres.InsertGroupEventGrantParams) (uuid.UUID, error)
	DeleteGroupPlatformGrant(ctx context.Context, arg postgres.DeleteGroupPlatformGrantParams) (string, error)
	DeleteGroupEventGrant(ctx context.Context, arg postgres.DeleteGroupEventGrantParams) (postgres.DeleteGroupEventGrantRow, error)
	ListGroupMemberParticipants(ctx context.Context, arg postgres.ListGroupMemberParticipantsParams) ([]uuid.UUID, error)
	IsApprovedParticipant(ctx context.Context, arg postgres.IsApprovedParticipantParams) (bool, error)
	AccessEventExists(ctx context.Context, id uuid.UUID) (bool, error)
	AccessUserRole(ctx context.Context, id uuid.UUID) (string, error)
	AccessUserStoredRole(ctx context.Context, id uuid.UUID) (string, error)
	LockEventUserAccess(ctx context.Context, arg postgres.LockEventUserAccessParams) error
	InsertAccessGroupLog(ctx context.Context, arg postgres.InsertAccessGroupLogParams) error
}

// UnitOfWorker opens a transaction over the repository.
type UnitOfWorker = postgres.IUnitOfWorker[Repository]

// Groups serves the access groups.
type Groups struct {
	repo  Repository
	uow   UnitOfWorker
	authz authz.Authorizer
	now   func() time.Time
}

// New builds the use case; now is the clock (nil: time.Now).
func New(repo Repository, uow UnitOfWorker, a authz.Authorizer, now func() time.Time) *Groups {
	if now == nil {
		now = time.Now
	}
	return &Groups{repo: repo, uow: uow, authz: a, now: now}
}

// Group is a group with the number of its members.
type Group struct {
	ID          uuid.UUID
	Name        string
	Description string
	CreatedBy   *uuid.UUID
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ArchivedAt  *time.Time
	MemberCount int64
}

// Member is one member of a group.
type Member struct {
	UserID    uuid.UUID
	Email     string
	FirstName string
	LastName  string
	AddedBy   *uuid.UUID
	AddedAt   time.Time
}

// GroupView is a group with its members. Members are nil for a caller without access.groups.manage (spec A.3.14 N9).
type GroupView struct {
	Group
	Members []Member
}

// Grant is a role granted to a group at the platform or at one event.
type Grant struct {
	ID        uuid.UUID
	Scope     authz.ScopeType
	EventID   *uuid.UUID
	Role      authz.RoleName
	GrantedBy *uuid.UUID
	GrantedAt time.Time
	ExpiresAt *time.Time
	Reason    string
}

// GrantInput is a grant to make: Scope is platform or event (then EventID is set).
type GrantInput struct {
	Role      authz.RoleName
	Scope     authz.ScopeType
	EventID   uuid.UUID
	ExpiresAt *time.Time
	Reason    string
}

// caller is the signed-in user of the request as the evaluator sees them.
func caller(ctx context.Context) (authz.Subject, error) {
	claims, ok := rbac.CurrentUserSessionFromContext(ctx)
	if !ok {
		return authz.Subject{}, model.ErrPlatform.WithMessage("no session on the request").Err()
	}
	return authz.Subject{UserID: claims.UserID, SignedIn: true, Version: claims.AccessVersion}, nil
}

func nullID(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }

func idPtr(n uuid.NullUUID) *uuid.UUID {
	if !n.Valid {
		return nil
	}
	id := n.UUID
	return &id
}

func timePtr(t pgtype.Timestamptz) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time
	return &v
}

func platformErr(err error, msg string) error {
	return model.ErrPlatform.WithError(err).WithMessage(msg).Err()
}

// cleanName trims and validates the name and the description of a group.
func cleanName(name, description string) (string, string, error) {
	name = strings.TrimSpace(name)
	description = strings.TrimSpace(description)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength || utf8.RuneCountInString(description) > maxDescriptionLength {
		return "", "", accessGroupModel.ErrGroupNameInvalid.Err()
	}
	return name, description, nil
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// ListGroups lists the groups, the archived ones too when asked. No members.
func (u *Groups) ListGroups(ctx context.Context, includeArchived bool) ([]Group, error) {
	rows, err := u.repo.ListAccessGroups(ctx, includeArchived)
	if err != nil {
		return nil, platformErr(err, "Failed to list access groups")
	}
	out := make([]Group, len(rows))
	for i, r := range rows {
		out[i] = Group{r.ID, r.Name, r.Description, idPtr(r.CreatedBy), r.CreatedAt, r.UpdatedAt, timePtr(r.ArchivedAt), r.MemberCount}
	}
	return out, nil
}

// GetGroup reads one group. The members are listed only for a caller who holds access.groups.manage.
func (u *Groups) GetGroup(ctx context.Context, id uuid.UUID) (GroupView, error) {
	s, err := caller(ctx)
	if err != nil {
		return GroupView{}, err
	}
	row, err := u.repo.GetAccessGroup(ctx, id)
	if err != nil {
		return GroupView{}, notFoundOr(err, "Failed to read the access group")
	}
	view := GroupView{Group: Group{row.ID, row.Name, row.Description, idPtr(row.CreatedBy), row.CreatedAt, row.UpdatedAt, timePtr(row.ArchivedAt), row.MemberCount}}
	manage, err := u.authz.Check(ctx, s, authz.AccessGroupsManage, authz.PlatformScope())
	if err != nil {
		return GroupView{}, platformErr(err, "Failed to check the access")
	}
	if !manage {
		return view, nil
	}
	members, err := u.repo.ListAccessGroupMembers(ctx, id)
	if err != nil {
		return GroupView{}, platformErr(err, "Failed to list the members of the group")
	}
	view.Members = make([]Member, len(members))
	for i, m := range members {
		view.Members[i] = Member{m.UserID, m.Email, m.FirstName, m.LastName, idPtr(m.AddedBy), m.AddedAt}
	}
	return view, nil
}

func notFoundOr(err error, msg string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return accessGroupModel.ErrGroupNotFound.Err()
	}
	return platformErr(err, msg)
}

// CreateGroup creates a group.
func (u *Groups) CreateGroup(ctx context.Context, name, description string) (Group, error) {
	s, err := caller(ctx)
	if err != nil {
		return Group{}, err
	}
	name, description, err = cleanName(name, description)
	if err != nil {
		return Group{}, err
	}
	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return Group{}, err
	}
	defer func() { _ = uow.Restore() }()
	row, err := repo.CreateAccessGroup(txCtx, postgres.CreateAccessGroupParams{Name: name, Description: description, CreatedBy: nullID(s.UserID)})
	if err != nil {
		if isUniqueViolation(err) {
			return Group{}, accessGroupModel.ErrGroupNameTaken.Err()
		}
		return Group{}, platformErr(err, "Failed to create the access group")
	}
	if err := u.log(txCtx, repo, s, "group.create", row.ID, row.ID, "group", "", "", authz.ScopePlatform, uuid.Nil); err != nil {
		return Group{}, err
	}
	if err := uow.Save(); err != nil {
		return Group{}, platformErr(err, "Failed to save the access group")
	}
	return Group{row.ID, row.Name, row.Description, idPtr(row.CreatedBy), row.CreatedAt, row.UpdatedAt, timePtr(row.ArchivedAt), row.MemberCount}, nil
}

// lockGroup locks the group row for the transaction and refuses a group the caller is in (spec §6.4) or an archived one
// when the change needs a live group.
func (u *Groups) lockGroup(ctx context.Context, repo Repository, s authz.Subject, id uuid.UUID, needLive bool) error {
	row, err := repo.LockAccessGroup(ctx, id)
	if err != nil {
		return notFoundOr(err, "Failed to lock the access group")
	}
	member, err := repo.IsAccessGroupMember(ctx, postgres.IsAccessGroupMemberParams{GroupID: id, UserID: s.UserID})
	if err != nil {
		return platformErr(err, "Failed to check the membership")
	}
	if member {
		return accessGroupModel.ErrOwnGroup.Err()
	}
	if needLive && row.ArchivedAt.Valid {
		return accessGroupModel.ErrGroupArchived.Err()
	}
	return nil
}

// UpdateGroup renames a group or changes its description.
func (u *Groups) UpdateGroup(ctx context.Context, id uuid.UUID, name, description string) (Group, error) {
	s, err := caller(ctx)
	if err != nil {
		return Group{}, err
	}
	name, description, err = cleanName(name, description)
	if err != nil {
		return Group{}, err
	}
	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return Group{}, err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, id, true); err != nil {
		return Group{}, err
	}
	if err := u.requireHoldsGroup(ctx, txCtx, repo, s, id); err != nil {
		return Group{}, err
	}
	row, err := repo.UpdateAccessGroup(txCtx, postgres.UpdateAccessGroupParams{ID: id, Name: name, Description: description})
	if err != nil {
		if isUniqueViolation(err) {
			return Group{}, accessGroupModel.ErrGroupNameTaken.Err()
		}
		return Group{}, notFoundOr(err, "Failed to update the access group")
	}
	if err := u.log(txCtx, repo, s, "group.update", id, id, "group", "", "", authz.ScopePlatform, uuid.Nil); err != nil {
		return Group{}, err
	}
	if err := uow.Save(); err != nil {
		return Group{}, platformErr(err, "Failed to save the access group")
	}
	return Group{row.ID, row.Name, row.Description, idPtr(row.CreatedBy), row.CreatedAt, row.UpdatedAt, timePtr(row.ArchivedAt), row.MemberCount}, nil
}

// ArchiveGroup archives a group: its grants stop reaching the members at once (the next request of each).
func (u *Groups) ArchiveGroup(ctx context.Context, id uuid.UUID) error {
	s, err := caller(ctx)
	if err != nil {
		return err
	}
	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, id, true); err != nil {
		return err
	}
	if err := u.requireHoldsGroup(ctx, txCtx, repo, s, id); err != nil {
		return err
	}
	if _, err := repo.ArchiveAccessGroup(txCtx, id); err != nil {
		return platformErr(err, "Failed to archive the access group")
	}
	if err := u.log(txCtx, repo, s, "group.archive", id, id, "group", "", "", authz.ScopePlatform, uuid.Nil); err != nil {
		return err
	}
	if err := uow.Save(); err != nil {
		return platformErr(err, "Failed to save the access group")
	}
	return nil
}

// AddMember adds a person to a group. The caller must be able to grant everything the group holds, and no member
// may be an approved participant of an event where the group holds a grant.
func (u *Groups) AddMember(ctx context.Context, groupID, userID uuid.UUID) error {
	s, err := caller(ctx)
	if err != nil {
		return err
	}
	if userID == s.UserID {
		return accessGroupModel.ErrOwnMembership.Err()
	}
	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, groupID, true); err != nil {
		return err
	}
	targetRole, err := repo.AccessUserRole(txCtx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return accessGroupModel.ErrMemberNotFound.Err()
	}
	if err != nil {
		return platformErr(err, "Failed to check the person")
	}
	// "Manage only lower" (spec §6.4): the caller changes the access only of an account they manage, so a group never
	// lifts an account the caller could not touch.
	if claims, ok := rbac.CurrentUserSessionFromContext(ctx); !ok || !rbac.CanManageAccount(claims.Role, rbac.Role(targetRole)) {
		return accessGroupModel.ErrNotHeld.Err()
	}
	held, err := repo.ListLiveAccessGroupGrants(txCtx, groupID)
	if err != nil {
		return platformErr(err, "Failed to read the grants of the group")
	}
	// Serialise with the approval of the person at each event the group holds (write skew): the lock is taken before
	// the participation is read, in the order of the event ids.
	events := make([]uuid.UUID, 0, len(held))
	for _, g := range held {
		if g.EventID.Valid && !slices.Contains(events, g.EventID.UUID) {
			events = append(events, g.EventID.UUID)
		}
	}
	slices.SortFunc(events, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, e := range events {
		if err := u.lockEventUser(txCtx, repo, e, userID); err != nil {
			return err
		}
	}
	for _, g := range held {
		role, ok := authz.BuiltinRole(authz.RoleName(g.RoleKey))
		if !ok {
			continue
		}
		scope := authz.PlatformScope()
		if g.EventID.Valid {
			scope = authz.EventScope(g.EventID.UUID)
			participant, err := repo.IsApprovedParticipant(txCtx, postgres.IsApprovedParticipantParams{EventID: g.EventID.UUID, UserID: userID})
			if err != nil {
				return platformErr(err, "Failed to check the participation")
			}
			if participant {
				return accessGroupModel.ErrParticipantConflict.Err()
			}
		}
		if err := u.requireHolds(ctx, s, role, scope); err != nil {
			return err
		}
	}
	added, err := repo.AddAccessGroupMember(txCtx, postgres.AddAccessGroupMemberParams{GroupID: groupID, UserID: userID, AddedBy: nullID(s.UserID)})
	if err != nil {
		return platformErr(err, "Failed to add the member")
	}
	if added > 0 {
		if err := u.log(txCtx, repo, s, "member.add", groupID, userID, "user", "", "", authz.ScopePlatform, uuid.Nil); err != nil {
			return err
		}
	}
	if err := uow.Save(); err != nil {
		return platformErr(err, "Failed to save the member")
	}
	return nil
}

// RemoveMember removes a person from a group.
func (u *Groups) RemoveMember(ctx context.Context, groupID, userID uuid.UUID) error {
	s, err := caller(ctx)
	if err != nil {
		return err
	}
	if userID == s.UserID {
		return accessGroupModel.ErrOwnMembership.Err()
	}
	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, groupID, false); err != nil {
		return err
	}
	// "Manage only lower" (spec §6.4): a lower admin cannot strip the access of an account they do not manage. A
	// person who is already gone has nothing to protect.
	memberRole, err := repo.AccessUserStoredRole(txCtx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return platformErr(err, "Failed to check the person")
	}
	if err == nil {
		if claims, ok := rbac.CurrentUserSessionFromContext(ctx); !ok || !rbac.CanManageAccount(claims.Role, rbac.Role(memberRole)) {
			return accessGroupModel.ErrNotHeld.Err()
		}
	}
	removed, err := repo.RemoveAccessGroupMember(txCtx, postgres.RemoveAccessGroupMemberParams{GroupID: groupID, UserID: userID})
	if err != nil {
		return platformErr(err, "Failed to remove the member")
	}
	if removed > 0 {
		if err := u.log(txCtx, repo, s, "member.remove", groupID, userID, "user", "", "", authz.ScopePlatform, uuid.Nil); err != nil {
			return err
		}
	}
	if err := uow.Save(); err != nil {
		return platformErr(err, "Failed to save the member")
	}
	return nil
}

// ListGroupGrants lists the grants of a group.
func (u *Groups) ListGroupGrants(ctx context.Context, groupID uuid.UUID) ([]Grant, error) {
	if _, err := u.repo.GetAccessGroup(ctx, groupID); err != nil {
		return nil, notFoundOr(err, "Failed to read the access group")
	}
	rows, err := u.repo.ListAccessGroupGrants(ctx, groupID)
	if err != nil {
		return nil, platformErr(err, "Failed to list the grants of the group")
	}
	out := make([]Grant, len(rows))
	for i, r := range rows {
		out[i] = Grant{r.ID, authz.ScopeType(r.ScopeType), idPtr(r.EventID), authz.RoleName(r.RoleKey), idPtr(r.GrantedBy), r.GrantedAt, timePtr(r.ExpiresAt), r.Reason}
	}
	return out, nil
}

// shortens reports whether the new expiry ends a grant earlier than the stored one (nil: never).
func shortens(stored pgtype.Timestamptz, next *time.Time) bool {
	if next == nil {
		return false // made permanent: an extension
	}
	if !stored.Valid {
		return true // permanent now, a date is earlier
	}
	return next.Before(stored.Time)
}

// lockEventUser serialises the grant of staff access to a person at an event with their approval as a participant.
func (u *Groups) lockEventUser(ctx context.Context, repo Repository, eventID, userID uuid.UUID) error {
	if err := repo.LockEventUserAccess(ctx, postgres.LockEventUserAccessParams{EventID: eventID, UserID: userID}); err != nil {
		return platformErr(err, "Failed to lock the person at the event")
	}
	return nil
}

// requireHoldsGroup is the rule of AddMember for a change of the group itself: the caller could grant everything the
// group holds, so a lower admin cannot strip or rename what a higher one is given through it.
func (u *Groups) requireHoldsGroup(ctx, txCtx context.Context, repo Repository, s authz.Subject, groupID uuid.UUID) error {
	held, err := repo.ListLiveAccessGroupGrants(txCtx, groupID)
	if err != nil {
		return platformErr(err, "Failed to read the grants of the group")
	}
	for _, g := range held {
		role, ok := authz.BuiltinRole(authz.RoleName(g.RoleKey))
		if !ok {
			continue
		}
		scope := authz.PlatformScope()
		if g.EventID.Valid {
			scope = authz.EventScope(g.EventID.UUID)
		}
		if err := u.requireHolds(ctx, s, role, scope); err != nil {
			return err
		}
	}
	return nil
}

// requireHolds is the delegation rule: the caller holds every key of the role, effective at the scope.
func (u *Groups) requireHolds(ctx context.Context, s authz.Subject, role authz.Role, scope authz.Scope) error {
	for _, k := range role.Expanded() {
		spec, ok := authz.Lookup(k)
		if !ok || !spec.Grantable() {
			continue // implicit and public keys are held by everyone
		}
		switch scope.Type {
		case authz.ScopePlatform:
			if !role.EffectiveAt(k, authz.ScopePlatform) && !role.EffectiveAt(k, authz.ScopeEvent) {
				continue
			}
		default:
			if !role.EffectiveAt(k, authz.ScopeEvent) {
				continue
			}
		}
		held, err := u.authz.Check(ctx, s, k, scope)
		if err != nil {
			return platformErr(err, "Failed to check the access")
		}
		if !held {
			return accessGroupModel.ErrNotHeld.Err()
		}
	}
	return nil
}

// anyOf reports whether the caller holds one of the keys at the scope.
func (u *Groups) anyOf(ctx context.Context, s authz.Subject, scope authz.Scope, keys ...authz.Key) (bool, error) {
	for _, k := range keys {
		held, err := u.authz.Check(ctx, s, k, scope)
		if err != nil {
			return false, platformErr(err, "Failed to check the access")
		}
		if held {
			return true, nil
		}
	}
	return false, nil
}

// GrantToGroup gives a built-in role to a group at the platform or at one event.
func (u *Groups) GrantToGroup(ctx context.Context, groupID uuid.UUID, in GrantInput) (uuid.UUID, error) {
	s, err := caller(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	role, ok := authz.BuiltinRole(in.Role)
	if !ok || role.Scope != in.Scope || (in.Scope != authz.ScopePlatform && in.Scope != authz.ScopeEvent) ||
		in.Role == authz.EventOwner || slices.Contains(role.Keys, authz.All) ||
		(in.Scope == authz.ScopeEvent) == (in.EventID == uuid.Nil) {
		return uuid.Nil, accessGroupModel.ErrRoleInvalid.Err()
	}
	if in.ExpiresAt != nil && !in.ExpiresAt.After(u.now()) {
		return uuid.Nil, accessGroupModel.ErrExpiryInvalid.Err()
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > maxReasonLength {
		return uuid.Nil, accessGroupModel.ErrRoleInvalid.Err()
	}
	scope := authz.PlatformScope()
	required := []authz.Key{authz.AccessGrantsCreate}
	if in.Scope == authz.ScopeEvent {
		scope = authz.EventScope(in.EventID)
		required = []authz.Key{authz.EventsStaffUpdate, authz.EventStaffUpdate}
	}
	allowed, err := u.anyOf(ctx, s, scope, required...)
	if err != nil {
		return uuid.Nil, err
	}
	if !allowed {
		return uuid.Nil, accessGroupModel.ErrNotHeld.Err()
	}
	if err := u.requireHolds(ctx, s, role, scope); err != nil {
		return uuid.Nil, err
	}

	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, groupID, true); err != nil {
		return uuid.Nil, err
	}
	// Re-granting a role the group already holds with an EARLIER expiry shortens it, which is a removal in part: it needs
	// the delete key; extending (or making it permanent) stays with the create key.
	existing, err := repo.ListAccessGroupGrants(txCtx, groupID)
	if err != nil {
		return uuid.Nil, platformErr(err, "Failed to list the grants of the group")
	}
	for _, g := range existing {
		if g.RoleKey != string(in.Role) || authz.ScopeType(g.ScopeType) != in.Scope || (in.Scope == authz.ScopeEvent && g.EventID.UUID != in.EventID) {
			continue
		}
		if shortens(g.ExpiresAt, in.ExpiresAt) {
			deleteKeys := []authz.Key{authz.AccessGrantsDelete}
			if in.Scope == authz.ScopeEvent {
				deleteKeys = []authz.Key{authz.EventsStaffDelete, authz.EventStaffDelete}
			}
			ok, err := u.anyOf(ctx, s, scope, deleteKeys...)
			if err != nil {
				return uuid.Nil, err
			}
			if !ok {
				return uuid.Nil, accessGroupModel.ErrNotHeld.Err()
			}
		}
		break
	}
	expires := pgtype.Timestamptz{}
	if in.ExpiresAt != nil {
		expires = pgtype.Timestamptz{Time: *in.ExpiresAt, Valid: true}
	}
	var id uuid.UUID
	if in.Scope == authz.ScopeEvent {
		exists, err := repo.AccessEventExists(txCtx, in.EventID)
		if err != nil {
			return uuid.Nil, platformErr(err, "Failed to check the event")
		}
		if !exists {
			return uuid.Nil, accessGroupModel.ErrEventNotFound.Err()
		}
		// Serialise with the approval of each member at this event (write skew), in the order of the member ids.
		members, err := repo.ListAccessGroupMembers(txCtx, groupID)
		if err != nil {
			return uuid.Nil, platformErr(err, "Failed to list the members of the group")
		}
		ids := make([]uuid.UUID, len(members))
		for i, m := range members {
			ids[i] = m.UserID
		}
		slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
		for _, member := range ids {
			if err := u.lockEventUser(txCtx, repo, in.EventID, member); err != nil {
				return uuid.Nil, err
			}
		}
		conflicts, err := repo.ListGroupMemberParticipants(txCtx, postgres.ListGroupMemberParticipantsParams{EventID: in.EventID, GroupID: groupID})
		if err != nil {
			return uuid.Nil, platformErr(err, "Failed to check the participants")
		}
		if len(conflicts) > 0 {
			return uuid.Nil, accessGroupModel.ErrParticipantConflict.Err()
		}
		id, err = repo.InsertGroupEventGrant(txCtx, postgres.InsertGroupEventGrantParams{
			EventID: in.EventID, GroupID: groupID, RoleKey: string(in.Role), GrantedBy: nullID(s.UserID), ExpiresAt: expires, Reason: reason})
		if err != nil {
			return uuid.Nil, platformErr(err, "Failed to grant the role to the group")
		}
	} else {
		id, err = repo.InsertGroupPlatformGrant(txCtx, postgres.InsertGroupPlatformGrantParams{
			GroupID: groupID, RoleKey: string(in.Role), GrantedBy: nullID(s.UserID), ExpiresAt: expires, Reason: reason})
		if err != nil {
			return uuid.Nil, platformErr(err, "Failed to grant the role to the group")
		}
	}
	if err := u.log(txCtx, repo, s, "grant", groupID, groupID, "group", string(in.Role), reason, in.Scope, in.EventID); err != nil {
		return uuid.Nil, err
	}
	if err := uow.Save(); err != nil {
		return uuid.Nil, platformErr(err, "Failed to save the grant")
	}
	return id, nil
}

// RevokeFromGroup takes a grant away from a group.
func (u *Groups) RevokeFromGroup(ctx context.Context, groupID, grantID uuid.UUID) error {
	s, err := caller(ctx)
	if err != nil {
		return err
	}
	grants, err := u.repo.ListAccessGroupGrants(ctx, groupID)
	if err != nil {
		return platformErr(err, "Failed to list the grants of the group")
	}
	i := slices.IndexFunc(grants, func(g postgres.ListAccessGroupGrantsRow) bool { return g.ID == grantID })
	if i < 0 {
		return accessGroupModel.ErrGrantNotFound.Err()
	}
	found := grants[i]
	scope := authz.PlatformScope()
	required := []authz.Key{authz.AccessGrantsDelete}
	if found.EventID.Valid {
		scope = authz.EventScope(found.EventID.UUID)
		required = []authz.Key{authz.EventsStaffDelete, authz.EventStaffDelete}
	}
	allowed, err := u.anyOf(ctx, s, scope, required...)
	if err != nil {
		return err
	}
	if !allowed {
		return accessGroupModel.ErrNotHeld.Err()
	}

	txCtx, repo, uow, err := u.uow.UnitOfWork(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = uow.Restore() }()
	if err := u.lockGroup(txCtx, repo, s, groupID, false); err != nil {
		return err
	}
	// The delegation rule also holds for a removal: a caller who does not hold the role cannot take it from a group.
	if role, ok := authz.BuiltinRole(authz.RoleName(found.RoleKey)); ok {
		if err := u.requireHolds(ctx, s, role, scope); err != nil {
			return err
		}
	}
	if found.EventID.Valid {
		_, err = repo.DeleteGroupEventGrant(txCtx, postgres.DeleteGroupEventGrantParams{ID: grantID, GroupID: groupID})
	} else {
		_, err = repo.DeleteGroupPlatformGrant(txCtx, postgres.DeleteGroupPlatformGrantParams{ID: grantID, GroupID: groupID})
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return accessGroupModel.ErrGrantNotFound.Err()
		}
		return platformErr(err, "Failed to revoke the grant")
	}
	scopeType, eventID := authz.ScopePlatform, uuid.Nil
	if found.EventID.Valid {
		scopeType, eventID = authz.ScopeEvent, found.EventID.UUID
	}
	if err := u.log(txCtx, repo, s, "revoke", groupID, groupID, "group", found.RoleKey, "", scopeType, eventID); err != nil {
		return err
	}
	if err := uow.Save(); err != nil {
		return platformErr(err, "Failed to save the revocation")
	}
	return nil
}

// log writes one row of the grant journal in the transaction of the change.
func (u *Groups) log(ctx context.Context, repo Repository, actor authz.Subject, action string, groupID, subjectID uuid.UUID, subjectType, role, reason string, scope authz.ScopeType, eventID uuid.UUID) error {
	arg := postgres.InsertAccessGroupLogParams{
		ActorID:     nullID(actor.UserID),
		Action:      action,
		ScopeType:   string(scope),
		SubjectType: subjectType,
		SubjectID:   subjectID,
		GroupID:     nullID(groupID),
		RoleKey:     role,
		Reason:      reason,
	}
	if eventID != uuid.Nil {
		arg.EventID = nullID(eventID)
	}
	if err := repo.InsertAccessGroupLog(ctx, arg); err != nil {
		return platformErr(err, "Failed to write the access journal")
	}
	return nil
}
