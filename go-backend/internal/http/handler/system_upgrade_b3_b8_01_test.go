package handler

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// B3-B8-01：中断后重试覆盖回滚备份。
// 根因链：面板升级第一轮同步段已把 .env/compose 换成新版，随后
// helper 被外力打断（主机重启/docker 重启/helper 被杀），状态文件
// 停在 inProgress=true；心跳过期后第二轮被放行，旧 backupFile 无
// 条件覆写 .upgrade.bak——唯一一份升级前文件被新版内容污染；重
// 试再失败走回滚时 helper 按新版文件重建、却写 rolled_back，前端
// 显示“已自动回滚到旧版本”，实际跑的是新版，旧版 .env（数据库密
// 码、端口、卷名）永久丢失。
// 修法两层：① backupFile 在残留中断重试时不覆盖旧 .bak；
// ② helper rollback() 回滚前校验 .bak 的 OVO_VERSION 与本次升级
// 前记录的旧版本是否一致，不一致写 rollback_failed 并点名人工介
// 入，绝不谎报 rolled_back。

func TestBackupFilePreservesInterruptedResidualBak(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	oldEnv := "OVO_VERSION=2.1.38\nDB_PASSWORD=old-secret\n"
	newEnv := "OVO_VERSION=2.1.39\nDB_PASSWORD=new-secret\n"
	if err := os.WriteFile(path, []byte(oldEnv), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	exec := &systemUpgradeExecutor{deployDir: dir, backendContainer: "ovo-panel-backend"}

	// 第一轮：正常备份，.bak 为旧版 .env。
	backupPath, err := exec.backupFile(path, false)
	if err != nil {
		t.Fatalf("backupFile() error = %v", err)
	}
	if backupPath != path+".upgrade.bak" {
		t.Fatalf("backup path = %q, want %q", backupPath, path+".upgrade.bak")
	}
	// 第一轮同步段把磁盘文件换成新版（模拟中断前已发生的替换）。
	if err := os.WriteFile(path, []byte(newEnv), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	// 第二轮（残留中断重试）：preserve=true 时 .bak 仍为旧版。
	if _, err := exec.backupFile(path, true); err != nil {
		t.Fatalf("backupFile(preserve) error = %v", err)
	}
	data, err := os.ReadFile(path + ".upgrade.bak")
	if err != nil {
		t.Fatalf("ReadFile() .bak error = %v", err)
	}
	if string(data) != oldEnv {
		t.Fatalf("preserved .bak = %q, want old env %q (must not be overwritten by the new-version file)", string(data), oldEnv)
	}
	// 对照：preserve=false 时照旧覆写（正常发起仍每次新做备份）。
	if _, err := exec.backupFile(path, false); err != nil {
		t.Fatalf("backupFile() error = %v", err)
	}
	data, err = os.ReadFile(path + ".upgrade.bak")
	if err != nil {
		t.Fatalf("ReadFile() .bak error = %v", err)
	}
	if string(data) != newEnv {
		t.Fatalf(".bak after non-preserving backup = %q, want new env %q", string(data), newEnv)
	}
}

func TestBackupFilePreserveCreatesBakWhenAbsent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := "OVO_VERSION=2.1.38\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	exec := &systemUpgradeExecutor{deployDir: dir, backendContainer: "ovo-panel-backend"}
	// 残留重试但 .bak 不存在（首轮备份前即中断等）：仍正常创建。
	if _, err := exec.backupFile(path, true); err != nil {
		t.Fatalf("backupFile(preserve) error = %v", err)
	}
	data, err := os.ReadFile(path + ".upgrade.bak")
	if err != nil {
		t.Fatalf("ReadFile() .bak error = %v", err)
	}
	if string(data) != content {
		t.Fatalf(".bak = %q, want %q", string(data), content)
	}
}

// runHelperB3B801 真跑 helperScript，pull 恒失败触发 rollback files。
// bakVersion 为 .env.upgrade.bak 里的 OVO_VERSION（"" 表示不写该
// 文件）；fromVersion 为透传的 OVO_UPGRADE_FROM_VERSION（"" 表示
// 不透传）。返回落盘状态、upgrade.log、回滚后的 .env 内容。
func runHelperB3B801(t *testing.T, bakVersion, fromVersion string, writeBak bool) (status, logText, envAfter string, runErr error) {
	t.Helper()
	deployDir := t.TempDir()
	stubDir := t.TempDir()
	write := func(path, content string, perm os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), perm); err != nil {
			t.Fatalf("WriteFile(%s) error = %v", path, err)
		}
	}
	write(filepath.Join(deployDir, "docker-compose.yml"), "services:\n  backend:\n    image: test\n", 0o644)
	// 磁盘 .env 已是第一轮换上的新版（OVO_VERSION=2.1.39）。
	write(filepath.Join(deployDir, ".env"), "OVO_VERSION=2.1.39\nDB_PASSWORD=new-secret\n", 0o600)
	write(filepath.Join(deployDir, "docker-compose.yml.upgrade.bak"), "old-compose\n", 0o644)
	if writeBak {
		write(filepath.Join(deployDir, ".env.upgrade.bak"), "OVO_VERSION="+bakVersion+"\nDB_PASSWORD=old-secret\n", 0o600)
	}

	dockerStub := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  \"compose pull\"*) exit 1 ;;\n" +
		"esac\n" +
		"exit 0\n"
	write(filepath.Join(stubDir, "docker"), dockerStub, 0o755)
	write(filepath.Join(stubDir, "sleep"), "#!/bin/sh\nexit 0\n", 0o755)

	executor := &systemUpgradeExecutor{deployDir: deployDir, backendContainer: "ovo-panel-backend"}
	scriptPath := filepath.Join(stubDir, "helper.sh")
	write(scriptPath, executor.helperScript(), 0o755)

	env := append(os.Environ(),
		"PATH="+stubDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PANEL_DEPLOY_DIR="+deployDir,
		"OVO_UPGRADE_VERSION=2.1.39",
		"OVO_UPGRADE_STARTED_AT=2026-01-01T00:00:00Z",
	)
	if fromVersion != "" {
		env = append(env, "OVO_UPGRADE_FROM_VERSION="+fromVersion)
	}
	cmd := exec.Command("sh", scriptPath)
	cmd.Env = env
	_, runErr = cmd.CombinedOutput()

	raw, err := os.ReadFile(filepath.Join(deployDir, ".ovo_upgrade_status.json"))
	if err != nil {
		t.Fatalf("ReadFile(status) error = %v", err)
	}
	status = string(raw)
	logData, err := os.ReadFile(filepath.Join(deployDir, "upgrade.log"))
	if err != nil {
		t.Fatalf("ReadFile(upgrade.log) error = %v", err)
	}
	logText = string(logData)
	envData, err := os.ReadFile(filepath.Join(deployDir, ".env"))
	if err != nil {
		t.Fatalf("ReadFile(.env) error = %v", err)
	}
	return status, logText, string(envData), runErr
}

