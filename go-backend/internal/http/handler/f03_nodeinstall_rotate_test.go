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

	"go-backend/internal/store/repo"
)

// D-01（P1）安装命令查看与密钥轮换分离：secret 只存哈希、只显示
// 一次。nodeInstall 默认是查看模式——只返回安装命令、不轮换、不
// 带 secret，正在跑的 agent 不受影响；只有显式重新签发
// （reissue=true）才轮换一枚新 secret、随回执一次性返回，旧
// secret 立即失效。
//
// 旧行为（F03）是每次生成安装命令即轮换：仅打开安装弹窗、切换安装
// 形态都会烧掉旧 secret，与手册“随时能再看，不用怕丢”冲突，且
// 在线节点一点确认正在跑的 agent 即掉线。本文件按 D-01 新语义
// 重写：查看永不轮换，轮换只认显式 reissue。

type f03InstallEnvelope struct {
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Warning string `json:"warning"`
	Data    struct {
		Command string `json:"command"`
		Secret  string `json:"secret"`
		Rotated bool   `json:"rotated"`
	} `json:"data"`
}

func f03InstallCall(t *testing.T, h *Handler, nodeID int64, body map[string]interface{}) f03InstallEnvelope {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/install", bytes.NewReader(raw))
	res := httptest.NewRecorder()
	h.nodeInstall(res, req)
	var env f03InstallEnvelope
	if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
		t.Fatalf("decode nodeInstall response: %v body=%s", err, res.Body.String())
	}
	return env
}

func TestF03NodeInstallViewDoesNotRotate(t *testing.T) {
	t.Setenv("OVO_VERSION", "2.1.19")
	t.Setenv("OVO_FETCH_PRIVATE_ALLOWLIST", "127.0.0.0/8")
	clearReleasesCacheForTest(t)
	r, err := repo.Open(t.TempDir() + "/f03-nodeinstall.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	now := time.Now().UnixMilli()
	oldSecret := "0123456789abcdef0123456789abcdef"
	if err := r.DB().Exec(`
		INSERT INTO node(name, secret, server_ip, port, created_time, updated_time, status, tcp_listen_addr, udp_listen_addr, inx)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, "f03-node", oldSecret, "10.90.80.71", "1000-2000", now, now, 0, "[::]", "[::]", 0).Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	nodeID := mustLastInsertID(t, r, "f03-node")
	if err := r.DB().Exec(`INSERT INTO vite_config(name, value, time) VALUES(?, ?, ?)`, "ip", "192.0.2.10:6366", now).Error; err != nil {
		t.Fatalf("seed vite_config ip: %v", err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"tag_name":"2.1.19","name":"x","draft":false,"prerelease":false}]`)
	}))
	defer api.Close()
	swapGitHubBasesForTest(t, api.URL, api.URL)

	h := New(r, "test-jwt-secret")
	// 查看模式（不带 reissue）：返回命令、不轮换、不带 secret，旧
	// secret 继续有效——正在跑的 agent 不受影响。
	env := f03InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable"})
	if env.Code != 0 {
		t.Fatalf("view nodeInstall must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	if env.Data.Rotated || env.Data.Secret != "" {
		t.Fatalf("view must not rotate and must not carry a secret, got rotated=%v secret=%q", env.Data.Rotated, env.Data.Secret)
	}
	if !strings.Contains(env.Data.Command, "2.1.19") {
		t.Fatalf("install command must carry the resolved version, got %q", env.Data.Command)
	}
	if n, err := r.GetNodeBySecret(oldSecret); err != nil || n == nil || n.ID != nodeID {
		t.Fatalf("old secret must keep authenticating after a view, got %+v err=%v", n, err)
	}
	// 再查看一次仍不轮换：重复查看永不烧掉旧 secret。
	env2 := f03InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable"})
	if env2.Code != 0 || env2.Data.Rotated || env2.Data.Secret != "" {
		t.Fatalf("second view must still not rotate, got code=%d rotated=%v secret=%q", env2.Code, env2.Data.Rotated, env2.Data.Secret)
	}
	if n, err := r.GetNodeBySecret(oldSecret); err != nil || n == nil || n.ID != nodeID {
		t.Fatalf("old secret must keep authenticating after repeated views, got %+v err=%v", n, err)
	}
	// 显式重新签发（reissue=true）：轮换一枚新 secret、一次性返回，
	// 旧 secret 立即失效，新 secret 可认证。
	env3 := f03InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "reissue": true})
	if env3.Code != 0 {
		t.Fatalf("reissue nodeInstall must succeed, got code=%d msg=%q", env3.Code, env3.Msg)
	}
	if !env3.Data.Rotated || len(env3.Data.Secret) != 32 || env3.Data.Secret == oldSecret {
		t.Fatalf("reissue must return a fresh one-time secret, got rotated=%v secret=%q", env3.Data.Rotated, env3.Data.Secret)
	}
	if n, err := r.GetNodeBySecret(oldSecret); err != nil || n != nil {
		t.Fatalf("old secret must stop authenticating after reissue, got %+v err=%v", n, err)
	}
	if n, err := r.GetNodeBySecret(env3.Data.Secret); err != nil || n == nil || n.ID != nodeID {
		t.Fatalf("reissued secret must authenticate, got %+v err=%v", n, err)
	}
}
