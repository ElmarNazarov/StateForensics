import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest

from stateforensics import APIError, Client


class Fake(BaseHTTPRequestHandler):
    calls = []

    def log_message(self, *a):
        pass

    def _send(self, code, body, ctype="application/json"):
        b = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self):
        Fake.calls.append(("GET", self.path, self.headers.get("Authorization")))
        if self.path.startswith("/v1/jobs/job_1"):
            return self._send(200, {"id": "job_1", "state": "SUCCEEDED", "result": {"reconciliation_id": "rec_1"}})
        if self.path == "/v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH":
            return self._send(200, {"items": [{"id": "f1"}], "next": "c2"})
        if self.path == "/v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH&cursor=c2":
            return self._send(200, {"items": [{"id": "f2"}]})
        self._send(404, {"type": "x", "title": "Not Found", "status": 404, "code": "NOT_FOUND", "detail": "not found", "request_id": "req_1"},
                   "application/problem+json")

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n) or b"{}")
        Fake.calls.append(("POST", self.path, self.headers.get("Idempotency-Key"), body))
        if self.path.endswith("/reconciliations"):
            return self._send(202, {"id": "job_1", "state": "QUEUED"})
        if self.path.endswith("/bundles/detokenize"):
            return self._send(200, {"identifiers": {t: "clear" for t in body["tokens"] if t.startswith("idt_")},
                                    "unresolved": [t for t in body["tokens"] if not t.startswith("idt_")]})
        if self.path.endswith("/approvals"):
            return self._send(403, {"code": "POLICY_DENIED", "detail": "author cannot approve", "status": 403, "request_id": "req_2"}, "application/problem+json")
        self._send(404, {"code": "NOT_FOUND", "detail": "nope"})


@pytest.fixture()
def client():
    srv = HTTPServer(("127.0.0.1", 0), Fake)
    t = threading.Thread(target=srv.serve_forever, daemon=True)
    t.start()
    yield Client(f"http://127.0.0.1:{srv.server_port}", "sf_test")
    srv.shutdown()


def test_reconcile_wait_and_paginate(client):
    job = client.reconcile("p/1", "rs_1", idempotency_key="k1")
    assert job.state == "QUEUED"
    assert client.wait(job, timeout=5).result["reconciliation_id"] == "rec_1"
    assert [f["id"] for f in client.findings("p/1", category="CONFIRMED_MISMATCH")] == ["f1", "f2"]
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[2] == "k1" and post[3] == {"ruleset_id": "rs_1", "cutoff": ""}
    assert all(c[2] == "Bearer sf_test" for c in Fake.calls if c[0] == "GET")


def test_problem_json_becomes_api_error(client):
    with pytest.raises(APIError) as e:
        client.approve_plan("p", "plan_1")
    assert e.value.code == "POLICY_DENIED" and e.value.status == 403 and e.value.request_id == "req_2"
    with pytest.raises(APIError) as e:
        client.finding("p", "missing")
    assert e.value.code == "NOT_FOUND"


def test_no_live_execution_surface():
    assert not [m for m in dir(Client) if "execute" in m or "apply" in m]


def test_finding_export_approval_and_detokenize(client):
    with pytest.raises(APIError):
        client.approve_finding_export("p", "f1", comment="ok")
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[1] == "/v1/projects/p/findings/f1/approvals"
    assert post[3] == {"decision": "approve", "scope": "export", "comment": "ok"}
    r = client.detokenize("p", ["idt_abc", "x"])
    assert r["identifiers"] == {"idt_abc": "clear"} and r["unresolved"] == ["x"]
