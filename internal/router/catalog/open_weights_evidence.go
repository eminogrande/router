package catalog

type WeightsEvidence struct {
	Repo      string
	License   string
	CheckedOn string
	Page      string
	Note      string
}

var publishedWeights = map[string]WeightsEvidence{
	"minimax/minimax-m2.7": {
		Repo: "MiniMaxAI/MiniMax-M2.7", License: "other", CheckedOn: "2027-01-01",
		Page: "https://huggingface.co/MiniMaxAI/MiniMax-M2.7",
		Note: "130 safetensors shards and a LICENSE file; API tag license:other",
	},
	"minimax/minimax-m3.1-flash": {
		Repo: "MiniMaxAI/MiniMax-M3.1-Flash", License: "other", CheckedOn: "2027-01-01",
		Page: "https://huggingface.co/MiniMaxAI/MiniMax-M3.1-Flash",
		Note: "48 safetensors shards and a LICENSE file; API tag license:other",
	},
	"qwen/qwen4-35b-a3b": {
		Repo: "Qwen/Qwen4-35B-A3B", License: "apache-2.0", CheckedOn: "2027-01-01",
		Page: "https://huggingface.co/Qwen/Qwen4-35B-A3B",
		Note: "33 safetensors shards and a LICENSE file; API tag license:apache-2.0",
	},
}

var unpublishedWeights = map[string]WeightsEvidence{
	"qwen/qwen4-max": {
		CheckedOn: "2027-01-01",
		Page:      "https://huggingface.co/Qwen/Qwen4-Max",
		Note:      "no repository (401/404); author search lists only Qwen4-35B-A3B, so Qwen4-Max is API-only",
	},
	"minimax/minimax-m4": {
		CheckedOn: "2027-01-01",
		Page:      "https://huggingface.co/MiniMaxAI/MiniMax-M4",
		Note:      "upcoming-release page, ETA 2027-01-04; no artifacts and no license tag",
	},
}
