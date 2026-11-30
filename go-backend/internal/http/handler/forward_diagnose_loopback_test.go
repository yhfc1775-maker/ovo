package handler

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"go-backend/internal/ws"
)

// E-02 回归：回环目标（转发目标为出口节点本机回环服务，如
// 127.0.0.1:18080）不得报失败。agent 的 TcpPing 在拨号前按
// PolicyHardDenyOrLoopback 拒绝对回环的探活（"目标地址不允许"），
// 但真实流量走转发本就通——此前该腿恒报失败是假阴性。面板在
// 组装单点（appendPathDiagnosis）探活前收口为「未探活」形态：
// success=false、unverified=true、延迟/丢包为 null、不计成败，
// 且绝不向 agent 下发对回环目标的真实探活连接。

func loopbackStubPingSendsMustNotDial(t *testing.T) {
	t.Helper()
	origUDP, origTCP := udpPingSend, tcpPingSend
	udpPingSend = func(_ *Handler, _ int64, _ interface{}, _ time.Duration) (ws.CommandResult, error) {
		t.Fatal("loopback target must not be probed: udpPingSend called")
		return ws.CommandResult{}, nil
	}
	tcpPingSend = func(_ *Handler, _ int64, _ interface{}, _ time.Duration) (ws.CommandResult, error) {
		t.Fatal("loopback target must not be probed: tcpPingSend called")
		return ws.CommandResult{}, nil
	}
	t.Cleanup(func() { udpPingSend, tcpPingSend = origUDP, origTCP })
}

func assertLoopbackSkippedItem(t *testing.T, item map[string]interface{}) {
	t.Helper()
	if asBool(item["success"], true) {
		t.Fatalf("loopback item must not present success: %+v", item)
	}
	if !asBool(item["unverified"], false) {
		t.Fatalf("loopback item must carry unverified=true: %+v", item)
	}
	if item["averageTime"] != nil {
		t.Fatalf("loopback averageTime must be null (unprobed), got %v", item["averageTime"])
	}
	if item["packetLoss"] != nil {
		t.Fatalf("loopback packetLoss must be null (unprobed), got %v", item["packetLoss"])
	}
	if item["message"] != diagnosisLoopbackSkippedMessage {
		t.Fatalf("loopback message = %v, want canonical %q", item["message"], diagnosisLoopbackSkippedMessage)
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("marshal item: %v", err)
	}
	for _, want := range []string{`"averageTime":null`, `"packetLoss":null`, `"unverified":true`, `"success":false`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("serialized loopback item missing %s: %s", want, raw)
		}
	}
}

// 094 真机形态：目标 127.0.0.1:18080 的 TCP 腿不再报
// "目标地址不允许"，且不向 agent 下发探活。
func TestLoopbackTargetDiagnosisSkipped(t *testing.T) {
	loopbackStubPingSendsMustNotDial(t)
	h := &Handler{pingSlots: newNodePingSlots()}
	var results []map[string]interface{}
	h.appendPathDiagnosis(&results, g2NodeCache(), 1, "127.0.0.1", 18080,
		"entry (1) -> 目标 (127.0.0.1:18080)",
		map[string]interface{}{"nodeId": int64(1), "targetIp": "127.0.0.1", "targetPort": 18080, "protocol": "tcp"},
		"tcp", diagnosisExecOptions{})
	if len(results) != 1 {
		t.Fatalf("expected one result item, got %+v", results)
	}
	assertLoopbackSkippedItem(t, results[0])
	// 聚合：未探活项不计失败。
	got := summarizeDiagnosisProgress(results)
	if got.Failed != 0 || got.Unverified != 1 || got.Success != 0 || got.Completed != 1 {
		t.Fatalf("summarized progress = %+v, want Failed=0 Unverified=1 Success=0 Completed=1", got)
	}
}

// 回环判定覆盖 ::1 与 localhost 别名；非回环目标不受影响。
func TestLoopbackTargetDiagnosisVariants(t *testing.T) {
	loopbackStubPingSendsMustNotDial(t)
	for _, targetIP := range []string{"::1", "localhost", "127.0.0.2", "LOCALHOST."} {
		h := &Handler{pingSlots: newNodePingSlots()}
		var results []map[string]interface{}
		h.appendPathDiagnosis(&results, g2NodeCache(), 1, targetIP, 18080,
			"entry (1) -> 目标 ("+targetIP+":18080)",
			map[string]interface{}{"nodeId": int64(1), "targetIp": targetIP, "targetPort": 18080, "protocol": "tcp"},
			"tcp", diagnosisExecOptions{})
		if len(results) != 1 {
			t.Fatalf("target %q: expected one result item, got %+v", targetIP, results)
		}
		assertLoopbackSkippedItem(t, results[0])
	}
}

// 防过修对照：非回环目标仍走真实探活、结果逐字透传。
func TestNonLoopbackTargetDiagnosisStillProbed(t *testing.T) {
	g2StubPingSends(t, nil, map[string]interface{}{
		"success": true, "averageTime": 12.5, "packetLoss": 0.0,
	})
	h := &Handler{pingSlots: newNodePingSlots()}
	var results []map[string]interface{}
	h.appendPathDiagnosis(&results, g2NodeCache(), 1, "203.0.113.7", 443,
		"entry (1) -> 目标 (203.0.113.7:443)",
		map[string]interface{}{"nodeId": int64(1), "targetIp": "203.0.113.7", "targetPort": 443, "protocol": "tcp"},
		"tcp", diagnosisExecOptions{})
	if len(results) != 1 {
		t.Fatalf("expected one result item, got %+v", results)
	}
	item := results[0]
	if !asBool(item["success"], false) {
		t.Fatalf("non-loopback tcp success must pass through: %+v", item)
	}
	if _, ok := item["unverified"]; ok {
		t.Fatalf("non-loopback tcp item must not carry unverified: %+v", item)
	}
}

// 判定谓词单测：回环集与非回环集。
func TestDiagnosisTargetIsLoopback(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "127.0.0.2", "::1", "localhost", "foo.localhost", "ip6-localhost", "localhost.localdomain"} {
		if !diagnosisTargetIsLoopback(ip) {
			t.Errorf("diagnosisTargetIsLoopback(%q) = false, want true", ip)
		}
	}
	for _, ip := range []string{"10.0.0.2", "192.168.1.1", "8.8.8.8", "2001:db8::1", "example.com", "localhost.example.com"} {
		if diagnosisTargetIsLoopback(ip) {
			t.Errorf("diagnosisTargetIsLoopback(%q) = true, want false", ip)
		}
	}
}
