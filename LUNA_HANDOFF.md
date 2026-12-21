# LedgerPay implementation handoff

## Outcome

A reviewer on a laptop opens the dashboard, sends ₹10 between two seeded accounts, sees the corresponding debit and credit, replays the request, and watches the same transfer reach the consumer inbox. They can reopen the transfer after a refresh and explain what each stage proves. A second walkthrough shows a signed spending limit allowing one payment and denying the next.

Keep Go, PostgreSQL, Redpanda and Compose. Serve HTML, CSS and browser JavaScript from the existing Go server using go:embed. This keeps the existing startup command and same-origin API. The target is a local portfolio demo using demo balances.

## Starting point

The transfer transaction, account locks, idempotency reservation, outbox relay, inbox consumer, reconciler and signed mandates already exist. The home page in internal/httpapi/page.go shows totals, account lookup and recent mandates. scripts/e2e.py already demonstrates the core write, replay, conflict and delivery flow through HTTP. Use it as the reference for the browser flow. Read individual sections of PROJECT_GUIDE.md when needed.

## Implementation order

### 1. Make write retries safe

Read cmd/gateway/main.go, internal/ledger/ledger.go and internal/mandate/envelope.go. The gateway currently retries every method after a transport error. Allow automatic failover for reads and for a ledger transfer with an idempotency key. An ambiguous response from a principal or mandate creation must end that attempt because repeating creation can change the database twice. Preserve failover for keyed transfers and keep the exact key and body across attempts.

For a mandate-backed transfer, validate that every debit belongs to its authorized payer before consuming the mandate budget. SpendOf currently derives a single payer from the first debit. Preserve general multi-line transfers and existing replay responses. Add focused regressions for an ambiguous creation and the mandate debit rule. Verify rejected writes leave spend and balances unchanged.

### 2. Expose recent transfers and their journal entries

Read internal/httpapi/server.go, the read methods near the end of internal/ledger/ledger.go, migrations/001_init.sql and cmd/seed/main.go. Keep the existing GET /v1/transfers/{id} status fields and POST /transfers contract for scripts and clients.

| New read | Contract |
| --- | --- |
| GET /v1/transfers?limit=20 | Return an object with an items array of transfer_id, status and created_at. Default to 20 rows, accept 1–50, order by created_at descending then ID descending. Return HTTP 400 for invalid limits. |
| GET /v1/transfers/{id}/lines?limit=20&after_id=… | Return items in journal ID order plus next_after_id when another page exists. Each item contains id, account_id and amount_paise as decimal strings so JavaScript preserves BIGINT precision. Use a bounded page even for the opening transfer with 10,001 lines. |

Use parameterized SQL. Return 400 for invalid IDs or cursors, 404 for a missing transfer and 500 for database failures. Check that repeated reads do not mutate balances. For the seed opening transfer, zero outbox rows is expected. Label it as having no associated event. Exercise a normal transfer, an empty list and pagination with the isolated test database.

### 3. Build the transfer walkthrough

Move the inline page into embedded web assets under internal/httpapi. Keep the current dashboard totals and account lookup. Route the dashboard at the exact root and serve assets explicitly so an unknown API path returns 404. Use one workspace with a transfer form, recent activity and a selected transfer detail panel.

- Default the form to accounts 1 and 2 and ₹10.00. Parse rupees as decimal text into whole paise and reject excess decimal places, zero, equal accounts and values outside the browser's exact supported range before sending JSON. Validate on the server too where required by the API contract.
- When the user submits, persist a fresh key and frozen request body in session storage before sending. Disable double submission while pending. If the outcome is uncertain, offer retry with the saved key and body. An explicit new transfer gets a new key. Keep the last transfer ID across refreshes.
- Display the debit, credit, journal sum and transfer ID from the API. Replay should return the same ID. Enable a clearly labeled conflict demonstration only after a confirmed commit. Reuse its key with a changed amount and show the returned 422.
- Show commit, publication and consumption from the per-transfer status fields. Poll only the selected transfer, stop on completion, cancel when selection changes, and offer refresh after a bounded timeout. An unavailable status read leaves the known commit visible. Use independent stage indicators because the consumer can persist the event before the relay records its acknowledgement.
- Include keyboard-accessible form labels, visible focus, status text and mobile layout. Handle an empty ledger, insufficient funds, invalid input, a slow consumer and a disconnected gateway. Render user-entered text as text. Refresh expensive global summaries on demand or after writes.

### 4. Finish the mandate demo

Use scripts/smoke.py and the handlers in internal/httpapi/server.go as the contract. Keep this in a secondary Mandates view. Allow creating a demo principal, previewing a supported spending instruction, issuing the mandate, and selecting it for a transfer. Display payer, payees, per-payment limit, remaining budget, expiry and revocation state.

Use the smoke example of ₹50 per payment and ₹80 total. One ₹50 payment succeeds, replay leaves spend at ₹50, and a fresh second ₹50 payment is denied. Refresh balances and budget from the API. For step-up, show the transfer being approved, obtain confirmation through the existing endpoint, and submit that exact transfer with the confirmation ID. Expose revocation as a deliberate user action. Identify the approval as a local demo action.

### 5. Verify and package

Use the isolated test profile for fixtures. Preserve the existing demo volumes. The rebuilt seed skips populated databases. Run the checks sequentially, with other writers idle while measuring transfers.

