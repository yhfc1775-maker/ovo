package socket

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// --- 节点定时重启 agent 服务（保险丝） ---
//
// 面板是设置的权威源，经 "SetRestartSchedule" 命令下发
// {enabled, time, jitterMinutes}（interval 模式再加
// {mode, intervalMinutes}）；本文件把设置落成一对 systemd
// 单元持久化执行，单元名按安装派生（D39-01）：
// ovo-agent-restart-<安装名>.timer/.service，其中安装名与
// 服务单元内容里的重启目标同口径——agentServiceNameFor（二
// 进制路径），即 ovo_agent / flux_agent / flmx_agent 等布局
// 名；nft 表按安装哈希隔离是同类做法，本处用安装名而不用哈
// 希，因为重启目标本身就是安装名、可读性更重要。
// 固定名 ovo-agent-restart.timer/.service 是 2.1.40 及之前
// 的旧名：apply/disable/uninstall 认领归属时只认服务内容里
// ExecStart 重启本安装服务的旧对（见 legacyRestartPairOwnedBy），
// 认领到的迁移为派生名（见 migrateLegacyRestartUnits），认
// 领不到的（属于另一安装）一律不动。
//   - daily 模式：timer 的 OnCalendar 按节点本机时间每日触发；
//   - interval 模式：timer 以 OnBootSec＋OnUnitActiveSec＋
//     OnActiveSec 每 intervalMinutes 分钟触发——首次在开机/
//     启用后一个间隔，停机错过的拍不补、不成簇；
//   - OnActiveSec 是 interval 模式的再武装锚（T07）：仅
//     OnBootSec＋OnUnitActiveSec 时，timer 停启一次后
//     systemd 即将其置为 active (elapsed)、两路 next_elapse
//     均为 0，永不再触发——死锁的根因是 OnUnitActiveSec 的
//     下一拍只随被触发单元的激活重算，而激活它的唯一来源
//     就是该 timer 自身。OnActiveSec 以 timer 自身激活时刻
//     为锚，停启后必在一间隔内再触发一次，该次触发激活服
//     务、随即由 OnUnitActiveSec 接管稳态节拍；
//   - RandomizedDelaySec 承担随机抖动（两模式同口径，上限即
//     抖动窗口：实际触发在名义时刻后 0..jitter 内均匀随机）；
//   - service 是 oneshot，ExecStart 只做 systemctl restart 本机
//     agent 服务（安装布局名，见 agentServiceNameFor），不整机
//     重启、不依赖面板连接——面板离线、面板被墙都不影响触发；
//   - 单元由设置机械生成、幂等重写（内容不变时不重写、不
//     daemon-reload）；关开关即 disable --now 并删除两件单元——
//     但只删归属确认属于本安装的单元（D41-01）：非服务管理安
//     装与无法识别的安装一律拒绝，不删；派生名单元删前校验其
//     服务文件内容重启的是本安装服务。
//
// 校验边界与面板 validateRestartSchedule 逐字一致（面板判＋
// agent 复判）：时刻 "HH:MM"（00:00–23:59），抖动 0–720 分钟，
// interval 模式间隔 15–10080 分钟。旧面板不下发 mode 字段，
// 空 mode 按 daily 读，行为与引入模式前一致。

const (
	// D39-01：旧固定名单元（2.1.40 及之前）。新逻辑不再写它们，
	// 只在迁移/卸载时按归属认领（见 legacyRestartPairOwnedBy）。
	legacyRestartTimerUnitName    = "ovo-agent-restart.timer"
	legacyRestartServiceUnitName  = "ovo-agent-restart.service"
	legacyRestartReloadMarkerName = "." + legacyRestartTimerUnitName + ".reload-pending"
	// restartUnitNamePrefix + <安装名> + .timer/.service 是本安
	// 装的单元名；安装名取自 agentServiceNameFor，与服务单元
	// 内容里的重启目标同口径。
	restartUnitNamePrefix           = "ovo-agent-restart-"
	restartScheduleMaxJitterMinutes = 720
	restartModeDaily                = "daily"
	restartModeInterval             = "interval"
	restartIntervalMinMinutes       = 15
	restartIntervalMaxMinutes       = 10080
)

