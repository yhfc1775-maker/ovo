package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/repo"
)

// 方案 A（建节点即给一键安装命令）行为锁定：
//
// (a) nodeCreate 成功回执一次性带出首个 secret（{id, secret}）——
// 建节点时刚生成的明文此前在此丢弃；同 Idempotency-Key 重放回放
// 首次回执全文，返回同一份 secret、不建第二个节点。
// (b) nodeInstall 回执新增 oneClickCommand，仅 rotated==true（本次
// 刚签发新 secret）时填充：OVO_NODE_SECRET 环境变量前缀 + 现有
// 命令（不是 -s）；三种形态都加前缀，容器形态借此跳过 /dev/tty
// 交互。查看模式（rotated==false）不填，D-01 原封不动。
// (c) 查看模式与 D-01 不变：secret 为空、rotated 为 false、
// oneClickCommand 为空；重签发仍轮换（旧 secret 失效、新 secret
// 可认证）。
//
// F09 的取舍（本方案已接受、UI 上须明说）：含密钥的一键命令粘贴
// 进 bash 即写入节点机 ~/.bash_history；`command` 字段本身在任何
// 模式下仍不含 secret（F09 锁定行为不变，本文件亦断言）。

var f10SecretCharset = regexp.MustCompile(`^[0-9a-f]{32}$`)

// f10InstallSecretFlag 匹配 install.sh 的 -s 传密钥形态（-s '<hex>'）：
// 容器命令里 `read -r -s` 的 -s 是 read 的静默标志，后面跟变量名而
// 非引用的 hex，不匹配本式。
var f10InstallSecretFlag = regexp.MustCompile(`\s-s\s+'[0-9a-f]{32}'`)

type f10CreateEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		ID     int64  `json:"id"`
		Secret string `json:"secret"`
	} `json:"data"`
}

type f10InstallEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Command         string `json:"command"`
		Secret          string `json:"secret"`
		Rotated         bool   `json:"rotated"`
		OneClickCommand string `json:"oneClickCommand"`
	} `json:"data"`
}

func f10CreateCall(t *testing.T, h *Handler, body string, idemKey string) (string, f10CreateEnvelope) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/create", bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	res := httptest.NewRecorder()
	h.nodeCreate(res, req)
	var env f10CreateEnvelope
	if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
		t.Fatalf("decode nodeCreate response: %v body=%s", err, res.Body.String())
	}
	return res.Body.String(), env
}

func f10InstallSetup(t *testing.T) (*repo.Repository, *Handler, int64, string) {
	t.Helper()
	t.Setenv("OVO_VERSION", "2.1.19")
	t.Setenv("OVO_FETCH_PRIVATE_ALLOWLIST", "127.0.0.0/8")
	clearReleasesCacheForTest(t)
	r, err := repo.Open(t.TempDir() + "/f10-nodeinstall.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	now := time.Now().UnixMilli()
	oldSecret := "0123456789abcdef0123456789abcdef"
	if err := r.DB().Exec(`
		INSERT INTO node(name, secret, server_ip, port, created_time, updated_time, status, tcp_listen_addr, udp_listen_addr, inx)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, "f10-node", oldSecret, "10.90.80.71", "1000-2000", now, now, 0, "[::]", "[::]", 0).Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	nodeID := mustLastInsertID(t, r, "f10-node")
	if err := r.DB().Exec(`INSERT INTO vite_config(name, value, time) VALUES(?, ?, ?)`, "ip", "192.0.2.10:6366", now).Error; err != nil {
		t.Fatalf("seed vite_config ip: %v", err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"tag_name":"2.1.19","name":"x","draft":false,"prerelease":false}]`)
	}))
	t.Cleanup(api.Close)
	swapGitHubBasesForTest(t, api.URL, api.URL)
	h := New(r, "test-jwt-secret")
	t.Cleanup(func() { h.StopBackgroundJobs() })
	return r, h, nodeID, oldSecret
}

func f10InstallCall(t *testing.T, h *Handler, nodeID int64, body map[string]interface{}) f10InstallEnvelope {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/install", bytes.NewReader(raw))
	res := httptest.NewRecorder()
	h.nodeInstall(res, req)
	var env f10InstallEnvelope
	if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
		t.Fatalf("decode nodeInstall response: %v body=%s", err, res.Body.String())
	}
	return env
}

