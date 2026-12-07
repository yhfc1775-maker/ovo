// C-P2-1: an imported VLESS row whose Extra proxy JSON is damaged
// (truncated) still produced a direct endpoint in
// inboundEndpointsWithSnapshot (proxy nil, VLESS UUID empty), and
// ShareURI returned ok=true for it — a dead link
// (vless://@host:port?encryption=none...) that base64 / clash /
// singbox subscriptions all carried (only Surge dropped it, because
// SurgeLine already returned ok=false). Fixed behaviour: the damaged
// row is skipped loudly at the subscription/share rendering surface
// (no endpoint at all, in any format), and ShareURI returns ok=false
// for a credential-less VLESS/Trojan endpoint instead of a dead link.
//
// C-P3-2: editing a damaged row without a new link fell through to the
// legacy-SS branch, so filling in a method/password returned code=0
// while the row stayed damaged. Fixed behaviour: the edit is refused,
// naming the node, unless a new link repairs the Extra.
//
// C-P3-3: the identity key of a damaged row degenerated to the
// empty-credential SS key, so a damaged VLESS row, a damaged Trojan
// row and an empty-credential legacy SS row on the same host:port all
// shared one key. Fixed behaviour: the key counts the stored protocol
// and a damaged marker, so the three no longer collide.
package handler

