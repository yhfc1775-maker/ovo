package handler

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 节点容器安装形态（Docker / Docker Compose）：命令生成与模式归一。
// 口径：全部资源自有命名（容器 ovo-agent、数据目录 /etc/ovo_agent、
// Compose 落位 /opt/docker/ovo-agent），与脚本形态的 legacy 落位
// （/etc/flux_agent、flux_agent）零共用，保证多面板同机共存时不
// 接管、不误删；脚本形态的命令生成不受本组函数影响。
//
// 实例派生：面板实例键 OVO_INSTANCE 非空时，容器名、宿主机数据
// 目录与 Compose 落位统一加后缀 -<实例键>，使同机的第二个面板不
// 覆写第一个面板的 agent config、不 rm 它的容器；为空（默认）时
// 生成的命令与定版字面量逐字一致（黄金用例钉死）。
//
// 挂载契约（C-F2-01）：后缀只落在宿主机一侧——卷的容器内挂载点
// 恒为镜像锚点 /etc/ovo_agent（Dockerfile WORKDIR、entrypoint
// 的 cd 目标、ENV OVO_KERNEL_DIR 三处钉死），因为 agent 的全部
// 状态根（config.json、gost.json、seq/spool、内核根、调优根、
// 自卸载锚）都由容器内工作目录与该 ENV 派生。同路径挂载
// （-v /etc/ovo_agent-east:/etc/ovo_agent-east）会把卷挂到无人
// 查看的目录：agent 在镜像层的空 /etc/ovo_agent 里读不到
// config.json 而崩溃循环、状态根全落卷外。默认实例下宿主机目录
// 与锚点同值，两种写法生成的命令逐字一致。

