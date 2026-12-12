-- One-time operator DDL. No default funding or automatic replenishment.
CREATE TABLE router.free_chat_sponsors (
    installation_id uuid PRIMARY KEY REFERENCES router.model_router_installations(id),
    key_hash text NOT NULL UNIQUE CHECK (key_hash ~ '^[a-f0-9]{64}$'),
    model text NOT NULL CHECK (model <> ''),
    enabled boolean NOT NULL DEFAULT false,
    lifetime_usd_micros bigint NOT NULL CHECK (lifetime_usd_micros > 0),
    max_request_usd_micros bigint NOT NULL CHECK (max_request_usd_micros > 0),
    reserved_usd_micros bigint NOT NULL DEFAULT 0
        CHECK (reserved_usd_micros BETWEEN 0 AND lifetime_usd_micros)
);
