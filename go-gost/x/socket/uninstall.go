package socket

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/go-gost/x/envcompat"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-gost/x/kernel"
)

// 面板删除服务器时下发 UninstallAgent，agent 在本机完成自卸载：
// 恢复调优前的系统参数 → 停内核并删除 agent 建的 nftables 表 →
// 停用并删除服务与安装目录。脚本安装形态走脱离会话的卸载脚本；
// 容器形态删不掉自己，改为清空数据目录并留标记后退出（见
// wipeDirForUninstall）。两种形态的清理范围都按布局指纹严格圈定，
// 绝不误删同机其他程序的文件。

// agentInstallName 是 install.sh 落盘的二进制名与安装目录名
// （/etc/ovo_agent/ovo_agent），是自卸载圈定范围的身份指纹。
const agentInstallName = "ovo_agent"

// legacyAgentInstallName 是改名前的二进制名与安装目录名
// （/etc/flux_agent/flux_agent）。存量节点在经 install.sh 更新迁
// 移到新名之前一直是这套布局，面板下发/宿主状态识别面必须双认：
// 新名优先、旧名回退，识别集本轮只加不删。
const legacyAgentInstallName = "flux_agent"

// isAgentInstallName 报告 name 是否任一世代的 agent 安装名。
func isAgentInstallName(name string) bool {
	return name == agentInstallName || name == "flmx_agent" || name == legacyAgentInstallName
}

// agentDataDirName 是容器镜像形态的数据目录名（Dockerfile 的
// WORKDIR /etc/ovo_agent，entrypoint cd 于此、config.json 在此）。
// 镜像布局下二进制在 /usr/local/bin、与数据目录分离，故容器形态
// 的圈定指纹认数据目录名，不再认二进制目录/二进制名。
const agentDataDirName = "ovo_agent"

// uninstallMarker 在容器形态下留在安装目录里：容器删不掉自己，被
// 重启策略拉起的 agent 凭它空转等待人工删除容器，不再连接面板。
const uninstallMarker = ".uninstalled"

var uninstallStarted atomic.Bool

// 测试接缝：单测替换这些钩子，绝不触碰真实安装。
var (
	uninstallRestoreTuning = restoreTuningForUninstall
	uninstallKernels       = func() error { return kernel.Default().Uninstall() }
	uninstallExit          = os.Exit
	uninstallBinaryPath    = os.Executable
	uninstallWorkingDir    = os.Getwd
	uninstallInContainer   = InContainer
	uninstallDetectManager = detectServiceManager
	uninstallLaunchScript  = launchAgentControlScript
	// 宿主调优文件清理与回执预检（R2F2-D01）：清理集与 install.sh
	// 的 uninstall_ovo_agent_host_cleanup 同文件集、同口径。
	uninstallHostTuningCleanup = cleanupHostTuningFiles
	uninstallTuningPreflight   = assessUninstallTuning
	uninstallLegacyFootprint   = legacyGostFootprintPresent
	// 托管 Swap 清理与回执预检（R18-D2-02）：清理与预告经
	// swapEnv 整替，单测不触真实 /swapfile 与 /etc/fstab。
	// swapoff 可能把数 GB 换出页压回内存，预算给 10 分钟（与面
	// 板 SwapSet 命令预算同口径），超时即上下文取消、swapoff
	// 进程随之终止，步骤按失败点名。
	uninstallManagedSwapCleanup = func() swapCleanupReport {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return realSwapEnv().cleanupManagedSwap(ctx)
	}
	uninstallSwapPreflight = func() []string {
		return realSwapEnv().assessManagedSwap().warnings()
	}
)

// agentDataDir 返回数据目录，即 config.json 所在目录：主程序以
// 相对路径加载 ./config.json，故进程工作目录就是数据目录（脚本
// 形态的服务 WorkingDirectory、容器形态 entrypoint 的 cd 目标都
// 指向它）。容器形态的卸载标记与清理范围以此为锚。
func agentDataDir() (string, error) {
	wd, err := uninstallWorkingDir()
	if err != nil {
		return "", err
	}
	return filepath.Clean(wd), nil
}

// AgentUninstalled 报告本 agent 是否已被面板卸载（容器形态的标记
// 文件存在）。主程序在加载配置前检查：配置已随卸载清除，凭标记空
// 转即可，不应以「配置缺失」崩溃重启。
//
// 标记正本落点在数据目录（wipeDirForUninstall 写入处）；二进制同
// 目录保留为兼容查（存量同目录布局曾把标记写在二进制旁）。
func AgentUninstalled() bool {
	if dir, err := agentDataDir(); err == nil {
		if _, err := os.Stat(filepath.Join(dir, uninstallMarker)); err == nil {
			return true
		}
	}
	exe, err := uninstallBinaryPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(filepath.Dir(exe), uninstallMarker))
	return err == nil
}

// --- C4-G2 uninstall protocol (agent side) ---
//
// The panel registers the node as pending_uninstall and converges
// ONLY on an agent-reported final state; silence is never success.
// The agent side of the contract:
//   1. ack first (the UninstallAgentResponse), execute after the
//      ack frame has actually been flushed — hard ordering via an
//      ack waiter signalled by routeCommand after sendResponse,
//      replacing the previous sleep(1s) bet (C2-F04);
//   2. persist the intent (state file next to the binary) BEFORE
//      any destructive step, judge every step, and report the
//      final state (succeeded, or failed + the failed step named)
//      on the unsolicited UninstallResult frame before the point
//      of no return (container exit / script-driven stop);
//   3. if reporting fails, the state file keeps reported=false and
//      the next successful connect re-sends it; a duplicate
//      dispatch against a stored final state only re-reports it,
//      never re-executes. Idempotency key: the panel-supplied
//      issuedAt (UnixMilli JSON number, canonical since
//      R2-ISSUEDAT) when present, else the first dispatch's
//      requestId. In container form the process does NOT exit
//      while the report is undelivered (R18-D2-03): the wipe
//      already deleted config.json, so a restarted container holds
//      no panel address or secret to reconnect with, and exiting
//      would strand the panel in pending_uninstall forever. The
//      executor waits for the in-process reporter — which still
//      holds the credentials in memory — to deliver the stored
//      final state, and only then crosses the point of no return.