func TestNormalizeNodeInstallMode(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", nodeInstallModeScript, true},
		{"script", nodeInstallModeScript, true},
		{"docker", nodeInstallModeDocker, true},
		{"docker-compose", nodeInstallModeDockerCompose, true},
		{"compose", "", false},
		{"podman", "", false},
		{"DOCKER", "", false},
	}
	for _, tc := range cases {
		got, ok := normalizeNodeInstallMode(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("normalizeNodeInstallMode(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAgentImageRef(t *testing.T) {
	got := agentImageRef("1.9.4")
	want := "ghcr.io/yhfc1775-maker/ovo-agent:1.9.4"
	if got != want {
		t.Fatalf("agentImageRef = %q, want %q", got, want)
	}
}

func TestBuildNodeDockerInstallCommand(t *testing.T) {
	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	for _, want := range []string{
		"mkdir -p /etc/ovo_agent",
		`(umask 077; OVO_AGENT_ADDR='wss://panel.example.com:443' OVO_AGENT_SECRET="$OVO_NODE_SECRET" sh -c 'printf "{\n  \"addr\": \"%s\",\n  \"secret\": \"%s\"\n}\n" "$OVO_AGENT_ADDR" "$OVO_AGENT_SECRET"' > /etc/ovo_agent/config.json)`,
		"chmod 600 /etc/ovo_agent/config.json",
		"docker rm -f ovo-agent",
		"docker run -d --name ovo-agent --network host --cap-add NET_ADMIN --restart unless-stopped -v /etc/ovo_agent:/etc/ovo_agent ghcr.io/yhfc1775-maker/ovo-agent:1.9.4",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("docker command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "--privileged") {
		t.Fatalf("unprivileged command must not carry --privileged:\n%s", cmd)
	}
	// F09：命令文本里不得出现 secret 明文——密钥执行时从 /dev/tty
	// 交互读入（预置环境变量时跳过），写完即 unset。
	if strings.Contains(cmd, "s3cr3t") {
		t.Fatalf("docker command must not contain the node secret:\n%s", cmd)
	}
	for _, want := range []string{
		"read -r -s OVO_NODE_SECRET < /dev/tty",
		"unset OVO_NODE_SECRET",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("docker command missing F09 step %q:\n%s", want, cmd)
		}
	}
	// 共存红线：容器形态不得引用脚本形态的 legacy 落位/命名。
	for _, banned := range []string{"/etc/flux_agent", "flux_agent.service", "--name flux_agent"} {
		if strings.Contains(cmd, banned) {
			t.Fatalf("docker command references legacy resource %q:\n%s", banned, cmd)
		}
	}
}

func TestBuildNodeDockerInstallCommandPrivileged(t *testing.T) {
	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true)
	if !strings.Contains(cmd, "--cap-add NET_ADMIN --privileged --restart unless-stopped") {
		t.Fatalf("privileged docker command malformed:\n%s", cmd)
	}
}

func TestBuildNodeDockerComposeInstallCommand(t *testing.T) {
	cmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	for _, want := range []string{
		"mkdir -p /opt/docker/ovo-agent",
		"cat > /opt/docker/ovo-agent/docker-compose.yaml <<'OVO_AGENT_COMPOSE_EOF' && docker compose -f /opt/docker/ovo-agent/docker-compose.yaml up -d\n",
		"    image: ghcr.io/yhfc1775-maker/ovo-agent:1.9.4\n",
		"    container_name: ovo-agent\n",
		"    network_mode: host\n",
		"      - NET_ADMIN\n",
		"    restart: unless-stopped\n",
		"      - /etc/ovo_agent:/etc/ovo_agent\n",
		"OVO_AGENT_COMPOSE_EOF\n",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("compose command missing %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "privileged: true") {
		t.Fatalf("unprivileged compose must not carry privileged:\n%s", cmd)
	}
	// compose 文件内不得出现 secret（secret 只落数据目录 config.json）。
	yamlStart := strings.Index(cmd, "services:")
	yamlEnd := strings.Index(cmd, "OVO_AGENT_COMPOSE_EOF\n")
	if yamlStart < 0 || yamlEnd < 0 || strings.Contains(cmd[yamlStart:yamlEnd], "s3cr3t") {
		t.Fatalf("compose yaml must not embed the node secret:\n%s", cmd)
	}
	for _, banned := range []string{"/etc/flux_agent", "--name flux_agent"} {
		if strings.Contains(cmd, banned) {
			t.Fatalf("compose command references legacy resource %q:\n%s", banned, cmd)
		}
	}
}

func TestBuildNodeDockerComposeInstallCommandPrivileged(t *testing.T) {
	cmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true)
	if !strings.Contains(cmd, "      - NET_ADMIN\n    privileged: true\n") {
		t.Fatalf("privileged compose command malformed:\n%s", cmd)
	}
}

// 默认实例（OVO_INSTANCE 未设）黄金：两种容器命令与定版字面量
// 逐字一致——单面板存量升级后重新生成的命令不得有任何漂移。
func TestBuildNodeDockerCommandsDefaultInstanceGolden(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")

	wantDocker := `{ command -v docker >/dev/null 2>&1 || { echo '❌ 本机未安装 Docker，请先安装 Docker 后再执行安装命令' >&2; exit 1; }; } && { docker image inspect ghcr.io/yhfc1775-maker/ovo-agent:1.9.4 >/dev/null 2>&1 || docker pull ghcr.io/yhfc1775-maker/ovo-agent:1.9.4 || exit 1; } && { if [ -z "${OVO_NODE_SECRET:-}" ]; then printf 'OVO 节点密钥: ' >&2; read -r -s OVO_NODE_SECRET < /dev/tty || { echo '❌ 无法从终端读取节点密钥（无 TTY 时请预置 OVO_NODE_SECRET 环境变量后重新执行）' >&2; exit 1; }; echo >&2; fi; case "$OVO_NODE_SECRET" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;; *) echo '❌ 节点密钥格式异常（应为 32 位小写十六进制），请重新执行并输入正确的密钥' >&2; exit 1;; esac; } && mkdir -p /etc/ovo_agent && (umask 077; OVO_AGENT_ADDR='wss://panel.example.com:443' OVO_AGENT_SECRET="$OVO_NODE_SECRET" sh -c 'printf "{\n  \"addr\": \"%s\",\n  \"secret\": \"%s\"\n}\n" "$OVO_AGENT_ADDR" "$OVO_AGENT_SECRET"' > /etc/ovo_agent/config.json) && chmod 600 /etc/ovo_agent/config.json && { [ -f /etc/ovo_agent/gost.json ] || (umask 077; printf '{}\n' > /etc/ovo_agent/gost.json); } && unset OVO_NODE_SECRET && { if command -v jq >/dev/null 2>&1; then jq -e . /etc/ovo_agent/config.json >/dev/null 2>&1 || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; elif command -v python3 >/dev/null 2>&1; then python3 -c 'import json,sys; json.load(open(sys.argv[1]))' /etc/ovo_agent/config.json || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; else echo '❌ 未找到 jq 或 python3，无法校验 config.json，请安装 jq 后重新执行（旧容器未动）' >&2; exit 1; fi; } && { docker rm -f ovo-agent >/dev/null 2>&1 || true; } && docker run -d --name ovo-agent --network host --cap-add NET_ADMIN --restart unless-stopped -v /etc/ovo_agent:/etc/ovo_agent ghcr.io/yhfc1775-maker/ovo-agent:1.9.4`
	if got := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false); got != wantDocker {
		t.Fatalf("default docker command drifted:\n got: %s\nwant: %s", got, wantDocker)
	}

	wantCompose := `{ command -v docker >/dev/null 2>&1 || { echo '❌ 本机未安装 Docker，请先安装 Docker 后再执行安装命令' >&2; exit 1; }; } && { docker compose version >/dev/null 2>&1 || { echo '❌ Docker Compose 插件未安装（docker compose version 失败），请先安装 Docker Compose 插件后再执行安装命令' >&2; exit 1; }; } && { docker image inspect ghcr.io/yhfc1775-maker/ovo-agent:1.9.4 >/dev/null 2>&1 || docker pull ghcr.io/yhfc1775-maker/ovo-agent:1.9.4 || exit 1; } && { if [ -z "${OVO_NODE_SECRET:-}" ]; then printf 'OVO 节点密钥: ' >&2; read -r -s OVO_NODE_SECRET < /dev/tty || { echo '❌ 无法从终端读取节点密钥（无 TTY 时请预置 OVO_NODE_SECRET 环境变量后重新执行）' >&2; exit 1; }; echo >&2; fi; case "$OVO_NODE_SECRET" in [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]) ;; *) echo '❌ 节点密钥格式异常（应为 32 位小写十六进制），请重新执行并输入正确的密钥' >&2; exit 1;; esac; } && mkdir -p /etc/ovo_agent && (umask 077; OVO_AGENT_ADDR='wss://panel.example.com:443' OVO_AGENT_SECRET="$OVO_NODE_SECRET" sh -c 'printf "{\n  \"addr\": \"%s\",\n  \"secret\": \"%s\"\n}\n" "$OVO_AGENT_ADDR" "$OVO_AGENT_SECRET"' > /etc/ovo_agent/config.json) && chmod 600 /etc/ovo_agent/config.json && { [ -f /etc/ovo_agent/gost.json ] || (umask 077; printf '{}\n' > /etc/ovo_agent/gost.json); } && unset OVO_NODE_SECRET && { if command -v jq >/dev/null 2>&1; then jq -e . /etc/ovo_agent/config.json >/dev/null 2>&1 || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; elif command -v python3 >/dev/null 2>&1; then python3 -c 'import json,sys; json.load(open(sys.argv[1]))' /etc/ovo_agent/config.json || { echo '❌ config.json 写入后校验失败（JSON 解析错误），已中止，未删除旧容器' >&2; exit 1; }; else echo '❌ 未找到 jq 或 python3，无法校验 config.json，请安装 jq 后重新执行（旧容器未动）' >&2; exit 1; fi; } && mkdir -p /opt/docker/ovo-agent && cat > /opt/docker/ovo-agent/docker-compose.yaml <<'OVO_AGENT_COMPOSE_EOF' && docker compose -f /opt/docker/ovo-agent/docker-compose.yaml up -d
services:
  ovo-agent:
    image: ghcr.io/yhfc1775-maker/ovo-agent:1.9.4
    container_name: ovo-agent
    network_mode: host
    cap_add:
      - NET_ADMIN
    restart: unless-stopped
    volumes:
      - /etc/ovo_agent:/etc/ovo_agent
OVO_AGENT_COMPOSE_EOF
`
	if got := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false); got != wantCompose {
		t.Fatalf("default compose command drifted:\n got: %q\nwant: %q", got, wantCompose)
	}
}

