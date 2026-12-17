package proxy

import (
	"strings"
	"testing"

	"github.com/codex2api/auth"
	"github.com/tidwall/gjson"
)

func newEffortTestAccount(realm string) *auth.Account {
	return &auth.Account{
		DBID:           1,
		UpstreamType:   auth.UpstreamWorkBuddy,
		WorkBuddyRealm: realm,
	}
}

// CN 面 deepseek-v4.1-flash 支持 low/high/max 三档：max 必须原样透传。
// 这是本改动的核心动机——旧实现无条件把 max 压成 high，等于永久丢掉最高档。
func TestPrepareWorkBuddyChatBodyKeepsMaxOnCNFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "max" {
		t.Fatalf("reasoning_effort = %q, want max（CN 面支持 max，不得降级）", effort)
	}
	if thinking := gjson.GetBytes(got, "thinking.type").String(); thinking != "enabled" {
		t.Fatalf("thinking.type = %q, want enabled", thinking)
	}
}

// CN 面 low 同样原样透传（旧实现只在 off/none 分支改 low，low 会透传；显式锁定行为）。
func TestPrepareWorkBuddyChatBodyKeepsLowOnCNFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "low" {
		t.Fatalf("reasoning_effort = %q, want low", effort)
	}
}

// CN 面 high 原样透传。
func TestPrepareWorkBuddyChatBodyKeepsHighOnCNFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
		t.Fatalf("reasoning_effort = %q, want high", effort)
	}
}

// global 面 deepseek-v4.1-flash 只有 high：max 必须降级，否则上游 400。
// 这是旧实现的正确部分，改动后必须零回归。
func TestPrepareWorkBuddyChatBodyDowngradesMaxOnGlobalFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmGlobal)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
		t.Fatalf("reasoning_effort = %q, want high（global 面只认 high）", effort)
	}
}

// global 面 low 也要降级到 high：支持档全部高于请求档时取最低支持档。
func TestPrepareWorkBuddyChatBodyFloorsLowOnGlobalFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmGlobal)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
		t.Fatalf("reasoning_effort = %q, want high（global 面仅 high，low 需上抬）", effort)
	}
}

// off/none 这类「关思考」写法在 CN 面要落到表内最低档 low（旧行为保留）。
func TestPrepareWorkBuddyChatBodyMapsOffToLowOnCNFlash(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "low" {
		t.Fatalf("reasoning_effort = %q, want low", effort)
	}
}

// 未知模型不得瞎猜：查表失败一律原样透传（猜错会直接 400）。
func TestPrepareWorkBuddyChatBodyPassesThroughUnknownModel(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"some-unknown-model","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "max" {
		t.Fatalf("reasoning_effort = %q, want max（未知模型应原样透传）", effort)
	}
}

// 未携带 reasoning_effort 时：deepseek 系必须补默认档 high（否则上游按不思考应答）。
func TestPrepareWorkBuddyChatBodyInjectsDefaultEffort(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"deepseek-v4.1-flash","messages":[{"role":"user","content":"hi"}]}`)

	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
		t.Fatalf("reasoning_effort = %q, want high（表内 defaultEffort）", effort)
	}
}

// 非 deepseek 模型不注入 thinking / effort，保持原样。
func TestPrepareWorkBuddyChatBodyLeavesNonDeepSeekUntouched(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	body := []byte(`{"model":"glm-5.3","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)

	got := prepareWorkBuddyChatBody(body, account)
	if thinking := gjson.GetBytes(got, "thinking"); thinking.Exists() {
		t.Fatalf("thinking = %s, want 不存在（非 deepseek 模型不注入）", thinking.Raw)
	}
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "max" {
		t.Fatalf("reasoning_effort = %q, want max（glm-5.3 支持 max）", effort)
	}
}

// effort 表按 realm 分表的单元校验：同名模型两边档位不同，绝不能混用。
func TestWorkBuddyEffortCapForSplitsByRealm(t *testing.T) {
	cn, ok := workBuddyEffortCapFor(newEffortTestAccount(auth.WorkBuddyRealmCN), "deepseek-v4.1-flash")
	if !ok {
		t.Fatal("CN 面应命中 deepseek-v4.1-flash 档位表")
	}
	if len(cn.efforts) != 3 {
		t.Fatalf("CN 面档位 = %v, want 三档 low/high/max", cn.efforts)
	}

	global, ok := workBuddyEffortCapFor(newEffortTestAccount(auth.WorkBuddyRealmGlobal), "deepseek-v4.1-flash")
	if !ok {
		t.Fatal("global 面应命中 deepseek-v4.1-flash 档位表")
	}
	if len(global.efforts) != 1 || global.efforts[0] != "high" {
		t.Fatalf("global 面档位 = %v, want 仅 high", global.efforts)
	}
}

