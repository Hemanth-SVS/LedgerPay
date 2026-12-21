# LedgerPay

An ACID double-entry payment ledger and **agent-pay authorization engine** written in Go, backed by PostgreSQL, Redpanda (Kafka), and Redis.

LedgerPay is built around the core distributed-systems and financial invariants of real payment infrastructure: exact integer money (`BIGINT` paise), balanced journal entries, deadlock-free row locking, idempotent writes, transactional outbox/inbox event delivery, reconciliation, Ed25519-signed agent spending mandates, and production hardening (Redis rate limiting & caching, API key auth, HMAC-SHA256 pay-in webhooks, structured JSON logs, and Prometheus `/metrics`).

---

## Architecture

```mermaid
flowchart LR
    Client["Browser UI / Agent SDK"] -->|"HTTP + X-Request-ID"| GW["Gateway (:8080)<br/>Round-Robin + Failover + Redis Rate Limit"]
    GW -->|"Rate Limit Check"| Redis[("Redis 7<br/>Rate Limit & Summary Cache")]
    GW --> L1["Ledger Replica 1"]
    GW --> L2["Ledger Replica 2"]
    GW --> L3["Ledger Replica 3"]
    L1 & L2 & L3 -->|"ACID Tx: Journal + Outbox + Mandates + Audit"| PG[("PostgreSQL 16")]
    L1 & L2 & L3 -.->|"Read Cache"| Redis
    Relay["Outbox Relay"] -->|"SKIP LOCKED (Batch + Backoff)"| PG
    Relay -->|"RequireAll Acks"| RP["Redpanda (Kafka)"]
    RP -->|"transfer-events"| Consumer["Inbox Consumer<br/>(Deduplicated + DLQ)"]
    Consumer --> PG
```

---

## Key Features

### Core Ledger & Distributed Systems
* **Double-Entry Accounting:** Every transfer writes balanced `journal_lines` (signed `BIGINT` paise summing to `0`) with overflow checks and overdraft limits.
* **Deadlock-Free Pessimistic Locking:** Locks `mandates` and `accounts` in ascending `id` order (`SELECT ... FOR UPDATE`).
* **Idempotency Reservation (`ON CONFLICT DO NOTHING`):** Concurrent duplicate `Idempotency-Key` requests serialize on the unique constraint; changed bodies return `422 Unprocessable Entity`.
* **Transactional Outbox & Idempotent Inbox:** Events commit atomically with the journal, are published to Redpanda with `RequiredAcks: RequireAll` + exponential backoff, and are deduplicated by `consumer_inbox` (with `consumer_dead_letters` DLQ).
* **Safe Gateway Failover:** `cmd/gateway` round-robins across 3 `ledger` replicas with cooldown circuit breaking and **only** retries reads and keyed `POST /transfers` (never unkeyed creations).
* **Reconciliation & Retention Cleanup:** `cmd/reconcile` verifies conservation of money and `cached_balance` vs `SUM(journal_lines)`; `cmd/cleanup` prunes expired `idempotency_keys` and published `outbox` rows.

### Agent-Pay & Production Hardening
* **Ed25519 Signed Spending Mandates:** Deterministic English policy compiler (`internal/mandate/compile.go`) + atomic `FOR UPDATE` enforcement of per-tx cap, cumulative cap, payee allowlist, expiry, and human step-up confirmation (`confirm_above_paise`).
* **x402-Style Metered API:** `GET/POST /v1/metered/search` returns `402 Payment Required` quotes and settles via mandate-backed transfers.
* **Redis Rate Limiting & Caching:** Zero-dependency RESP2 client (`internal/cache`) powering per-IP sliding-bucket rate limits (`429 Retry-After`) and `GET /v1/summary` caching (with fail-open resilience).
* **API Key Authentication & Audit Logs:** Constant-time `Authorization: Bearer` / `X-API-Key` auth (`LEDGERPAY_API_KEYS` env or Postgres `api_keys` SHA-256 hashes) and `audit_logs` tracking for transfers, revocations, API key creation, and webhooks.
* **HMAC-SHA256 Pay-In Webhooks:** `POST /v1/webhooks/payin` verifies `X-Webhook-Signature` and settles idempotently (`webhook:<provider>:<event_id>`).
* **Observability:** Structured JSON `slog` logging with `X-Request-ID` propagation, security headers, and Prometheus `/metrics` on `gateway` and `ledger`.
* **Python Agent SDK:** `sdk/python/ledgerpay.py` with automatic `Idempotency-Key` generation, retries, and `402` handling.

---

## Quick Start (Docker Compose)

Prerequisites: Docker Desktop (Compose v2) and Python 3.10+.

```powershell
docker compose up --build -d
docker compose ps
docker compose --profile tools run --build --rm seed
python scripts/e2e.py
```

Open **<http://localhost:8080>** for the embedded web workspace (Payments walkthrough + Signed Mandates demo).

![LedgerPay transfer detail showing all delivery stages and balanced journal entries](docs/screenshots/ledgerpay-transfer.png)

### Two-Minute Browser Demo
1. **Payments:** Send ₹10.00 from account `1` to `2` → inspect journal lines and commit/publish/consume stages.
2. **Idempotency:** Click **Replay same request** (same transfer ID, unchanged balances), then **Try changed amount with this key** (HTTP `422`).
3. **Mandates:** Open **Mandates**, create a demo principal, preview and issue the ₹50/tx, ₹80 total rule (`payer 1, payee 42`), send ₹50.00, replay it, then verify a second ₹50.00 transfer is blocked by the cumulative cap.
4. **Step-Up Confirmation:** Issue `payer 2, 100 rupees per payment, total 100, payee 42, confirm above 10, for 7 days`, send ₹20.00, and approve via **Approve locally and continue**.

