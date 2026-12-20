package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"weave-os/router/internal/auth"
)

type rotationTx struct {
	pgx.Tx
	affected   string
	rolledBack bool
	insert     bool
}

func (t *rotationTx) Begin(context.Context) (pgx.Tx, error) { return t, nil }
func (t *rotationTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(t.affected), nil
}
func (t *rotationTx) Rollback(context.Context) error                   { t.rolledBack = true; return nil }
func (t *rotationTx) QueryRow(context.Context, string, ...any) pgx.Row { t.insert = true; return t }
func (*rotationTx) Scan(...any) error                                  { return errors.New("write failed") }

func TestEndpointRotationRollsBackAndCannotRestoreDeletedKey(t *testing.T) {
	for _, affected := range []string{"UPDATE 0", "UPDATE 1"} {
		db := &rotationTx{affected: affected}
		repo := NewExternalAPIKeyRepo(db, nil)
		_, err := repo.Create(t.Context(), auth.CreateExternalAPIKeyParams{InstallationID: uuid.NewString(), ReplacesID: uuid.NewString(), Provider: "custom_oai_1234567890abcde12345"})
		require.Error(t, err)
		require.True(t, db.rolledBack)
		if affected == "UPDATE 0" {
			require.ErrorIs(t, err, auth.ErrExternalAPIKeyNotFound)
			require.False(t, db.insert)
		} else {
			require.True(t, db.insert)
		}
	}
}
