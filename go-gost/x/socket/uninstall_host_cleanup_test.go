package socket

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUninstallTuningRestoreWarningIsAdvisory(t *testing.T) {
	fakeProcSys(t, "reno cubic bbr")
	stubTuneCommands(t, map[string]bool{})
	if _, err := applyKernelTuning(context.Background()); err != nil {
		t.Fatalf("apply tuning: %v", err)
	}
	oldWrite := tuneWrite
	tuneWrite = func(key, value string) error {
		if key == "net.ipv4.tcp_ecn" {
			return errors.New("read-only sysctl")
		}
		return oldWrite(key, value)
	}
	t.Cleanup(func() { tuneWrite = oldWrite })

	if err := restoreTuningForUninstall(); err != nil {
		t.Fatalf("advisory rollback warning must not fail agent uninstall: %v", err)
	}
	if _, err := os.Stat(tuneKernelSnapshotPath); err != nil {
		t.Fatalf("failed sysctl restore must retain retry snapshot: %v", err)
	}
}

func TestUninstallTuningWarningMatchesSnapshotCleanup(t *testing.T) {
	fakeProcSys(t, "reno cubic bbr")
	stubTuneCommands(t, map[string]bool{})
	if _, err := applyKernelTuning(context.Background()); err != nil {
		t.Fatalf("apply tuning: %v", err)
	}
	oldWrite := tuneWrite
	tuneWrite = func(key, value string) error {
		if key == "net.ipv4.tcp_ecn" {
			return errors.New("read-only sysctl")
		}
		return oldWrite(key, value)
	}
	t.Cleanup(func() { tuneWrite = oldWrite })

	logFile, err := os.CreateTemp(t.TempDir(), "uninstall-tuning.log")
	if err != nil {
		t.Fatal(err)
	}
	logPath := logFile.Name()
	oldStdout := os.Stdout
	os.Stdout = logFile
	restoreErr := restoreTuningForUninstall()
	os.Stdout = oldStdout
	if err := logFile.Close(); err != nil {
		t.Fatal(err)
	}
	message, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if restoreErr != nil {
		message = append(message, []byte(restoreErr.Error())...)
	}

	report := cleanupHostTuningFiles()
	if len(report.Failed) != 0 {
		t.Fatalf("temporary host cleanup failed: %+v", report)
	}
	if _, err := os.Stat(tuneKernelSnapshotPath); !os.IsNotExist(err) {
		t.Fatalf("uninstall cleanup must remove the snapshot, stat err=%v", err)
	}
	if strings.Contains(string(message), "可重试回滚") || !strings.Contains(string(message), "卸载清理会移除调优前快照") {
		t.Fatalf("uninstall warning must match cleanup behavior: %s", message)
	}
	if restoreErr != nil {
		t.Fatalf("advisory warning must not fail uninstall restore: %v", restoreErr)
	}
}

// 自卸载的宿主调优文件清理、归属守卫、回执预检（第二代调优模型
// 足迹集）。全部指向临时树，绝不触碰真实 /etc。

type hostCleanupTree struct {
	kernelConf string
	limitsConf string
	bbrConf    string
	gai        string
	gaiBackup  string
	rpsUnit    string
	rpsScript  string
	snapshot   string
	oldConf    string
	bbrModule  string
	qdiscUnit  string
	legacyConf string
}

func (tree *hostCleanupTree) files() []string {
	return []string{
		tree.kernelConf, tree.limitsConf, tree.bbrConf, tree.gaiBackup,
		tree.rpsUnit, tree.rpsScript, tree.snapshot, tree.oldConf, tree.bbrModule,
		tree.qdiscUnit, tree.legacyConf,
	}
}

