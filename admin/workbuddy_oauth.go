package admin

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/security"
	"github.com/gin-gonic/gin"
)

// WorkBuddy 设备授权添加账号。
//
// 两步接口，供前端「授权链接」方式添加：
//
//	POST /accounts/workbuddy/oauth/start  → {session_id, auth_url}
//	POST /accounts/workbuddy/oauth/poll   → {status: pending|ok, ...}
//
// 为什么用 session_id 而不是让前端直接回传 state：state 是上游签发的授权凭据，
// 前端不需要看见它；服务端保存 state+realm 的绑定关系，顺便保证「申请与轮询
// 必须是同一次会话」，避免用户串了多个浏览器标签的 state。

const (
	// workBuddyOAuthSessionTTL 是一次授权会话的有效期。用户从打开链接到登录完成
	// 通常几十秒，留 15 分钟覆盖中途输密码/验证码的场景。
	workBuddyOAuthSessionTTL = 15 * time.Minute
	// workBuddyOAuthPollTimeout 是单次轮询请求与上游交互的超时。
	workBuddyOAuthPollTimeout = 20 * time.Second
)

// workBuddyOAuthSession 保存一次授权会话的上游 state。
type workBuddyOAuthSession struct {
	state     string
	realm     string
	proxyURL  string
	createdAt time.Time
}

var (
	workBuddyOAuthMu       sync.Mutex
	workBuddyOAuthSessions = map[string]*workBuddyOAuthSession{}
)

// workBuddySessionID 生成一次授权会话的本地标识（16 字节 hex）。
// 复用 oauthRandomHex：同包已有 CSPRNG 封装，不重复造。
func workBuddySessionID() (string, error) {
	return oauthRandomHex(16)
}

// pruneWorkBuddyOAuthSessionsLocked 清掉过期会话。调用方需持有 workBuddyOAuthMu。
func pruneWorkBuddyOAuthSessionsLocked(now time.Time) {
	for id, session := range workBuddyOAuthSessions {
		if now.Sub(session.createdAt) > workBuddyOAuthSessionTTL {
			delete(workBuddyOAuthSessions, id)
		}
	}
}

// StartWorkBuddyOAuth 申请授权链接：用户拿 auth_url 去浏览器登录。
// POST /accounts/workbuddy/oauth/start  body {realm, proxy_url}
func (h *Handler) StartWorkBuddyOAuth(c *gin.Context) {
	var req struct {
		Realm    string `json:"realm"`
		ProxyURL string `json:"proxy_url"`
	}
	_ = c.ShouldBindJSON(&req)

	realm := auth.NormalizeWorkBuddyRealm(req.Realm)
	proxyURL := security.SanitizeInput(strings.TrimSpace(req.ProxyURL))
	if err := security.ValidateProxyURL(proxyURL); err != nil {
		writeError(c, http.StatusBadRequest, "代理URL无效")
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()
	state, err := auth.StartWorkBuddyAuth(ctx, realm, proxyURL)
	if err != nil {
		writeError(c, http.StatusBadGateway, "申请授权链接失败: "+err.Error())
		return
	}

	sessionID, err := workBuddySessionID()
	if err != nil {
		writeError(c, http.StatusInternalServerError, "生成会话 ID 失败")
		return
	}

	now := time.Now()
	workBuddyOAuthMu.Lock()
	pruneWorkBuddyOAuthSessionsLocked(now)
	workBuddyOAuthSessions[sessionID] = &workBuddyOAuthSession{
		state:     state.State,
		realm:     state.Realm,
		proxyURL:  proxyURL,
		createdAt: now,
	}
	workBuddyOAuthMu.Unlock()

	security.SecurityAuditLog("WORKBUDDY_OAUTH_START", fmt.Sprintf("realm=%s ip=%s", realm, c.ClientIP()))
	c.JSON(http.StatusOK, gin.H{
		"session_id": sessionID,
		"auth_url":   state.AuthURL,
		"realm":      state.Realm,
		"expires_in": int(workBuddyOAuthSessionTTL.Seconds()),
	})
}

// PollWorkBuddyOAuth 轮询授权结果。用户未完成登录时返回 status=pending（200），
// 完成后直接落库建号并返回账号信息。
// POST /accounts/workbuddy/oauth/poll  body {session_id, name, proxy_url}
func (h *Handler) PollWorkBuddyOAuth(c *gin.Context) {
	var req struct {
		SessionID string `json:"session_id"`
		Name      string `json:"name"`
		ProxyURL  string `json:"proxy_url"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" {
		writeError(c, http.StatusBadRequest, "session_id 不能为空")
		return
	}

	now := time.Now()
	workBuddyOAuthMu.Lock()
	pruneWorkBuddyOAuthSessionsLocked(now)
	session, ok := workBuddyOAuthSessions[sessionID]
	workBuddyOAuthMu.Unlock()
	if !ok {
		writeError(c, http.StatusNotFound, "授权会话不存在或已过期，请重新获取授权链接")
		return
	}

	// 轮询阶段允许用户覆盖代理（首步可能还没确定用哪个代理）。
	proxyURL := session.proxyURL
	if override := security.SanitizeInput(strings.TrimSpace(req.ProxyURL)); override != "" {
		if err := security.ValidateProxyURL(override); err != nil {
			writeError(c, http.StatusBadRequest, "代理URL无效")
			return
		}
		proxyURL = override
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), workBuddyOAuthPollTimeout)
	defer cancel()
	result, err := auth.PollWorkBuddyAuth(ctx, session.realm, session.state, proxyURL)
	if err != nil {
		if err == auth.ErrWorkBuddyAuthPending {
			// 未完成登录：200 + pending，前端继续轮询。
			c.JSON(http.StatusOK, gin.H{"status": "pending", "message": "等待浏览器完成登录"})
			return
		}
		writeError(c, http.StatusBadGateway, "授权失败: "+err.Error())
		return
	}

	if result.UID == "" {
		writeError(c, http.StatusBadGateway, "授权成功但上游未返回账号 UID，请重试")
		return
	}

	account, err := h.persistWorkBuddyAccount(c.Request.Context(), workBuddyAccountRequest{
		Name:         strings.TrimSpace(req.Name),
		UID:          result.UID,
		AccessToken:  result.AccessToken,
		RefreshToken: result.RefreshToken,
		ExpiresAt:    result.ExpiresAt.UTC().Format(time.RFC3339),
		Realm:        result.Realm,
		Nickname:     result.Nickname,
		EnterpriseID: result.EnterpriseID,
		ProxyURL:     proxyURL,
	})
	if err != nil {
		writeError(c, http.StatusInternalServerError, "保存账号失败: "+err.Error())
		return
	}

	// 会话一次性：用掉即删，避免同一 state 被重复兑换。
	workBuddyOAuthMu.Lock()
	delete(workBuddyOAuthSessions, sessionID)
	workBuddyOAuthMu.Unlock()

	security.SecurityAuditLog("WORKBUDDY_OAUTH_ADDED", fmt.Sprintf(
		"account_id=%d uid=%s realm=%s ip=%s", account.ID(), result.UID, result.Realm, c.ClientIP()))
	c.JSON(http.StatusOK, gin.H{
		"status":     "ok",
		"id":         account.ID(),
		"uid":        result.UID,
		"nickname":   result.Nickname,
		"realm":      result.Realm,
		"expires_at": result.ExpiresAt.UTC().Format(time.RFC3339),
	})
}
