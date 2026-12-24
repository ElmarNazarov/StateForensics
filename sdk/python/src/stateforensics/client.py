from __future__ import annotations

import json
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Iterator
from dataclasses import dataclass, field
from typing import Any

TERMINAL = {"SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"}
RULE_COMPONENTS = ("mappings", "authorities", "invariants")


class APIError(Exception):
    """A problem+json error with the stable StateForensics error code."""

    def __init__(self, status: int, code: str, detail: str, request_id: str = "", fields: dict[str, str] | None = None):
        super().__init__(f"{code}: {detail}")
        self.status, self.code, self.detail, self.request_id, self.fields = (
            status,
            code,
            detail,
            request_id,
            fields or {},
        )


@dataclass
class Job:
    id: str
    state: str
    kind: str = ""
    result: dict[str, Any] = field(default_factory=dict)
    error: str = ""
    error_code: str = ""

    @classmethod
    def from_json(cls, d: dict[str, Any]) -> Job:
        return cls(
            id=d["id"],
            state=d.get("state", ""),
            kind=d.get("kind", ""),
            result=d.get("result") or {},
            error=d.get("error", ""),
            error_code=d.get("error_code", ""),
        )

    @property
    def done(self) -> bool:
        return self.state in TERMINAL


def _q(s: str) -> str:
    return urllib.parse.quote(s, safe="")