// restartUnitSuffixForInstall 把安装名洗成 systemd 单元名合法
// 字符（字母数字与 -_.）：安装名本就来自 /etc/<名>/<名> 布局，
// 正常只有字母数字与下划线；洗牌是防御——绝不因怪名写出非法
// 单元名或撞上别的安装。
func restartUnitSuffixForInstall(installName string) string {
	var b strings.Builder
	for _, r := range installName {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-.")
	if s == "" {
		return agentInstallName
	}
	return s
}

func restartTimerUnitNameFor(installName string) string {
	return restartUnitNamePrefix + restartUnitSuffixForInstall(installName) + ".timer"
}

func restartServiceUnitNameFor(installName string) string {
	return restartUnitNamePrefix + restartUnitSuffixForInstall(installName) + ".service"
}

func restartReloadMarkerNameFor(installName string) string {
	return "." + restartTimerUnitNameFor(installName) + ".reload-pending"
}

// restartScheduleUnits 是一次 apply/disable/uninstall 要碰的
// 全部派生名，外加它们归属的安装服务名。
type restartScheduleUnits struct {
	timer        string
	service      string
	marker       string
	agentService string
}

// restartScheduleUnitsFor 按 agentServiceNameFor 的口径，从二
// 进制路径派生本安装的单元名（与服务单元内容里的重启目标同
// 一个安装名）。
func restartScheduleUnitsFor(binaryPath string) restartScheduleUnits {
	install := agentServiceNameFor(binaryPath)
	return restartScheduleUnits{
		timer:        restartTimerUnitNameFor(install),
		service:      restartServiceUnitNameFor(install),
		marker:       restartReloadMarkerNameFor(install),
		agentService: install,
	}
}

// restartScheduleUnitsForThisInstall 从本进程的二进制路径派生
// 单元名；二进制名无法识别时报错，调用方不得猜一个安装。
func restartScheduleUnitsForThisInstall() (restartScheduleUnits, error) {
	binaryPath, err := resolveAgentBinaryPath()
	if err != nil {
		return restartScheduleUnits{}, err
	}
	return restartScheduleUnitsFor(binaryPath), nil
}

// restartServiceUnitTargetsService 报告一个重启服务单元的内
// 容是否重启 agentService：认 ExecStart 里的
// "systemctl restart <服务名>"，且名后须是分隔符/结尾——
// "ovo_agent" 不得误认 "ovo_agent2"。
func restartServiceUnitTargetsService(body []byte, agentService string) bool {
	needle := "systemctl restart " + agentService
	s := string(body)
	for {
		i := strings.Index(s, needle)
		if i < 0 {
			return false
		}
		rest := s[i+len(needle):]
		if rest == "" {
			return true
		}
		switch rest[0] {
		case ' ', '\t', '\n', '\r', '\'', '"', '.':
			return true
		}
		s = rest
	}
}

// legacyRestartPairOwnedBy 报告磁盘上的旧固定名单元对是否属
// 于 agentService：只认服务单元内容——它的 ExecStart 重启的
// 是谁的服务，旧对就是谁的。服务文件缺失/内容不认主时一律
// 判不属于（timer 的 Unit= 指向共享的旧服务名，无法单独归
// 属），调用方不得动它。
func legacyRestartPairOwnedBy(agentService string) bool {
	body, err := os.ReadFile(filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName))
	if err != nil {
		return false
	}
	return restartServiceUnitTargetsService(body, agentService)
}

// migrateLegacyRestartUnits 把属于 agentService 的旧固定名单
// 元对迁移掉：先 disable --now 旧 timer（文件不存在时跳过
// 这步），再删旧 timer/service/reload marker 三件。调用方
// 在成功后自行 daemon-reload（返回 removed=true 时）。旧对
// 不属于本安装时什么都不做、返回 false, nil。调用前提是派
// 生名单元已就位（enable 路径）或正在清理（disable/uninstall
// 路径），绝不在新计划落定前拆旧计划。
func migrateLegacyRestartUnits(ctx context.Context, agentService string) (removed bool, err error) {
	if !legacyRestartPairOwnedBy(agentService) {
		return false, nil
	}
	legacyTimerPath := filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName)
	if _, statErr := os.Stat(legacyTimerPath); statErr == nil {
		if _, err := tuneCommand(ctx, "systemctl", "disable", "--now", legacyRestartTimerUnitName); err != nil {
			return false, fmt.Errorf("停用旧定时重启 timer 失败: %w", err)
		}
	} else if !os.IsNotExist(statErr) {
		return false, fmt.Errorf("读取旧定时重启 timer 失败: %w", statErr)
	}
	for _, p := range []string{
		legacyTimerPath,
		filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName),
		filepath.Join(restartScheduleUnitDir, legacyRestartReloadMarkerName),
	} {
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return removed, fmt.Errorf("删除旧定时重启单元失败 %s: %w", p, err)
		}
	}
	return removed, nil
}