```powershell
docker compose --profile test run --rm integration-test
docker compose up --build -d
docker compose --profile tools run --build --rm seed
python scripts/e2e.py
python scripts/smoke.py
docker compose --profile tools run --build --rm reconcile
```

Open the browser and perform the two walkthroughs above. Check a desktop and narrow viewport, refresh after a commit and verify the same transfer opens. On the isolated demo, pause the consumer, submit one transfer, observe pending consumption, resume it in a finally/cleanup step and verify the same event arrives. Record which checks passed and any unavailable checks. Capture one screenshot of the completed transfer with both journal lines and delivery evidence visible. Add it and a two-minute demo walkthrough to README.md. Update PROJECT_GUIDE.md with new endpoints and decisions.

Retain historical benchmark results with their workload and date. If reporting fresh performance, run bench.py separately. scripts/chaos.py currently kills a replica **before** starting load and restores it afterward. Describe this as a run with one replica already down. A claim about a crash during active requests requires a separate run that records the kill while requests are in flight.

## Prompt for Luna

> Implement LUNA_HANDOFF.md in order. Start with milestone 1 and continue through milestone 5. Read only the files relevant to the current milestone. Preserve existing API clients and local volumes. Keep a short checkpoint here after each milestone with changed files, verification results and the next unfinished item. Finish by showing the working browser demo and its measured evidence.

## Checkpoint

### Milestone 1 complete

Changed `cmd/gateway/main.go`, added `cmd/gateway/main_test.go`, and changed `internal/ledger/ledger.go` and `internal/ledger/ledger_test.go`. Gateway failover is allowed for GET, HEAD and OPTIONS, and POST `/transfers` only when `Idempotency-Key` is present. Creation calls no longer get replayed after an uncertain transport failure. Mandate-backed transfers now reject any debit line outside the first authorized payer account before mandate spend is applied.

Verification: `go test ./...` passes with Go 1.27.4. The PostgreSQL integration test skipped because `TEST_DATABASE_URL` is unset. Docker Desktop is unavailable in this session, so Compose based checks remain pending.

### Milestone 2 complete

Added `GET /v1/transfers?limit=20` and `GET /v1/transfers/{id}/lines?limit=20&after_id=…`. Transfers are sorted newest first with deterministic UUID tie breaking. Journal lines are cursor paginated and all BIGINT values in that response are decimal strings. Missing transfers return 404, malformed IDs/limits/cursors return 400, and database errors return 500. Added query-limit unit coverage.

Verification: `go test ./...` passes. PostgreSQL pagination and read-only behavior still need an integration run once Docker Desktop is reachable.

### Milestone 3 complete

Replaced the inline page with embedded `internal/httpapi/web/index.html`, `app.css` and `app.js`. The workspace includes exact paise parsing, a session-stored frozen request/key for safe retries, recent transfers, paginated journal detail, conflict demonstration after a successful write, and selected-transfer delivery polling with a manual status refresh. It preserves the existing summary and account lookup. Dashboard assets are served only under `/assets/`; the root is exact and unknown paths return 404. Read-side failures no longer make a confirmed transfer look uncertain.

Verification: `node --check internal/httpapi/web/app.js` and `go test ./...` pass. Added route coverage for the embedded page/assets and 404 behavior. Live database/API and browser verification remain for milestone 5 because Docker Desktop is unavailable.

Next: Milestone 4, interactive mandate walkthrough.

### Milestone 4 complete

Added a secondary Mandates view backed by the existing API: create principal, preview the deterministic spending instruction, issue a signed mandate, list payer/payees/per-payment and remaining limits/expiry/status, select for a transfer, and deliberately revoke. The sample ₹50-per-payment/₹80-total workflow supports replay with the same key, a fresh over-budget denial, and a step-up path that records a local approval for the exact request before resubmitting it. Transfer success refreshes mandate spend from the API.

Verification: `node --check internal/httpapi/web/app.js`, `go test ./...`, and an HTML duplicate-ID check pass. Live API behavior and the two browser walkthroughs remain in milestone 5. `git diff --check` was unavailable because this workspace copy has no `.git` directory.

### Milestone 5 complete

Rebuilt and started the Compose stack. The isolated integration-test profile, `go test ./...`, JavaScript syntax check, `scripts/e2e.py`, `scripts/smoke.py`, and reconciliation all pass. The e2e transfer replay returned the same ID, a changed body returned HTTP 422, the journal summed to zero, and reconciliation reported zero drift, zero conservation errors, and zero unbalanced transfers. The seed detected 10,001 existing accounts and skipped; existing demo volumes and history were preserved.

Browser verification passed for the direct transfer/replay/conflict/refresh flow, the ₹50 payment with ₹80 mandate cap/replay/over-cap denial, and the local step-up approval path. Pausing the consumer showed pending consumption; after the `finally`-guarded unpause, the same event was consumed with a balanced journal. The 375px viewport had no horizontal overflow. The browser is left on the completed transfer detail. README contains the two-minute walkthrough and the cropped completed-transfer screenshot at `docs/screenshots/ledgerpay-transfer.png`.

Changed in this milestone: `internal/httpapi/web/app.js` restores the last committed transfer after refresh; `internal/httpapi/web/app.css` fixes tablet/mobile layout; `README.md` and `PROJECT_GUIDE.md` document the browser flows, endpoints, accurate chaos behavior, and screenshot.

Next: none.
