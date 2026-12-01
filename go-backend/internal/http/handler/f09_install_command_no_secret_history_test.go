package handler

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// F09（P2）：安装命令本身进节点 shell history。W8-R-C4ARGV 只把
// secret 从 argv 移到了环境变量赋值，但粘贴进 bash 的整条命令
// （含 OVO_NODE_SECRET='<secret>'）仍原样写入 ~/.bash_history，
// 而 secret 有效期是永久（F03 之前无轮换），history 里的任何一
// 份都长期有效。修复：生成的安装命令文本里不再出现 secret——
// 脚本形态去掉 OVO_NODE_SECRET 赋值，install.sh 在安装开始时
// 经 get_config_params 交互 read -r -s 读密钥（不回显、不进
// history）；容器形态在写 config.json 之前从 /dev/tty 交互读入
// （已预置 OVO_NODE_SECRET 环境变量时跳过提示，供自动化），写
// 完立即 unset。secret 只经 F03 回执的 secret 框一次显示。
//
// 先红后绿：修复前三形态命令文本都含 secret 明文。

const f09Secret = "0123456789abcdef0123456789abcdef"

func TestF09ScriptCommandHasNoSecret(t *testing.T) {
	cmd := buildNodeInstallCommand("1.9.4", "wss://panel.example.com:443")
	if strings.Contains(cmd, f09Secret) {
		t.Fatalf("script-form command must not contain the node secret:\n%s", cmd)
	}
	if strings.Contains(cmd, "OVO_NODE_SECRET") {
		t.Fatalf("script-form command must not reference OVO_NODE_SECRET:\n%s", cmd)
	}
	// 执行形态不变：版本赋值 + -a 地址 + 校验段仍在。
	for _, want := range []string{
		"VERSION=1.9.4 ./install.sh -a 'wss://panel.example.com:443'",
		"sha256sum ./install.sh",
		"chmod +x ./install.sh",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("script-form command missing %q:\n%s", want, cmd)
		}
	}
}

func TestF09DockerCommandReadsSecretFromTTY(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if strings.Contains(cmd, f09Secret) {
		t.Fatalf("docker-form command must not contain the node secret:\n%s", cmd)
	}
	// 交互读密钥：/dev/tty（粘贴时 stdin 是粘贴流，只有 /dev/tty
	// 才指向终端）、不回显；已预置环境变量时跳过提示。
	if !strings.Contains(cmd, "read -r -s OVO_NODE_SECRET < /dev/tty") {
		t.Fatalf("docker-form command must read the secret from /dev/tty:\n%s", cmd)
	}
	// 写配置只从变量取值，写完立即 unset，不在 shell 里滞留。
	if !strings.Contains(cmd, `OVO_AGENT_SECRET="$OVO_NODE_SECRET"`) {
		t.Fatalf("config write must take the secret from $OVO_NODE_SECRET:\n%s", cmd)
	}
	if !strings.Contains(cmd, "unset OVO_NODE_SECRET") {
		t.Fatalf("docker-form command must unset the secret after writing config:\n%s", cmd)
	}
	// 顺序：读密钥在写 config.json 之前，unset 在写配置之后、
	// 拉起容器之前。
	if i, j := strings.Index(cmd, "read -r -s OVO_NODE_SECRET"), strings.Index(cmd, "mkdir -p /etc/ovo_agent"); i < 0 || j < 0 || i > j {
		t.Fatalf("secret read must precede config write:\n%s", cmd)
	}
	if i, j := strings.Index(cmd, "unset OVO_NODE_SECRET"), strings.Index(cmd, "docker run"); i < 0 || j < 0 || i > j {
		t.Fatalf("secret unset must precede docker run:\n%s", cmd)
	}
}

func TestF09ComposeCommandReadsSecretFromTTY(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	cmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if strings.Contains(cmd, f09Secret) {
		t.Fatalf("compose-form command must not contain the node secret:\n%s", cmd)
	}
	if !strings.Contains(cmd, "read -r -s OVO_NODE_SECRET < /dev/tty") {
		t.Fatalf("compose-form command must read the secret from /dev/tty:\n%s", cmd)
	}
	if !strings.Contains(cmd, `OVO_AGENT_SECRET="$OVO_NODE_SECRET"`) {
		t.Fatalf("config write must take the secret from $OVO_NODE_SECRET:\n%s", cmd)
	}
	if !strings.Contains(cmd, "unset OVO_NODE_SECRET") {
		t.Fatalf("compose-form command must unset the secret after writing config:\n%s", cmd)
	}
	if i, j := strings.Index(cmd, "read -r -s OVO_NODE_SECRET"), strings.Index(cmd, "mkdir -p /etc/ovo_agent"); i < 0 || j < 0 || i > j {
		t.Fatalf("secret read must precede config write:\n%s", cmd)
	}
	if i, j := strings.Index(cmd, "unset OVO_NODE_SECRET"), strings.Index(cmd, "docker compose -f "); i < 0 || j < 0 || i > j {
		t.Fatalf("secret unset must precede docker compose up:\n%s", cmd)
	}
	// compose 文件内仍不得出现 secret 取值（只引用变量名）。
	yamlStart := strings.Index(cmd, "services:")
	yamlEnd := strings.Index(cmd, "OVO_AGENT_COMPOSE_EOF\n")
	if yamlStart < 0 || yamlEnd < 0 || strings.Contains(cmd[yamlStart:yamlEnd], f09Secret) {
		t.Fatalf("compose yaml must not embed the node secret:\n%s", cmd)
	}
}