var restartScheduleUnitDir = "/etc/systemd/system"

// --- IL-NU-01：升级锁（timer 与升级的互斥） ---
//
// restartScheduleUnitsFor(binaryPath).service 是无条件的 oneshot restart：升级
// 下载（最长 240s）或换版健康检查窗口内撞上 timer 触发，agent
// 会被中途重启——下载变幽灵升级、健康检查误判回滚。锁文件是
// 互斥点：
//   - 升级/回退 handler 在下载前建锁（内容为建锁时刻 Unix 秒），
//     重启脚本末尾删锁（脱离式脚本接管所有权；handler 失败路
//     径自行删锁）；
//   - timer service 的 ExecStart 先查锁：锁新鲜（30 分钟内）
//     时跳过本次触发并记日志，锁过期或内容非法时照常重启——
//     崩溃残留的锁不得永久压住保险丝；
//   - 锁在 /run（tmpfs）：机器重启即清零，永不跨启动残留。
//
// 包级变量形态供测试改道到临时目录。
var agentUpgradeTimerLockPath = "/run/ovo-agent-upgrade.lock"

// agentUpgradeTimerLockTTLSeconds 是锁的新鲜窗口：一次升级
// （下载 240s＋换版＋60s 回连门）远短于 30 分钟；超过即视为
// 残留锁，timer 照常触发。
const agentUpgradeTimerLockTTLSeconds = 1800

// agentUpgradeTimerUnlockSegment 是每条升级/回退重启脚本末尾
// 追加的删锁段：换版 verdict 走完即释放 timer，所有路径都流
// 到脚本末尾（自重启版的停服失败 exit 是唯一例外——该处旧进
// 程仍在正常运行，30 分钟 TTL 兜底恢复 timer）。
func agentUpgradeTimerUnlockSegment() string {
	return fmt.Sprintf("; rm -f %s 2>/dev/null", quoteShellPath(agentUpgradeTimerLockPath))
}

// acquireAgentUpgradeTimerLock 建升级锁（尽力而为：锁只抑制
// timer 守卫，写失败——如非 root 的 scratch agent 写不了
// /run——不得让升级本身失败，只记一行日志）。
func acquireAgentUpgradeTimerLock() {
	if err := os.WriteFile(agentUpgradeTimerLockPath, []byte(fmt.Sprintf("%d\n", time.Now().Unix())), 0o644); err != nil {
		fmt.Printf("⚠️ 写入升级锁失败（定时重启在升级期间可能仍会触发）: %v\n", err)
	}
}

// releaseAgentUpgradeTimerLock 删升级锁：handler 的失败路径在
// 返回前调用（脚本未启动、无接管方）；成功路径由脚本末尾删锁。
func releaseAgentUpgradeTimerLock() {
	_ = os.Remove(agentUpgradeTimerLockPath)
}

var restartTimePattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// restartScheduleSetting is the wire shape of the panel's
// SetRestartSchedule payload (field names are the contract — do
// not rename). Mode/IntervalMinutes are absent from daily-mode
// payloads and from pre-mode panels entirely.
type restartScheduleSetting struct {
	Enabled         bool   `json:"enabled"`
	Time            string `json:"time"`
	JitterMinutes   int    `json:"jitterMinutes"`
	Mode            string `json:"mode"`
	IntervalMinutes int    `json:"intervalMinutes"`
}

// intervalMode reports whether the setting selects the interval
// cadence; anything but the explicit "interval" value (including
// the empty pre-mode value) is the daily cadence.
func (s restartScheduleSetting) intervalMode() bool {
	return s.Mode == restartModeInterval
}