// uninstallStepResult is one judged step of the uninstall.
type uninstallStepResult struct {
	Step  string `json:"step"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// issuedAtMillis is a UnixMilli timestamp on the C4-G2 wire.
//
// Canonical form (R2-ISSUEDAT): a JSON number, the same encoding the
// panel sends (`node_delete_uninstall.go` dispatches
// `{"issuedAt": now.UnixMilli()}`) and the same type the panel
// decodes the final frame with (`internal/ws/uninstall.go` reads
// `IssuedAt int64`). It always encodes as a JSON number; 0 means
// absent (omitted by `omitempty`, as before).
//
// Decoding is defensively tolerant: a JSON number is the norm; a
// numeric string or an RFC3339 string is also accepted (pre-fix
// agent state files and W4 fixtures used RFC3339 strings —
// normalizing them to millis preserves the idempotency key across
// the upgrade instead of silently dropping to the requestId
// fallback). Anything else is a hard error, never a silent
// fallback: the previous `_ = json.Unmarshal` into a string field
// swallowed the type error and left issuedAt permanently empty,
// which broke the final-frame round-trip end to end.
type issuedAtMillis int64

func (v *issuedAtMillis) UnmarshalJSON(b []byte) error {
	b = []byte(strings.TrimSpace(string(b)))
	if len(b) == 0 || string(b) == "null" {
		*v = 0
		return nil
	}
	// JSON number: the canonical panel form.
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		if i, err := n.Int64(); err == nil {
			*v = issuedAtMillis(i)
			return nil
		}
		return fmt.Errorf("issuedAt %s is not an integer UnixMilli value", string(b))
	}
	// Defensive: string form (numeric or RFC3339).
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("issuedAt must be a JSON number or string, got %s", string(b))
	}
	s = strings.TrimSpace(s)
	if s == "" {
		*v = 0
		return nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		*v = issuedAtMillis(i)
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		*v = issuedAtMillis(t.UnixMilli())
		return nil
	}
	return fmt.Errorf("issuedAt string %q is neither a UnixMilli number nor RFC3339", s)
}

func (v issuedAtMillis) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(v), 10)), nil
}

// parseIssuedAt extracts the panel-issued idempotency key from an
// UninstallAgent data payload. It reports (value, present, err):
// absent/null/empty means no key was issued (legacy dispatch — the
// caller falls back to the requestId); a present-but-malformed value
// is an error the caller must surface, never silently ignored.
func parseIssuedAt(data interface{}) (issuedAtMillis, bool, error) {
	if data == nil {
		return 0, false, nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return 0, false, fmt.Errorf("序列化卸载命令数据失败: %v", err)
	}
	var payload struct {
		IssuedAt *issuedAtMillis `json:"issuedAt"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return 0, false, fmt.Errorf("解析卸载命令 issuedAt 失败: %v", err)
	}
	if payload.IssuedAt == nil || *payload.IssuedAt == 0 {
		return 0, false, nil
	}
	return *payload.IssuedAt, true, nil
}

// uninstallState is the persisted uninstall record.
type uninstallState struct {
	Key        string                `json:"key"`
	IssuedAt   issuedAtMillis        `json:"issuedAt,omitempty"`
	RequestID  string                `json:"requestId,omitempty"`
	State      string                `json:"state"` // acked | executing | succeeded | failed | unconfirmed
	Steps      []uninstallStepResult `json:"steps,omitempty"`
	FailedStep string                `json:"failedStep,omitempty"`
	Reason     string                `json:"reason,omitempty"`
	AckFlushed bool                  `json:"ackFlushed"`
	Reported   bool                  `json:"reported"`
	// PanelAddr / PanelSecret carry the panel endpoint + node secret
	// across an external restart (R18-R2-D2-02): the wipe deletes
	// config.json, so a restarted container holds no credentials to
	// reconnect with — without these the stored final state could
	// never be re-reported. Same 0600 file that already holds the
	// uninstall record; empty for states stored before the fix (or
	// from a no-secret reporter), which simply idle as before.
	PanelAddr   string `json:"panelAddr,omitempty"`
	PanelSecret string `json:"panelSecret,omitempty"`
	UpdatedAt   string `json:"updatedAt"`
}

// uninstallOutcome is the judged result of one execution pass.
type uninstallOutcome struct {
	steps      []uninstallStepResult
	failedStep string
	// pendingExit marks the container form: the wipe has run, the
	// caller reports the final state first, then exits.
	pendingExit bool
	// A detached native script cannot report its eventual stop/remove result
	// through this process. Launching it proves handoff, never completion.
	handedOff bool
}

func (o *uninstallOutcome) finalState() string {
	if o.failed() {
		return "failed"
	}
	if o.handedOff {
		return "unconfirmed"
	}
	return "succeeded"
}

func (o *uninstallOutcome) addStep(name string, err error) {
	st := uninstallStepResult{Step: name, OK: err == nil}
	if err != nil {
		st.Error = err.Error()
		if o.failedStep == "" {
			o.failedStep = name
		}
	}
	o.steps = append(o.steps, st)
}

func (o *uninstallOutcome) failed() bool { return o.failedStep != "" }

// Timing seams for the protocol flow (tests shrink them).
var (
	uninstallAckWaitTimeout  = 20 * time.Second
	uninstallReportAttempts  = 3
	uninstallReportRetryWait = 2 * time.Second
	// uninstallReportFlushMaxWait 是容器形态终局上报未达时
	// waitUninstallReportFlushed 的总上限（F-04）：旧实现无界
	// 等待，面板强制删记录后补报永无可能成功、容器却永不退出。
	// 10 分钟与面板侧 nodePendingUninstallConfirmTimeout 对齐，
	// 超时后进程退出、面板侧由清扫置 unconfirmed、人工核对。
	uninstallReportFlushMaxWait = 10 * time.Minute
)

// uninstallStatePath locates the state file next to the agent
// binary (same anchor as the reconnect marker). Via the
// uninstallBinaryPath seam so tests redirect it into a temp tree.
var uninstallStatePath = func() (string, error) {
	exe, err := uninstallBinaryPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "agent-uninstall.state.json"), nil
}

func loadUninstallState() (*uninstallState, bool) {
	path, err := uninstallStatePath()
	if err != nil {
		return nil, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var st uninstallState
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, false
	}
	// Migration-on-read (R2-ISSUEDAT): pre-fix state files stored
	// the RFC3339 string as both issuedAt and key. The key is
	// derived from issuedAt whenever one was issued, so re-derive
	// it in canonical decimal-millis form; otherwise a duplicate
	// dispatch of the same issuance would miss the stored final
	// state and re-execute the uninstall. States without an
	// issuedAt keep their requestId key untouched.
	if st.IssuedAt != 0 {
		st.Key = strconv.FormatInt(int64(st.IssuedAt), 10)
	}
	return &st, true
}

func saveUninstallState(st *uninstallState) {
	path, err := uninstallStatePath()
	if err != nil {
		fmt.Printf("⚠️ 卸载状态文件路径不可得: %v\n", err)
		return
	}
	st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	if err := writeFileAtomic(path, b, 0o600); err != nil {
		fmt.Printf("⚠️ 卸载状态文件写入失败: %v\n", err)
	}
}

