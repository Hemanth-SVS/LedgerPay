"""Minimal production Python SDK for AI agents interacting with LedgerPay."""

from __future__ import annotations

import json
import time
import urllib.error
import urllib.request
import uuid
from typing import Any, Optional


class LedgerPayError(RuntimeError):
    def __init__(self, status: int, message: str, body: Any = None) -> None:
        super().__init__(f"HTTP {status}: {message}")
        self.status = status
        self.body = body


class LedgerPayClient:
    """Thread-safe HTTP client with automatic Idempotency-Key generation,
    safe retry on transient gateway errors, and x402 metered payment support."""

    def __init__(
        self,
        base_url: str = "http://localhost:8080",
        api_key: Optional[str] = None,
        timeout: float = 10.0,
        max_retries: int = 3,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.timeout = timeout
        self.max_retries = max_retries

    def _request(
        self,
        method: str,
        path: str,
        payload: Optional[dict[str, Any]] = None,
        idempotency_key: Optional[str] = None,
        retryable: bool = False,
    ) -> tuple[int, Any]:
        url = f"{self.base_url}{path}"
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        headers = {"Accept": "application/json"}
        if data is not None:
            headers["Content-Type"] = "application/json"
        if self.api_key:
            headers["Authorization"] = f"Bearer {self.api_key}"
        if idempotency_key:
            headers["Idempotency-Key"] = idempotency_key

        attempts = self.max_retries if retryable else 1
        last_err: Optional[Exception] = None
        for attempt in range(attempts):
            req = urllib.request.Request(url, data=data, headers=headers, method=method)
            try:
                with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                    raw = resp.read().decode("utf-8")
                    return resp.status, json.loads(raw) if raw else {}
            except urllib.error.HTTPError as exc:
                raw = exc.read().decode("utf-8", errors="replace")
                try:
                    parsed = json.loads(raw) if raw else {}
                except json.JSONDecodeError:
                    parsed = {"error": raw}
                if exc.code in (502, 503, 504) and attempt + 1 < attempts:
                    last_err = exc
                    time.sleep(0.2 * (2**attempt))
                    continue
                if exc.code == 402:
                    return 402, parsed
                raise LedgerPayError(exc.code, parsed.get("error", raw), parsed) from exc
            except urllib.error.URLError as exc:
                last_err = exc
                if attempt + 1 < attempts:
                    time.sleep(0.2 * (2**attempt))
                    continue
                raise LedgerPayError(0, str(exc.reason)) from exc
        raise LedgerPayError(0, str(last_err))

    def transfer(
        self,
        from_account: int,
        to_account: int,
        amount_paise: int,
        mandate_id: Optional[str] = None,
        confirmation_id: Optional[str] = None,
        idempotency_key: Optional[str] = None,
    ) -> dict[str, Any]:
        key = idempotency_key or str(uuid.uuid4())
        body: dict[str, Any] = {
            "lines": [
                {"account_id": from_account, "amount": -amount_paise},
                {"account_id": to_account, "amount": amount_paise},
            ]
        }
        if mandate_id:
            body["mandate_id"] = mandate_id
        if confirmation_id:
            body["confirmation_id"] = confirmation_id
        _, resp = self._request("POST", "/transfers", body, idempotency_key=key, retryable=True)
        return resp

    def metered_search(self, query: str, payer_account_id: int, mandate_id: str) -> dict[str, Any]:
        """Performs an x402-style metered search using the provided spending mandate."""
        key = str(uuid.uuid4())
        status, data = self._request(
            "POST",
            "/v1/metered/search",
            {"query": query, "payer_account_id": payer_account_id, "mandate_id": mandate_id},
            idempotency_key=key,
            retryable=True,
        )
        if status == 402:
            raise LedgerPayError(402, "payment required", data)
        return data