// 实例键校验：只有白名单形态的值才参与派生，其余一律回退默认
// 实例——该值拼进容器名与宿主机路径，杜绝穿越与注入。
func TestPanelInstanceID(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"east", "east"},
		{"panel-2", "panel-2"},
		{"a_b", "a_b"},
		{" east ", "east"},
		{"East", ""},
		{"-east", ""},
		{"ea st", ""},
		{"ea/st", ""},
		{"ea.st", ""},
		{"../x", ""},
		{strings.Repeat("a", 32), strings.Repeat("a", 32)},
		{strings.Repeat("a", 33), ""},
	}
	for _, tc := range cases {
		t.Setenv(panelInstanceEnv, tc.in)
		if got := panelInstanceID(); got != tc.want {
			t.Fatalf("panelInstanceID with env %q = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// 实例键非空：容器名、数据目录、Compose 落位三处统一带后缀，且命
// 令不得再命中默认实例的任何资源（否则仍会覆写/rm 对方 agent）。
func TestBuildNodeDockerCommandsWithInstance(t *testing.T) {
	t.Setenv(panelInstanceEnv, "east")

	dockerCmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	for _, want := range []string{
		"mkdir -p /etc/ovo_agent-east",
		"> /etc/ovo_agent-east/config.json",
		"chmod 600 /etc/ovo_agent-east/config.json",
		"docker rm -f ovo-agent-east",
		"docker run -d --name ovo-agent-east --network host",
		"-v /etc/ovo_agent-east:/etc/ovo_agent ",
	} {
		if !strings.Contains(dockerCmd, want) {
			t.Fatalf("instance docker command missing %q:\n%s", want, dockerCmd)
		}
	}
	for _, banned := range []string{
		"mkdir -p /etc/ovo_agent ",
		"> /etc/ovo_agent/config.json",
		"docker rm -f ovo-agent ",
		"docker rm -f ovo-agent>",
		"--name ovo-agent ",
		"-v /etc/ovo_agent:",
		"ovo_agent-east:/etc/ovo_agent-east",
	} {
		if strings.Contains(dockerCmd, banned) {
			t.Fatalf("instance docker command still references default resource %q:\n%s", banned, dockerCmd)
		}
	}
	// 挂载结构断言：源＝宿主机后缀目录、目标＝镜像锚点（无特权与
	// 特权两种形态共用同一挂载段）。
	for _, cmd := range []string{dockerCmd, buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true)} {
		src, dst := dockerMountSourceTarget(t, cmd)
		if src != "/etc/ovo_agent-east" || dst != agentDataBaseDir {
			t.Fatalf("instance docker mount = %q -> %q, want /etc/ovo_agent-east -> %q:\n%s", src, dst, agentDataBaseDir, cmd)
		}
	}

	composeCmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	for _, want := range []string{
		"mkdir -p /opt/docker/ovo-agent-east",
		"cat > /opt/docker/ovo-agent-east/docker-compose.yaml",
		"docker compose -f /opt/docker/ovo-agent-east/docker-compose.yaml up -d",
		"  ovo-agent-east:\n",
		"    container_name: ovo-agent-east\n",
		"      - /etc/ovo_agent-east:/etc/ovo_agent\n",
	} {
		if !strings.Contains(composeCmd, want) {
			t.Fatalf("instance compose command missing %q:\n%s", want, composeCmd)
		}
	}
	for _, banned := range []string{
		"/opt/docker/ovo-agent/",
		"  ovo-agent:\n",
		"    container_name: ovo-agent\n",
		"      - /etc/ovo_agent:",
		"ovo_agent-east:/etc/ovo_agent-east",
	} {
		if strings.Contains(composeCmd, banned) {
			t.Fatalf("instance compose command still references default resource %q:\n%s", banned, composeCmd)
		}
	}
	// 挂载结构断言（compose 卷行）：源＝宿主机后缀目录、目标＝镜
	// 像锚点；特权形态同断。
	for _, cmd := range []string{composeCmd, buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true)} {
		src, dst := composeMountSourceTarget(t, cmd)
		if src != "/etc/ovo_agent-east" || dst != agentDataBaseDir {
			t.Fatalf("instance compose mount = %q -> %q, want /etc/ovo_agent-east -> %q:\n%s", src, dst, agentDataBaseDir, cmd)
		}
	}
}

// dockerMountSourceTarget 抽取 docker run 命令里 -v 的源与目标。
// F01 预检段含 `command -v docker`，故须先定位 docker run 再找 -v。
func dockerMountSourceTarget(t *testing.T, cmd string) (string, string) {
	t.Helper()
	run := strings.Index(cmd, "docker run")
	if run < 0 {
		t.Fatalf("command has no docker run:\n%s", cmd)
	}
	cmd = cmd[run:]
	i := strings.Index(cmd, " -v ")
	if i < 0 {
		t.Fatalf("command has no -v mount:\n%s", cmd)
	}
	rest := cmd[i+len(" -v "):]
	j := strings.IndexByte(rest, ' ')
	if j < 0 {
		t.Fatalf("cannot parse -v mount in:\n%s", cmd)
	}
	src, dst, ok := strings.Cut(rest[:j], ":")
	if !ok {
		t.Fatalf("malformed -v mount %q in:\n%s", rest[:j], cmd)
	}
	return src, dst
}

// composeMountSourceTarget 抽取 compose 卷行的源与目标。
func composeMountSourceTarget(t *testing.T, cmd string) (string, string) {
	t.Helper()
	const marker = "    volumes:\n      - "
	i := strings.Index(cmd, marker)
	if i < 0 {
		t.Fatalf("command has no compose volume line:\n%s", cmd)
	}
	rest := cmd[i+len(marker):]
	j := strings.IndexByte(rest, '\n')
	if j < 0 {
		t.Fatalf("cannot parse compose volume line in:\n%s", cmd)
	}
	src, dst, ok := strings.Cut(rest[:j], ":")
	if !ok {
		t.Fatalf("malformed compose volume %q in:\n%s", rest[:j], cmd)
	}
	return src, dst
}

// gost.json 播种（RM 收口景 2 定因）：容器形态的生成命令只写
// config.json 时，新节点首启必死——agent 的配置加载要求 gost.json
// 存在（脚本形态由 install.sh 在安装时写初始 {}），容器无限重启、
// 节点永不上线。生成命令必须在写 config.json 的同一步播种
// gost.json：已存在则绝不覆盖（文件承载节点运行状态，重跑安装
// 命令是升级/重装路径，覆写即毁状态），且播种须在拉起容器之前。
func gostSeedSegment(dataDir string) string {
	return `{ [ -f ` + dataDir + `/gost.json ] || (umask 077; printf '{}\n' > ` + dataDir + `/gost.json); }`
}

func TestBuildNodeDockerCommandsSeedGostJSON(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	// 两种容器形态（默认实例）：播种段逐字在位且位于拉起容器之前。
	dockerCmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if !strings.Contains(dockerCmd, gostSeedSegment("/etc/ovo_agent")) {
		t.Fatalf("docker command missing gost.json seed segment:\n%s", dockerCmd)
	}
	if i, j := strings.Index(dockerCmd, "/gost.json"), strings.Index(dockerCmd, "docker run"); i < 0 || j < 0 || i > j {
		t.Fatalf("gost.json seed must precede docker run:\n%s", dockerCmd)
	}
	composeCmd := buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if !strings.Contains(composeCmd, gostSeedSegment("/etc/ovo_agent")) {
		t.Fatalf("compose command missing gost.json seed segment:\n%s", composeCmd)
	}
	if i, j := strings.Index(composeCmd, "/gost.json"), strings.Index(composeCmd, "docker compose -f "); i < 0 || j < 0 || i > j {
		t.Fatalf("gost.json seed must precede docker compose up:\n%s", composeCmd)
	}
	// 特权形态同带播种段（共用写配置步）。
	for _, cmd := range []string{
		buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true),
		buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", true),
	} {
		if !strings.Contains(cmd, gostSeedSegment("/etc/ovo_agent")) {
			t.Fatalf("privileged command missing gost.json seed segment:\n%s", cmd)
		}
	}
	// 脚本形态不经本步（install.sh 自行播种），不得混入容器口径。
	if strings.Contains(buildNodeInstallCommand("1.9.4", "wss://panel.example.com:443"), "gost.json") {
		t.Fatalf("script-form command must not carry the container gost.json seed")
	}
}