// 实跑：预置 OVO_NODE_SECRET 环境变量时，容器形态命令跳过
// /dev/tty 提示、照常写出 config.json（自动化路径）；未预置且
// 无 TTY 时，读密钥步失败、命令在写 config.json 之前中止，
// 不留带空 secret 的残留配置。
func TestF09DockerCommandFunctionalSecretFromEnv(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, cmd, dataDir string) error {
		t.Helper()
		cmd = strings.ReplaceAll(cmd, "/etc/ovo_agent", dataDir)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "sh", "-c", cmd)
		c.Env = append(os.Environ(), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		_, err := c.CombinedOutput()
		return err
	}

	// 预置环境变量：跳过提示，config.json 落盘正确。
	t.Setenv("OVO_NODE_SECRET", f09Secret)
	dataDir := t.TempDir()
	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if err := run(t, cmd, dataDir); err != nil {
		t.Fatalf("preset-env docker command failed: %v\ncommand:\n%s", err, cmd)
	}
	b, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil || !strings.Contains(string(b), f09Secret) {
		t.Fatalf("config.json missing or wrong after preset-env run: %v %q", err, b)
	}

	// 未预置且无 TTY：读密钥失败即中止，config.json 不得落盘。
	t.Setenv("OVO_NODE_SECRET", "")
	dataDir2 := t.TempDir()
	if err := run(t, cmd, dataDir2); err == nil {
		t.Fatalf("docker command without TTY and without preset secret must fail at the secret prompt")
	}
	if _, err := os.Stat(filepath.Join(dataDir2, "config.json")); err == nil {
		t.Fatalf("failed secret read must not leave a config.json behind")
	}
}