func TestHelperRollbackRejectsPollutedBak(t *testing.T) {
	// .bak 被重试污染成新版（OVO_VERSION=2.1.39），升级前版本为
	// 2.1.38：回滚必须拒绝、写 rollback_failed、.env 保持新版现状
	// 不动，绝不谎报 rolled_back。
	status, logText, envAfter, runErr := runHelperB3B801(t, "2.1.39", "2.1.38", true)
	if runErr == nil {
		t.Fatal("helper must exit non-zero when pull fails")
	}
	if !strings.Contains(status, `"result": "rollback_failed"`) {
		t.Fatalf("status = %s, want rollback_failed for polluted .bak", status)
	}
	if strings.Contains(status, "rolled_back") {
		t.Fatalf("status must not claim rolled_back for polluted .bak: %s", status)
	}
	if !strings.Contains(logText, "人工介入") {
		t.Fatalf("log must name manual intervention, got:\n%s", logText)
	}
	if !strings.Contains(envAfter, "OVO_VERSION=2.1.39") {
		t.Fatalf(".env must stay on the new version (not restored from the polluted .bak), got %q", envAfter)
	}
	// 终态保留 fromVersion，供运维核对校验基准。
	if !strings.Contains(status, `"fromVersion": "2.1.38"`) {
		t.Fatalf("status must preserve fromVersion, got %s", status)
	}
}

func TestHelperRollbackAcceptsCleanBak(t *testing.T) {
	// .bak 是真正的升级前文件（OVO_VERSION=2.1.38 == 升级前版本）：
	// 照常回滚、写 rolled_back、.env 恢复旧版。
	status, _, envAfter, runErr := runHelperB3B801(t, "2.1.38", "2.1.38", true)
	if runErr == nil {
		t.Fatal("helper must exit non-zero when pull fails")
	}
	if !strings.Contains(status, `"result": "rolled_back"`) {
		t.Fatalf("status = %s, want rolled_back for clean .bak", status)
	}
	if !strings.Contains(envAfter, "OVO_VERSION=2.1.38") {
		t.Fatalf(".env must be restored to the old version, got %q", envAfter)
	}
}

func TestHelperRollbackSkipsCheckWithoutFromVersion(t *testing.T) {
	// 旧版面板发起的升级未透传升级前版本：无法校验，记警告后按旧
	// 口径继续回滚（不因缺数据把面板留在坏态）。
	status, logText, envAfter, runErr := runHelperB3B801(t, "2.1.39", "", true)
	if runErr == nil {
		t.Fatal("helper must exit non-zero when pull fails")
	}
	if !strings.Contains(status, `"result": "rolled_back"`) {
		t.Fatalf("status = %s, want rolled_back when fromVersion is absent", status)
	}
	if !strings.Contains(logText, "跳过回滚备份版本校验") {
		t.Fatalf("log must name the skipped check, got:\n%s", logText)
	}
	if !strings.Contains(envAfter, "OVO_VERSION=2.1.39") {
		t.Fatalf(".env must be restored from .bak, got %q", envAfter)
	}
}

func TestHelperRollbackVersionCompareStripsVPrefix(t *testing.T) {
	// .bak 写 v2.1.38、升级前版本记 2.1.38：同版，校验须通过。
	status, _, envAfter, runErr := runHelperB3B801(t, "v2.1.38", "2.1.38", true)
	if runErr == nil {
		t.Fatal("helper must exit non-zero when pull fails")
	}
	if !strings.Contains(status, `"result": "rolled_back"`) {
		t.Fatalf("status = %s, want rolled_back for v-prefixed equal versions", status)
	}
	if !strings.Contains(envAfter, "OVO_VERSION=v2.1.38") {
		t.Fatalf(".env must be restored from .bak, got %q", envAfter)
	}
}

func TestHelperRollbackRejectsMissingBak(t *testing.T) {
	// .env.upgrade.bak 缺失：无从证明备份是升级前文件，fail-closed
	// 写 rollback_failed，不谎报 rolled_back。
	status, logText, _, runErr := runHelperB3B801(t, "", "2.1.38", false)
	if runErr == nil {
		t.Fatal("helper must exit non-zero when pull fails")
	}
	if !strings.Contains(status, `"result": "rollback_failed"`) {
		t.Fatalf("status = %s, want rollback_failed for missing .bak", status)
	}
	if !strings.Contains(logText, "人工介入") {
		t.Fatalf("log must name manual intervention, got:\n%s", logText)
	}
}
