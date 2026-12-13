// Package accessGroupModel holds the errors of the access groups (access-control spec §6.4, Q17).
package accessGroupModel

import (
	"github.com/cybericebox/backend/pkg/err"

	"github.com/cybericebox/backend/internal/model"
)

// Error-code convention: see internal/model/auth/errors.go. Enforced by `mise run lint:errors`.
//
// AccessGroupObjectCode — next free detail code: 14.
//
//nolint:gochecknoglobals,mnd // the error registry: one var per code, parsed by tools/errorcatalog
var (
	ErrGroupNotFound = err.ErrObjectNotFound.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("Access group not found").WithDetailCode(1)
	ErrGroupNameInvalid = err.ErrInvalidData.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The group name must be 1 to 120 characters and the description at most 1000").WithDetailCode(2)
	ErrGroupNameTaken = err.ErrObjectExists.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("A group with this name already exists").WithDetailCode(3)
	ErrGroupArchived = err.ErrConflict.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The group is archived").WithDetailCode(4)
	// ErrOwnGroup: nobody edits a group they are in, adds or removes members of it or changes its grants (spec §6.4).
	ErrOwnGroup = err.ErrForbidden.WithObjectCode(model.AccessGroupObjectCode).
			WithMessage("You cannot change a group you are a member of").WithDetailCode(5)
	// ErrOwnMembership: nobody adds themselves to a group or removes themselves from it.
	ErrOwnMembership = err.ErrForbidden.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("You cannot change your own membership of a group").WithDetailCode(6)
	// ErrNotHeld: the delegation rule: only what the caller holds at that scope can be given to a group.
	ErrNotHeld = err.ErrForbidden.WithObjectCode(model.AccessGroupObjectCode).
			WithMessage("You can only give what you hold yourself at that scope").WithDetailCode(7)
	ErrRoleInvalid = err.ErrInvalidData.WithObjectCode(model.AccessGroupObjectCode).
			WithMessage("The role cannot be granted to a group at this scope").WithDetailCode(8)
	ErrGrantNotFound = err.ErrObjectNotFound.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The grant of the group was not found").WithDetailCode(9)
	ErrMemberNotFound = err.ErrObjectNotFound.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The person was not found or cannot hold access").WithDetailCode(10)
	ErrEventNotFound = err.ErrObjectNotFound.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The event was not found").WithDetailCode(11)
	// ErrParticipantConflict: an approved participant of an event cannot get a staff grant at it, so no member of a
	// group that holds one can be a participant there (spec §5.1).
	ErrParticipantConflict = err.ErrConflict.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("A member of the group is an approved participant of that event and cannot become staff").WithDetailCode(12)
	ErrExpiryInvalid = err.ErrInvalidData.WithObjectCode(model.AccessGroupObjectCode).
				WithMessage("The end of the grant must be in the future").WithDetailCode(13)
)