func stubHostCleanupTree(t *testing.T) *hostCleanupTree {
	t.Helper()
	root := t.TempDir()
	tree := &hostCleanupTree{
		kernelConf: filepath.Join(root, "sysctl.d", "99-network-performance.conf"),
		limitsConf: filepath.Join(root, "limits.d", "99-network-performance.conf"),
		bbrConf:    filepath.Join(root, "sysctl.d", "10-bbr.conf"),
		gai:        filepath.Join(root, "gai.conf"),
		gaiBackup:  filepath.Join(root, "gai.conf.bak"),
		rpsUnit:    filepath.Join(root, "systemd", "ovo-tuning-rps.service"),
		rpsScript:  filepath.Join(root, "bin", "ovo-tuning-rps.sh"),
		snapshot:   filepath.Join(root, "security", "ovo-tuning-kernel-sysctls.json"),
		oldConf:    filepath.Join(root, "sysctl.d", "99-ovo-tuning.conf"),
		bbrModule:  filepath.Join(root, "modules-load.d", "ovo-bbr.conf"),
		qdiscUnit:  filepath.Join(root, "systemd", "ovo-tuning-qdisc.service"),
		legacyConf: filepath.Join(root, "sysctl.d", "99-flvx-tuning.conf"),
	}
	old := struct {
		kernel, limits, bbr, gai, gaiBak, rpsUnit, rpsScript string
		snapshot                                             string
		oldConf, legacy, bbrMod, shapeUnit                   string
	}{
		tuneKernelConfPath, tuneLimitsConfPath, tuneBBRConfPath, tuneGaiConfPath, tuneGaiBackupPath,
		tuneRPSUnitPath, tuneRPSScriptPath, tuneKernelSnapshotPath,
		oldTuneConfPath, legacyTuneConfPath, oldTuneBBRModulePath, oldTuneShapeUnitPath,
	}
	tuneKernelConfPath, tuneLimitsConfPath, tuneBBRConfPath = tree.kernelConf, tree.limitsConf, tree.bbrConf
	tuneGaiConfPath, tuneGaiBackupPath = tree.gai, tree.gaiBackup
	tuneRPSUnitPath, tuneRPSScriptPath = tree.rpsUnit, tree.rpsScript
	tuneKernelSnapshotPath = tree.snapshot
	oldTuneConfPath, legacyTuneConfPath = tree.oldConf, tree.legacyConf
	oldTuneBBRModulePath, oldTuneShapeUnitPath = tree.bbrModule, tree.qdiscUnit
	oldRestartUnitDir := restartScheduleUnitDir
	restartScheduleUnitDir = filepath.Dir(tree.rpsUnit)
	oldContainer := uninstallInContainer
	// 容器形态桩：清理里的 systemctl 步被短路，单测不依赖宿主
	// 是否装有 systemctl。
	uninstallInContainer = func() bool { return true }
	t.Cleanup(func() {
		tuneKernelConfPath, tuneLimitsConfPath, tuneBBRConfPath = old.kernel, old.limits, old.bbr
		tuneGaiConfPath, tuneGaiBackupPath = old.gai, old.gaiBak
		tuneRPSUnitPath, tuneRPSScriptPath = old.rpsUnit, old.rpsScript
		tuneKernelSnapshotPath = old.snapshot
		oldTuneConfPath, legacyTuneConfPath = old.oldConf, old.legacy
		oldTuneBBRModulePath, oldTuneShapeUnitPath = old.bbrMod, old.shapeUnit
		restartScheduleUnitDir = oldRestartUnitDir
		uninstallInContainer = oldContainer
	})
	return tree
}

func writeHostFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func stubLegacyFootprint(t *testing.T, present bool) {
	t.Helper()
	orig := uninstallLegacyFootprint
	uninstallLegacyFootprint = func() bool { return present }
	t.Cleanup(func() { uninstallLegacyFootprint = orig })
}

// 核心场景：自卸载时宿主调优文件集必须删净——否则 sysctl conf
// 开机重放、RPS unit 在脚本删除后悬空。
func TestCleanupHostTuningFilesRemovesWholeSet(t *testing.T) {
	tree := stubHostCleanupTree(t)
	stubLegacyFootprint(t, false)
	for _, path := range tree.files() {
		writeHostFile(t, path)
	}

	rep := cleanupHostTuningFiles()
	if len(rep.Failed) != 0 || len(rep.Skipped) != 0 {
		t.Fatalf("report = %+v, want clean removal", rep)
	}
	if len(rep.Removed) != len(tree.files()) {
		t.Fatalf("removed = %v, want the whole %d-file set", rep.Removed, len(tree.files()))
	}
	for _, path := range tree.files() {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("host tuning file %s must be removed", path)
		}
	}
}

// 归属守卫：检测到旧式 gost 足迹时，legacy conf 可能由同机另一
// 安装持有——跳过并点名，其余照删。
func TestCleanupHostTuningFilesSkipsLegacyWithFootprint(t *testing.T) {
	tree := stubHostCleanupTree(t)
	stubLegacyFootprint(t, true)
	for _, path := range tree.files() {
		writeHostFile(t, path)
	}

	rep := cleanupHostTuningFiles()
	if _, err := os.Stat(tree.legacyConf); err != nil {
		t.Fatal("legacy conf must survive when a legacy gost footprint is present")
	}
	if len(rep.Skipped) != 1 || !strings.Contains(rep.Skipped[0], tree.legacyConf) {
		t.Fatalf("skipped = %v, want the legacy conf named", rep.Skipped)
	}
	if len(rep.Removed) != len(tree.files())-1 || len(rep.Failed) != 0 {
		t.Fatalf("report = %+v, want the rest removed", rep)
	}
}

