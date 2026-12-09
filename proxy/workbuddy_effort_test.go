package proxy

import (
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
