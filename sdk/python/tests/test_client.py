import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import Any, ClassVar

import pytest

from stateforensics import APIError, Client


class Fake(BaseHTTPRequestHandler):
    calls: ClassVar[list[Any]] = []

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
        if self.path == "/v1/tokens?subject=%2A":
            return self._send(
                200,
                {"items": [{"id": "tok_1", "subject": "alice"}, {"id": "tok_2", "subject": "bob", "kind": "session"}]},
            )
        if self.path == "/v1/tokens":
            return self._send(200, {"items": [{"id": "tok_1", "subject": "alice"}]})
        if self.path == "/v1/projects/p/findings/f1/experiments":
            return self._send(
                200, {"items": [{"id": "exp_1", "status": "COMPLETED", "reproduced": True, "fault": "handler_failure"}]}
            )
        if self.path == "/v1/projects/p/recovery-plans/plan_1/manifest":
            return self._send(200, {"schema": "stateforensics.validated-plan.v1", "plan_id": "plan_1"})
        if self.path.startswith("/v1/jobs/job_1"):
            return self._send(200, {"id": "job_1", "state": "SUCCEEDED", "result": {"reconciliation_id": "rec_1"}})
        if self.path == "/v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH":
            return self._send(200, {"items": [{"id": "f1"}], "next": "c2"})
        if self.path == "/v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH&cursor=c2":
            return self._send(200, {"items": [{"id": "f2"}]})
        if self.path == "/v1/projects/p/sources?limit=1":
            return self._send(200, {"items": [{"id": "src_1"}], "next": "c1_a+b/"})
        if self.path == "/v1/projects/p/sources?limit=1&cursor=c1_a%2Bb%2F":
            return self._send(200, {"items": [{"id": "src_2"}]})
        if self.path == "/v1/projects/p/entities/order_line%3A10482%2F1/views?reconciliation=rec_1":
            return self._send(
                200, {"logical_id": "order_line:10482/1", "reconciliation_id": "rec_1", "views": [{"source": "erp"}]}
            )
        if self.path == "/v1/projects/p/mappings?ruleset=erp%20rules&limit=1":
            return self._send(200, {"items": [{"id": "rs_1", "component": "mappings"}], "next": "c1_m"})
        if self.path == "/v1/projects/p/mappings?ruleset=erp%20rules&limit=1&cursor=c1_m":
            return self._send(200, {"items": [{"id": "rs_2", "component": "mappings"}]})
        if self.path == "/v1/projects/p/invariants":
            return self._send(200, {"items": [{"id": "rs_1", "component": "invariants"}], "next": "c1_i"})
        if self.path == "/v1/projects/p/invariants?cursor=c1_i":
            return self._send(200, {"items": [{"id": "rs_2", "component": "invariants"}]})
        if self.path == "/v1/projects/p/authorities/rs_1":
            return self._send(200, {"id": "rs_1", "component": "authorities", "spec": {}})
        if self.path == "/v1/projects":
            return self._send(200, {"items": [{"id": "prj_1"}], "next": "c1_x"})
        if self.path == "/v1/projects?cursor=c1_x":
            return self._send(200, {"items": [{"id": "prj_2"}]})
        self._send(
            404,
            {
                "type": "x",
                "title": "Not Found",
                "status": 404,
                "code": "NOT_FOUND",
                "detail": "not found",
                "request_id": "req_1",
            },
            "application/problem+json",
        )

    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = json.loads(self.rfile.read(n) or b"{}")
        Fake.calls.append(("POST", self.path, self.headers.get("Idempotency-Key"), body))
        if self.path == "/v1/projects/p/findings/f1/experiments/approvals":
            return self._send(
                201,
                {
                    "id": "apr_1",
                    "subject_kind": "experiment",
                    "scope": "lab_experiment",
                    "decision": body.get("decision"),
                },
            )
        if self.path == "/v1/projects/p/findings/f1/experiments":
            return self._send(202, {"id": "job_9", "state": "QUEUED", "kind": "experiment"})
        if self.path == "/v1/projects/p/reconciliations/rec_f/resume":
            return self._send(202, {"id": "job_r", "state": "QUEUED", "kind": "reconcile"})
        if self.path == "/v1/projects/p/reconciliations/rec_1/review":
            return self._send(403, {"code": "POLICY_DENIED", "detail": "reviewer must differ", "status": 403})
        if self.path == "/v1/projects/p/reconciliations/rec_2/review":
            return self._send(
                200, {"id": "rec_2", "review": body.get("decision") + "ed", "review_comment": body.get("comment")}
            )
        if self.path in ("/v1/projects/p/mappings", "/v1/projects/p/invariants"):
            if body.get("ruleset") != "erp":
                return self._send(404, {"code": "NOT_FOUND", "detail": "no rule set", "status": 404})
            return self._send(201, {"id": "rs_3", "component": self.path.rsplit("/", 1)[1], "status": "draft"})
        if self.path == "/v1/projects/p/mappings/rs_3/approve":
            return self._send(200, {"id": "rs_3", "status": "approved"})
        if self.path == "/v1/projects/p/recovery-plans/plan_1/cancel":
            return self._send(200, {"id": "plan_1", "state": "CANCELLED", "cancel_reason": body.get("reason", "")})
        if self.path.endswith("/reconciliations"):
            return self._send(202, {"id": "job_1", "state": "QUEUED"})
        if self.path == "/v1/tokens":
            return self._send(
                201,
                {
                    "token": "sf_new",
                    "id": "tok_3",
                    "expires_at": "2026-12-27T00:00:00Z",
                    "scopes": body.get("scopes"),
                    "sources": body.get("sources"),
                },
            )
        if self.path == "/v1/tokens/tok_1/revoke":
            return self._send(
                200,
                {
                    "id": "tok_1",
                    "subject": "s",
                    "revoked": True,
                    "revoked_at": "2026-12-20T00:00:00Z",
                    "revoked_by": "alice",
                },
            )
        if self.path.endswith("/bundles/detokenize"):
            return self._send(
                200,
                {
                    "identifiers": {t: "clear" for t in body["tokens"] if t.startswith("idt_")},
                    "unresolved": [t for t in body["tokens"] if not t.startswith("idt_")],
                },
            )
        if self.path.endswith("/approvals"):
            return self._send(
                403,
                {"code": "POLICY_DENIED", "detail": "author cannot approve", "status": 403, "request_id": "req_2"},
                "application/problem+json",
            )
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