// handleUninstallAgent 登记卸载并回执（派发层随即发送回执），
// 真正的执行在协程里等 ack flush 信号后开始（见 executeUninstall）。
// 幂等键是面板签发的 issuedAt（无则用首发 requestId）：
// 已有终局且键相同＝重复下发，只重报终局、不再执行；
// 键不同是新一次卸载签发（面板重试须发新 issued_at，见
// FIXWAVE-PROTOCOL-G2.md），旧终局不得吞掉新签发。
//
// 回执 data 携带预检 warnings：节点上有调优足迹在位时，预告卸
// 载将回退调优并删除哪些宿主调优文件，面板据此向用户明示处置
// 范围（既有 uninstallWarnings 呈现面）；无足迹时回执保持纯成功
// 形态。实际卸载照常执行（回退＋宿主文件清理＋逐项日志）。
func (w *WebSocketReporter) handleUninstallAgent(data interface{}, requestID string) (interface{}, error) {
	// Canonical wire form is a JSON number (UnixMilli); a present
	// but malformed issuedAt is a hard error — the routeCommand
	// caller turns it into a Success=false response so the panel
	// sees the rejection instead of a false ack. Absent issuedAt
	// (legacy dispatch) still falls back to the requestId key.
	issuedAt, present, err := parseIssuedAt(data)
	if err != nil {
		return nil, err
	}
	key := requestID
	if present {
		key = strconv.FormatInt(int64(issuedAt), 10)
	}
	// 已有终局且幂等键相同：重复下发只重报（等本次 ack 后发终局
	// 帧），绝不二次执行。键不同是新签发：先把本进程的执行守卫
	// 复位（上一轮已完成、进程仍在时新签发不得被旧守卫挡掉），
	// 再按新卸载执行并覆盖落盘状态。
	if st, ok := loadUninstallState(); ok && (st.State == "succeeded" || st.State == "failed" || st.State == "unconfirmed") {
		if st.Key == key {
			ackCh := w.registerUninstallAck(requestID)
			go w.resendUninstallFinalAfterAck(ackCh, st, requestID)
			return map[string]interface{}{
				"uninstallKey": st.Key,
				"state":        st.State,
				"alreadyFinal": true,
			}, nil
		}
		uninstallStarted.Store(false)
	}
	if !uninstallStarted.CompareAndSwap(false, true) {
		// 本进程已在执行：仅回执，不重复登记。
		return map[string]interface{}{"state": "executing"}, nil
	}
	st := &uninstallState{
		Key:       key,
		IssuedAt:  issuedAt,
		RequestID: requestID,
		State:     "acked",
	}
	// R18-R2-D2-02: capture the panel credentials BEFORE any
	// destructive step — the wipe deletes config.json, so only the
	// state file (next to the binary, outside the wiped data dir)
	// can carry them across an external restart. Empty when the
	// reporter was built without an address (local no-secret
	// form); the restart path then just idles as before.
	st.PanelAddr = w.addr
	st.PanelSecret = w.secret
	// 终局意图先落盘再执行任何自删类动作（「能报必报」的地基：
	// 进程在执行中死掉，重连补报靠这份状态收敛为 failed）。
	saveUninstallState(st)
	ackCh := w.registerUninstallAck(requestID)
	respData := map[string]interface{}{
		"uninstallKey": key,
		"state":        "acked",
	}
	// 回执预告处置范围：调优回退/宿主文件（既有）＋托管 Swap
	// （R18-D2-02：把删除还是保留、保留的原因在执行前点名，
	// 面板随删除回执透传给用户，不得被纯成功吞掉）。
	var ackWarnings []string
	ackWarnings = append(ackWarnings, uninstallTuningPreflight().warnings()...)
	ackWarnings = append(ackWarnings, uninstallSwapPreflight()...)
	if len(ackWarnings) > 0 {
		respData["warnings"] = ackWarnings
	}
	go w.executeUninstall(ackCh, st)
	return respData, nil
}

// executeUninstall is the protocol executor: wait for the ack
// flush, run the judged steps, persist + report the final state,
// and only then cross the point of no return (container exit).
func (w *WebSocketReporter) executeUninstall(ackCh chan bool, st *uninstallState) {
	// 无论信号是否到达，本等待者退出等待即注销登记（包 K：
	// 登记表不能只靠 signal 单点删除，连接中途断时无人 signal
	// 就会永久滞留）。
	defer w.releaseUninstallAck(st.RequestID)
	flushed := false
	select {
	case flushed = <-ackCh:
	case <-time.After(uninstallAckWaitTimeout):
		// The ack could not be confirmed flushed (connection
		// trouble). Proceeding anyway is the documented fallback:
		// the panel keeps the node unconfirmed and converges on
		// this final report or a later re-send; stranding the
		// uninstall forever would be worse.
		fmt.Println("⚠️ 卸载回执 flush 未确认，仍按协议继续执行并上报终局")
	}
	st.AckFlushed = flushed
	st.State = "executing"
	saveUninstallState(st)

	outcome := runAgentUninstallSteps()
	st.Steps = outcome.steps
	st.FailedStep = outcome.failedStep
	st.State = outcome.finalState()
	if st.State == "unconfirmed" {
		st.Reason = "原生卸载脚本已启动，停服与删除结果无法由 agent 确认；请核对节点上的 agent-uninstall.log、服务和安装目录后再删除面板记录"
	}
	saveUninstallState(st)
	if w.reportUninstallFinal(st) {
		st.Reported = true
		saveUninstallState(st)
	} else if outcome.pendingExit {
		// R18-D2-03: the inline report did not land and this is
		// the container form — exiting now would strand the panel
		// in pending_uninstall (see the protocol comment above).
		// Wait for the report to land instead; the exit below is
		// the point of no return.
		w.waitUninstallReportFlushed(st)
	}
	if outcome.pendingExit {
		uninstallExit(0)
	}
}

// waitUninstallReportFlushed retries the stored final report until
// it lands — either this waiter's own send succeeds, or another
// path (the reporter's reconnect flush, a duplicate dispatch's
// re-send) marks the persisted state reported first. It only runs
// in container form, where the process still holds the panel
// credentials in memory; the reporter's reconnect loop keeps
// redialling underneath, so each round's send succeeds as soon as
// the connection is back. The wait is bounded by
// uninstallReportFlushMaxWait (F-04; default 10 minutes, aligned
// with the panel-side confirm timeout): past it the process exits
// and the panel converges via its sweep (unconfirmed, manual
// check) — an unbounded wait used to strand the container forever
// after the panel force-deleted the record, when no re-send could
// ever succeed again (the secret died with the record).
func (w *WebSocketReporter) waitUninstallReportFlushed(st *uninstallState) {
	fmt.Println("⚠️ 卸载终局上报未达，容器形态下暂缓退出、随连接恢复继续补报（面板在终局到达前保持 pending_uninstall）")
	deadline := time.Now().Add(uninstallReportFlushMaxWait)
	for {
		if cur, ok := loadUninstallState(); ok && cur.Reported {
			return
		}
		if w.reportUninstallFinal(st) {
			st.Reported = true
			saveUninstallState(st)
			fmt.Println("✅ 卸载终局已补报，退出容器")
			return
		}
		if time.Now().After(deadline) {
			fmt.Println("⚠️ 卸载终局上报超时未达，容器按上限退出（面板侧由清扫置未确认、人工核对）")
			return
		}
		remaining := time.Until(deadline)
		if remaining > uninstallReportRetryWait {
			remaining = uninstallReportRetryWait
		}
		if remaining > 0 {
			time.Sleep(remaining)
		}
	}
}

// resendUninstallFinalAfterAck re-reports a stored final state
// after a duplicate dispatch's ack has been flushed. requestID is
// this dispatch's id (F-08): the waiter was registered under it,
// so it — not the stored state's first RequestID — must be the
// key released here. (executeUninstall's defer releases
// st.RequestID only because there the registered id and the stored
// id are the same.)
func (w *WebSocketReporter) resendUninstallFinalAfterAck(ackCh chan bool, st *uninstallState, requestID string) {
	defer w.releaseUninstallAck(requestID)
	select {
	case <-ackCh:
	case <-time.After(uninstallAckWaitTimeout):
	}
	if w.reportUninstallFinal(st) && !st.Reported {
		st.Reported = true
		saveUninstallState(st)
	}
}

