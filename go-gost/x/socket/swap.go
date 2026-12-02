package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v3/disk"
)

// --- 节点一键设置 Swap（面板节点页功能，后端半） ---
//
// 面板经 SwapInfo / SwapSet 两条命令管理节点上的 /swapfile：
//   - SwapInfo 只读回全机 swap 现状（/proc/swaps 全量条目，含非
//     面板管理的分区/他文件 swap——只报不动）、磁盘剩余、总内存、
//     /swapfile 是否在场及其在盘大小（fileSizeMB）；
//   - SwapSet {sizeGB} 把 /swapfile 建到/调整到目标大小：空间校验
//     （目标＋256MB 预留）、swapoff 风险校验（现有已用量大于可用
//     内存时拒绝，防 swapoff 把换出页压回内存压死小机）、重建、
//     /etc/fstab 幂等收敛为恰好一条托管行。任一步失败回结构化
//     错误（步骤＋原因＋当前实际状态），且尽力恢复执行前状态，
//     不留「fstab 写了 swap 没启用」一类半成品。
//
// 校验边界与面板侧 nodeSwapSet 一致（面板判＋agent 复判）：
// sizeGB 为 1–32 的整数。

const (
	swapFilePath      = "/swapfile"
	swapBackupSuffix  = ".ovo-bak"
	swapFstabPath     = "/etc/fstab"
	swapProcSwapsPath = "/proc/swaps"
	swapMinSizeGB     = 1
	swapMaxSizeGB     = 32
	// swapReserveMB 是目标大小之外的磁盘预留：fallocate/dd 落盘
	// 与 mkswap 元数据之外，给系统留一口呼吸空间。
	swapReserveMB = 256
)

// swapEntryInfo 是 /proc/swaps 的一行（全机口径，含非托管条目）。
type swapEntryInfo struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	SizeMB int64  `json:"sizeMB"`
	UsedMB int64  `json:"usedMB"`
}

// swapTotals 是 before/after 的全机 swap 总量口径。
type swapTotals struct {
	TotalMB int64 `json:"totalMB"`
	UsedMB  int64 `json:"usedMB"`
}

// swapInfoReply 是 SwapInfo 的回执（契约字段名勿改）。
type swapInfoReply struct {
	TotalMB            int64           `json:"totalMB"`
	UsedMB             int64           `json:"usedMB"`
	Entries            []swapEntryInfo `json:"entries"`
	DiskFreeMB         int64           `json:"diskFreeMB"`
	MemTotalMB         int64           `json:"memTotalMB"`
	ManagedFilePresent bool            `json:"managedFilePresent"`
	// FileSizeMB 是 /swapfile 在磁盘上的实际文件大小（stat 口径，
	// MB 向下取整）；文件不在盘为 0。与启用状态无关——在盘未启用
	// 也回真实大小。R18-D2-01：这块占量在重建期间仍占盘，不计入
	// SwapSet 容量校验的可用（只认真实磁盘剩余）；前端预检须凭此
	// 字段逐字镜像同一谓词（R3-NODE-01）。
	FileSizeMB int64 `json:"fileSizeMB"`
}

// swapSetReply 是 SwapSet 成功回执：全机总量 before → after。
type swapSetReply struct {
	Before   swapTotals `json:"before"`
	After    swapTotals `json:"after"`
	SizeGB   int        `json:"sizeGB"`
	Warnings []string   `json:"warnings,omitempty"`
}

// swapEnv 是 Swap 命令的执行环境：文件路径与命令执行器集中于此，
// 单测以临时目录＋替身执行器整替（不触真 swapon/mkswap）。
type swapEnv struct {
	procSwapsPath string
	meminfoPath   string
	fstabPath     string
	filePath      string
	backupPath    string
	// ownerSidecarPath 是本 agent 安装目录下的 Swap 归属标记
	// （managed-swap.json）路径：SwapSet 建 Swap 时写、卸载清
	// Swap 时认。空表示未配置归属追踪（只在 os.Executable 不可
	// 得时出现），此时清理一律按归属不明保留。
	ownerSidecarPath string
	run              func(ctx context.Context, name string, args ...string) (string, error)
	diskFreeMB       func(path string) (int64, error)
	inContainer      func() bool
}

// managedSwapSidecarName 是 Swap 归属标记的文件名，落在创建方
// agent 的安装目录里（D-1）：fstab 规范行只能证明“某方创建”，
// 归属标记才证明“本 agent 创建”。
const managedSwapSidecarName = "managed-swap.json"

// managedSwapOwnership 是归属标记的内容：创建者安装名＋Swap
// 文件路径＋大小＋创建时间。卸载认领只比对 SwapFile（标记落在
// 本安装目录里本身就是归属证明）；InstallName 供披露与排障。
type managedSwapOwnership struct {
	InstallName string `json:"installName"`
	SwapFile    string `json:"swapFile"`
	SizeGB      int    `json:"sizeGB,omitempty"`
	CreatedAt   string `json:"createdAt"`
}

