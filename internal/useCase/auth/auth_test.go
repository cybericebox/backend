package auth_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/mock/gomock"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/repository/postgres"
	postgresMocks "github.com/cybericebox/backend/internal/delivery/repository/postgres/mocks"
	authModel "github.com/cybericebox/backend/internal/model/auth"
	"github.com/cybericebox/backend/internal/session"
	"github.com/cybericebox/backend/internal/useCase/auth"
	"github.com/cybericebox/backend/pkg/password"
	"github.com/cybericebox/backend/pkg/secret"
	"github.com/cybericebox/backend/pkg/token"
)

// emptySource is a revocation table with nothing in it.
type emptySource struct{}

func (emptySource) DatabaseTime(context.Context) (time.Time, error) { return time.Now(), nil }
func (emptySource) ActiveRevocations(context.Context) ([]session.Revocation, error) {
	return nil, nil
}
func (emptySource) RevocationsSince(context.Context, time.Time) ([]session.Revocation, error) {
	return nil, nil
}
func (emptySource) DeleteExpiredRevocations(context.Context) (int64, error) { return 0, nil }

// testSessions is a loaded session runtime with a fixed key and an empty revocation list.
func testSessions(t *testing.T) *session.Runtime {
	t.Helper()
	cipher, err := secret.New("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")
	if err != nil {
		t.Fatal(err)
	}
	rt := session.NewRuntime(session.RuntimeConfig{Sealer: cipher, Source: emptySource{}, StaleAfter: time.Minute})
	if err = rt.Revocations.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	return rt
}

// signInAttempts holds, per test, the sign-in attempts the use case logged.
var signInAttempts sync.Map

func signInAttemptsOf(t *testing.T) []postgres.CreateSignInAttemptParams {
	v, _ := signInAttempts.Load(t)
	out, _ := v.([]postgres.CreateSignInAttemptParams)
	return out
}

func newUC(t *testing.T) (*auth.AuthUseCase, *postgresMocks.MockQuerier, *password.Client) {
	t.Helper()
	ctrl := gomock.NewController(t)
	repo := postgresMocks.NewMockQuerier(ctrl)
	pw := password.New(password.Config{HashCost: 4})
	tk := token.MustNew(token.Config{
		TokenSignature: "test-signing-key-that-is-long-enough",
	})
	repo.EXPECT().CreateSignInAttempt(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, arg postgres.CreateSignInAttemptParams) error {
			signInAttempts.Store(t, append(signInAttemptsOf(t), arg))
			return nil
		}).AnyTimes()
	uc := auth.NewAuthUseCase(auth.Dependencies{
		Repo:     repo,
		Token:    tk,
		Password: pw,
		Config:   config.AuthConfig{SessionIdleTTL: time.Hour, SessionAbsoluteTTL: 48 * time.Hour, Hosts: testHosts("test")},
		Sessions: testSessions(t),
	})
	return uc, repo, pw
}

func TestSignIn_Success(t *testing.T) {
	uc, repo, pw := newUC(t)
	hashed, _ := pw.Hash("Secret!1")
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())

	repo.EXPECT().GetUserByEmail(gomock.Any(), "a@b.test").Return(postgres.User{
		ID: uid, Email: "a@b.test", Role: "user",
		HashedPassword: pgtype.Text{String: hashed, Valid: true},
	}, nil)
	repo.EXPECT().CreateSession(gomock.Any(), gomock.Any()).Return(postgres.Session{
		ID: sid, UserID: uid, ExpiresAt: time.Now().Add(time.Hour),
	}, nil)

	cookie, redirect, err := uc.SignIn(context.Background(), "a@b.test", "Secret!1", "", authModel.SessionMetadata{})
	if err != nil {
		t.Fatalf("SignIn: %v", err)
	}
	if cookie == "" {
		t.Fatal("expected non-empty cookie")
	}
	if redirect != "https://id.test/profile/" {
		t.Fatalf("want default profile redirect, got %q", redirect)
	}
}

