package socket

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 2.1.35→2.1.37 生产事故：flmx 世代节点被误判为自管理安装，面板
// 升级走了 setsid 自重启分支；脚本杀掉旧进程后，systemd 的
// KillMode=control-group 清理把仍在服务 cgroup 里的脚本一并
// SIGTERM 掉，mv 新二进制之前脚本已死，服务 dead、新二进制滞留
// 临时文件，全节点离线。本文件覆盖三项修复：
//  1. 自重启脚本在 systemd 下经 systemd-run --scope 脱离服务 cgroup；
// 2. agentInstallServiceManaged 以 live 服务存在性为准，判定里
// 没有任何名字名单；
//  3. 生成的重启脚本首行 trap '' TERM。

// --- (a)/(b): launcher selection ---

func TestAgentSelfRestartScriptCommandSystemd(t *testing.T) {
	name, args := agentSelfRestartScriptCommand(true, "echo hi")
	if name != "systemd-run" {
		t.Fatalf("systemd launcher = %q, want systemd-run", name)
	}
	want := []string{"--quiet", "--scope", "/bin/sh", "-c", "echo hi"}
	if len(args) != len(want) {
		t.Fatalf("systemd launcher args = %q, want %q", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("systemd launcher args = %q, want %q", args, want)
		}
	}
}

func TestAgentSelfRestartScriptCommandNoSystemd(t *testing.T) {
	name, args := agentSelfRestartScriptCommand(false, "echo hi")
	if name != "setsid" {
		t.Fatalf("non-systemd launcher = %q, want setsid", name)
	}
	want := []string{"/bin/sh", "-c", "echo hi"}
	if len(args) != len(want) {
		t.Fatalf("non-systemd launcher args = %q, want %q", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("non-systemd launcher args = %q, want %q", args, want)
		}
	}
}

// fakeLauncherBin drops an executable shell script named bin in dir
// that appends its argv (one per line) to marker, so a test can see
// exactly which launcher the code exec'd.
func fakeLauncherBin(t *testing.T, dir, bin, marker string) {
	t.Helper()
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> " + marker + "; done\n"
	if err := os.WriteFile(filepath.Join(dir, bin), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readLauncherArgs(t *testing.T, marker string) []string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if data, err := os.ReadFile(marker); err == nil && len(data) > 0 {
			return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		}
		if time.Now().After(deadline) {
			t.Fatalf("launcher did not run within 5s (no marker %s)", marker)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLaunchAgentSelfRestartScriptUsesSystemdRun(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "args")
	fakeLauncherBin(t, dir, "systemd-run", marker)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	orig := agentSelfRestartUnderSystemd
	agentSelfRestartUnderSystemd = func() bool { return true }
	t.Cleanup(func() { agentSelfRestartUnderSystemd = orig })

	if err := launchAgentSelfRestartScript("echo self-restart-marker-42"); err != nil {
		t.Fatalf("launchAgentSelfRestartScript: %v", err)
	}
	args := readLauncherArgs(t, marker)
	want := []string{"--quiet", "--scope", "/bin/sh", "-c", "echo self-restart-marker-42"}
	if len(args) != len(want) {
		t.Fatalf("systemd-run argv = %q, want %q", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("systemd-run argv = %q, want %q", args, want)
		}
	}
}

func TestLaunchAgentSelfRestartScriptFallsBackToSetsid(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "args")
	fakeLauncherBin(t, dir, "setsid", marker)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	orig := agentSelfRestartUnderSystemd
	agentSelfRestartUnderSystemd = func() bool { return false }
	t.Cleanup(func() { agentSelfRestartUnderSystemd = orig })

	if err := launchAgentSelfRestartScript("echo self-restart-marker-43"); err != nil {
		t.Fatalf("launchAgentSelfRestartScript: %v", err)
	}
	args := readLauncherArgs(t, marker)
	want := []string{"/bin/sh", "-c", "echo self-restart-marker-43"}
	if len(args) != len(want) {
		t.Fatalf("setsid argv = %q, want %q", args, want)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Fatalf("setsid argv = %q, want %q", args, want)
		}
	}
}

// --- (c): unit-existence check ---

func unitProbeWith(systemdRuntime bool, bins map[string]bool, loadState map[string]string, loadErr bool, files map[string]bool) agentServiceUnitProbe {
	return agentServiceUnitProbe{
		lookPath: func(name string) (string, error) {
			if bins[name] {
				return "/usr/bin/" + name, nil
			}
			return "", errors.New("not found")
		},
		runCommand: func(name string, args ...string) (string, error) {
			if loadErr {
				return "", errors.New("systemctl failed")
			}
			unit := ""
			if len(args) > 1 {
				unit = args[1]
			}
			return loadState[unit], nil
		},
		fileExists: func(path string) bool {
			return files[path]
		},
		dirExists: func(path string) bool {
			return systemdRuntime && path == "/run/systemd/system"
		},
	}
}

