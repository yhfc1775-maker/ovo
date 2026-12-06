package socket

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 卸载路定时重启单元的归属守卫（D41-01 相邻缺口）：与 disable
// 路同口径——先认安装、再判服务管理、删前做内容归属认领。手工
// 副本与不可识别名直接拒绝，不删别人的单元；正常卸载删自己
// 的单元。全部指向临时树，绝不触碰真实 /etc 与真实服务。

func stubUninstallRestartUnitsEnv(t *testing.T) *[][2]string {
	t.Helper()
	dir := t.TempDir()
	oldDir := restartScheduleUnitDir
	restartScheduleUnitDir = dir
	t.Cleanup(func() { restartScheduleUnitDir = oldDir })

	// 调优文件集指向临时树（stubHostCleanupTree 同口径），避免
	// 清理触碰真实 /etc。
	old := struct {
		kernel, limits, bbr, gai, gaiBak, rpsUnit, rpsScript string
		snapshot                                             string
		oldConf, legacy, bbrMod, shapeUnit                   string
	}{
		tuneKernelConfPath, tuneLimitsConfPath, tuneBBRConfPath, tuneGaiConfPath, tuneGaiBackupPath,
		tuneRPSUnitPath, tuneRPSScriptPath, tuneKernelSnapshotPath,
		oldTuneConfPath, legacyTuneConfPath, oldTuneBBRModulePath, oldTuneShapeUnitPath,
	}
	tuneKernelConfPath = filepath.Join(dir, "kernel.conf")
	tuneLimitsConfPath = filepath.Join(dir, "limits.conf")
	tuneBBRConfPath = filepath.Join(dir, "bbr.conf")
	tuneGaiConfPath = filepath.Join(dir, "gai.conf")
	tuneGaiBackupPath = filepath.Join(dir, "gai.conf.bak")
	tuneRPSUnitPath = filepath.Join(dir, "rps.service")
	tuneRPSScriptPath = filepath.Join(dir, "rps.sh")
	tuneKernelSnapshotPath = filepath.Join(dir, "snapshot.json")
	oldTuneConfPath = filepath.Join(dir, "old.conf")
	legacyTuneConfPath = filepath.Join(dir, "legacy.conf")
	oldTuneBBRModulePath = filepath.Join(dir, "bbr-mod.conf")
	oldTuneShapeUnitPath = filepath.Join(dir, "qdisc.service")
	t.Cleanup(func() {
		tuneKernelConfPath, tuneLimitsConfPath, tuneBBRConfPath = old.kernel, old.limits, old.bbr
		tuneGaiConfPath, tuneGaiBackupPath = old.gai, old.gaiBak
		tuneRPSUnitPath, tuneRPSScriptPath = old.rpsUnit, old.rpsScript
		tuneKernelSnapshotPath = old.snapshot
		oldTuneConfPath, legacyTuneConfPath = old.oldConf, old.legacy
		oldTuneBBRModulePath, oldTuneShapeUnitPath = old.bbrMod, old.shapeUnit
	})

	oldCmd, oldLook := tuneCommand, tuneLookPath
	calls := &[][2]string{}
	tuneCommand = func(ctx context.Context, name string, args ...string) (string, error) {
		*calls = append(*calls, [2]string{name, strings.Join(args, " ")})
		return "", nil
	}
	tuneLookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	t.Cleanup(func() { tuneCommand, tuneLookPath = oldCmd, oldLook })

	// 卸载路用 uninstallInContainer 判 systemd：非容器形态，
	// systemctl 步走 tuneCommand 桩，可断言拒绝路零调用。
	oldContainer := uninstallInContainer
	uninstallInContainer = func() bool { return false }
	t.Cleanup(func() { uninstallInContainer = oldContainer })

	// 服务管理安装须有布局服务在位（与 stubRestartScheduleEnv
	// 同口径）；非布局路径不查探针，拒绝路测试不受影响。
	oldUnit := agentServiceUnitExists
	agentServiceUnitExists = func(unit string) (bool, bool) { return true, true }
	t.Cleanup(func() { agentServiceUnitExists = oldUnit })

	stubLegacyFootprint(t, false)
	return calls
}

func setUninstallBinary(t *testing.T, path string) {
	t.Helper()
	oldExe := uninstallBinaryPath
	uninstallBinaryPath = func() (string, error) { return path, nil }
	t.Cleanup(func() { uninstallBinaryPath = oldExe })
}

