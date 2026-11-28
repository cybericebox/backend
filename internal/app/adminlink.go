package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/cybericebox/backend/internal/config"
	"github.com/cybericebox/backend/internal/delivery/repository"
	authUseCase "github.com/cybericebox/backend/internal/useCase/auth"
	"github.com/cybericebox/backend/pkg/token"
)

// adminLinkIssuer is the part of the auth use case the admin-link command needs.
type adminLinkIssuer interface {
	IssueSuperAdminSetupLink(ctx context.Context) (authUseCase.AdminLink, error)
}

// RunAdminLink is the `admin-link` subcommand: it prints a one-time setup link for the configured
// super admin, for a platform that has no mail provider yet. It does not migrate (the server does)
// and refuses a database whose schema is not current. The link goes to out only.
func RunAdminLink(ctx context.Context, cfg *config.Config, out io.Writer) error {
	repo := repository.NewRepository(repository.Dependencies{PostgresConfig: &cfg.Infrastructure.Postgres})
	defer repo.Close()
	if err := repo.SchemaCurrent(); err != nil {
		return err
	}
	uc := authUseCase.NewAuthUseCase(authUseCase.Dependencies{
		Repo:   repo,
		Token:  token.MustNew(token.Config{Keys: cfg.Auth.SetupTokenKeys, TokenSignature: cfg.Auth.TokenSignature, SetupTokenTTL: cfg.Auth.SetupTokenTTL}),
		Config: cfg.Auth,
	})
	return printAdminLink(ctx, uc, out)
}

// adminFactorResetter is the part of the auth use case the admin-reset-factor command needs.
type adminFactorResetter interface {
	ResetSuperAdminSecondFactor(ctx context.Context) error
}

// RunAdminResetFactor is the `admin-reset-factor` subcommand, the break-glass of the mandatory second factor: it removes
// the authenticator app, the passkeys and the recovery codes of the configured super admin and ends their sessions, so
// the next sign-in (with the password) must enrol a new factor. It runs against the database like admin-link, so it
// needs the operator's server access.
func RunAdminResetFactor(ctx context.Context, cfg *config.Config, out io.Writer) error {
	repo := repository.NewRepository(repository.Dependencies{PostgresConfig: &cfg.Infrastructure.Postgres})
	defer repo.Close()
	if err := repo.SchemaCurrent(); err != nil {
		return err
	}
	uc := authUseCase.NewAuthUseCase(authUseCase.Dependencies{
		Repo:   repo,
		Token:  token.MustNew(token.Config{Keys: cfg.Auth.SetupTokenKeys, TokenSignature: cfg.Auth.TokenSignature, SetupTokenTTL: cfg.Auth.SetupTokenTTL}),
		Config: cfg.Auth,
	})
	return resetAdminFactor(ctx, uc, out)
}

func resetAdminFactor(ctx context.Context, resetter adminFactorResetter, out io.Writer) error {
	if err := resetter.ResetSuperAdminSecondFactor(ctx); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, "the second factor of the super admin was removed and their sessions ended; the next sign-in must enrol a new one"); err != nil {
		return errors.Join(errors.New("write the result"), err)
	}
	return nil
}

func printAdminLink(ctx context.Context, issuer adminLinkIssuer, out io.Writer) error {
	link, err := issuer.IssueSuperAdminSetupLink(ctx)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(out, "%s\nexpires at %s (single use)\n", link.URL, link.ExpiresAt.UTC().Format(time.RFC3339)); err != nil {
		return errors.Join(errors.New("write the admin link"), err)
	}
	return nil
}
