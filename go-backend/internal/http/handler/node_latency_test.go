package handler

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

func TestParseLatencyTargets(t *testing.T) {
	got, err := parseLatencyTargets(`[{"name":" 广东电信 ","host":"gd-ct-v4.ip.zstaticcdn.com","port":80,"enabled":true,"pinned":true}]`)
	if err != nil || len(got) != 1 || got[0].Name != "广东电信" || !got[0].Pinned {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got, err := parseLatencyTargets(""); err != nil || got != nil {
		t.Fatalf("empty must be no targets: %+v, %v", got, err)
	}

	for raw, want := range map[string]string{
		`not json`: "格式无效",
		`[{"name":"a","host":"x.com","port":80},{"name":"a","host":"y.com","port":80}]`: "重复",
		`[{"name":"a","host":"http://x.com","port":80}]`:                                "地址无效",
		`[{"name":"a","host":"x.com","port":0}]`:                                        "地址无效",
		`[{"name":"","host":"x.com","port":80}]`:                                        "名称",
		`[{"name":"a","host":"a.com","port":80,"pinned":true},{"name":"b","host":"b.com","port":80,"pinned":true},{"name":"c","host":"c.com","port":80,"pinned":true},{"name":"d","host":"d.com","port":80,"pinned":true}]`: "最多固定",
	} {
		if _, err := parseLatencyTargets(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
	}
}

func setupLatencyHandler(t *testing.T, targets string) (*Handler, *repo.Repository) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/latency.db")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if err := r.UpsertConfig(latencyTargetsConfigKey, targets, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	return New(r, "unit-test-secret"), r
}

func mustCreateLatencyNode(t *testing.T, r *repo.Repository, name string, status int) int64 {
	t.Helper()
	n := model.Node{Name: name, Secret: name, ServerIP: "198.51.100.1", Status: status}
	if err := r.DB().Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n.ID
}

func stubLatencyPing(t *testing.T, fn func(nodeID int64, host string) (map[string]interface{}, error)) *[]string {
	t.Helper()
	old := nodeLatencyPing
	var mu sync.Mutex
	var calls []string
	nodeLatencyPing = func(_ *Handler, nodeID int64, host string, _ int) (map[string]interface{}, error) {
		mu.Lock()
		calls = append(calls, host)
		mu.Unlock()
		return fn(nodeID, host)
	}
	t.Cleanup(func() { nodeLatencyPing = old })
	return &calls
}

func TestProbeNodeLatencyMeasuresOnlineLocalNodes(t *testing.T) {
	h, r := setupLatencyHandler(t, `[
		{"name":"电信","host":"ct.example.com","port":80,"enabled":true,"pinned":true},
		{"name":"联通","host":"cu.example.com","port":80,"enabled":true},
		{"name":"停用","host":"off.example.com","port":80,"enabled":false},
		{"name":"移动","host":"cm.example.com","port":80,"enabled":true}]`)
	online := mustCreateLatencyNode(t, r, "online", 1)
	offline := mustCreateLatencyNode(t, r, "offline", 0)

	calls := stubLatencyPing(t, func(_ int64, host string) (map[string]interface{}, error) {
		switch host {
		case "ct.example.com":
			return map[string]interface{}{"success": true, "averageTime": 37.6, "packetLoss": 25.0}, nil
		case "cu.example.com":
			return map[string]interface{}{"success": false, "errorMessage": "所有TCP连接尝试都失败"}, nil
		default:
			return nil, errors.New("timeout")
		}
	})

	results, err := h.probeNodeLatency(context.Background(), nil, probeRoundScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 3 {
		t.Fatalf("one node × three enabled targets expected, got calls %v", *calls)
	}
	if _, ok := results[offline]; ok {
		t.Fatal("offline node must not be measured")
	}
	p := results[online]
	if !p.OK || p.LatencyMs != 38 || len(p.Points) != 3 {
		t.Fatalf("summary = %+v", p)
	}
	want := []latencyPoint{
		{Name: "电信", Pinned: true, OK: true, LatencyMs: 38, LossPct: 25},
		{Name: "联通", Error: "测试点连接失败"},
		{Name: "移动", Error: "节点响应超时"},
	}
	for i, w := range want {
		if p.Points[i] != w {
			t.Errorf("point %d = %+v, want %+v", i, p.Points[i], w)
		}
	}
	if stored, ok := h.nodeLatency.get(online); !ok || len(stored.Points) != 3 {
		t.Fatalf("result not stored: %+v", stored)
	}
}

// TestLatencyPointPreservesFailureReason（DB-5）：失败原因分类
// 逐例对位——排队/繁忙/离线/超时/取消各有其文案，
// agent 回的 errorMessage 除 DNS 与全失败外原文透出。
func TestLatencyPointPreservesFailureReason(t *testing.T) {
	for _, tt := range []struct {
		name string
		data map[string]interface{}
		err  error
		want string
	}{
		{name: "legacy busy", err: errors.New("TCP探测任务过多，请稍后重试"), want: "节点繁忙，请稍后重试"},
		{name: "read commands busy", err: errors.New("只读命令并发过多，请稍后重试"), want: "节点繁忙，请稍后重试"},
		{name: "queue full", err: errors.New("TCP探测队列已满，请稍后重试"), want: "TCP探测队列已满，请稍后重试"},
		{name: "queue expired", err: errors.New("TCP探测排队超时"), want: "TCP探测排队超时"},
		{name: "panel queue expired", err: errTCPPingQueueTimeout, want: "节点上的 TCP 探测排队超时"},
		{name: "execution expired", err: errors.New("TCP探测执行超时（含排队等待）"), want: "TCP探测执行超时（含排队等待）"},
		{name: "offline", err: ws.ErrNodeOffline, want: "节点离线"},
		{name: "command timeout", err: ws.ErrNodeResponseTimeout, want: "节点响应超时"}, // D-R6-NEW-02 起走哨兵：生产超时经 SendCommandContext 写出该哨兵
		{name: "deadline", err: context.DeadlineExceeded, want: "节点响应超时"},
		{name: "cancel", err: context.Canceled, want: "探测已取消"},
		{name: "shutdown", err: errors.New("Agent is shutting down"), want: "探测已取消"},
		{name: "unexpected failure", err: errors.New("节点未返回诊断数据"), want: "探测失败：节点未返回诊断数据"},
		{name: "dns", data: map[string]interface{}{"success": false, "errorMessage": "DNS解析失败: no such host"}, want: "域名解析失败"},
		{name: "target unreachable", data: map[string]interface{}{"success": false, "errorMessage": "所有TCP连接尝试都失败"}, want: "测试点连接失败"},
		{name: "invalid target", data: map[string]interface{}{"success": false, "errorMessage": "无效的IP地址或主机名"}, want: "无效的IP地址或主机名"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := latencyPointFrom(latencyTarget{Name: "test"}, tt.data, tt.err)
			if got.OK || got.Error != tt.want {
				t.Fatalf("point = %+v, want error %q", got, tt.want)
			}
		})
	}
}
