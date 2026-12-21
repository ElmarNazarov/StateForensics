"""Deterministic, offline "provider": structural heuristics over the redacted graph.

Useful for air-gapped installs and as the reference for tests. It reads the same prompt
payload as the network providers and returns the same JSON shape.
"""

from __future__ import annotations

import json
from collections import defaultdict


class LocalHeuristic:
    name = "local"

    def complete(self, system: str, user: str) -> str:
        payload = json.loads(user.split("\n", 1)[1]) if user.startswith("CASE") else json.loads(user)
        finding = payload.get("finding", {})
        graph = payload.get("graph", {})
        nodes = graph.get("nodes", [])
        edges = graph.get("edges", [])
        fid = str(finding.get("finding_id", "f"))[:60]
        by_kind: dict[str, list[dict]] = defaultdict(list)
        for n in nodes:
            by_kind[n.get("kind", "")].append(n)
        sources = sorted({n.get("source") for n in nodes if n.get("source")})
        hyps = []
        rule_nodes = [n["id"] for n in by_kind.get("rule_outcome", [])]
        events = by_kind.get("event", [])
        if by_kind.get("missing_event"):
            hyps.append(
                {
                    "id": f"ai-{fid}-missing",
                    "kind": "missing_event",
                    "statement": "An expected downstream event is absent; the handler may never have received or processed it.",
                    "supporting_refs": [n["id"] for n in by_kind["missing_event"]][:8],
                    "missing_evidence": ["delivery/ack log of the downstream consumer for the affected key"],
                    "next_observations": ["check broker offsets and dead-letter queues around the event time"],
                    "intervention_candidates": ["replay_event"],
                }
            )
        if by_kind.get("snapshot_gap"):
            hyps.append(
                {
                    "id": f"ai-{fid}-gap",
                    "kind": "other",
                    "statement": "A capture gap overlaps the window; the difference may be an artefact of missing data rather than a real mismatch.",
                    "supporting_refs": [n["id"] for n in by_kind["snapshot_gap"]][:8],
                    "missing_evidence": ["a complete re-read of the gap window"],
                    "next_observations": ["resolve the source gap and reconcile again"],
                }
            )
        per_source = defaultdict(list)
        for e in events:
            per_source[e.get("source")].append(e)
        if len(sources) >= 2 and events:
            # Updates on one side with no corresponding later update on the other side.
            latest = sorted(events, key=lambda e: (e.get("time") or "", e["id"]))
            hyps.append(
                {
                    "id": f"ai-{fid}-stale",
                    "kind": "stale_projection" if len(per_source) > 1 else "missing_event",
                    "statement": "The downstream copy was last updated before the authoritative change and was not refreshed afterwards.",
                    "supporting_refs": [latest[-1]["id"], *rule_nodes[:2]],
                    "missing_evidence": [
                        "processing log of the downstream handler after the last authoritative change"
                    ],
                    "next_observations": ["compare the handler's consumed offsets with the authoritative event offset"],
                    "intervention_candidates": ["replay_event", "recompute_view"],
                }
            )
        strong = [e for e in edges if e.get("edge_kind") in ("explicit_causation", "trace_parent")]
        if not strong and len(events) >= 2:
            hyps.append(
                {
                    "id": f"ai-{fid}-timing",
                    "kind": "timing_only",
                    "statement": "Events are only related by time order; no explicit identifier links them, so causation is not established.",
                    "supporting_refs": [e["id"] for e in events[:2]],
                    "evidence_class": "UNKNOWN",
                    "missing_evidence": ["correlation or trace identifiers propagated between the systems"],
                }
            )
        return json.dumps({"hypotheses": hyps})