func TestAgentServiceUnitExistsWith(t *testing.T) {
	bins := map[string]bool{"systemctl": true}
	cases := []struct {
		name       string
		probe      agentServiceUnitProbe
		unit       string
		wantExists bool
		wantKnown  bool
	}{
		{
			name:       "systemctl loaded",
			probe:      unitProbeWith(true, bins, map[string]string{"flmx_agent": "loaded"}, false, nil),
			unit:       "flmx_agent",
			wantExists: true, wantKnown: true,
		},
		{
			name:       "systemctl not-found",
			probe:      unitProbeWith(true, bins, map[string]string{"ovo_agent": "not-found"}, false, nil),
			unit:       "ovo_agent",
			wantExists: false, wantKnown: true,
		},
		{
			name:       "systemctl masked is not existing",
			probe:      unitProbeWith(true, bins, map[string]string{"ovo_agent": "masked"}, false, nil),
			unit:       "ovo_agent",
			wantExists: false, wantKnown: true,
		},
		{
			name:       "no systemctl, unit file in /etc",
			probe:      unitProbeWith(true, map[string]bool{}, nil, false, map[string]bool{"/etc/systemd/system/flux_agent.service": true}),
			unit:       "flux_agent",
			wantExists: true, wantKnown: true,
		},
		{
			name:       "no systemctl, unit file in /usr/lib",
			probe:      unitProbeWith(true, map[string]bool{}, nil, false, map[string]bool{"/usr/lib/systemd/system/ovo_agent.service": true}),
			unit:       "ovo_agent",
			wantExists: true, wantKnown: true,
		},
		{
			name:       "no systemctl, no unit file anywhere",
			probe:      unitProbeWith(true, map[string]bool{}, nil, false, map[string]bool{}),
			unit:       "ovo_agent",
			wantExists: false, wantKnown: true,
		},
		{
			name:       "systemctl query fails, unit file answers",
			probe:      unitProbeWith(true, bins, nil, true, map[string]bool{"/etc/systemd/system/ovo_agent.service": true}),
			unit:       "ovo_agent",
			wantExists: true, wantKnown: true,
		},
		{
			name:       "no systemd runtime, answer unknown",
			probe:      unitProbeWith(false, bins, map[string]string{"ovo_agent": "loaded"}, false, map[string]bool{"/etc/systemd/system/ovo_agent.service": true}),
			unit:       "ovo_agent",
			wantExists: false, wantKnown: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotExists, gotKnown := agentServiceUnitExistsWith(tc.unit, tc.probe)
			if gotExists != tc.wantExists || gotKnown != tc.wantKnown {
				t.Fatalf("agentServiceUnitExistsWith(%q) = (%v, %v), want (%v, %v)",
					tc.unit, gotExists, gotKnown, tc.wantExists, tc.wantKnown)
			}
		})
	}
}

// stubUnitExists replaces the live service-existence check with a
// table: layouts in present have a service, everything else does
// not. It stubs agentLayoutServiceExists (the verdict's only seam),
// so the cases below prove the verdict follows service existence,
// not any name.
func stubUnitExists(t *testing.T, present map[string]bool) {
	t.Helper()
	orig := agentLayoutServiceExists
	agentLayoutServiceExists = func(name string) bool {
		return present[name]
	}
	t.Cleanup(func() { agentLayoutServiceExists = orig })
}

func TestAgentInstallServiceManagedUnitExists(t *testing.T) {
	// The 2.1.35 miss, replayed: /etc/flmx_agent/flmx_agent with a
	// live flmx_agent service must be service-managed — no name list
	// is consulted anywhere in this verdict.
	stubUnitExists(t, map[string]bool{"flmx_agent": true})
	if !agentInstallServiceManaged("/etc/flmx_agent/flmx_agent") {
		t.Fatalf("flmx_agent with a live service must be service-managed")
	}
	// A made-up future generation: its own live service proves the
	// service manages it, whatever the name is.
	stubUnitExists(t, map[string]bool{"ovo_agent2": true})
	if !agentInstallServiceManaged("/etc/ovo_agent2/ovo_agent2") {
		t.Fatalf("a future layout name with a live service must be service-managed")
	}
	// Same future name, service absent: not managed — the restart must
	// not address a service that does not exist.
	stubUnitExists(t, map[string]bool{})
	if agentInstallServiceManaged("/etc/ovo_agent2/ovo_agent2") {
		t.Fatalf("a future layout name without a service must not be service-managed")
	}
	// Any layout name, service deleted: no service, no service
	// management — the self-restart path (now systemd-run escaped)
	// owns the restart.
	stubUnitExists(t, map[string]bool{})
	if agentInstallServiceManaged("/etc/ovo_agent/ovo_agent") {
		t.Fatalf("a layout without a service must not be service-managed")
	}
	// Non-layout paths never consult any service: even a stub that
	// answers "exists" for every service must not make a scratch copy
	// service-managed (F-R2B-V2-05).
	stubUnitExists(t, map[string]bool{"ovo_agent": true})
	for _, path := range []string{
		"/root/scratch/ovo_agent",
		"/root/scratch/ovo_agent/ovo_agent",
		"/opt/other/ovo_agent",
		"/usr/local/bin/ovo_agent",
		"/etc/ovo_agent/flux_agent",
	} {
		if agentInstallServiceManaged(path) {
			t.Fatalf("non-layout path %q must not be service-managed", path)
		}
	}
}

