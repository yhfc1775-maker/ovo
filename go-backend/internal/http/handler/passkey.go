package handler

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"go-backend/internal/config"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go-backend/internal/auth"
	"go-backend/internal/http/response"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const passkeyTTL = 2 * time.Minute

type passkeyCeremony struct {
	userID       int64
	kind         string
	origin       string
	session      webauthn.SessionData
	verifiedUser *model.User // immutable password-proof snapshot from register/begin
}

type passkeyUser struct {
	id             int64
	name           string
	watermark      int64
	credentials    []webauthn.Credential
	credentialJSON map[string]string // exact snapshots used by the WebAuthn verifier
}

func (u passkeyUser) WebAuthnID() []byte {
	id := make([]byte, 8)
	binary.BigEndian.PutUint64(id, uint64(u.id))
	return id
}
func (u passkeyUser) WebAuthnName() string                       { return u.name }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.name }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

func passkeyConfig() (*webauthn.WebAuthn, string) {
	raw := strings.TrimSpace(config.Getenv("OVO_WEBAUTHN_ORIGIN"))
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, ""
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, " /\\") || (u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1"))) {
		return nil, ""
	}
	origin := u.Scheme + "://" + u.Host
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                   host,
		RPDisplayName:          "OVO",
		RPOrigins:              []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired, ResidentKey: protocol.ResidentKeyRequirementRequired},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: passkeyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: passkeyTTL},
		},
	})
	if err != nil {
		return nil, ""
	}
	return wa, origin
}

func (h *Handler) passkeyStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	wa, _ := passkeyConfig()
	response.WriteJSON(w, response.OK(map[string]bool{"enabled": wa != nil}))
}

func (h *Handler) putPasskeyCeremony(c passkeyCeremony) (string, bool) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", false
	}
	id := base64.RawURLEncoding.EncodeToString(buf)
	h.passkeyMu.Lock()
	defer h.passkeyMu.Unlock()
	for k, v := range h.passkeyPending {
		if time.Now().After(v.session.Expires) {
			delete(h.passkeyPending, k)
		}
	}
	if len(h.passkeyPending) >= 1000 {
		return "", false
	}
	h.passkeyPending[id] = c
	return id, true
}

func (h *Handler) takePasskeyCeremony(id, kind, origin string, userID int64) (passkeyCeremony, bool) {
	h.passkeyMu.Lock()
	c, ok := h.passkeyPending[id]
	delete(h.passkeyPending, id)
	h.passkeyMu.Unlock()
	if !ok || c.kind != kind || c.origin != origin || c.userID != userID || time.Now().After(c.session.Expires) {
		return passkeyCeremony{}, false
	}
	return c, true
}

func (h *Handler) takePasskeyLoginCeremony(id, origin string) (passkeyCeremony, bool) {
	h.passkeyMu.Lock()
	c, ok := h.passkeyPending[id]
	delete(h.passkeyPending, id)
	h.passkeyMu.Unlock()
	if !ok || c.kind != "login-discoverable" || c.origin != origin || time.Now().After(c.session.Expires) {
		return passkeyCeremony{}, false
	}
	return c, true
}

func (h *Handler) loadPasskeyUser(userID int64) (passkeyUser, error) {
	user, err := h.repo.GetUserByID(userID)
	if err != nil || user == nil || user.Status != 1 {
		return passkeyUser{}, errInvalidPasskey
	}
	rows, err := h.repo.ListPasskeys(userID)
	if err != nil {
		return passkeyUser{}, err
	}
	u := passkeyUser{id: user.ID, name: user.User, watermark: max(user.PasswordChangedAt, user.TokensRevokedBefore), credentialJSON: make(map[string]string, len(rows))}
	for _, row := range rows {
		var credential webauthn.Credential
		if err := json.Unmarshal([]byte(row.CredentialJSON), &credential); err != nil {
			return passkeyUser{}, err
		}
		u.credentials = append(u.credentials, credential)
		u.credentialJSON[row.ID] = row.CredentialJSON
	}
	return u, nil
}

var errInvalidPasskey = &passkeyError{}

type passkeyError struct{}

func (*passkeyError) Error() string { return "invalid passkey user" }

func passkeyBody(r *http.Request, out interface{}) bool {
	return json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64*1024)).Decode(out) == nil
}

func (h *Handler) passkeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// F-069：注册侧与登录侧同一 IP 限流。challenge 池（1000 槽）注册/
	// 登录共用，register/begin 此前无限流，已登录用户可灌满池子让所有人
	// 无法新建挑战（K-005 当年只补了登录侧，属修 A 漏 B）。
	if !h.checkLoginRateLimit(w, r) {
		return
	}
	wa, origin := passkeyConfig()
	if wa == nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥未配置"))
		return
	}
	userID, err := userIDFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "未登录或token已过期"))
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if !passkeyBody(r, &req) {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	user, err := h.repo.GetUserByID(userID)
	if err != nil || user == nil || user.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("账号不可用"))
		return
	}
	if ok, _ := security.VerifyPassword(user.Pwd, req.Password); !ok {
		response.WriteJSON(w, response.ErrDefault("当前密码错误"))
		return
	}
	u, err := h.loadPasskeyUser(userID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("无法读取通行证密钥"))
		return
	}
	options, session, err := wa.BeginRegistration(u, webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("无法创建通行证密钥挑战"))
		return
	}
	id, ok := h.putPasskeyCeremony(passkeyCeremony{userID: userID, kind: "register", origin: origin, session: *session, verifiedUser: user})
	if !ok {
		response.WriteJSON(w, response.ErrDefault("无法创建通行证密钥挑战"))
		return
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{"sessionId": id, "options": options}))
}

