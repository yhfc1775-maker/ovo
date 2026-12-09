package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// K-002: v1 签名弃用提示只记一次，避免日志刷屏。
var subSigV1DeprecationOnce sync.Once

func logSubSigV1Used() {
	subSigV1DeprecationOnce.Do(func() {
		log.Printf("warning: legacy flvx-subsig-v1 signature accepted; regenerate the subscription link to use token-bound v2")
	})
}

// subURLSig returns the HMAC signature binding a subscription URL to a user.
// The open subscription endpoint verifies it before applying ?user= filtering,
// so the user parameter cannot be tampered with (IDOR) by anyone holding the
// subscription token.
//
// K-002: v2 signatures bind the subscription token as well
// (flvx-subsig-v2:{token}:{userID}), so a sig issued for one subscription
// cannot be replayed against another subscription's token. v1 signatures
// (flvx-subsig-v1:{userID}) are still accepted for backwards compatibility,
// with a deprecation log. Existing links keep working.
//
// D-6: the v1 fallback sunsets on 2027-02-02 (aligned with the legacy
// agent v1 traffic-report sunset): on/after that date remove the v1
// fallback in verifySubURLSigForToken below, leaving only v3/v2.
// Until then v1 links keep working; re-copy the link to get a v3 sig.
//
// 改名 OVO 后新链接改用 v3 前缀（ovo-subsig-v3:{token}:{userID}）；
// 校验侧 v3 → v2 → v1 依次回退，三代链接全部有效。
func (h *Handler) subURLSig(userID int64) string {
	mac := hmac.New(sha256.New, []byte(h.jwtSecret))
	fmt.Fprintf(mac, "flvx-subsig-v1:%d", userID)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// subURLSigForToken issues the current (v3, OVO) token-bound signature.
func (h *Handler) subURLSigForToken(token string, userID int64) string {
	mac := hmac.New(sha256.New, []byte(h.jwtSecret))
	fmt.Fprintf(mac, "ovo-subsig-v3:%s:%d", token, userID)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// subURLSigV3FlmxForToken verifies links issued by the previous generation.
func (h *Handler) subURLSigV3FlmxForToken(token string, userID int64) string {
	mac := hmac.New(sha256.New, []byte(h.jwtSecret))
	fmt.Fprintf(mac, "flmx-subsig-v3:%s:%d", token, userID)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

// subURLSigV2ForToken is the legacy FLVX-era token-bound signature,
// kept for verification of links issued before the OVO rename.
func (h *Handler) subURLSigV2ForToken(token string, userID int64) string {
	mac := hmac.New(sha256.New, []byte(h.jwtSecret))
	fmt.Fprintf(mac, "flvx-subsig-v2:%s:%d", token, userID)
	return hex.EncodeToString(mac.Sum(nil))[:32]
}

func (h *Handler) verifySubURLSig(userID int64, sig string) bool {
	// v1（遗留格式）：仅绑定 userID。
	want := h.subURLSig(userID)
	if len(sig) != len(want) {
		return false
	}
	ok := subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
	if ok {
		// K-002: 记录弃用，提醒该链接可升级为 token 绑定的 v2 签名。
		logSubSigV1Used()
	}
	return ok
}

// verifySubURLSigForToken verifies a sig against the current v3
// (ovo-subsig) format first, then the legacy v2 (flvx-subsig), then v1.
// D-6: the v1 fallback below sunsets on 2027-02-02 — remove it on/after
// that date, leaving only v3/v2.
func (h *Handler) verifySubURLSigForToken(token string, userID int64, sig string) bool {
	return h.verifySubURLSigForTokenAt(token, userID, sig, time.Now())
}

func (h *Handler) verifySubURLSigForTokenAt(token string, userID int64, sig string, now time.Time) bool {
	if len(sig) != 32 {
		return false
	}
	want := h.subURLSigForToken(token, userID)
	if subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1 {
		return true
	}
	if old := h.subURLSigV3FlmxForToken(token, userID); now.Before(flowV1LegacySunset) && subtle.ConstantTimeCompare([]byte(sig), []byte(old)) == 1 {
		return true
	}
	if wantV2 := h.subURLSigV2ForToken(token, userID); subtle.ConstantTimeCompare([]byte(sig), []byte(wantV2)) == 1 {
		return true
	}
	// 与旧流量协议使用同一自动截止期，不依赖人工删除回退代码。
	return now.Before(flowV1LegacySunset) && h.verifySubURLSig(userID, sig)
}

// getUserInbounds returns the inbound/relay assignments for a user (admin only).
// Each item: {inboundId, relayId} where relayId=0 means the inbound itself.
func (h *Handler) getUserInbounds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	_, roleID, err := userRoleFromRequest(r)
	if err != nil || roleID != 0 {
		response.WriteJSON(w, response.Err(403, "无权限"))
		return
	}
	var req struct {
		UserID int64 `json:"userId"`
	}
	if err := decodeJSON(r.Body, &req); err != nil || req.UserID <= 0 {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	assignments, err := h.repo.ListUserInboundAssignments(req.UserID)
	if err != nil {
		respondInternalError(w, "getUserInbounds", err)
		return
	}
	type assignment struct {
		InboundID int64 `json:"inboundId"`
		RelayID   int64 `json:"relayId"`
	}
	out := make([]assignment, 0, len(assignments))
	for _, a := range assignments {
		out = append(out, assignment{InboundID: a.InboundID, RelayID: a.RelayID})
	}
	response.WriteJSON(w, response.OK(out))
}

// setUserInbounds replaces the inbound/relay assignments for a user (admin only).
// Accepts the new [{inboundId, relayId}] format; the legacy [inboundId] format
// is also accepted and treated as relayId=0 (direct).
func (h *Handler) setUserInbounds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	_, roleID, err := userRoleFromRequest(r)
	if err != nil || roleID != 0 {
		response.WriteJSON(w, response.Err(403, "无权限"))
		return
	}
	var raw struct {
		UserID      int64            `json:"userId"`
		InboundIDs  []int64          `json:"inboundIds"`
		Assignments []jsonAssignment `json:"assignments"`
	}
	if err := decodeJSON(r.Body, &raw); err != nil || raw.UserID <= 0 {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	// R2X-012: validate the user before branching on format, so both the
	// assignments format and the legacy format reject phantom users; the
	// referenced inbounds are validated the same way (the legacy repo
	// path previously persisted phantom inbound rows verbatim).
	if err := h.repo.ValidateIDsExist("user", []int64{raw.UserID}); err != nil {
		// R2-A01：幻影 ID 定型文案原样回（「用户不存在: [id]」），仓储故障才泛化。
		respondPhantomIDError(w, "setUserInbounds", err)
		return
	}
	inboundIDsToCheck := raw.InboundIDs
	if len(raw.Assignments) > 0 {
		inboundIDsToCheck = make([]int64, 0, len(raw.Assignments))
		for _, a := range raw.Assignments {
			inboundIDsToCheck = append(inboundIDsToCheck, a.InboundID)
		}
	}
	// R10-08：本面不走 idsFromBody 系，下方逐条存在性/伴生校验属
	// 逐条工作面，实际格式（assignments 或 legacy ids）的条数同
	// 口径计数帽（见 maxBatchIDs）。
	if !checkBatchIDsCap(w, len(inboundIDsToCheck)) {
		return
	}
	if err := h.repo.ValidateIDsExist("inbound", inboundIDsToCheck); err != nil {
		// R2-A01：幻影 ID 定型文案原样回（「入站不存在: [id]」），仓储故障才泛化。
		respondPhantomIDError(w, "setUserInbounds", err)
		return
	}
	// 计量伴生入站不可分配：分配只认原入站，端点改指在拉取时完成。
	// F1-C-NEW-01：CompanionOf 是明文列，走原始行读——严格版读在密钥
	// 解不开时报错，会让坏伴生行静默绕过本守卫（与 inboundDelete 的
	// 原始行口径一致）；读库失败或行消失时 fail-closed 中止分配，
	// 不得当作“不是伴生行”放行。
	for _, id := range inboundIDsToCheck {
		row, err := h.repo.GetNodeInboundRaw(id)
		if err != nil {
			respondInternalError(w, "setUserInbounds: GetNodeInboundRaw failed", err)
			return
		}
		if row == nil {
			respondInternalError(w, "setUserInbounds: GetNodeInboundRaw failed", fmt.Errorf("inbound %d not found after validation", id))
			return
		}
		if row.CompanionOf > 0 {
			response.WriteJSON(w, response.ErrDefault("计量伴生入站不能分配给用户"))
			return
		}
	}
	var assignments []repo.UserInboundAssignment
	skippedRelays := 0
	if len(raw.Assignments) > 0 {
		for _, a := range raw.Assignments {
			assignments = append(assignments, repo.UserInboundAssignment{InboundID: a.InboundID, RelayID: a.RelayID})
		}
		var err error
		skippedRelays, err = h.repo.SetUserInboundAssignmentsCounted(raw.UserID, assignments)
		if err != nil {
			respondInternalError(w, "setUserInbounds", err)
			return
		}
	} else {
		// Legacy format: plain inbound IDs (direct only).
		if err := h.repo.SetUserInbounds(raw.UserID, raw.InboundIDs); err != nil {
			respondInternalError(w, "setUserInbounds", err)
			return
		}
	}
	// R3X-022: assignments whose relay no longer exists (or does not
	// belong to the inbound) are skipped by design and never persisted,
	// but the receipt must say so — the skipped count always rides along
	// and a warnings entry is added when it is non-zero, instead of an
	// unqualified success.
	receipt := map[string]interface{}{"skippedRelays": skippedRelays}
	if skippedRelays > 0 {
		receipt["warnings"] = []string{fmt.Sprintf("%d 条中转分配因中转不存在或不属于该入站已被跳过，未生效", skippedRelays)}
	}
	response.WriteJSON(w, response.OK(receipt))
}

type jsonAssignment struct {
	InboundID int64 `json:"inboundId"`
	RelayID   int64 `json:"relayId"`
}

// getMyInbounds returns the inbound and relay details assigned to the current user.
func (h *Handler) getMyInbounds(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	userID, err := userIDFromRequest(r)
	if err != nil || userID <= 0 {
		response.WriteJSON(w, response.ErrDefault("未登录"))
		return
	}
	// B1-NEW-03：与 F1 拉订阅口径一致——过期用户不给新签 v2 sig。
	// 管理员豁免（与登录/中间件同口径）。
	if user, uerr := h.repo.GetUserByID(userID); uerr != nil {
		respondInternalError(w, "getMyInbounds: GetUserByID failed", uerr)
		return
	} else if user != nil && user.RoleID != 0 && user.ExpTime > 0 && user.ExpTime <= time.Now().UnixMilli() {
		response.WriteJSON(w, response.ErrDefault("账号已过期"))
		return
	}
	// K-002: 可选 token 参数（前端把将要拼接的订阅 token 一并提交），
	// 以便签发与该 token 绑定的 v2 签名；缺省时绑定默认订阅 token。
	var mineReq struct {
		Token string `json:"token"`
	}
	_ = decodeJSON(r.Body, &mineReq)
	sigToken := strings.TrimSpace(mineReq.Token)
	if sigToken == "" {
		if def, derr := h.repo.DefaultSubscription(time.Now().UnixMilli()); derr == nil && def != nil {
			sigToken = def.Token
		}
	}
	assignments, err := h.repo.ListUserInboundAssignments(userID)
	if err != nil {
		respondInternalError(w, "getMyInbounds: ListUserInboundAssignments failed", err)
		return
	}
	// Fetch inbound details for the assigned IDs
	type inboundInfo struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		Protocol string `json:"protocol"`
		NodeName string `json:"nodeName"`
	}
	type relayInfo struct {
		ID        int64  `json:"id"`
		InboundID int64  `json:"inboundId"`
		Name      string `json:"name"`
	}
	var inbounds []inboundInfo
	var relays []relayInfo
	var skipped []repo.SkippedDecryptInbound
	if len(assignments) > 0 {
		allowedDirect := make(map[int64]bool)
		allowedRelays := make(map[int64]int64) // relayID -> inboundID
		directIDs := make([]int64, 0, len(assignments))
		relayIDs := make([]int64, 0, len(assignments))
		for _, a := range assignments {
			if a.RelayID == 0 {
				if !allowedDirect[a.InboundID] {
					allowedDirect[a.InboundID] = true
					directIDs = append(directIDs, a.InboundID)
				}
			} else {
				if _, ok := allowedRelays[a.RelayID]; !ok {
					allowedRelays[a.RelayID] = a.InboundID
					relayIDs = append(relayIDs, a.RelayID)
				}
			}
		}
		// AUD-13 (2.1.35 audit): fetch only the assigned inbounds by
		// ID instead of the whole node_inbound table, and surface a
		// storage failure instead of silently returning an empty list.
		// R3-P2-6：按 ID 跳读——坏行只影响被分配到它的行，其余分配
		// 照常返回；skipped 在回执里点名并单列坏行 ID。
		var rowsByID map[int64]*model.NodeInbound
		rowsByID, skipped, err = h.repo.ListNodeInboundsByIDsSkippingDecryptFailures(directIDs)
		if err != nil {
			respondInternalError(w, "getMyInbounds: ListNodeInboundsByIDs failed", err)
			return
		}
		rows := make([]*model.NodeInbound, 0, len(rowsByID))
		for _, row := range rowsByID {
			rows = append(rows, row)
		}
		sort.Slice(rows, func(i, j int) bool {
			if rows[i].Inx != rows[j].Inx {
				return rows[i].Inx < rows[j].Inx
			}
			return rows[i].ID < rows[j].ID
		})
		// Get node names: one batch load for all distinct nodes
		// (P2-2, PR #21 fix: was one GetNodeByID per distinct
		// node). A failed batch keeps the partial map — names stay
		// empty for unloaded nodes, as the old per-node failures did.
		nodeIDs := make([]int64, 0, len(rows))
		seenNodeIDs := make(map[int64]struct{})
		for _, row := range rows {
			if row.Enabled != 1 || !allowedDirect[row.ID] {
				continue
			}
			if _, ok := seenNodeIDs[row.NodeID]; !ok {
				seenNodeIDs[row.NodeID] = struct{}{}
				nodeIDs = append(nodeIDs, row.NodeID)
			}
		}
		nodes := make(map[int64]string)
		loaded, err := h.repo.ListNodesByIDs(nodeIDs)
		if err != nil {
			log.Printf("getMyInbounds: batch node load failed: %v", err)
		}
		for id, node := range loaded {
			if node != nil {
				nodes[id] = node.Name
			}
		}
		for _, row := range rows {
			if row.Enabled != 1 {
				continue
			}
			if allowedDirect[row.ID] {
				inbounds = append(inbounds, inboundInfo{
					ID:       row.ID,
					Name:     row.Name,
					Protocol: row.Protocol,
					NodeName: nodes[row.NodeID],
				})
			}
		}
		// Fetch relay details for assigned relays
		if len(allowedRelays) > 0 {
			relayRows, err := h.repo.ListNodeInboundRelaysByIDs(relayIDs)
			if err != nil {
				respondInternalError(w, "getMyInbounds: ListNodeInboundRelaysByIDs failed", err)
				return
			}
			for _, rel := range relayRows {
				if inboundID, ok := allowedRelays[rel.ID]; ok {
					relays = append(relays, relayInfo{
						ID:        rel.ID,
						InboundID: inboundID,
						Name:      rel.Name,
					})
				}
			}
		}
	}
	// R3-P2-6：跳过坏行时回执点名密钥问题并单列坏行 ID——其余分配
	// 照常返回。无坏行时回执与旧口径逐字一致。
	myData := map[string]interface{}{
		"userId":   userID,
		"inbounds": inbounds,
		"relays":   relays,
		// K-002：优先签发 token 绑定的 v2 签名；无可用 token 时退回 v1。
		"sig": func() string {
			if sigToken != "" {
				return h.subURLSigForToken(sigToken, userID)
			}
			return h.subURLSig(userID)
		}(),
	}
	myMsg := "操作成功"
	if len(skipped) > 0 {
		myData["decryptFailedInboundIds"] = subscriptionSkippedDecryptIDs(skipped)
		myMsg = subscriptionSkippedDecryptMsg(skipped)
	}
	response.WriteJSON(w, response.R{Code: 0, Msg: myMsg, Data: myData, TS: time.Now().UnixMilli()})
}
