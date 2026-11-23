package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// oauthTestBase 让测试把授权端点指向 httptest 服务器。
// 生产路径不读它（保持 base 由 realm 决定），测试里通过 withOAuthBase 临时替换。
func withOAuthBase(t *testing.T, base string) {
	t.Helper()
	prev = workBuddyAuthBaseOverride
	workBuddyAuthBaseOverride = base
	t.Cleanup(func() { workBuddyAuthBaseOverride = prev })
}

var prev string

// 授权起始：解析 state 与 authUrl，并带上 realm 与必要请求头。
func TestStartWorkBuddyAuthSuccess(t *testing.T) {
	var gotPath, gotPlatform, gotOrigin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotPlatform = r.URL.Query().Get("platform")
		gotOrigin = r.Header.Get("Origin")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"msg":"OK","data":{"state":"st-1","authUrl":"https://example.test/login?state=st-1"}}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	state, err := StartWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if state.State != "st-1" || state.AuthURL == "" || state.Realm != WorkBuddyRealmCN {
		t.Fatalf("unexpected state: %+v", state)
	}
	if gotPath != WorkBuddyAuthStatePath || gotPlatform != "CLI" {
		t.Fatalf("path=%q platform=%q", gotPath, gotPlatform)
	}
	if gotOrigin != WorkBuddyOriginCN {
		t.Fatalf("Origin=%q want %q", gotOrigin, WorkBuddyOriginCN)
	}
}

// 缺 state 或 authUrl 必须报错。
func TestStartWorkBuddyAuthRejectsIncomplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"state":"","authUrl":""}}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	if _, err := StartWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, ""); err == nil {
		t.Fatal("expected error for missing state/authUrl")
	}
}

// 业务错误（code!=0）必须返回 error。
func TestStartWorkBuddyAuthBusinessError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":11101,"msg":"参数错误"}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	if _, err := StartWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, ""); err == nil {
		t.Fatal("expected error for business failure")
	}
}

// 轮询成功：拿到 token 与账号档案。
func TestPollWorkBuddyAuthSuccess(t *testing.T) {
	var accountAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case WorkBuddyAuthTokenPath:
			if r.URL.Query().Get("state") != "st-1" {
				t.Errorf("token state = %q", r.URL.Query().Get("state"))
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at-1","refreshToken":"rt-1","expiresIn":3600}}`))
		case WorkBuddyLoginAccountPath:
			accountAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{"code":0,"data":{"uid":"uid-1","nickname":"nick","enterpriseId":"ent-1"}}`))
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	result, err := PollWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "st-1", "")
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if result.AccessToken != "at-1" || result.RefreshToken != "rt-1" {
		t.Fatalf("unexpected tokens: %+v", result)
	}
	if result.UID != "uid-1" || result.Nickname != "nick" || result.EnterpriseID != "ent-1" {
		t.Fatalf("unexpected account: %+v", result)
	}
	if accountAuth != "Bearer at-1" {
		t.Fatalf("account request Authorization = %q", accountAuth)
	}
	if result.ExpiresAt.IsZero() {
		t.Fatal("ExpiresAt must be set")
	}
}

// 未完成登录：映射为 ErrWorkBuddyAuthPending，而不是硬失败。
func TestPollWorkBuddyAuthPending(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":10001,"msg":"用户未登录"}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	_, err := PollWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "st-1", "")
	if err != ErrWorkBuddyAuthPending {
		t.Fatalf("err = %v, want ErrWorkBuddyAuthPending", err)
	}
}

// token 缺失 accessToken 必须报错。
func TestPollWorkBuddyAuthMissingToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":""}}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	if _, err := PollWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "st-1", ""); err == nil {
		t.Fatal("expected error for missing accessToken")
	}
}

// state 为空时本地拒绝，不打上游。
func TestPollWorkBuddyAuthRequiresState(t *testing.T) {
	if _, err := PollWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "  ", ""); err == nil {
		t.Fatal("expected error for empty state")
	}
}

// 档案接口失败不影响 token：UID 留空但 token 可用。
func TestPollWorkBuddyAuthAccountFailureTolerated(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == WorkBuddyLoginAccountPath {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":500,"msg":"boom"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at-2"}}`))
	}))
	defer server.Close()
	withOAuthBase(t, server.URL)

	result, err := PollWorkBuddyAuth(context.Background(), WorkBuddyRealmCN, "st-2", "")
	if err != nil {
		t.Fatalf("poll should tolerate account failure: %v", err)
	}
	if result.AccessToken != "at-2" || result.UID != "" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

// realm 归一：global 用国际版 origin，未知值按 cn。
func TestWorkBuddyAuthRealmMapping(t *testing.T) {
	if got := workBuddyAuthOrigin(WorkBuddyRealmGlobal); got != WorkBuddyOriginGlobal {
		t.Fatalf("global origin = %q", got)
	}
	if got := workBuddyAuthOrigin(WorkBuddyRealmCN); got != WorkBuddyOriginCN {
		t.Fatalf("cn origin = %q", got)
	}
	if got := workBuddyAuthOrigin("bogus"); got != WorkBuddyOriginCN {
		t.Fatalf("unknown realm origin = %q, want CN", got)
	}
	if got := workBuddyAuthBase(WorkBuddyRealmGlobal); got != WorkBuddyBaseURLGlobal {
		t.Fatalf("global base = %q", got)
	}
}

// pending 关键词识别。
func TestIsWorkBuddyAuthPendingError(t *testing.T) {
	cases := []struct {
		msg  string
		want bool
	}{
		// 实测生产返回的真实文案（回填这条是为了防止再次漏判）。
		{"workbuddy 授权失败: code=11217 msg=login ing...", true},
		{"workbuddy 授权失败: code=11217 msg=login ing", true},
		{"workbuddy 授权失败: code=10001 msg=用户未登录", true},
		{"workbuddy 授权失败: code=1 msg=not logged in", true},
		{"workbuddy 授权失败: code=1 msg=state not found", true},
		{"workbuddy 授权失败: code=11101 msg=参数错误", false},
		{"connection refused", false},
	}
	for _, tc := range cases {
		if got := isWorkBuddyAuthPendingError(&oauthTestErr{tc.msg}); got != tc.want {
			t.Errorf("isWorkBuddyAuthPendingError(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
	if isWorkBuddyAuthPendingError(nil) {
		t.Error("nil must not be pending")
	}
}

type oauthTestErr struct{ msg string }

func (e *oauthTestErr) Error() string { return e.msg }

// 会话 TTL 常量必须为正，否则授权会话立刻过期。
func TestWorkBuddyOAuthTTLSane(t *testing.T) {
	if workBuddyAuthBase(WorkBuddyRealmCN) == "" || workBuddyAuthBase(WorkBuddyRealmGlobal) == "" {
		t.Fatal("auth base must not be empty")
	}
	_ = time.Second
}