func TestSignIn_WrongPassword(t *testing.T) {
	uc, repo, pw := newUC(t)
	hashed, _ := pw.Hash("Secret!1")
	repo.EXPECT().GetUserByEmail(gomock.Any(), "a@b.test").Return(postgres.User{
		ID: uuid.Must(uuid.NewV7()), HashedPassword: pgtype.Text{String: hashed, Valid: true},
	}, nil)

	_, _, err := uc.SignIn(context.Background(), "a@b.test", "wrong", "", authModel.SessionMetadata{})
	if !errors.Is(err, authModel.ErrAuthInvalidUserCredentials.Err()) {
		t.Fatalf("want ErrAuthInvalidUserCredentials, got %v", err)
	}
}

func TestSignIn_LogsEveryAttemptWithTheClientAddress(t *testing.T) {
	uc, repo, pw := newUC(t)
	hashed, _ := pw.Hash("Secret!1")
	uid := uuid.Must(uuid.NewV7())
	repo.EXPECT().GetUserByEmail(gomock.Any(), "a@b.test").Return(postgres.User{
		ID: uid, HashedPassword: pgtype.Text{String: hashed, Valid: true},
	}, nil).Times(1)
	repo.EXPECT().GetUserByEmail(gomock.Any(), "missing@b.test").Return(postgres.User{}, pgx.ErrNoRows)

	meta := authModel.SessionMetadata{IP: "203.0.113.7"}
	_, _, _ = uc.SignIn(context.Background(), "a@b.test", "wrong", "", meta)
	_, _, _ = uc.SignIn(context.Background(), "missing@b.test", "whatever", "", authModel.SessionMetadata{IP: "10.0.0.1"})

	got := signInAttemptsOf(t)
	if len(got) != 2 {
		t.Fatalf("logged %d attempts, want 2", len(got))
	}
	if got[0].Outcome != "invalid" || got[0].Method != "password" || got[0].Ip.String != "203.0.113.7" ||
		got[0].UserID.UUID != uid || !got[0].UserID.Valid {
		t.Fatalf("first attempt = %+v", got[0])
	}
	// An unknown account has no user, and an internal address is never kept (SessionIP in the handler drops it).
	if got[1].UserID.Valid || got[1].Outcome != "invalid" {
		t.Fatalf("second attempt = %+v", got[1])
	}
}

func TestSignIn_AttemptLogRunsThroughTheAsyncHook(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := postgresMocks.NewMockQuerier(ctrl)
	var queued []func()
	uc := auth.NewAuthUseCase(auth.Dependencies{
		Repo: repo, Password: password.New(password.Config{HashCost: 4}),
		Token:      token.MustNew(token.Config{TokenSignature: "test-signing-key-that-is-long-enough"}),
		Config:     config.AuthConfig{SessionIdleTTL: time.Hour, Hosts: testHosts("test")},
		Sessions:   testSessions(t),
		AttemptLog: func(f func()) { queued = append(queued, f) },
	})
	repo.EXPECT().GetUserByEmail(gomock.Any(), "missing@b.test").Return(postgres.User{}, pgx.ErrNoRows)
	_, _, _ = uc.SignIn(context.Background(), "missing@b.test", "x", "", authModel.SessionMetadata{})
	if len(queued) != 1 {
		t.Fatalf("queued %d writes, want 1 (nothing written before the hook runs)", len(queued))
	}
	repo.EXPECT().CreateSignInAttempt(gomock.Any(), gomock.Any()).Return(nil)
	queued[0]()
}

