package accessGroup_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybericebox/backend/internal/authz"
	"github.com/cybericebox/backend/internal/authz/authztest"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	accessGroupModel "github.com/cybericebox/backend/internal/model/accessGroup"
	"github.com/cybericebox/backend/internal/model/rbac"
	"github.com/cybericebox/backend/internal/useCase/accessGroup"
	errpkg "github.com/cybericebox/backend/pkg/err"
)

var clock = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func id() uuid.UUID { return uuid.Must(uuid.NewV4()) }

// fakeRepo is an in-memory Repository; a transaction hands out the repository itself (no rollback of writes).
type fakeRepo struct {
	groups       map[uuid.UUID]*postgres.GetAccessGroupRow
	members      map[uuid.UUID][]uuid.UUID
	grants       []postgres.ListAccessGroupGrantsRow
	users        map[uuid.UUID]string
	events       map[uuid.UUID]bool
	participants map[[2]uuid.UUID]bool
	logs         []postgres.InsertAccessGroupLogParams
}

func newRepo() *fakeRepo {
	return &fakeRepo{groups: map[uuid.UUID]*postgres.GetAccessGroupRow{}, members: map[uuid.UUID][]uuid.UUID{},
		users: map[uuid.UUID]string{}, events: map[uuid.UUID]bool{}, participants: map[[2]uuid.UUID]bool{}}
}

func (f *fakeRepo) addGroup(archived bool) uuid.UUID {
	g := id()
	row := &postgres.GetAccessGroupRow{ID: g, Name: "g"}
	if archived {
		row.ArchivedAt = pgtype.Timestamptz{Time: clock, Valid: true}
	}
	f.groups[g] = row
	return g
}