func TestAgentConfigWriteEscapesJSONAndRejectsInvalidSecret(t *testing.T) {
	addr := `wss://panel.example.com/path?q="quoted"\tail`
	dataDir := t.TempDir()
	step := strings.ReplaceAll(nodeSecretReadStep()+" && "+agentConfigWriteStep(addr), "/etc/ovo_agent", dataDir)
	run := func(secret string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-c", step)
		cmd.Env = append(os.Environ(), "OVO_NODE_SECRET="+secret)
		_, err := cmd.CombinedOutput()
		return err
	}
	secret := "0123456789abcdef0123456789abcdef"
	if err := run(secret); err != nil {
		t.Fatalf("valid secret should write config: %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]string
	if err := json.Unmarshal(contents, &config); err != nil {
		t.Fatalf("generated config is not valid JSON: %q: %v", contents, err)
	}
	if config["addr"] != addr || config["secret"] != secret {
		t.Fatalf("generated config = %#v, want addr and secret preserved", config)
	}
	for _, bad := range []string{"bad\"secret", "0123456789abcdef0123456789abcde"} {
		if err := validateNodeSecretForInstall(bad); err == nil {
			t.Fatalf("malformed secret %q should be rejected by the server-side install gate", bad)
		}
	}
}

// A-2（P2-1 残留）：交互读入的坏 secret 与写后坏 JSON 都不得删旧
// 容器。全命令实跑：fake docker 只记录调用、不真操作；坏 secret
// 经 pty 手输（script 分配 /dev/tty）或经环境变量预置；断言
// config.json 不落盘且 docker rm / docker run 一次都没被调用。
func TestA2BadSecretKeepsConfigAndContainer(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	binDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "docker.log")
	stub := "#!/bin/sh\necho \"$@\" >> \"$FAKE_DOCKER_LOG\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	runDockerCmd := func(t *testing.T, cmd, dataDir, stdin string, usePTY bool) error {
		t.Helper()
		cmd = strings.ReplaceAll(cmd, "/etc/ovo_agent", dataDir)
		scriptPath := filepath.Join(t.TempDir(), "cmd.sh")
		if err := os.WriteFile(scriptPath, []byte(cmd), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var c *exec.Cmd
		if usePTY {
			c = exec.CommandContext(ctx, "script", "-qec", "sh "+scriptPath, "/dev/null")
		} else {
			c = exec.CommandContext(ctx, "sh", scriptPath)
		}
		c.Env = append(os.Environ(),
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"FAKE_DOCKER_LOG="+logPath,
		)
		if stdin != "" {
			c.Stdin = strings.NewReader(stdin)
		}
		return c.Run()
	}
	dockerCalls := func(t *testing.T) []string {
		t.Helper()
		b, err := os.ReadFile(logPath)
		if err != nil {
			return nil
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	assertNoContainerTouch := func(t *testing.T, dataDir string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(dataDir, "config.json")); err == nil {
			t.Fatalf("bad secret must not leave a config.json behind")
		}
		for _, call := range dockerCalls(t) {
			if strings.HasPrefix(call, "rm ") || strings.HasPrefix(call, "run ") {
				t.Fatalf("bad secret must not touch the old container, docker called: %q", call)
			}
		}
	}

	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	// 顺序：读密钥校验在写配置前，JSON 校验在写配置后、删容器前。
	for _, want := range []string{`case "$OVO_NODE_SECRET" in`, "jq -e ."} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("docker command missing %q:\n%s", want, cmd)
		}
	}
	readIdx := strings.Index(cmd, `case "$OVO_NODE_SECRET" in`)
	writeIdx := strings.Index(cmd, "mkdir -p /etc/ovo_agent")
	checkIdx := strings.Index(cmd, "jq -e .")
	rmIdx := strings.Index(cmd, "docker rm -f")
	if !(readIdx > 0 && readIdx < writeIdx && writeIdx < checkIdx && checkIdx < rmIdx) {
		t.Fatalf("bad ordering: read-check=%d write=%d json-check=%d rm=%d:\n%s", readIdx, writeIdx, checkIdx, rmIdx, cmd)
	}
	// Compose 形态同口径：JSON 校验在写配置后、up 容器前。
	composeCmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if i, j := strings.Index(composeCmd, "jq -e ."), strings.Index(composeCmd, "docker compose -f "); i < 0 || j < 0 || i > j {
		t.Fatalf("compose json check must precede docker compose up:\n%s", composeCmd)
	}

	// 手输坏 secret（含引号，会写坏 JSON）：pty 读入后校验即中止。
	t.Setenv("OVO_NODE_SECRET", "")
	dataDir := t.TempDir()
	if err := runDockerCmd(t, cmd, dataDir, "bad\"secret\n", true); err == nil {
		t.Fatalf("typed bad secret must fail the install command")
	}
	assertNoContainerTouch(t, dataDir)

	// 预置坏 secret（含反斜杠）：同一校验关同样拦截。
	t.Setenv("OVO_NODE_SECRET", `bad\secret`)
	dataDir2 := t.TempDir()
	if err := runDockerCmd(t, cmd, dataDir2, "", false); err == nil {
		t.Fatalf("preset bad secret must fail the install command")
	}
	assertNoContainerTouch(t, dataDir2)

	// 好 secret 对照：配置落盘为合法 JSON，旧容器被 rm 后 run 拉起。
	t.Setenv("OVO_NODE_SECRET", f09Secret)
	dataDir3 := t.TempDir()
	if err := runDockerCmd(t, cmd, dataDir3, "", false); err != nil {
		t.Fatalf("valid secret should run the docker command: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dataDir3, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]string
	if err := json.Unmarshal(b, &config); err != nil {
		t.Fatalf("generated config is not valid JSON: %q: %v", b, err)
	}
	if config["secret"] != f09Secret {
		t.Fatalf("generated config secret = %q, want %q", config["secret"], f09Secret)
	}
	sawRM, sawRun := false, false
	for _, call := range dockerCalls(t) {
		if strings.HasPrefix(call, "rm ") {
			sawRM = true
		}
		if strings.HasPrefix(call, "run ") {
			sawRun = true
		}
	}
	if !sawRM || !sawRun {
		t.Fatalf("valid secret must rm the old container and run the new one, docker calls: %v", dockerCalls(t))
	}
}

// A-2（c）：写后 JSON 校验步本身——合法 JSON 放行、损坏 JSON
// 拦截；jq 不可用时退到 python3，仍能拦截。
func TestA2ConfigJSONCheckStep(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	dataDir := t.TempDir()
	step := strings.ReplaceAll(agentConfigJSONCheckStep(), "/etc/ovo_agent", dataDir)
	run := func(pathEnv string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, "/bin/sh", "-c", step)
		c.Env = append(os.Environ(), "PATH="+pathEnv)
		return c.Run()
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte("{\"addr\": \"x\", \"secret\": \"y\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(os.Getenv("PATH")); err != nil {
		t.Fatalf("valid config.json must pass the JSON check: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte("{\"addr\": \"x\", \"secret\": \"bad\"secret\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(os.Getenv("PATH")); err == nil {
		t.Fatalf("corrupt config.json must fail the JSON check")
	}
	// jq 藏起来时退到 python3：仍拦截损坏 JSON。
	binDir := t.TempDir()
	if err := os.Symlink("/usr/bin/python3", filepath.Join(binDir, "python3")); err != nil {
		t.Fatal(err)
	}
	if err := run(binDir); err == nil {
		t.Fatalf("corrupt config.json must fail the JSON check via the python3 fallback")
	}
}
