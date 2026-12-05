package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/auth"
	"go-backend/internal/http/middleware"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// B1-NEW-01 + B1-NEW-03 回归测试（ovo 2.1.40 全量审计）。
//
// B1-NEW-01：备份默认不带节点 SSH 凭据解密密钥原文（只出密文 +
// 备份内警告），管理员显式 opt-in（ExportAllIncludingKey /
// backupExport 的 includeSSHKey）才附带；无密钥备份导入时密文照
// 常落库、无法解密的行在回执中点名重录，不静默丢凭据。
//
// B1-NEW-03：过期与停用同口径——过期用户登录被拒、过期 JWT 被中间
// 件 401、过期用户改既有转发被拒；管理员豁免。既有转发过期后本身
// 继续跑、仅禁止改动，是刻意口径。

func b1SeedExpiredUser(t *testing.T, r *repo.Repository, username string, expired bool) int64 {
	return b1SeedExpiredUserAs(t, r, username, expired, 1)
}

func b1SeedExpiredUserAs(t *testing.T, r *repo.Repository, username string, expired bool, roleID int) int64 {
	t.Helper()
	hash, err := security.HashPassword("test-password-1")
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	now := time.Now().UnixMilli()
	expTime := now + 86400000
	if expired {
		expTime = now - 1000
	}
	// 种子用户的 PasswordChangedAt 取 now-1000：CreateUser 把
	// PasswordChangedAt 置为传入的 now，而 GenerateToken 的 IatMs 取
	// 签发时刻；若两者落在同一毫秒，TokenStale 会把刚签发的 token
	// 判为过期（iatMs <= 水位），测试会毫秒级抖动。留 1 秒余量。
	if _, err := r.CreateUser(username, hash, roleID, expTime, 1, 1, 100, 1, 0, now-1000); err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	var userID int64
	if err := r.DB().Raw("SELECT id FROM user WHERE user = ?", username).Row().Scan(&userID); err != nil {
		t.Fatalf("read user id %s: %v", username, err)
	}
	return userID
}

// B1-NEW-01：默认导出不带密钥原文、带警告；显式 opt-in 才带。
func TestB1New01BackupDefaultOmitsKeyOptInIncludes(t *testing.T) {
	h := setupHandlerTestRepo(t)
	r := handlerTestRepo(t, h)
	// 持密钥的面板 + 一条加密 SSH 凭据。
	c, err := security.NewAESCrypto("test-only-ssh-credential-key-0123456789")
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
	r.SetSSHCredentialKeySecret("test-only-ssh-credential-key-0123456789")
	if err := r.UpsertNodeSSHConfig(3, repo.NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "ssh-pw", PrivateKey: "ssh-private-key", Passphrase: "ssh-phrase",
		SudoMode: "sudo",
	}, 1700000000000); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}

	// 默认导出：密钥原文必须为空，密文在、警告在。
	backup, err := r.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != "" {
		t.Fatalf("default export must not carry the SSH credential key plaintext")
	}
	if len(backup.NodeSSHConfigs) != 1 || !strings.HasPrefix(backup.NodeSSHConfigs[0].Password, "enc:v1:") {
		t.Fatalf("default export must still carry ciphertext, got %+v", backup.NodeSSHConfigs)
	}
	warned := false
	for _, w := range backup.SSHCredentialWarnings {
		if strings.Contains(w, "未附带解密密钥原文") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("default export must warn that the key was omitted, warnings=%v", backup.SSHCredentialWarnings)
	}
	raw, _ := json.Marshal(backup)
	if strings.Contains(string(raw), "test-only-ssh-credential-key-0123456789") {
		t.Fatalf("default export JSON must not contain the key plaintext")
	}

	// 显式 opt-in：密钥原文在。
	backup, err = r.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAllIncludingKey: %v", err)
	}
	if backup.SSHCredentialKey != "test-only-ssh-credential-key-0123456789" {
		t.Fatalf("opt-in export must carry the key, got %q", backup.SSHCredentialKey)
	}

	// 部分导出同口径。
	partial, err := r.ExportPartial([]string{"nodes"})
	if err != nil {
		t.Fatalf("ExportPartial(nodes): %v", err)
	}
	if partial.SSHCredentialKey != "" {
		t.Fatalf("default partial export must not carry the key")
	}
	partial, err = r.ExportPartialIncludingKey([]string{"nodes"})
	if err != nil {
		t.Fatalf("ExportPartialIncludingKey(nodes): %v", err)
	}
	if partial.SSHCredentialKey != "test-only-ssh-credential-key-0123456789" {
		t.Fatalf("opt-in partial export must carry the key, got %q", partial.SSHCredentialKey)
	}

	// handler 层：backupExport 默认不带密钥、includeSSHKey=true 才带。
	callExport := func(includeKey bool) *model.BackupData {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"types": []string{}, "includeSSHKey": includeKey})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/backup/export", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.backupExport(rec, req)
		if rec.Code != 200 {
			t.Fatalf("backupExport includeKey=%v: http=%d body=%s", includeKey, rec.Code, rec.Body.String())
		}
		var out model.BackupData
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode backup export: %v", err)
		}
		return &out
	}
	if got := callExport(false); got.SSHCredentialKey != "" {
		t.Fatalf("handler default export must not carry the key")
	}
	if got := callExport(true); got.SSHCredentialKey != "test-only-ssh-credential-key-0123456789" {
		t.Fatalf("handler opt-in export must carry the key, got %q", got.SSHCredentialKey)
	}
}