// —— 以下为「按线上目录重建 CN 表」后的回归 ——

// minimax-m4 是本次重建新增的条目：目录 supportedEfforts = low/medium/high/xhigh/max。
// 支持的档位必须原样透传（max/xhigh 不能再被压成 high），ultra 归一到 xhigh，
// none/off/minimal 落到最低支持档 low（目录 canDisableThinking=false）。
func TestPrepareWorkBuddyChatBodyNormalizesMinimaxM4(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	cases := []struct{ requested, want string }{
		{"low", "low"},
		{"medium", "medium"},
		{"high", "high"},
		{"xhigh", "xhigh"},
		{"max", "max"},
		{"ultra", "xhigh"},
		{"x-high", "xhigh"},
		{"minimal", "low"},
		{"none", "low"},
		{"off", "low"},
	}
	for _, c := range cases {
		body := []byte(`{"model":"minimax-m4","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"` + c.requested + `"}`)
		got := prepareWorkBuddyChatBody(body, account)
		if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != c.want {
			t.Fatalf("minimax-m4 reasoning_effort %q -> %q, want %q", c.requested, effort, c.want)
		}
	}
}

// step-5 目录只有 low/medium/high：max/xhigh 必须降到 high，不能原样发出去。
func TestPrepareWorkBuddyChatBodyDowngradesStep5(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	cases := []struct{ requested, want string }{
		{"low", "low"},
		{"medium", "medium"},
		{"high", "high"},
		{"xhigh", "high"},
		{"max", "high"},
		{"none", "low"},
	}
	for _, c := range cases {
		body := []byte(`{"model":"step-5","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"` + c.requested + `"}`)
		got := prepareWorkBuddyChatBody(body, account)
		if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != c.want {
			t.Fatalf("step-5 reasoning_effort %q -> %q, want %q", c.requested, effort, c.want)
		}
	}
}

// hy4 家族目录只有 high 一档：任何档位都收敛到 high（含 low/none 这类低于支持档的请求）。
func TestPrepareWorkBuddyChatBodyConvergesHy4ToHigh(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	for _, model := range []string{"hy4std", "hy4flash", "hy4flash-free", "hy4-preview-x"} {
		for _, requested := range []string{"low", "high", "max", "none"} {
			body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"` + requested + `"}`)
			got := prepareWorkBuddyChatBody(body, account)
			if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
				t.Fatalf("%s reasoning_effort %q -> %q, want high", model, requested, effort)
			}
		}
	}
}

// deepseek-v4-pro 目录是 high/xhigh（不再是旧表的 low/high/xhigh）：
// low 上抬到最低支持档 high，max 降到 xhigh。
func TestPrepareWorkBuddyChatBodyNormalizesDeepSeekV4Pro(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	cases := []struct{ requested, want string }{
		{"high", "high"},
		{"xhigh", "xhigh"},
		{"max", "xhigh"},
		{"low", "high"},
		{"none", "high"},
	}
	for _, c := range cases {
		body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"` + c.requested + `"}`)
		got := prepareWorkBuddyChatBody(body, account)
		if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != c.want {
			t.Fatalf("deepseek-v4-pro reasoning_effort %q -> %q, want %q", c.requested, effort, c.want)
		}
	}
}