// swapOwnerSidecarPath 由当前 agent 二进制所在目录派生归属标记
// 路径（脚本形态 /etc/<name>/<name> → /etc/<name>/managed-swap.json）。
// 二进制定位失败时返回 ""，调用方按归属不明处理。
func swapOwnerSidecarPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), managedSwapSidecarName)
}

func realSwapEnv() swapEnv {
	return swapEnv{
		procSwapsPath:    swapProcSwapsPath,
		meminfoPath:      tuneMeminfoPath,
		fstabPath:        swapFstabPath,
		filePath:         swapFilePath,
		backupPath:       swapFilePath + swapBackupSuffix,
		ownerSidecarPath: swapOwnerSidecarPath(),
		run:              runTuneCommand,
		diskFreeMB:       swapDiskFreeMB,
		inContainer:      InContainer,
	}
}

// readOwnership 读本安装的归属标记，报告本 Swap 是否归本 agent
// 所有。无标记、标记损坏、标记指向他方文件时一律不认（false＋
// 原因），调用方按保留处理，绝不在归属不明时删除。
func (e swapEnv) readOwnership() (bool, string) {
	if e.ownerSidecarPath == "" {
		return false, "未配置归属标记路径"
	}
	b, err := os.ReadFile(e.ownerSidecarPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, "无归属标记（非本 agent 创建，或创建于归属标记引入之前）"
		}
		return false, fmt.Sprintf("归属标记读取失败（%v）", err)
	}
	var own managedSwapOwnership
	if err := json.Unmarshal(b, &own); err != nil {
		return false, "归属标记无法解析"
	}
	if own.SwapFile == "" || own.SwapFile != e.filePath {
		if own.InstallName != "" {
			return false, fmt.Sprintf("归属标记指向他方 Swap 文件（创建者 %s）", own.InstallName)
		}
		return false, "归属标记指向他方 Swap 文件"
	}
	return true, ""
}