---

## Testing, Benchmarks & Tools

```powershell
# Go unit tests & static analysis (runs without Docker)
go test -v ./...
go vet ./...

# Python Agent SDK unit tests
python -m unittest discover -s sdk/python -p "test_*.py" -v

# Containerized integration & chaos tests (requires Docker)
docker compose --profile test run --rm integration-test
python scripts/bench.py --n 1000 --workers 32
python scripts/chaos.py --n 500 --workers 32
python scripts/smoke.py
docker compose --profile tools run --build --rm reconcile
docker compose --profile tools run --build --rm cleanup
```

To stop and preserve volumes: `docker compose down`. To wipe volumes: `docker compose down -v`.

---

## API Reference

| Method | Endpoint | Description |
| :--- | :--- | :--- |
| `GET` | `/` | Embedded web dashboard |
| `GET` | `/healthz` | Service health check |
| `GET` | `/metrics` | Prometheus metrics (`gateway` & `ledger`) |
| `GET` | `/v1/summary` | Ledger totals & drift summary (Redis-cached) |
| `GET` | `/v1/accounts/{id}` | Account balance & overdraft limit |
| `POST` | `/transfers` | Create balanced transfer (requires `Idempotency-Key`) |
| `GET` | `/v1/transfers?limit=20` | Recent transfers (`limit` 1–50) |
| `GET` | `/v1/transfers/{id}` | Transfer & outbox/inbox delivery status |
| `GET` | `/v1/transfers/{id}/lines` | Cursor-paginated journal lines (`after_id`) |
| `POST` | `/v1/principals` | Create human or agent principal |
| `POST` | `/v1/mandates/compile` | Compile English spending policy (or materialize) |
| `POST` | `/v1/mandates` | Create signed spending mandate |
| `GET` | `/v1/mandates` / `/{id}` | List or inspect mandates |
| `POST` | `/v1/mandates/{id}/confirm` | Issue step-up confirmation for a transfer hash |
| `POST` | `/v1/mandates/{id}/revoke` | Revoke a mandate |
| `GET`/`POST` | `/v1/metered/search` | x402 `402 Payment Required` metered search endpoint |
| `POST` | `/v1/webhooks/payin` | HMAC-SHA256 verified pay-in webhook settlement |
| `POST` | `/v1/api-keys` | Issue DB-backed hashed API key (`lp_live_...`) |
| `GET` | `/v1/audit-logs` | Recent audit log entries |

---

## Configuration (Environment Variables)

| Variable | Default | Description |
| :--- | :--- | :--- |
| `DATABASE_URL` | — | PostgreSQL connection string |
| `REDIS_URL` | *(disabled)* | Redis URL (`redis://redis:6379`) for rate limiting & caching |
| `RATE_LIMIT_PER_MIN` | `300` | Per-IP requests/min enforced by `gateway` |
| `LEDGERPAY_API_KEYS` | *(disabled)* | Comma-separated `secret:role` pairs (`admin`, `agent`, `reader`) |
| `AUTH_REQUIRED` | `false` | Enforce DB `api_keys` auth even if `LEDGERPAY_API_KEYS` is empty |
| `MANDATE_SIGNING_SEED` | dev seed | Shared Ed25519 seed across `ledger` replicas |
| `PAYIN_WEBHOOK_SECRET` | *(disabled)* | HMAC-SHA256 secret for `POST /v1/webhooks/payin` |
| `IDEMPOTENCY_TTL_HOURS` | `72` | Retention window for `cmd/cleanup` |
| `OUTBOX_TTL_HOURS` | `168` | Retention window for published outbox rows |

See [docs/PROJECT_GUIDE.md](docs/PROJECT_GUIDE.md) for the deep-dive architecture walkthrough, invariants, and design trade-offs.

---

## Project Structure

```text
LedgerPay/
├── .github/workflows/ci.yml   # Automated Go vet, unit tests, and Postgres integration tests
├── cmd/                       # Microservice & CLI entrypoints
│   ├── gateway/               # Reverse proxy, round-robin failover, Redis rate limiter
│   ├── ledger/                # Core HTTP API & embedded dashboard server
│   ├── relay/                 # Transactional outbox -> Redpanda/Kafka publisher
│   ├── consumer/              # Idempotent inbox consumer + DLQ handler
│   ├── reconcile/             # Conservation & balance-drift verifier
│   ├── cleanup/               # TTL retention job for idempotency_keys & outbox
│   └── seed/                  # Demo account & opening balance seeder
├── internal/                  # Private domain & platform packages
│   ├── audit/                 # Immutable audit_logs store
│   ├── cache/                 # Zero-dependency Redis RESP2 client
│   ├── httpapi/               # REST handlers, API key auth, and embedded web/ UI
│   ├── ledger/                # ACID double-entry transfer & journal engine
│   ├── mandate/               # Ed25519 policy compiler, signer, and verifier
│   ├── obs/                   # Structured JSON slog, security headers, Prometheus /metrics
│   ├── rails/                 # HMAC-SHA256 pay-in webhook verifier
│   └── store/                 # PostgreSQL connection pool & advisory-locked migrator
├── migrations/                # Embedded SQL schema migrations (001..006)
├── sdk/python/                # Python Agent SDK + unittest suite
├── scripts/                   # E2E, mandate smoke, chaos, and benchmark scripts
├── docs/                      # Architecture guide & screenshots
├── Dockerfile                 # Multi-stage Go binary builder
└── docker-compose.yml         # Full local stack (Postgres, Redis, Redpanda, services)
```