def test_pages_carry_limit_and_opaque_cursor(client):
    p1 = client.sources_page("p", limit=1)
    assert [x["id"] for x in p1["items"]] == ["src_1"]
    p2 = client.sources_page("p", limit=1, cursor=p1["next"])
    assert [x["id"] for x in p2["items"]] == ["src_2"] and "next" not in p2
    assert [x["id"] for x in client.projects()] == ["prj_1", "prj_2"]
    assert client.revoke_token("tok_1")["revoked"] is True


def test_problem_json_becomes_api_error(client):
    with pytest.raises(APIError) as e:
        client.approve_plan("p", "plan_1")
    assert e.value.code == "POLICY_DENIED" and e.value.status == 403 and e.value.request_id == "req_2"
    with pytest.raises(APIError) as e:
        client.finding("p", "missing")
    assert e.value.code == "NOT_FOUND"


def test_experiments_and_manifest(client):
    apr = client.approve_experiment(
        "p", "f1", "downstream_processing_failure", fault="handler_failure", comment="lab only"
    )
    assert apr["scope"] == "lab_experiment"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[3] == {
        "hypothesis_kind": "downstream_processing_failure",
        "fault": "handler_failure",
        "decision": "approve",
        "comment": "lab only",
    }
    job = client.run_experiment(
        "p", "f1", "downstream_processing_failure", profile="compose-demo@1", idempotency_key="k9"
    )
    assert job.state == "QUEUED"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[2] == "k9" and post[3] == {
        "hypothesis_kind": "downstream_processing_failure",
        "profile": "compose-demo@1",
    }
    exps = client.experiments("p", "f1")
    assert exps[0]["reproduced"] is True and exps[0]["status"] == "COMPLETED"
    assert client.plan_manifest("p", "plan_1")["plan_id"] == "plan_1"
    assert client.approve_experiment("p", "f1", "h", reject=True)["decision"] == "reject"


def test_no_live_execution_surface():
    assert not [m for m in dir(Client) if "execute" in m or "apply" in m]


