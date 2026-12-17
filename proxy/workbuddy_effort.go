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
// 数据来源：线上 CN 目录（copilot.tencent.com，2026-12-17 抓取，39 个模型）里每个模型的
// reasoning 对象，逐条对齐，不做推测：
//   - 目录显式给出 reasoning.supportedEfforts 的模型 → efforts 原样抄录，
//     defaultEffort 取 reasoning.defaultEffort
//   - 目录只给固定 reasoning.effort（没有 supportedEfforts）的模型 → 只写 defaultEffort，
//     efforts 留空：请求里显式带了档位就原样透传（上游并不校验档位，乱压只会白丢能力），
//     只有「没带档位」的 deepseek 系才按目录补这个固定档
//   - 目录里 reasoning 为 null 的模型（default、glm-4.6/4.7/5.0、hunyuan-chat、
//     图像与视频模型）→ 不入表
//
// 未命中的模型不在表内：查表失败一律「原样透传」，不猜、不压。
//
// 目录里已下线的模型（hy3、hy3-x、hy4-preview、glm-5.1、glm-5v-turbo、kimi-k2.6、
// kimi-k2.7、minimax-m3）随本次重建移除：线上目录已无这些条目，请求只会拿到
// no_available_account。目录里的 aliases（hy4free / hy4flash-dev / step-5-preview）
// 不是可用的模型 ID，同样不入表。
var workBuddyCNEffortTable = map[string]workBuddyEffortCap{
	// —— 目录显式声明 supportedEfforts 的 18 个模型 ——
	"deepseek-v4.1-flash":  {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"deepseek-v4-pro":      {efforts: []string{"high", "xhigh"}, defaultEffort: "high"},
	"glm-5.4":              {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.3":              {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.3-flash":        {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"glm-5.2":              {efforts: []string{"high", "xhigh"}, defaultEffort: "high"},
	"kimi-k3.1-pro":        {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"kimi-k3-1":            {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"kimi-k2.8-preview":    {efforts: []string{"low", "high", "max"}, defaultEffort: "high"},
	"minimax-m4":           {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"minimax-m4-highspeed": {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "high"},
	"minimax-m3.1-flash":   {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "max"},
	"space-bunny":          {efforts: []string{"low", "medium", "high", "xhigh", "max"}, defaultEffort: "max"},
	"step-5":               {efforts: []string{"low", "medium", "high"}, defaultEffort: "high"},
	"hy4std":               {efforts: []string{"high"}, defaultEffort: "high"},
	"hy4flash":             {efforts: []string{"high"}, defaultEffort: "high"},
	"hy4flash-free":        {efforts: []string{"high"}, defaultEffort: "high"},
	"hy4-preview-x":        {efforts: []string{"high"}, defaultEffort: "high"},

	// —— 目录只给固定 effort 的 12 个模型：只补缺省档，不收敛显式请求 ——
	"auto":                 {defaultEffort: "high"},
	"mimo-v2.6-pro":        {defaultEffort: "high"},
	"deepseek-v4-flash":    {defaultEffort: "high"},
	"fast-model":           {defaultEffort: "medium"},
	"balanced-model":       {defaultEffort: "medium"},
	"deep-model":           {defaultEffort: "medium"},
	"deepseek-v3-2-volc":   {defaultEffort: "medium"},
	"glm-4.6v":             {defaultEffort: "medium"},
	"hunyuan-2.0-thinking": {defaultEffort: "medium"},
	"kimi-k2-thinking":     {defaultEffort: "medium"},
	"kimi-k2.5":            {defaultEffort: "medium"},
	"minimax-m2.5":         {defaultEffort: "medium"},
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