func (f *fakeRepo) CreateAccessGroup(_ context.Context, a postgres.CreateAccessGroupParams) (postgres.CreateAccessGroupRow, error) {
	g := id()
	f.groups[g] = &postgres.GetAccessGroupRow{ID: g, Name: a.Name, Description: a.Description}
	return postgres.CreateAccessGroupRow{ID: g, Name: a.Name, Description: a.Description, CreatedBy: a.CreatedBy}, nil
}
func (f *fakeRepo) GetAccessGroup(_ context.Context, g uuid.UUID) (postgres.GetAccessGroupRow, error) {
	row, ok := f.groups[g]
	if !ok {
		return postgres.GetAccessGroupRow{}, pgx.ErrNoRows
	}
	out := *row
	out.MemberCount = int64(len(f.members[g]))
	return out, nil
}
func (f *fakeRepo) LockAccessGroup(_ context.Context, g uuid.UUID) (postgres.LockAccessGroupRow, error) {
	row, ok := f.groups[g]
	if !ok {
		return postgres.LockAccessGroupRow{}, pgx.ErrNoRows
	}
	return postgres.LockAccessGroupRow{ID: g, ArchivedAt: row.ArchivedAt}, nil
}
func (f *fakeRepo) ListAccessGroups(context.Context, bool) ([]postgres.ListAccessGroupsRow, error) {
	return nil, nil
}
func (f *fakeRepo) UpdateAccessGroup(_ context.Context, a postgres.UpdateAccessGroupParams) (postgres.UpdateAccessGroupRow, error) {
	f.groups[a.ID].Name = a.Name
	return postgres.UpdateAccessGroupRow{ID: a.ID, Name: a.Name, Description: a.Description}, nil
}
func (f *fakeRepo) ArchiveAccessGroup(_ context.Context, g uuid.UUID) (int64, error) {
	f.groups[g].ArchivedAt = pgtype.Timestamptz{Time: clock, Valid: true}
	return 1, nil
}
func (f *fakeRepo) ListAccessGroupMembers(_ context.Context, g uuid.UUID) ([]postgres.ListAccessGroupMembersRow, error) {
	var out []postgres.ListAccessGroupMembersRow
	for _, u := range f.members[g] {
		out = append(out, postgres.ListAccessGroupMembersRow{UserID: u, Email: "x@test.test"})
	}
	return out, nil
}
func (f *fakeRepo) IsAccessGroupMember(_ context.Context, a postgres.IsAccessGroupMemberParams) (bool, error) {
	return slices.Contains(f.members[a.GroupID], a.UserID), nil
}
func (f *fakeRepo) AddAccessGroupMember(_ context.Context, a postgres.AddAccessGroupMemberParams) (int64, error) {
	if slices.Contains(f.members[a.GroupID], a.UserID) {
		return 0, nil
	}
	f.members[a.GroupID] = append(f.members[a.GroupID], a.UserID)
	return 1, nil
}
func (f *fakeRepo) RemoveAccessGroupMember(_ context.Context, a postgres.RemoveAccessGroupMemberParams) (int64, error) {
	before := len(f.members[a.GroupID])
	f.members[a.GroupID] = slices.DeleteFunc(f.members[a.GroupID], func(u uuid.UUID) bool { return u == a.UserID })
	return int64(before - len(f.members[a.GroupID])), nil
}
func (f *fakeRepo) ListAccessGroupGrants(_ context.Context, g uuid.UUID) ([]postgres.ListAccessGroupGrantsRow, error) {
	return f.grants, nil
}
func (f *fakeRepo) ListLiveAccessGroupGrants(context.Context, uuid.UUID) ([]postgres.ListLiveAccessGroupGrantsRow, error) {
	var out []postgres.ListLiveAccessGroupGrantsRow
	for _, g := range f.grants {
		out = append(out, postgres.ListLiveAccessGroupGrantsRow{EventID: g.EventID, RoleKey: g.RoleKey})
	}
	return out, nil
}
func (f *fakeRepo) InsertGroupPlatformGrant(_ context.Context, a postgres.InsertGroupPlatformGrantParams) (uuid.UUID, error) {
	g := id()
	f.grants = append(f.grants, postgres.ListAccessGroupGrantsRow{ID: g, ScopeType: "platform", RoleKey: a.RoleKey})
	return g, nil
}
func (f *fakeRepo) InsertGroupEventGrant(_ context.Context, a postgres.InsertGroupEventGrantParams) (uuid.UUID, error) {
	g := id()
	f.grants = append(f.grants, postgres.ListAccessGroupGrantsRow{ID: g, ScopeType: "event", EventID: uuid.NullUUID{UUID: a.EventID, Valid: true}, RoleKey: a.RoleKey})
	return g, nil
}
func (f *fakeRepo) DeleteGroupPlatformGrant(_ context.Context, a postgres.DeleteGroupPlatformGrantParams) (string, error) {
	return f.deleteGrant(a.ID)
}
func (f *fakeRepo) DeleteGroupEventGrant(_ context.Context, a postgres.DeleteGroupEventGrantParams) (postgres.DeleteGroupEventGrantRow, error) {
	role, err := f.deleteGrant(a.ID)
	return postgres.DeleteGroupEventGrantRow{RoleKey: role}, err
}
func (f *fakeRepo) deleteGrant(g uuid.UUID) (string, error) {
	i := slices.IndexFunc(f.grants, func(r postgres.ListAccessGroupGrantsRow) bool { return r.ID == g })
	if i < 0 {
		return "", pgx.ErrNoRows
	}
	role := f.grants[i].RoleKey
	f.grants = slices.Delete(f.grants, i, i+1)
	return role, nil
}
func (f *fakeRepo) ListGroupMemberParticipants(_ context.Context, a postgres.ListGroupMemberParticipantsParams) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for _, u := range f.members[a.GroupID] {
		if f.participants[[2]uuid.UUID{a.EventID, u}] {
			out = append(out, u)
		}
	}
	return out, nil
}
func (f *fakeRepo) IsApprovedParticipant(_ context.Context, a postgres.IsApprovedParticipantParams) (bool, error) {
	return f.participants[[2]uuid.UUID{a.EventID, a.UserID}], nil
}
func (f *fakeRepo) AccessEventExists(_ context.Context, e uuid.UUID) (bool, error) {
	return f.events[e], nil
}
func (f *fakeRepo) AccessUserRole(_ context.Context, u uuid.UUID) (string, error) {
	role, ok := f.users[u]
	if !ok {
		return "", pgx.ErrNoRows
	}
	return role, nil
}
func (f *fakeRepo) InsertAccessGroupLog(_ context.Context, a postgres.InsertAccessGroupLogParams) error {
	f.logs = append(f.logs, a)
	return nil
}

type fakeUoW struct{ saved, restored int }

func (u *fakeUoW) Save() error    { u.saved++; return nil }
func (u *fakeUoW) Restore() error { u.restored++; return nil }

type fakeWorker struct {
	repo *fakeRepo
	uow  *fakeUoW
}