func validateRestartScheduleSetting(s restartScheduleSetting) error {
	if s.Mode != "" && s.Mode != restartModeDaily && s.Mode != restartModeInterval {
		return fmt.Errorf("重启模式须为 daily 或 interval: %q", s.Mode)
	}
	if !restartTimePattern.MatchString(s.Time) {
		return fmt.Errorf("重启时刻须为 HH:MM 格式（00:00–23:59）: %q", s.Time)
	}
	if s.JitterMinutes < 0 || s.JitterMinutes > restartScheduleMaxJitterMinutes {
		return fmt.Errorf("随机抖动须在 0–%d 分钟之间: %d", restartScheduleMaxJitterMinutes, s.JitterMinutes)
	}
	if s.intervalMode() &&
		(s.IntervalMinutes < restartIntervalMinMinutes || s.IntervalMinutes > restartIntervalMaxMinutes) {
		return fmt.Errorf("重启间隔须在 %d–%d 分钟之间: %d", restartIntervalMinMinutes, restartIntervalMaxMinutes, s.IntervalMinutes)
	}
	return nil
}

func agentRestartGuard(agentServiceName string) string {
	return fmt.Sprintf(`if [ -f %s ]; then _lu=$(cat %s 2>/dev/null); [ -z "$_lu" ] && _lu=0; case "$_lu" in *[!0-9]*) _lu=0;; esac; if [ $(( $(date +%%s) - _lu )) -lt %d ]; then echo "ovo-agent-restart: agent upgrade in progress, skipping scheduled restart"; exit 0; fi; fi; exec /bin/systemctl restart %s`,
		agentUpgradeTimerLockPath, agentUpgradeTimerLockPath, agentUpgradeTimerLockTTLSeconds, agentServiceName)
}

// renderRestartServiceUnit renders the oneshot that restarts only
// the agent service of this install layout. IL-NU-01: ExecStart
// 前置升级锁检查——锁新鲜（30 分钟内）时跳过本次触发并记日
// 志，锁过期或内容非法时照常重启。
func renderRestartServiceUnit(agentServiceName string) string {
	// IL-NU-01b: the guard must contain no inner single quotes: the
	// -c argument is itself wrapped in single quotes in the unit
	// file, and systemd's ExecStart parser splits on them — the old
	// '' empty case branch (and the single-quoted echo) chopped the
	// case statement apart and /bin/sh died with "Syntax error: word
	// unexpected" (exit 2, Lightsail). The empty value is handled
	// with an explicit -z test instead. The date format is %%%%s in
	// this Go format string so the rendered unit carries %%s, which
	// systemd unescapes to % before exec (a bare %s would be a
	// systemd specifier).
	guard := strings.ReplaceAll(agentRestartGuard(agentServiceName), "%", "%%")
	return "[Unit]\n" +
		"Description=OVO scheduled agent restart (panel-set fuse; service only, not a host reboot)\n" +
		"After=network.target\n\n" +
		"[Service]\n" +
		"Type=oneshot\n" +
		"ExecStart=/bin/sh -c '" + guard + "'\n"
}

// renderRestartTimerUnit renders the timer for the setting's
// mode. serviceUnit is this install's scoped service unit name
// (restartServiceUnitNameFor) — the timer must point at its own
// install's service, never the shared legacy name.
// trigger fires uniformly at random between the nominal time and
// that time plus the window. A zero window omits the line
// entirely.
//
// Daily mode keeps the exact pre-mode shape (OnCalendar).
// Interval mode uses monotonic triggers: OnBootSec arms a fire
// one interval after boot, OnUnitActiveSec re-arms one interval
// after each activation of the restarted service unit, and
// OnActiveSec re-arms one interval after each (re-)activation
// of the timer unit itself — the T07 deadlock guard (see the
// file header). Monotonic triggers never fire retroactively,
// so downtime produces no catch-up burst.
func renderRestartTimerUnit(s restartScheduleSetting, serviceUnit string) string {
	body := "[Unit]\n" +
		"Description=OVO scheduled agent restart timer\n\n" +
		"[Timer]\n"
	if s.intervalMode() {
		body += fmt.Sprintf("OnBootSec=%dmin\n", s.IntervalMinutes) +
			fmt.Sprintf("OnUnitActiveSec=%dmin\n", s.IntervalMinutes) +
			fmt.Sprintf("OnActiveSec=%dmin\n", s.IntervalMinutes)
	} else {
		body += "OnCalendar=*-*-* " + s.Time + ":00\n"
	}
	if s.JitterMinutes > 0 {
		body += fmt.Sprintf("RandomizedDelaySec=%d\n", s.JitterMinutes*60)
	}
	body += "Persistent=true\n" +
		"Unit=" + serviceUnit + "\n\n" +
		"[Install]\n" +
		"WantedBy=timers.target\n"
	return body
}

