package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"weave-os/router/cmd/sponsorconfig"
	"weave-os/router/internal/auth"
	"weave-os/router/internal/config"
	"weave-os/router/internal/paymentedge"
)

func main() {
	os.Exit(runMain())
}

func runMain() int {
	dsn := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	sponsorKey := strings.TrimSpace(os.Getenv("ROUTER_FREE_CHAT_KEY"))
	paidKey := strings.TrimSpace(os.Getenv("ROUTER_INTERNAL_ROUTER_KEY"))
	model := config.FreeChatModel()
	allowPaused := len(os.Args) == 2 && os.Args[1] == "--allow-paused"
	paused := !sponsorconfig.IncludedCodeFastGateway()
	if (!allowPaused && (len(os.Args) != 1 || paused)) || dsn == "" || model == "" ||
		!routerCredential(sponsorKey) || !routerCredential(paidKey) || sponsorKey == paidKey {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: invalid or incomplete configuration")
		return 2
	}
	if paused {
		if _, err := fmt.Fprintln(os.Stdout, `{"ready":false,"paused":true}`); err != nil {
			fmt.Fprintln(os.Stderr, "sponsor-preflight: could not write report")
			return 1
		}
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: database connection failed")
		return 1
	}
	defer func() { _ = conn.Close(ctx) }()
	snapshot, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: read-only transaction failed")
		return 1
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	report, err := paymentedge.CheckFreeChatSponsor(ctx, snapshot,
		auth.HashAPIKeySHA256(sponsorKey), auth.HashAPIKeySHA256(paidKey), model)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: database check failed")
		return 1
	}
	if err := snapshot.Commit(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: could not finish read-only transaction")
		return 1
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintln(os.Stderr, "sponsor-preflight: could not write report")
		return 1
	}
	if !report.Ready {
		return 1
	}
	return 0
}

func routerCredential(credential string) bool {
	return strings.HasPrefix(credential, "rk_") && len(credential) > len("rk_") &&
		!strings.ContainsAny(credential, " \t\r\n")
}