func TestSignIn_NoUser_TimingSafe(t *testing.T) {
	uc, repo, _ := newUC(t)
	repo.EXPECT().GetUserByEmail(gomock.Any(), "missing@b.test").Return(postgres.User{}, pgx.ErrNoRows)
	// No CreateSession expected.
	_, _, err := uc.SignIn(context.Background(), "missing@b.test", "whatever", "", authModel.SessionMetadata{})
	if !errors.Is(err, authModel.ErrAuthInvalidUserCredentials.Err()) {
		t.Fatalf("want ErrAuthInvalidUserCredentials, got %v", err)
	}
}

func TestRevokeSession_NotFound(t *testing.T) {
	uc, repo, _ := newUC(t)
	uid := uuid.Must(uuid.NewV7())
	sid := uuid.Must(uuid.NewV7())
	repo.EXPECT().RevokeUserSession(gomock.Any(), gomock.Any()).Return(nil, nil)
	if err := uc.RevokeSession(context.Background(), uid, sid); !errors.Is(err, authModel.ErrAuthSessionNotFound.Err()) {
		t.Fatalf("want ErrAuthSessionNotFound, got %v", err)
	}
}

func TestRevokeOtherSessions_NilGuard(t *testing.T) {
	uc, _, _ := newUC(t)
	if err := uc.RevokeOtherSessions(context.Background(), uuid.Must(uuid.NewV7()), uuid.Nil); err == nil {
		t.Fatal("expected error when current session id is nil")
	}
}

// Sessions stored before the address filter keep their internal address in the row (no migration): the list
// never shows it.
func TestListSessions_HidesStoredNonPublicAddresses(t *testing.T) {
	uc, repo, _ := newUC(t)
	uid := uuid.Must(uuid.NewV7())
	cur := uuid.Must(uuid.NewV7())
	repo.EXPECT().GetSessionsByUser(gomock.Any(), uid).Return([]postgres.Session{
		{ID: cur, UserID: uid, Metadata: []byte(`{"ip":"10.64.3.2","user_agent":"pod"}`)},
		{ID: uuid.Must(uuid.NewV7()), UserID: uid, Metadata: []byte(`{"ip":"100.64.1.1"}`)},
		{ID: uuid.Must(uuid.NewV7()), UserID: uid, Metadata: []byte(`{"ip":"fe80::1"}`)},
		{
			ID:       uuid.Must(uuid.NewV7()),
			UserID:   uid,
			Metadata: []byte(`{"ip":"2001:db8:85a3::8a2e:370:7334"}`),
		},
		{ID: uuid.Must(uuid.NewV7()), UserID: uid, Metadata: []byte(`{"ip":"::ffff:203.0.113.7"}`)},
	}, nil)
	out, err := uc.ListSessions(context.Background(), uid, cur)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	want := []string{"", "", "", "2001:db8:85a3::8a2e:370:7334", "203.0.113.7"}
	for i, s := range out {
		if s.IP != want[i] {
			t.Errorf("session %d: IP = %q, want %q", i, s.IP, want[i])
		}
	}
	if out[0].UserAgent != "pod" {
		t.Fatalf("the rest of the metadata stays: %+v", out[0])
	}
}

func TestListSessions_FlagsCurrent(t *testing.T) {
	uc, repo, _ := newUC(t)
	uid := uuid.Must(uuid.NewV7())
	cur := uuid.Must(uuid.NewV7())
	other := uuid.Must(uuid.NewV7())
	repo.EXPECT().GetSessionsByUser(gomock.Any(), uid).Return([]postgres.Session{
		{ID: cur, UserID: uid, Metadata: []byte(`{"ip":"1.1.1.1","user_agent":"x"}`)},
		{ID: other, UserID: uid, Metadata: []byte(`{}`)},
	}, nil)
	out, err := uc.ListSessions(context.Background(), uid, cur)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(out) != 2 || !out[0].IsCurrent || out[1].IsCurrent {
		t.Fatalf("current-session flag wrong: %+v", out)
	}
	if out[0].IP != "1.1.1.1" {
		t.Fatalf("metadata not parsed: %+v", out[0])
	}
}
