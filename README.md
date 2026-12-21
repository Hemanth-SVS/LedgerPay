# LedgerPay

LedgerPay is a runnable payment-ledger lab built around the parts of payments that need careful engineering: exact money, balanced journal entries, safe retries, concurrent account updates, reconciliation, and reliable event delivery.

The API is written in Go. PostgreSQL is the source of truth. A transactional outbox publishes committed transfer events to Redpanda, and a Kafka consumer writes them to a deduplicated inbox. Docker Compose runs the full stack locally.

## Start the whole project

Prerequisites: Docker Desktop with Compose v2 and Python 3.10 or newer. Go is not needed on the host.

```powershell
docker compose up --build -d
docker compose ps
docker compose --profile tools run --build --rm seed
python scripts/e2e.py
```

Open <http://localhost:8080> for the browser workspace. It shows account totals, creates transfers, displays the journal and delivery stages, and includes the signed-mandate walkthrough. The end-to-end script submits a transfer, repeats it with the same idempotency key, checks a changed-body conflict, then waits until the event appears in the consumer inbox. It fails if the journal, conservation, or cached-balance invariants are wrong.

## Two-minute browser demo

1. In **Payments**, send ₹10.00 from account 1 to account 2. The transfer appears in Recent transfers with its two journal lines and commit, publication, and consumption stages.
2. Select **Replay same request**. The API returns the same transfer ID; the journal and balances do not change. Select **Try changed amount with this key** to demonstrate HTTP 422.
3. Refresh the page. The last transfer opens again, and **Refresh status** reads its delivery state from the API.
4. Open **Mandates**, create a demo principal, preview the sample instruction, and issue it. The rule is ₹50 per payment, ₹80 total, payer 1, payee 42, valid for 7 days.
5. Choose **Use for a transfer**, send ₹50.00, and replay the same request. Create a fresh ₹50.00 transfer; the cumulative cap denies it. The register refreshes the remaining budget from the API.
6. To show step-up, preview and issue `payer 2, 100 rupees per payment, total 100, payee 42, confirm above 10, for 7 days`. Send ₹20.00 using that mandate, then choose **Approve locally and continue**. This is a demo approval, not customer authentication.

![LedgerPay transfer detail showing all delivery stages and balanced journal entries](docs/screenshots/ledgerpay-transfer.png)

## Exercise and inspect it

```powershell
python bench.py --n 1000 --workers 32
python scripts/chaos.py --n 500 --workers 32
docker compose --profile tools run --build --rm reconcile
docker compose --profile test run --rm integration-test
python scripts/smoke.py
```

The benchmark reports request latency, unique committed transfers per second, retry behavior, database transfer count, balance drift, and conservation. It exits nonzero if the run fails its integrity checks. The chaos script SIGKILLs one ledger container **before** the benchmark starts, then restores it afterward; this measures a run with one replica already down, not a crash during in-flight requests. The mandate smoke demo exercises the optional signed-policy extension.

`docker compose down` stops the stack and preserves database history. To deliberately erase local database and broker volumes and start from an empty state, run `docker compose down -v` (or `make reset`).

## Design and API

- Money is signed integer paise; floating point is not used for ledger arithmetic.
- Each transfer is a balanced set of journal lines. Debits are negative and credits positive.
- The idempotency key, transfer, journal lines, cached balances, and outbox event are committed in one PostgreSQL transaction.
- Account rows are locked in sorted order. Competing first uses of an idempotency key serialize through a unique-key insert.
- The outbox relay publishes with synchronous broker acknowledgements. A crash after broker acknowledgement but before marking the row published can redeliver an event, so the consumer deduplicates by `event_id`.
- A reconciler compares account cached balances with journal-derived balances and checks total conservation.

Example transfer:

```http
POST /transfers
Idempotency-Key: order-42
Content-Type: application/json
```

```json
{"lines":[{"account_id":1,"amount":-500},{"account_id":2,"amount":500}]}
```

The amount above is 500 paise. Reusing `order-42` with the same normalized request returns the original response. Reusing it with changed transfer lines returns HTTP 422.

Useful read endpoints are `GET /v1/summary`, `GET /v1/accounts/{id}`, `GET /v1/transfers?limit=20`, `GET /v1/transfers/{id}`, and `GET /v1/transfers/{id}/lines?limit=20&after_id=…`. The transfer endpoint exposes outbox publication, consumer inbox delivery, and the journal sum for that transfer. Mandates use `GET /v1/mandates`, `GET /v1/mandates/{id}`, `POST /v1/principals`, `POST /v1/mandates/compile`, `POST /v1/mandates/{id}/confirm`, and `POST /v1/mandates/{id}/revoke`.

## What the code demonstrates

- Go HTTP services with a thin round-robin gateway and connection-failure failover.
- PostgreSQL transactions, row-level locks, migrations, a write-ahead journal, unique constraints, and `SKIP LOCKED` work claiming.
- Idempotent APIs that remain safe when requests are retried or the gateway cannot tell whether an upstream committed.
- Transactional outbox/inbox delivery with at-least-once semantics and consumer deduplication.
- Redpanda as a local Kafka-compatible broker.
- Docker multi-stage builds, reproducible containerized tests, a benchmark, a failure exercise, and reconciliation.
- An optional signed spending-mandate extension for agent-authorized payments.

See [PROJECT_GUIDE.md](PROJECT_GUIDE.md) for the architecture walkthrough, invariants, design choices, operational limits, implementation narrative, interview questions, and resume guidance.
