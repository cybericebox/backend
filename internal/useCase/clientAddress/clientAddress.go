// Package clientAddress gives the platform admin the client addresses kept for one person: the lab addresses (web, console,
// VPN) and the sign-in attempts. The person reads the same data in the data export; event staff never read it.
package clientAddress

import (
	"context"
	"errors"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
)

// SurfaceSignIn selects the sign-in attempts only; the lab surfaces are web, console and vpn.
const SurfaceSignIn = "sign-in"

const (
	DefaultLimit = 100
	MaxLimit     = 500
)

// ErrInvalidFilter: the user is missing, the surface is unknown or the range is reversed.
var ErrInvalidFilter = errors.New("the client address filter is invalid")

type IRepository interface {
	ListLabClientAddressesForAdmin(context.Context, postgres.ListLabClientAddressesForAdminParams) ([]postgres.ListLabClientAddressesForAdminRow, error)
	ListSignInAttemptsForAdmin(context.Context, postgres.ListSignInAttemptsForAdminParams) ([]postgres.ListSignInAttemptsForAdminRow, error)
}

type Reader struct{ repo IRepository }

func New(repo IRepository) *Reader { return &Reader{repo: repo} }

// Filter selects one person's addresses. Surface is "" (everything), web, console, vpn or SurfaceSignIn.
type Filter struct {
	UserID   uuid.UUID
	Surface  string
	From, To *time.Time
	Limit    int32
}

type LabAddress struct {
	Surface, Address        string
	EventID                 *uuid.UUID
	EventName, TeamName     string
	FirstSeenAt, LastSeenAt time.Time
}

type SignInAttempt struct {
	Method, Outcome, IP string
	CreatedAt           time.Time
}

type Result struct {
	LabAddresses   []LabAddress
	SignInAttempts []SignInAttempt
}

// ListClientAddresses are the person's addresses, newest first, at most Limit of each list.
func (u *Reader) ListClientAddresses(ctx context.Context, f Filter) (Result, error) {
	if f.UserID == uuid.Nil || (f.From != nil && f.To != nil && f.To.Before(*f.From)) {
		return Result{}, ErrInvalidFilter
	}
	switch f.Surface {
	case "", "web", "console", "vpn", SurfaceSignIn:
	default:
		return Result{}, ErrInvalidFilter
	}
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	from, to := timestamp(f.From), timestamp(f.To)
	out := Result{LabAddresses: []LabAddress{}, SignInAttempts: []SignInAttempt{}}
	if f.Surface != SurfaceSignIn {
		rows, err := u.repo.ListLabClientAddressesForAdmin(ctx, postgres.ListLabClientAddressesForAdminParams{
			UserID: f.UserID, Surface: pgtype.Text{String: f.Surface, Valid: f.Surface != ""}, FromAt: from, ToAt: to, RowLimit: limit,
		})
		if err != nil {
			return Result{}, err
		}
		for _, v := range rows {
			item := LabAddress{Surface: v.Surface, Address: v.Address, EventName: v.EventName, TeamName: v.TeamName, FirstSeenAt: v.FirstSeenAt, LastSeenAt: v.LastSeenAt}
			if v.EventID.Valid {
				id := v.EventID.UUID
				item.EventID = &id
			}
			out.LabAddresses = append(out.LabAddresses, item)
		}
	}
	if f.Surface == "" || f.Surface == SurfaceSignIn {
		rows, err := u.repo.ListSignInAttemptsForAdmin(ctx, postgres.ListSignInAttemptsForAdminParams{UserID: f.UserID, FromAt: from, ToAt: to, RowLimit: limit})
		if err != nil {
			return Result{}, err
		}
		for _, v := range rows {
			out.SignInAttempts = append(out.SignInAttempts, SignInAttempt{Method: v.Method, Outcome: v.Outcome, IP: v.Ip.String, CreatedAt: v.CreatedAt})
		}
	}
	return out, nil
}

func timestamp(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}
