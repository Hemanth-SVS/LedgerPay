-- LedgerPay schema. Money is always integer paise. Never float.

CREATE TABLE IF NOT EXISTS accounts (
    id              BIGINT PRIMARY KEY,
    cached_balance  BIGINT NOT NULL DEFAULT 0,
    overdraft_limit BIGINT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS transfers (
    id           UUID PRIMARY KEY,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    status       TEXT NOT NULL CHECK (status IN ('committed'))
);

-- Journal lines belonging to one transfer. SUM(amount) per transfer_id must be 0.
CREATE TABLE IF NOT EXISTS journal_lines (
    id           BIGSERIAL PRIMARY KEY,
    transfer_id  UUID NOT NULL REFERENCES transfers(id),
    account_id   BIGINT NOT NULL REFERENCES accounts(id),
    amount       BIGINT NOT NULL, -- signed paise; debit negative / credit positive from account view
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS journal_lines_account_idx ON journal_lines (account_id);
CREATE INDEX IF NOT EXISTS journal_lines_transfer_idx ON journal_lines (transfer_id);

CREATE TABLE IF NOT EXISTS idempotency_keys (
    key            TEXT PRIMARY KEY,
    request_hash   TEXT NOT NULL,
    transfer_id    UUID REFERENCES transfers(id),
    status_code    INT NOT NULL,
    response_body  JSONB NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS outbox (
    id           BIGSERIAL PRIMARY KEY,
    event_id     UUID NOT NULL UNIQUE,
    transfer_id  UUID NOT NULL REFERENCES transfers(id),
    payload      JSONB NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS outbox_unpublished_idx ON outbox (id) WHERE published_at IS NULL;
