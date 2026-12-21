# LedgerPay: Project and Interview Guide

This is the technical reference for understanding, running, explaining, and improving LedgerPay. It describes the behavior implemented in this repository and calls out the limits of the local demo so interview claims stay accurate.

## 1. Project in one minute

LedgerPay is a small payment ledger that accepts transfers through an HTTP API. It stores money in integer paise, represents transfers as balanced journal lines, and updates account balance caches in the same PostgreSQL transaction. A globally unique idempotency key makes client retries safe. The transaction also writes an outbox event. A background relay publishes outbox rows to Redpanda; a consumer inserts each event into a PostgreSQL inbox before committing the Kafka offset. A reconciliation command checks the account caches against the journal.

The core design goal is to make the durable database transaction the boundary for a committed transfer. A successful API response means the journal, account cache, idempotency response, and outbox intent committed together. Event delivery happens afterward and is observable independently.

### Short interview introduction

> I built LedgerPay to study correctness problems behind money movement rather than make another CRUD app. The API uses integer minor units and a double-entry journal. It serializes first uses of idempotency keys through PostgreSQL uniqueness, locks account rows in a stable order, and writes an outbox row in the same transaction as the transfer. The relay and consumer use at-least-once delivery with an inbox uniqueness constraint, and I can run a benchmark, kill one API replica, and reconcile the books locally with Docker Compose.

## 2. What the running system contains

```mermaid
flowchart LR
    Client[Client / bench.py] --> Gateway[HTTP gateway]
    Gateway --> L1[Ledger replica 1]
    Gateway --> L2[Ledger replica 2]
    Gateway --> L3[Ledger replica 3]
    L1 --> PG[(PostgreSQL)]
    L2 --> PG
    L3 --> PG
    PG --> Relay[Outbox relay]
    Relay --> RP[(Redpanda / Kafka API)]
    RP --> Consumer[Event consumer]
    Consumer --> PG
    PG --> Reconcile[Reconcile command]
```

| Component | Why it exists | Main implementation |
| --- | --- | --- |
| Ledger API | Validates transfers and performs the atomic book update | `internal/ledger`, `internal/httpapi`, `cmd/ledger` |
| Gateway | Distributes requests and retries another replica after a network connection failure | `cmd/gateway` |
| PostgreSQL | Durable source of truth, transaction coordinator, journal, idempotency store, outbox and inbox | `migrations/*.sql` |
| Outbox relay | Bridges a committed SQL transaction to asynchronous event delivery without a dual-write gap | `cmd/relay` |
| Redpanda | Local Kafka-compatible event broker | `docker-compose.yml` |
| Consumer | Demonstrates safe at-least-once processing and deduplication | `cmd/consumer` |
| Reconciler | Detects cached-balance drift, unbalanced transfers, or conservation failures | `cmd/reconcile` |
| Seed command | Creates a balanced opening journal for local demonstrations | `cmd/seed` |
| Browser workspace | Visual transfer, journal, delivery, account lookup, and mandate walkthrough | `internal/httpapi/web`, embedded by `internal/httpapi/page.go` |
| `bench.py` | Measures throughput, latency, retry correctness, and ledger invariants | `bench.py` |
| `scripts/e2e.py` | Proves a transfer made it through API, outbox, broker, and inbox | `scripts/e2e.py` |
| `scripts/chaos.py` | SIGKILLs one API replica before a benchmark and restores it afterward | `scripts/chaos.py` |

### Why this stack

