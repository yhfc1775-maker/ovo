package socket

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// D39-01：定时重启单元名按安装派生——两个安装必须得到不同
// 的单元名，否则同机双 agent 会互相覆盖/误删对方的计划。
func TestRestartUnitNamesDifferPerInstall(t *testing.T) {
	ovoTimer, fluxTimer := restartTimerUnitNameFor("ovo_agent"), restartTimerUnitNameFor("flux_agent")
	ovoSvc, fluxSvc := restartServiceUnitNameFor("ovo_agent"), restartServiceUnitNameFor("flux_agent")
	ovoMarker, fluxMarker := restartReloadMarkerNameFor("ovo_agent"), restartReloadMarkerNameFor("flux_agent")
	if ovoTimer == fluxTimer || ovoSvc == fluxSvc || ovoMarker == fluxMarker {
		t.Fatalf("install-scoped unit names must differ: ovo=%q/%q/%q flux=%q/%q/%q",
			ovoTimer, ovoSvc, ovoMarker, fluxTimer, fluxSvc, fluxMarker)
	}
	if ovoTimer != "ovo-agent-restart-ovo_agent.timer" || ovoSvc != "ovo-agent-restart-ovo_agent.service" {
		t.Fatalf("ovo names must be ovo-agent-restart-ovo_agent.{timer,service}, got %q %q", ovoTimer, ovoSvc)
	}
	unitRe := regexp.MustCompile(`^ovo-agent-restart-[A-Za-z0-9_.-]+\.(timer|service)$`)
	for _, n := range []string{ovoTimer, fluxTimer, ovoSvc, fluxSvc} {
		if !unitRe.MatchString(n) {
			t.Fatalf("unit name %q is not a legal systemd unit name", n)
		}
	}
	// 怪名不得写出非法单元名（斜杠、空格一律洗掉）。
	if weird := restartTimerUnitNameFor("we/ird name"); strings.ContainsAny(weird, "/ ") || !unitRe.MatchString(weird) {
		t.Fatalf("sanitized unit name %q must stay legal", weird)
	}
}

// D39-01：disable 只删自己的单元——先为安装 A 写单元，再为
// 安装 B 写单元，删 A 的不影响 B 的。
func TestApplyRestartScheduleDisableOnlyRemovesOwnUnits(t *testing.T) {
	calls := stubRestartScheduleEnv(t)
	ctx := context.Background()

	setBinary := func(path string) {
		oldExe := uninstallBinaryPath
		uninstallBinaryPath = func() (string, error) { return path, nil }
		t.Cleanup(func() { uninstallBinaryPath = oldExe })
	}
	// 两个安装各设不同的时刻：A 03:15，B 04:00。
	setBinary("/etc/ovo_agent/ovo_agent")
	if err := applyRestartSchedule(ctx, restartScheduleSetting{Enabled: true, Time: "03:15", JitterMinutes: 0}); err != nil {
		t.Fatalf("enable ovo: %v", err)
	}
	setBinary("/etc/flux_agent/flux_agent")
	if err := applyRestartSchedule(ctx, restartScheduleSetting{Enabled: true, Time: "04:00", JitterMinutes: 0}); err != nil {
		t.Fatalf("enable flux: %v", err)
	}
	ovoTimer := filepath.Join(restartScheduleUnitDir, restartTimerUnitNameFor("ovo_agent"))
	fluxTimer := filepath.Join(restartScheduleUnitDir, restartTimerUnitNameFor("flux_agent"))
	ovoSvc := filepath.Join(restartScheduleUnitDir, restartServiceUnitNameFor("ovo_agent"))
	fluxSvc := filepath.Join(restartScheduleUnitDir, restartServiceUnitNameFor("flux_agent"))
	for _, p := range []string{ovoTimer, fluxTimer, ovoSvc, fluxSvc} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unit %s must exist after both enables: %v", p, err)
		}
	}
	// B 的 timer 仍是自己的 04:00，A 的 enable 没有覆盖它。
	if body, _ := os.ReadFile(fluxTimer); !strings.Contains(string(body), "OnCalendar=*-*-* 04:00:00") {
		t.Fatalf("flux timer must keep its own 04:00 schedule:\n%s", body)
	}
	if body, _ := os.ReadFile(fluxTimer); !strings.Contains(string(body), "Unit="+restartServiceUnitNameFor("flux_agent")) {
		t.Fatalf("flux timer must point at its own service unit:\n%s", body)
	}

	// 关 A：只删 A 的对，B 的对与内容原封不动。
	*calls = nil
	setBinary("/etc/ovo_agent/ovo_agent")
	if err := applyRestartSchedule(ctx, restartScheduleSetting{Enabled: false, Time: "03:15"}); err != nil {
		t.Fatalf("disable ovo: %v", err)
	}
	for _, p := range []string{ovoTimer, ovoSvc} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unit %s must be removed after disabling ovo", p)
		}
	}
	for _, p := range []string{fluxTimer, fluxSvc} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unit %s must survive disabling ovo: %v", p, err)
		}
	}
	if body, _ := os.ReadFile(fluxTimer); !strings.Contains(string(body), "OnCalendar=*-*-* 04:00:00") {
		t.Fatalf("flux timer content must be untouched by ovo disable:\n%s", body)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("ovo_agent")) != 1 {
		t.Fatalf("expected one disable of the ovo timer, got %v", *calls)
	}
	if countCall(*calls, "disable --now "+restartTimerUnitNameFor("flux_agent")) != 0 {
		t.Fatalf("disabling ovo must never disable the flux timer, got %v", *calls)
	}
	// 旧固定名单元从未被写出。
	for _, p := range []string{
		filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName),
		filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("legacy fixed-name unit %s must not be created", p)
		}
	}
}

