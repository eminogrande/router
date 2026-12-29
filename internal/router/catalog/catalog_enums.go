package catalog

const ModelGPT6Luna = "gpt-6-luna"

const ModelMiMoV26Flash = "xiaomi/mimo-v2.6-flash"

const ModelMiMoV26Pro = "xiaomi/mimo-v2.6-pro"

const ModelMuseSparkOpen = "meta/muse-spark-open"

const ModelMuseEmber = "muse-ember-1.0"

const ModelMuseWonder = "muse-wonder-1.0"

type Tier int

const (
	TierUnknown Tier = iota
	TierLow
	TierMid
	TierHigh
)

func (t Tier) String() string {
	switch t {
	case TierLow:
		return "low"
	case TierMid:
		return "mid"
	case TierHigh:
		return "high"
	default:
		return "unknown"
	}
}

type ToolUseQuality int

const (
	ToolUseUnknown ToolUseQuality = iota
	ToolUseLow
)

type AgenticUse int

const (
	AgenticUnknown AgenticUse = iota
	AgenticLow
)