// uninstallFinalMessage renders the final frame's top-level
// message: the panel records it verbatim as the failure reason,
// so it is the only channel that can name why an uninstall
// failed. A stored Reason wins verbatim; a failed state without
// one (the executeUninstall path records only FailedStep and the
// per-step errors) gets the reason composed here from the failed
// step's name plus its recorded error text — composing at this
// single choke point also covers re-sends of states stored by
// older builds, which carry no Reason either.
func uninstallFinalMessage(st *uninstallState) string {
	if st.Reason != "" {
		return st.Reason
	}
	if st.State != "failed" {
		return ""
	}
	for _, s := range st.Steps {
		if s.Step == st.FailedStep && s.Error != "" {
			return "step " + s.Step + " failed: " + s.Error
		}
	}
	if st.FailedStep != "" {
		return "step " + st.FailedStep + " failed"
	}
	return ""
}

// buildUninstallFinalResponse renders the unsolicited
// UninstallResult frame for a stored state. Pure constructor (no
// I/O) so tests can assert the exact wire bytes: data.issuedAt
// must be a JSON number (R2-ISSUEDAT — the panel decodes it as
// int64, and an empty string made the whole frame malformed).
// Wire contract (C4-G2): success and the failure reason ride the
// CommandResponse top level (success/message); data carries only
// the idempotency key and detail (issuedAt/state/failedStep/
// steps). The panel decodes exactly this shape — the byte-level
// golden is pinned on both sides (uninstall_final_contract_test.go
// here and in go-backend/internal/ws).
func buildUninstallFinalResponse(st *uninstallState) CommandResponse {
	return CommandResponse{
		Type:    "UninstallResult",
		Success: st.State == "succeeded",
		Message: uninstallFinalMessage(st),
		Data: map[string]interface{}{
			"uninstallKey": st.Key,
			"issuedAt":     st.IssuedAt,
			"requestId":    st.RequestID,
			"state":        st.State,
			"failedStep":   st.FailedStep,
			"steps":        st.Steps,
		},
	}
}

// reportUninstallFinal sends the unsolicited UninstallResult frame
// (same precedent as UpgradeProgress: a typed frame with no
// requestId of its own; the idempotency key travels in data).
// Returns true when a frame was written to the socket.
func (w *WebSocketReporter) reportUninstallFinal(st *uninstallState) bool {
	resp := buildUninstallFinalResponse(st)
	for i := 0; i < uninstallReportAttempts; i++ {
		if w.sendResponse(resp) {
			return true
		}
		if i+1 < uninstallReportAttempts {
			time.Sleep(uninstallReportRetryWait)
		}
	}
	return false
}

// flushPendingUninstallResult runs on every successful connect: a
// stored final state that never got reported is re-sent; a stored
// non-final state from a previous process means that process died
// mid-uninstall, so the honest final state is failed/interrupted.
func (w *WebSocketReporter) flushPendingUninstallResult() {
	if uninstallStarted.Load() {
		return // this process is executing it; its own flow reports
	}
	st, ok := loadUninstallState()
	if !ok {
		return
	}
	switch st.State {
	case "succeeded", "failed", "unconfirmed":
		if st.Reported {
			return
		}
	case "acked", "executing":
		st.State = "failed"
		st.FailedStep = "interrupted"
		st.Reason = "agent restarted before the uninstall completed"
		saveUninstallState(st)
	default:
		return
	}
	if w.reportUninstallFinal(st) {
		st.Reported = true
		saveUninstallState(st)
	}
}