// (a) 建节点回执一次性带出首个密钥，且该密钥可认证。
func TestF10NodeCreateReturnsOneTimeSecret(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/f10-create.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-jwt-secret")
	t.Cleanup(func() { h.StopBackgroundJobs() })

	_, env := f10CreateCall(t, h, `{"name":"f10-node-a","serverIp":"10.0.0.21"}`, "")
	if env.Code != 0 {
		t.Fatalf("nodeCreate must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	if env.Data.ID <= 0 {
		t.Fatalf("nodeCreate must return the new node id, got %+v", env.Data)
	}
	if !f10SecretCharset.MatchString(env.Data.Secret) {
		t.Fatalf("nodeCreate must return a 32-hex one-time secret, got %q", env.Data.Secret)
	}
	if n, err := r.GetNodeBySecret(env.Data.Secret); err != nil || n == nil || n.ID != env.Data.ID {
		t.Fatalf("created secret must authenticate, got %+v err=%v", n, err)
	}
	// 第二个节点拿另一枚密钥（非固定值、非复用）。
	_, env2 := f10CreateCall(t, h, `{"name":"f10-node-b","serverIp":"10.0.0.22"}`, "")
	if env2.Code != 0 || env2.Data.Secret == env.Data.Secret {
		t.Fatalf("second node must get a distinct secret, got %q vs %q", env2.Data.Secret, env.Data.Secret)
	}
}

// (a) 幂等：同一 Idempotency-Key 重试返回同一个密钥、不建第二个节点。
func TestF10NodeCreateIdempotentReplayReturnsSameSecret(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/f10-create-idem.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-jwt-secret")
	t.Cleanup(func() { h.StopBackgroundJobs() })

	body := `{"name":"f10-node-idem","serverIp":"10.0.0.23"}`
	raw1, env1 := f10CreateCall(t, h, body, "f10-create-key")
	if env1.Code != 0 {
		t.Fatalf("first nodeCreate must succeed, got code=%d msg=%q", env1.Code, env1.Msg)
	}
	raw2, env2 := f10CreateCall(t, h, body, "f10-create-key")
	if raw2 != raw1 {
		t.Fatalf("idempotent replay must return the first response verbatim:\nfirst: %s\nreplay: %s", raw1, raw2)
	}
	if env2.Data.Secret != env1.Data.Secret || env2.Data.ID != env1.Data.ID {
		t.Fatalf("replay must carry the same secret and id, got %+v vs %+v", env2.Data, env1.Data)
	}
	if n := mustQueryInt(t, r, `SELECT COUNT(*) FROM node WHERE name = 'f10-node-idem'`); n != 1 {
		t.Fatalf("idempotent replay must not create a second node, rows = %d", n)
	}
}

// (b) 拼装器本身：非法 secret 拒绝；三态前缀/后缀形态正确；
// -s 永不出现；compose 的 heredoc 收尾不用行首分号。
func TestF10BuildOneClickInstallCommand(t *testing.T) {
	if _, err := buildOneClickInstallCommand("not-a-secret", "echo hi"); err == nil {
		t.Fatalf("buildOneClickInstallCommand must reject a non-32-hex secret")
	}
	if _, err := buildOneClickInstallCommand("", "echo hi"); err == nil {
		t.Fatalf("buildOneClickInstallCommand must reject an empty secret")
	}
	secret := "0123456789abcdef0123456789abcdef"
	script := buildNodeInstallCommand("2.1.19", "wss://panel.example.com:443")
	got, err := buildOneClickInstallCommand(secret, script)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "export OVO_NODE_SECRET='"+secret+"'; ") {
		t.Fatalf("one-click script command must start with the env prefix, got:\n%s", got)
	}
	if !strings.Contains(got, script) || !strings.HasSuffix(got, "; unset OVO_NODE_SECRET") {
		t.Fatalf("one-click script command must embed the plain command and unset afterwards, got:\n%s", got)
	}
	if f10InstallSecretFlag.MatchString(got) {
		t.Fatalf("one-click command must never use -s:\n%s", got)
	}
	docker := buildNodeDockerInstallCommand(agentImageRef("2.1.19"), "wss://panel.example.com:443", false)
	got, err = buildOneClickInstallCommand(secret, docker)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "export OVO_NODE_SECRET='"+secret+"'; ") || !strings.Contains(got, docker) {
		t.Fatalf("one-click docker command must embed the plain command with env prefix, got:\n%s", got)
	}
	compose := buildNodeDockerComposeInstallCommand(agentImageRef("2.1.19"), "wss://panel.example.com:443", false)
	if !strings.HasSuffix(compose, "\n") {
		t.Fatalf("test assumption broken: compose command must end with a newline, got tail %q", compose[len(compose)-20:])
	}
	got, err = buildOneClickInstallCommand(secret, compose)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got, "\nunset OVO_NODE_SECRET") || strings.Contains(got, "\n; unset OVO_NODE_SECRET") {
		t.Fatalf("one-click compose command must end with a newline-separated unset (no leading semicolon), got tail:\n%s", got[len(got)-120:])
	}
}

