package providers

import "slices"

var entitlementBlockedPhrases = []string{
	"insufficient_wallet_balance",
	"wallet balance is too low",
	"insufficient credits",
	"insufficient_quota",
	"active package is required",
	"active subscription is required",
	"usage-metered",
}

var billingBlockedPhrases = append(slices.Clone(entitlementBlockedPhrases),
	"not included in this package",
	"not included in your package",
	"model is not included",
)

var entitlementBlockedCodes = []string{
	"insufficient_wallet_balance",
	"insufficient_credits",
	"insufficient_quota",
	"no_active_package",
	"package_not_active",
	"usage_metered",
	"out_of_credits",
	"credit_balance_too_low",
}

var billingBlockedCodes = append(slices.Clone(entitlementBlockedCodes),
	"model_not_included",
	"api_key_not_found",
)
