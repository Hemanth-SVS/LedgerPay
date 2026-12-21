#!/usr/bin/env python3
"""Concurrent LedgerPay benchmark with measured idempotency and ledger metrics."""

from __future__ import annotations

import argparse
import concurrent.futures
import json
import math
import random
import statistics
import sys
import time
import urllib.error
import urllib.request
import uuid

SEED = 42


def request_json(url: str, *, data: bytes | None = None, headers: dict[str, str] | None = None,
                method: str = "GET") -> tuple[int, dict, float]:
    req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
    started = time.perf_counter()
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            raw = resp.read()
            status = resp.status
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        status = exc.code
    except urllib.error.URLError as exc:
        raw = json.dumps({"error": str(exc.reason)}).encode()
        status = 0
    elapsed_ms = (time.perf_counter() - started) * 1000
    try:
        payload = json.loads(raw) if raw else {}
    except json.JSONDecodeError:
        payload = {"raw": raw.decode(errors="replace")}
    return status, payload, elapsed_ms


def get_summary(base: str) -> dict:
    status, payload, _ = request_json(f"{base}/v1/summary")
    if status != 200:
        raise RuntimeError(f"summary request failed: HTTP {status}: {payload}")
    return payload


def post_transfer(base: str, key: str, lines: list[dict]) -> tuple[int, dict, float]:
    body = json.dumps({"lines": lines}, separators=(",", ":")).encode()
    return request_json(
        f"{base}/transfers",
        data=body,
        headers={"Content-Type": "application/json", "Idempotency-Key": key},
        method="POST",
    )


def percentile(values: list[float], fraction: float) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    return ordered[max(0, math.ceil(fraction * len(ordered)) - 1)]


def run_transfer(base: str, item: dict) -> dict:
    status, payload, latency = post_transfer(base, item["key"], item["lines"])
    result = {
        "status": status,
        "payload": payload,
        "latencies": [latency],
        "retry_status": None,
        "retry_payload": None,
    }
    if item["retry"]:
        retry_status, retry_payload, retry_latency = post_transfer(
            base, item["key"], item["lines"]
        )
        result["latencies"].append(retry_latency)
        result["retry_status"] = retry_status
        result["retry_payload"] = retry_payload
    return result


def main() -> None:
    parser = argparse.ArgumentParser()
    parser.add_argument("--base", default="http://127.0.0.1:8080")
    parser.add_argument("--n", type=int, default=200, help="unique transfer requests")
    parser.add_argument("--dup-rate", type=float, default=0.2,
                        help="fraction of requests replayed with the same idempotency key")
    parser.add_argument("--workers", type=int, default=32)
    args = parser.parse_args()
    if args.n <= 0 or args.workers <= 0 or not 0 <= args.dup_rate <= 1:
        parser.error("--n and --workers must be positive; --dup-rate must be between 0 and 1")

    rng = random.Random(SEED)
    run_id = uuid.uuid4()
    items = []
    for index in range(args.n):
        src, dst = rng.sample(range(1, 101), 2)
        amount = rng.randint(1, 1000)
        items.append({
            "key": f"bench:{run_id}:{index}",
            "lines": [
                {"account_id": src, "amount": -amount},
                {"account_id": dst, "amount": amount},
            ],
        })
    retry_count = round(args.n * args.dup_rate)
    retry_indexes = set(rng.sample(range(args.n), k=retry_count))
    for index, item in enumerate(items):
        item["retry"] = index in retry_indexes

    before = get_summary(args.base)
    started = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.workers) as pool:
        results = list(pool.map(lambda item: run_transfer(args.base, item), items))
    elapsed = time.perf_counter() - started
    after = get_summary(args.base)

    latencies = [latency for result in results for latency in result["latencies"]]
    transfer_ids = {
        result["payload"].get("transfer_id")
        for result in results
        if result["status"] == 201 and result["payload"].get("transfer_id")
    }
    committed = len(transfer_ids)
    failed_first_attempts = sum(result["status"] != 201 for result in results)
    retries = [result for result in results if result["retry_status"] is not None]
    duplicate_transfer_ids = 0
    replay_mismatches = 0
    for result in retries:
        original_id = result["payload"].get("transfer_id")
        retry_id = result["retry_payload"].get("transfer_id")
        if result["status"] == 201 and result["retry_status"] == 201:
            if original_id and retry_id and original_id != retry_id:
                duplicate_transfer_ids += 1
        if result["status"] == 201 and (
            result["retry_status"] != 201 or not original_id or retry_id != original_id
        ):
            replay_mismatches += 1
    transfer_delta = int(after["transfers"]) - int(before["transfers"])
    invalid_success_responses = sum(
        result["status"] == 201 and not result["payload"].get("transfer_id")
        for result in results
    )
    integrity_pass = (
        committed == args.n
        and failed_first_attempts == 0
        and invalid_success_responses == 0
        and duplicate_transfer_ids == 0
        and replay_mismatches == 0
        and transfer_delta == args.n
        and int(after["drift_paise"]) == 0
        and int(after["conservation_paise"]) == 0
    )

    metrics = {
        "throughput_tps": committed / elapsed if elapsed else 0,
        "latency_p50_ms": percentile(latencies, 0.50),
        "latency_p99_ms": percentile(latencies, 0.99),
        "mean_latency_ms": statistics.mean(latencies) if latencies else 0,
        "requested_transfers": args.n,
        "committed_transfers": committed,
        "http_requests": args.n + len(retries),
        "invalid_success_responses": invalid_success_responses,
        "failed_first_attempts": failed_first_attempts,
        "retries_sent": len(retries),
        "retry_rate_pct": len(retries) * 100 / args.n,
        "duplicate_transfer_ids": duplicate_transfer_ids,
        "replay_mismatches": replay_mismatches,
        "database_transfer_delta": transfer_delta,
        "balance_drift_paise": int(after["drift_paise"]),
        "conservation_paise": int(after["conservation_paise"]),
        "integrity_pass": integrity_pass,
        "elapsed_s": elapsed,
    }
    for name, value in metrics.items():
        if isinstance(value, float):
            print(f"{name:<28}{value:.2f}")
        else:
            print(f"{name:<28}{value}")
    if not integrity_pass:
        sys.exit(2)


if __name__ == "__main__":
    main()
