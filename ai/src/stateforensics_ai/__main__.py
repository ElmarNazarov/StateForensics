"""stdin/stdout entry point used by the control plane (SF_AI_CMD="python -m stateforensics_ai").

Reads one AIRequest JSON, writes one ProposalResponse JSON. Exit 0 with an empty list when
the provider is off; exit 2 on invalid input; exit 5 on provider failure. Nothing is logged
to stdout except the response; errors go to stderr without case content.
"""

from __future__ import annotations

import json
import sys

from pydantic import ValidationError

from .propose import propose
from .providers import ProviderDisabled, get_provider
from .schema import AIRequest, ProposalResponse

MAX_INPUT = 16 << 20


def main(argv: list[str] | None = None) -> int:
    raw = sys.stdin.buffer.read(MAX_INPUT + 1)
    if len(raw) > MAX_INPUT:
        print("input exceeds 16 MiB", file=sys.stderr)
        return 2
    try:
        req = AIRequest.model_validate_json(raw)
    except ValidationError as e:
        print(f"invalid request: {e.error_count()} error(s)", file=sys.stderr)
        return 2
    try:
        provider = get_provider()
    except ProviderDisabled:
        sys.stdout.write(ProposalResponse(provider="off").model_dump_json())
        return 0
    try:
        resp = propose(req, provider)
    except Exception as e:  # noqa: BLE001 - provider failures must not leak case data
        print(f"provider failed: {type(e).__name__}", file=sys.stderr)
        return 5
    sys.stdout.write(json.dumps(resp.model_dump(mode="json")))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
