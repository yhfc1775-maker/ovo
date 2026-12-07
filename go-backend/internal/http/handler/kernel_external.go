// NEVER rename the deployed HMAC domain: existing previews and subscription tokens depend on it.
package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/netguard"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// External inbounds are proxy nodes the panel does not deploy (built by a
// script, or on a machine without the agent). They are stored as inbounds
// without a kernel or node; Listen holds the node's public address so relays
// and subscriptions treat them like any other inbound.

// maxImportNodes bounds one import; subscriptions rarely carry more.
// 两个消费面超帽语义刻意不同：手动导入（inboundImport）整单拒绝；
// 订阅源同步截断保留前 500 并以 remoteSyncResult 的 Status/
// Truncated 显式呈现（理由见 remote_source.go 的字段注释）。
const maxImportNodes = 500

// maxSubscriptionBytes bounds a fetched subscription body.
const maxSubscriptionBytes = 5 << 20

// H-15/R-005: SSRF 防护 - 检查 IP 是否为内网/保留地址。
// R2 批1起本函数只是 netguard 的薄封装（判定正本在
// internal/netguard）：段集基底取 agent bypass 集合（含 240/4、
// 192.0.0/24、198.18/15、100::/64，旧手写集合缺 240/4），且
// NAT64/6to4 按内嵌 IPv4 同判、本地 NAT64 整段非公网。新调用方
// 应直接用 netguard.Judge 按自身策略判定，不要再扩散本封装。
func isPrivateIP(ip net.IP) bool {
	return netguard.IsNonPublicIP(ip)
}

// IMP-005：原 validateSubscriptionURL 已删除。该函数是 H-15 时期的订阅 URL
// 校验（DNS 预解析 + 私网判定），早已被 SecureFetch（secure_fetch.go，含逐跳
// 重定向校验、拨号时重解析、元数据硬黑名单）完整取代，但未被生产路径调用，
// 继续保留会误导维护者以为订阅抓取走的是这条通道。SSRF 回归测试见
// secure_fetch_d17_test.go 与本文件的 isPrivateIP 测试。

func isExternalInbound(row *model.NodeInbound) bool {
	return row != nil && row.KernelID == 0
}

// importedProxy returns the stored Mihomo-schema proxy of an imported node,
// or nil for nodes imported before the proxy format (plain ss inbounds).
// C42B-NEW-01: a damaged Extra must not fail silently — the proxy is
// unusable, yet callers that only see nil cannot tell damage from
// "no proxy", and the ENC fallback then reads Settings (always empty on
// imported rows) as not-encrypted. Name the row in the log; callers
// that must fail closed check importedProxyDamaged.
func importedProxy(row *model.NodeInbound) kernel.Proxy {
	if !isExternalInbound(row) || strings.TrimSpace(row.Extra) == "" {
		return nil
	}
	var p kernel.Proxy
	if err := json.Unmarshal([]byte(row.Extra), &p); err != nil {
		log.Printf("importedProxy: inbound %d Extra damaged, proxy unavailable: %v", row.ID, err)
		return nil
	}
	if len(p) == 0 {
		log.Printf("importedProxy: inbound %d Extra holds no proxy, proxy unavailable", row.ID)
		return nil
	}
	return p
}

// importedProxyDamaged reports whether an imported row carries an Extra
// proxy payload that cannot be parsed (or holds no proxy at all): the
// stored proxy is unknown, not absent. Empty Extra is the legitimate
// pre-proxy-format case (plain ss inbounds) and is not damage.
func importedProxyDamaged(row *model.NodeInbound) bool {
	if !isExternalInbound(row) || strings.TrimSpace(row.Extra) == "" {
		return false
	}
	var p kernel.Proxy
	if err := json.Unmarshal([]byte(row.Extra), &p); err != nil || len(p) == 0 {
		return true
	}
	return false
}

type externalImportResult struct {
	Created     []int64  `json:"created"`
	CreatedName []string `json:"createdNames,omitempty"`
	Errors      []string `json:"errors"`
	Warnings    []string `json:"warnings,omitempty"`
}

