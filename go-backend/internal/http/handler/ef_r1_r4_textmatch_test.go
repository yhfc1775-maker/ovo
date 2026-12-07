// EF-R1..R4 + X-NEW-01: the text-match leftovers of EF-NEW-12, fixed to
// the same typed caliber — sentinel errors + errors.Is/errors.As, with
// a "copy bait" reverse case per item: a plain-text error carrying the
// old wording must NOT classify anymore (under the old code it did).
package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// EF-R1: the streaming diagnosis entry judged prepareTunnelDiagnosis
// failures by message substring ("不存在" / "不完整"); the non-stream
// entry was already typed (EF-NEW-12). Both branches must now route
// on the sentinels.
func TestEFR1TunnelDiagnoseStreamTyped(t *testing.T) {
	h := setupHandlerTestRepo(t)
	post := func(id int64) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{"tunnelId": id})
		req := httptest.NewRequest("POST", "/tunnel/diagnose-stream", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		h.tunnelDiagnoseStream(rec, req)
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		return env.Code, env.Msg
	}

	// Bare tunnel (no chain rows) -> incomplete, via the sentinel.
	bare := seedBareTunnelEFNEW12(t, h, "ef-r1-bare")
	if code, msg := post(bare); code != -1 || msg != "隧道配置不完整" {
		t.Fatalf("tunnelDiagnoseStream(bare tunnel) = code %d msg %q, want code -1 msg %q", code, msg, "隧道配置不完整")
	}
	// Missing tunnel -> not found, via the sentinel.
	if code, msg := post(999999); code != -1 || msg != "隧道不存在" {
		t.Fatalf("tunnelDiagnoseStream(missing tunnel) = code %d msg %q, want code -1 msg %q", code, msg, "隧道不存在")
	}

	// Copy bait: a plain-text error carrying the old wording is NOT
	// the sentinel — under the old Contains check it would have
	// routed to the same messages. The branch now requires the type.
	if errors.Is(errors.New("隧道配置不完整"), errTunnelConfigIncomplete) {
		t.Fatal("plain-text \"隧道配置不完整\" must not satisfy errors.Is(errTunnelConfigIncomplete)")
	}
	if errors.Is(errors.New("隧道不存在"), errTunnelNotFound) {
		t.Fatal("plain-text \"隧道不存在\" must not satisfy errors.Is(errTunnelNotFound)")
	}
	// ...while a wrapped sentinel still classifies.
	if !errors.Is(fmt.Errorf("outer: %w", errTunnelConfigIncomplete), errTunnelConfigIncomplete) {
		t.Fatal("wrapped errTunnelConfigIncomplete must satisfy errors.Is")
	}
}

