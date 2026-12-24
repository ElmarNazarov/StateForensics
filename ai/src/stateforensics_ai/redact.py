"""Redaction before anything leaves the deterministic core.

Policy (SF-NFR privacy, §14): providers see structure, not payloads.
* Raw business values (expected/actual, field values) become typed placeholders with a
  short keyed-free digest so equal values stay comparable without being revealed.
* Free text (labels, statements, messages) is dropped or reduced to node kind/source;
  this also neutralizes prompt-injection text planted in source data.
* Anything that still looks like PII or a secret (emails, phones, cards, IBANs, tokens,
  IPs) is masked as a last line of defence.
* Identifiers (node ids, logical ids, refs) can embed business keys such as a phone number
  or an IBAN. In them every PII pattern is replaced by a stable token keyed with a
  per-request random salt (equal ids stay equal and citable, values are not recoverable by
  the provider); the token-to-id map stays local so cited refs are translated back.
"""

from __future__ import annotations

import hashlib
import hmac
import re
import secrets
from collections import Counter
from typing import Any

PATTERNS: dict[str, re.Pattern[str]] = {
    "email": re.compile(r"[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}"),
    "card": re.compile(r"\b(?:\d[ -]?){13,19}\b"),
    "iban": re.compile(r"\b[A-Z]{2}\d{2}[A-Z0-9]{11,30}\b"),
    "phone": re.compile(r"\+?\d[\d ()-]{8,}\d"),
    "ipv4": re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b"),
    "secret": re.compile(
        r"\b(?:sk|pk|sf|ghp|xox[bap]|AKIA)[-_A-Za-z0-9]{12,}\b|bearer\s+[A-Za-z0-9._-]{12,}", re.IGNORECASE
    ),
}

# Keys that are structural and safe to pass through unchanged (ids, kinds, times, codes).
SAFE_KEYS = {
    "id",
    "finding_id",
    "kind",
    "source",
    "time",
    "from",
    "to",
    "category",
    "rule_id",
    "rule_version",
    "entity_type",
    "logical_id",
    "severity",
    "authority",
    "authority_version",
    "cutoff",
    "comparable_cutoff",
    "truncated",
    "digest",
    "cycles",
    "event_type",
    "op",
    "status_class",
    "evidence_class",
    "revision",
    "lag_seconds",
    "src",
    "dst",
    "edge_kind",
    "confidence",
    "method",
    "refs",
    "evidence_refs",
    "supporting_refs",
    "conflict_flags",
    "uncertainty_ms",
}
# On structural values only identity-revealing patterns are masked, so timestamps,
# offsets and digests stay intact and remain citable.
STRUCTURAL_PATTERNS = ("email", "secret")
# Identifier keys: every PII pattern applies, replaced by a reversible salted token.
ID_KEYS = {
    "id",
    "finding_id",
    "logical_id",
    "src",
    "dst",
    "refs",
    "evidence_refs",
    "supporting_refs",
    "conflicting_refs",
}
# A plain evidence reference (schema._REF): anything else in an identifier (spaces, prose)
# may be text planted in source data and is replaced by an opaque token.
_PLAIN_REF = re.compile(r"^[A-Za-z0-9_.:|@/#=+-]{1,200}$")
# Token digest alphabet: letters only, so a token never matches a digit-based pattern again.
_LETTERS = str.maketrans("0123456789abcdef", "ghijklmnopabcdef")
# Keys whose values are business data and must be replaced with typed placeholders.
VALUE_KEYS = {"expected", "actual", "value", "values", "before", "after", "fields", "payload", "attrs"}
# Free-text keys: removed entirely.
TEXT_KEYS = {"label", "statement", "message", "description", "detail", "note", "comment", "raw"}


def _mask(s: str, counts: Counter[str], structural: bool = False) -> str:
    for name, pat in PATTERNS.items():
        if structural and name not in STRUCTURAL_PATTERNS:
            continue
        s, n = pat.subn(f"[{name.upper()}]", s)
        if n:
            counts[name] += n
    return s


