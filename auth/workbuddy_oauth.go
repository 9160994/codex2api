package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// WorkBuddy 设备授权登录（OAuth）。
//
// 上游是「服务端签发 state → 浏览器登录 → 轮询换 token」的设备流，无 PKCE：
//
//	POST {base}/v2/plugin/auth/state?platform=CLI   body {}
//	     → {state, authUrl}
//	GET  {base}/v2/plugin/auth/token?state=<state>
//	     → {accessToken, refreshToken, expiresIn}（未完成登录时 code!=0）
//	GET  {base}/v2/plugin/login/account?state=<state>  （Bearer accessToken）
//	     → {uid, nickname, enterpriseId...}
//
// realm 决定 base 与 Origin/Referer：cn → copilot.tencent.com / codebuddy.cn；
// global → www.workbuddy.ai（base 与 Origin 同域）。混域调用会被上游拒绝，
// 因此 state 与 realm 必须成对保存，回填时校验一致。

const (
	// WorkBuddyAuthStatePath 申请授权 state 与 authUrl 的路径。
	WorkBuddyAuthStatePath = "/v2/plugin/auth/state"
	// WorkBuddyAuthTokenPath 用 state 换取 token 的路径。
	WorkBuddyAuthTokenPath = "/v2/plugin/auth/token"
	// WorkBuddyLoginAccountPath 用 access token 拉取账号档案的路径。
	WorkBuddyLoginAccountPath = "/v2/plugin/login/account"

	// WorkBuddyCheckinDateCredentialKey 见 admin 侧；这里不复用，避免跨包耦合。

	// workBuddyAuthPlatform 是上游要求的客户端平台标识。
	workBuddyAuthPlatform = "CLI"
)

// WorkBuddyAuthState 是一次设备授权的起始信息。
type WorkBuddyAuthState struct {
	// State 是上游签发的授权会话标识，轮询时回传。
	State string
	// AuthURL 是用户在浏览器里打开的登录链接。
	AuthURL string
	// Realm 是该 state 所属域，回填时必须一致。
	Realm string
}

// WorkBuddyLoginResult 是设备授权成功后拿到的账号凭据与档案。
type WorkBuddyLoginResult struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time
	UID          string
	Nickname     string
	EnterpriseID string
	Realm        string
}

// workBuddyAuthOrigin 返回该 realm 对应的 Origin/Referer。
func workBuddyAuthOrigin(realm string) string {
	if NormalizeWorkBuddyRealm(realm) == WorkBuddyRealmGlobal {
		return WorkBuddyOriginGlobal
	}
	return WorkBuddyOriginCN
}

// workBuddyAuthBaseOverride 仅供测试把授权端点指向 httptest 服务器。
// 生产路径始终为空，base 由 realm 决定。
var workBuddyAuthBaseOverride string

// workBuddyAuthBase 返回该 realm 的授权端点 base。
func workBuddyAuthBase(realm string) string {
	if workBuddyAuthBaseOverride != "" {
		return workBuddyAuthBaseOverride
	}
	if NormalizeWorkBuddyRealm(realm) == WorkBuddyRealmGlobal {
		return WorkBuddyBaseURLGlobal
	}
	return WorkBuddyBaseURLCN
}

// workBuddyAuthHeaders 设置授权族端点要求的通用头。
//
// 这几个头是上游「非浏览器客户端」校验的一部分：缺 Origin/Referer 会被判
// 非法调用（与 chat 路径同源的风控口径）。
func workBuddyAuthHeaders(req *http.Request, realm string) {
	origin := workBuddyAuthOrigin(realm)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Origin", origin)
	req.Header.Set("Referer", origin+"/")
	req.Header.Set("User-Agent", WorkBuddyDefaultUserAgent)
}

// workBuddyAuthEnvelope 是上游统一的 {code,msg,data} 信封。
type workBuddyAuthEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// doWorkBuddyAuthJSON 发一次授权族请求并解信封。
func doWorkBuddyAuthJSON(ctx context.Context, client *http.Client, method, url, realm string, body []byte, bearer string) (json.RawMessage, int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, 0, err
	}
	workBuddyAuthHeaders(req, realm)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, resp.StatusCode, fmt.Errorf("workbuddy 授权接口 http %d: %s", resp.StatusCode, truncateForError(raw))
	}
	var env workBuddyAuthEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("workbuddy 授权响应解析失败: %w (body: %s)", err, truncateForError(raw))
	}
	if env.Code != 0 {
		return nil, resp.StatusCode, fmt.Errorf("workbuddy 授权失败: code=%d msg=%s", env.Code, env.Msg)
	}
	return env.Data, resp.StatusCode, nil
}