// 幂等：已清状态重复执行，无删除、无失败、无跳过。
func TestCleanupHostTuningFilesIdempotentOnCleanState(t *testing.T) {
	stubHostCleanupTree(t)
	stubLegacyFootprint(t, false)

	rep := cleanupHostTuningFiles()
	if len(rep.Removed) != 0 || len(rep.Skipped) != 0 || len(rep.Failed) != 0 {
		t.Fatalf("report = %+v, want empty on a clean host", rep)
	}
}

func TestCleanupHostTuningFilesRemovesRestartReloadMarker(t *testing.T) {
	stubHostCleanupTree(t)
	stubLegacyFootprint(t, false)
	// D39-01：marker 已按安装派生——把二进制锚到 ovo_agent
	// 安装，清理才能认出并删掉本安装的 marker。
	oldExe := uninstallBinaryPath
	uninstallBinaryPath = func() (string, error) { return "/etc/ovo_agent/ovo_agent", nil }
	t.Cleanup(func() { uninstallBinaryPath = oldExe })
	// D41-01 相邻缺口修复后，卸载路删重启单元须先认服务管理：
	// 锚到服务管理安装须把布局服务桩为在位，否则 marker 会被
	// 当成无归属单元跳过。
	oldSvc := agentLayoutServiceExists
	agentLayoutServiceExists = func(name string) bool { return true }
	t.Cleanup(func() { agentLayoutServiceExists = oldSvc })
	marker := filepath.Join(restartScheduleUnitDir, restartReloadMarkerNameFor("ovo_agent"))
	writeHostFile(t, marker)
	if report := cleanupHostTuningFiles(); len(report.Failed) != 0 {
		t.Fatalf("cleanup restart reload marker: %+v", report)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("restart reload marker must not survive uninstall: %v", err)
	}
}

