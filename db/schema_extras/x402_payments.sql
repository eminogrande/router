-- Schema declaration for sqlc only; never applied as a migration.
--
-- The payment edge creates router.x402_payments at boot
-- (internal/paymentedge/journal.go, NewPostgresJournal) instead of through
-- db/migrations, so sqlc cannot see the table. Keep this shape in sync with
-- that DDL: the dashboard people query reads the settled payer from here.
CREATE TABLE router.x402_payments (
    payment BYTEA PRIMARY KEY,
    idempotency BYTEA UNIQUE,
    binding BYTEA NOT NULL UNIQUE,
    request_id TEXT NOT NULL UNIQUE,
    started TIMESTAMPTZ NOT NULL DEFAULT now(),
    state TEXT NOT NULL CHECK (state IN ('generating','retry','settling','paid')),
    result BYTEA,
    receipt TEXT NOT NULL DEFAULT '',
    payer TEXT,
    paid_at TIMESTAMPTZ
);