type inboundImportPreviewNode struct {
	IdentityKey     string      `json:"identityKey"`
	Name            string      `json:"name"`
	Protocol        string      `json:"protocol"`
	Address         string      `json:"address"`
	Port            int         `json:"port"`
	Description     string      `json:"description"`
	Params          [][2]string `json:"params,omitempty"`
	NameTruncated   bool        `json:"nameTruncated,omitempty"`
	NameDuplicated  bool        `json:"nameDuplicated,omitempty"`
	AlreadyImported bool        `json:"alreadyImported,omitempty"`
}

type inboundImportPreviewResult struct {
	Fingerprint string                     `json:"fingerprint"`
	Nodes       []inboundImportPreviewNode `json:"nodes"`
	Errors      []string                   `json:"errors"`
}

// inboundImportPreview parses through the exact same kernel parser as import,
// but performs no writes. URL fetching uses the existing SSRF-safe fetcher.
func (h *Handler) inboundImportPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		Links string `json:"links"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	text := strings.TrimSpace(req.Links)
	if text == "" {
		response.WriteJSON(w, response.ErrDefault("请粘贴分享链接、订阅内容或订阅地址"))
		return
	}
	if isSubscriptionURL(text) {
		body, err := fetchSubscription(r.Context(), text)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault("获取订阅失败："+err.Error()))
			return
		}
		text = body
	}
	nodes, parseErrs := kernel.ParseImport(text)
	if len(nodes) > maxImportNodes {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("一次最多导入 %d 个节点", maxImportNodes)))
		return
	}
	// C-NEW-01：导入预览只消费外部行的名称与身份键（凭据解密后
	// 才可比对），坏行本就无法参与去重——全表解密读遇坏行整单
	// 500 会让导入预览打不开；改走跳读，坏行只跳过并点名，真
	// 正的仓储错误仍 500。
	rows, skipped, err := h.repo.ListNodeInboundsSkippingDecryptFailures()
	if err != nil {
		respondInternalError(w, "inboundImportPreview", err)
		return
	}
	if len(skipped) > 0 {
		log.Printf("inboundImportPreview: skipped %d undecryptable inbound rows: %v", len(skipped), subscriptionSkippedDecryptIDs(skipped))
	}
	usedNames := make(map[string]bool)
	usedIdentities := make(map[string]bool)
	for i := range rows {
		if !isExternalInbound(&rows[i]) {
			continue
		}
		usedNames[strings.ToLower(rows[i].Name)] = true
		usedIdentities[externalRowKey(&rows[i])] = true
	}
	result := inboundImportPreviewResult{
		Fingerprint: h.inboundImportFingerprint(text),
		Nodes:       make([]inboundImportPreviewNode, 0, len(nodes)),
		Errors:      parseErrs,
	}
	seenInput := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		originalName := strings.TrimSpace(node.Name)
		if originalName == "" {
			originalName = net.JoinHostPort(node.Host, strconv.Itoa(node.Port))
		}
		truncated := len([]rune(originalName)) > 100
		name := truncateRunes(originalName, 100)
		identity := externalIdentityKey(node.Host, node.Port, node.Proxy)
		if seenInput[identity] {
			result.Errors = append(result.Errors, fmt.Sprintf("%s：输入中有重复节点，重复项将跳过", originalName))
			continue
		}
		seenInput[identity] = true
		alreadyImported := usedIdentities[identity]
		duplicateName := usedNames[strings.ToLower(name)] && !alreadyImported
		if !alreadyImported {
			name = disambiguateExternalName(name, usedNames)
		}
		usedIdentities[identity] = true
		result.Nodes = append(result.Nodes, inboundImportPreviewNode{
			IdentityKey: identity, Name: name, Protocol: strings.ToLower(node.Proxy.Type()),
			Address: node.Host, Port: node.Port, Description: kernel.DescribeProxy(node.Proxy),
			Params: safeImportPreviewParams(node.Proxy), NameTruncated: truncated,
			NameDuplicated: duplicateName, AlreadyImported: alreadyImported,
		})
	}
	response.WriteJSON(w, response.OK(result))
}

func safeImportPreviewParams(proxy kernel.Proxy) [][2]string {
	allowed := map[string]bool{
		"network": true, "tls": true, "servername": true, "sni": true,
		"flow": true, "alterid": true, "client-fingerprint": true,
		"ws-opts.path": true, "ws-opts.headers.host": true,
		"grpc-opts.grpc-service-name": true, "h2-opts.path": true,
		"xhttp-opts.path": true, "xhttp-opts.mode": true,
		"plugin": true, "obfs": true, "ports": true,
		// AUD-18 (2.1.35 audit): Mieru import preview dropped these
		// three (multiplexing / handshake-mode / mtu) — the frontend
		// preview renders only whitelisted params.
		"multiplexing": true, "handshake-mode": true, "mtu": true,
	}
	params := kernel.ProxyParams(proxy)
	out := make([][2]string, 0, len(params))
	for _, param := range params {
		key := strings.ToLower(param[0])
		if allowed[key] && param[1] != "" {
			out = append(out, param)
		}
	}
	return out
}

// inboundImport creates imported nodes from share links, a base64 / Clash /
// sing-box / Surge subscription body, or a subscription URL to fetch.
func (h *Handler) inboundImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		Links       string            `json:"links"`
		RelayOnly   bool              `json:"relayOnly"`
		Fingerprint string            `json:"previewFingerprint,omitempty"`
		Selected    *[]string         `json:"selected,omitempty"`
		NameChanges map[string]string `json:"nameOverrides,omitempty"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	text := strings.TrimSpace(req.Links)
	if text == "" {
		response.WriteJSON(w, response.ErrDefault("请粘贴分享链接、订阅内容或订阅地址"))
		return
	}
	if strings.TrimSpace(req.Fingerprint) == "" {
		response.WriteJSON(w, response.ErrDefault("请先解析预览后再确认导入"))
		return
	}
	if isSubscriptionURL(text) {
		body, err := fetchSubscription(r.Context(), text)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault("获取订阅失败："+err.Error()))
			return
		}
		text = body
	}
	if !h.matchesInboundImportFingerprint(req.Fingerprint, text) {
		response.WriteJSON(w, response.ErrDefault("订阅内容已变化，请重新解析预览"))
		return
	}
	nodes, parseErrs := kernel.ParseImport(text)
	if len(nodes) > maxImportNodes {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("一次最多导入 %d 个节点", maxImportNodes)))
		return
	}
	if req.Selected != nil {
		selected := make(map[string]bool, len(*req.Selected))
		for _, key := range *req.Selected {
			selected[key] = true
		}
		filtered := make([]kernel.ImportedNode, 0, len(nodes))
		for _, node := range nodes {
			key := externalIdentityKey(node.Host, node.Port, node.Proxy)
			if selected[key] {
				filtered = append(filtered, node)
			}
		}
		nodes = filtered
		if len(nodes) == 0 {
			response.WriteJSON(w, response.ErrDefault("请至少选择一个有效节点"))
			return
		}
	}

	// B4/F-132: 去重快照与逐条创建必须在同一临界区——external 行共用
	// 0 号端口锁。此前快照在锁外、锁仅罩单条 Create，两个并发导入
	// （或导入与编辑/订阅源更新并发）可同时通过去重检查建出重复行
	// （F-003 后 DB 索引不再兜底 external 行，应用层去重是唯一防线）。
	externalMu := repo.AcquirePortAllocLock(0)
	defer repo.ReleasePortAllocLock(externalMu)

	// C-NEW-01：导入去重快照与预览同口径改走跳读——坏行的凭据
	// 解不开、其身份键本就无法参与比对；全表解密读遇坏行整单
	// 500 会让整批导入失败。真正的仓储错误仍 500。
	existing, skipped, err := h.repo.ListNodeInboundsSkippingDecryptFailures()
	if err != nil {
		respondInternalError(w, "inboundImport", err)
		return
	}
	if len(skipped) > 0 {
		log.Printf("inboundImport: skipped %d undecryptable inbound rows: %v", len(skipped), subscriptionSkippedDecryptIDs(skipped))
	}
	seen := make(map[string]bool)
	usedNames := make(map[string]bool)
	for _, row := range existing {
		if isExternalInbound(&row) {
			seen[externalRowKey(&row)] = true
			usedNames[strings.ToLower(row.Name)] = true
		}
	}

	res := externalImportResult{Created: []int64{}, CreatedName: []string{}, Errors: append([]string{}, parseErrs...)}
	now := time.Now().UnixMilli()
	for _, node := range nodes {
		key := externalIdentityKey(node.Host, node.Port, node.Proxy)
		if seen[key] {
			res.Errors = append(res.Errors, fmt.Sprintf("%s：%s 已经导入过", node.Name, externalKey(node.Host, node.Port)))
			continue
		}
		seen[key] = true
		if override := strings.TrimSpace(req.NameChanges[key]); override != "" {
			node.Name = truncateRunes(override, 100)
		}
		row, err := externalRow(node, req.RelayOnly, now)
		if err == nil {
			// 身份不同但名称相同（如同网关不同凭据的无名节点默认名都是
			// host:port）：追加序号后缀消解，避免同名行无法区分。
			requestedName := row.Name
			row.Name = disambiguateExternalName(row.Name, usedNames)
			if row.Name != requestedName {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s：名称重名，已自动命名为 %s", requestedName, row.Name))
			}
			err = markRepoError(h.repo.CreateNodeInbound(&row))
		}
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("%s：%s", node.Name, batchFailureErr(err).Error()))
			continue
		}
		res.Created = append(res.Created, row.ID)
		res.CreatedName = append(res.CreatedName, row.Name)
	}
	if len(res.Created) == 0 {
		msg := "没有导入任何节点"
		if len(res.Errors) > 0 {
			msg += "：" + res.Errors[0]
		}
		response.WriteJSON(w, response.R{Code: -1, Msg: msg, Data: res, TS: now})
		return
	}
	response.WriteJSON(w, response.OK(res))
}

