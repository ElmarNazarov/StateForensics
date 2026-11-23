// Request body for PUT /v1/projects/{p}/ai. The API requires a provider
// (off|local|openai|anthropic); enabling keeps a previously chosen external provider and
// otherwise defaults to the local one.

const PROVIDERS = ["local", "openai", "anthropic"];

export function aiToggleBody(d: { ai_enabled: boolean; ai_provider?: string }): { enabled: boolean; provider: string } {
  if (d.ai_enabled) return { enabled: false, provider: "off" };
  return { enabled: true, provider: d.ai_provider && PROVIDERS.includes(d.ai_provider) ? d.ai_provider : "local" };
}