// (b)+(c) 三形态：重签发时 oneClickCommand 只在 rotated==true 时
// 出现、与本次 secret 一致、command 本身仍不含 secret；查看模式
// 三项全空；旧 secret 随轮换失效、新 secret 可认证。
func TestF10NodeInstallReissueOneClickCommandAllModes(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	r, h, nodeID, oldSecret := f10InstallSetup(t)
	prevSecret := oldSecret
	for _, mode := range []string{"script", "docker", "docker-compose"} {
		env := f10InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "mode": mode, "reissue": true})
		if env.Code != 0 {
			t.Fatalf("mode %s: reissue nodeInstall must succeed, got code=%d msg=%q", mode, env.Code, env.Msg)
		}
		if !env.Data.Rotated || !f10SecretCharset.MatchString(env.Data.Secret) || env.Data.Secret == prevSecret {
			t.Fatalf("mode %s: reissue must return a fresh 32-hex secret, got rotated=%v secret=%q", mode, env.Data.Rotated, env.Data.Secret)
		}
		if env.Data.Command == "" {
			t.Fatalf("mode %s: reissue must still return the plain command", mode)
		}
		if strings.Contains(env.Data.Command, env.Data.Secret) {
			t.Fatalf("mode %s: plain command must not contain the secret (F09)", mode)
		}
		if strings.Contains(env.Data.Command, "OVO_NODE_SECRET='"+env.Data.Secret+"'") {
			t.Fatalf("mode %s: plain command must not embed the secret as env assignment (F09)", mode)
		}
		wantPrefix := "export OVO_NODE_SECRET='" + env.Data.Secret + "'; "
		if !strings.HasPrefix(env.Data.OneClickCommand, wantPrefix) {
			t.Fatalf("mode %s: oneClickCommand must start with %q, got:\n%s", mode, wantPrefix, env.Data.OneClickCommand)
		}
		if !strings.Contains(env.Data.OneClickCommand, env.Data.Command) {
			t.Fatalf("mode %s: oneClickCommand must embed the plain command", mode)
		}
		if !strings.Contains(env.Data.OneClickCommand, "unset OVO_NODE_SECRET") {
			t.Fatalf("mode %s: oneClickCommand must unset the secret afterwards", mode)
		}
		// 永不用 install.sh 的 -s 形态传密钥（-s '<hex>'）；容器
		// 形态里 `read -r -s` 的 -s 是 read 的静默标志，不是传
		// 密钥参数，不在此禁令内。
		if f10InstallSecretFlag.MatchString(env.Data.OneClickCommand) {
			t.Fatalf("mode %s: oneClickCommand must never pass the secret via -s", mode)
		}
		// 轮换语义：上一枚立即失效，本枚可认证。
		if n, err := r.GetNodeBySecret(prevSecret); err != nil || n != nil {
			t.Fatalf("mode %s: previous secret must stop authenticating after reissue, got %+v err=%v", mode, n, err)
		}
		if n, err := r.GetNodeBySecret(env.Data.Secret); err != nil || n == nil || n.ID != nodeID {
			t.Fatalf("mode %s: reissued secret must authenticate, got %+v err=%v", mode, n, err)
		}
		prevSecret = env.Data.Secret

		// 查看模式（同一形态）：不轮换、不带 secret、不填 oneClickCommand。
		view := f10InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "mode": mode})
		if view.Code != 0 || view.Data.Rotated || view.Data.Secret != "" || view.Data.OneClickCommand != "" {
			t.Fatalf("mode %s: view must not rotate and must carry no secret/one-click, got %+v", mode, view.Data)
		}
		if n, err := r.GetNodeBySecret(prevSecret); err != nil || n == nil || n.ID != nodeID {
			t.Fatalf("mode %s: view must not invalidate the current secret, got %+v err=%v", mode, n, err)
		}
	}
}