// agentLayoutServiceExists 的接线：systemd 侧能回答时以它为准，
// 回答不了（无 systemd 运行时）才问 OpenRC init 脚本；两边都
// 没有才是“无服务”。判定里没有任何名字名单。
func TestAgentLayoutServiceExistsWiring(t *testing.T) {
	origUnit := agentServiceUnitExists
	origOpenRC := agentOpenRCServiceExists
	t.Cleanup(func() {
		agentServiceUnitExists = origUnit
		agentOpenRCServiceExists = origOpenRC
	})
	setUnit := func(exists, known bool) {
		agentServiceUnitExists = func(unit string) (bool, bool) { return exists, known }
	}
	setOpenRC := func(exists bool) {
		agentOpenRCServiceExists = func(name string) bool { return exists }
	}

	// systemd 侧 loaded → 有服务（OpenRC 不问）。
	setUnit(true, true)
	setOpenRC(false)
	if !agentLayoutServiceExists("flmx_agent") {
		t.Fatalf("systemd loaded must mean the service exists")
	}
	// systemd 侧 not-found → 无服务（OpenRC 不问）。
	setUnit(false, true)
	setOpenRC(true)
	if agentLayoutServiceExists("flmx_agent") {
		t.Fatalf("systemd not-found must mean the service does not exist")
	}
	// 无 systemd 运行时 → 问 OpenRC：init 脚本在即有服务。
	setUnit(false, false)
	setOpenRC(true)
	if !agentLayoutServiceExists("flmx_agent") {
		t.Fatalf("no systemd runtime with an OpenRC init script must mean the service exists")
	}
	// 两边都没有 → 无服务，且与名字叫什么无关。
	setUnit(false, false)
	setOpenRC(false)
	for _, name := range []string{"ovo_agent", "flux_agent", "flmx_agent", "ovo_agent2"} {
		if agentLayoutServiceExists(name) {
			t.Fatalf("no systemd unit and no OpenRC script must mean no service, got exists for %q", name)
		}
	}
}

// A future layout name that is judged service-managed must also get
// its OWN service name in generated scripts — never the ovo_agent
// fallback (which would stop/start another install's service).
func TestAgentServiceNameForFutureLayout(t *testing.T) {
	if got := agentServiceNameFor("/etc/ovo_agent2/ovo_agent2"); got != "ovo_agent2" {
		t.Fatalf("agentServiceNameFor future layout = %q, want ovo_agent2", got)
	}
	script, err := buildAgentRestartScriptFor(serviceManagerSystemd,
		"/etc/ovo_agent2/.ovo_agent2.upgrade-1", "/etc/ovo_agent2/ovo_agent2", "/etc/ovo_agent2/ovo_agent2.old")
	if err != nil {
		t.Fatalf("build restart script: %v", err)
	}
	if !strings.Contains(script, "systemctl stop ovo_agent2") {
		t.Fatalf("future-layout script must stop its own unit:\n%s", script)
	}
	if strings.Contains(script, "systemctl stop ovo_agent;") {
		t.Fatalf("future-layout script must not address the ovo_agent unit:\n%s", script)
	}
}

// --- (d): generated restart scripts start with trap '' TERM ---

func TestGeneratedRestartScriptsStartWithTermTrap(t *testing.T) {
	self := selfCtxForTest()
	builders := map[string]func() (string, error){
		"self upgrade": func() (string, error) {
			return buildAgentRestartScriptSelf(
				"/root/scratch-r2b2-high/.ovo_agent.upgrade-1",
				"/root/scratch-r2b2-high/ovo_agent",
				"/root/scratch-r2b2-high/ovo_agent.old", self)
		},
		"self rollback": func() (string, error) {
			return buildAgentRollbackScriptSelf(
				"/root/scratch-r2b2-high/ovo_agent.old",
				"/root/scratch-r2b2-high/ovo_agent", self)
		},
		"service upgrade": func() (string, error) {
			return buildAgentRestartScriptFor(serviceManagerSystemd,
				"/etc/ovo_agent/.ovo_agent.upgrade-1",
				"/etc/ovo_agent/ovo_agent", "/etc/ovo_agent/ovo_agent.old")
		},
		"service rollback": func() (string, error) {
			return buildAgentRollbackScriptFor(serviceManagerSystemd,
				"/etc/ovo_agent/ovo_agent.old", "/etc/ovo_agent/ovo_agent")
		},
	}
	for name, build := range builders {
		script, err := build()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.HasPrefix(script, "trap '' TERM") {
			t.Fatalf("%s script must start with trap '' TERM, starts with: %.80q", name, script)
		}
	}
}
