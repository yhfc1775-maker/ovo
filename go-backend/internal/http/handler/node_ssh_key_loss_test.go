package handler

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

// P2-2：密钥丢了之后，节点更新不再整单拒绝——带新凭据重录即自救；
// 不带新凭据时回执点名是密钥问题，不再是通用“系统错误”。

const testSSHKeyLossKeyA = "test-only-ssh-credential-key-0123456789"
const testSSHKeyLossKeyB = "other-test-only-ssh-credential-key-9876"
const testSSHKeyLossKeyC = "third-test-only-ssh-credential-key-1357"

func seedKeyLossNode(t *testing.T, r *repo.Repository, key string) int64 {
	t.Helper()
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
	nowMs := time.Now().UnixMilli()
	if err := r.DB().Exec(`
		INSERT INTO node(name, secret, server_ip, port, created_time, updated_time, status, tcp_listen_addr, udp_listen_addr, forward_mode)
		VALUES('nft-keyloss', 's', '198.51.100.40', '30000-30010', ?, ?, 0, '[::]', '[::]', 'nftables')
	`, nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	nodeID := mustLastInsertID(t, r, "node")
	if err := r.UpsertNodeSSHConfig(nodeID, repo.NftSSHConfigInput{
		Host: "198.51.100.40", Port: 22, Username: "root", AuthType: "password",
		Password: "old-pw", SudoMode: "none",
	}, nowMs); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
	return nodeID
}

func swapSSHKey(t *testing.T, r *repo.Repository, key string) {
	t.Helper()
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
}

func postNodeUpdateSSH(t *testing.T, h *Handler, nodeID int64, password string) (int, string) {
	t.Helper()
	res := postJSONToHandler(t, h.nodeUpdate, map[string]interface{}{
		"id":   nodeID,
		"name": "nft-keyloss",
		"sshConfig": map[string]interface{}{
			"host": "198.51.100.40", "port": 22, "username": "root",
			"authType": "password", "password": password,
		},
	})
	return decodeEnvelopeA204(t, res)
}

func TestNodeUpdateReentersCredentialsAfterKeyLoss(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/ssh-keyloss.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")
	nodeID := seedKeyLossNode(t, r, testSSHKeyLossKeyA)

	// 密钥丢了：面板换成新生成的一把密钥，旧凭据解不开。
	swapSSHKey(t, r, testSSHKeyLossKeyB)
	if _, err := r.GetNodeSSHConfig(nodeID); err == nil {
		t.Fatal("GetNodeSSHConfig must fail after key loss")
	}

	// 带新口令重录：整单必须成功，坏密文被新凭据覆盖，节点自救。
	if code, msg := postNodeUpdateSSH(t, h, nodeID, "new-pw"); code != 0 {
		t.Fatalf("re-entered update must succeed, code=%d msg=%q", code, msg)
	}
	cfg, err := r.GetNodeSSHConfig(nodeID)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after re-entry: %v", err)
	}
	if cfg.Password.String != "new-pw" {
		t.Fatalf("password after re-entry = %q, want new-pw", cfg.Password.String)
	}

	// 对照：密钥正常、且该节点从无 SSH 配置时，不带口令的更新仍报
	// “密码不能为空”（保值分支无既存值可填，与旧口径一致）。
	nowMs := time.Now().UnixMilli()
	if err := r.DB().Exec(`
		INSERT INTO node(name, secret, server_ip, port, created_time, updated_time, status, tcp_listen_addr, udp_listen_addr, forward_mode)
		VALUES('nft-keyloss-plain', 's', '198.51.100.41', '30000-30010', ?, ?, 0, '[::]', '[::]', 'nftables')
	`, nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	plainNodeID := mustLastInsertID(t, r, "node")
	if code, msg := postNodeUpdateSSH(t, h, plainNodeID, ""); code == 0 || !strings.Contains(msg, "SSH 密码不能为空") {
		t.Fatalf("readable key + no stored config + empty password must fail with password-required, code=%d msg=%q", code, msg)
	}

	// 密钥再丢一次：不带新口令时，回执必须点名是密钥问题。
	swapSSHKey(t, r, testSSHKeyLossKeyC)
	if code, msg := postNodeUpdateSSH(t, h, nodeID, ""); code == 0 || !strings.Contains(msg, "凭据无法用当前密钥解密（密钥可能已更换/丢失），请重新录入") {
		t.Fatalf("lost key + empty password must name the key problem, code=%d msg=%q", code, msg)
	}
	// 带新口令仍可自救。
	if code, msg := postNodeUpdateSSH(t, h, nodeID, "third-pw"); code != 0 {
		t.Fatalf("re-entered update after second key loss must succeed, code=%d msg=%q", code, msg)
	}
	cfg, err = r.GetNodeSSHConfig(nodeID)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after second re-entry: %v", err)
	}
	if cfg.Password.String != "third-pw" {
		t.Fatalf("password after second re-entry = %q, want third-pw", cfg.Password.String)
	}
}

func TestRespondNodeSSHConfigErrorNamesDecryptFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	respondNodeSSHConfigError(rec, "nodeUpdate", fmt.Errorf("decrypt node SSH credential: %w", repo.ErrSSHCredentialUndecryptable))
	body := rec.Body.String()
	if !strings.Contains(body, "凭据无法用当前密钥解密（密钥可能已更换/丢失），请重新录入") {
		t.Fatalf("decrypt failure receipt must name the key problem, body=%s", body)
	}
	if strings.Contains(body, "Internal error") {
		t.Fatalf("decrypt failure receipt must not fall back to generic internal error, body=%s", body)
	}
}
