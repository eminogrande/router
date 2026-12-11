package postgres

import (
	"context"
	"errors"
	"fmt"

	"weave-os/router/internal/auth"
	"weave-os/router/internal/postgres/dbbudget"
	"weave-os/router/internal/sqlc"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func (r *CredentialSubjectRepo) ResolveAdminSubscriptionOwner(ctx context.Context, installationID string) (auth.SubscriptionOwner, error) {
	installation, err := uuid.Parse(installationID)
	if err != nil {
		return auth.SubscriptionOwner{}, err
	}
	var owner auth.SubscriptionOwner
	err = pgx.BeginFunc(ctx, dbbudget.NewDBTX(r.pool), func(tx pgx.Tx) error {
		q := dbbudget.Queries(tx)
		if _, err := q.LockSubscriptionOwnerInstallation(ctx, installation); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return auth.ErrInstallationNotFound
			}
			return err
		}
		subjectID, err := q.GetActiveCredentialSubjectForInstallation(ctx, installation)
		if errors.Is(err, pgx.ErrNoRows) {
			subject, err := q.InsertCredentialSubject(ctx)
			if err != nil {
				return err
			}
			subjectID = subject.ID
			if err := q.InsertCredentialSubjectInstallation(ctx, sqlc.InsertCredentialSubjectInstallationParams{SubjectID: subjectID, InstallationID: installation}); err != nil {
				return err
			}
			if _, err := q.UpdateCredentialSubjectProjection(ctx, subjectID); err != nil {
				return err
			}
			if _, err := q.UpdateCredentialSubjectInstallationAccess(ctx, sqlc.UpdateCredentialSubjectInstallationAccessParams{AccessEnabled: true, SubjectID: subjectID, InstallationID: installation}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		owner = auth.SubscriptionOwner{SubscriberID: subjectID.String(), InstallationID: installation.String()}
		return nil
	})
	if err != nil {
		return auth.SubscriptionOwner{}, fmt.Errorf("resolve admin subscription owner: %w", err)
	}
	return owner, nil
}