class _Ids:
    """Salted, stable tokens for PII inside identifiers, with the local reverse map."""

    def __init__(self, salt: bytes) -> None:
        self.salt = salt
        self.reverse: dict[str, str] = {}

    def token(self, name: str, value: str) -> str:
        d = hmac.new(self.salt, f"{name}:{value}".encode(), hashlib.sha256).hexdigest()[:12]
        # Only characters a citable evidence reference may contain (schema._REF).
        return f"#{name}-{d.translate(_LETTERS)}#"

    def mask(self, s: str, counts: Counter[str]) -> str:
        out = s
        for name, pat in PATTERNS.items():

            def repl(m: re.Match[str], name: str = name) -> str:
                return self.token(name, m.group(0))

            out, n = pat.subn(repl, out)
            if n:
                counts[name] += n
        if not _PLAIN_REF.match(out):
            # Free text inside an identifier (e.g. a causation ref or handler name carrying
            # instructions) never reaches the provider; the whole id becomes a token.
            counts["free_text_id"] += 1
            out = self.token("ref", s)
        if out != s:
            self.reverse[out] = s
        return out


def _placeholder(v: Any, counts: Counter[str]) -> Any:
    counts["value"] += 1
    if isinstance(v, dict) and set(v) <= {"t", "v"}:
        t = v.get("t", "value")
        digest = hashlib.sha256(repr(v.get("v")).encode()).hexdigest()[:10]
        return {"t": t, "v": f"<{t}:{digest}>"}
    if isinstance(v, dict):
        return {k: _placeholder(x, counts) for k, x in v.items()}
    if isinstance(v, list):
        return [_placeholder(x, counts) for x in v]
    digest = hashlib.sha256(repr(v).encode()).hexdigest()[:10]
    return f"<{type(v).__name__}:{digest}>"


def _walk(v: Any, counts: Counter[str], ids: _Ids, key: str | None = None) -> Any:
    if isinstance(v, dict):
        out: dict[str, Any] = {}
        for k, x in v.items():
            if k in TEXT_KEYS:
                counts["text"] += 1
                continue
            if k in VALUE_KEYS:
                out[k] = _placeholder(x, counts)
                continue
            out[k] = _walk(x, counts, ids, k)
        return out
    if isinstance(v, list):
        return [_walk(x, counts, ids, key) for x in v]
    if isinstance(v, str):
        if len(v) > 200:
            counts["truncated"] += 1
            v = v[:200]
        if key in ID_KEYS:
            return ids.mask(v, counts)
        return _mask(v, counts, structural=key in SAFE_KEYS)
    return v


def redact_case(
    finding: dict[str, Any], graph: dict[str, Any], salt: bytes | None = None
) -> tuple[dict[str, Any], dict[str, Any], dict[str, int], dict[str, str]]:
    """Return (finding, graph, counts, reverse) safe to send to an external provider.

    reverse maps every tokenized identifier back to the original; it never leaves the
    process and is used to translate the refs a provider cites.
    """
    counts: Counter[str] = Counter()
    ids = _Ids(salt if salt is not None else secrets.token_bytes(16))
    f = _walk(finding, counts, ids)
    g = _walk(graph, counts, ids)
    # Nodes keep id/kind/source/time so proposals can cite them; give each a neutral label.
    for n in g.get("nodes", []) if isinstance(g, dict) else []:
        if isinstance(n, dict):
            n["label"] = f"{n.get('kind', 'node')}@{n.get('source') or '-'}"
    return f, g, dict(counts), dict(ids.reverse)


def redact_request(
    finding: dict[str, Any], graph: dict[str, Any]
) -> tuple[dict[str, Any], dict[str, Any], dict[str, int]]:
    """Return (finding, graph, counts) safe to send to an external provider."""
    f, g, counts, _ = redact_case(finding, graph)
    return f, g, counts