| Technology | Why it is here | Tradeoff to explain |
| --- | --- | --- |
| Go | One compiled language for the API, gateway, relay, consumer, seed, and reconcile commands | Explicit concurrency and small deployable binaries; less built-in ORM convenience |
| Go `net/http` | HTTP routing and server behavior without adding a framework layer | The project owns request limits, JSON errors, routing, timeouts, and observability choices |
| `pgx/v5` | Native PostgreSQL transactions, row locks, connection pools, and fast bulk `CopyFrom` seeding | Queries are explicit SQL and tied to PostgreSQL features |
| PostgreSQL | ACID transaction boundary and durable journal/idempotency/outbox data | One database remains the write bottleneck and availability dependency |
| `kafka-go` | Go client with synchronous producer writes and explicit fetch/commit behavior | The app must handle duplicate delivery and offset ordering correctly |
| Redpanda | Kafka-compatible local broker with a small Compose footprint | The single-node dev topology has no broker failover |
| Docker Compose | Reproducible local multi-service stack without a host Go installation | It models one machine, not production scheduling or failure domains |
| Python standard library | Small benchmark and demo scripts with no third-party packages | The load generator is a simple thread-based client, not a production traffic tool |
| UUIDs | Transfer and event identifiers can be generated independently by API replicas | Random IDs are not an ordering mechanism |
| Ed25519 | Mandate signatures can be verified with a public key and do not require sharing the signing secret | The Compose fallback key is development-only; deployments must inject a secret and rotate it deliberately |

### Data model

| Table | Purpose | Important rule |
| --- | --- | --- |
| `accounts` | Current account balance cache and overdraft limit | `cached_balance` is updated under a row lock and reconciled against the journal |
| `transfers` | One committed logical transfer | A transfer is committed only together with its balanced lines |
| `journal_lines` | Signed debit/credit records appended by the normal transfer path | Each line references one transfer and one account; debit negative, credit positive |
| `idempotency_keys` | Request hash, stored status/response, optional transfer ID | Primary key on `key` arbitrates concurrent first uses |
| `outbox` | Durable event intent written with a transfer | `event_id` is unique; `published_at` is set only after Kafka acknowledgement |
| `consumer_inbox` | Events durably handled by the consumer | Unique `event_id` absorbs redelivery; topic/partition/offset are also unique |
| `consumer_dead_letters` | Invalid messages and their raw payload/error | Unique topic/partition/offset prevents duplicate dead-letter rows |
| `principals`, `mandates`, `mandate_confirmations` | Optional agent identity, signed spending permissions, and step-up approvals | Mandate spend is checked and incremented under a row lock in the transfer transaction |

## 3. Build and run from a clean checkout

### Requirements

- Docker Desktop with Docker Compose v2
- Python 3.10+
- Host ports 8080, 5432, and 19092 available

The Go compiler runs inside the builder and test containers; installing Go locally is optional. The repository uses the Go version declared in `go.mod`, with the Docker builder pinned to `golang:1.27.4-bookworm`.

### First run (PowerShell)

```powershell
docker compose up --build -d
docker compose ps
docker compose --profile tools run --rm seed
python scripts/e2e.py
```

Open <http://localhost:8080> for the dashboard. The seed creates account 0 as a treasury and customer accounts 1 through 10,000. It inserts a matching opening transfer and journal lines so total account balances and journal-derived balances both start at zero. Seeding is now non-destructive: if accounts already exist, it reports that it skipped the operation.

The e2e demo uses accounts 1 and 2, transfers 100 paise, repeats the request with the same key, tries a changed-body replay, and checks that the exact transfer has one published event and one consumer inbox record. It also checks that the transfer's journal sums to zero and the system's drift and conservation values remain zero.

### Other workflows

```powershell
# Load test (use a seeded database)
python bench.py --n 1000 --workers 32

# SIGKILL one ledger replica before the load test; it is restarted afterward
python scripts/chaos.py --n 500 --workers 32

# Reconcile the persisted journal and account cache
docker compose --profile tools run --rm reconcile

# Go unit and PostgreSQL integration tests inside Docker
docker compose --profile test run --rm integration-test

# Optional signed-mandate / step-up / metered demo
python scripts/smoke.py
```

`docker compose down` stops containers but keeps PostgreSQL and Redpanda volumes. The explicitly destructive fresh-start command is `docker compose down -v`; it erases those local volumes. Do not use it if you want to keep local ledger history.

The repository also has Make targets (`make up`, `make demo`, `make bench`, `make chaos`, `make test`, `make reconcile`, `make down`, `make reset`). On Windows, run the equivalent Docker and Python commands above if GNU Make is not installed.