// writeOwnership 在 SwapSet 成功启用新 Swap 后写归属标记（尽力
// 而为）：写失败不推翻已生效的 Swap，调用方须把失败写进回执
// 警告——无标记的 Swap 日后卸载时会被保留，需人工处理。
func (e swapEnv) writeOwnership(sizeGB int) error {
	if e.ownerSidecarPath == "" {
		return fmt.Errorf("无法确定归属标记路径")
	}
	own := managedSwapOwnership{
		InstallName: filepath.Base(filepath.Dir(e.ownerSidecarPath)),
		SwapFile:    e.filePath,
		SizeGB:      sizeGB,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	b, err := json.Marshal(own)
	if err != nil {
		return err
	}
	return writeFileAtomic(e.ownerSidecarPath, b, 0o600)
}

// swapDiskFreeMB 返回 path 所在文件系统的可用空间（MB）。
func swapDiskFreeMB(path string) (int64, error) {
	usage, err := disk.Usage(path)
	if err != nil {
		return 0, err
	}
	return int64(usage.Free / (1024 * 1024)), nil
}

// --- 纯函数：解析与校验 -------------------------------------------------

// parseSwaps 解析 /proc/swaps 内容。首行是表头（Filename 开头）；
// 畸形行（字段不足/数值非法）整行跳过——内核不会写出这种行，跳过
// 比整单失败更贴近「只读现状」的用途。Size/Used 单位 KiB，出口
// 统一换算为 MB。
func parseSwaps(content []byte) []swapEntryInfo {
	entries := []swapEntryInfo{}
	for _, line := range strings.Split(string(content), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == "Filename" {
			continue
		}
		if len(f) < 4 {
			continue
		}
		sizeKiB, err1 := strconv.ParseInt(f[2], 10, 64)
		usedKiB, err2 := strconv.ParseInt(f[3], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		entries = append(entries, swapEntryInfo{
			Name:   f[0],
			Type:   f[1],
			SizeMB: sizeKiB / 1024,
			UsedMB: usedKiB / 1024,
		})
	}
	return entries
}

// parseMeminfoKB 取 /proc/meminfo 中 key（如 MemTotal）的 KiB 值。
func parseMeminfoKB(content []byte, key string) (int64, bool) {
	prefix := key + ":"
	for _, line := range strings.Split(string(content), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			return 0, false
		}
		v, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

// isManagedFstabLine 判一行 fstab 是否为托管文件的条目行（注释行
// 不算——那是用户自己的标注，收敛时原样保留）。
func isManagedFstabLine(line string, filePath string) bool {
	t := strings.TrimSpace(line)
	if t == "" || strings.HasPrefix(t, "#") {
		return false
	}
	f := strings.Fields(t)
	return len(f) > 0 && f[0] == filePath
}

// convergeFstab 把 fstab 内容收敛为恰好一条托管条目
// 「<filePath> none swap sw 0 0」：已有托管行（无论旧参数形态）
// 在原位替换为标准行、重复行删除、无则末尾追加；其他所有行
// （注释、其他文件系统、其他 swap 条目）逐字保留、顺序不变。
// 返回收敛后内容与是否发生变化。
func convergeFstab(content string, filePath string) (string, bool) {
	canonical := filePath + " none swap sw 0 0"
	body := strings.TrimSuffix(content, "\n")
	var lines []string
	if body != "" {
		lines = strings.Split(body, "\n")
	}
	out := make([]string, 0, len(lines)+1)
	seen := false
	for _, line := range lines {
		if isManagedFstabLine(line, filePath) {
			if !seen {
				out = append(out, canonical)
				seen = true
			}
			continue
		}
		out = append(out, line)
	}
	if !seen {
		out = append(out, canonical)
	}
	result := strings.Join(out, "\n") + "\n"
	return result, result != content
}

// validateSwapSizeGB 是面板/agent 共用的大小边界（两端复判）。
func validateSwapSizeGB(sizeGB int) error {
	if sizeGB < swapMinSizeGB || sizeGB > swapMaxSizeGB {
		return fmt.Errorf("Swap 大小须在 %d–%d GB 之间，收到 %d GB", swapMinSizeGB, swapMaxSizeGB, sizeGB)
	}
	return nil
}

// checkSwapCapacity 判磁盘是否装得下目标：重建时旧文件只是改名
// 备份、仍占盘，新文件再整块 fallocate，峰值占用是旧+新——旧文件
// 占量绝不能计入可用；只认真实磁盘剩余，目标之外另留 swapReserveMB
// 预留。（R18-D2-01：旧谓词把旧文件占量计入可用，面板预检放行的
// 调整会在 swapoff 之后因 ENOSPC 失败。）existingFileMB 只用于
// 报错文案，不参与可用计算。
func checkSwapCapacity(diskFreeMB int64, existingFileMB int64, sizeGB int) error {
	needMB := int64(sizeGB)*1024 + swapReserveMB
	availMB := diskFreeMB
	if availMB < needMB {
		return fmt.Errorf("磁盘空间不足：设置 %d GB Swap 需要至少 %d MB 磁盘剩余（目标 %d MB＋预留 %d MB），当前磁盘剩余 %d MB（现有 /swapfile 占用 %d MB 在重建期间仍占盘，不计入可用）",
			sizeGB, needMB, int64(sizeGB)*1024, swapReserveMB, availMB, existingFileMB)
	}
	return nil
}

// swapoffUnsafe 判 swapoff 风险：现有已用量大于当前可用内存时，
// swapoff 会把换出页全部压回内存，可能把小内存机当场压死。
func swapoffUnsafe(managedUsedMB int64, memAvailableMB int64) bool {
	return managedUsedMB > memAvailableMB
}

// --- 状态读取 -----------------------------------------------------------

type swapState struct {
	entries    []swapEntryInfo
	totals     swapTotals
	memTotalMB int64
	memAvailMB int64
	memAvailOK bool
	managed    *swapEntryInfo // filePath 的在用条目，未启用时为 nil
	fileOnDisk bool
	fileSizeMB int64
}

func (e swapEnv) readState() (swapState, error) {
	var st swapState
	swapsRaw, err := os.ReadFile(e.procSwapsPath)
	if err != nil {
		return st, fmt.Errorf("读取 Swap 状态失败: %v", err)
	}
	st.entries = parseSwaps(swapsRaw)
	for i := range st.entries {
		st.totals.TotalMB += st.entries[i].SizeMB
		st.totals.UsedMB += st.entries[i].UsedMB
		if st.entries[i].Name == e.filePath {
			entry := st.entries[i]
			st.managed = &entry
		}
	}
	memRaw, err := os.ReadFile(e.meminfoPath)
	if err != nil {
		return st, fmt.Errorf("读取内存信息失败: %v", err)
	}
	memTotalKiB, ok := parseMeminfoKB(memRaw, "MemTotal")
	if !ok {
		return st, fmt.Errorf("读取内存信息失败: %s 中找不到 MemTotal", e.meminfoPath)
	}
	st.memTotalMB = memTotalKiB / 1024
	if availKiB, ok := parseMeminfoKB(memRaw, "MemAvailable"); ok {
		st.memAvailMB = availKiB / 1024
		st.memAvailOK = true
	}
	if fi, err := os.Stat(e.filePath); err == nil {
		st.fileOnDisk = true
		st.fileSizeMB = fi.Size() / (1024 * 1024)
	}
	return st, nil
}

// --- SwapInfo -----------------------------------------------------------

func (e swapEnv) info() (swapInfoReply, error) {
	st, err := e.readState()
	if err != nil {
		return swapInfoReply{}, err
	}
	freeMB, err := e.diskFreeMB(filepath.Dir(e.filePath))
	if err != nil {
		return swapInfoReply{}, fmt.Errorf("读取磁盘剩余空间失败: %v", err)
	}
	return swapInfoReply{
		TotalMB:            st.totals.TotalMB,
		UsedMB:             st.totals.UsedMB,
		Entries:            st.entries,
		DiskFreeMB:         freeMB,
		MemTotalMB:         st.memTotalMB,
		ManagedFilePresent: st.fileOnDisk || st.managed != nil,
		FileSizeMB:         st.fileSizeMB,
	}, nil
}

// --- SwapSet ------------------------------------------------------------

// swapStepError 是 SwapSet 失败回执的统一形态：步骤＋原因＋当前
// 实际状态，三段缺一不可（前端原文透传给用户看）。
func swapStepError(step string, cause error, stateNote string) error {
	return fmt.Errorf("设置 Swap 失败（%s）: %v；%s", step, cause, stateNote)
}

func (e swapEnv) set(ctx context.Context, sizeGB int) (swapSetReply, error) {
	if err := validateSwapSizeGB(sizeGB); err != nil {
		return swapSetReply{}, err
	}
	if e.inContainer() {
		return swapSetReply{}, fmt.Errorf("节点 agent 运行在容器中，无法管理宿主机的 Swap")
	}
	st, err := e.readState()
	if err != nil {
		return swapSetReply{}, err
	}
	before := st.totals

	freeMB, err := e.diskFreeMB(filepath.Dir(e.filePath))
	if err != nil {
		return swapSetReply{}, fmt.Errorf("读取磁盘剩余空间失败: %v", err)
	}
	if err := checkSwapCapacity(freeMB, st.fileSizeMB, sizeGB); err != nil {
		return swapSetReply{}, err
	}

	wasActive := st.managed != nil
	if wasActive {
		if st.managed.UsedMB > 0 {
			if !st.memAvailOK {
				return swapSetReply{}, fmt.Errorf("拒绝执行：无法读取当前可用内存（MemAvailable 缺失），不能确认 swapoff 现有 Swap（已用 %d MB）是否安全；机器状态未改变", st.managed.UsedMB)
			}
			if swapoffUnsafe(st.managed.UsedMB, st.memAvailMB) {
				return swapSetReply{}, fmt.Errorf("拒绝执行：现有 /swapfile 已用 %d MB，超过当前可用内存 %d MB，此时 swapoff 会把换出页全部压回内存，可能把机器压死；请先降低内存占用或在低峰期再试。机器状态未改变", st.managed.UsedMB, st.memAvailMB)
			}
		}
		if _, err := e.run(ctx, "swapoff", e.filePath); err != nil {
			return swapSetReply{}, swapStepError("关闭现有 Swap", err, "机器状态未改变，现有 Swap 仍在启用中")
		}
	}

	// 旧文件先改名备份：重建任一步失败都以它恢复执行前状态；
	// fstab 在新 Swap 真正启用前一字不动，杜绝「fstab 已写、
	// swap 没启用」的半成品。
	backedUp := false
	if st.fileOnDisk {
		_ = os.Remove(e.backupPath) // 清理上次崩溃残留的备份（尽力）
		if err := os.Rename(e.filePath, e.backupPath); err != nil {
			return swapSetReply{}, swapStepError("备份现有 /swapfile", err, e.restoreActiveNote(wasActive))
		}
		backedUp = true
	}
	restore := func(step string, cause error) (swapSetReply, error) {
		return swapSetReply{}, swapStepError(step, cause, e.restoreFromBackup(backedUp, wasActive))
	}

	if _, err := e.run(ctx, "fallocate", "-l", fmt.Sprintf("%dG", sizeGB), e.filePath); err != nil {
		// fallocate 在个别文件系统上不受支持（overlayfs 等），
		// 回退 dd 顺序写。
		if _, derr := e.run(ctx, "dd", "if=/dev/zero", "of="+e.filePath, "bs=1M",
			fmt.Sprintf("count=%d", sizeGB*1024), "status=none"); derr != nil {
			return restore("创建 Swap 文件", fmt.Errorf("fallocate 失败（%v），dd 回退亦失败（%v）", err, derr))
		}
	}
	if err := os.Chmod(e.filePath, 0o600); err != nil {
		return restore("设置 Swap 文件权限", err)
	}
	if _, err := e.run(ctx, "mkswap", e.filePath); err != nil {
		return restore("格式化 Swap（mkswap）", err)
	}
	if _, err := e.run(ctx, "swapon", e.filePath); err != nil {
		return restore("启用 Swap（swapon）", err)
	}

	// 新 Swap 已生效，先落归属标记（D-1）：此后卸载凭它认领。
	// 写失败不推翻已生效的 Swap，只告警——无标记的 Swap 日后
	// 卸载时会被保留，需人工处理。
	var warnings []string
	if err := e.writeOwnership(sizeGB); err != nil {
		warnings = append(warnings, fmt.Sprintf("Swap 归属标记写入失败（%v），卸载时将保留本 Swap，请人工处理", err))
	}

	// 新 Swap 已生效：旧备份内容（换出页已在 swapoff 时回内存）
	// 不再有恢复价值，先清备份；再收敛 fstab——这一步失败不回滚
	// 已生效的 Swap，但错误里必须明示实际状态与人工补法。
	if backedUp {
		if err := os.Remove(e.backupPath); err != nil {
			warnings = append(warnings, fmt.Sprintf("旧 Swap 备份文件 %s 删除失败，可人工删除: %v", e.backupPath, err))
		}
	}
	if err := e.convergeFstabFile(); err != nil {
		return swapSetReply{}, fmt.Errorf("Swap 已按 %d GB 启用，但写入 /etc/fstab 失败: %v；当前实际状态：新 Swap 正在生效，但重启后不会自动挂载，请人工在 /etc/fstab 中补一行「%s none swap sw 0 0」", sizeGB, err, e.filePath)
	}

	after, err := e.readState()
	if err != nil {
		return swapSetReply{}, fmt.Errorf("Swap 已按 %d GB 启用，但复读状态失败: %v；请用 SwapInfo 刷新确认当前状态", sizeGB, err)
	}
	return swapSetReply{Before: before, After: after.totals, SizeGB: sizeGB, Warnings: warnings}, nil
}

// restoreActiveNote 用于「swapoff 已执行、备份改名失败」一步：
// 旧文件还在原地，尽量把 Swap 重新启用后报告实际状态。
func (e swapEnv) restoreActiveNote(wasActive bool) string {
	if !wasActive {
		return "现有 /swapfile 未被改动"
	}
	if _, err := e.run(context.Background(), "swapon", e.filePath); err != nil {
		return fmt.Sprintf("现有 /swapfile 已被关闭且重新启用失败（%v）：当前无 Swap 生效，请人工执行 swapon %s", err, e.filePath)
	}
	return "现有 Swap 已重新启用，机器状态未改变"
}

// restoreFromBackup 在重建中途失败时恢复执行前状态，返回给用户
// 的实际状态说明。恢复动作走 Background 上下文：触发失败的
// 命令预算可能已耗尽，不能连恢复一起饿死。
func (e swapEnv) restoreFromBackup(backedUp bool, wasActive bool) string {
	_ = os.Remove(e.filePath) // 清掉未完成的新文件（尽力）
	if !backedUp {
		if wasActive {
			// R18-D2-13: 旧 Swap 已在重建前被 swapoff 关闭，
			// 又没有备份文件可恢复——机器此刻无 Swap 生效，
			// "保持执行前状态" 是假话。
			return "旧 Swap 已关闭且无文件可恢复，当前无 Swap 生效，请人工重建"
		}
		return "已清理未完成的 Swap 文件，机器保持执行前状态"
	}
	if err := os.Rename(e.backupPath, e.filePath); err != nil {
		return fmt.Sprintf("恢复旧 Swap 文件失败（%v）：旧文件保留在 %s，当前 /swapfile 未启用，需人工处理", err, e.backupPath)
	}
	if wasActive {
		if _, err := e.run(context.Background(), "swapon", e.filePath); err != nil {
			return fmt.Sprintf("旧 Swap 文件已还原到 %s，但重新启用失败（%v）：当前无 Swap 生效，请人工执行 swapon %s", e.filePath, err, e.filePath)
		}
		return "已恢复执行前状态：旧 /swapfile 已还原并重新启用"
	}
	return "已恢复执行前状态：旧 /swapfile 文件已还原（原本未启用）"
}

// convergeFstabFile 把 /etc/fstab 收敛为恰好一条托管条目（内容
// 不变时不写盘）。托管路径以外的条目一律不碰。
func (e swapEnv) convergeFstabFile() error {
	content, err := os.ReadFile(e.fstabPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	next, changed := convergeFstab(string(content), e.filePath)
	if !changed {
		return nil
	}
	return writeFileAtomic(e.fstabPath, []byte(next), 0o644)
}

// --- 卸载托管 Swap（R18-D2-02） -------------------------------------------
//
// 面板自卸载须一并处理面板托管的 /swapfile，否则卸载后节点上仍
// 残留最高 32GB 的 swap 文件、fstab 行还在、swap 甚至继续生效，
// 而面板上已无该节点、无删除入口。处置取严格口径：
//   - 托管认定只认规范 fstab 行「<file> none swap sw 0 0」（面板
//     SwapSet 与装机脚本写入的唯一形态）；无规范行但在用/在盘
//     的 /swapfile 疑似人工或他方创建，一律保留并披露，不删；
//   - 删除前先做 swapoff 安全校验（与 SwapSet 同口径：已用量大
//     于可用内存、或可用内存读不到时不 swapoff），不安全时保留
//     并披露，步骤判成功（Skipped）；
//   - 顺序先 swapoff、再断持久化（删 fstab 行）、再删文件：任
//     一步失败时失败文案须与机器实况一致，绝不谎报已删。
//     swapoff 必须在删 fstab 行之前（P2-4）：swapoff 失败时
//     fstab 行还在，重跑可重试；反过来先删行、swapoff 再失败，
//     重跑就因无托管行判“疑似人工创建”永久保留。
// 容器形态不管理宿主机 Swap（SwapSet 同为拒绝），清理与预检都
// 直接跳过。

// swapCleanupReport 是托管 Swap 清理的逐项结果，口径与
// hostTuningCleanupReport 同形：Removed 已删除、Skipped 因归属
// 或安全守卫跳过（条目内含原因）、Failed 删除失败（条目内含原
// 因与当前实际状态）。
type swapCleanupReport struct {
	Removed []string
	Skipped []string
	Failed  []string
}

// isCanonicalManagedFstabLine 判一行 fstab 是否为托管文件的规范
// 条目行：六字段逐字等于「<file> none swap sw 0 0」。注释行、
// 非规范参数行（defaults 等）、他方条目一律不算——写出规范行
// 的只有面板 SwapSet 与装机脚本，别的形态都按非托管保留。
func isCanonicalManagedFstabLine(line string, filePath string) bool {
	f := strings.Fields(line)
	return len(f) == 6 && f[0] == filePath && f[1] == "none" && f[2] == "swap" && f[3] == "sw" && f[4] == "0" && f[5] == "0"
}

// removeManagedFstabLines 从 fstab 内容里删掉全部规范托管行，
// 其他行（注释、其他文件系统、非规范 swap 行、他方 swap 条目）
// 逐字保留、顺序不变。无规范行时返回原内容、不改动。
func removeManagedFstabLines(content string, filePath string) (string, bool) {
	if !strings.Contains(content, filePath) {
		return content, false
	}
	body := strings.TrimSuffix(content, "\n")
	var lines []string
	if body != "" {
		lines = strings.Split(body, "\n")
	}
	out := make([]string, 0, len(lines))
	removed := false
	for _, line := range lines {
		if isCanonicalManagedFstabLine(line, filePath) {
			removed = true
			continue
		}
		out = append(out, line)
	}
	if !removed {
		return content, false
	}
	if len(out) == 0 {
		return "", true
	}
	return strings.Join(out, "\n") + "\n", true
}

// managedFstabLinePresent 只读判定 fstab 是否含规范托管行；
// fstab 不存在即无托管行，其他读错误如实返回（归属无法确认时
// 调用方须按保留处理，不得当作无托管行删除）。
func (e swapEnv) managedFstabLinePresent() (bool, error) {
	content, err := os.ReadFile(e.fstabPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	for _, line := range strings.Split(string(content), "\n") {
		if isCanonicalManagedFstabLine(line, e.filePath) {
			return true, nil
		}
	}
	return false, nil
}

// removeManagedFstabLine 删掉 fstab 里的规范托管行（内容不变时
// 不写盘）。fstab 不存在即无行可删。
func (e swapEnv) removeManagedFstabLine() error {
	content, err := os.ReadFile(e.fstabPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	next, changed := removeManagedFstabLines(string(content), e.filePath)
	if !changed {
		return nil
	}
	return writeFileAtomic(e.fstabPath, []byte(next), 0o644)
}

// swapUninstallAssessment 是卸载前对托管 Swap 的只读评估，供
// ack 回执预告处置范围（将删除 / 将保留及原因）。
type swapUninstallAssessment struct {
	InContainer   bool
	Managed       bool // fstab 含规范托管行
	Owned         bool // 本安装的归属标记指认本 Swap 文件
	OwnershipNote string
	FilePresent   bool
	Active        bool
	FileSizeMB    int64
	UsedMB        int64
	MemAvailMB    int64
	MemAvailOK    bool
	SwapoffUnsafe bool // 在用且已用量大于可用内存
	ReadErr       error
}

// assessManagedSwap 只读评估托管 Swap 现状，不动任何状态。容器
// 形态直接返回 InContainer（宿主机 Swap 不归容器 agent 管）。
func (e swapEnv) assessManagedSwap() swapUninstallAssessment {
	var a swapUninstallAssessment
	if e.inContainer() {
		a.InContainer = true
		return a
	}
	st, err := e.readState()
	if err != nil {
		a.ReadErr = err
		return a
	}
	a.FilePresent = st.fileOnDisk
	a.FileSizeMB = st.fileSizeMB
	if st.managed != nil {
		a.Active = true
		a.UsedMB = st.managed.UsedMB
	}
	a.MemAvailMB = st.memAvailMB
	a.MemAvailOK = st.memAvailOK
	if a.Active && a.UsedMB > 0 && a.MemAvailOK {
		a.SwapoffUnsafe = swapoffUnsafe(a.UsedMB, a.MemAvailMB)
	}
	managed, ferr := e.managedFstabLinePresent()
	if ferr != nil {
		a.ReadErr = ferr
		return a
	}
	a.Managed = managed
	if managed {
		a.Owned, a.OwnershipNote = e.readOwnership()
	}
	return a
}

// warnings 把评估结论渲染成 ack 回执 warnings：无托管 Swap 时
// 为空（回执保持既有形态）；其余情形各一条，点名将删除还是将
// 保留、以及保留的原因与数字。
func (a swapUninstallAssessment) warnings() []string {
	if a.InContainer {
		return nil
	}
	if a.ReadErr != nil {
		return []string{fmt.Sprintf("卸载无法确认节点 Swap 状态（%v），将保留 /swapfile 与 fstab 行，请人工处理", a.ReadErr)}
	}
	if !a.Managed {
		if !a.Active && !a.FilePresent {
			return nil
		}
		return []string{fmt.Sprintf("检测到 /swapfile 在用或在盘（在盘约 %d MB），但 /etc/fstab 无面板托管行（/swapfile none swap sw 0 0），疑似人工或他方创建，卸载将保留，请人工处理", a.FileSizeMB)}
	}
	// D-1：托管行在、但归属标记不指认本 Swap 时，卸载只保留、不删除。
	if !a.Owned {
		return []string{fmt.Sprintf("检测到托管 Swap /swapfile（在盘约 %d MB），但归属无法确认归本 agent（%s），卸载将保留 /swapfile 与 fstab 行，请人工处理", a.FileSizeMB, a.OwnershipNote)}
	}
	if a.Active && a.UsedMB > 0 {
		if !a.MemAvailOK {
			return []string{fmt.Sprintf("托管 Swap /swapfile 已用 %d MB，但无法读取当前可用内存（MemAvailable 缺失），不能确认 swapoff 是否安全，卸载将保留 /swapfile 与 fstab 行，请人工处理", a.UsedMB)}
		}
		if a.SwapoffUnsafe {
			return []string{fmt.Sprintf("托管 Swap /swapfile 已用 %d MB，超过当前可用内存 %d MB，此时 swapoff 会把换出页压回内存，卸载将保留 /swapfile 与 fstab 行，请先降低内存占用或在低峰期重试", a.UsedMB, a.MemAvailMB)}
		}
	}
	if a.FilePresent {
		return []string{fmt.Sprintf("卸载将删除托管 Swap /swapfile（在盘约 %d MB）并删除其 /etc/fstab 托管行", a.FileSizeMB)}
	}
	return []string{"卸载将删除 /etc/fstab 中的托管 Swap 行（/swapfile 文件已不在盘）"}
}

// cleanupManagedSwap 执行托管 Swap 清理（卸载步骤用）。顺序：
// 先认归属（本安装的归属标记须指认本文件，否则保留）→ swapoff
// （如在用）→ 删陈旧备份 → 断持久化（删 fstab 规范行）→ 删
// 文件 → 清归属标记。任一步失败即停，失败条目写明当前实际状
// 态与人工补法；归属不明或 swapoff 不安全时保留并进 Skipped
// （步骤判成功，不阻塞卸载）。
func (e swapEnv) cleanupManagedSwap(ctx context.Context) swapCleanupReport {
	var rep swapCleanupReport
	if e.inContainer() {
		rep.Skipped = append(rep.Skipped, "容器形态无法管理宿主机 Swap，/swapfile 与 fstab 行保留")
		return rep
	}
	st, err := e.readState()
	if err != nil {
		rep.Skipped = append(rep.Skipped, fmt.Sprintf("无法读取 Swap 状态（%v），不能确认 swapoff 是否安全，/swapfile 与 fstab 行保留，请人工处理", err))
		return rep
	}
	managed, ferr := e.managedFstabLinePresent()
	if ferr != nil {
		rep.Skipped = append(rep.Skipped, fmt.Sprintf("无法读取 /etc/fstab（%v），不能确认托管归属，/swapfile 与 fstab 行保留，请人工处理", ferr))
		return rep
	}
	if !managed {
		if st.managed != nil || st.fileOnDisk {
			state := "在盘未启用"
			if st.managed != nil {
				state = "正在启用"
			}
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("/swapfile %s（在盘约 %d MB），但 /etc/fstab 无面板托管行（%s none swap sw 0 0），疑似人工或他方创建，卸载保留，请人工处理", state, st.fileSizeMB, e.filePath))
		}
		return rep
	}
	// 托管形态：先过归属门（D-1）——只有本安装目录下的归属
	// 标记指认本文件时才删；无标记、标记损坏、标记指向他方文
	// 件时一律保留并披露（Skipped，步骤判成功），不碰文件与
	// fstab 行。fstab 规范行只能证明“某方创建”，不能证明是本
	// agent 创建：同一宿主多 agent 时，一个 agent 的卸载不得删
	// 另一个 agent 或宿主本身的 Swap。
	if owned, note := e.readOwnership(); !owned {
		rep.Skipped = append(rep.Skipped, fmt.Sprintf("托管 Swap /swapfile 的归属无法确认归本 agent（%s），卸载保留 /swapfile（如在盘）与 fstab 托管行，请人工处理", note))
		return rep
	}
	// 托管形态：swapoff 安全校验（与 SwapSet 同口径）。
	if st.managed != nil && st.managed.UsedMB > 0 {
		if !st.memAvailOK {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("托管 Swap /swapfile 已用 %d MB，但无法读取当前可用内存（MemAvailable 缺失），不能确认 swapoff 是否安全，/swapfile 与 fstab 行保留，请人工处理", st.managed.UsedMB))
			return rep
		}
		if swapoffUnsafe(st.managed.UsedMB, st.memAvailMB) {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("托管 Swap /swapfile 已用 %d MB，超过当前可用内存 %d MB，此时 swapoff 会把换出页压回内存，/swapfile 与 fstab 行保留，请先降低内存占用或在低峰期重试", st.managed.UsedMB, st.memAvailMB))
			return rep
		}
	}
	// 1) 在用则先 swapoff（P2-4：必须在删 fstab 行之前）：失败
	// 即停，fstab 行与文件一字未动，重跑可重试；文件不动（删启
	// 用中的文件是未定义行为，绝不能越过失败继续）。
	if st.managed != nil {
		if _, err := e.run(ctx, "swapoff", e.filePath); err != nil {
			rep.Failed = append(rep.Failed, fmt.Sprintf("关闭 Swap 失败（%v）；fstab 托管行与 /swapfile 均保留（仍在启用中），请人工执行 swapoff %s 后重试卸载", err, e.filePath))
			return rep
		}
	}
	// 2) 陈旧备份（SwapSet 崩溃残留，从不启用）：一并清理。
	if _, err := os.Stat(e.backupPath); err == nil {
		if err := os.Remove(e.backupPath); err != nil {
			rep.Failed = append(rep.Failed, fmt.Sprintf("删除旧 Swap 备份 %s 失败（%v）；Swap 已关闭（如之前在用）、fstab 托管行与文件仍在盘，请人工处理", e.backupPath, err))
			return rep
		}
		rep.Removed = append(rep.Removed, e.backupPath)
	}
	// 3) 再断持久化：fstab 失败时 Swap 已关闭（如之前在用）、
	// 文件仍在盘，重启会重新启用 swap，重跑可重试。
	if err := e.removeManagedFstabLine(); err != nil {
		rep.Failed = append(rep.Failed, fmt.Sprintf("删除 /etc/fstab 托管行失败（%v）；Swap 已关闭（如之前在用）、文件仍在盘，重启会重新启用，请人工删除该行后重试卸载", err))
		return rep
	}
	rep.Removed = append(rep.Removed, fmt.Sprintf("%s 中的托管行（%s none swap sw 0 0）", e.fstabPath, e.filePath))
	// 4) 删文件。
	if st.fileOnDisk {
		if err := os.Remove(e.filePath); err != nil {
			rep.Failed = append(rep.Failed, fmt.Sprintf("删除 Swap 文件 %s 失败（%v）；Swap 已关闭、fstab 托管行已删，请人工删除该文件", e.filePath, err))
			return rep
		}
		rep.Removed = append(rep.Removed, e.filePath)
	}
	// 5) Swap 已删，归属标记随之失效：尽力清理，失败只记日志
	// （标记指向已不存在的文件，残留无害，不判失败）。
	if e.ownerSidecarPath != "" {
		if err := os.Remove(e.ownerSidecarPath); err == nil {
			rep.Removed = append(rep.Removed, e.ownerSidecarPath)
		}
	}
	return rep
}

// --- 命令分发 -----------------------------------------------------------

func handleSwapCommand(cmdType string, data interface{}) (interface{}, error) {
	return handleSwapCommandContext(context.Background(), cmdType, data)
}

// handleSwapCommandContext 与 handleTuneCommandContext 同口径：
// 已耗尽的命令预算直接拒绝，不替已放弃的调用方执行。
func handleSwapCommandContext(ctx context.Context, cmdType string, data interface{}) (interface{}, error) {
	return handleSwapCommandEnv(ctx, realSwapEnv(), cmdType, data)
}

func handleSwapCommandEnv(ctx context.Context, env swapEnv, cmdType string, data interface{}) (interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("命令执行预算已耗尽，拒绝执行: %w", err)
	}
	switch cmdType {
	case "SwapInfo":
		return env.info()
	case "SwapSet":
		var req struct {
			SizeGB int `json:"sizeGB"`
		}
		if data != nil {
			raw, err := json.Marshal(data)
			if err != nil {
				return nil, fmt.Errorf("序列化数据失败: %v", err)
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, fmt.Errorf("解析 Swap 参数失败: %v", err)
			}
		}
		return env.set(ctx, req.SizeGB)
	}
	return nil, fmt.Errorf("未知命令类型: %s", cmdType)
}