// 目录只给固定 effort（没有 supportedEfforts）的 deepseek 系：显式档位一律原样透传，
// 只有「没带档位」时才按目录补固定档（deepseek-v4-flash=high、deepseek-v3-2-volc=medium）。
func TestPrepareWorkBuddyChatBodyKeepsFixedEffortModels(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)

	body := []byte(`{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)
	if effort := gjson.GetBytes(prepareWorkBuddyChatBody(body, account), "reasoning_effort").String(); effort != "max" {
		t.Fatalf("deepseek-v4-flash 显式 max -> %q, want max（无 supportedEfforts 不收敛）", effort)
	}

	body = []byte(`{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}]}`)
	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "high" {
		t.Fatalf("deepseek-v4-flash 缺省档 = %q, want high（目录固定 effort）", effort)
	}
	if thinking := gjson.GetBytes(got, "thinking.type").String(); thinking != "enabled" {
		t.Fatalf("deepseek-v4-flash thinking.type = %q, want enabled", thinking)
	}

	body = []byte(`{"model":"deepseek-v3-2-volc","messages":[{"role":"user","content":"hi"}]}`)
	if effort := gjson.GetBytes(prepareWorkBuddyChatBody(body, account), "reasoning_effort").String(); effort != "medium" {
		t.Fatalf("deepseek-v3-2-volc 缺省档 = %q, want medium（目录固定 effort）", effort)
	}

	body = []byte(`{"model":"deepseek-v3-2-volc","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"}`)
	if effort := gjson.GetBytes(prepareWorkBuddyChatBody(body, account), "reasoning_effort").String(); effort != "none" {
		t.Fatalf("deepseek-v3-2-volc 显式 none -> %q, want none（原样透传）", effort)
	}
}

// 非 deepseek 的固定 effort 模型（kimi-k2.5 等）：显式档位透传，缺省也不注入任何档位。
func TestPrepareWorkBuddyChatBodyLeavesFixedEffortNonDeepSeekUntouched(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)

	body := []byte(`{"model":"kimi-k2.5","messages":[{"role":"user","content":"hi"}],"reasoning_effort":"max"}`)
	got := prepareWorkBuddyChatBody(body, account)
	if effort := gjson.GetBytes(got, "reasoning_effort").String(); effort != "max" {
		t.Fatalf("kimi-k2.5 reasoning_effort = %q, want max（原样透传）", effort)
	}
	if thinking := gjson.GetBytes(got, "thinking"); thinking.Exists() {
		t.Fatalf("kimi-k2.5 thinking = %s, want 不存在", thinking.Raw)
	}

	body = []byte(`{"model":"kimi-k2.5","messages":[{"role":"user","content":"hi"}]}`)
	got = prepareWorkBuddyChatBody(body, account)
	if gjson.GetBytes(got, "reasoning_effort").Exists() {
		t.Fatalf("kimi-k2.5 缺省档不应注入：%s", gjson.GetBytes(got, "reasoning_effort").Raw)
	}
}

// 已下线的模型与目录别名不再入表：查表失败一律原样透传，不猜、不压。
func TestWorkBuddyEffortCapForDropsOfflineModelsAndAliases(t *testing.T) {
	account := newEffortTestAccount(auth.WorkBuddyRealmCN)
	for _, model := range []string{
		"minimax-m3", "glm-5.1", "glm-5v-turbo", "kimi-k2.7", "kimi-k2.6",
		"hy3", "hy3-x", "hy4-preview",
		"hy4free", "hy4flash-dev", "step-5-preview",
	} {
		if _, ok := workBuddyEffortCapFor(account, model); ok {
			t.Fatalf("%s 不应再出现在 CN 档位表（线上目录已无此 ID / 只是别名）", model)
		}
	}
}

// 表完整性：CN 表规模与线上目录对齐，且 efforts 里的档位名必须是已知档位。
func TestWorkBuddyCNEffortTableMatchesCatalog(t *testing.T) {
	if len(workBuddyCNEffortTable) != 30 {
		t.Fatalf("CN 表条目数 = %d, want 30（18 个 supportedEfforts + 12 个固定 effort）", len(workBuddyCNEffortTable))
	}
	withEfforts := 0
	for model, cap := range workBuddyCNEffortTable {
		for _, effort := range cap.efforts {
			if _, ok := workBuddyReasoningEffortRank[strings.ToLower(strings.TrimSpace(effort))]; !ok {
				t.Fatalf("%s 的档位 %q 不在已知档位表里", model, effort)
			}
		}
		if len(cap.efforts) > 0 {
			withEfforts++
			if cap.defaultEffort == "" {
				t.Fatalf("%s 有 supportedEfforts 却没写 defaultEffort", model)
			}
		}
	}
	if withEfforts != 18 {
		t.Fatalf("带 supportedEfforts 的条目数 = %d, want 18", withEfforts)
	}
}
