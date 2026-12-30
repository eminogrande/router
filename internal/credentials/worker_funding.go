package credentials

import (
	"context"
	"errors"
	"fmt"

	"weave-os/router/internal/flags"
	"weave-os/router/internal/inference"
	"weave-os/router/internal/router/catalog"
)

var ErrWorkerIncludedSubscriptionOnly = errors.New("worker Auto is limited to open models on verified included subscription endpoints")

func WorkerIncludedSubscriptionOnly(ctx context.Context) bool {
	return flags.BoolOr(ctx, flags.KeyWorkerIncludedSubscriptionOnly, false)
}

func AuthorizeWorkerIncludedAttempt(ctx context.Context, target inference.Target) error {
	if !WorkerIncludedSubscriptionOnly(ctx) {
		return nil
	}
	if !catalog.BindingIsVerifiedIncluded(target.CatalogID, target.Provider) {
		return fmt.Errorf("%w: model %q on endpoint %q", ErrWorkerIncludedSubscriptionOnly, target.CatalogID, target.Provider)
	}
	return nil
}
