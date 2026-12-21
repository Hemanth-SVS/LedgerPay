"""Prove envelope checks commit with the journal. Run after seed."""
import json
import urllib.error
import urllib.request
import uuid

BASE = "http://127.0.0.1:8080"


def call(method, path, body=None, headers=None):
    data = None if body is None else json.dumps(body).encode()
    h = {"Content-Type": "application/json"}
    if headers:
        h.update(headers)
    req = urllib.request.Request(BASE + path, data=data, headers=h, method=method)
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            raw = resp.read()
            return resp.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as e:
        raw = e.read()
        try:
            payload = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            payload = {"raw": raw.decode()}
        return e.code, payload


def main():
    st, body = call("GET", "/healthz")
    assert st == 200, (st, body)

    st, principal = call("POST", "/v1/principals", {"kind": "agent", "name": "shopper"})
    assert st == 201, (st, principal)

    st, mandate = call("POST", "/v1/mandates/compile", {
        "text": "payer 1, 50 rupees per payment, total 80, payee 42, for 7 days",
        "principal_id": principal["id"],
        "kind": "intent",
        "materialize": True,
    })
    assert st == 201, (st, mandate)
    mid = mandate["id"]

    pay = {
        "lines": [
            {"account_id": 1, "amount": -5000},
            {"account_id": 42, "amount": 5000},
        ],
        "mandate_id": mid,
    }
    key = str(uuid.uuid4())
    st, first = call("POST", "/transfers", pay, {"Idempotency-Key": key})
    assert st == 201, (st, first)
    st, replay = call("POST", "/transfers", pay, {"Idempotency-Key": key})
    assert st == 201 and replay["transfer_id"] == first["transfer_id"], (st, replay)

    st, over = call("POST", "/transfers", pay, {"Idempotency-Key": str(uuid.uuid4())})
    assert st == 403, (st, over)

    wrong = {
        "lines": [
            {"account_id": 1, "amount": -100},
            {"account_id": 7, "amount": 100},
        ],
        "mandate_id": mid,
    }
    st, denied = call("POST", "/transfers", wrong, {"Idempotency-Key": str(uuid.uuid4())})
    assert st == 403, (st, denied)

    st, got = call("GET", f"/v1/mandates/{mid}")
    assert got["spent_paise"] == 5000, got

    req = urllib.request.Request(BASE + "/v1/metered/search", method="GET")
    try:
        urllib.request.urlopen(req, timeout=10)
        raise SystemExit("expected 402")
    except urllib.error.HTTPError as e:
        assert e.code == 402, e.code

    st, stepped = call("POST", "/v1/mandates", {
        "principal_id": principal["id"],
        "payer_account_id": 2,
        "per_tx_limit_paise": 10000,
        "cumulative_limit_paise": 10000,
        "allowed_payees": [42],
        "confirm_above_paise": 1000,
        "intent_text": "step-up lab",
        "valid_hours": 24,
    })
    assert st == 201, (st, stepped)
    big = {
        "lines": [
            {"account_id": 2, "amount": -2000},
            {"account_id": 42, "amount": 2000},
        ],
        "mandate_id": stepped["id"],
    }
    st, blocked = call("POST", "/transfers", big, {"Idempotency-Key": str(uuid.uuid4())})
    assert st == 403, (st, blocked)
    st, conf = call("POST", f"/v1/mandates/{stepped['id']}/confirm", big)
    assert st == 201, (st, conf)
    big["confirmation_id"] = conf["confirmation_id"]
    st, allowed = call("POST", "/transfers", big, {"Idempotency-Key": str(uuid.uuid4())})
    assert st == 201, (st, allowed)

    print("ok cap replay payee 402 step-up")


if __name__ == "__main__":
    main()
