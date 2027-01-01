package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PasswordFunc supplies the password at login time, so that it can be rotated
// while the process runs. Nil means the connection URL carries it.
type PasswordFunc func(context.Context) (string, error)

func (f PasswordFunc) apply(ctx context.Context, cfg *pgx.ConnConfig) error {
	if f == nil {
		return nil
	}
	password, err := f(ctx)
	if err != nil {
		return err
	}
	cfg.Password = password
	return nil
}

// NewPool returns the connection pool shared by the repositories.
func NewPool(ctx context.Context, databaseURL string, password PasswordFunc) (*pgxpool.Pool, error) {
	return newPool(ctx, databaseURL, password, false)
}

// NewReadOnlyPool returns a pool on which Postgres itself refuses every write.
func NewReadOnlyPool(ctx context.Context, databaseURL string, password PasswordFunc) (*pgxpool.Pool, error) {
	return newPool(ctx, databaseURL, password, true)
}

func newPool(ctx context.Context, databaseURL string, password PasswordFunc, readOnly bool) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	if readOnly {
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.BeforeConnect = password.apply // runs for every new connection
	return pgxpool.NewWithConfig(ctx, cfg)
}