// 实例键非空：播种段落在带后缀的宿主机数据目录（与 config.json
// 同目录），不得漏到默认实例目录。
func TestBuildNodeDockerCommandsSeedGostJSONWithInstance(t *testing.T) {
	t.Setenv(panelInstanceEnv, "east")
	for _, cmd := range []string{
		buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false),
		buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false),
	} {
		if !strings.Contains(cmd, gostSeedSegment("/etc/ovo_agent-east")) {
			t.Fatalf("instance command missing suffixed gost.json seed segment:\n%s", cmd)
		}
		if strings.Contains(cmd, "/etc/ovo_agent/gost.json") {
			t.Fatalf("instance command seeds the default instance's gost.json:\n%s", cmd)
		}
	}
}

// 播种语义实跑：把生成命令里的数据目录/Compose 落位换成临时目录、
// docker 以桩代替，整条命令在 sh 下执行——首跑须写出 {} 的
// gost.json，重跑（升级/重装）不得覆写已存在的 gost.json 内容，
// config.json 则每跑必写。
func TestBuildNodeDockerCommandsSeedGostJSONFunctional(t *testing.T) {
	t.Setenv(panelInstanceEnv, "")
	// F09：生成命令不再含 secret 明文——执行时从环境变量取值
	// （预置即跳过 /dev/tty 提示），此处以预置值跑通全链路。
	// A-2：预置值同样过 32 位 hex 格式校验，故用合法 secret。
	t.Setenv("OVO_NODE_SECRET", f09Secret)
	binDir := t.TempDir()
	stub := "#!/bin/sh\nexit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	run := func(t *testing.T, cmd, dataDir, composeDir string) {
		t.Helper()
		cmd = strings.ReplaceAll(cmd, "/opt/docker/ovo-agent", composeDir)
		cmd = strings.ReplaceAll(cmd, "/etc/ovo_agent", dataDir)
		c := exec.Command("sh", "-c", cmd)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("generated command failed: %v\n%s\ncommand:\n%s", err, out, cmd)
		}
	}
	check := func(t *testing.T, cmd string) {
		t.Helper()
		dataDir := t.TempDir()
		composeDir := t.TempDir()
		run(t, cmd, dataDir, composeDir)
		gostPath := filepath.Join(dataDir, "gost.json")
		b, err := os.ReadFile(gostPath)
		if err != nil {
			t.Fatalf("gost.json not seeded by generated command: %v", err)
		}
		if strings.TrimSpace(string(b)) != "{}" {
			t.Fatalf("seeded gost.json = %q, want {}", b)
		}
		if b, err := os.ReadFile(filepath.Join(dataDir, "config.json")); err != nil || !strings.Contains(string(b), f09Secret) {
			t.Fatalf("config.json missing or wrong after generated command: %v %q", err, b)
		}
		// 重跑：gost.json 已带状态，不得被覆写；config.json 照写。
		if err := os.WriteFile(gostPath, []byte("{\"services\":[\"live\"]}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(t, cmd, dataDir, composeDir)
		b, err = os.ReadFile(gostPath)
		if err != nil || strings.TrimSpace(string(b)) != `{"services":["live"]}` {
			t.Fatalf("rerun overwrote live gost.json: %v %q", err, b)
		}
	}
	check(t, buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false))
	check(t, buildNodeDockerComposeInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false))
}

// 实例键不合规：整体回退默认实例命名，畸形值不得漏进命令。
func TestBuildNodeDockerCommandsInvalidInstanceFallsBack(t *testing.T) {
	t.Setenv(panelInstanceEnv, "Bad/Name")
	cmd := buildNodeDockerInstallCommand(agentImageRef("1.9.4"), "wss://panel.example.com:443", false)
	if !strings.Contains(cmd, "--name ovo-agent --network host") {
		t.Fatalf("invalid instance must fall back to default naming:\n%s", cmd)
	}
	if strings.Contains(cmd, "Bad") {
		t.Fatalf("invalid instance value must not leak into the command:\n%s", cmd)
	}
}