// FlushPendingUninstallAfterRestart makes one bounded attempt to
// deliver a stored-but-unreported uninstall final state after the
// process was restarted by an external cause (R18-R2-D2-02:
// host reboot, `docker restart`, OOM kill during the D2-03 wait).
// The restarted process holds no config.json (wiped) and no live
// connection; the panel address + secret persisted in the state
// file are the only credentials it has. It dials once with those
// credentials and lets the normal reconnect flush deliver the
// stored state (final, or interrupted → failed/interrupted).
//
// It returns true when the stored state is now reported. It never
// loops: at most one dial + one flush, capped by timeout, and it
// never blocks the caller past timeout — a timed-out attempt may
// still complete in the background, but it never retries. A state
// stored before the fix (no credentials), an already-reported
// state, or an unknown state returns false immediately without
// dialing.
func FlushPendingUninstallAfterRestart(timeout time.Duration) bool {
	st, ok := loadUninstallState()
	if !ok || st.Reported || st.PanelAddr == "" || st.PanelSecret == "" {
		return false
	}
	switch st.State {
	case "succeeded", "failed", "unconfirmed", "acked", "executing":
	default:
		return false
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	done := make(chan bool, 1)
	go func() {
		w := NewWebSocketReporter("", st.PanelSecret)
		w.addr = st.PanelAddr
		w.secret = st.PanelSecret
		if err := w.connect(); err != nil {
			fmt.Printf("⚠️ 重启后卸载终局补报连接面板失败: %v\n", err)
			done <- false
			return
		}
		defer w.Stop()
		// connect() already spawned the reconnect flush; wait for
		// it to mark the stored state reported.
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if cur, ok := loadUninstallState(); ok && cur.Reported {
				done <- true
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		done <- false
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(timeout):
		return false
	}
}

// runAgentUninstall is the legacy synchronous entry (tests and any
// non-protocol caller): run all steps and take the container exit
// inline. The protocol flow uses runAgentUninstallSteps via
// executeUninstall so the final report precedes the exit.
func runAgentUninstall() {
	outcome := runAgentUninstallSteps()
	if outcome.pendingExit {
		uninstallExit(0)
	}
}

// validateUninstallIdentity 是卸载的零破坏门禁（D-1）：在任何
// 破坏性清理之前锚定安装身份。脚本形态认二进制名＋目录布局
// （与 buildAgentUninstallScript 同口径）；容器形态的二进制在
// 共享目录里，认数据目录名（与 wipeDirForUninstall 同口径）。
// 未识别的安装（scratch/手动形态）直接拒绝，调用方不得再执行
// 任何清理步骤。
func validateUninstallIdentity() (string, error) {
	binaryPath, err := uninstallBinaryPath()
	if err != nil {
		return "", fmt.Errorf("无法定位 agent 二进制: %v", err)
	}
	if uninstallInContainer() {
		dir, err := agentDataDir()
		if err != nil {
			return "", fmt.Errorf("无法定位数据目录: %v", err)
		}
		if base := filepath.Base(dir); base != agentDataDirName && !isAgentInstallName(base) {
			return "", fmt.Errorf("无法识别的 agent 安装：%s", dir)
		}
		return binaryPath, nil
	}
	name := filepath.Base(binaryPath)
	if !isAgentInstallName(name) {
		return "", fmt.Errorf("无法识别的 agent 安装：%s", binaryPath)
	}
	dir := filepath.Dir(binaryPath)
	if !filepath.IsAbs(dir) || filepath.Base(dir) != name {
		return "", fmt.Errorf("拒绝删除无法识别的目录：%s", dir)
	}
	return binaryPath, nil
}

func runAgentUninstallSteps() (outcome uninstallOutcome) {
	fmt.Println("🗑️ 面板已删除此服务器，开始卸载 agent...")
	// D-1：先校验安装名，再做任何破坏性清理。未识别的安装在
	// 这里直接拒绝、零破坏返回；旧顺序先跑调优回退/Swap 清理/
	// 内核清理、最后才在定位二进制时校验，曾删掉宿主 /swapfile
	// 与 fstab 行、清零 RPS 后才报“无法识别的 agent 安装”。
	binaryPath, err := validateUninstallIdentity()
	outcome.addStep("validate-install", err)
	if err != nil {
		fmt.Printf("❌ 卸载失败: %v\n", err)
		return outcome
	}
	restoreErr := uninstallRestoreTuning()
	outcome.addStep("restore-tuning", restoreErr)
	if restoreErr != nil {
		fmt.Printf("⚠️ 恢复调优前的系统参数失败: %v\n", restoreErr)
	}
	// 宿主调优文件删除集（R2F2-D01）：恢复成功时这批文件已由恢复
	// 路径处理，本步为空转核对；恢复失败/早退时由本步兜底删除，
	// 防止 sysctl conf 开机重放调优值、qdisc unit 在安装目录删除
	// 后悬空。逐项结果打进日志，不静默。
	cleanup := uninstallHostTuningCleanup()
	for _, path := range cleanup.Removed {
		fmt.Printf("🧹 删除调优宿主文件: %s\n", path)
	}
	for _, item := range cleanup.Skipped {
		fmt.Printf("⚠️ 跳过删除调优宿主文件: %s\n", item)
	}
	for _, item := range cleanup.Failed {
		fmt.Printf("⚠️ 删除调优宿主文件失败: %s\n", item)
	}
	if restoreErr != nil && len(cleanup.Failed) > 0 {
		fmt.Printf("⚠️ 调优恢复失败且以下宿主调优文件未能删除，卸载后仍有残留：%s\n", strings.Join(cleanup.Failed, "、"))
	}
	// Skipped 是归属守卫的有意跳过、不是失败；只有 Failed 计入
	// 步骤判定（C4-G2：逐项判定、失败点名）。
	if len(cleanup.Failed) > 0 {
		outcome.addStep("cleanup-host-tuning-files", fmt.Errorf("以下宿主调优文件未能删除：%s", strings.Join(cleanup.Failed, "、")))
	} else {
		outcome.addStep("cleanup-host-tuning-files", nil)
	}
	// 托管 Swap 清理（R18-D2-02）：只认 fstab 规范行的面板托管
	// /swapfile，删前先过 swapoff 安全校验；不安全或归属不明
	// 时保留并披露（Skipped，步骤判成功），只有真正删不掉才
	// 判失败。容器形态不走这里：容器 agent 管不了宿主机 Swap，
	// 其 /swapfile 路径也不在宿主机命名空间内。
	if !uninstallInContainer() {
		swapRep := uninstallManagedSwapCleanup()
		for _, item := range swapRep.Removed {
			fmt.Printf("🧹 删除托管 Swap: %s\n", item)
		}
		for _, item := range swapRep.Skipped {
			fmt.Printf("⚠️ 跳过删除托管 Swap: %s\n", item)
		}
		for _, item := range swapRep.Failed {
			fmt.Printf("⚠️ 删除托管 Swap 失败: %s\n", item)
		}
		if len(swapRep.Failed) > 0 {
			outcome.addStep("cleanup-managed-swap", fmt.Errorf("以下托管 Swap 未能删除：%s", strings.Join(swapRep.Failed, "、")))
		} else {
			outcome.addStep("cleanup-managed-swap", nil)
		}
	}
	kernelsErr := uninstallKernels()
	outcome.addStep("uninstall-kernels", kernelsErr)
	if kernelsErr != nil {
		fmt.Printf("⚠️ 清理内核和 nftables 规则失败: %v\n", kernelsErr)
	}
	// binaryPath 已由开头的 validate-install 校验并锚定（安装名
	// ＋目录布局），此处不再重复定位；该步在终局步骤里保留为
	// 已通过的定位记录。
	outcome.addStep("locate-binary", nil)
	if uninstallInContainer() {
		wipeErr := wipeContainerDataDir(binaryPath)
		outcome.addStep("wipe-data-dir", wipeErr)
		if wipeErr != nil {
			fmt.Printf("⚠️ 清理数据目录失败: %v\n", wipeErr)
		}
		fmt.Println("✅ 已卸载。容器无法删除自己，请在宿主机上执行 docker rm -f 删除这个容器")
		// 出口延后给调用方：协议流须先上报终局再退出（见
		// executeUninstall）；失败（含 wipe 失败）不改变退出语
		// 义——容器形态 agent 已无可留守，终局由上报帧承载。
		outcome.pendingExit = true
		return outcome
	}
	// 自定义内核目录（脚本形态）：OVO_KERNEL_DIR 把内核状态根
	// 指到安装目录之外时，删安装目录覆盖不到它——在内核已停
	// （uninstallKernels 已执行）后按守卫单独清理，与 install.sh
	// 的 resolve_custom_kernel_dir 同口径。容器形态不走这里：
	// 其 OVO_KERNEL_DIR 钉在数据目录内，已随数据目录清空。
	outcome.addStep("remove-custom-kernel-dir", removeCustomKernelDirForUninstall(binaryPath))
	manager, err := uninstallDetectManager()
	outcome.addStep("detect-service-manager", err)
	if err != nil {
		fmt.Printf("❌ 卸载失败: %v\n", err)
		return outcome
	}
	script, err := buildAgentUninstallScript(manager, binaryPath)
	outcome.addStep("build-uninstall-script", err)
	if err != nil {
		fmt.Printf("❌ 卸载失败: %v\n", err)
		return outcome
	}
	launchErr := uninstallLaunchScript(manager, script)
	outcome.addStep("launch-uninstall-script", launchErr)
	if launchErr != nil {
		fmt.Printf("❌ 启动卸载脚本失败: %v\n", launchErr)
		return outcome
	}
	fmt.Println("✅ 卸载脚本已启动，agent 即将停止")
	outcome.handedOff = true
	return outcome
}

// restoreTuningForUninstall 把系统调优整套回退到默认：拿调优操
// 作锁走新模型的 rollback（四面足迹＋第一代残留＋gai.conf 还原＋
// MSS 规则删除＋内存值复位）。回退是尽力而为：单项失败汇成
// warnings 留在 agent 日志，卸载流程不因此中断；漏删的宿主文件
// 由随后的 cleanupHostTuningFiles 兜底。
func restoreTuningForUninstall() error {
	tuningOperation.Lock()
	defer tuningOperation.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if warnings := rollbackTuningForUninstall(ctx); len(warnings) > 0 {
		fmt.Printf("⚠️ 卸载时调优回退有告警，继续卸载：%s\n", strings.Join(warnings, "；"))
	}
	return nil
}

// hostTuningCleanupReport 是宿主调优文件清理的逐项结果：Removed
// 已删除、Skipped 因归属守卫跳过（条目内含路径与原因）、Failed
// 删除失败（条目内含路径与错误）。
type hostTuningCleanupReport struct {
	Removed []string
	Skipped []string
	Failed  []string
}

// hostTuningFileSet 是 agent 写到宿主机（安装/数据目录之外）的调
// 优文件全集（第二代模型足迹＋第一代残留兼容清理）：
//   - tuneKernelConfPath / tuneLimitsConfPath / tuneBBRConfPath：
//     第二代三件 conf，开机重放；
//   - tuneGaiBackupPath：IPv4 优先面的 gai.conf 备份（gai.conf 本
//     体是系统文件，只还原不删除）；
//   - tuneRPSUnitPath / tuneRPSScriptPath：网卡多队列持久化 unit
//     与其脚本，安装目录删除后 unit 悬空指向脚本，必须一并删；
//   - tuneKernelSnapshotPath：调优前全量快照（TL-02：各面 sysctl
//     写集＋网卡环形缓冲原值），恢复步消费；漏删会把已卸载节点
//     的快照留成孤儿文件；
//   - oldTuneConfPath / oldTuneBBRModulePath / oldTuneShapeUnitPath：
//     第一代残留（sysctl conf、tcp_bbr 开机加载、qdisc 整形 unit）；
//   - legacyTuneConfPath：改名前同作用的 sysctl conf。
//
// 除 legacy 件外按名即 OVO 自有、无条件删；legacy 件与旧谱系
// agent 同名共用，按归属口径条件删（见 cleanupHostTuningFiles）。
// MSS 钳制规则不是文件，由 cleanupHostTuningFiles 单独删除。
func hostTuningFileSet() []string {
	set := []string{
		tuneKernelConfPath,
		tuneLimitsConfPath,
		tuneBBRConfPath,
		tuneGaiBackupPath,
		tuneRPSUnitPath,
		tuneRPSScriptPath,
		tuneKernelSnapshotPath,
		oldTuneConfPath,
		oldTuneBBRModulePath,
		oldTuneShapeUnitPath,
	}
	if legacyTuneConfPath != tuneKernelConfPath {
		set = append(set, legacyTuneConfPath)
	}
	return set
}

// cleanupHostTuningFiles 删除宿主调优文件集：unit（RPS 与第一代
// qdisc 两件）先 disable --now 再删文件、最后一并 daemon-reload
// （否则悬空启用项在下次开机仍会执行已删脚本）；MSS 钳制规则随
// 之删除；gai.conf 若恢复步未消费备份且调优行仍在，先按备份还原
// 再删备份（避免卸载后 IPv4 优先残留且原文件丢失）；legacy conf
// 在检测到旧式 gost 足迹时跳过并点名披露（可能由同机另一安装持
// 有，C4-F02 归属口径），无足迹时按本产品旧装遗留删除。逐项尽力
// 而为：单项失败只记入 Failed，不中断其余项。
func cleanupHostTuningFiles() hostTuningCleanupReport {
	var rep hostTuningCleanupReport
	remove := func(path string) {
		if err := os.Remove(path); err != nil {
			if os.IsNotExist(err) {
				return
			}
			rep.Failed = append(rep.Failed, fmt.Sprintf("%s（%v）", path, err))
			return
		}
		rep.Removed = append(rep.Removed, path)
	}
	exists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}

	systemd := !uninstallInContainer() && commandExists("systemctl")
	unitRemoved := false
	// D41-01 同口径：卸载路删定时重启单元前先认安装、再做内容
	// 归属认领——
	//   - 二进制名无法识别时不删任何重启单元：旧固定名退回口
	//     会无归属删掉另一安装的在用计划（D41-01 已在 disable
	//     路关掉同一口子，卸载路是相邻缺口）；
	//   - 手工副本（非服务管理安装）没有自己的单元：按二进制
	//     名派生出的单元名与在用安装同名，删的是别人的计划；
	//   - 服务管理安装删派生名单元前校验服务文件内容归属
	//     （checkRestartDerivedUnitsOwnedBy），内容被另一安装
	//     占用时不删。
	// 旧固定名单元对只走内容认领（legacyRestartPairOwnedBy）——
	// 它的归属由服务内容单独证明；但认安装这一步过不去时（无
	// 法识别/手工副本）旧对也不删，因为内容无法区分同名另一安
	// 装的旧计划。拒绝删除时，若盘面上有重启单元/ marker 残留，
	// 记入 Skipped 并点名原因；盘面干净时不记（卸载报告在干净
	// 盘面须为空）。
	var restartUnits []struct{ path, name string }
	restartMarker := ""
	legacyMarker := false
	restartRefused := ""
	var restartCandidates []string
	binaryPath, resolveErr := resolveAgentBinaryPath()
	switch {
	case resolveErr != nil:
		restartRefused = fmt.Sprintf("无法识别当前 agent 安装（%v），归属不明", resolveErr)
		restartCandidates = []string{
			filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName),
			filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName),
			filepath.Join(restartScheduleUnitDir, legacyRestartReloadMarkerName),
		}
	case !agentInstallServiceManaged(binaryPath):
		restartRefused = "当前为手动运行的安装（无服务管理），派生名单元属于在用安装"
		units := restartScheduleUnitsFor(binaryPath)
		restartCandidates = []string{
			filepath.Join(restartScheduleUnitDir, units.timer),
			filepath.Join(restartScheduleUnitDir, units.service),
			filepath.Join(restartScheduleUnitDir, units.marker),
			filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName),
			filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName),
			filepath.Join(restartScheduleUnitDir, legacyRestartReloadMarkerName),
		}
	default:
		units := restartScheduleUnitsFor(binaryPath)
		if err := checkRestartDerivedUnitsOwnedBy(units); err != nil {
			restartRefused = err.Error()
			restartCandidates = []string{
				filepath.Join(restartScheduleUnitDir, units.timer),
				filepath.Join(restartScheduleUnitDir, units.service),
				filepath.Join(restartScheduleUnitDir, units.marker),
			}
		} else {
			restartUnits = append(restartUnits,
				struct{ path, name string }{filepath.Join(restartScheduleUnitDir, units.timer), units.timer},
				struct{ path, name string }{filepath.Join(restartScheduleUnitDir, units.service), units.service},
			)
			restartMarker = units.marker
		}
		if legacyRestartPairOwnedBy(units.agentService) {
			restartUnits = append(restartUnits,
				struct{ path, name string }{filepath.Join(restartScheduleUnitDir, legacyRestartTimerUnitName), legacyRestartTimerUnitName},
				struct{ path, name string }{filepath.Join(restartScheduleUnitDir, legacyRestartServiceUnitName), legacyRestartServiceUnitName},
			)
			legacyMarker = true
		}
	}
	for _, p := range restartCandidates {
		if exists(p) {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("%s（定时重启单元归属未确认：%s，不删）", p, restartRefused))
		}
	}
	for _, u := range append([]struct{ path, name string }{
		{tuneRPSUnitPath, tuneRPSUnitName},
		{oldTuneShapeUnitPath, oldTuneShapeUnitName},
		// 定时重启 timer 对：不随卸载残留（否则已卸载的节点仍会
		// 每日尝试重启一个不存在的服务）。
	}, restartUnits...) {
		if !exists(u.path) {
			continue
		}
		if systemd {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			_, _ = tuneCommand(ctx, "systemctl", "disable", "--now", u.name)
			cancel()
		}
		before := len(rep.Removed)
		remove(u.path)
		if len(rep.Removed) > before {
			unitRemoved = true
		}
	}
	if systemd && unitRemoved {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = tuneCommand(ctx, "systemctl", "daemon-reload")
		cancel()
	}
	// MSS 钳制规则（恢复步通常已删，此为兜底）。
	{
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		tuneMSSClampRemove(ctx)
		cancel()
	}
	// gai.conf 兜底还原：备份还在且调优行仍在位时按备份还原。
	// R18-D2-06: 备份只在还原成功（或调优行已不存在）时删除；
	// 还原失败时保留备份并在 Failed 中记录备份路径与人工还原
	// 方法，否则原文件与备份会同时丢失。
	gaiBackupKept := false
	if exists(tuneGaiBackupPath) && exists(tuneGaiConfPath) {
		if b, err := os.ReadFile(tuneGaiConfPath); err == nil && gaiPrecedenceActive(string(b)) {
			bak, rerr := os.ReadFile(tuneGaiBackupPath)
			if rerr != nil {
				gaiBackupKept = true
				rep.Failed = append(rep.Failed, fmt.Sprintf("%s（备份读取失败：%v；备份已保留 %s，可人工以备份内容覆盖 gai.conf 还原）", tuneGaiConfPath, rerr, tuneGaiBackupPath))
			} else if werr := writeFileAtomic(tuneGaiConfPath, bak, 0o644); werr != nil {
				gaiBackupKept = true
				rep.Failed = append(rep.Failed, fmt.Sprintf("%s（按备份还原失败：%v；备份已保留 %s，可人工以备份内容覆盖 gai.conf 还原）", tuneGaiConfPath, werr, tuneGaiBackupPath))
			}
		} else if err != nil {
			gaiBackupKept = true
			rep.Failed = append(rep.Failed, fmt.Sprintf("%s（读取失败无法确认调优行是否仍在：%v；备份已保留 %s）", tuneGaiConfPath, err, tuneGaiBackupPath))
		}
	}
	remove(tuneKernelConfPath)
	remove(tuneLimitsConfPath)
	remove(tuneBBRConfPath)
	if !gaiBackupKept {
		remove(tuneGaiBackupPath)
	}
	remove(tuneRPSScriptPath)
	// D39-01/D41-01：删本安装的 reload marker——只有派生名单元
	// 在删时才删；旧固定名 marker 只在旧单元对被认领删除时删，
	// 否则是另一安装的重试状态、留着。
	if restartMarker != "" {
		remove(filepath.Join(restartScheduleUnitDir, restartMarker))
	}
	if legacyMarker {
		remove(filepath.Join(restartScheduleUnitDir, legacyRestartReloadMarkerName))
	}
	remove(tuneKernelSnapshotPath)
	remove(oldTuneConfPath)
	remove(oldTuneBBRModulePath)
	if legacyTuneConfPath != tuneKernelConfPath && exists(legacyTuneConfPath) {
		if uninstallLegacyFootprint() {
			rep.Skipped = append(rep.Skipped, fmt.Sprintf("%s（检测到旧式 gost agent 足迹，可能由其持有；如确认属本产品旧装可人工删除）", legacyTuneConfPath))
		} else {
			remove(legacyTuneConfPath)
		}
	}
	return rep
}