// writeRestartUnitPair 写一对重启单元与 marker：派生名对按
// install 派生、服务内容重启 target；旧固定名对的服务内容同
// 样重启 target（即属于 target 安装）。
func writeRestartUnitPair(t *testing.T, install, target string) (timer, service, marker, legacyTimer, legacyService, legacyMarker string) {
	t.Helper()
	timer = filepath.Join(restartScheduleUnitDir, restartTimerUnitNameFor(install))
	service = filepath.Join(restartScheduleUnitDir, restartServiceUnitNameFor(install))
	marker = filepath.Join(restartScheduleUnitDir, restartReloadMarkerNameFor(install))
	legacyTimer = filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName)
	legacyService = filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName)
	legacyMarker = filepath.Join(restartScheduleUnitDir, legacyRestartReloadMarkerName)
	for path, body := range map[string]string{
		timer:         renderRestartTimerUnit(restartScheduleSetting{Enabled: true, Time: "03:15"}, restartServiceUnitNameFor(install)),
		service:       renderRestartServiceUnit(target),
		marker:        "pending\n",
		legacyTimer:   renderRestartTimerUnit(restartScheduleSetting{Enabled: true, Time: "04:00"}, legacyRestartServiceUnitName),
		legacyService: renderRestartServiceUnit(target),
		legacyMarker:  "pending\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return timer, service, marker, legacyTimer, legacyService, legacyMarker
}

func assertRestartFilesExist(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unit %s must survive, stat: %v", p, err)
		}
	}
}

func assertRestartFilesGone(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unit %s must be removed, stat: %v", p, err)
		}
	}
}