func (w fakeWorker) UnitOfWork(ctx context.Context) (context.Context, accessGroup.Repository, postgres.UoW, error) {
	return ctx, w.repo, w.uow, nil
}

type harness struct {
	repo   *fakeRepo
	uow    *fakeUoW
	uc     *accessGroup.Groups
	caller uuid.UUID
}

// setup builds the use case for a caller who holds the platform role (and, optionally, roles at an event).
func setup(role authz.RoleName, atEvent map[uuid.UUID]authz.RoleName) (*harness, context.Context) {
	repo, uow := newRepo(), &fakeUoW{}
	store := authztest.Store{Platform: []authz.Grant{{Role: role}}, Events: map[uuid.UUID][]authz.Grant{}}
	for e, r := range atEvent {
		store.Events[e] = []authz.Grant{{Role: r}}
	}
	ev := authz.NewEvaluator(store, func() time.Time { return clock })
	h := &harness{repo: repo, uow: uow, caller: id()}
	h.uc = accessGroup.New(repo, fakeWorker{repo, uow}, ev, func() time.Time { return clock })
	ctx := rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: h.caller, Role: rbac.RoleSuperAdmin, AccessVersion: 1})
	return h, ctx
}

func isErr(t *testing.T, err error, want errpkg.ErrorCreator) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, want.Err())
}

func TestCreateGroupValidatesAndJournals(t *testing.T) {
	h, ctx := setup(authz.SuperAdmin, nil)
	_, err := h.uc.CreateGroup(ctx, "   ", "")
	isErr(t, err, accessGroupModel.ErrGroupNameInvalid)
	_, err = h.uc.CreateGroup(ctx, string(make([]rune, 121)), "")
	isErr(t, err, accessGroupModel.ErrGroupNameInvalid)

	g, err := h.uc.CreateGroup(ctx, "  Jury ", " panel ")
	require.NoError(t, err)
	assert.Equal(t, "Jury", g.Name)
	assert.Equal(t, 1, h.uow.saved)
	require.Len(t, h.repo.logs, 1)
	assert.Equal(t, "group.create", h.repo.logs[0].Action)
	assert.Equal(t, h.caller, h.repo.logs[0].ActorID.UUID)
}

func TestNobodyChangesAGroupTheyAreIn(t *testing.T) {
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	h.repo.members[g] = []uuid.UUID{h.caller}
	other := id()
	h.repo.users[other] = "user"

	_, err := h.uc.UpdateGroup(ctx, g, "new", "")
	isErr(t, err, accessGroupModel.ErrOwnGroup)
	isErr(t, h.uc.ArchiveGroup(ctx, g), accessGroupModel.ErrOwnGroup)
	isErr(t, h.uc.AddMember(ctx, g, other), accessGroupModel.ErrOwnGroup)
	isErr(t, h.uc.RemoveMember(ctx, g, other), accessGroupModel.ErrOwnGroup)
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.CatalogReader, Scope: authz.ScopePlatform})
	isErr(t, err, accessGroupModel.ErrOwnGroup)
	assert.Zero(t, h.uow.saved)
}

func TestNobodyChangesTheirOwnMembership(t *testing.T) {
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	isErr(t, h.uc.AddMember(ctx, g, h.caller), accessGroupModel.ErrOwnMembership)
	isErr(t, h.uc.RemoveMember(ctx, g, h.caller), accessGroupModel.ErrOwnMembership)
}

func TestAddMemberChecksPersonAndArchive(t *testing.T) {
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	isErr(t, h.uc.AddMember(ctx, g, id()), accessGroupModel.ErrMemberNotFound)
	isErr(t, h.uc.AddMember(ctx, id(), id()), accessGroupModel.ErrGroupNotFound)
	archived := h.repo.addGroup(true)
	user := id()
	h.repo.users[user] = "user"
	isErr(t, h.uc.AddMember(ctx, archived, user), accessGroupModel.ErrGroupArchived)

	require.NoError(t, h.uc.AddMember(ctx, g, user))
	require.NoError(t, h.uc.AddMember(ctx, g, user)) // again: nothing changes, nothing is journalled twice
	assert.Equal(t, []uuid.UUID{user}, h.repo.members[g])
	require.Len(t, h.repo.logs, 1)
	assert.Equal(t, "member.add", h.repo.logs[0].Action)
}

