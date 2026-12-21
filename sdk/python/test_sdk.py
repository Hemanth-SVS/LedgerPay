"""Unit tests for LedgerPay Python Agent SDK."""

import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from ledgerpay import LedgerPayClient, LedgerPayError


class _MockHandler(BaseHTTPRequestHandler):
    attempts = 0
    last_auth = None
    last_idem = None

    def log_message(self, format, *args):  # noqa: A002
        return

    def do_POST(self):  # noqa: N802
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode("utf-8"))
        _MockHandler.last_auth = self.headers.get("Authorization")
        _MockHandler.last_idem = self.headers.get("Idempotency-Key")

        if self.path == "/transfers":
            _MockHandler.attempts += 1
            if _MockHandler.attempts == 1:
                self.send_response(503)
                self.end_headers()
                self.wfile.write(b'{"error":"temporary outage"}')
                return
            self.send_response(201)
            self.end_headers()
            self.wfile.write(json.dumps({"transfer_id": "tx-123", "status": "committed"}).encode("utf-8"))
            return

        if self.path == "/v1/metered/search":
            if body.get("mandate_id") == "unpaid":
                self.send_response(402)
                self.end_headers()
                self.wfile.write(b'{"x402Version":1,"error":"payment required"}')
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps({"results": ["ok"], "settlement": {"status": "committed"}}).encode("utf-8"))
            return

        self.send_response(404)
        self.end_headers()


class LedgerPayClientTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = HTTPServer(("127.0.0.1", 0), _MockHandler)
        cls.port = cls.srv.server_address[1]
        cls.thread = threading.Thread(target=cls.srv.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def test_transfer_retries_with_same_idempotency_key_and_auth(self):
        _MockHandler.attempts = 0
        client = LedgerPayClient(base_url=f"http://127.0.0.1:{self.port}", api_key="agent-secret")
        res = client.transfer(from_account=1, to_account=2, amount_paise=1000)
        self.assertEqual(res["transfer_id"], "tx-123")
        self.assertEqual(_MockHandler.attempts, 2)
        self.assertEqual(_MockHandler.last_auth, "Bearer agent-secret")
        self.assertTrue(_MockHandler.last_idem)

    def test_metered_search_handles_402_and_success(self):
        client = LedgerPayClient(base_url=f"http://127.0.0.1:{self.port}", api_key="agent-secret")
        with self.assertRaises(LedgerPayError) as ctx:
            client.metered_search("q", payer_account_id=1, mandate_id="unpaid")
        self.assertEqual(ctx.exception.status, 402)

        ok = client.metered_search("q", payer_account_id=1, mandate_id="m-1")
        self.assertEqual(ok["results"], ["ok"])


if __name__ == "__main__":
    unittest.main()
