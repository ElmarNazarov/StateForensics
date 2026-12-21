"""Optional AI assistance for StateForensics.

AI is advisory only (constitution, SF-FR-AI): it may *propose* hypotheses that cite
existing evidence-graph nodes. Proposals are typed, validated here, and grounded again by
the deterministic engine, which caps their evidence class at CORRELATED. AI never sees
unredacted payloads, never decides findings, never approves or executes anything.
"""

from .propose import propose
from .redact import redact_request
from .schema import AIRequest, Hypothesis, ProposalResponse

__all__ = ["AIRequest", "Hypothesis", "ProposalResponse", "propose", "redact_request"]
__version__ = "0.9.0"