// legacyGostServiceFilePaths 与 legacyGostDirPath 是旧式 gost 足
// 迹的落点（与 install.sh 的 LEGACY_GOST_SERVICE_FILE_* /
// LEGACY_GOST_CONFIG_DIR 对应），变量形态供单测指向临时树。
var (
	legacyGostServiceFilePaths = []string{
		"/etc/systemd/system/gost.service",
		"/lib/systemd/system/gost.service",
		"/usr/lib/systemd/system/gost.service",
	}
	legacyGostDirPath = "/etc/gost"
)

// legacyGostFootprintPresent 是 install.sh
// legacy_gost_footprint_present 的 agent 侧同口径实现：任一候选
// gost.service 命中指纹（WorkingDirectory 指向旧配置目录，且
// ExecStart 为旧目录二进制，或 /usr/local/bin 形态且旧配置两件
// 齐备），或旧配置目录里有 gost 二进制/连接配置，即认足迹在。
func legacyGostFootprintPresent() bool {
	fileExists := func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}
	for _, path := range legacyGostServiceFilePaths {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		s := string(b)
		if !strings.Contains(s, "WorkingDirectory="+legacyGostDirPath) {
			continue
		}
		if strings.Contains(s, "ExecStart="+filepath.Join(legacyGostDirPath, "gost")) {
			return true
		}
		if strings.Contains(s, "ExecStart=/usr/local/bin/gost") &&
			fileExists(filepath.Join(legacyGostDirPath, "config.json")) &&
			fileExists(filepath.Join(legacyGostDirPath, "gost.json")) {
			return true
		}
	}
	return fileExists(filepath.Join(legacyGostDirPath, "gost")) ||
		fileExists(filepath.Join(legacyGostDirPath, "config.json"))
}

