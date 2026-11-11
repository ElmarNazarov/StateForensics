"""Typed contracts between the control plane and AI providers."""

from __future__ import annotations

import re
from typing import Any, Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator

# Kinds the deterministic engine understands; anything else is rejected.
HypothesisKind = Literal[
    "missing_event",
    "late_event",
    "duplicate_delivery",
    "out_of_order",
    "failed_handler",
    "stale_projection",
    "mapping_error",
    "identity_mismatch",
    "partial_transaction",
    "timing_only",
    "other",
]

InterventionKind = Literal[
    "replay_event",
    "regenerate_projection",
    "rerun_backfill",
    "compensating_event",
    "recompute_view",
    "manual_correction",
]

_REF = re.compile(r"^[A-Za-z0-9_.:|@/#=+-]{1,200}$")


class Hypothesis(BaseModel):
    """Mirror of sf_graph::Hypothesis, restricted to what AI may claim."""

    model_config = ConfigDict(extra="forbid")

    id: str = Field(min_length=1, max_length=120, pattern=r"^[A-Za-z0-9_.:-]+$")
    kind: HypothesisKind
    statement: str = Field(min_length=1, max_length=600)
    # AI can never assert observed facts, mechanisms or experiment support.
    evidence_class: Literal["CORRELATED", "UNKNOWN"] = "CORRELATED"
    supporting_refs: list[str] = Field(default_factory=list, max_length=32)
    conflicting_refs: list[str] = Field(default_factory=list, max_length=32)
    missing_evidence: list[str] = Field(default_factory=list, max_length=16)
    next_observations: list[str] = Field(default_factory=list, max_length=16)
    origin: Literal["ai"] = "ai"
    intervention_candidates: list[InterventionKind] = Field(default_factory=list, max_length=6)

    @field_validator("supporting_refs", "conflicting_refs")
    @classmethod
    def _refs(cls, v: list[str]) -> list[str]:
        for r in v:
            if not _REF.match(r):
                raise ValueError(f"invalid evidence reference {r!r}")
        return v

    @field_validator("missing_evidence", "next_observations")
    @classmethod
    def _short(cls, v: list[str]) -> list[str]:
        return [s[:300] for s in v]


class AIRequest(BaseModel):
    """What the service sends (internal/service AIRequest)."""

    model_config = ConfigDict(extra="ignore")

    finding: dict[str, Any]
    graph: dict[str, Any]
    redacted: bool = True
    # The project's selected provider; when set it is used instead of the process default.
    provider: str | None = None


class Rejection(BaseModel):
    id: str
    reason: str


class ProposalResponse(BaseModel):
    provider: str
    hypotheses: list[Hypothesis] = Field(default_factory=list)
    rejected: list[Rejection] = Field(default_factory=list)
    redaction: dict[str, int] = Field(default_factory=dict)