import (
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

func seedCP21HealthyImportedVLESS(t *testing.T, r *repo.Repository, name, host string) *model.NodeInbound {
	t.Helper()
	row := model.NodeInbound{Name: name, Protocol: kernel.ProtocolVLESS, Listen: host, Port: 443,
		ShareHost: host, Extra: `{"type":"vless","server":"` + host + `","port":443,"uuid":"11111111-2222-3333-4444-555555555555","network":"tcp"}`, Enabled: 1,
		CreatedTime: time.Now().UnixMilli(), UpdatedTime: time.Now().UnixMilli()}
	if err := r.CreateNodeInbound(&row); err != nil {
		t.Fatal(err)
	}
	return &row
}

func seedCP21DamagedImportedTrojan(t *testing.T, r *repo.Repository, name, host string) *model.NodeInbound {
	t.Helper()
	row := model.NodeInbound{Name: name, Protocol: kernel.ProtocolTrojan, Listen: host, Port: 443,
		ShareHost: host, Extra: `{"type": "trojan", "password": `, Enabled: 1,
		CreatedTime: time.Now().UnixMilli(), UpdatedTime: time.Now().UnixMilli()}
	if err := r.CreateNodeInbound(&row); err != nil {
		t.Fatal(err)
	}
	return &row
}

func seedCP21EmptyCredLegacySS(t *testing.T, r *repo.Repository, name, host string) *model.NodeInbound {
	t.Helper()
	row := model.NodeInbound{Name: name, Protocol: kernel.ProtocolShadowsocks, Listen: host, Port: 443,
		ShareHost: host, Extra: "", Settings: `{"method":"","password":""}`, Enabled: 1,
		CreatedTime: time.Now().UnixMilli(), UpdatedTime: time.Now().UnixMilli()}
	if err := r.CreateNodeInbound(&row); err != nil {
		t.Fatal(err)
	}
	return &row
}

func TestCP21DamagedImportedVLESSSkippedInSubscriptionRender(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-p2-1.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	damaged := seedC42BDamagedImportedVLESS(t, r, "c-p2-1-dmg", "198.51.100.99")
	healthy := seedCP21HealthyImportedVLESS(t, r, "c-p2-1-good", "198.51.100.98")

	var logBuf auditLogBuffer
	oldLog := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(oldLog)

	endpoints, kinds := h.inboundEndpoints([]model.NodeInbound{*damaged, *healthy})
	logs := logBuf.String()
	if !strings.Contains(logs, "damaged") || !strings.Contains(logs, "c-p2-1-dmg") {
		t.Fatalf("damaged-row skip must be logged naming the node, got logs:\n%s", logs)
	}
	if len(endpoints) != 1 || len(kinds) != 1 || kinds[0] != "direct" {
		t.Fatalf("damaged row must produce no endpoint, healthy row one direct endpoint: endpoints=%d kinds=%v", len(endpoints), kinds)
	}
	if endpoints[0].Name != "c-p2-1-good" {
		t.Fatalf("surviving endpoint must be the healthy row, got %q", endpoints[0].Name)
	}

	// All three formats that used to carry the dead node must now be
	// free of it — and must still carry the healthy node.
	for _, format := range []string{kernel.FormatBase64, kernel.FormatClash, kernel.FormatSingbox} {
		body, _, err := kernel.Subscription(format, endpoints, kernel.SubOptions{})
		if err != nil {
			t.Fatalf("Subscription(%s): %v", format, err)
		}
		rendered := body
		if format == kernel.FormatBase64 {
			decoded, err := base64.StdEncoding.DecodeString(body)
			if err != nil {
				t.Fatalf("Subscription(base64) is not valid base64: %v", err)
			}
			rendered = string(decoded)
		}
		if strings.Contains(rendered, "c-p2-1-dmg") || strings.Contains(rendered, "198.51.100.99") {
			t.Fatalf("Subscription(%s) must not contain the damaged node, got:\n%s", format, rendered)
		}
		if !strings.Contains(rendered, "c-p2-1-good") {
			t.Fatalf("Subscription(%s) must still contain the healthy node, got:\n%s", format, rendered)
		}
	}
}

func TestCP21ShareURIDeadLinkRefused(t *testing.T) {
	// The exact dead-link shape from the finding: a VLESS endpoint
	// whose stored proxy was damaged, so Inbound carries no UUID.
	dmg := kernel.Endpoint{Name: "c-p2-1-dmg", Host: "198.51.100.99", Port: 443,
		Inbound: kernel.Inbound{Protocol: kernel.ProtocolVLESS, Settings: kernel.Settings{}}}
	if uri, ok := kernel.ShareURI(dmg); ok || uri != "" {
		t.Fatalf("ShareURI for a credential-less VLESS endpoint must return (\"\", false), got (%q, %v)", uri, ok)
	}
	// Same shape for Trojan (empty password), same branch.
	dmgTrojan := kernel.Endpoint{Name: "c-p2-1-dmg-trojan", Host: "198.51.100.99", Port: 443,
		Inbound: kernel.Inbound{Protocol: kernel.ProtocolTrojan, Settings: kernel.Settings{}}}
	if uri, ok := kernel.ShareURI(dmgTrojan); ok || uri != "" {
		t.Fatalf("ShareURI for a credential-less Trojan endpoint must return (\"\", false), got (%q, %v)", uri, ok)
	}
	// Control: a healthy VLESS endpoint still renders a live link.
	good := kernel.Endpoint{Name: "c-p2-1-good", Host: "198.51.100.98", Port: 443,
		Inbound: kernel.Inbound{Protocol: kernel.ProtocolVLESS, Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"}}}
	uri, ok := kernel.ShareURI(good)
	if !ok || !strings.Contains(uri, "11111111-2222-3333-4444-555555555555") {
		t.Fatalf("ShareURI for a healthy VLESS endpoint must render its UUID, got (%q, %v)", uri, ok)
	}
}

func cp21ExternalUpdate(t *testing.T, h *Handler, body map[string]interface{}) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/inbound/external/update", strings.NewReader(string(raw)))
	w := httptest.NewRecorder()
	h.inboundExternalUpdate(w, req)
	var resp struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, w.Body.String())
	}
	return resp.Code, resp.Msg
}