// StartWorkBuddyAuth 申请一次设备授权，返回 state 与用户需要打开的授权链接。
//
// proxyURL 为空表示直连；填了则整个授权流程（含后续轮询）都走该代理。
func StartWorkBuddyAuth(ctx context.Context, realm, proxyURL string) (WorkBuddyAuthState, error) {
	normalized := NormalizeWorkBuddyRealm(realm)
	base := workBuddyAuthBase(normalized)
	client, err := NewWorkBuddyHTTPClient(proxyURL, 30*time.Second)
	if err != nil {
		return WorkBuddyAuthState{}, err
	}
	data, _, err := doWorkBuddyAuthJSON(ctx, client, http.MethodPost,
		base+WorkBuddyAuthStatePath+"?platform="+workBuddyAuthPlatform, normalized,
		[]byte("{}"), "")
	if err != nil {
		return WorkBuddyAuthState{}, err
	}
	var payload struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return WorkBuddyAuthState{}, fmt.Errorf("workbuddy 授权响应解析失败: %w", err)
	}
	if strings.TrimSpace(payload.State) == "" || strings.TrimSpace(payload.AuthURL) == "" {
		return WorkBuddyAuthState{}, fmt.Errorf("workbuddy 授权响应缺少 state 或 authUrl")
	}
	return WorkBuddyAuthState{
		State:   strings.TrimSpace(payload.State),
		AuthURL: strings.TrimSpace(payload.AuthURL),
		Realm:   normalized,
	}, nil
}

// ErrWorkBuddyAuthPending 表示用户还没在浏览器里完成登录（轮询未就绪）。
var ErrWorkBuddyAuthPending = fmt.Errorf("workbuddy: 尚未完成授权登录")

// PollWorkBuddyAuth 用 state 换取 token；用户未完成登录时返回 ErrWorkBuddyAuthPending。
//
// 返回的 WorkBuddyLoginResult 已尽量补齐 uid/nickname：档案接口失败不影响
// token 的可用性（后续可用 refresh token 重新拉取），因此档案缺失只记空值。
func PollWorkBuddyAuth(ctx context.Context, realm, state, proxyURL string) (WorkBuddyLoginResult, error) {
	normalized := NormalizeWorkBuddyRealm(realm)
	state = strings.TrimSpace(state)
	if state == "" {
		return WorkBuddyLoginResult{}, fmt.Errorf("workbuddy: state 不能为空")
	}
	base := workBuddyAuthBase(normalized)
	client, err := NewWorkBuddyHTTPClient(proxyURL, 30*time.Second)
	if err != nil {
		return WorkBuddyLoginResult{}, err
	}

	data, _, err := doWorkBuddyAuthJSON(ctx, client, http.MethodGet,
		base+WorkBuddyAuthTokenPath+"?state="+state, normalized, nil, "")
	if err != nil {
		// 未完成登录时上游回业务错误（code!=0）。把它映射成「pending」而不是
		// 硬失败，前端才能区分「继续等」与「真的出错」。
		if isWorkBuddyAuthPendingError(err) {
			return WorkBuddyLoginResult{}, ErrWorkBuddyAuthPending
		}
		return WorkBuddyLoginResult{}, err
	}

	var token struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &token); err != nil {
			return WorkBuddyLoginResult{}, fmt.Errorf("workbuddy token 响应解析失败: %w", err)
		}
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return WorkBuddyLoginResult{}, fmt.Errorf("workbuddy token 响应缺少 accessToken")
	}
	expiresIn := token.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	result := WorkBuddyLoginResult{
		AccessToken:  strings.TrimSpace(token.AccessToken),
		RefreshToken: strings.TrimSpace(token.RefreshToken),
		ExpiresAt:    time.Now().Add(time.Duration(expiresIn) * time.Second),
		Realm:        normalized,
	}

	// 档案接口失败不阻断：token 已经拿到，uid 缺失时由调用方按需补。
	if accountData, _, acctErr := doWorkBuddyAuthJSON(ctx, client, http.MethodGet,
		base+WorkBuddyLoginAccountPath+"?state="+state, normalized, nil, result.AccessToken); acctErr == nil {
		var account struct {
			UID          string `json:"uid"`
			Nickname     string `json:"nickname"`
			EnterpriseID string `json:"enterpriseId"`
		}
		if json.Unmarshal(accountData, &account) == nil {
			result.UID = strings.TrimSpace(account.UID)
			result.Nickname = strings.TrimSpace(account.Nickname)
			result.EnterpriseID = strings.TrimSpace(account.EnterpriseID)
		}
	}
	return result, nil
}

// isWorkBuddyAuthPendingError 判断授权轮询错误是否为「用户还没登录完」。
//
// 实测上游未完成登录时返回 code=11217 msg=login ing（文案是「login ing...」，
// 不是标准英文），因此这里同时按 code 与文案判断：
//   - 11217 是「登录进行中」的专用业务码，最可靠
//   - 文案兜底覆盖其他 realm/版本的等价说法
func isWorkBuddyAuthPendingError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	// code 优先：11217 = 登录尚未完成。
	for _, code := range []string{"code=11217", "code=11218"} {
		if strings.Contains(msg, code) {
			return true
		}
	}
	for _, marker := range []string{
		"login ing", "logining", "未登录", "not login", "not logged",
		"unauthorized", "待授权", "未授权", "expired state", "invalid state", "state not found",
	} {
		if strings.Contains(msg, strings.ToLower(marker)) {
			return true
		}
	}
	return false
}