// 正常卸载删自己单元：服务管理下的本安装卸载时，派生名对、
// 旧固定名对（内容认领属于本安装）与两件 marker 都须删净。
func TestCleanupHostTuningFilesRemovesOwnRestartUnits(t *testing.T) {
	calls := stubUninstallRestartUnitsEnv(t)
	setUninstallBinary(t, "/etc/ovo_agent/ovo_agent")
	timer, service, marker, legacyTimer, legacyService, legacyMarker := writeRestartUnitPair(t, "ovo_agent", "ovo_agent")

	rep := cleanupHostTuningFiles()
	if len(rep.Failed) != 0 || len(rep.Skipped) != 0 {
		t.Fatalf("report = %+v, want clean removal", rep)
	}
	assertRestartFilesGone(t, timer, service, marker, legacyTimer, legacyService, legacyMarker)
	if len(rep.Removed) != 6 {
		t.Fatalf("removed = %v, want the 6 restart files", rep.Removed)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 1 {
		t.Fatalf("expected one disable of the derived timer, got %v", *calls)
	}
	if countCall(*calls, "disable --now "+legacyRestartTimerUnitName) != 1 {
		t.Fatalf("expected one disable of the legacy timer, got %v", *calls)
	}
	if countCall(*calls, "daemon-reload") != 1 {
		t.Fatalf("expected one daemon-reload, got %v", *calls)
	}
}

// 手工副本卸载不删在用单元：/tmp/ovo_agent 副本按二进制名派生
// 出的单元名与在用安装（/etc/ovo_agent，服务管理）同名，卸载
// 路必须拒绝，在用安装的派生名对与旧固定名对原封不动。
func TestCleanupHostTuningFilesScratchCopyLeavesLiveRestartUnits(t *testing.T) {
	calls := stubUninstallRestartUnitsEnv(t)
	timer, service, marker, legacyTimer, legacyService, legacyMarker := writeRestartUnitPair(t, "ovo_agent", "ovo_agent")
	before := map[string][]byte{}
	for _, p := range []string{timer, service, marker, legacyTimer, legacyService, legacyMarker} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		before[p] = b
	}

	setUninstallBinary(t, "/tmp/ovo_agent/ovo_agent")
	*calls = nil
	rep := cleanupHostTuningFiles()

	assertRestartFilesExist(t, timer, service, marker, legacyTimer, legacyService, legacyMarker)
	for p, b := range before {
		if got, _ := os.ReadFile(p); string(got) != string(b) {
			t.Fatalf("live unit %s must be untouched by a scratch copy's uninstall", p)
		}
	}
	joined := strings.Join(rep.Skipped, "\n")
	if !strings.Contains(joined, timer) || !strings.Contains(joined, legacyTimer) {
		t.Fatalf("skipped = %v, want the live derived and legacy units named", rep.Skipped)
	}
	if len(rep.Removed) != 0 {
		t.Fatalf("removed = %v, want nothing removed", rep.Removed)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 0 {
		t.Fatalf("scratch uninstall must never disable the live timer, got %v", *calls)
	}
	if countCall(*calls, "disable --now "+legacyRestartTimerUnitName) != 0 {
		t.Fatalf("scratch uninstall must never disable the legacy timer, got %v", *calls)
	}
	if countCall(*calls, "daemon-reload") != 0 {
		t.Fatalf("refused uninstall must not daemon-reload, got %v", *calls)
	}
}

// 名字不可识别的副本卸载不删旧固定名单元：D39-01 的旧固定名
// 退回口会无归属删掉另一安装的旧计划，认不出安装时宁可拒绝。
func TestCleanupHostTuningFilesUnrecognizedBinaryLeavesLegacyRestartUnits(t *testing.T) {
	calls := stubUninstallRestartUnitsEnv(t)
	timer, service, marker, legacyTimer, legacyService, legacyMarker := writeRestartUnitPair(t, "ovo_agent", "ovo_agent")

	setUninstallBinary(t, "/opt/other/tool")
	*calls = nil
	rep := cleanupHostTuningFiles()

	assertRestartFilesExist(t, timer, service, marker, legacyTimer, legacyService, legacyMarker)
	joined := strings.Join(rep.Skipped, "\n")
	if !strings.Contains(joined, legacyTimer) {
		t.Fatalf("skipped = %v, want the legacy timer named", rep.Skipped)
	}
	if len(rep.Removed) != 0 {
		t.Fatalf("removed = %v, want nothing removed", rep.Removed)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 0 ||
		countCall(*calls, "disable --now "+legacyRestartTimerUnitName) != 0 {
		t.Fatalf("unrecognized uninstall must never disable any restart timer, got %v", *calls)
	}
	if countCall(*calls, "daemon-reload") != 0 {
		t.Fatalf("refused uninstall must not daemon-reload, got %v", *calls)
	}
}

// 派生名单元删前校验内容：磁盘上的派生名服务文件若重启另一
// 安装的服务（被另一安装占用/掉包），服务管理下的本安装卸载
// 也不得删它；timer 指向另一安装的服务单元时同样拒绝。
func TestCleanupHostTuningFilesRefusesForeignDerivedRestartUnits(t *testing.T) {
	calls := stubUninstallRestartUnitsEnv(t)
	setUninstallBinary(t, "/etc/ovo_agent/ovo_agent")
	timer, service, marker, _, _, _ := writeRestartUnitPair(t, "ovo_agent", "flux_agent")

	*calls = nil
	rep := cleanupHostTuningFiles()

	assertRestartFilesExist(t, timer, service, marker)
	joined := strings.Join(rep.Skipped, "\n")
	if !strings.Contains(joined, service) || !strings.Contains(joined, "flux_agent") {
		t.Fatalf("skipped = %v, want the foreign derived service named with its owner", rep.Skipped)
	}
	if len(rep.Removed) != 0 {
		t.Fatalf("removed = %v, want nothing removed", rep.Removed)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 0 {
		t.Fatalf("refused uninstall must not disable the foreign timer, got %v", *calls)
	}
	// 服务文件恢复为本安装内容、timer 指向另一安装的服务单元时同样拒绝。
	if err := os.WriteFile(service, []byte(renderRestartServiceUnit("ovo_agent")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(timer, []byte(renderRestartTimerUnit(restartScheduleSetting{Enabled: true, Time: "03:15"}, restartServiceUnitNameFor("flux_agent"))), 0o644); err != nil {
		t.Fatal(err)
	}
	*calls = nil
	rep = cleanupHostTuningFiles()
	assertRestartFilesExist(t, timer, service, marker)
	if len(rep.Removed) != 0 {
		t.Fatalf("removed = %v, want nothing removed on timer-pointing refusal", rep.Removed)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 0 {
		t.Fatalf("refused uninstall must not disable the foreign-pointing timer, got %v", *calls)
	}
}