// uninstallTuningAssessment 是回执预检结果：HostFiles 为当前在
// 位的宿主调优文件（卸载时将随清理集删除），IPv4Tuned 为
// gai.conf 的 IPv4 优先行是否在位（卸载时还原）。
type uninstallTuningAssessment struct {
	HostFiles []string
	IPv4Tuned bool
}

// assessUninstallTuning 只读盘面、不动任何状态：枚举在位的调优
// 足迹，供回执预告卸载将回退调优并删除哪些宿主文件。第二代模型
// 的回退是逐项尽力而为、没有必然失败的确定性谓词，故此处只预告
// 处置范围，实际失败由卸载日志逐项点名。
func assessUninstallTuning() uninstallTuningAssessment {
	var a uninstallTuningAssessment
	for _, path := range hostTuningFileSet() {
		if _, err := os.Stat(path); err == nil {
			a.HostFiles = append(a.HostFiles, path)
		}
	}
	if b, err := os.ReadFile(tuneGaiConfPath); err == nil && gaiPrecedenceActive(string(b)) {
		a.IPv4Tuned = true
	}
	return a
}

// warnings 把预检结论渲染成回执 warnings：没有任何调优足迹时
// 为空（回执保持既有纯成功形态）。
func (a uninstallTuningAssessment) warnings() []string {
	if len(a.HostFiles) == 0 && !a.IPv4Tuned {
		return nil
	}
	msg := "卸载将回退系统调优并恢复默认参数"
	if len(a.HostFiles) > 0 {
		msg += "；同时删除宿主调优文件：" + strings.Join(a.HostFiles, "、")
	}
	return []string{msg}
}