The `test` profile uses its own `postgres-test` service and `testpgdata` volume so integration fixtures cannot change the demo database or race the live outbox consumer.

## 4. Request and transaction walkthrough

The main write endpoint is `POST /transfers` with an `Idempotency-Key` header. Each line is `{account_id, amount}`; negative means debit, positive means credit. Values are paise. A request must contain at least two nonzero lines, and total debits must equal total credits.

The embedded browser workspace is served at the exact root path `/`; static assets are under `/assets/`. It uses the same HTTP API clients as other callers. `GET /v1/transfers?limit=20` returns newest transfers (limit 1–50, default 20). `GET /v1/transfers/{id}/lines?limit=20&after_id=…` returns journal lines in ascending database-ID order, with BIGINT IDs and paise values encoded as decimal strings. The cursor is the last returned line ID; an empty cursor means the first page. These reads do not mutate ledger data.

Mandate routes support the browser walkthrough: `POST /v1/principals` creates a demo identity; `POST /v1/mandates/compile` returns a deterministic preview, or creates a mandate when `materialize` is true; `GET /v1/mandates` and `GET /v1/mandates/{id}` read policies and current spend; `POST /v1/mandates/{id}/confirm` records approval for the canonical transfer request; and `POST /v1/mandates/{id}/revoke` revokes it. The browser shows active policies in its transfer form and refreshes remaining budget from the API after a mandate transfer. Its local “Approve” action is demonstration-only, not a real customer authentication flow.

```mermaid
sequenceDiagram
    participant C as Client
    participant G as Gateway
    participant A as Ledger API
    participant D as PostgreSQL
    participant R as Outbox relay
    participant K as Redpanda
    participant W as Consumer
    C->>G: POST /transfers + idempotency key
    G->>A: route request (fail over on network error)
    A->>D: BEGIN; reserve key using unique insert
    A->>D: lock mandates then accounts in sorted ID order
    A->>D: insert transfer + journal; update account caches
    A->>D: insert outbox event + stored HTTP response
    A->>D: COMMIT
    A-->>C: 201 + transfer_id
    R->>D: claim unpublished rows with SKIP LOCKED
    R->>K: synchronous publish, key = event_id
    R->>D: mark published after broker acknowledgement
    K->>W: deliver transfer event
    W->>D: insert inbox row (unique event_id)
    W->>K: commit offset after durable inbox commit
```

1. The API limits the request body, decodes JSON, and validates line balance and integer overflow before opening the transaction.
2. It canonicalizes the decoded request and hashes it. The confirmation ID is omitted from the request hash so obtaining step-up confirmation does not change the transfer identity.
3. It inserts an idempotency row with a unique key. `ON CONFLICT DO NOTHING` lets the unique index serialize concurrent first requests. A competing insert waits for the owner to commit or roll back.
4. If the key already exists, the API locks and reads its row. A different hash returns HTTP 422. The same hash returns the exact stored status and response body.
5. If the request uses a spending mandate, the API locks and checks that mandate before locking accounts. This keeps cumulative spend and the transfer write atomic.
6. The API locks every participating account in ascending account ID order. It computes the new cached balances, rejects overflow, and rejects balances below the configured overdraft limit.
7. It inserts the transfer, journal lines, and event; updates cached balances; and fills in the idempotency response. All are committed together. Any error rolls the transaction back.