// (c) 查看回执里 oneClickCommand 键本身不存在（omitempty），与改前同形。
func TestF10NodeInstallViewOmitsOneClickCommandKey(t *testing.T) {
	_, h, nodeID, _ := f10InstallSetup(t)
	raw, _ := json.Marshal(map[string]interface{}{"id": nodeID, "channel": "stable"})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/node/install", bytes.NewReader(raw))
	res := httptest.NewRecorder()
	h.nodeInstall(res, req)
	var rawEnv map[string]interface{}
	if err := json.NewDecoder(res.Body).Decode(&rawEnv); err != nil {
		t.Fatalf("decode nodeInstall response: %v body=%s", err, res.Body.String())
	}
	data, _ := rawEnv["data"].(map[string]interface{})
	if data == nil {
		t.Fatalf("view response must carry data, got %s", res.Body.String())
	}
	if _, ok := data["oneClickCommand"]; ok {
		t.Fatalf("view response must omit oneClickCommand, got data=%v", data)
	}
	if data["secret"] != "" || data["rotated"] != false {
		t.Fatalf("view response must carry empty secret and rotated=false, got data=%v", data)
	}
}

// (b) 实跑：Docker 形态一键命令在无 TTY、无预置环境变量时跳过
// /dev/tty 提示、照常写出带新 secret 的 config.json；脚本形态
// 一键命令过 `sh -n` 语法检查（不执行、不联网）。
func TestF10OneClickCommandFunctional(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	_, h, nodeID, _ := f10InstallSetup(t)

	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	runNoEnv := func(t *testing.T, cmd, dataDir, composeDir string) error {
		t.Helper()
		cmd = strings.ReplaceAll(cmd, "/etc/ovo_agent", dataDir)
		if composeDir != "" {
			cmd = strings.ReplaceAll(cmd, "/opt/docker/ovo-agent", composeDir)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "sh", "-c", cmd)
		env := []string{"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir()}
		for _, e := range os.Environ() {
			if strings.HasPrefix(e, "OVO_NODE_SECRET=") || strings.HasPrefix(e, "PATH=") || strings.HasPrefix(e, "HOME=") {
				continue
			}
			env = append(env, e)
		}
		c.Env = env
		_, err := c.CombinedOutput()
		return err
	}

	// Docker：一键命令自带 secret，写出 config.json。
	env := f10InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "mode": "docker", "reissue": true})
	if env.Code != 0 || env.Data.OneClickCommand == "" {
		t.Fatalf("docker reissue must return a one-click command, got %+v", env.Data)
	}
	dataDir := t.TempDir()
	if err := runNoEnv(t, env.Data.OneClickCommand, dataDir, ""); err != nil {
		t.Fatalf("one-click docker command failed without TTY/env preset: %v\ncommand:\n%s", err, env.Data.OneClickCommand)
	}
	b, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil || !strings.Contains(string(b), env.Data.Secret) {
		t.Fatalf("config.json missing or wrong after one-click docker run: %v %q", err, b)
	}

	// Compose：同理，compose 文件落到替换后的临时目录。
	env = f10InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "mode": "docker-compose", "reissue": true})
	if env.Code != 0 || env.Data.OneClickCommand == "" {
		t.Fatalf("compose reissue must return a one-click command, got %+v", env.Data)
	}
	dataDir2 := t.TempDir()
	composeDir := t.TempDir()
	if err := runNoEnv(t, env.Data.OneClickCommand, dataDir2, composeDir); err != nil {
		t.Fatalf("one-click compose command failed without TTY/env preset: %v\ncommand:\n%s", err, env.Data.OneClickCommand)
	}
	b, err = os.ReadFile(filepath.Join(dataDir2, "config.json"))
	if err != nil || !strings.Contains(string(b), env.Data.Secret) {
		t.Fatalf("config.json missing or wrong after one-click compose run: %v %q", err, b)
	}
	if _, err := os.Stat(filepath.Join(composeDir, "docker-compose.yaml")); err != nil {
		t.Fatalf("compose file must be written, err=%v", err)
	}

	// 脚本形态：只做语法检查（执行会联网取 install.sh，不在单测里跑）。
	env = f10InstallCall(t, h, nodeID, map[string]interface{}{"id": nodeID, "channel": "stable", "mode": "script", "reissue": true})
	if env.Code != 0 || env.Data.OneClickCommand == "" {
		t.Fatalf("script reissue must return a one-click command, got %+v", env.Data)
	}
	scriptFile := filepath.Join(t.TempDir(), "oneclick.sh")
	if err := os.WriteFile(scriptFile, []byte(env.Data.OneClickCommand+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "sh", "-n", scriptFile).CombinedOutput(); err != nil {
		t.Fatalf("one-click script command must parse cleanly under sh -n: %v %s\ncommand:\n%s", err, out, env.Data.OneClickCommand)
	}
	if _, err := exec.LookPath("bash"); err == nil {
		ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel2()
		if out, err := exec.CommandContext(ctx2, "bash", "-n", scriptFile).CombinedOutput(); err != nil {
			t.Fatalf("one-click script command must parse cleanly under bash -n: %v %s", err, out)
		}
	}
}
