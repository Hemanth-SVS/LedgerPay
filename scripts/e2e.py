#!/usr/bin/env python3
"""Exercise one transfer from HTTP acceptance through Kafka and the consumer inbox."""

from __future__ import annotations

import argparse
import json
import time
import urllib.error
import urllib.request
import uuid


def request_json(url: str, *, method: str = "GET", body: dict | None = None,
                 headers: dict[str, str] | None = None) -> tuple[int, dict]:
    data = None if body is None else json.dumps(body, separators=(",", ":")).encode()
    request_headers = {"Content-Type": "application/json"}
    request_headers.update(headers or {})
    request = urllib.request.Request(url, data=data, headers=request_headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=10) as response:
            raw = response.read()
            return response.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as error:
        raw = error.read()
        try:
            payload = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            payload = {"raw": raw.decode(errors="replace")}
        return error.code, payload


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="http://127.0.0.1:8080")
    parser.add_argument("--source", type=int, default=1)
    parser.add_argument("--destination", type=int, default=2)
    parser.add_argument("--amount-paise", type=int, default=100)
    parser.add_argument("--wait-seconds", type=float, default=30)
    args = parser.parse_args()
    if args.amount_paise <= 0 or args.source == args.destination:
        parser.error("amount must be positive and source/destination must differ")

    base = args.base.rstrip("/")
    status, before = request_json(f"{base}/v1/summary")
    if status != 200:
        raise SystemExit(f"summary request failed: HTTP {status}: {before}")

    key = f"e2e:{uuid.uuid4()}"
    body = {"lines": [
        {"account_id": args.source, "amount": -args.amount_paise},
        {"account_id": args.destination, "amount": args.amount_paise},
    ]}
    status, accepted = request_json(
        f"{base}/transfers", method="POST", body=body,
        headers={"Idempotency-Key": key},
    )
    if status != 201:
        raise SystemExit(f"transfer failed: HTTP {status}: {accepted}")

    status, replay = request_json(
        f"{base}/transfers", method="POST", body=body,
        headers={"Idempotency-Key": key},
    )
    if status != 201 or replay.get("transfer_id") != accepted.get("transfer_id"):
        raise SystemExit(f"idempotent replay mismatch: HTTP {status}: {replay}")

    changed = {"lines": [
        {"account_id": args.source, "amount": -(args.amount_paise + 1)},
        {"account_id": args.destination, "amount": args.amount_paise + 1},
    ]}
    conflict_status, conflict = request_json(
        f"{base}/transfers", method="POST", body=changed,
        headers={"Idempotency-Key": key},
    )
    if conflict_status != 422:
        raise SystemExit(f"changed-body replay returned HTTP {conflict_status}: {conflict}")

    transfer_id = accepted["transfer_id"]
    deadline = time.monotonic() + args.wait_seconds
    delivery = {}
    while time.monotonic() < deadline:
        status, delivery = request_json(f"{base}/v1/transfers/{transfer_id}")
        if status == 200 and delivery.get("published_events") == 1 and delivery.get("consumed_events") == 1:
            break
        time.sleep(0.25)
    else:
        raise SystemExit(f"event did not reach the consumer inbox in time: {delivery}")

    status, after = request_json(f"{base}/v1/summary")
    if status != 200:
        raise SystemExit(f"final summary request failed: HTTP {status}: {after}")
    if int(after["transfers"]) - int(before["transfers"]) != 1:
        raise SystemExit(f"expected exactly one committed transfer: before={before} after={after}")
    if delivery.get("journal_sum_paise") != 0:
        raise SystemExit(f"transfer journal is not balanced: {delivery}")
    if after.get("drift_paise") != 0 or after.get("conservation_paise") != 0:
        raise SystemExit(f"ledger invariant failed: {after}")

    print(json.dumps({
        "result": "PASS",
        "transfer_id": transfer_id,
        "idempotent_replay": "same transfer id",
        "changed_body_replay": f"HTTP {conflict_status}",
        "outbox_published": delivery["published_events"],
        "consumer_inbox": delivery["consumed_events"],
        "journal_sum_paise": delivery["journal_sum_paise"],
        "balance_drift_paise": after["drift_paise"],
        "conservation_paise": after["conservation_paise"],
        "transfers_before": before["transfers"],
        "transfers_after": after["transfers"],
    }, indent=2))


if __name__ == "__main__":
    main()