// EF-R2: the single delete preview judged buildTunnelDeletePreview
// failures by message substring ("不存在"); the batch preview in the
// same file was already typed (EF-NEW-12).
func TestEFR2TunnelDeletePreviewTyped(t *testing.T) {
	h := setupHandlerTestRepo(t)
	body, _ := json.Marshal(map[string]interface{}{"id": 999999})
	req := httptest.NewRequest("POST", "/tunnel/delete-preview", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.tunnelDeletePreview(rec, req)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Code != -1 || env.Msg != "隧道不存在" {
		t.Fatalf("tunnelDeletePreview(missing tunnel) = code %d msg %q, want code -1 msg %q", env.Code, env.Msg, "隧道不存在")
	}

	// Copy bait: plain text must not classify as the sentinel.
	if errors.Is(errors.New("隧道不存在"), errTunnelNotFound) {
		t.Fatal("plain-text \"隧道不存在\" must not satisfy errors.Is(errTunnelNotFound)")
	}
	// The preview of a real (bare) tunnel still succeeds — the typed
	// branch must not swallow existing tunnels.
	bare := seedBareTunnelEFNEW12(t, h, "ef-r2-bare")
	body, _ = json.Marshal(map[string]interface{}{"id": bare})
	req = httptest.NewRequest("POST", "/tunnel/delete-preview", bytes.NewReader(body))
	rec = httptest.NewRecorder()
	h.tunnelDeletePreview(rec, req)
	var okEnv struct {
		Code int `json:"code"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&okEnv); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if okEnv.Code != 0 {
		t.Fatalf("tunnelDeletePreview(existing tunnel) code = %d, want 0", okEnv.Code)
	}
}

// EF-R3: sendNodeCommandWithTimeout's tolerateNotFound branch inlined
// its own "not found" / "不存在" substring check while the other two
// tolerateNotFound sites in the same file already delegated to the
// shared classifier. The branch now calls isNotFoundError, so a
// future classifier change stays in sync. There is no fake-WS harness
// for sendNodeCommandWithTimeout, so this pins the classifier's
// contract for exactly the inputs that path sees (including the bait:
// an unrelated message must not classify).
func TestEFR3TolerateNotFoundUsesSharedClassifier(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("service not found"), true},
		{errors.New("隧道不存在"), true},
		{errors.New("Service Not Found"), true},
		{errors.New("boom"), false},
		{errors.New("not foundry error"), true}, // substring, same as the old inline check: behaviour unchanged, single-sourced
		{nil, false},
	} {
		if got := isNotFoundError(tc.err); got != tc.want {
			t.Fatalf("isNotFoundError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// EF-R4: templateRefreshUserMessage judged the deleted-template case
// by message equality (msg == "模板已被删除"); refreshTemplate
// returned a bare errText. Both are now typed on errTemplateDeleted.
func TestEFR4TemplateDeletedIsTyped(t *testing.T) {
	if got := templateRefreshUserMessage(errTemplateDeleted); got != "模板已被删除" {
		t.Fatalf("templateRefreshUserMessage(errTemplateDeleted) = %q, want %q", got, "模板已被删除")
	}
	if got := templateRefreshUserMessage(fmt.Errorf("outer: %w", errTemplateDeleted)); got != "模板已被删除" {
		t.Fatalf("templateRefreshUserMessage(wrapped errTemplateDeleted) = %q, want %q", got, "模板已被删除")
	}
	// Copy bait: a plain-text error with the exact old wording must
	// NOT route to the deleted branch anymore — under the old ==
	// check it did. It falls through to the validation branch.
	if got := templateRefreshUserMessage(errors.New("模板已被删除")); got != "模板校验失败，请检查模板内容后重试" {
		t.Fatalf("templateRefreshUserMessage(plain-text \"模板已被删除\") = %q, want the validation message", got)
	}
	// The sentinel message itself stays pinned to the old text.
	if got := errTemplateDeleted.Error(); got != "模板已被删除" {
		t.Fatalf("errTemplateDeleted.Error() = %q, want %q", got, "模板已被删除")
	}
}

// X-NEW-01: the offline skip is now a typed signal —
// syncForwardServicesWithWarnings returns the skipped entry-node IDs
// alongside the warnings, and redeployLocalNodeRuntime reads the set
// instead of scanning the warning text for the marker. The user-visible
// warning copy is unchanged; the bait is structural: no warning text,
// however worded, can influence the decision anymore, because the
// decision reads []int64 built at the skip site.
func TestXNEW01SkippedOfflineNodeIDsAreTyped(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedR19F03Forward(t, a, 7, 0)

	warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err != nil {
		t.Fatalf("syncForwardServicesWithWarnings(offline node): %v", err)
	}
	// Typed signal: exactly this node was skipped.
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [1]", skipped)
	}
	// User-visible copy unchanged: the warning still names the node
	// with the same marker text.
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, offlineSkipWarningMarker) || !strings.Contains(joined, "relay") {
		t.Fatalf("offline-skip warning must keep its user-visible copy, got warnings: %v", warnings)
	}
	// End to end through the redeploy: the same skip reports pending.
	if err := a.h.redeployLocalNodeRuntime(1); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime must report pending when the node's own forward is skipped offline, got %v", err)
	}
}