func TestAddMemberNeedsEverythingTheGroupHolds(t *testing.T) {
	// The group holds the sysadmin role; an admin does not hold the infrastructure keys, a super admin holds all.
	user := id()
	for _, role := range []authz.RoleName{authz.Admin, authz.SuperAdmin} {
		h, ctx := setup(role, nil)
		g := h.repo.addGroup(false)
		h.repo.users[user] = "user"
		h.repo.grants = []postgres.ListAccessGroupGrantsRow{{ID: id(), ScopeType: "platform", RoleKey: string(authz.Sysadmin)}}
		err := h.uc.AddMember(ctx, g, user)
		if role == authz.SuperAdmin {
			require.NoError(t, err)
			assert.Equal(t, []uuid.UUID{user}, h.repo.members[g])
		} else {
			isErr(t, err, accessGroupModel.ErrNotHeld)
			assert.Empty(t, h.repo.members[g])
		}
	}
}

func TestAddMemberRefusesAnApprovedParticipantOfAnEventTheGroupHolds(t *testing.T) {
	event, user := id(), id()
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	h.repo.users[user] = "user"
	h.repo.grants = []postgres.ListAccessGroupGrantsRow{{ID: id(), ScopeType: "event", EventID: uuid.NullUUID{UUID: event, Valid: true}, RoleKey: string(authz.EventObserver)}}
	h.repo.participants[[2]uuid.UUID{event, user}] = true
	isErr(t, h.uc.AddMember(ctx, g, user), accessGroupModel.ErrParticipantConflict)
	assert.Empty(t, h.repo.members[g])
}

func TestGrantRefusesWhatCannotBeGivenToAGroup(t *testing.T) {
	event := id()
	h, ctx := setup(authz.SuperAdmin, nil)
	h.repo.events[event] = true
	g := h.repo.addGroup(false)
	past, future := clock.Add(-time.Hour), clock.Add(time.Hour)
	for name, in := range map[string]accessGroup.GrantInput{
		"unknown role":                 {Role: "nobody", Scope: authz.ScopePlatform},
		"the owner of an event":        {Role: authz.EventOwner, Scope: authz.ScopeEvent, EventID: event},
		"a role that holds *":          {Role: authz.SuperAdmin, Scope: authz.ScopePlatform},
		"an event role at platform":    {Role: authz.EventObserver, Scope: authz.ScopePlatform},
		"a platform role at an event":  {Role: authz.CatalogReader, Scope: authz.ScopeEvent, EventID: event},
		"an event grant without event": {Role: authz.EventObserver, Scope: authz.ScopeEvent},
		"a platform grant with event":  {Role: authz.CatalogReader, Scope: authz.ScopePlatform, EventID: event},
		"an implicit role":             {Role: authz.User, Scope: authz.ScopePlatform},
	} {
		_, err := h.uc.GrantToGroup(ctx, g, in)
		assert.ErrorIs(t, err, accessGroupModel.ErrRoleInvalid.Err(), name)
	}
	_, err := h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.CatalogReader, Scope: authz.ScopePlatform, ExpiresAt: &past})
	isErr(t, err, accessGroupModel.ErrExpiryInvalid)
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.EventObserver, Scope: authz.ScopeEvent, EventID: id()})
	isErr(t, err, accessGroupModel.ErrEventNotFound)
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.CatalogReader, Scope: authz.ScopePlatform, ExpiresAt: &future})
	require.NoError(t, err)
}

func TestGrantFollowsTheDelegationRule(t *testing.T) {
	event := id()
	// A catalog manager holds the catalog keys but not access.grants.create: it cannot grant at all.
	h, ctx := setup(authz.CatalogManager, nil)
	g := h.repo.addGroup(false)
	_, err := h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.CatalogReader, Scope: authz.ScopePlatform})
	isErr(t, err, accessGroupModel.ErrNotHeld)

	// An admin grants what it holds, but not what it does not.
	h, ctx = setup(authz.Admin, nil)
	g = h.repo.addGroup(false)
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.Sysadmin, Scope: authz.ScopePlatform})
	isErr(t, err, accessGroupModel.ErrNotHeld)
	assert.Empty(t, h.repo.grants)

	// An event owner may grant event roles at their own event only, and none at another.
	h, ctx = setup(authz.User, map[uuid.UUID]authz.RoleName{event: authz.EventOwner})
	h.repo.events[event] = true
	g = h.repo.addGroup(false)
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.EventObserver, Scope: authz.ScopeEvent, EventID: event})
	require.NoError(t, err)
	other := id()
	h.repo.events[other] = true
	_, err = h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.EventObserver, Scope: authz.ScopeEvent, EventID: other})
	isErr(t, err, accessGroupModel.ErrNotHeld)
	require.Len(t, h.repo.logs, 1)
	assert.Equal(t, "grant", h.repo.logs[0].Action)
	assert.Equal(t, "group", h.repo.logs[0].SubjectType)
	assert.Equal(t, string(authz.EventObserver), h.repo.logs[0].RoleKey)
}

