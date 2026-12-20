package sponsorconfig

import (
	"strings"

	"weave-os/router/internal/config"
	"weave-os/router/internal/providers"
)

func IncludedCodeFastGateway() bool {
	endpoint := config.GetOr("ROUTER_FREE_CHAT_CODEFAST_BASE_URL", "")
	token := config.GetOr("ROUTER_FREE_CHAT_CODEFAST_TOKEN", "")
	return providers.ValidateCodeFastBaseURL(providers.ProviderCodeFastUnlimitedOpenAI, endpoint) == nil &&
		strings.TrimSpace(token) != "" && token == config.GetOr("CODEFAST_API_KEY", "")
}
