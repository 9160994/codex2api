package proxy

import (
	"strings"

	"github.com/codex2api/auth"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// workBuddyReasoningEffortRank 档位由低到高。数值仅用于「取 ≤ 请求档位的最高支持档」比较，
// 与上游语义无直接关系（上游只认字符串档位名）。
var workBuddyReasoningEffortRank = map[string]int{
	"off": 0, "none": 0, "disabled": 0,
	"minimal": 1,
	"low":     2,
	"medium":  3,
	"high":    4,
	"xhigh":   5, "x-high": 5, "ultra": 5,
	"max": 6, "maximum": 6,
}

// workBuddyEffortCap 一个模型在某 realm 下支持的档位集合。
// defaultEffort 仅在「需要主动补档」时使用（见 applyWorkBuddyDeepSeekThinking）。
type workBuddyEffortCap struct {
	efforts       []string
	defaultEffort string
}

// workBuddyCNEffortTable CN / CodeBuddy 面（copilot.tencent.com）的档位表。
//
// 数据来源：WorkBuddy 官方产品兜底表（CODEBUDDY_FALLBACK_MODELS 的 reasoningEfforts
// + defaultReasoningEffort）。**deepseek-v4.1-flash 在国内面支持 low/high/max 三档**，
// 早期这里一律把 max 压成 high，等于让客户端永远拿不到最高档。
//
// 未命中的模型不在表内：查表失败一律「原样透传」，不猜、不压。
var workBuddyCNEffortTable = map[string]workBuddyEffortCap{
	"deepseek-v4-flash":   {efforts: []string{"low", "high", "max"}},
	"deepseek-v4.1-flash": {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"deepseek-v4-pro":     {efforts: []string{"low", "high", "xhigh"}, defaultEffort: "high"},
	"hy4-preview":         {efforts: []string{"high"}, defaultEffort: "high"},
	"hy4-preview-x":       {efforts: []string{"high"}},
	"hy3":                 {efforts: []string{"low", "high"}, defaultEffort: "high"},
	"hy3-x":               {efforts: []string{"low", "high"}, defaultEffort: "high"},
	"glm-5.3":             {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.3-flash":       {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.2":             {efforts: []string{"high", "xhigh"}, defaultEffort: "high"},
	"glm-5.1":             {efforts: []string{"medium"}},
	"glm-5v-turbo":        {efforts: []string{"medium"}},
	"kimi-k3-1":           {efforts: []string{"medium"}},
	"kimi-k2.7":           {efforts: []string{"medium"}},
	"kimi-k2.6":           {efforts: []string{"medium"}},
	"minimax-m3":          {efforts: []string{"medium"}},
}

// workBuddyGlobalEffortTable global / WorkBuddy 国际面（www.workbuddy.ai）的档位表。
//
// 国际面对同一模型给出的档位与国内面**刻意不同**：deepseek-v4.1-flash 国际面只有
// high 一档，发 low/max 是非法参数，上游直接 400。两张表绝不混用。
var workBuddyGlobalEffortTable = map[string]workBuddyEffortCap{
	"fast-model":          {efforts: []string{"medium"}},
	"balanced-model":      {efforts: []string{"medium"}},
	"primary-model":       {efforts: []string{"high"}},
	"hy4-preview-f":       {efforts: []string{"high"}, defaultEffort: "high"},
	"hy3":                 {efforts: []string{"low", "high"}, defaultEffort: "high"},
	"deepseek-v4.1-flash": {efforts: []string{"high"}},
	"gpt-6-astra":         {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"gpt-5.6-sol":         {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"gpt-5.6-terra":       {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"gpt-5.6-luna":        {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"gpt-5.5":             {efforts: []string{"low", "medium", "high", "xhigh"}, defaultEffort: "high"},
	"gpt-5.4":             {efforts: []string{"low", "medium", "high", "xhigh"}, defaultEffort: "high"},
	"gpt-5.3-codex":       {efforts: []string{"medium"}},
	"gemini-3.5-flash":    {efforts: []string{"medium"}},
	"glm-5.3":             {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.2":             {efforts: []string{"high", "xhigh"}, defaultEffort: "high"},
	"kimi-k3":             {efforts: []string{"medium"}},
	"kimi-k2.6":           {efforts: []string{"medium"}},
}

// workBuddyEffortCapFor 按 realm 与模型取档位能力。
//
// found=false 表示该模型不在档位表里（未知模型），调用方应原样透传、不做任何改写——
// 猜错档位会直接把请求打成 400，比多要一档更糟。
func workBuddyEffortCapFor(account *auth.Account, model string) (workBuddyEffortCap, bool) {
	table := workBuddyCNEffortTable
	if account != nil && account.WorkBuddyDomain() == auth.WorkBuddyRealmGlobal {
		table = workBuddyGlobalEffortTable
	}
	cap, ok := table[strings.ToLower(strings.TrimSpace(model))]
	return cap, ok
}

// normalizeWorkBuddyReasoningEffort 按「realm + 模型」的支持档位归一化 reasoning_effort。
//
// 规则（对齐官方产品兜底表语义）：
//   - 请求档位被该模型支持 → 原样透传，不动一字
//   - 请求档位不被支持 → 取「≤ 请求档位的最高支持档」（降级）
//   - 所有支持档位都高于请求档位 → 取最低支持档（偏离最小）
//   - 模型不在表内 / 档位无法识别 → 原样透传
//
// 历史：早期这里是无条件 switch，把 max/xhigh 一律压成 high、把 off/none 一律压成 low。
// 那条规则只对 global 面（deepseek 系仅 high）成立，用在 CN 面会让 max 永远拿不到，
// 是纯粹的能力损失。
func normalizeWorkBuddyReasoningEffort(body []byte, account *auth.Account) []byte {
	effort := gjson.GetBytes(body, "reasoning_effort")
	if !effort.Exists() || effort.Type != gjson.String {
		return body
	}
	requested := strings.ToLower(strings.TrimSpace(effort.String()))
	requestedRank, known := workBuddyReasoningEffortRank[requested]
	if !known {
		return body
	}
	model := gjson.GetBytes(body, "model").String()
	cap, found := workBuddyEffortCapFor(account, model)
	if !found || len(cap.efforts) == 0 {
		return body
	}
	// 已支持：原样透传（最多把非规范写法归一到规范档位名，例如 x-high → xhigh）。
	for _, supported := range cap.efforts {
		if strings.EqualFold(supported, requested) {
			return body
		}
	}
	// 降级：≤ 请求档位的最高支持档。
	best, bestRank := "", -1
	for _, supported := range cap.efforts {
		rank, ok := workBuddyReasoningEffortRank[strings.ToLower(strings.TrimSpace(supported))]
		if ok && rank <= requestedRank && rank > bestRank {
			best, bestRank = supported, rank
		}
	}
	if best == "" {
		// 支持档全部高于请求档：取最低支持档（偏离最小）。
		lowestRank := 1 << 30
		for _, supported := range cap.efforts {
			rank, ok := workBuddyReasoningEffortRank[strings.ToLower(strings.TrimSpace(supported))]
			if ok && rank < lowestRank {
				best, lowestRank = supported, rank
			}
		}
	}
	if best == "" {
		return body
	}
	body, _ = sjson.SetBytes(body, "reasoning_effort", best)
	return body
}