// D39-01 迁移：磁盘上的旧固定名单元对属于本安装时，enable
// 落定派生名计划后就拆掉旧对；属于另一安装的旧对不动。
func TestApplyRestartScheduleMigratesOwnedLegacyUnits(t *testing.T) {
	calls := stubRestartScheduleEnv(t)
	ctx := context.Background()
	setting := restartScheduleSetting{Enabled: true, Time: "04:00", JitterMinutes: 0}

	// 旧对属于 ovo_agent：服务内容重启 ovo_agent。
	legacyTimer := filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName)
	legacySvc := filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName)
	if err := os.WriteFile(legacySvc, []byte(renderRestartServiceUnit("ovo_agent")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyTimer, []byte(renderRestartTimerUnit(setting, legacyRestartServiceUnitName)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := applyRestartSchedule(ctx, setting); err != nil {
		t.Fatalf("enable: %v", err)
	}
	for _, p := range []string{legacyTimer, legacySvc} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("owned legacy unit %s must be migrated away after enable", p)
		}
	}
	if _, err := os.Stat(filepath.Join(restartScheduleUnitDir, restartTimerUnitNameFor("ovo_agent"))); err != nil {
		t.Fatalf("scoped timer must exist after migration: %v", err)
	}
	if countCall(*calls, "disable --now "+legacyRestartTimerUnitName) != 1 {
		t.Fatalf("migration must disable the legacy timer, got %v", *calls)
	}
	if countCall(*calls, "enable --now "+restartTimerUnitNameFor("ovo_agent")) != 1 {
		t.Fatalf("migration must still enable the scoped timer, got %v", *calls)
	}
}

// D39-01 迁移的反面：旧对属于另一安装（服务内容重启
// flux_agent）时，ovo_agent 的 enable 不得碰它。
func TestApplyRestartScheduleLeavesForeignLegacyUnits(t *testing.T) {
	stubRestartScheduleEnv(t)
	ctx := context.Background()
	setting := restartScheduleSetting{Enabled: true, Time: "04:00", JitterMinutes: 0}

	legacyTimer := filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName)
	legacySvc := filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName)
	if err := os.WriteFile(legacySvc, []byte(renderRestartServiceUnit("flux_agent")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyTimer, []byte(renderRestartTimerUnit(setting, legacyRestartServiceUnitName)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := applyRestartSchedule(ctx, setting); err != nil {
		t.Fatalf("enable: %v", err)
	}
	for _, p := range []string{legacyTimer, legacySvc} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("foreign legacy unit %s must survive another install's enable: %v", p, err)
		}
	}
	if body, _ := os.ReadFile(legacySvc); !strings.Contains(string(body), "restart flux_agent") {
		t.Fatalf("foreign legacy service must be untouched:\n%s", body)
	}
}

// D39-01 迁移（disable 路）：关开关时属于本安装的旧对也一并
// 认领删除，否则它会继续按旧时刻重启本服务。
func TestApplyRestartScheduleDisableMigratesOwnedLegacyUnits(t *testing.T) {
	calls := stubRestartScheduleEnv(t)
	ctx := context.Background()
	legacyTimer := filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName)
	legacySvc := filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName)
	if err := os.WriteFile(legacySvc, []byte(renderRestartServiceUnit("ovo_agent")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyTimer, []byte(renderRestartTimerUnit(restartScheduleSetting{Enabled: true, Time: "04:00"}, legacyRestartServiceUnitName)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := applyRestartSchedule(ctx, restartScheduleSetting{Enabled: false, Time: "04:00"}); err != nil {
		t.Fatalf("disable: %v", err)
	}
	for _, p := range []string{legacyTimer, legacySvc} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("owned legacy unit %s must be removed by disable", p)
		}
	}
	if countCall(*calls, "disable --now "+legacyRestartTimerUnitName) != 1 {
		t.Fatalf("disable must disable the owned legacy timer, got %v", *calls)
	}
}

func TestRestartServiceUnitTargetsServiceBoundary(t *testing.T) {
	body := []byte("[Service]\nExecStart=/bin/systemctl restart ovo_agent2\n")
	if restartServiceUnitTargetsService(body, "ovo_agent") {
		t.Fatal("ovo_agent must not match a restart of ovo_agent2")
	}
	if !restartServiceUnitTargetsService([]byte(renderRestartServiceUnit("ovo_agent")), "ovo_agent") {
		t.Fatal("own rendered service unit must be recognised as targeting ovo_agent")
	}
	if restartServiceUnitTargetsService([]byte(renderRestartServiceUnit("flux_agent")), "ovo_agent") {
		t.Fatal("flux_agent service unit must not be recognised as ovo_agent's")
	}
}