// B1-NEW-01：无密钥备份导入——密文落库、回执点名重录，不静默丢凭据。
func TestB1New01NoKeyBackupImportWarnsInsteadOfDropping(t *testing.T) {
	src := setupHandlerTestRepo(t)
	sr := handlerTestRepo(t, src)
	c, err := security.NewAESCrypto("test-only-ssh-credential-key-0123456789")
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	sr.SetSSHCredentialCrypto(c)
	sr.SetSSHCredentialKeySecret("test-only-ssh-credential-key-0123456789")
	if err := sr.DB().Exec(`INSERT INTO node(id, name, secret, server_ip, port, created_time, updated_time, status, forward_mode) VALUES(3, 'n3', 's', '10.0.0.3', '1000-2000', 1700000000000, 1700000000000, 1, 'nftables')`).Error; err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if err := sr.UpsertNodeSSHConfig(3, repo.NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "ssh-pw", SudoMode: "none",
	}, 1700000000000); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
	// 默认导出（无密钥）→ 异钥面板导入。
	backup, err := sr.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != "" {
		t.Fatalf("fixture backup must not carry the key")
	}
	dst := setupHandlerTestRepo(t)
	dr := handlerTestRepo(t, dst)
	c2, err := security.NewAESCrypto("other-test-only-ssh-credential-key-9876")
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	dr.SetSSHCredentialCrypto(c2)
	dr.SetSSHCredentialKeySecret("other-test-only-ssh-credential-key-9876")
	if err := dr.DB().Exec(`INSERT INTO node(id, name, secret, server_ip, port, created_time, updated_time, status, forward_mode) VALUES(3, 'n3', 's', '10.0.0.3', '1000-2000', 1700000000000, 1700000000000, 1, 'nftables')`).Error; err != nil {
		t.Fatalf("seed dst node: %v", err)
	}
	result, err := dr.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.NodeSSHConfigsImported != 1 {
		t.Fatalf("imported ssh configs = %d, want 1 (ciphertext must land, not be dropped)", result.NodeSSHConfigsImported)
	}
	warned := false
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("import receipt must warn about undecryptable credentials, warnings=%v", result.ImportWarnings)
	}
}

