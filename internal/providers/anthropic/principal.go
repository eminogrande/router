package anthropic

import "weave-os/router/internal/providers"

func (c *Client) DeploymentPrincipal() string {
	return providers.CredentialPrincipal(c.baseURL, c.apiKey)
}
