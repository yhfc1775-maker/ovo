package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// EF 2.1.42 第二轮复审修复（EF-P2-01 + EF-P3-01/02/03）：
//   - EF-P2-01：realm 隧道离线跳过须走与 gost 路径同口径的类型信号
//     （skippedOfflineNodeIDs），不得再读作成功。
//   - EF-P3-01：限速腿离线须走 pending，不得再硬失败。
//   - EF-P3-02：同名不同 ID 的判型只按 ID。
//   - EF-P3-03：isNotFoundError 不得把 "not foundry" 当成 not found。

// seedEFRealmForward seeds a realm-engine tunnel + one forward on
// node 1 (offline in the newOfflineRedeployAgent harness). The
// forward carries no current limiter (maxConn/ipMaxConn as given),
// so a redeploy that wrongly reads the skip as success would run
// the R21-X-02 stale-limiter cleanup on it.
func seedEFRealmForward(t *testing.T, a *cleanupAgent, maxConn, ipMaxConn int) *forwardRecord {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r2-realm-tunnel", 1)
	if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = ?`, tunnelID).Error; err != nil {
		t.Fatalf("mark tunnel realm: %v", err)
	}
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r2-realm-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1}, 22000, "", nil, maxConn, ipMaxConn, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	forward, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	if tunnel, err := a.h.getTunnelRecord(tunnelID); err != nil || !tunnelIsRealm(tunnel) {
		t.Fatalf("tunnel engine not loaded as realm: %+v %v", tunnel, err)
	}
	return forward
}

// TestEFR2RealmOfflineSkipIsPending —— EF-P2-01 主回归。
// realm 隧道 + 入口节点离线：同步须把离线节点记入类型化跳过集，
// 重推须报 errRedeployPending（30 秒重试已排期、pending 不计失败），
// 且成功路径的失势 limiter 清理不得跑（无 DeleteCLimiters 下发）。
func TestEFR2RealmOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)

	// 假发送方只记录经 h.sendNodeCommand 的命令（DeleteCLimiters
	// 走此缝；KernelApply 走 sendNodeCommandWithTimeout 直连 WS，
	// 离线错由真实 wsServer 报出，不受本缝影响）。
	type sentCmd struct {
		nodeID int64
		cmd    string
	}
	var mu sync.Mutex
	var sent []sentCmd
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		mu.Lock()
		sent = append(sent, sentCmd{nodeID, commandType})
		mu.Unlock()
		return ws.CommandResult{}, nil
	}
	sentTypes := func(want string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range sent {
			if c.cmd == want {
				n++
			}
		}
		return n
	}

	// 同步层：离线记入跳过集，错误为 nil，用户可见警告仍在。
	warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err != nil {
		t.Fatalf("syncForwardServicesWithWarnings(realm, offline node): %v", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [1]", skipped)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "不在线") || !strings.Contains(joined, "realm") {
		t.Fatalf("realm offline-skip warning must name the offline node, got warnings: %v", warnings)
	}

	// 重推层：报 pending，不报成功。
	if err := a.h.redeployLocalNodeRuntime(1); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime(realm, offline node) = %v, want errRedeployPending", err)
	}
	// 成功路径的失势 limiter 清理不得跑：一条 DeleteCLimiters
	// 都不该下发（转发当前无限流，旧口径误判成功时必发一条）。
	if n := sentTypes("DeleteCLimiters"); n != 0 {
		t.Fatalf("expected no DeleteCLimiters on a skipped redeploy, got %d: %+v", n, sent)
	}

	// 重试载体：pending 经共用漏斗排期 30 秒重试，且不计失败。
	a.h.retryNodeLocalRuntime(1)
	a.h.upgradeMu.Lock()
	_, queued := a.h.nodeLocalRuntimeRetryQueued[1]
	failState := a.h.nodeLocalRuntimeRetryFail[1]
	a.h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("pending redeploy must schedule the 30s node-local-runtime retry")
	}
	if failState != nil && failState.failures != 0 {
		t.Fatalf("pending must not count as a retry failure, got %+v", failState)
	}
}

// seedEFLimitedForward seeds a gost forward on node 1 carrying the
// given total speed limit (speedID, 0 = none) and/or rule/IP speed
// limit (ipSpeedID, 0 = none). The speed_limit rows must already
// exist (status=1, speed>0).
func seedEFLimitedForward(t *testing.T, a *cleanupAgent, name string, port int, speedID, ipSpeedID int64) *forwardRecord {
	t.Helper()
	now := time.Now().UnixMilli()
	var speedArg, ipSpeedArg interface{}
	if speedID > 0 {
		speedArg = speedID
	}
	if ipSpeedID > 0 {
		ipSpeedArg = ipSpeedID
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r2-limiter-tunnel-"+name, 1)
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r2-limiter-forward-"+name, tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1}, port, "", speedArg, 0, 0, ipSpeedArg, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	forward, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	return forward
}

// TestEFR2OfflineLimiterLegIsPending —— EF-P3-01。
// 总速腿与 rule 限速腿离线时都走 pending（记入跳过集、不返硬错误），
// 与下发循环腿同口径；重推报 errRedeployPending。
func TestEFR2OfflineLimiterLegIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := a.h.repo.DB().Exec(`
		INSERT INTO speed_limit(id, name, speed, created_time, status)
		VALUES(5, 'ef-r2-total', 100, 1, 1),
		       (6, 'ef-r2-rule', 50, 1, 1)
	`).Error; err != nil {
		t.Fatalf("insert speed_limit: %v", err)
	}

	for _, tc := range []struct {
		name      string
		port      int
		speedID   int64
		ipSpeedID int64
	}{
		{"total", 22001, 5, 0},
		{"rule", 22002, 0, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fwd := seedEFLimitedForward(t, a, tc.name, tc.port, tc.speedID, tc.ipSpeedID)
			warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
			if err != nil {
				t.Fatalf("syncForwardServicesWithWarnings(%s leg, offline node): %v", tc.name, err)
			}
			if len(skipped) != 1 || skipped[0] != 1 {
				t.Fatalf("skippedOfflineNodeIDs = %v, want [1]", skipped)
			}
			joined := strings.Join(warnings, "\n")
			if !strings.Contains(joined, offlineSkipWarningMarker) || !strings.Contains(joined, "relay") {
				t.Fatalf("offline-skip warning must keep its user-visible copy, got warnings: %v", warnings)
			}
			if strings.Contains(joined, "限速无法下发") {
				t.Fatalf("limiter-leg offline must not hard-fail anymore, got warnings: %v", warnings)
			}
		})
	}

	// 端到端：两条带限速的转发都在离线节点上，重推报 pending。
	if err := a.h.redeployLocalNodeRuntime(1); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime(limited forwards, offline node) = %v, want errRedeployPending", err)
	}
}

// newTwoNodeSameNameAgent builds a handler + ws server with two
// nodes sharing the name "relay": node 1 never connects (offline),
// node 2 has a live mock agent (online). It mirrors
// newCleanupAgent, except the mock dials with node 2's secret and
// the probe targets node 2.
func newTwoNodeSameNameAgent(t *testing.T) *cleanupAgent {
	t.Helper()
	r, err := repo.Open(filepath.Join(t.TempDir(), "same-name.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if err := r.DB().Create(&model.Node{ID: 1, Name: "relay", Secret: "same-name-offline-node", ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := r.DB().Create(&model.Node{ID: 2, Name: "relay", Secret: "same-name-online-node", ServerIP: "127.0.0.1", Port: "30001", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	server := ws.NewServer(r, "test-jwt-secret")
	online := make(chan int64, 1)
	server.SetNodeOnlineHook(func(id int64) { online <- id })
	serverDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(serverDone)
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret=same-name-online-node", nil)
	if err != nil {
		t.Fatal(err)
	}
	crypto, err := security.NewAESCrypto("same-name-online-node")
	if err != nil {
		t.Fatal(err)
	}
	a := &cleanupAgent{h: &Handler{repo: r, wsServer: server}}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var envelope struct {
				Encrypted bool   `json:"encrypted"`
				Data      string `json:"data"`
			}
			if err := json.Unmarshal(payload, &envelope); err != nil {
				t.Errorf("decode command envelope: %v", err)
				return
			}
			if envelope.Encrypted {
				payload, err = crypto.Decrypt(envelope.Data)
				if err != nil {
					t.Errorf("decrypt command: %v", err)
					return
				}
			}
			var command cleanupAgentCommand
			if err := json.Unmarshal(payload, &command); err != nil {
				t.Errorf("decode command: %v", err)
				return
			}
			a.mu.Lock()
			a.commands = append(a.commands, command)
			a.mu.Unlock()
			if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": true}); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-readerDone
		<-serverDone
	})
	select {
	case id := <-online:
		if id != 2 {
			t.Fatalf("online hook fired for node %d, want 2", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mock node 2 did not come online")
	}
	if _, err := a.h.wsServer.SendCommand(2, "CleanupTestProbe", nil, time.Second); err != nil {
		t.Fatalf("mock agent transport unavailable: %v", err)
	}
	return a
}

// TestEFR2SameNameNodesSkipByIDOnly —— EF-P3-02。
// 两个同名（relay）不同 ID 的节点共用一条转发：离线的节点 1 进跳过集，
// 在线的节点 2 正常下发、不被误触发重推。判型只按 ID，不按名。
func TestEFR2SameNameNodesSkipByIDOnly(t *testing.T) {
	a := newTwoNodeSameNameAgent(t)
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r2-samename-tunnel", 1)
	// 第二个入口节点同样挂进隧道链（与生产两入口拓扑一致）。
	tx := a.h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := a.h.repo.CreateChainTunnelTx(tx, tunnelID, "1", 2, sql.NullInt64{}, "", 2, "tls", ""); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create chain tunnel for node 2: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r2-samename-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1, 2}, 22000, "", nil, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	fwd, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}

	warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err != nil {
		t.Fatalf("syncForwardServicesWithWarnings(same-name nodes): %v", err)
	}
	// 只按 ID：离线的 1 进跳过集，在线的 2 不进。
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [1]", skipped)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, offlineSkipWarningMarker) {
		t.Fatalf("offline-skip warning missing, got warnings: %v", warnings)
	}
	// 在线节点 2 确实收到了下发（且只收到一次）。
	if got := len(a.commandsOfType("UpdateService")); got != 1 {
		t.Fatalf("expected exactly 1 UpdateService (to online node 2), got %d", got)
	}

	// 端到端：节点 1 的重推报 pending（自己的转发被跳过），
	// 节点 2 的重推成功（在线节点不被同名离线节点误触发重推）。
	if err := a.h.redeployLocalNodeRuntime(1); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime(1) = %v, want errRedeployPending", err)
	}
	if err := a.h.redeployLocalNodeRuntime(2); err != nil {
		t.Fatalf("redeployLocalNodeRuntime(2) = %v, want nil (online node must not be mis-triggered by the offline same-name node)", err)
	}
}

// TestEFR2IsNotFoundErrorWordBoundary —— EF-P3-03。
// "not found" 只按整词认："not foundry error" 不再是 not-found。
// 后果面：这类无关文案不再被 tolerateNotFound 吞掉，也不再被
// isRetryableError 判为终局（可重试）。
func TestEFR2IsNotFoundErrorWordBoundary(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("service not found"), true},
		{errors.New("Service Not Found"), true},
		{errors.New("隧道不存在"), true},
		{errors.New("not found"), true},
		{errors.New("404 not found"), true},
		{errors.New("not-found"), true},
		{errors.New("notfound"), true},
		{errors.New("not foundry error"), false},
		{errors.New("foundry error"), false},
		{errors.New("boom"), false},
		{nil, false},
	} {
		if got := isNotFoundError(tc.err); got != tc.want {
			t.Fatalf("isNotFoundError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
	if got := isRetryableError(errors.New("not foundry error")); !got {
		t.Fatal("isRetryableError(\"not foundry error\") must be true: it is not a terminal not-found")
	}
	if got := isRetryableError(errors.New("service not found")); got {
		t.Fatal("isRetryableError(\"service not found\") must stay false: terminal not-found unchanged")
	}
}