func (h *Handler) inboundImportFingerprint(text string) string {
	mac := hmac.New(sha256.New, []byte(h.jwtSecret))
	_, _ = mac.Write([]byte("flmx-inbound-import-preview-v1\x00"))
	_, _ = mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) matchesInboundImportFingerprint(fingerprint, text string) bool {
	return hmac.Equal([]byte(strings.ToLower(fingerprint)), []byte(h.inboundImportFingerprint(text)))
}

func externalRow(node kernel.ImportedNode, relayOnly bool, now int64) (model.NodeInbound, error) {
	raw, err := json.Marshal(node.Proxy)
	if err != nil {
		return model.NodeInbound{}, err
	}
	return model.NodeInbound{
		Name:        truncateRunes(node.Name, 100),
		Protocol:    kernel.ProxyProtocol(node.Proxy),
		Listen:      node.Host,
		Port:        node.Port,
		ShareHost:   node.Host,
		Extra:       string(raw),
		RelayOnly:   boolToInt(relayOnly),
		Enabled:     1,
		CreatedTime: now,
		UpdatedTime: now,
	}, nil
}

func isSubscriptionURL(text string) bool {
	if strings.ContainsAny(text, " \n\t") {
		return false
	}
	u, err := url.Parse(text)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// fetchSubscription downloads a subscription. The user agent is
// "ovo-panel/1.0" (see secure_fetch.go), not a Clash/Mihomo impersonation
// (IMP-002: the old comment claiming a Mihomo UA was outdated; doc/guide/import.md
// said the same and has been corrected).
func fetchSubscription(ctx context.Context, rawURL string) (string, error) {
	body, _, err := fetchSubscriptionInfo(ctx, rawURL)
	return body, err
}

// fetchSubscriptionInfo is fetchSubscription plus the provider's
// Subscription-Userinfo header (plan traffic and expiry).
func fetchSubscriptionInfo(ctx context.Context, rawURL string) (string, string, error) {
	// R5-B5 D16: 经 SecureFetch 统一硬化（H-15 残余缺口：0.0.0.0 绕过、
	// DNS rebinding TOCTOU、逐跳重定向校验）。
	// 注意：SecureFetch 强制 https；订阅 URL 为 http 时需用户改用 https。
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// R1 顺手项（C 观察 1）：订阅抓取单独传领域上限 maxSubscriptionBytes
	// （5MB，仓库既有同类上限，下方 len 检查同值），在抓取层即截断，
	// 不再先吞 SecureFetch 的 50MB 全局上限。取值依据：订阅内容合法
	// 体积由 maxSubscriptionBytes 定义（导入/同步共用），抓取层与
	// 业务判定同值即不改变任何已接受行为，只提前拒绝。
	body, header, err := secureFetchWithHeaderLimit(ctx, rawURL, maxSubscriptionBytes)
	if err != nil {
		// IMP-007：公网 http 拒绝错误改中文。SecureFetch 内部返回英文
		// "public http not allowed (use https)"，此处在对外透出前翻译，
		// 与中文 UI 保持一致。
		if strings.Contains(err.Error(), "public http not allowed") {
			return "", "", errors.New("公网 http 订阅地址被拒绝，请改用 https 地址")
		}
		return "", "", err
	}
	if len(body) > maxSubscriptionBytes {
		return "", "", errors.New("订阅内容超过 5MB")
	}
	return string(body), truncate(strings.TrimSpace(header.Get("Subscription-Userinfo")), 255), nil
}

// inboundExternalUpdate edits an imported node: its name, address and
// options, and optionally replaces its parameters with a new share link.
func (h *Handler) inboundExternalUpdate(w http.ResponseWriter, r *http.Request) {
	// R2-K2 family closure (B11-001): after the save, the handler
	// awaits applyChainReferrers for kernels chained through this
	// inbound, each with the conditional kernelApplyTimeout bound;
	// arm the write relief.
	extendWriteDeadline(w, kernelApplyWriteDeadline)
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		Host      string `json:"host"`
		Port      int    `json:"port"`
		Method    string `json:"method"`
		Password  string `json:"password"`
		Link      string `json:"link"`
		Remark    string `json:"remark"`
		RelayOnly bool   `json:"relayOnly"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	row, err := h.repo.GetNodeInbound(req.ID)
	if err != nil || row == nil || !isExternalInbound(row) {
		response.WriteJSON(w, response.ErrDefault("导入的节点不存在"))
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len([]rune(name)) > 100 {
		response.WriteJSON(w, response.ErrDefault("名称不能为空，且不超过 100 字"))
		return
	}
	// W3/I-006：与导入面同口径——编辑导入节点时主机名先规范化（剥一个
	// 尾点 FQDN 根点）再校验与落库，不再独家拒绝尾点域名。
	host := kernel.CanonicalShareHostValue(req.Host)
	if err := kernel.ValidateImportHost(host); err != nil {
		response.WriteJSON(w, response.ErrDefault(err.Error()))
		return
	}
	if req.Port < 1 || req.Port > 65535 {
		response.WriteJSON(w, response.ErrDefault("端口不正确"))
		return
	}

	proxy := importedProxy(row)
	if link := strings.TrimSpace(req.Link); link != "" {
		nodes, errs := kernel.ParseImport(link)
		if len(nodes) != 1 {
			msg := "请只粘贴一个节点"
			if len(nodes) == 0 && len(errs) > 0 {
				msg = errs[0]
			}
			response.WriteJSON(w, response.ErrDefault(msg))
			return
		}
		proxy = nodes[0].Proxy
		// The address fields follow the new link unless the user changed them.
		if host == row.Listen && req.Port == row.Port {
			host, req.Port = nodes[0].Host, nodes[0].Port
		}
	}
	// C-P3-2: a damaged row must not fall through to the legacy-SS
	// branch below. The old code treated importedProxy()==nil as
	// "pre-proxy-format plain SS", so filling in a method/password
	// returned code=0 while the row stayed damaged (protocol still
	// vless, Extra still the broken JSON) — a repaired-looking node
	// that still cannot be used. Refuse, naming the node, and point
	// at the real repair: paste a new link (which replaces the
	// damaged Extra) or delete the node. A pasted link above already
	// replaced proxy, so this only fires when no repairing link was
	// given. Fixed wording — no parse detail is echoed.
	if proxy == nil && importedProxyDamaged(row) {
		response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("导入节点「%s」的导入配置已损坏，请重新导入或删除该节点", row.Name)))
		return
	}
	if proxy != nil {
		proxy["server"], proxy["port"] = host, req.Port
		raw, err := json.Marshal(proxy)
		if err != nil {
			respondInternalError(w, "inboundExternalUpdate: encode proxy", err)
			return
		}
		row.Extra = string(raw)
		row.Protocol = kernel.ProxyProtocol(proxy)
		row.Listen, row.Port = host, req.Port
	} else {
		// Nodes imported before the proxy format: plain Shadowsocks.
		method := strings.ToLower(strings.TrimSpace(req.Method))
		if !containsMethod(method) {
			response.WriteJSON(w, response.ErrDefault("不支持的加密方式 "+method))
			return
		}
		if req.Password == "" {
			response.WriteJSON(w, response.ErrDefault("密码不能为空"))
			return
		}
		// R3X-008 保存层补点：本分支绕 Normalize 直写 method/password，
		// 须复用导入期同一 SS2022 密钥校验 helper，否则导入收口只
		// 完成一半（坏 key 可经旧格式编辑面重新写回）。
		if err := kernel.ValidateSS2022Password(method, req.Password); err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		in, err := inboundFromModel(*row)
		if err != nil {
			response.WriteJSON(w, response.ErrDefault(err.Error()))
			return
		}
		in.Listen, in.Port = host, req.Port
		in.Settings.Method, in.Settings.Password = method, req.Password
		if err := applyInboundToModel(in, row); err != nil {
			response.WriteJSON(w, response.Err(-2, err.Error()))
			return
		}
	}
	row.Name = name
	row.ShareHost = host
	row.Remark = strings.TrimSpace(req.Remark)
	row.RelayOnly = boolToInt(req.RelayOnly)
	row.UpdatedTime = time.Now().UnixMilli()
	// IMP-004：修改地址后做去重校验。地址变更不经过导入的 seen 去重表，
	// 之前可以直接改出与另一个导入节点相同的 host:port，违背"同一地址和
	// 端口不会重复导入"的约束。去重口径为身份键（地址+协议+凭据，
	// externalIdentityKey）：同址同端口但凭据不同（如住宅代理按用户名
	// 分会话）是不同节点，允许并存。
	// B4/F-132: 去重检查与保存须与导入路径共用 0 号锁串行，此前无锁：
	// 并发导入可在检查后、保存前建出同 (host,port) 行。
	externalMu := repo.AcquirePortAllocLock(0)
	// R5X-010（R5-C-01）：去重查询失败 fail-closed 中止保存，与
	// R4X-007 remote_source 去重门同口径——旧实现 err 被 `err == nil`
	// 门吞掉后无条件保存，DB 瞬时失败窗口内可改出重复导入行。去重
	// 是本临界区唯一防线，查不了就不写。
	// C-NEW-01：去重读改走跳读——fail-closed 只针对真正的仓储错
	// 误；坏行凭据解不开、其身份键本就无法参与比对，跳过坏行
	// 不削弱去重（与 remote_source 去重重查同口径）。
	rows, skipped, err := h.repo.ListNodeInboundsSkippingDecryptFailures()
	if err != nil {
		repo.ReleasePortAllocLock(externalMu)
		respondInternalError(w, "inboundExternalUpdate", err)
		return
	}
	if len(skipped) > 0 {
		log.Printf("inboundExternalUpdate: skipped %d undecryptable inbound rows: %v", len(skipped), subscriptionSkippedDecryptIDs(skipped))
	}
	key := externalRowKey(row)
	for i := range rows {
		other := &rows[i]
		if other.ID == row.ID || !isExternalInbound(other) {
			continue
		}
		if externalRowKey(other) == key {
			repo.ReleasePortAllocLock(externalMu)
			response.WriteJSON(w, response.ErrDefault(fmt.Sprintf("已存在地址、端口与凭据完全相同的导入节点（%s），不能重复", externalKey(row.Listen, row.Port))))
			return
		}
	}
	if err := h.repo.SaveNodeInbound(row); err != nil {
		repo.ReleasePortAllocLock(externalMu)
		respondInternalError(w, "inboundExternalUpdate", err)
		return
	}
	repo.ReleasePortAllocLock(externalMu)
	// Relay forwards dial the stored address; point them at the new one.
	// X-R4-NEW-01：离线跳过不是失败——不进 problems 前缀，单独成
	// 句标 pending + 排期 30 秒重试。
	problems, retargetSkipped := h.retargetRelays(row)
	pendingReason := ""
	if len(retargetSkipped) > 0 {
		pendingReason = h.skippedNodesPendingReason(retargetSkipped, h.scheduleSkippedNodeRetries(retargetSkipped))
	}
	if len(problems) > 0 {
		msg := "已保存，但部分中转更新失败: " + strings.Join(problems, "；")
		if pendingReason != "" {
			msg += "；" + pendingReason
		}
		response.WriteJSON(w, response.R{Code: 0, Msg: msg, TS: row.UpdatedTime})
		return
	}
	// So do kernels chained through the node.
	if warnings := h.applyChainReferrers(row.ID); len(warnings) > 0 {
		msg := "已保存，但" + strings.Join(warnings, "；")
		if pendingReason != "" {
			msg += "；" + pendingReason
		}
		response.WriteJSON(w, response.R{Code: 0, Msg: msg, TS: row.UpdatedTime})
		return
	}
	if pendingReason != "" {
		response.WriteJSON(w, response.R{Code: 0, Msg: "已保存，" + pendingReason, TS: row.UpdatedTime})
		return
	}
	response.WriteJSON(w, response.OKEmpty())
}

func externalKey(host string, port int) string {
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(port))
}

// externalIdentityKey is the dedupe identity of an imported node:
// address + protocol + credentials + shape. Gateways that multiplex
// exits by credential (residential proxies: same host:port, the
// username's session id picks the exit IP) must import as distinct
// nodes, so the bare host:port key is not enough. W3/I-004: the shape
// leg (kernel.Proxy.IdentityShape — transport / security / SNI /
// Reality / transport discriminators) joins the key: same address and
// credentials behind a different transport or security form are a
// different node, and the old key rejected the second import as a
// duplicate. The credential and shape material is hashed so the key
// never carries secrets; user-facing messages keep using externalKey
// as the display key.
func externalIdentityKey(host string, port int, p kernel.Proxy) string {
	base := externalKey(host, port)
	if p == nil {
		return base
	}
	proto := kernel.ProxyProtocol(p)
	var creds []string
	for _, field := range []string{"cipher", "method", "username", "password", "uuid", "key", "psk", "auth"} {
		if s := proxyCredentialValue(p[field]); s != "" {
			creds = append(creds, s)
		}
	}
	shape := p.IdentityShape()
	sum := sha256.Sum256([]byte(strings.Join(creds, "\x00") + "\x01" + shape))
	return base + "|" + proto + "|" + hex.EncodeToString(sum[:])[:16]
}

func proxyCredentialValue(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(t)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

// externalRowKey is externalIdentityKey for a stored imported row. Rows
// in the proxy format carry their proxy in Extra; pre-format rows are
// plain Shadowsocks inbounds whose method/password live in Settings.
func externalRowKey(row *model.NodeInbound) string {
	if row == nil {
		return ""
	}
	// C-P3-3: a damaged row's proxy is unknown, not absent — the old
	// fallback built an SS identity key from Settings (empty
	// method/password), so a damaged VLESS row, a damaged Trojan row
	// and an empty-credential legacy SS row on the same host:port all
	// produced the identical key and dedupe treated them as one
	// node. Count the stored protocol and a damaged marker into the
	// key so the three no longer collide. The key is only ever
	// compared for equality, and a healthy row's third leg is a hex
	// hash, so the literal "damaged" leg can never collide with one.
	if importedProxyDamaged(row) {
		return externalKey(row.Listen, row.Port) + "|" + row.Protocol + "|damaged"
	}
	if p := importedProxy(row); p != nil {
		return externalIdentityKey(row.Listen, row.Port, p)
	}
	if in, err := inboundFromModel(*row); err == nil {
		p := kernel.Proxy{"type": "ss", "cipher": in.Settings.Method, "password": in.Settings.Password}
		return externalIdentityKey(row.Listen, row.Port, p)
	}
	return externalKey(row.Listen, row.Port)
}

// disambiguateExternalName returns name, or name with a " (2)", " (3)"
// suffix when another imported row already uses it (case-insensitive),
// registering the result in used. The suffix stays inside the 100-rune
// name limit.
func disambiguateExternalName(name string, used map[string]bool) string {
	if !used[strings.ToLower(name)] {
		used[strings.ToLower(name)] = true
		return name
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf(" (%d)", i)
		candidate := truncateRunes(name, 100-len([]rune(suffix))) + suffix
		if !used[strings.ToLower(candidate)] {
			used[strings.ToLower(candidate)] = true
			return candidate
		}
	}
}

func containsMethod(method string) bool {
	for _, m := range kernel.SSMethods() {
		if m == method {
			return true
		}
	}
	return false
}

// retargetRelays updates the remote address of every managed relay forward
// of an inbound after its address changed.
//
// R3-GEN-05 旁注核销（修）：problems 会进成功附注回执
// （inboundExternalUpdate「已保存，但部分中转更新失败: …」）与远程
// 源同步的完整性门摘要，属回面通道——仓储原文不得直拼。此前
// ListInboundRelays／UpdateForward 两处仓储直通未标记、relayTarget
// 的已标记仓储错经 Error() 亦以原文入串。现与批量回执同口径
// （C1-01 batchFailureErr）：直通点先 markRepoError 标明来源，全部
// 失败原因统一经 batchFailureErr 净化（仓储错→通用文案，定型校验
// 与数据面同步错逐字保留）；与 remote_source.go saveErr 支的
// isRepoError 分流同义。problems 的成员资格（计入门）不变。
// X-R4-NEW-01：离线跳过不进 problems（不是失败），随 problems
// 一并回传调用方——调用方须排期 30 秒重试并在回执标 pending。
func (h *Handler) retargetRelays(row *model.NodeInbound) ([]string, []int64) {
	relays, err := h.repo.ListInboundRelays(row.ID)
	if err != nil {
		return []string{batchFailureErr(markRepoError(err)).Error()}, nil
	}
	var problems []string
	var skippedAll []int64
	for _, rel := range relays {
		if !rel.ForwardExists || rel.Managed != 1 {
			continue
		}
		fwd, err := h.getForwardRecord(rel.ForwardID)
		if err != nil || fwd == nil {
			continue
		}
		tunnel, err := h.getTunnelRecord(fwd.TunnelID)
		if err != nil || tunnel == nil {
			continue
		}
		target, err := h.relayTarget(row, tunnel)
		if err != nil {
			problems = append(problems, rel.Name+": "+batchFailureErr(err).Error())
			continue
		}
		if target == fwd.RemoteAddr {
			continue
		}
		// F03: a system retarget must recompute the policy from the new
		// target, or a relay frozen "public" on a public landing that
		// moves to a loopback landing is fail-closed by its own guard.
		// The recompute mirrors the sync funnel's inference, so a
		// loopback/private literal comes out "any".
		policy, perr := h.forwardTargetPolicyForRetarget(fwd, target)
		if perr != nil {
			problems = append(problems, rel.Name+": "+batchFailureErr(markRepoError(perr)).Error())
			continue
		}
		if err := h.repo.UpdateForward(fwd.ID, fwd.Name, fwd.TunnelID, target, fwd.Strategy, time.Now().UnixMilli(),
			fwd.SpeedID, fwd.MaxConn, fwd.IPMaxConn, fwd.IPSpeedID, 0, fwd.ProxyProtocolReceive, fwd.ProxyProtocolSend, policy); err != nil {
			problems = append(problems, rel.Name+": "+batchFailureErr(markRepoError(err)).Error())
			continue
		}
		updated, err := h.getForwardRecord(fwd.ID)
		if err != nil || updated == nil {
			continue
		}
		_, skipped, err := h.syncForwardServicesWithWarnings(updated, "UpdateService", true)
		if err != nil {
			problems = append(problems, rel.Name+": "+batchFailureErr(err).Error())
		}
		// X-R4-NEW-01：硬失败同回跳过集一并收口——跳过节点仍须
		// 排期重试。
		skippedAll = uniqueInt64s(append(skippedAll, skipped...))
	}
	return problems, skippedAll
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}
