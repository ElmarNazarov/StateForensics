"""Provider registry. Default is ``off``; external providers need explicit configuration."""

from __future__ import annotations

import os
from typing import Protocol


class Provider(Protocol):
    name: str

    def complete(self, system: str, user: str) -> str:  # pragma: no cover - protocol
        """Return raw model text that should contain one JSON object."""


class ProviderDisabled(RuntimeError):
    pass


def get_provider(name: str | None = None):
    name = (name or os.environ.get("SF_AI_PROVIDER") or "off").lower()
    if name == "off":
        raise ProviderDisabled("AI provider is off (set SF_AI_PROVIDER to local, openai or anthropic)")
    if name == "local":
        from .local import LocalHeuristic

        return LocalHeuristic()
    if name == "openai":
        from .http import OpenAICompatible

        return OpenAICompatible.from_env()
    if name == "anthropic":
        from .http import AnthropicMessages

        return AnthropicMessages.from_env()
    raise ValueError(f"unknown AI provider {name!r}")
