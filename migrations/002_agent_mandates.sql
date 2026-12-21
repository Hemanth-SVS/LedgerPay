-- Agent authorization envelope. Enforced in the same transaction as the journal.
-- Inspired by AP2 mandates, Stripe usage_limits, MAS Purpose Bound Money,
-- and the TVD (temporal-value-domain) capability model. Unlike most 2025
-- agent-pay protocols, cumulative caps and payee allowlists are not advisory:
-- the row is locked, checked, and spent_paise incremented before COMMIT.

CREATE TABLE IF NOT EXISTS principals (
    id         BIGSERIAL PRIMARY KEY,
    kind       TEXT NOT NULL CHECK (kind IN ('human', 'agent')),
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS mandates (
    id                     UUID PRIMARY KEY,
    principal_id           BIGINT NOT NULL REFERENCES principals(id),
    parent_id              UUID REFERENCES mandates(id),
    kind                   TEXT NOT NULL CHECK (kind IN ('intent', 'cart')),
    payer_account_id       BIGINT NOT NULL REFERENCES accounts(id),
    per_tx_limit_paise     BIGINT NOT NULL CHECK (per_tx_limit_paise > 0),
    cumulative_limit_paise BIGINT NOT NULL CHECK (cumulative_limit_paise > 0),
    spent_paise            BIGINT NOT NULL DEFAULT 0 CHECK (spent_paise >= 0),
    allowed_payees         BIGINT[] NOT NULL,
    valid_from             TIMESTAMPTZ NOT NULL,
    valid_until            TIMESTAMPTZ NOT NULL,
    confirm_above_paise    BIGINT,
    status                 TEXT NOT NULL CHECK (status IN ('active', 'revoked', 'exhausted')),
    intent_text            TEXT NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (valid_until > valid_from),
    CHECK (spent_paise <= cumulative_limit_paise),
    CHECK (per_tx_limit_paise <= cumulative_limit_paise)
);

CREATE INDEX IF NOT EXISTS mandates_principal_idx ON mandates (principal_id);

CREATE TABLE IF NOT EXISTS mandate_confirmations (
    id             UUID PRIMARY KEY,
    mandate_id     UUID NOT NULL REFERENCES mandates(id),
    request_hash   TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (mandate_id, request_hash)
);

ALTER TABLE transfers
    ADD COLUMN IF NOT EXISTS mandate_id UUID REFERENCES mandates(id),
    ADD COLUMN IF NOT EXISTS spend_paise BIGINT;

CREATE TABLE IF NOT EXISTS metered_receipts (
    id           UUID PRIMARY KEY,
    transfer_id  UUID NOT NULL REFERENCES transfers(id),
    resource     TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
