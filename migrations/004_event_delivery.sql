CREATE TABLE IF NOT EXISTS consumer_inbox (
    event_id       UUID PRIMARY KEY,
    transfer_id    UUID NOT NULL REFERENCES transfers(id),
    payload        JSONB NOT NULL,
    topic          TEXT NOT NULL,
    partition_id   INT NOT NULL,
    message_offset BIGINT NOT NULL,
    received_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (topic, partition_id, message_offset)
);

CREATE TABLE IF NOT EXISTS consumer_dead_letters (
    id             BIGSERIAL PRIMARY KEY,
    topic          TEXT NOT NULL,
    partition_id   INT NOT NULL,
    message_offset BIGINT NOT NULL,
    message_key    BYTEA NOT NULL,
    payload        BYTEA NOT NULL,
    error          TEXT NOT NULL,
    received_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (topic, partition_id, message_offset)
);

-- The previous relay only logged events and set published_at. Requeue those
-- legacy rows so this real broker relay can deliver them for the first time.
UPDATE outbox
SET published_at = NULL
WHERE published_at IS NOT NULL
  AND NOT (payload ? 'event_id');
