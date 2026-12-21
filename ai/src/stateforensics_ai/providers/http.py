"""Network providers (OpenAI-compatible chat completions and Anthropic Messages).

Both are opt-in: the project must enable AI, the operator must configure the provider,
model and key explicitly, and only the redacted case is sent. No default model is baked in.
Standard library HTTP only; responses are size-capped and parsed as untrusted text.
"""

from __future__ import annotations

import json
import os
import urllib.request
from dataclasses import dataclass

MAX_RESPONSE = 1 << 20


def _require(name: str) -> str:
    v = os.environ.get(name, "")
    if not v:
        raise RuntimeError(f"{name} must be set for this AI provider")
    return v


def _post(url: str, headers: dict[str, str], body: dict, timeout: float) -> dict:
    # The URL is the operator-configured https endpoint (SF_AI_BASE_URL), never case data.
    req = urllib.request.Request(  # noqa: S310
        url, data=json.dumps(body).encode(), method="POST", headers={"Content-Type": "application/json", **headers}
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:  # noqa: S310
        raw = resp.read(MAX_RESPONSE + 1)
    if len(raw) > MAX_RESPONSE:
        raise RuntimeError("provider response exceeds 1 MiB")
    return json.loads(raw)


@dataclass
class OpenAICompatible:
    base_url: str
    model: str
    api_key: str
    timeout: float = 60.0
    name: str = "openai"

    @classmethod
    def from_env(cls) -> OpenAICompatible:
        return cls(
            base_url=os.environ.get("SF_AI_BASE_URL", "https://api.openai.com/v1").rstrip("/"),
            model=_require("SF_AI_MODEL"),
            api_key=os.environ.get("OPENAI_API_KEY", ""),
        )

    def complete(self, system: str, user: str) -> str:
        headers = {"Authorization": f"Bearer {self.api_key}"} if self.api_key else {}
        out = _post(
            f"{self.base_url}/chat/completions",
            headers,
            {
                "model": self.model,
                "temperature": 0,
                "response_format": {"type": "json_object"},
                "messages": [{"role": "system", "content": system}, {"role": "user", "content": user}],
            },
            self.timeout,
        )
        return out["choices"][0]["message"]["content"]


@dataclass
class AnthropicMessages:
    base_url: str
    model: str
    api_key: str
    timeout: float = 60.0
    name: str = "anthropic"

    @classmethod
    def from_env(cls) -> AnthropicMessages:
        return cls(
            base_url=os.environ.get("SF_AI_BASE_URL", "https://api.anthropic.com/v1").rstrip("/"),
            model=_require("SF_AI_MODEL"),
            api_key=_require("ANTHROPIC_API_KEY"),
        )

    def complete(self, system: str, user: str) -> str:
        out = _post(
            f"{self.base_url}/messages",
            {"x-api-key": self.api_key, "anthropic-version": "2023-06-01"},
            {
                "model": self.model,
                "max_tokens": 2048,
                "system": system,
                "messages": [{"role": "user", "content": user}],
            },
            self.timeout,
        )
        return "".join(b.get("text", "") for b in out.get("content", []) if b.get("type") == "text")