type passkeyFinishRequest struct {
	SessionID  string          `json:"sessionId"`
	Credential json.RawMessage `json:"credential"`
	Name       string          `json:"name"`
}

func (h *Handler) passkeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// F-069：finish 同样先过限流，与登录侧口径一致，防重放洪水。
	if !h.checkLoginRateLimit(w, r) {
		return
	}
	wa, origin := passkeyConfig()
	if wa == nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥未配置"))
		return
	}
	userID, err := userIDFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "未登录或token已过期"))
		return
	}
	var req passkeyFinishRequest
	if !passkeyBody(r, &req) {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	pending, ok := h.takePasskeyCeremony(req.SessionID, "register", origin, userID)
	if !ok || pending.verifiedUser == nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥挑战已过期"))
		return
	}
	u, err := h.loadPasskeyUser(userID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("账号不可用"))
		return
	}
	credential, err := wa.FinishRegistration(u, pending.session, credentialRequest(r, req.Credential))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥验证失败"))
		return
	}
	credentialJSON, err := json.Marshal(credential)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥保存失败"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if len([]rune(name)) > 100 {
		name = string([]rune(name)[:100])
	}
	if name == "" {
		name = "Passkey"
	}
	err = h.repo.CreatePasskeyIfCurrent(&model.Passkey{ID: base64.RawURLEncoding.EncodeToString(credential.ID), UserID: userID, Name: name, CredentialJSON: string(credentialJSON), CreatedAt: time.Now().UnixMilli()}, pending.verifiedUser)
	if err != nil {
		if errors.Is(err, repo.ErrUserAuthChanged) {
			response.WriteJSON(w, response.Err(401, "账号状态已变更，请重新登录"))
			return
		}
		response.WriteJSON(w, response.ErrDefault("通行证密钥保存失败"))
		return
	}
	response.WriteJSON(w, response.OK(nil))
}

func credentialRequest(original *http.Request, body []byte) *http.Request {
	r := original.Clone(original.Context())
	r.Body = http.NoBody
	if len(body) > 0 {
		r.Body = ioNopCloser{bytes.NewReader(body)}
	}
	return r
}

type ioNopCloser struct{ *bytes.Reader }

func (ioNopCloser) Close() error { return nil }

func (h *Handler) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// K-005/O11-P2-1：通行证密钥挑战池（1000 槽位）曾无任何限流，
	// 攻击者约 8.3 req/s 即可填满导致合法用户无法创建挑战。
	// 复用密码登录的 IP 维度限流（10/min），未达到挑战创建阶段前即拦。
	if !h.checkLoginRateLimit(w, r) {
		return
	}
	wa, origin := passkeyConfig()
	if wa == nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥未配置"))
		return
	}
	var req struct {
		Username string `json:"username"`
	}
	if !passkeyBody(r, &req) || strings.TrimSpace(req.Username) != "" {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	options, session, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("无法创建通行证密钥挑战"))
		return
	}
	id, ok := h.putPasskeyCeremony(passkeyCeremony{kind: "login-discoverable", origin: origin, session: *session})
	if !ok {
		response.WriteJSON(w, response.ErrDefault("无法创建通行证密钥挑战"))
		return
	}
	response.WriteJSON(w, response.OK(map[string]interface{}{"sessionId": id, "options": options}))
}