The request transaction uses PostgreSQL `READ COMMITTED` plus explicit locks for rows that must be serialized. The project does not rely on `SERIALIZABLE` isolation for each transfer. PostgreSQL documents that row locking blocks conflicting updates until the transaction ends and that `SKIP LOCKED` is suitable for queue-like work claiming, which is why these mechanisms fit the account and outbox paths ([row locking](https://www.postgresql.org/docs/current/explicit-locking.html), [`SELECT` locking clauses](https://www.postgresql.org/docs/current/sql-select.html), [transaction isolation](https://www.postgresql.org/docs/current/transaction-iso.html)).

## 5. Invariants and how the code protects them

### Money and balance

- **Integer minor units:** Every amount is `int64` paise. No binary floating-point conversion occurs in the ledger core.
- **Balanced transfer:** The signed journal lines sum to zero. Validation separately accumulates debits and credits using checked addition to avoid overflow.
- **No silent balance wraparound:** New balances use checked integer addition; values outside the signed 64-bit range are rejected.
- **Overdraft:** An account's next balance must be at least `-overdraft_limit`.
- **Cache agrees with journal:** Every account stores a `cached_balance` to make reads cheap. The source journal remains the audit trail; the reconcile job recomputes the journal balance and detects any cache drift.
- **Conservation:** The sum of all account balances, including the treasury account, should be zero. The seeded opening transfer balances customer credits with a treasury debit.

The application validates the sum of journal lines before writing them. A normal PostgreSQL `CHECK` constraint cannot check a sum across all rows in a transfer; a production design could add a deferred constraint trigger or restrict all writes to a trusted transaction service. Reconciliation supplies a second detection path but is not a substitute for database write permissions.

### Idempotency

The `idempotency_keys.key` primary key is the concurrency primitive. It handles the race where two requests arrive with a key that has no row yet; a `SELECT ... FOR UPDATE` by itself cannot lock a missing row. The first transaction inserts a reservation, performs the transfer, stores the response, and commits. A concurrent same-key request waits at the unique index and then reads the completed response.

Expected behavior:

| Case | Result |
| --- | --- |
| Same key, same normalized request, sequential replay | Original response and transfer ID |
| Same key, same request, simultaneous calls to different replicas | One transfer; all successful callers see one transfer ID |
| Same key, changed request body | HTTP 422; no second transfer |
| Client times out after the database commits and retries | Stored response is returned; no second debit |
| Validation/overdraft failure | Transaction rolls back; the key reservation is not committed |

Keys are globally unique in this demo database. A multi-tenant production API should scope them by authenticated merchant or client, add a retention policy, and define what happens when a key expires.

### Concurrency and deadlocks

All account IDs are deduplicated and sorted before `SELECT ... FOR UPDATE`. Two transfers that touch the same accounts therefore acquire locks in the same order. This reduces a common deadlock cycle. The database is still the concurrency coordinator; the three API replicas share it.

Sorted account locks do not remove contention on a hot account. At high volume, one popular account can become the bottleneck. The benchmark intentionally chooses from a small set of 100 accounts to expose some contention. A sharded ledger, account-level queue, or partitioned balance model may improve throughput, but changes ordering and reconciliation semantics and needs careful design.

## 6. Outbox, broker, and consumer semantics

The transfer transaction inserts an outbox row alongside the ledger update. This avoids the dual-write failure in which PostgreSQL commits but a direct Kafka publish fails, or Kafka publishes but the database rolls back.

Migration `004_event_delivery.sql` adds the inbox and dead-letter tables. It also reopens older outbox rows whose payloads lack `event_id`: an earlier placeholder relay had marked those rows as published after logging them, but had never sent them to a broker.

Migration `005_cleanup_unused_receipts.sql` retires the old unused metered-receipt table. It drops the table only when empty; if it has historical rows, it renames it to `metered_receipts_legacy` so the data remains available for inspection.

The relay selects unpublished rows in ID order with `FOR UPDATE SKIP LOCKED`, publishes a batch synchronously, and marks those rows published only after a broker acknowledgement. Multiple relay instances can claim different rows. The Kafka writer is configured with `Async: false` and `RequiredAcks: RequireAll`; the library documents synchronous writes and all-replica acknowledgements ([kafka-go writer documentation](https://github.com/segmentio/kafka-go/blob/v0.4.51/writer.go)).

The outbox and broker still cannot be committed in one atomic transaction. If the relay receives the Kafka acknowledgement and crashes before the SQL commit marking rows published, the same event is published again after restart. Delivery is therefore **at least once**, not exactly once. Every outbox row has a stable UUID `event_id`; the relay uses it as the Kafka key, and the consumer inbox has a unique constraint on it.

The consumer calls `FetchMessage`, persists the inbox row, commits that SQL transaction, then commits the Kafka offset. A crash between the database commit and offset commit causes redelivery; the `event_id` uniqueness check turns it into a no-op if the payload matches. The consumer parks malformed or unknown event types in `consumer_dead_letters` before advancing the offset. If database persistence fails, it exits rather than committing a later offset past the failed message. Kafka consumers should explicitly commit only after processing; kafka-go documents the distinction between `ReadMessage` auto-commit and `FetchMessage`/`CommitMessages` ([reader source](https://github.com/segmentio/kafka-go/blob/v0.4.51/reader.go)).

The inbox currently proves durable consumption; it does not trigger an external side effect. If a real consumer sends email or calls another payment service, that side effect needs its own idempotency strategy or another transactional outbox. Kafka is not an exactly-once shield for arbitrary external APIs.

The relay uses the random `event_id` as its Kafka key. The hash balancer spreads events across the three partitions, but it does not guarantee ordering of transfers for one account. PostgreSQL remains authoritative; if a consumer needs per-account ordering, the event key and aggregate sequence design must change together.

The local Compose broker is one Redpanda node in `dev-container` mode with a three-partition, one-replica topic. This makes the whole project easy to run on a laptop. It does **not** provide broker fault tolerance: one replica is not a production replication factor. Redpanda's documentation describes `dev-container` mode as a development setup and `rpk topic create` supports explicit partition and replica counts ([development start mode](https://docs.redpanda.com/streaming/current/reference/rpk/rpk-redpanda/rpk-redpanda-start/), [topic configuration](https://docs.redpanda.com/streaming/current/develop/manage-topics/config-topics/)).

## 7. Failure behavior

| Failure | Expected behavior |
| --- | --- |
| One ledger container gets SIGKILL | The gateway tries another replica after a connection error and temporarily moves the failed replica to the end of its candidate list. The current chaos script stops the replica before starting its benchmark and restores it afterward. |
| All API replicas are unavailable | Gateway returns 502. The caller should retry with the same idempotency key. |
| PostgreSQL is unavailable | Ledger writes fail; there is no local write buffer that could accept money movement without the source of truth. |
| Relay is down | Transfers continue to commit; outbox rows remain pending and publish after relay recovery. |
| Broker publish is rejected or times out | The relay does not mark the row published and retries with backoff. A publish may have succeeded despite a timeout, so duplicates are possible. |
| Relay crashes after broker acknowledgement | Outbox row is sent again after restart; consumer deduplicates by event ID. |
| Consumer database commit succeeds but offset commit fails | Event is redelivered; inbox uniqueness absorbs the duplicate. |
| Event payload is invalid | Raw event and error are saved to the dead-letter table, then its Kafka offset is committed. |
| Database commit result is ambiguous to the API caller | Client retry uses the same idempotency key and gets the stored result if the first commit succeeded. |

The gateway retries only transport errors. It does not retry an HTTP 4xx/5xx response because application code may have already acted. The request body is buffered up to 1 MiB so it can be replayed to another replica. A replica that failed a connection attempt is moved to the end of the candidate list for two seconds, then probed again. Idempotency is still required for a client retry after an ambiguous network failure.

## 8. Measurements and benchmark method

Run:

```powershell
python bench.py --n 2000 --workers 32 --dup-rate 0.2
```

`n` is the number of unique transfer requests. A deterministic seeded generator chooses payer/payee pairs from accounts 1–100 and amounts from 1–1,000 paise. A randomly chosen fraction are replayed with the same key and same body; the default is 20%. The script measures each HTTP request, calculates nearest-rank p50 and p99 latency over first attempts plus retries, and reports unique committed transfers divided by benchmark wall time.

It also checks that each first attempt succeeded, retry responses contain the same transfer ID, no duplicate IDs were observed for one key, the database transfer count grew by exactly `n`, balance drift is zero, and total balance conservation is zero. It exits with code 2 if an integrity check fails. Do not benchmark while another writer is active: the before/after transfer-count comparison is designed for an isolated run.

Record the full printed output, date, Docker/Compose versions, machine CPU/RAM, `n`, worker count, retry rate, and whether chaos was active. Repeat at least three times and report a median; do not select only the fastest run. Report latency as API request latency, not as broker delivery latency. The e2e script separately checks delivery to the consumer inbox.

### Measured local run (2026-12-08)

Environment: Windows host with an AMD Ryzen 7 8845HS (8 cores / 16 logical processors) and 15.3 GiB RAM; Docker Engine 28.5.1 / Compose 2.40.3; Docker allocated 16 vCPU and about 7.4 GiB RAM; Go builder 1.27.4, PostgreSQL 16-alpine, Redpanda 26.3.1. Each healthy run used `n=2000`, 32 workers, and 20% exact same-key replays. This is one laptop and one local database, not a service-level guarantee.

| Healthy run | Unique transfers/s | p50 (ms) | p99 (ms) | First-attempt failures | Duplicate transfer IDs | Drift (paise) | Conservation (paise) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 426.32 | 54.09 | 172.84 | 0 | 0 | 0 | 0 |
| 2 | 406.98 | 60.89 | 149.71 | 0 | 0 | 0 | 0 |
| 3 | 286.56 | 83.20 | 305.82 | 0 | 0 | 0 | 0 |
| Median | **406.98** | **60.89** | **172.84** | **0** | **0** | **0** | **0** |

The historical 500-transfer SIGKILL result used the script that stops 1 of 3 ledger replicas before the benchmark begins. It used 32 workers and 20% retries; all 500 first attempts succeeded, there were zero duplicate transfer IDs, balance drift was 0, conservation was 0, throughput was 304.01 unique transfers/s, p50 was 40.05 ms, and p99 was 811.75 ms. Preserve these historical measurements, but describe them as a run with one replica already down. They do not measure a crash while requests are in flight.

### Resume wording

Use only results from a run you can reproduce. On the recorded local run, the evidence supports wording like:

> Built a Go/PostgreSQL double-entry payment ledger with atomic idempotency and a transactional Kafka outbox; measured a median **407 unique transfers/s** at **p99 173 ms** over three 2,000-transfer runs with **20% request replays**, **zero duplicate transfers**, and **zero balance drift**. With one of three API replicas already SIGKILLed before the 500-transfer run, all **500 transfers** succeeded with **zero balance drift** (p99 812 ms).

Do not claim that the broker was highly available, that arbitrary failures never lose data, or that exactly-once delivery was achieved. The local broker is single-node, and delivery is intentionally at-least-once with deduplication.

## 9. Implementation map and build story

The project can be explained as a sequence of engineering decisions:

1. **Model the ledger first.** `migrations/001_init.sql` defines accounts, transfers, journal lines, idempotency keys, and outbox. Amounts use `BIGINT`; each journal line references an account and transfer.
2. **Make transfers atomic.** `internal/ledger/ledger.go` validates and writes the idempotency response, transfer, journal, cached balances, and outbox inside one transaction.
3. **Handle concurrency.** Reserve the key with a unique insert and lock accounts in sorted order. The integration test launches 100 same-key calls through three independent pools and checks one transfer, two journal lines, one outbox row, and one idempotency row.
4. **Add authorization as an extension.** `internal/mandate` compiles a constrained natural-language spending instruction into limits, signs the canonical envelope with Ed25519, supports step-up confirmation, and checks spend while holding the mandate row lock. It is intentionally an optional feature layered over the same transfer transaction.
5. **Bridge the database to the broker.** The outbox relay claims pending work with `SKIP LOCKED`, waits for synchronous broker acknowledgement, and only then marks rows published.
6. **Make consumption restart-safe.** The consumer persists an inbox record before acknowledging the Kafka offset and uses a unique event ID to absorb redelivery.
7. **Add proof and operations.** `reconcile`, `bench.py`, the end-to-end script, and the chaos script each test a different property. The benchmark does not replace reconciliation; each is an independent check.
8. **Package it reproducibly.** The multi-stage Dockerfile builds small static binaries; Compose starts the same database, broker, relay, consumer, and replicas used by the demo; CI runs vet and Go tests against PostgreSQL.

### File map

- `cmd/ledger/main.go`: starts one API replica and runs migrations through `store.Connect`.
- `cmd/gateway/main.go`: round-robin routing and network-error failover.
- `internal/ledger/ledger.go`: money validation, transaction, idempotency, locking, account queries and summary.
- `internal/httpapi/server.go`: HTTP endpoints and status mapping.
- `internal/httpapi/page.go` and `internal/httpapi/web/`: embedded dashboard, styles, and browser client.
- `internal/store`: connection pool and advisory-lock-protected embedded migrations.
- `migrations`: schema history; migration files are embedded into the binaries.
- `cmd/relay/main.go`: PostgreSQL outbox polling and Kafka publication.
- `cmd/consumer/main.go`: Kafka fetch, inbox deduplication, dead letters and offset commits.
- `cmd/reconcile/main.go`: journal and balance invariant report.
- `cmd/seed/main.go`: balanced opening accounts and journal, only for an empty account table.
- `internal/mandate`: signed payment permissions and step-up confirmation.
- `scripts/smoke.py`: optional mandate flow demo.
- `.github/workflows/ci.yml`: PostgreSQL-backed CI test job.

## 10. Interview questions and answer notes

### Why use integer paise instead of decimal or `float64`?

The currency's smallest unit is integral, so paise maps directly to an integer. Binary floating-point cannot represent many decimal fractions exactly and can make equality or summation checks unreliable. Integer arithmetic still needs overflow checks, which the validation and balance update code perform.

### Why keep both a journal and a cached account balance?

The journal is the auditable source of truth and supports reconstruction. A cached balance makes the common balance read cheap. Maintaining both adds write work and can drift, so both are updated atomically and the reconciler compares them.

### Why does `READ COMMITTED` work here?

Each transfer knows the exact account rows it will mutate. It locks those rows before reading cached balances, and later transactions wait for those rows. The idempotency key is serialized by a unique index. This design does not rely on a broad predicate staying unchanged. More complex cross-row rules would need additional locking or `SERIALIZABLE` with retry handling.

### Why sort the account IDs before locking?

If two transfers need accounts A and B, one should not lock A then wait on B while another locks B then waits on A. A common order reduces that deadlock cycle. Deadlocks can still occur through other tables or lock paths, so production code should also classify and retry PostgreSQL deadlock/serialization errors safely.

### Why is a `SELECT FOR UPDATE` not enough for a new idempotency key?

There is no row to lock before the first insert. The primary-key unique index arbitrates concurrent inserts. A losing `ON CONFLICT DO NOTHING` waits for the competing transaction's result and then reads the committed row.

### What exactly is hashed for an idempotency replay?

The JSON is decoded into `TransferRequest`, marshaled in the struct's field order, and hashed with SHA-256. The confirmation ID is removed from the hash. Line order is retained, and the key is global in this demo. This is a documented API choice; a public API would define canonicalization and key scope as part of its contract.

### Why write an outbox instead of publishing to Kafka inside the request handler?

PostgreSQL and Kafka do not share the ordinary SQL transaction. Publishing directly creates a dual-write window. Writing the outbox row in the transfer transaction makes the event intent durable if and only if the transfer commits.

### Why is event delivery at-least-once?

The relay must publish and then mark the database row. A crash can happen after the broker ack and before the SQL commit. It cannot know after restart whether the broker accepted that event, so it sends again. Stable event IDs and an idempotent inbox make the duplicate safe.

### Why commit the Kafka offset after the inbox database transaction?

Committing before the database write could lose an event if the consumer crashes after the offset advances. Committing after the database write may create duplicates, but duplicates are detectable and safe. In this system, avoiding loss is prioritized over avoiding redelivery.

### What does `SKIP LOCKED` do for the relay?

It lets multiple relay instances claim different pending outbox rows rather than block behind the same first row. PostgreSQL notes that this gives an inconsistent general-purpose view, but it suits queue-like claiming where skipped locked work will be picked up later.

### What is the hot-account bottleneck?

Row-level locking makes one account's balance updates serial. A highly contended account limits throughput regardless of the number of API replicas. Options include per-account queues or partitioned ledger streams, but those choices make ordering and read semantics more complex.

### What does the chaos test prove, and what does it not prove?

The current script proves that the gateway can serve the benchmark while one API replica is already unavailable at the TCP level, then restores that container. It does not kill the process during active requests. It also does not test database failover, broker failure, process memory corruption, network partitions, host loss, or multi-region operation.

### Why not use `SERIALIZABLE` everywhere?

Serializable isolation can detect and abort transactions that cannot be ordered serially, which requires a correct retry loop and may add aborts under load. This transfer has known rows and explicit locks, so `READ COMMITTED` is a deliberate simpler choice. Broader invariants may justify serializable transactions or a dedicated lock row.

### What would you improve before production?

Authentication and tenant-scoped idempotency; request and connection limits; structured logs, metrics and tracing; migration rollback/expand strategy; PostgreSQL backups and restore drills; broker replication and TLS/SASL; alerting on outbox age and dead letters; controlled retry budgets; ledger access controls; retention/archival; and load tests with hot-account and larger datasets. I would also add latency injection and measure broker delivery lag under sustained load.

## 11. Boundaries and future work

This repository is a portfolio systems project and a local correctness lab. It is not a production payment processor.

- No authentication, authorization boundary, merchant isolation, TLS, or production secrets management.
- One local PostgreSQL instance and one local Redpanda node; no HA or failover for either.
- Gateway checks only for connection errors and uses a short local ejection cooldown; it is not a service-discovery or active health-checking load balancer.
- The consumer inbox demonstrates durable event intake; it does not model downstream business side effects.
- Benchmark values depend on CPU, disk, Docker, request count, worker count, and database state. Save the output from the actual machine.
- No latency toxic is injected yet; the chaos script covers one API process SIGKILL only.
- Idempotency records and inbox rows currently have no retention/partitioning policy.
- The dashboard is intentionally small and is for local inspection, not a secure admin console.

Good next extensions after the core is understood:

1. Add Prometheus metrics for request counts/latency, lock wait time, relay backlog age, consumer lag, retries and dead letters.
2. Add a Toxiproxy profile to inject broker and database latency/disconnections in addition to killing an API process.
3. Benchmark a hot account separately from a uniform account distribution and plot throughput versus worker count.
4. Add account-scoped idempotency, authentication, and per-client request quotas.
5. Add PostgreSQL backup/restore scripts and test recovery with a fresh volume.
6. Run a multi-broker Redpanda topology with a replication factor appropriate to the fault model.
7. Make journal correction impossible through public API and add a privileged adjustment-transfer workflow with immutable audit metadata.

## 12. External references

These primary references explain the concurrency and delivery primitives used here:

- [PostgreSQL transaction isolation](https://www.postgresql.org/docs/current/transaction-iso.html)
- [PostgreSQL explicit and row-level locking](https://www.postgresql.org/docs/current/explicit-locking.html)
- [PostgreSQL `SELECT` locking clauses and `SKIP LOCKED`](https://www.postgresql.org/docs/current/sql-select.html)
- [kafka-go synchronous writer and acknowledgements](https://github.com/segmentio/kafka-go/blob/v0.4.51/writer.go)
- [kafka-go reader fetch and commit behavior](https://github.com/segmentio/kafka-go/blob/v0.4.51/reader.go)
- [Redpanda dev-container start mode](https://docs.redpanda.com/streaming/current/reference/rpk/rpk-redpanda/rpk-redpanda-start/)
- [Redpanda topic configuration](https://docs.redpanda.com/streaming/current/develop/manage-topics/config-topics/)
- [Go release history](https://go.dev/doc/devel/release)
