const GATEWAY_LABEL: Record<string, string> = {
  anthropic_gateway: "Anthropic-compatible gateway",
  openai_gateway: "OpenAI-compatible gateway",
};

/**
 * Names a deployment-configured provider by its upstream host. Only the host
 * is ever shown: the endpoint path and the credential stay inside the router.
 */
export function deploymentProviderLabel(provider: string, host?: string): string {
  const name = GATEWAY_LABEL[provider] ?? provider;
  return host != null && host !== "" ? `${name} · ${host}` : name;
}