// writeUnitIfChanged writes body to path unless the file already
// holds exactly it; it reports whether anything changed.
func writeUnitIfChanged(path, body string) (bool, error) {
	if cur, err := os.ReadFile(path); err == nil && string(cur) == body {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := writeFileAtomic(path, []byte(body), 0o644); err != nil {
		return false, err
	}
	return true, nil
}

// restartServiceUnitRestartTarget extracts the service name a unit
// file's ExecStart restarts, if it carries "systemctl restart
// <name>" (a trailing ".service" is stripped). No such command
// means the file restarts no agent service at all.
func restartServiceUnitRestartTarget(body []byte) (string, bool) {
	s := string(body)
	const needle = "systemctl restart "
	i := strings.Index(s, needle)
	if i < 0 {
		return "", false
	}
	rest := s[i+len(needle):]
	if end := strings.IndexAny(rest, " \t\n\r'\""); end >= 0 {
		rest = rest[:end]
	}
	rest = strings.TrimSuffix(rest, ".service")
	if rest == "" {
		return "", false
	}
	return rest, true
}

// restartTimerUnitTarget extracts the service unit a timer file
// points at (its "Unit=" line), or "" when it has none — a timer
// without Unit= defaults to its same-named service, which for a
// derived timer is this install's service unit.
func restartTimerUnitTarget(body []byte) string {
	for _, line := range strings.Split(string(body), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Unit="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// checkRestartDerivedUnitsOwnedBy 校验磁盘上的派生名单元对是否
// 属于 units.agentService：服务文件内容若重启另一服务，说明该
// 派生名被另一安装占用，拒绝删除；内容不重启任何服务（半截清
// 理的残留）或 timer 的 Unit= 缺失时视为无主残留，删之无害。
// D41-01：派生名只保证名字按安装派生，内容被掉包/占用时名字
// 不再能证明归属——删前必须看内容，不能只看名字。
func checkRestartDerivedUnitsOwnedBy(units restartScheduleUnits) error {
	servicePath := filepath.Join(restartScheduleUnitDir, units.service)
	if body, err := os.ReadFile(servicePath); err == nil {
		if target, ok := restartServiceUnitRestartTarget(body); ok && target != units.agentService {
			return fmt.Errorf("定时重启单元 %s 不属于本安装（服务内容重启的是 %s），拒绝删除，请在面板上对在用安装操作", units.service, target)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取定时重启单元失败 %s: %w", servicePath, err)
	}
	timerPath := filepath.Join(restartScheduleUnitDir, units.timer)
	if body, err := os.ReadFile(timerPath); err == nil {
		if target := restartTimerUnitTarget(body); target != "" && target != units.service {
			return fmt.Errorf("定时重启单元 %s 不属于本安装（timer 指向 %s），拒绝删除，请在面板上对在用安装操作", units.timer, target)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取定时重启单元失败 %s: %w", timerPath, err)
	}
	return nil
}

// disableRestartSchedule 停用并删除本安装的定时重启单元对。
// D41-01：与 enable 路同口径——先认安装（resolveAgentBinaryPath），
// 再判服务管理（agentInstallServiceManaged），删派生名单元前做
// 内容归属认领（checkRestartDerivedUnitsOwnedBy）。三条红线：
//   - 非服务管理安装（/tmp 手工副本等）从来没有自己的单元可删
//     （enable 本就拒绝它建单元）：它按二进制名派生出的单元名
//     会与在用安装同名，直接 disable＋删文件等于悄悄拆掉在用
//     安装的计划、面板却还显示启用——故直接拒绝，不删任何东西；
//   - 二进制名无法识别时同样拒绝：D39-01 的旧固定名退回口会无
//     归属删掉另一安装的旧计划（2.1.40 及之前的在用计划），“关
//     开关不得因认不出安装而卡住”不能凌驾于归属之上；
//   - 旧固定名单元对只走 migrateLegacyRestartUnits 的内容认领
//     （属于本安装才删），与迁移路、卸载路同口径。
func disableRestartSchedule(ctx context.Context) error {
	// 关闭：无 systemd 的环境里不可能装过 timer，直接成功返回
	// （不让关开关这条路被环境卡住）。
	if InContainer() || !commandExists("systemctl") {
		return nil
	}
	binaryPath, err := resolveAgentBinaryPath()
	if err != nil {
		return fmt.Errorf("无法识别当前 agent 安装，定时重启开关请在面板上对在用安装操作: %v", err)
	}
	// F-R2B-V2-05 / D41-01：只有服务管理下的安装才有自己的
	// 定时重启单元可删；手工副本没有自己的服务，删“同名”单
	// 元删的是在用安装的计划。
	if !agentInstallServiceManaged(binaryPath) {
		return fmt.Errorf("定时重启需要 agent 运行在服务管理下（/etc/ovo_agent 或 /etc/flux_agent 安装），当前为手动运行的安装，无法关闭定时重启；请在面板上对在用安装操作")
	}
	units := restartScheduleUnitsFor(binaryPath)
	timerPath := filepath.Join(restartScheduleUnitDir, units.timer)
	servicePath := filepath.Join(restartScheduleUnitDir, units.service)
	reloadPath := filepath.Join(restartScheduleUnitDir, units.marker)

	// D41-01：删前认领——派生名只保证名字按安装派生，磁盘上的
	// 内容被另一安装占用时名字不再能证明归属。
	if err := checkRestartDerivedUnitsOwnedBy(units); err != nil {
		return err
	}
	if _, err := tuneCommand(ctx, "systemctl", "disable", "--now", units.timer); err != nil {
		// A failed stop may leave the timer armed. Keep its units for
		// retry rather than reporting a successful disable. An absent
		// timer is safe only when systemd also confirms it is inactive;
		// its leftover companion service can then be cleaned on retry.
		_, timerErr := os.Stat(timerPath)
		absent := false
		if os.IsNotExist(timerErr) {
			state, _ := tuneCommand(ctx, "systemctl", "show", "--property=LoadState", "--property=ActiveState", units.timer)
			state = "\n" + strings.TrimSpace(state) + "\n"
			absent = strings.Contains(state, "\nLoadState=not-found\n") && strings.Contains(state, "\nActiveState=inactive\n")
		}
		if !absent {
			return fmt.Errorf("停用定时重启 timer 失败: %w", err)
		}
	}
	removed := false
	for _, p := range []string{timerPath, servicePath} {
		if err := os.Remove(p); err == nil {
			removed = true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("删除定时重启单元失败 %s: %w", p, err)
		}
	}
	if err := os.Remove(reloadPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("清理定时重启 reload 状态失败: %w", err)
	}
	// D39-01 迁移：关开关时属于本安装的旧固定名单元对也一并认
	// 领删除（否则它会继续按旧时刻重启本服务）；属于另一安装
	// 的旧对不在认领范围，migrate 内部会放过。
	legacyRemoved, err := migrateLegacyRestartUnits(ctx, units.agentService)
	if err != nil {
		return err
	}
	removed = removed || legacyRemoved
	if removed {
		if _, err := tuneCommand(ctx, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload 失败: %w", err)
		}
	}
	return nil
}

// applyRestartSchedule installs or removes the timer pair per the
// setting. It is the production entry used by the command handler;
// the unit directory and systemctl go through the package seams
// (restartScheduleUnitDir, tuneCommand) so tests can drive it
// against a scratch directory.
func applyRestartSchedule(ctx context.Context, s restartScheduleSetting) error {
	if err := validateRestartScheduleSetting(s); err != nil {
		return err
	}
	// D41-01：关开关走 disableRestartSchedule——与 enable 路同
	// 口径，先认安装、再判服务管理，删前做内容归属认领；D39-01
	// 的旧固定名退回口已删：认不出安装的 disable 不再无归属删
	// 旧固定名单元。
	if !s.Enabled {
		return disableRestartSchedule(ctx)
	}

	if InContainer() || !commandExists("systemctl") {
		return fmt.Errorf("节点无 systemd，定时重启无法持久化（容器形态不支持）")
	}
	binaryPath, err := resolveAgentBinaryPath()
	if err != nil {
		return err
	}
	// F-R2B-V2-05: the timer restarts the layout service by name —
	// only a service-managed install may arm it. A self-managed
	// agent has no service of its own; arming the timer would
	// restart another install's service on schedule.
	if !agentInstallServiceManaged(binaryPath) {
		return fmt.Errorf("定时重启需要 agent 运行在服务管理下（/etc/ovo_agent 或 /etc/flux_agent 安装），当前为手动运行的安装，无法定时重启")
	}
	agentService := agentServiceNameFor(binaryPath)
	units := restartScheduleUnitsFor(binaryPath)
	timerPath := filepath.Join(restartScheduleUnitDir, units.timer)
	servicePath := filepath.Join(restartScheduleUnitDir, units.service)
	reloadPath := filepath.Join(restartScheduleUnitDir, units.marker)
	// D39-01 迁移口径：磁盘上的旧固定名单元对若属于本安装
	// （服务内容重启本服务），新计划落定并启用后就拆掉它；
	// 属于另一安装的旧对不动——它仍是对方的在用计划。
	legacyOwned := legacyRestartPairOwnedBy(agentService)
	changed := false
	// Fixed order (R18-D2-08): service first, then timer. The
	// old map iteration wrote them in random order, so a failed
	// second write could leave a half-installed pair behind; the
	// file the first write actually created is removed again when
	// the second write fails (a pre-existing identical file is
	// left alone — writeUnitIfChanged reports it as unchanged).
	// R18-R2-D2-04: a pre-existing service unit with different
	// content (a previous version's rendering, or another agent
	// service name) is NOT removed — it is restored byte for byte,
	// so a failed setting change cannot dismantle a previously
	// working schedule. Only a service file this apply created
	// (no pre-existing file) may be removed again.
	var prevService []byte
	serviceExisted := false
	if cur, err := os.ReadFile(servicePath); err == nil {
		prevService = cur
		serviceExisted = true
	}
	serviceBody := renderRestartServiceUnit(agentService)
	timerBody := renderRestartTimerUnit(s, units.service)
	prevTimer, timerReadErr := os.ReadFile(timerPath)
	if !serviceExisted || string(prevService) != serviceBody || timerReadErr != nil || string(prevTimer) != timerBody {
		// Persist the reload obligation before touching either unit. If
		// daemon-reload fails, an identical retry (even after agent
		// restart) must not skip it merely because the files now match.
		if _, err := writeUnitIfChanged(reloadPath, "pending\n"); err != nil {
			return fmt.Errorf("记录定时重启 reload 状态失败: %w", err)
		}
	}
	svcChanged, err := writeUnitIfChanged(servicePath, serviceBody)
	if err != nil {
		return fmt.Errorf("写入定时重启单元失败 %s: %w", servicePath, err)
	}
	changed = changed || svcChanged
	timerChanged, err := writeUnitIfChanged(timerPath, timerBody)
	if err != nil {
		if svcChanged {
			if serviceExisted {
				// Best effort: the apply already fails loudly;
				// a failed restore leaves the half-installed
				// pair, same as before, and is retried on the
				// next apply.
				_ = writeFileAtomic(servicePath, prevService, 0o644)
			} else {
				_ = os.Remove(servicePath)
			}
		}
		return fmt.Errorf("写入定时重启单元失败 %s: %w", timerPath, err)
	}
	changed = changed || timerChanged
	if _, err := os.Stat(reloadPath); err == nil {
		changed = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取定时重启 reload 状态失败: %w", err)
	}
	if changed {
		if _, err := tuneCommand(ctx, "systemctl", "daemon-reload"); err != nil {
			return fmt.Errorf("systemctl daemon-reload 失败: %w", err)
		}
		if err := os.Remove(reloadPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("清理定时重启 reload 状态失败: %w", err)
		}
	} else if !legacyOwned {
		// IL-NU-01：单元内容无变化时不再 enable --now。重连
		// 补发与显式保存走同一条命令；无变化的重推若每次都
		// enable --now，节点上手工停用的 timer 会在每次重连
		// 时被复活（Lightsail 教训）。设置真变更时单元必变，
		// 仍正常 enable；首次下发单元必新建，同样不受影响。
		// 例外：旧固定名单元对属于本安装时仍须往下走迁移，
		// 不能在这里提前返回。
		return nil
	}
	if changed {
		if _, err := tuneCommand(ctx, "systemctl", "enable", "--now", units.timer); err != nil {
			return fmt.Errorf("启用定时重启 timer 失败: %w", err)
		}
	}
	// D39-01 迁移：派生名计划已就位（或早已就位），再拆属于
	// 本安装的旧固定名单元对——拆完须再 reload 一次，否则
	// systemd 仍按已删的旧 timer 文件触发。
	if legacyOwned {
		legacyRemoved, err := migrateLegacyRestartUnits(ctx, agentService)
		if err != nil {
			return err
		}
		if legacyRemoved {
			if _, err := tuneCommand(ctx, "systemctl", "daemon-reload"); err != nil {
				return fmt.Errorf("systemctl daemon-reload 失败: %w", err)
			}
		}
	}
	return nil
}

// handleSetRestartSchedule handles the panel's SetRestartSchedule
// command: validate (again — the panel already judged), then apply.
// Applying is serialized with the other mutation commands by the
// dispatch layer (isMutationCommand), and the operation itself is
// idempotent, so a reconnect re-push of the same setting is a no-op.
func (w *WebSocketReporter) handleSetRestartSchedule(data interface{}) error {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("序列化定时重启设置失败: %v", err)
	}
	var s restartScheduleSetting
	if err := json.Unmarshal(jsonData, &s); err != nil {
		return fmt.Errorf("解析定时重启设置失败: %v", err)
	}
	if err := validateRestartScheduleSetting(s); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return applyRestartSchedule(ctx, s)
}

// A delayed transient oneshot survives the agent stopping itself. It uses the
// same layout-derived service name and upgrade-lock guard as scheduled restart.
var immediateRestartUntil atomic.Int64

func agentImmediateRestartPending() bool { return time.Now().Unix() < immediateRestartUntil.Load() }

func refuseDuringAgentUpgrade() error {
	raw, err := os.ReadFile(agentUpgradeTimerLockPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("无法读取升级锁，拒绝操作: %w", err)
	}
	if stamp, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && time.Now().Unix()-stamp < agentUpgradeTimerLockTTLSeconds {
		return fmt.Errorf("agent 升级或回退正在执行，请等待其完成")
	}
	return nil
}

func scheduleImmediateAgentRestart(ctx context.Context) error {
	if upgradeInContainer() || !commandExists("systemctl") || !commandExists("systemd-run") {
		return fmt.Errorf("立即重启需要 systemd（systemctl 和 systemd-run），容器形态不支持")
	}
	binaryPath, err := resolveAgentBinaryPath()
	if err != nil {
		return err
	}
	if !agentInstallServiceManaged(binaryPath) {
		return fmt.Errorf("立即重启需要服务管理下的 /etc/ovo_agent 或 /etc/flux_agent 安装；当前为手动运行，无法立即重启")
	}
	if err := refuseDuringAgentUpgrade(); err != nil {
		return err
	}
	if agentImmediateRestartPending() {
		return fmt.Errorf("agent 正在重启，请等待重连")
	}
	// Reserve until either the new process starts (fresh memory), or the bounded
	// verification window expires. Upgrades arriving during the 2s delay refuse.
	immediateRestartUntil.Store(time.Now().Add(2 * time.Minute).Unix())
	service := agentServiceNameFor(binaryPath)
	command := agentRestartGuard(service)
	_, err = tuneCommand(ctx, "systemd-run", "--unit=ovo-agent-restart-now-"+strconv.FormatInt(time.Now().UnixNano(), 10), "--on-active=2s", "--collect", "/bin/sh", "-c", command)
	if err != nil {
		immediateRestartUntil.Store(0)
		return fmt.Errorf("创建立即重启任务失败: %w", err)
	}
	return nil
}

// Keep download/preflight failures next to restart-script output, with the
// existing 1MiB cap. Never log payloads, URLs, PSKs or request credentials.
func appendAgentUpgradeEvent(message string) {
	binaryPath, err := resolveAgentBinaryPath()
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(binaryPath), "agent-upgrade.log")
	if st, err := os.Stat(path); err == nil && st.Size() > agentUpgradeLogMaxBytes {
		_ = os.Truncate(path, 0)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	message = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, message)
	// Download errors can contain remote URLs. Preserve the category locally;
	// detailed transport errors remain in the correlated command response.
	if strings.Contains(message, "http://") || strings.Contains(message, "https://") {
		message = "upgrade failed: download/HTTP error (see agent journal and panel command receipt)"
	}
	if len(message) > 1000 {
		message = message[:1000]
	}
	_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), message)
}