func TestGrantRefusesAGroupWithAnApprovedParticipantAsMember(t *testing.T) {
	event, user := id(), id()
	h, ctx := setup(authz.SuperAdmin, nil)
	h.repo.events[event] = true
	g := h.repo.addGroup(false)
	h.repo.members[g] = []uuid.UUID{user}
	h.repo.participants[[2]uuid.UUID{event, user}] = true
	_, err := h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.EventObserver, Scope: authz.ScopeEvent, EventID: event})
	isErr(t, err, accessGroupModel.ErrParticipantConflict)
	assert.Empty(t, h.repo.grants)
}

func TestRevoke(t *testing.T) {
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	grant, err := h.uc.GrantToGroup(ctx, g, accessGroup.GrantInput{Role: authz.CatalogReader, Scope: authz.ScopePlatform})
	require.NoError(t, err)

	isErr(t, h.uc.RevokeFromGroup(ctx, g, id()), accessGroupModel.ErrGrantNotFound)
	require.NoError(t, h.uc.RevokeFromGroup(ctx, g, grant))
	assert.Empty(t, h.repo.grants)
	assert.Equal(t, "revoke", h.repo.logs[len(h.repo.logs)-1].Action)

	// A caller without the revoke key is refused before anything is deleted.
	h2, ctx2 := setup(authz.CatalogManager, nil)
	g2 := h2.repo.addGroup(false)
	h2.repo.grants = []postgres.ListAccessGroupGrantsRow{{ID: grant, ScopeType: "platform", RoleKey: string(authz.CatalogReader)}}
	isErr(t, h2.uc.RevokeFromGroup(ctx2, g2, grant), accessGroupModel.ErrNotHeld)
	assert.Len(t, h2.repo.grants, 1)
}

func TestGetGroupShowsMembersOnlyToAGroupManager(t *testing.T) {
	user := id()
	for role, wantMembers := range map[authz.RoleName]bool{authz.SuperAdmin: true, authz.Admin: false} {
		h, ctx := setup(role, nil)
		g := h.repo.addGroup(false)
		h.repo.members[g] = []uuid.UUID{user}
		view, err := h.uc.GetGroup(ctx, g)
		require.NoError(t, err)
		assert.Equal(t, int64(1), view.MemberCount)
		assert.Equal(t, wantMembers, view.Members != nil, string(role))
	}
	h, ctx := setup(authz.SuperAdmin, nil)
	_, err := h.uc.GetGroup(ctx, id())
	isErr(t, err, accessGroupModel.ErrGroupNotFound)
}

func TestACallWithoutASessionIsRefused(t *testing.T) {
	h, _ := setup(authz.SuperAdmin, nil)
	_, err := h.uc.CreateGroup(context.Background(), "x", "")
	require.Error(t, err)
	assert.False(t, errors.Is(err, accessGroupModel.ErrGroupNotFound.Err()))
}

func TestAddMemberOnlyAnAccountTheCallerManages(t *testing.T) {
	target := id()
	// A super admin manages everyone; a plain role (here the one a catalog manager has) manages nobody above user.
	h, ctx := setup(authz.SuperAdmin, nil)
	g := h.repo.addGroup(false)
	h.repo.users[target] = "admin"
	require.NoError(t, h.uc.AddMember(ctx, g, target))

	h, _ = setup(authz.SuperAdmin, nil)
	ctx = rbac.ContextWithCurrentUserSession(context.Background(), rbac.Claims{UserID: h.caller, Role: rbac.RoleAdmin})
	g = h.repo.addGroup(false)
	h.repo.users[target] = "admin"
	isErr(t, h.uc.AddMember(ctx, g, target), accessGroupModel.ErrNotHeld)
	assert.Empty(t, h.repo.members[g])
	h.repo.users[target] = "user"
	require.NoError(t, h.uc.AddMember(ctx, g, target))
}