// B1-NEW-03：过期用户登录被拒；未过期对照可登录。
func TestB1New03ExpiredUserLoginRejected(t *testing.T) {
	resetLoginLimitersForTest()
	h, r := setupD11LoginHandler(t)
	b1SeedExpiredUser(t, r, "b1-expired", true)
	b1SeedExpiredUser(t, r, "b1-active", false)

	_, env := doD11Login(t, h, "b1-expired", "test-password-1", "", "127.0.0.1:54321")
	if env.Code == 0 {
		t.Fatalf("expired user login must fail, got code=0")
	}
	if !strings.Contains(env.Msg, "已过期") {
		t.Fatalf("expired login msg = %q, want 账号已过期", env.Msg)
	}
	_, env = doD11Login(t, h, "b1-active", "test-password-1", "", "127.0.0.1:54321")
	if env.Code != 0 {
		t.Fatalf("active user login must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
}

// B1-NEW-03：过期用户已签发的 JWT 被中间件 401；未过期与管理员对照放行。
func TestB1New03ExpiredJWTMiddleware401(t *testing.T) {
	h := setupHandlerTestRepo(t)
	r := handlerTestRepo(t, h)
	expiredID := b1SeedExpiredUser(t, r, "b1-mw-expired", true)
	activeID := b1SeedExpiredUser(t, r, "b1-mw-active", false)

	next := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	})
	authed := middleware.JWT(middleware.AuthOptions{JWTSecret: "test-secret", GetUserAuthState: h.GetUserAuthState})(next)
	// 注意：WriteJSON 不设 HTTP 状态码（恒 200），401 落在信封 code 里。
	call := func(userID int64, roleID int) int {
		t.Helper()
		token, err := auth.GenerateToken(userID, "u", roleID, "test-secret")
		if err != nil {
			t.Fatalf("generate token: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/forward/list", nil)
		req.Header.Set("Authorization", token)
		rec := httptest.NewRecorder()
		authed.ServeHTTP(rec, req)
		code, _ := decodePendingEnvelopeCode(t, rec)
		return code
	}
	if code := call(expiredID, 1); code != 401 {
		t.Fatalf("expired user JWT must be 401, got %d", code)
	}
	if code := call(activeID, 1); code != 0 {
		t.Fatalf("active user JWT must pass, got envelope code=%d", code)
	}
	// 管理员豁免：管理员账号即使 ExpTime 已过也不 401。
	adminID := b1SeedExpiredUserAs(t, r, "b1-mw-admin", true, 0)
	if code := call(adminID, 0); code != 0 {
		t.Fatalf("admin JWT must be exempt from expiry, got envelope code=%d", code)
	}
}

// B1-NEW-03：过期用户改既有转发被拒；未过期对照放行到业务校验。
func TestB1New03ExpiredUserForwardUpdateRejected(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	r := h.repo
	now := time.Now().UnixMilli()
	expiredID := b1SeedExpiredUser(t, r, "b1-fwd-expired", true)
	activeID := b1SeedExpiredUser(t, r, "b1-fwd-active", false)

	mkForward := func(ownerID int64, username string, port int) int64 {
		t.Helper()
		tunnelID := seedTunnelForNftables(t, h, fmt.Sprintf("b1-tunnel-%d", ownerID), fixture.nodeID)
		// 隧道授权行：否则 forwardUpdate 会先被“无权限”挡住。
		if err := r.DB().Exec(`INSERT INTO user_tunnel(user_id, tunnel_id, speed_id, num, flow, flow_mib, in_flow, out_flow, flow_reset_time, exp_time, status) VALUES(?, ?, NULL, 10, 100, 0, 0, 0, 0, 0, 1)`, ownerID, tunnelID).Error; err != nil {
			t.Fatalf("seed user_tunnel: %v", err)
		}
		fwdID, err := r.CreateForwardTx(ownerID, username, "b1-fwd", tunnelID, "203.0.113.9:8080", "fifo", now, 1,
			[]int64{fixture.nodeID}, port, "", nil, 0, 0, nil, 0, 0, 0)
		if err != nil {
			t.Fatalf("create forward: %v", err)
		}
		return fwdID
	}
	expiredFwd := mkForward(expiredID, "b1-fwd-expired", 20000)
	activeFwd := mkForward(activeID, "b1-fwd-active", 20001)

	// helper 直测：过期 → 拒；未过期 → 放行；管理员代管 → 放行。
	if err := h.ensureUserForwardWriteAllowed(expiredID, 0, 1, now); err == nil || !strings.Contains(err.Error(), "已过期") {
		t.Fatalf("expired owner write gate = %v, want 账号已过期", err)
	}
	if err := h.ensureUserForwardWriteAllowed(activeID, 0, 1, now); err != nil {
		t.Fatalf("active owner write gate = %v, want nil", err)
	}
	if err := h.ensureUserForwardWriteAllowed(expiredID, 0, 0, now); err != nil {
		t.Fatalf("admin managing expired user must be exempt, got %v", err)
	}

	// forwardUpdate 全链路：过期用户改目的地址被拒，且 DB 行未变。
	req := newAuthenticatedJSONRequestAs(t, expiredID, "b1-fwd-expired", 1, map[string]any{
		"id": expiredFwd, "remoteAddr": "203.0.113.99:9090",
	})
	rec := httptest.NewRecorder()
	h.forwardUpdate(rec, req)
	code, msg := decodePendingEnvelopeCode(t, rec)
	if code == 0 {
		t.Fatalf("expired user forwardUpdate must fail, got code=0")
	}
	if !strings.Contains(msg, "已过期") {
		t.Fatalf("forwardUpdate msg = %q, want 账号已过期", msg)
	}
	fr, err := h.repo.GetForwardRecord(expiredFwd)
	if err != nil || fr == nil || fr.RemoteAddr != "203.0.113.9:8080" {
		t.Fatalf("expired update must not mutate the row, got %+v err=%v", fr, err)
	}

	// 对照：未过期用户改同一类转发不再被过期门拦（走到 nft 校验/
	// 数据面环节，不以“已过期”失败）。
	req = newAuthenticatedJSONRequestAs(t, activeID, "b1-fwd-active", 1, map[string]any{
		"id": activeFwd, "remoteAddr": "203.0.113.99:9090",
	})
	rec = httptest.NewRecorder()
	h.forwardUpdate(rec, req)
	_, msg = decodePendingEnvelopeCode(t, rec)
	if strings.Contains(msg, "已过期") {
		t.Fatalf("active user forwardUpdate must not be blocked by expiry, msg=%q", msg)
	}
}