def test_tokens_list_issue_and_revoke(client):
    assert [t["id"] for t in client.tokens()] == ["tok_1"]
    assert [t["id"] for t in client.tokens(subject="*")] == ["tok_1", "tok_2"]
    issued = client.issue_token(scopes=["read", "ingest"], projects=["prj_1"], sources=["src_erp"], ttl_hours=24)
    assert issued["token"] == "sf_new" and issued["sources"] == ["src_erp"]
    post = [c for c in Fake.calls if c[0] == "POST" and c[1] == "/v1/tokens"][-1]
    assert post[3] == {
        "subject": "",
        "scopes": ["read", "ingest"],
        "projects": ["prj_1"],
        "sources": ["src_erp"],
        "ttl_hours": 24,
    }
    # SF-FR-01: an administrator's token for a project member carries a break-glass reason.
    client.issue_token(subject="alice", reason="support case SC-12: reproduce a view", ttl_hours=2)
    post = [c for c in Fake.calls if c[0] == "POST" and c[1] == "/v1/tokens"][-1]
    assert post[3]["subject"] == "alice" and post[3]["reason"] == "support case SC-12: reproduce a view"
    revoked = client.revoke_token("tok_1")
    assert revoked["revoked_at"] and revoked["revoked_by"] == "alice"
    with pytest.raises(APIError) as e:
        client.revoke_token("tok_other")
    assert e.value.code == "NOT_FOUND"


def test_finding_export_approval_and_detokenize(client):
    with pytest.raises(APIError):
        client.approve_finding_export("p", "f1", comment="ok")
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[1] == "/v1/projects/p/findings/f1/approvals"
    assert post[3] == {"decision": "approve", "scope": "export", "comment": "ok"}
    r = client.detokenize("p", ["idt_abc", "x"])
    assert r["identifiers"] == {"idt_abc": "clear"} and r["unresolved"] == ["x"]


def test_entity_views_escapes_the_logical_id(client):
    v = client.entity_views("p", "order_line:10482/1", reconciliation="rec_1")
    assert v["logical_id"] == "order_line:10482/1" and v["views"][0]["source"] == "erp"
    with pytest.raises(APIError) as e:
        client.entity_views("p", "order_line:missing")
    assert e.value.code == "NOT_FOUND"
    assert ("GET", "/v1/projects/p/entities/order_line%3Amissing/views", "Bearer sf_test") in Fake.calls


def test_resume_and_review_reconciliation(client):
    job = client.resume_reconciliation("p", "rec_f", idempotency_key="k-resume")
    assert job.id == "job_r" and job.state == "QUEUED"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[1] == "/v1/projects/p/reconciliations/rec_f/resume" and post[2] == "k-resume"
    with pytest.raises(APIError) as e:
        client.resume_reconciliation("p", "rec_missing")
    assert e.value.code == "NOT_FOUND"
    with pytest.raises(APIError) as e:
        client.review_reconciliation("p", "rec_1", "accept")
    assert e.value.code == "POLICY_DENIED"
    r = client.review_reconciliation("p", "rec_2", "reject", comment="totals differ")
    assert r["review"] == "rejected"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[3] == {"decision": "reject", "comment": "totals differ"}
    with pytest.raises(ValueError):
        client.review_reconciliation("p", "rec_2", "approve")


def test_rule_components_list_show_propose_approve(client):
    p1 = client.rule_components_page("p", "mappings", ruleset="erp rules", limit=1)
    assert [x["id"] for x in p1["items"]] == ["rs_1"] and p1["next"] == "c1_m"
    p2 = client.rule_components_page("p", "mappings", ruleset="erp rules", limit=1, cursor=p1["next"])
    assert [x["id"] for x in p2["items"]] == ["rs_2"] and "next" not in p2
    assert [x["id"] for x in client.invariants("p")] == ["rs_1", "rs_2"]
    assert client.rule_component("p", "authorities", "rs_1")["component"] == "authorities"
    draft = client.propose_rule_component("p", "invariants", "erp", [{"id": "qty"}], base_version=2)
    assert draft["status"] == "draft" and draft["component"] == "invariants"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[3] == {"ruleset": "erp", "spec": [{"id": "qty"}], "base_version": 2}
    with pytest.raises(APIError) as e:
        client.propose_rule_component("p", "mappings", "nope", {})
    assert e.value.code == "NOT_FOUND"
    assert client.approve_rule_component("p", "mappings", "rs_3")["status"] == "approved"
    with pytest.raises(ValueError):
        client.rule_components_page("p", "rulesets")


def test_cancel_plan(client):
    plan = client.cancel_plan("p", "plan_1", reason="superseded")
    assert plan["state"] == "CANCELLED" and plan["cancel_reason"] == "superseded"
    post = [c for c in Fake.calls if c[0] == "POST"][-1]
    assert post[3] == {"reason": "superseded"}
    with pytest.raises(APIError) as e:
        client.cancel_plan("p", "plan_missing")
    assert e.value.code == "NOT_FOUND"