class Client:
    def __init__(
        self, base_url: str, token: str, timeout: float = 60.0, opener: urllib.request.OpenerDirector | None = None
    ):
        self.base = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout
        self._open = (opener or urllib.request.build_opener()).open

    # -- transport ---------------------------------------------------------------
    def request(
        self, method: str, path: str, body: Any = None, headers: dict[str, str] | None = None, raw: bool = False
    ) -> Any:
        data = None
        h = {"Authorization": f"Bearer {self.token}", "Accept": "application/json"}
        if isinstance(body, (bytes, bytearray)):
            data, h["Content-Type"] = bytes(body), "application/octet-stream"
        elif body is not None:
            data, h["Content-Type"] = json.dumps(body).encode(), "application/json"
        h.update(headers or {})
        # base_url is chosen by the caller of the SDK; paths are built from quoted segments.
        req = urllib.request.Request(self.base + path, data=data, method=method, headers=h)  # noqa: S310
        try:
            with self._open(req, timeout=self.timeout) as resp:
                payload = resp.read()
        except urllib.error.HTTPError as e:
            try:
                p = json.loads(e.read() or b"{}")
            except ValueError:
                p = {}
            raise APIError(
                e.code,
                p.get("code", "INTERNAL_ERROR"),
                p.get("detail", str(e)),
                p.get("request_id", ""),
                p.get("fields"),
            ) from None
        if raw:
            return payload
        return json.loads(payload) if payload else None

    def _p(self, project: str, *parts: str) -> str:
        return "/v1/projects/" + _q(project) + "".join("/" + _q(p) if not p.startswith("?") else p for p in parts)

    def page(self, path: str, limit: int = 0, cursor: str = "") -> dict[str, Any]:
        """One page of a list resource: {"items": [...], "next": "<opaque cursor>"} ("next" absent on the last page)."""
        q = urllib.parse.urlencode({k: v for k, v in {"limit": limit or "", "cursor": cursor}.items() if v})
        if not q:
            return self.request("GET", path)
        return self.request("GET", path + ("&" if "?" in path else "?") + q)

    def paginate(self, path: str, page_key: str = "cursor", limit: int = 0) -> Iterator[dict[str, Any]]:
        """Every item of a list resource, following the opaque cursors."""
        nxt = ""
        while True:
            if page_key == "cursor":
                page = self.page(path, limit=limit, cursor=nxt)
            else:
                sep = "&" if "?" in path else "?"
                page = self.request("GET", path + (f"{sep}{page_key}={_q(nxt)}" if nxt else ""))
            yield from page.get("items", [])
            prev, nxt = nxt, page.get("next") or ""
            if not nxt or nxt == prev:
                return

    # -- jobs ----------------------------------------------------------------------
    def job(self, job_id: str) -> Job:
        return Job.from_json(self.request("GET", "/v1/jobs/" + _q(job_id)))

    def wait(self, job: Job | str, timeout: float = 600, poll: float = 0.5) -> Job:
        jid = job.id if isinstance(job, Job) else job
        deadline = time.monotonic() + timeout
        while True:
            j = self.job(jid)
            if j.done:
                return j
            if time.monotonic() > deadline:
                raise TimeoutError(f"job {jid} still {j.state}")
            time.sleep(poll)

    def cancel(self, job_id: str) -> Job:
        return Job.from_json(self.request("POST", f"/v1/jobs/{_q(job_id)}/cancel"))

    # -- tokens ------------------------------------------------------------------------
    def issue_token(
        self,
        subject: str = "",
        scopes: list[str] | None = None,
        projects: list[str] | None = None,
        sources: list[str] | None = None,
        ttl_hours: int = 0,
        reason: str = "",
    ) -> dict[str, Any]:
        """Issue an API token (the secret is in ``token`` and is shown once). Restrictions only narrow the caller's.

        ``reason`` is required when a global administrator issues a token for a human subject that is
        already a project member (break-glass impersonation: at most 24 hours, no evidence, export or approvals).
        """
        body: dict[str, Any] = {
            "subject": subject,
            "scopes": scopes or [],
            "projects": projects or [],
            "sources": sources or [],
            "ttl_hours": ttl_hours,
        }
        if reason:
            body["reason"] = reason
        return self.request("POST", "/v1/tokens", body)

    def tokens(self, subject: str = "") -> list[dict[str, Any]]:
        """List your tokens and browser sessions (global admins: another ``subject`` or ``"*"``). Hashes are never returned."""
        q = f"?subject={_q(subject)}" if subject else ""
        return list(self.paginate("/v1/tokens" + q))

    def revoke_token(self, token_id: str) -> dict[str, Any]:
        """Revoke a token or session, and every token minted with it; effective immediately and idempotent."""
        return self.request("POST", f"/v1/tokens/{_q(token_id)}/revoke")

    # -- projects & sources ------------------------------------------------------------
    def create_project(self, name: str) -> dict[str, Any]:
        return self.request("POST", "/v1/projects", {"name": name})

    def projects(self) -> list[dict[str, Any]]:
        """Every project the caller is a member of (all pages)."""
        return list(self.paginate("/v1/projects"))

    def projects_page(self, limit: int = 0, cursor: str = "") -> dict[str, Any]:
        return self.page("/v1/projects", limit=limit, cursor=cursor)

    def sources(self, project: str) -> Iterator[dict[str, Any]]:
        return self.paginate(self._p(project, "sources"))

    def sources_page(self, project: str, limit: int = 0, cursor: str = "") -> dict[str, Any]:
        return self.page(self._p(project, "sources"), limit=limit, cursor=cursor)

    def create_source(self, project: str, spec: dict[str, Any]) -> dict[str, Any]:
        return self.request("POST", self._p(project, "sources"), spec)

    def validate_source(self, project: str, source: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, "sources", source, "validate"))

    def approve_source(self, project: str, source: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, "sources", source, "approve"))

    def snapshot(self, project: str, source: str, idempotency_key: str = "", max_pages: int = 0) -> Job:
        h = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        return Job.from_json(
            self.request("POST", self._p(project, "sources", source, "snapshot"), {"max_pages": max_pages}, h)
        )

    # -- rules & reconciliation --------------------------------------------------------
    def create_ruleset(self, project: str, doc: dict[str, Any]) -> dict[str, Any]:
        return self.request("POST", self._p(project, "rulesets"), doc)

    def approve_ruleset(self, project: str, ruleset: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, "rulesets", ruleset, "approve"))

    def reconcile(self, project: str, ruleset_id: str, cutoff: str = "", idempotency_key: str = "") -> Job:
        h = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        return Job.from_json(
            self.request("POST", self._p(project, "reconciliations"), {"ruleset_id": ruleset_id, "cutoff": cutoff}, h)
        )

    def reconciliation(self, project: str, rec: str) -> dict[str, Any]:
        return self.request("GET", self._p(project, "reconciliations", rec))

    def findings(self, project: str, category: str = "", reconciliation_id: str = "") -> Iterator[dict[str, Any]]:
        q = urllib.parse.urlencode(
            {k: v for k, v in {"category": category, "reconciliation_id": reconciliation_id}.items() if v}
        )
        return self.paginate(self._p(project, "findings") + (f"?{q}" if q else ""))

    def finding(self, project: str, finding: str) -> dict[str, Any]:
        return self.request("GET", self._p(project, "findings", finding))

    def investigate(self, project: str, finding: str, use_ai: bool = False) -> dict[str, Any]:
        return self.request("POST", self._p(project, "findings", finding, "investigate"), {"use_ai": use_ai})

    def resume_reconciliation(self, project: str, rec: str, idempotency_key: str = "") -> Job:
        """Re-run a FAILED or CANCELLED reconciliation (same rule set, cutoff and knowledge time) as a new job."""
        h = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        return Job.from_json(self.request("POST", self._p(project, "reconciliations", rec, "resume"), None, h))

    def review_reconciliation(self, project: str, rec: str, decision: str, comment: str = "") -> dict[str, Any]:
        """Reviewer sign-off of a COMPLETED reconciliation: decision "accept" or "reject" (not by whoever ran it)."""
        if decision not in ("accept", "reject"):
            raise ValueError("decision must be 'accept' or 'reject'")
        body: dict[str, Any] = {"decision": decision}
        if comment:
            body["comment"] = comment
        return self.request("POST", self._p(project, "reconciliations", rec, "review"), body)

    # -- entity views ------------------------------------------------------------------
    def entity_views(self, project: str, logical_id: str, reconciliation: str = "") -> dict[str, Any]:
        """State of one logical entity ("<entityType>:<key>") in every source of a completed reconciliation
        (default: the latest completed run declaring the entity type), with evidence references."""
        q = f"?reconciliation={_q(reconciliation)}" if reconciliation else ""
        return self.request("GET", self._p(project, "entities", logical_id, "views") + q)

    # -- rule components (mappings, authorities, invariants) ---------------------------
    @staticmethod
    def _component(component: str) -> str:
        if component not in RULE_COMPONENTS:
            raise ValueError(f"component must be one of {', '.join(RULE_COMPONENTS)}")
        return component

    def _component_path(self, project: str, component: str, ruleset: str) -> str:
        q = f"?ruleset={_q(ruleset)}" if ruleset else ""
        return self._p(project, self._component(component)) + q

    def rule_components(self, project: str, component: str, ruleset: str = "") -> Iterator[dict[str, Any]]:
        """One component of every rule-set version (optionally of one rule set name), all pages."""
        return self.paginate(self._component_path(project, component, ruleset))

    def rule_components_page(
        self, project: str, component: str, ruleset: str = "", limit: int = 0, cursor: str = ""
    ) -> dict[str, Any]:
        return self.page(self._component_path(project, component, ruleset), limit=limit, cursor=cursor)

    def rule_component(self, project: str, component: str, ruleset_id: str) -> dict[str, Any]:
        return self.request("GET", self._p(project, self._component(component), ruleset_id))

    def propose_rule_component(
        self, project: str, component: str, ruleset: str, spec: Any, base_version: int = 0
    ) -> dict[str, Any]:
        """New draft version of the named rule set with only this component replaced (a different reviewer approves)."""
        body: dict[str, Any] = {"ruleset": ruleset, "spec": spec}
        if base_version:
            body["base_version"] = base_version
        return self.request("POST", self._p(project, self._component(component)), body)

    def approve_rule_component(self, project: str, component: str, ruleset_id: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, self._component(component), ruleset_id, "approve"))

    def mappings(self, project: str, ruleset: str = "") -> Iterator[dict[str, Any]]:
        return self.rule_components(project, "mappings", ruleset)

    def authorities(self, project: str, ruleset: str = "") -> Iterator[dict[str, Any]]:
        return self.rule_components(project, "authorities", ruleset)

    def invariants(self, project: str, ruleset: str = "") -> Iterator[dict[str, Any]]:
        return self.rule_components(project, "invariants", ruleset)

    # -- recovery (lab only) -------------------------------------------------------------
    def propose_plan(self, project: str, finding: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, "findings", finding, "recovery-plans"))

    def approve_plan(
        self, project: str, plan: str, scope: str = "lab_rehearsal", comment: str = "", reject: bool = False
    ) -> dict[str, Any]:
        return self.request(
            "POST",
            self._p(project, "recovery-plans", plan, "approvals"),
            {"decision": "reject" if reject else "approve", "scope": scope, "comment": comment},
        )

    def rehearse(self, project: str, plan: str, profile: str = "", idempotency_key: str = "") -> Job:
        h = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        return Job.from_json(
            self.request(
                "POST",
                self._p(project, "recovery-plans", plan, "lab-rehearse"),
                {"profile": profile} if profile else {},
                h,
            )
        )

    def trials(self, project: str, plan: str) -> list[dict[str, Any]]:
        return list(self.paginate(self._p(project, "recovery-plans", plan, "trials")))

    def cancel_plan(self, project: str, plan: str, reason: str = "") -> dict[str, Any]:
        """Withdraw a recovery plan (terminal CANCELLED, idempotent); queued rehearsals of it are cancelled."""
        return self.request(
            "POST", self._p(project, "recovery-plans", plan, "cancel"), {"reason": reason} if reason else {}
        )

    def verify_current_state(self, project: str, plan: str) -> dict[str, Any]:
        return self.request("POST", self._p(project, "recovery-plans", plan, "verify-current-state"))

    def plan_manifest(self, project: str, plan: str) -> dict[str, Any]:
        """The ValidatedPlan manifest of a lab-verified plan (schemas/plan/validated-plan.v1)."""
        return self.request("GET", self._p(project, "recovery-plans", plan, "manifest"))

    # -- lab cause-injection experiments (lab only, never a historical claim) ------------
    @staticmethod
    def _experiment_body(hypothesis: str, fault: str, profile: str) -> dict[str, str]:
        b = {"hypothesis_kind": hypothesis}
        if fault:
            b["fault"] = fault
        if profile:
            b["profile"] = profile
        return b

    def approve_experiment(
        self,
        project: str,
        finding: str,
        hypothesis: str,
        fault: str = "",
        profile: str = "",
        comment: str = "",
        reject: bool = False,
    ) -> dict[str, Any]:
        body = {
            **self._experiment_body(hypothesis, fault, profile),
            "decision": "reject" if reject else "approve",
            "comment": comment,
        }
        return self.request("POST", self._p(project, "findings", finding, "experiments", "approvals"), body)

    def run_experiment(
        self, project: str, finding: str, hypothesis: str, fault: str = "", profile: str = "", idempotency_key: str = ""
    ) -> Job:
        h = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        return Job.from_json(
            self.request(
                "POST",
                self._p(project, "findings", finding, "experiments"),
                self._experiment_body(hypothesis, fault, profile),
                h,
            )
        )

    def experiments(self, project: str, finding: str) -> list[dict[str, Any]]:
        return list(self.paginate(self._p(project, "findings", finding, "experiments")))

    # -- bundles -----------------------------------------------------------------------
    def export(self, project: str, plan: str = "", finding: str = "") -> dict[str, Any]:
        if plan:
            return self.request("POST", self._p(project, "recovery-plans", plan, "export"))
        return self.request("POST", self._p(project, "findings", finding, "export"))

    def approve_finding_export(
        self, project: str, finding: str, comment: str = "", reject: bool = False
    ) -> dict[str, Any]:
        """Reviewer export approval on a finding (any category that describes a case); another person exports."""
        return self.request(
            "POST",
            self._p(project, "findings", finding, "approvals"),
            {"decision": "reject" if reject else "approve", "scope": "export", "comment": comment},
        )

    def detokenize(self, project: str, tokens: list[str]) -> dict[str, Any]:
        """Reverse identifier tokens (idt_...) of this project's bundles with the project key."""
        return self.request("POST", self._p(project, "bundles", "detokenize"), {"tokens": tokens})

    def download_bundle(self, project: str, bundle: str) -> bytes:
        return self.request("GET", self._p(project, "bundles", bundle, "download"), raw=True)

    def replay(self, zip_bytes: bytes, trusted_key: str = "") -> dict[str, Any]:
        q = f"?trusted_key={_q(trusted_key)}" if trusted_key else ""
        return self.request("POST", "/v1/bundles/replay" + q, zip_bytes)
