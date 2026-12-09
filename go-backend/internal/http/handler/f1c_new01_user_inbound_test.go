package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

// F1-C-NEW-01 回归：setUserInbounds 的计量伴生守卫须走原始行读
// GetNodeInboundRaw 读 CompanionOf（明文列）。严格版 GetNodeInbound
// 在密钥解不开时报错，旧守卫的 err == nil 写法会让坏伴生行静默绕过
// “计量伴生入站不能分配给用户”检查、随后被写进用户分配。
// 钉住三点：坏伴生行被拒、好伴生行仍被拒、正常行分配不受影响。
func TestF1CNew01SetUserInboundsBadCompanionRefused(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/f1c-new01.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("f1c-probe-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "f1c-new01-node", "198.51.100.60")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	origin := seedChainInbound(t, r, k, "f1c-new01-origin", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8453,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	origin2 := seedChainInbound(t, r, k, "f1c-new01-origin2", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8456,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	badComp := seedChainInbound(t, r, k, "f1c-new01-badcomp", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8454,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "badcomp.example.com"},
	}, 0)
	badComp.CompanionOf = origin.ID
	badComp.UpdatedTime = time.Now().UnixMilli()
	if err := r.SaveNodeInbound(badComp); err != nil {
		t.Fatal(err)
	}
	cb, err := security.NewAESCrypto("f1c-probe-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	goodComp := seedChainInbound(t, r, k, "f1c-new01-goodcomp", kernel.Inbound{
		Protocol: kernel.ProtocolShadowsocks, Listen: "::", Port: 8455,
		Settings: kernel.Settings{Method: "aes-256-gcm", Password: "testpassword123456"},
	}, 0)
	goodComp.CompanionOf = origin2.ID
	goodComp.UpdatedTime = time.Now().UnixMilli()
	if err := r.SaveNodeInbound(goodComp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetNodeInbound(badComp.ID); err == nil {
		t.Fatal("precondition: bad companion must be undecryptable after key swap")
	}
	if _, err := r.GetNodeInbound(goodComp.ID); err != nil {
		t.Fatalf("precondition: good companion must decrypt: %v", err)
	}
	raw, err := r.GetNodeInboundRaw(badComp.ID)
	if err != nil || raw == nil || raw.CompanionOf != origin.ID {
		t.Fatalf("precondition: raw bad companion must carry CompanionOf=%d, got %+v err=%v", origin.ID, raw, err)
	}
	now := time.Now().UnixMilli()
	uid, err := r.CreateUser("f1c-new01-user", "hash", 1, now+86400000, 1, 1, 100, 1, 0, now)
	if err != nil {
		t.Fatal(err)
	}
	call := func(ids ...int64) (int, map[string]interface{}) {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{"userId": uid, "inboundIds": ids})
		req := adminRequest(t, http.MethodPost, "/api/v1/user/inbounds", body)
		rec := httptest.NewRecorder()
		h.setUserInbounds(rec, req)
		var env map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode envelope: %v (body %q)", err, rec.Body.String())
		}
		code, _ := env["code"].(float64)
		return int(code), env
	}
	contains := func(ids []int64, want int64) bool {
		for _, id := range ids {
			if id == want {
				return true
			}
		}
		return false
	}
	// 好伴生行仍被拒。
	if code, env := call(goodComp.ID); code != -1 || env["msg"] != "计量伴生入站不能分配给用户" {
		t.Fatalf("healthy companion must be refused code=-1, got code=%d env=%v", code, env)
	}
	// 坏伴生行（密钥解不开）同样被拒，且未落库。
	if code, env := call(badComp.ID); code != -1 || env["msg"] != "计量伴生入站不能分配给用户" {
		t.Fatalf("undecryptable companion must be refused code=-1, got code=%d env=%v", code, env)
	}
	if ids, lerr := r.ListUserInboundIDs(uid); lerr != nil {
		t.Fatalf("ListUserInboundIDs: %v", lerr)
	} else if contains(ids, badComp.ID) || contains(ids, goodComp.ID) {
		t.Fatalf("refused companions must not be assigned, got %v", ids)
	}
	// 正常行（原入站）分配不受影响。
	if code, env := call(origin.ID); code != 0 {
		t.Fatalf("normal origin inbound must be assignable, got code=%d env=%v", code, env)
	}
	if ids, lerr := r.ListUserInboundIDs(uid); lerr != nil {
		t.Fatalf("ListUserInboundIDs: %v", lerr)
	} else if !contains(ids, origin.ID) {
		t.Fatalf("normal origin %d must be assigned, got %v", origin.ID, ids)
	}
}