// gai 兜底还原：恢复步未消费的备份＋调优行仍在位时，清理先按备
// 份还原 gai.conf 再删备份（本体不删）。
func TestCleanupHostTuningFilesRestoresGaiFromBackup(t *testing.T) {
	tree := stubHostCleanupTree(t)
	stubLegacyFootprint(t, false)
	orig := "label ::/0          1\n"
	writeHostFile(t, tree.gaiBackup)
	if err := os.WriteFile(tree.gaiBackup, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	writeHostFile(t, tree.gai)
	if err := os.WriteFile(tree.gai, []byte(orig+gaiPrecedenceLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cleanupHostTuningFiles()
	content, err := os.ReadFile(tree.gai)
	if err != nil || string(content) != orig {
		t.Fatalf("gai.conf = %q, %v; want restored original", content, err)
	}
	if _, err := os.Stat(tree.gaiBackup); !os.IsNotExist(err) {
		t.Fatal("gai backup must be removed after restore")
	}
}

// R18-D2-06: gai 备份还原失败时备份必须保留（旧实现无论还原
// 成败都删备份，原文件与备份同时丢失），且 Failed 须记录备份
// 路径与人工还原方法。
func TestCleanupHostTuningFilesKeepsGaiBackupOnRestoreFailure(t *testing.T) {
	tree := stubHostCleanupTree(t)
	stubLegacyFootprint(t, false)
	orig := "label ::/0          1\n"
	writeHostFile(t, tree.gaiBackup)
	if err := os.WriteFile(tree.gaiBackup, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	writeHostFile(t, tree.gai)
	if err := os.WriteFile(tree.gai, []byte(orig+gaiPrecedenceLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWrite := writeFileAtomic
	writeFileAtomic = func(path string, data []byte, mode os.FileMode) error {
		if path == tree.gai {
			return errors.New("boom")
		}
		return oldWrite(path, data, mode)
	}
	t.Cleanup(func() { writeFileAtomic = oldWrite })

	rep := cleanupHostTuningFiles()
	if _, err := os.Stat(tree.gaiBackup); err != nil {
		t.Fatalf("gai backup must survive a failed restore, stat: %v", err)
	}
	joined := strings.Join(rep.Failed, "\n")
	if !strings.Contains(joined, tree.gaiBackup) || !strings.Contains(joined, "人工") {
		t.Fatalf("Failed = %v, want the retained backup path plus the manual-restore method", rep.Failed)
	}
	if b, _ := os.ReadFile(tree.gai); !strings.Contains(string(b), gaiPrecedenceLine) {
		t.Fatalf("gai.conf = %q, want the tuning line still present after the failed restore", b)
	}
}

// 足迹判定与 install.sh legacy_gost_footprint_present 同口径：
// 旧配置目录里的二进制/连接配置、或命中指纹的 gost.service。
func TestLegacyGostFootprintPresent(t *testing.T) {
	root := t.TempDir()
	gostDir := filepath.Join(root, "gost")
	unitDir := filepath.Join(root, "systemd")
	unitPath := filepath.Join(unitDir, "gost.service")
	oldFiles, oldDir := legacyGostServiceFilePaths, legacyGostDirPath
	legacyGostServiceFilePaths = []string{unitPath}
	legacyGostDirPath = gostDir
	t.Cleanup(func() {
		legacyGostServiceFilePaths, legacyGostDirPath = oldFiles, oldDir
	})

	if legacyGostFootprintPresent() {
		t.Fatal("empty tree must report no footprint")
	}
	// 仅有 WorkingDirectory、无匹配 ExecStart：不算足迹。
	writeHostFile(t, unitPath)
	if err := os.WriteFile(unitPath, []byte("[Service]\nWorkingDirectory="+gostDir+"\nExecStart=/usr/bin/other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if legacyGostFootprintPresent() {
		t.Fatal("unit without the legacy ExecStart shapes must not count as a footprint")
	}
	// ExecStart 指向旧目录二进制：足迹成立。
	if err := os.WriteFile(unitPath, []byte("[Service]\nWorkingDirectory="+gostDir+"\nExecStart="+filepath.Join(gostDir, "gost")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !legacyGostFootprintPresent() {
		t.Fatal("unit with legacy ExecStart must count as a footprint")
	}
	if err := os.Remove(unitPath); err != nil {
		t.Fatal(err)
	}
	// 旧配置目录里有连接配置：足迹成立（与服务文件无关）。
	writeHostFile(t, filepath.Join(gostDir, "config.json"))
	if !legacyGostFootprintPresent() {
		t.Fatal("legacy config.json must count as a footprint")
	}
}

// 预检：有调优足迹在位时回执 warnings 预告回退与待删文件；干净
// 盘面不预告。
func TestAssessUninstallTuningAnnouncesFootprint(t *testing.T) {
	tree := stubHostCleanupTree(t)
	if a := assessUninstallTuning(); len(a.warnings()) != 0 {
		t.Fatalf("clean tree must produce no warnings: %+v", a)
	}

	writeHostFile(t, tree.kernelConf)
	writeHostFile(t, tree.rpsUnit)
	a := assessUninstallTuning()
	warnings := a.warnings()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "回退系统调优") ||
		!strings.Contains(warnings[0], tree.kernelConf) || !strings.Contains(warnings[0], tree.rpsUnit) {
		t.Fatalf("warnings = %v, want the rollback notice naming the files", warnings)
	}

	// 只有 gai 调优行在位（无文件足迹）时同样预告。
	tree2 := stubHostCleanupTree(t)
	writeHostFile(t, tree2.gai)
	if err := os.WriteFile(tree2.gai, []byte(gaiPrecedenceLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a = assessUninstallTuning()
	if !a.IPv4Tuned || len(a.warnings()) != 1 {
		t.Fatalf("assessment = %+v, want IPv4Tuned with one warning", a)
	}
}

// 全流程：恢复接缝报错时，runAgentUninstall 仍走完宿主清理与
// 内核清理并启动卸载脚本（卸载不因恢复失败中断），顺序为
// restore → hostcleanup → swap → kernels → launch。
func TestRunAgentUninstallContinuesPastRestoreFailure(t *testing.T) {
	s := stubUninstallHooks(t, "/etc/flux_agent/flux_agent", false)
	origRestore := uninstallRestoreTuning
	uninstallRestoreTuning = func() error {
		s.order = append(s.order, "restore")
		return errors.New("部分调优回退失败")
	}
	t.Cleanup(func() { uninstallRestoreTuning = origRestore })

	runAgentUninstall()
	if strings.Join(s.order, ",") != "restore,hostcleanup,swap,kernels,launch" {
		t.Fatalf("unexpected step order after restore failure: %v", s.order)
	}
}