func TestCP32DamagedImportedEditRefused(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-p3-2.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	damaged := seedC42BDamagedImportedVLESS(t, r, "c-p3-2-dmg", "198.51.100.99")

	// The old behaviour: filling in SS credentials returned code=0
	// while the row stayed damaged. Now it must refuse, naming the node.
	code, msg := cp21ExternalUpdate(t, h, map[string]interface{}{
		"id": damaged.ID, "name": "c-p3-2-dmg", "host": "198.51.100.99", "port": 443,
		"method": "aes-256-gcm", "password": "some-password",
	})
	if code == 0 || !strings.Contains(msg, "c-p3-2-dmg") || !strings.Contains(msg, "损坏") {
		t.Fatalf("editing a damaged row with SS credentials must be refused naming the node, got code=%d msg=%q", code, msg)
	}
	after, err := r.GetNodeInbound(damaged.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Protocol != kernel.ProtocolVLESS || after.Extra != damaged.Extra {
		t.Fatalf("refused edit must leave the row untouched, got protocol=%q extra=%q", after.Protocol, after.Extra)
	}

	// A new link repairs the row: the damaged Extra is replaced and
	// the save succeeds.
	code, msg = cp21ExternalUpdate(t, h, map[string]interface{}{
		"id": damaged.ID, "name": "c-p3-2-dmg", "host": "198.51.100.99", "port": 443,
		"link": "vless://11111111-2222-3333-4444-555555555555@198.51.100.99:443?encryption=none&type=tcp#c-p3-2-dmg",
	})
	if code != 0 {
		t.Fatalf("editing a damaged row with a repairing link must succeed, got code=%d msg=%q", code, msg)
	}
	after, err = r.GetNodeInbound(damaged.ID)
	if err != nil {
		t.Fatal(err)
	}
	if importedProxyDamaged(after) {
		t.Fatalf("repaired row must no longer be damaged, extra=%q", after.Extra)
	}

	// Control: the same SS-credential edit on a plain legacy SS row
	// still succeeds (empty Extra is legitimate, not damage).
	plain := seedCP21EmptyCredLegacySS(t, r, "c-p3-2-plain", "198.51.100.97")
	code, msg = cp21ExternalUpdate(t, h, map[string]interface{}{
		"id": plain.ID, "name": "c-p3-2-plain", "host": "198.51.100.97", "port": 443,
		"method": "aes-256-gcm", "password": "some-password",
	})
	if code != 0 {
		t.Fatalf("editing a plain legacy SS row with credentials must succeed, got code=%d msg=%q", code, msg)
	}
}

func TestCP33DamagedRowIdentityKeysDoNotCollide(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-p3-3.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })

	// The exact collision from the finding: same host:port, three rows
	// that used to share one identity key.
	dmgVLESS := seedC42BDamagedImportedVLESS(t, r, "c-p3-3-dmg-vless", "198.51.100.99")
	dmgTrojan := seedCP21DamagedImportedTrojan(t, r, "c-p3-3-dmg-trojan", "198.51.100.99")
	emptySS := seedCP21EmptyCredLegacySS(t, r, "c-p3-3-empty-ss", "198.51.100.99")

	keyVLESS := externalRowKey(dmgVLESS)
	keyTrojan := externalRowKey(dmgTrojan)
	keySS := externalRowKey(emptySS)
	if keyVLESS == keyTrojan || keyVLESS == keySS || keyTrojan == keySS {
		t.Fatalf("damaged VLESS / damaged Trojan / empty-credential SS rows on the same host:port must have distinct identity keys, got vless=%q trojan=%q ss=%q", keyVLESS, keyTrojan, keySS)
	}
	if !strings.Contains(keyVLESS, "vless") || !strings.Contains(keyVLESS, "damaged") {
		t.Fatalf("damaged VLESS key must name the protocol and the damage, got %q", keyVLESS)
	}
	if !strings.Contains(keyTrojan, "trojan") || !strings.Contains(keyTrojan, "damaged") {
		t.Fatalf("damaged Trojan key must name the protocol and the damage, got %q", keyTrojan)
	}
}