// buildAgentUninstallScript 构建自卸载脚本：停服务 → 取消自启并删
// 服务文件 → 删安装目录，每步以 ; 连接、单步失败不阻断后续清理。
// 脚本经 launchAgentControlScript 脱离 agent 自身进程组/单元启动，
// 停服务不会连脚本一起杀掉。
//
// 圈定校验（防误删）：二进制名必须是任一世代的安装名（现行
// ovo_agent 或存量 flux_agent），且安装目录必须是与二进制同目
// 录、目录名与二进制名相同的绝对路径（如 /etc/ovo_agent、存量
// /etc/flux_agent）。/usr/local/bin 这类共享目录一律拒绝。服务命
// 令按该布局自己的服务名生成，存量未迁节点删的仍是它自己的服务。
func buildAgentUninstallScript(manager serviceManager, binaryPath string) (string, error) {
	name := filepath.Base(binaryPath)
	if !isAgentInstallName(name) {
		return "", fmt.Errorf("无法识别的 agent 安装：%s", binaryPath)
	}
	dir := filepath.Dir(binaryPath)
	if !filepath.IsAbs(dir) || filepath.Base(dir) != name {
		return "", fmt.Errorf("拒绝删除无法识别的目录：%s", dir)
	}
	stop, _, _, err := serviceManagerCommandsFor(manager, name)
	if err != nil {
		return "", err
	}
	q := tuneShellQuote
	logPath := filepath.Join(dir, "agent-uninstall.log")
	var b strings.Builder
	fmt.Fprintf(&b, "set -e; exec >>%s 2>&1; echo \"=== agent uninstall $(date) ===\"; sleep 1; %s; ", q(logPath), stop)
	switch manager {
	case serviceManagerSystemd:
		unit := filepath.Join("/etc/systemd/system", name+".service")
		fmt.Fprintf(&b, "systemctl disable %s; rm -f %s; systemctl daemon-reload; ", name, q(unit))
	case serviceManagerOpenRC:
		initScript := filepath.Join("/etc/init.d", name)
		fmt.Fprintf(&b, "rc-update del %s default; rm -f %s; ", name, q(initScript))
	default:
		return "", fmt.Errorf("不支持的服务管理器: %q", string(manager))
	}
	// OpenRC 日志面（R2-P2-04）：logrotate 配置与 /var/log 下的
	// 日志本体及轮转件按安装名派生，与 install.sh 的
	// remove_ovo_agent_log_files 同集。日志本体只有 OpenRC 形
	// 态才产生、logrotate 配置也只由脚本的 OpenRC 支落盘，但生
	// 成脚本不分形态统一带上：systemd 形态下这些文件不存在，
	// rm -f 空转无害，按在位文件收口才不漏。
	fmt.Fprintf(&b, "rm -f %s; ", q(filepath.Join("/etc/logrotate.d", name)))
	for _, suffix := range []string{"", ".1", ".2", ".3", ".gz", ".1.gz", ".2.gz", ".3.gz"} {
		fmt.Fprintf(&b, "rm -f %s %s; ", q("/var/log/"+name+".log"+suffix), q("/var/log/"+name+".err.log"+suffix))
	}
	fmt.Fprintf(&b, "rm -rf %s; echo 'agent uninstall done'", q(dir))
	return b.String(), nil
}

// guardedCustomKernelDir 判定 OVO_KERNEL_DIR 指向的自定义内核
// 目录是否应随卸载单独删除，口径与 install.sh 的
// resolve_custom_kernel_dir 对齐：绝对路径、至少两级、不在系统
// 目录名单内、不是安装目录或其默认内核子目录（那两处随安装目
// 录一并删除）、不是安装目录的上级目录；目录非空时还须见内核
// 状态痕迹（state.json 或子目录）。返回 (待删目录, "") 或
// ("", 跳过原因)；环境变量未设、目录已被安装目录覆盖或目录不
// 存在时返回 ("", "")。配置值形态不可确认时不删、点名披露请人
// 工确认——宁可留痕不误删。
func guardedCustomKernelDir(binaryPath string) (string, string) {
	raw := strings.TrimSpace(envcompat.Getenv("OVO_KERNEL_DIR"))
	if raw == "" {
		return "", ""
	}
	dir := filepath.Clean(raw)
	installDir := filepath.Dir(binaryPath)
	if dir == installDir || dir == filepath.Join(installDir, "kernels") {
		return "", ""
	}
	if !filepath.IsAbs(dir) || strings.Count(dir, string(filepath.Separator)) < 2 {
		return "", fmt.Sprintf("OVO_KERNEL_DIR 配置值（%s）不是两级以上的绝对路径，卸载不自动清理该目录，请人工确认", raw)
	}
	switch dir {
	case "/etc", "/usr", "/var", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/dev", "/proc", "/sys", "/run", "/home", "/root", "/opt", "/srv", "/mnt", "/media", "/tmp":
		return "", fmt.Sprintf("OVO_KERNEL_DIR 指向系统目录（%s），卸载不自动清理，请人工确认", dir)
	}
	if strings.HasPrefix(installDir, dir+string(filepath.Separator)) {
		return "", fmt.Sprintf("OVO_KERNEL_DIR（%s）是安装目录的上级目录，卸载不自动清理，请人工确认", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", ""
	}
	if len(entries) > 0 {
		hasTrace := false
		for _, e := range entries {
			if e.IsDir() || e.Name() == "state.json" {
				hasTrace = true
				break
			}
		}
		if !hasTrace {
			return "", fmt.Sprintf("自定义内核目录 %s 内未见内核状态痕迹（state.json 或子目录），卸载不自动清理，请人工确认", dir)
		}
	}
	return dir, ""
}

// removeCustomKernelDirForUninstall 执行 guardedCustomKernelDir
// 的判定结果：删除并点名，或点名披露跳过原因。守卫跳过是归属
// 判定下的有意不删（原因已点名披露）、不算失败，返回 nil；实
// 际删除失败返回 error 供卸载步骤判定点名（C4-G2）。
func removeCustomKernelDirForUninstall(binaryPath string) error {
	dir, skip := guardedCustomKernelDir(binaryPath)
	if skip != "" {
		fmt.Printf("⚠️ %s\n", skip)
		return nil
	}
	if dir == "" {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Printf("⚠️ 删除自定义内核目录失败: %s（%v）\n", dir, err)
		return err
	}
	fmt.Printf("🧹 删除自定义内核目录: %s\n", dir)
	return nil
}

// wipeContainerDataDir 是容器形态的清理入口：以数据目录（config
// 所在目录）为锚清空它。二进制路径只用于判断二进制是否恰在数据
// 目录内（同目录布局时保留二进制本体，见 wipeDirForUninstall）。
func wipeContainerDataDir(binaryPath string) error {
	dir, err := agentDataDir()
	if err != nil {
		return fmt.Errorf("无法定位数据目录: %v", err)
	}
	return wipeDirForUninstall(dir, binaryPath)
}

// wipeDirForUninstall 清空容器形态的数据目录：先写卸载标记，再删
// 除标记与（二进制恰在同目录时的）二进制本体外的一切（config.json
// 含 secret、gost 配置、内核目录、状态文件）。
//
// 圈定校验：目标必须是绝对路径，且目录名为 ovo_agent（镜像布局
// 的数据目录与现行脚本布局同名）或 flux_agent（改名前脚本血统的
// 同名数据目录）——两认的是数据目录的布局指纹。二进制目录与二
// 进制名不作圈定条件：镜像布局下二进制在 /usr/local/bin 这类共
// 享目录里，以它为锚必然误判（且共享目录名不在认可集内，天然
// 被拒）；数据目录才是容器删不掉自己时唯一能安全圈定的自有领地。
func wipeDirForUninstall(dir, binaryPath string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("拒绝清理无法识别的目录：%s", dir)
	}
	// agentDataDirName 与现行 agentInstallName 同为 ovo_agent，
	// 连同存量 flux_agent 构成数据目录名的认可集。
	if base := filepath.Base(dir); base != agentDataDirName && !isAgentInstallName(base) {
		return fmt.Errorf("拒绝清理无法识别的目录：%s", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, uninstallMarker), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return err
	}
	keep := map[string]bool{uninstallMarker: true}
	if filepath.Dir(binaryPath) == dir {
		keep[filepath.Base(binaryPath)] = true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var firstErr error
	for _, entry := range entries {
		if keep[entry.Name()] {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