func (h *Handler) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// K-005：finish 侧同样走 IP 维度限流（与 begin 一致），防凭证猜测洪水。
	if !h.checkLoginRateLimit(w, r) {
		return
	}
	wa, origin := passkeyConfig()
	if wa == nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥未配置"))
		return
	}
	var req passkeyFinishRequest
	if !passkeyBody(r, &req) {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	pending, ok := h.takePasskeyLoginCeremony(req.SessionID, origin)
	if !ok {
		response.WriteJSON(w, response.ErrDefault("通行证密钥挑战已过期"))
		return
	}
	observedAt := time.Now()
	resolved, credential, err := wa.FinishPasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		// The credential ID determines ownership. A supplied userHandle cannot select another account.
		if len(rawID) == 0 || len(userHandle) != 8 {
			return nil, errInvalidPasskey
		}
		row, lookupErr := h.repo.GetPasskeyByID(base64.RawURLEncoding.EncodeToString(rawID))
		if lookupErr != nil || row == nil {
			return nil, errInvalidPasskey
		}
		owner, loadErr := h.loadPasskeyUser(row.UserID)
		if loadErr != nil || !bytes.Equal(userHandle, owner.WebAuthnID()) {
			return nil, errInvalidPasskey
		}
		return owner, nil
	}, pending.session, credentialRequest(r, req.Credential))
	var u passkeyUser
	if err == nil {
		var valid bool
		u, valid = resolved.(passkeyUser)
		if !valid {
			err = errInvalidPasskey
		}
	}
	if err != nil || credential == nil || credential.Authenticator.CloneWarning {
		response.WriteJSON(w, response.ErrDefault("通行证密钥验证失败"))
		return
	}
	credentialID := base64.RawURLEncoding.EncodeToString(credential.ID)
	verifiedJSON, found := u.credentialJSON[credentialID]
	if !found {
		response.WriteJSON(w, response.ErrDefault("通行证密钥验证失败"))
		return
	}
	updated, err := json.Marshal(credential)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("通行证密钥验证失败"))
		return
	}
	ok, err = h.repo.UpdatePasskeyCredential(u.id, credentialID, verifiedJSON, string(updated), time.Now().UnixMilli())
	if err != nil || !ok {
		response.WriteJSON(w, response.ErrDefault("通行证密钥验证失败"))
		return
	}
	user, err := h.repo.GetUserByID(u.id)
	if err != nil || user == nil || user.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("账号不可用"))
		return
	}
	// B1-NEW-03：通行密钥登录与密码登录同口径——过期账号不得签发
	// token（管理员豁免）。
	if user.RoleID != 0 && user.ExpTime > 0 && user.ExpTime <= time.Now().UnixMilli() {
		response.WriteJSON(w, response.ErrDefault("账号已过期"))
		return
	}
	if max(user.PasswordChangedAt, user.TokensRevokedBefore) != u.watermark {
		response.WriteJSON(w, response.ErrDefault("账号状态已变更，请重新登录"))
		return
	}
	// M-05: 存储口令仍为默认时签发受限 token（仅允许改密）
	var token string
	requirePwdChange := isStoredDefaultPassword(user.RoleID, user.Pwd)
	// F-068：签发时刻须严格晚于 PasswordChangedAt，防同毫秒出生即失效。
	issueAt := tokenIssueTime(u.watermark, observedAt)
	if requirePwdChange {
		token, err = auth.GenerateTokenAtWithPwdChangeRequired(user.ID, user.User, user.RoleID, h.jwtSecret, issueAt)
	} else {
		token, err = auth.GenerateTokenAt(user.ID, user.User, user.RoleID, h.jwtSecret, issueAt)
	}
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("登录失败"))
		return
	}
	// R-002: requirePasswordChange 按"是否改过密码"判断，而非用户名
	// （避免已改密但保留 admin@user 用户名的管理员被误提示）
	response.WriteJSON(w, response.OK(map[string]interface{}{"token": token, "name": user.User, "role_id": user.RoleID, "requirePasswordChange": requirePwdChange}))
}

func (h *Handler) passkeyList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	userID, err := userIDFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "未登录或token已过期"))
		return
	}
	rows, err := h.repo.ListPasskeys(userID)
	if err != nil {
		response.WriteJSON(w, response.ErrDefault("获取通行证密钥失败"))
		return
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, row := range rows {
		out = append(out, map[string]interface{}{"id": row.ID, "name": row.Name, "createdAt": row.CreatedAt, "lastUsedAt": row.LastUsedAt})
	}
	response.WriteJSON(w, response.OK(out))
}

func (h *Handler) passkeyDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	// R3 B01-001：删除通行证密钥同为持 JWT 的在线密码校验面，此前
	// 无限流（猜中即证明口令正确，可转 updatePassword 接管）。与
	// passkeyRegisterBegin 同口径接入 IP 限流（10/min）。
	if !h.checkLoginRateLimit(w, r) {
		return
	}
	userID, err := userIDFromRequest(r)
	if err != nil {
		response.WriteJSON(w, response.Err(401, "未登录或token已过期"))
		return
	}
	var req struct {
		ID       string `json:"id"`
		Password string `json:"password"`
	}
	if !passkeyBody(r, &req) || req.ID == "" {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	user, err := h.repo.GetUserByID(userID)
	if err != nil || user == nil || user.Status != 1 {
		response.WriteJSON(w, response.ErrDefault("账号不可用"))
		return
	}
	if ok, _ := security.VerifyPassword(user.Pwd, req.Password); !ok {
		response.WriteJSON(w, response.ErrDefault("当前密码错误"))
		return
	}
	deleted, err := h.repo.DeletePasskeyAndRevokeSessionsIfCurrent(user, req.ID, time.Now().UnixMilli())
	if err != nil {
		if errors.Is(err, repo.ErrUserAuthChanged) {
			response.WriteJSON(w, response.Err(401, "账号状态已变更，请重新登录"))
			return
		}
		respondInternalError(w, "passkeyDelete: delete and revoke sessions", err)
		return
	}
	if !deleted {
		response.WriteJSON(w, response.ErrDefault("通行证密钥不存在"))
		return
	}
	response.WriteJSON(w, response.OK(nil))
}
