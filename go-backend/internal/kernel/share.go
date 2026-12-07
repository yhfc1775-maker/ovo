package kernel

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Endpoint is one address a client can reach an inbound at: the landing node
// itself, or the entry of a relay forward in front of it.
type Endpoint struct {
	Name    string
	Host    string
	Port    int
	Inbound Inbound
	// Direct marks the landing node's own address; only direct endpoints
	// carry the Hysteria2 port-hopping range (relays forward one port).
	Direct bool
	// Proxy is set for imported nodes; it replaces Inbound when rendering.
	Proxy Proxy
	// Original is the name before ApplySubOptions renamed it.
	Original string
	// ChainRole is ChainRoleLanding / ChainRoleRelay when the subscription
	// chains proxies (set by ApplySubOptions).
	ChainRole string
	// SourceID is the remote source an imported node comes from (0 for
	// none).
	SourceID int64
	// RelayID identifies which relay this endpoint belongs to (0 = direct).
	RelayID int64
	// CompanionOf is set when a share subscription's direct SS endpoint
	// was retargeted to a metering companion inbound: Inbound then holds
	// the companion, and CompanionOf keeps the origin inbound's id (the
	// id assignments and filters are written against).
	CompanionOf int64
	// PostQuantumReality marks a VLESS+Reality endpoint whose hosting
	// Xray kernel supports the X25519MLKEM768 Reality key exchange
	// (25.5.16+). It is computed at endpoint assembly time from the
	// hosting kernel's installed version; only the Mihomo renderer
	// consumes it (support-x25519mlkem768 in reality-opts).
	PostQuantumReality bool
}

// hopRange is the port-hopping range clients may use for this endpoint.
func (e Endpoint) hopRange() (int, int) {
	if !e.Direct || e.Inbound.Protocol != ProtocolHysteria2 {
		return 0, 0
	}
	return e.Inbound.HopRange()
}

const (
	FormatBase64  = "base64"
	FormatClash   = "clash"
	FormatSingbox = "singbox"
	FormatSurge   = "surge"
	// FormatStash is a Clash profile for Stash: its rule sets are YAML,
	// since only Mihomo reads .mrs, and it leaves out Mihomo-only settings.
	FormatStash = "stash"
)

func (e Endpoint) selfSigned() bool {
	return e.Inbound.Security.Type == SecurityTLS && e.Inbound.Security.CertMode == CertModeSelf
}

// warnSkipCertVerifyRender logs the D-2 downgrade warning for a render
// path that emits a skip-verification flag (R18-R2-C2-01): share links,
// Clash YAML, Surge / Loon / QX lines. Before this fix only the two
// sing-box JSON paths warned, so doc/guide/nodes.md:127's "每次渲染…
// 都会打一条警告" was false for the other sites. The warning names the
// artefact, the rendered flag verbatim, and the target address;
// rendering itself is unchanged (warn-only — refusing to render is
// scheduled for the next major version, per D-2 decision (b)).
// NOTE: count-only callers (sub_count.go) run the same renderers, so
// a warning may also fire while counting a subscription — same as the
// two sing-box sites since d51d91da. Loon/QX renders of panel inbounds
// additionally pass through the Clash intermediate (endpointProxy),
// so those emit the Clash warning too; both name the same target.
func warnSkipCertVerifyRender(format, renderedFlag, name, target, targetKind string) {
	log.Printf("kernel: WARNING %s「%s」拨向%s目标 %s，渲染 %s：跳过 TLS 证书校验，目标真实性不受验证，路径上的中间人可冒充目标（下个大版本将改为拒绝渲染；建议给目标入站换可信证书或改用 Xray 内核）",
		format, name, targetKind, target, renderedFlag)
}

func hostPort(host string, port int) string {
	return net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
}

// ShareURI renders the de-facto standard share link (v2rayN / Shadowrocket /
// NekoBox style) for an endpoint.
func ShareURI(e Endpoint) (string, bool) {
	if e.Proxy == nil && e.Inbound.Protocol == ProtocolMieru {
		e.Proxy = mieruClientProxy(e)
		return proxyURI(e)
	}
	if e.Proxy != nil {
		return proxyURI(e)
	}
	in := e.Inbound
	switch in.Protocol {
	case ProtocolVLESS, ProtocolTrojan:
		// C-P2-1: a VLESS row with no UUID (or a Trojan row with no
		// password) has no usable credential — that is the shape a
		// damaged imported row renders as (its stored proxy is
		// unparsable, so Inbound carries empty Settings). Refuse
		// the link instead of emitting a dead one
		// (vless://@host:port?... with an empty UUID); ok=false is
		// the typed fail-closed signal — ShareURI has no error
		// return, and its consumers (Subscription base64,
		// sub_count) already skip ok=false endpoints. A healthy
		// VLESS/Trojan inbound always carries its credential, so
		// this cannot misfire on a usable node.
		if in.Protocol == ProtocolVLESS && strings.TrimSpace(in.Settings.UUID) == "" {
			return "", false
		}
		// C42R2-NEW-01: Trojan used a bare == "" check while VLESS
		// used TrimSpace — a whitespace-only password (" ") slipped
		// through here and rendered a dead link. Same TrimSpace
		// treatment as VLESS.
		if in.Protocol == ProtocolTrojan && strings.TrimSpace(in.Settings.Password) == "" {
			return "", false
		}
		q := url.Values{}
		q.Set("type", in.Transport.Type)
		q.Set("security", in.Security.Type)
		if in.Protocol == ProtocolVLESS {
			enc, err := in.Settings.EncryptionString()
			if err != nil {
				return "", false
			}
			q.Set("encryption", enc)
			if in.Settings.Flow != "" {
				q.Set("flow", in.Settings.Flow)
			}
		}
		addTransportQuery(q, in.Transport)
		addSecurityQuery(q, e)
		user := in.Settings.UUID
		if in.Protocol == ProtocolTrojan {
			user = url.PathEscape(in.Settings.Password)
		}
		return fmt.Sprintf("%s://%s@%s?%s#%s", in.Protocol, user, hostPort(e.Host, e.Port),
			q.Encode(), url.PathEscape(e.Name)), true
	case ProtocolVMess:
		v := map[string]interface{}{
			"v": "2", "ps": e.Name, "add": strings.Trim(e.Host, "[]"), "port": strconv.Itoa(e.Port),
			"id": in.Settings.UUID, "aid": "0", "scy": "auto", "net": in.Transport.Type,
			"type": "none", "host": in.Transport.Host, "path": in.Transport.Path, "tls": "",
		}
		if in.Transport.Type == TransportGRPC {
			v["path"] = in.Transport.ServiceName
			v["type"] = "gun"
		}
		if in.Security.Type == SecurityTLS {
			v["tls"] = "tls"
			v["sni"] = in.Security.SNI
			v["fp"] = in.Security.Fingerprint
			if len(in.Security.ALPN) > 0 {
				v["alpn"] = strings.Join(in.Security.ALPN, ",")
			}
			if e.selfSigned() {
				// R18-R2-C2-01：VMess 分享链接同样渲染跳过校验，须警告。
				warnSkipCertVerifyRender("VMess 分享链接", "allowInsecure=1", e.Name, hostPort(e.Host, e.Port), "自签")
				v["allowInsecure"] = "1"
			}
		}
		b, _ := json.Marshal(v)
		return "vmess://" + base64.StdEncoding.EncodeToString(b), true
	case ProtocolShadowsocks:
		// GATE-F1：自建入站密码经 Normalize 恒为 Std 形态，此处同
		// helper 兜底直写存量（合法单段归一、其余原样，绝不略过）。
		ssPW := NormalizedSS2022Password(in.Settings.Method, in.Settings.Password)
		userinfo := base64.RawURLEncoding.EncodeToString([]byte(in.Settings.Method + ":" + ssPW))
		if SS2022KeyLen(in.Settings.Method) > 0 {
			// SIP022: 2022 ciphers use percent-encoded plain userinfo.
			userinfo = url.QueryEscape(in.Settings.Method) + ":" + url.QueryEscape(ssPW)
		}
		query := ""
		if in.Security.Type == SecurityShadowTLS {
			// SIP002 plugin parameter, as understood by Shadowrocket / NekoBox.
			query = "?plugin=" + url.QueryEscape(fmt.Sprintf("shadow-tls;host=%s;password=%s;version=3",
				in.Security.SNI, in.Security.ShadowTLSPassword))
		}
		return fmt.Sprintf("ss://%s@%s%s#%s", userinfo, hostPort(e.Host, e.Port), query, url.PathEscape(e.Name)), true
	case ProtocolHysteria2:
		q := url.Values{}
		q.Set("sni", in.Security.SNI)
		if e.selfSigned() {
			// R18-R2-C2-01：Hysteria2 分享链接同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("Hysteria2 分享链接", "insecure=1", e.Name, hostPort(e.Host, e.Port), "自签")
			q.Set("insecure", "1")
		}
		if lo, hi := e.hopRange(); lo > 0 {
			q.Set("mport", fmt.Sprintf("%d-%d", lo, hi)) // v2rayN / NekoBox convention
		}
		return fmt.Sprintf("hysteria2://%s@%s/?%s#%s", url.PathEscape(in.Settings.Password), hostPort(e.Host, e.Port),
			q.Encode(), url.PathEscape(e.Name)), true
	case ProtocolTUIC:
		q := url.Values{}
		q.Set("congestion_control", "bbr")
		q.Set("alpn", "h3")
		q.Set("sni", in.Security.SNI)
		q.Set("udp_relay_mode", "native")
		if e.selfSigned() {
			// R18-R2-C2-01：TUIC 分享链接同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("TUIC 分享链接", "allow_insecure=1", e.Name, hostPort(e.Host, e.Port), "自签")
			q.Set("allow_insecure", "1")
		}
		return fmt.Sprintf("tuic://%s:%s@%s?%s#%s", in.Settings.UUID, url.PathEscape(in.Settings.Password),
			hostPort(e.Host, e.Port), q.Encode(), url.PathEscape(e.Name)), true
	case ProtocolNaive:
		// naive+https://user:pass@host:port (NekoBox / v2rayN); sni only when
		// connecting by address (e.g. through a relay).
		q := ""
		if strings.Trim(e.Host, "[]") != in.Security.SNI {
			q = "?sni=" + url.QueryEscape(in.Security.SNI)
		}
		return fmt.Sprintf("naive+https://%s:%s@%s%s#%s", url.PathEscape(in.Settings.Username), url.PathEscape(in.Settings.Password),
			hostPort(e.Host, e.Port), q, url.PathEscape(e.Name)), true
	case ProtocolAnyTLS:
		q := url.Values{}
		q.Set("sni", in.Security.SNI)
		if e.selfSigned() {
			// R18-R2-C2-01：AnyTLS 分享链接同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("AnyTLS 分享链接", "insecure=1、allowInsecure=1", e.Name, hostPort(e.Host, e.Port), "自签")
			q.Set("insecure", "1")
			q.Set("allowInsecure", "1")
		}
		return fmt.Sprintf("anytls://%s@%s/?%s#%s", url.PathEscape(in.Settings.Password), hostPort(e.Host, e.Port),
			q.Encode(), url.PathEscape(e.Name)), true
	}
	// Protocols without a standard share link end here.
	return "", false
}

func addTransportQuery(q url.Values, t Transport) {
	switch t.Type {
	case TransportWS:
		q.Set("path", t.Path)
		if t.Host != "" {
			q.Set("host", t.Host)
		}
	case TransportXHTTP:
		q.Set("path", t.Path)
		q.Set("mode", canonicalXHTTPMode(t.Mode))
		if t.Host != "" {
			q.Set("host", t.Host)
		}
	case TransportGRPC:
		q.Set("serviceName", t.ServiceName)
		q.Set("mode", "gun")
	}
}

func addSecurityQuery(q url.Values, e Endpoint) {
	sec := e.Inbound.Security
	switch sec.Type {
	case SecurityReality:
		q.Set("sni", sec.SNI)
		q.Set("fp", sec.Fingerprint)
		q.Set("pbk", sec.RealityPublicKey)
		if len(sec.RealityShortIDs) > 0 {
			q.Set("sid", sec.RealityShortIDs[0])
		}
	case SecurityTLS:
		q.Set("sni", sec.SNI)
		q.Set("fp", sec.Fingerprint)
		if len(sec.ALPN) > 0 {
			q.Set("alpn", strings.Join(sec.ALPN, ","))
		}
		if e.selfSigned() {
			// R18-R2-C2-01：VLESS/Trojan 分享链接同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("VLESS/Trojan 分享链接", "allowInsecure=1", e.Name, hostPort(e.Host, e.Port), "自签")
			q.Set("allowInsecure", "1")
		}
	}
}

// ClashProxy renders a Mihomo-schema proxy entry, as consumed by Stash
// and Shadowrocket. XHTTP is rendered with xhttp-opts (Mihomo ≥1.19
// supports it; the same shape proxy_produce emits for imported nodes).
// The clash format itself goes through clashProxyMihomo.
func ClashProxy(e Endpoint) (yamlNode, bool) {
	return clashProxy(e, false)
}

// clashProxyMihomo renders a proxy entry for the clash format, whose
// consumers are Mihomo-core clients (Clash Verge, Mihomo Party, FlClash
// and similar).
func clashProxyMihomo(e Endpoint) (yamlNode, bool) {
	return clashProxy(e, true)
}

func clashProxy(e Endpoint, mihomo bool) (yamlNode, bool) {
	if e.Proxy == nil && e.Inbound.Protocol == ProtocolMieru {
		e.Proxy = mieruClientProxy(e)
		return proxyClashFor(e, mihomo)
	}
	if e.Proxy != nil {
		// Imported nodes split by format too (R10-01): the clash
		// format applies the Mihomo acceptance gate inside
		// proxyClashFor; Stash/Shadowrocket keep the shared render.
		return proxyClashFor(e, mihomo)
	}
	in := e.Inbound
	if in.Protocol == ProtocolNaive {
		// Mihomo has no NaïveProxy client.
		return nil, false
	}
	switch in.Protocol {
	case ProtocolHysteria2, ProtocolTUIC, ProtocolAnyTLS:
		return clashQUICFamily(e), true
	}
	p := yamlNode{
		{"name", e.Name},
		{"type", map[string]string{ProtocolShadowsocks: "ss"}[in.Protocol]},
		{"server", strings.Trim(e.Host, "[]")},
		{"port", e.Port},
		{"udp", true},
	}
	if p[1].Value == "" {
		p[1].Value = in.Protocol
	}
	switch in.Protocol {
	case ProtocolVLESS:
		p = append(p, yamlField{"uuid", in.Settings.UUID})
		if in.Settings.Flow != "" {
			p = append(p, yamlField{"flow", in.Settings.Flow})
		}
		if in.Settings.EncryptionEnabled() {
			enc, err := in.Settings.EncryptionString()
			if err != nil {
				return nil, false
			}
			p = append(p, yamlField{"encryption", enc})
		}
	case ProtocolVMess:
		p = append(p, yamlField{"uuid", in.Settings.UUID}, yamlField{"alterId", 0}, yamlField{"cipher", "auto"})
	case ProtocolTrojan:
		p = append(p, yamlField{"password", in.Settings.Password})
	case ProtocolShadowsocks:
		// GATE-F1：同 ShareURI 口径，合法 SS2022 key 规范化输出；
		// Clash 面多段按段归一（见 proxyClash 同注）。
		p = append(p, yamlField{"cipher", in.Settings.Method},
			yamlField{"password", NormalizedSS2022PasswordSegments(in.Settings.Method, in.Settings.Password)})
		if in.Security.Type == SecurityShadowTLS {
			p[4].Value = false // UDP is not carried through ShadowTLS
			p = append(p,
				yamlField{"client-fingerprint", in.Security.Fingerprint},
				yamlField{"plugin", "shadow-tls"},
				yamlField{"plugin-opts", yamlNode{
					{"host", in.Security.SNI},
					{"password", in.Security.ShadowTLSPassword},
					{"version", 3},
				}})
		}
		return p, true
	default:
		return nil, false
	}

	p = append(p, yamlField{"network", in.Transport.Type})
	switch in.Transport.Type {
	case TransportWS:
		ws := yamlNode{{"path", in.Transport.Path}}
		if in.Transport.Host != "" {
			ws = append(ws, yamlField{"headers", yamlNode{{"Host", in.Transport.Host}}})
		}
		p = append(p, yamlField{"ws-opts", ws})
	case TransportGRPC:
		p = append(p, yamlField{"grpc-opts", yamlNode{{"grpc-service-name", in.Transport.ServiceName}}})
	case TransportXHTTP:
		xo := yamlNode{{"path", in.Transport.Path}}
		if in.Transport.Host != "" {
			xo = append(xo, yamlField{"host", in.Transport.Host})
		}
		if in.Transport.Mode != "" {
			xo = append(xo, yamlField{"mode", canonicalXHTTPMode(in.Transport.Mode)})
		}
		p = append(p, yamlField{"xhttp-opts", xo})
	}

	sec := in.Security
	if sec.Type != SecurityNone {
		if in.Protocol != ProtocolTrojan {
			p = append(p, yamlField{"tls", true})
		}
		sniKey := "servername"
		if in.Protocol == ProtocolTrojan {
			sniKey = "sni"
		}
		p = append(p, yamlField{sniKey, sec.SNI}, yamlField{"client-fingerprint", sec.Fingerprint})
		if len(sec.ALPN) > 0 {
			p = append(p, yamlField{"alpn", sec.ALPN})
		}
		if sec.Type == SecurityReality {
			ro := yamlNode{{"public-key", sec.RealityPublicKey}}
			if len(sec.RealityShortIDs) > 0 {
				ro = append(ro, yamlField{"short-id", sec.RealityShortIDs[0]})
			}
			if in.Protocol == ProtocolVLESS && e.PostQuantumReality {
				ro = append(ro, yamlField{"support-x25519mlkem768", true})
			}
			p = append(p, yamlField{"reality-opts", ro})
		}
		if e.selfSigned() {
			// R18-R2-C2-01：Clash 配置同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("Clash 配置", "skip-cert-verify: true", e.Name, hostPort(e.Host, e.Port), "自签")
			p = append(p, yamlField{"skip-cert-verify", true})
		}
	}
	return p, true
}

// IsNaiveEndpoint reports whether an endpoint is a Naive node, whether
// it is a panel inbound or an imported proxy.
func IsNaiveEndpoint(e Endpoint) bool {
	if e.Proxy != nil {
		return e.Proxy.Type() == "naive"
	}
	return e.Inbound.Protocol == ProtocolNaive
}

// SingboxOutbounds renders the sing-box client outbounds (1.11+ schema) for
// an endpoint. The first one carries the endpoint's tag; ShadowTLS adds a
// second outbound the first detours through.
func SingboxOutbounds(e Endpoint) ([]map[string]interface{}, bool) {
	return singboxOutbounds(e, false)
}

// singboxOutbounds is SingboxOutbounds; the snell flag gates imported
// Snell nodes, which only sing-box 1.14+ can dial. Naive is not gated
// here (legacy callers without a version context keep the pre-R9X-005
// behavior); version-aware callers use singboxOutboundsWith.
func singboxOutbounds(e Endpoint, snell bool) ([]map[string]interface{}, bool) {
	return singboxOutboundsWith(e, snell, true)
}

// singboxOutboundsWith is singboxOutbounds with the Naive gate: naive
// includes Naive endpoints (built inbounds and imported nodes) only for
// sing-box 1.13+ — before that the naive outbound type does not exist
// and one such node would reject the whole profile/config (R9X-005).
func singboxOutboundsWith(e Endpoint, snell, naive bool) ([]map[string]interface{}, bool) {
	if !naive && IsNaiveEndpoint(e) {
		return nil, false
	}
	if e.Proxy != nil {
		if e.Proxy.Type() == "snell" && !snell {
			// sing-box before 1.14 has no Snell client and would
			// reject the whole profile.
			return nil, false
		}
		return proxySingbox(e)
	}
	in := e.Inbound
	if in.Settings.EncryptionEnabled() {
		// sing-box 不支持 VLESS 加密（官方 changelog 与字段文档均无），跳过而非
		// 渲染出缺 encryption 的坏节点。
		return nil, false
	}
	o, ok := singboxOutbound(e)
	if !ok {
		return nil, false
	}
	if in.Protocol == ProtocolShadowsocks && in.Security.Type == SecurityShadowTLS {
		stlsTag := e.Name + " (shadowtls)"
		o["detour"] = stlsTag
		return []map[string]interface{}{o, {
			"type":        "shadowtls",
			"tag":         stlsTag,
			"server":      strings.Trim(e.Host, "[]"),
			"server_port": e.Port,
			"version":     3,
			"password":    in.Security.ShadowTLSPassword,
			"tls": map[string]interface{}{
				"enabled":     true,
				"server_name": in.Security.SNI,
				"utls":        map[string]interface{}{"enabled": true, "fingerprint": in.Security.Fingerprint},
			},
		}}, true
	}
	return []map[string]interface{}{o}, true
}

func singboxOutbound(e Endpoint) (map[string]interface{}, bool) {
	in := e.Inbound
	if in.Transport.Type == TransportXHTTP {
		return nil, false
	}
	o := map[string]interface{}{
		"tag":         e.Name,
		"server":      strings.Trim(e.Host, "[]"),
		"server_port": e.Port,
	}
	switch in.Protocol {
	case ProtocolVLESS:
		o["type"] = "vless"
		o["uuid"] = in.Settings.UUID
		if in.Settings.Flow != "" {
			o["flow"] = in.Settings.Flow
		}
	case ProtocolVMess:
		o["type"] = "vmess"
		o["uuid"] = in.Settings.UUID
		o["security"] = "auto"
	case ProtocolTrojan:
		o["type"] = "trojan"
		o["password"] = in.Settings.Password
	case ProtocolShadowsocks:
		o["type"] = "shadowsocks"
		o["method"] = in.Settings.Method
		// GATE-F1：合法单段归一、其余原样——自建面既有行为恒渲染，
		// 不引入导入节点面的略过语义（计数口径亦不变）。
		// R10X-015（X-E-01）：改经 Segments 逐段归一；自建 SS 服务端
		// 两落点维持单段 helper；对一切可达输入
		// （Normalize 单段限定）Segments ≡ 单段形、行为逐字不变，
		// 多段仅在直调渲染函数时逐段归一（坏段仍由 helper 原样
		// 返回、恒渲染口径不变）。
		o["password"] = NormalizedSS2022PasswordSegments(in.Settings.Method, in.Settings.Password)
		if in.Security.Type == SecurityShadowTLS {
			// The shadowtls outbound dials the server; this one has no address.
			delete(o, "server")
			delete(o, "server_port")
		}
		return o, true
	case ProtocolHysteria2:
		o["type"] = "hysteria2"
		o["password"] = in.Settings.Password
		if lo, hi := e.hopRange(); lo > 0 {
			// server_ports replaces server_port; every port in it reaches the inbound.
			delete(o, "server_port")
			o["server_ports"] = []string{fmt.Sprintf("%d:%d", lo, hi)}
			o["hop_interval"] = "30s"
		}
	case ProtocolTUIC:
		o["type"] = "tuic"
		o["uuid"] = in.Settings.UUID
		o["password"] = in.Settings.Password
		o["congestion_control"] = "bbr"
		o["udp_relay_mode"] = "native"
	case ProtocolAnyTLS:
		o["type"] = "anytls"
		o["password"] = in.Settings.Password
	case ProtocolNaive:
		// sing-box 1.13+ (builds with the cronet-based naive outbound).
		o["type"] = "naive"
		o["username"] = in.Settings.Username
		o["password"] = in.Settings.Password
	default:
		return nil, false
	}

	switch in.Transport.Type {
	case TransportWS:
		t := map[string]interface{}{"type": "ws", "path": in.Transport.Path}
		if in.Transport.Host != "" {
			t["headers"] = map[string]interface{}{"Host": in.Transport.Host}
		}
		o["transport"] = t
	case TransportGRPC:
		o["transport"] = map[string]interface{}{"type": "grpc", "service_name": in.Transport.ServiceName}
	}

	sec := in.Security
	if sec.Type != SecurityNone {
		tls := map[string]interface{}{
			"enabled":     true,
			"server_name": sec.SNI,
		}
		// uTLS only applies to TCP; sing-box rejects it on QUIC outbounds,
		// and naive uses Chromium's own TLS stack.
		if in.Network() != "udp" && in.Protocol != ProtocolNaive && sec.Fingerprint != "" {
			tls["utls"] = map[string]interface{}{"enabled": true, "fingerprint": sec.Fingerprint}
		}
		if len(sec.ALPN) > 0 {
			tls["alpn"] = sec.ALPN
		}
		if sec.Type == SecurityReality {
			r := map[string]interface{}{"enabled": true, "public_key": sec.RealityPublicKey}
			if len(sec.RealityShortIDs) > 0 {
				r["short_id"] = sec.RealityShortIDs[0]
			}
			tls["reality"] = r
		}
		if e.selfSigned() {
			// R18-C2-01 (D-2, warn-only): sing-box 出站 TLS 没有
			// pinnedPeerCertSha256 这类服务端证书钉选字段，自签目标
			// 只能以跳过证书校验的方式拨通。以下渲染一字不改
			// （既有自签链路不断）；拒绝渲染（fail-closed）列入
			// 下个大版本。每次渲染都打一条警告，让降级可见而非静默。
			log.Printf("kernel: WARNING sing-box 出站「%s」拨向自签目标 %s，渲染 tls.insecure=true：跳过 TLS 证书校验，目标真实性不受验证，路径上的中间人可冒充目标（下个大版本将改为拒绝渲染；建议给目标入站换可信证书或改用 Xray 内核）", e.Name, hostPort(e.Host, e.Port))
			tls["insecure"] = true
		}
		o["tls"] = tls
	}
	return o, true
}

// SurgeLine renders a Surge [Proxy] line. VLESS (Reality, XHTTP, gRPC, WS,
// TLS, Encryption) requires Surge iOS 6.0.0+ / Mac 6.12.0+.
func SurgeLine(e Endpoint) (string, bool) {
	if e.Proxy != nil {
		return proxySurge(e)
	}
	in := e.Inbound
	if in.Protocol != ProtocolVLESS && (in.Security.Type == SecurityReality || in.Transport.Type == TransportGRPC || in.Transport.Type == TransportXHTTP) {
		return "", false
	}
	// F-081: 行式格式（逗号分字段、首个等号分键值）里全部用户可控值与
	// proxySurge 同口径过 surgeEscape，否则凭据含逗号时字段错位。
	// 名称仍用含 = 的旧替换器（名称出现在 " = " 分隔符之前，口径不同）。
	// R18-B5-02：名称里的 \r 同样劈行（值转义器早有 \r，此处补齐）。
	name := strings.NewReplacer(",", " ", "=", " ", "\n", " ", "\r", " ").Replace(e.Name)
	// host 同为用户可控值（分享地址），与凭据同口径过 surgeEscape 作
	// 纵深防御（F-A-01/C-01）：合法主机名/IP 不含逗号与换行，转义对
	// 它们是恒等变换；坏值则退化为空格分隔，不再劈字段或注入新行。
	host := surgeEscape(strings.Trim(e.Host, "[]"))
	parts := []string{}
	shadowTLS := func() []string {
		if in.Security.Type != SecurityShadowTLS {
			return nil
		}
		return []string{"shadow-tls-password=" + surgeEscape(in.Security.ShadowTLSPassword),
			"shadow-tls-sni=" + surgeEscape(in.Security.SNI), "shadow-tls-version=3"}
	}
	tlsTail := func() []string {
		t := []string{"sni=" + surgeEscape(in.Security.SNI)}
		if e.selfSigned() {
			// R18-R2-C2-01：Surge 行同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("Surge 配置行", "skip-cert-verify=true", e.Name, hostPort(e.Host, e.Port), "自签")
			t = append(t, "skip-cert-verify=true")
		}
		return t
	}
	switch in.Protocol {
	case ProtocolShadowsocks:
		parts = append(parts, "ss", host, strconv.Itoa(e.Port),
			"encrypt-method="+in.Settings.Method,
			"password="+surgeEscape(NormalizedSS2022Password(in.Settings.Method, in.Settings.Password)))
		if in.Security.Type == SecurityShadowTLS {
			parts = append(parts, shadowTLS()...)
		} else {
			parts = append(parts, "udp-relay=true")
		}
		return name + " = " + strings.Join(parts, ", "), true
	case ProtocolHysteria2:
		parts = append(parts, "hysteria2", host, strconv.Itoa(e.Port), "password="+surgeEscape(in.Settings.Password))
		if lo, hi := e.hopRange(); lo > 0 {
			parts = append(parts, fmt.Sprintf("port-hopping=\"%d-%d\"", lo, hi), "port-hopping-interval=30")
		}
		return name + " = " + strings.Join(append(parts, tlsTail()...), ", "), true
	case ProtocolTUIC:
		parts = append(parts, "tuic-v5", host, strconv.Itoa(e.Port), "password="+surgeEscape(in.Settings.Password),
			"uuid="+surgeEscape(in.Settings.UUID), "alpn=h3")
		return name + " = " + strings.Join(append(parts, tlsTail()...), ", "), true
	case ProtocolAnyTLS:
		parts = append(parts, "anytls", host, strconv.Itoa(e.Port), "password="+surgeEscape(in.Settings.Password))
		return name + " = " + strings.Join(append(parts, tlsTail()...), ", "), true
	case ProtocolVLESS:
		parts = append(parts, "vless", host, strconv.Itoa(e.Port), "username="+surgeEscape(in.Settings.UUID))
		if in.Settings.Flow != "" {
			parts = append(parts, "flow="+surgeEscape(in.Settings.Flow))
		}
		if enc, err := in.Settings.EncryptionString(); err != nil {
			return "", false
		} else if enc != "none" {
			parts = append(parts, "encryption="+surgeEscape(enc))
		}
		switch in.Security.Type {
		case SecurityReality:
			if in.Security.SNI != "" {
				parts = append(parts, "sni="+surgeEscape(in.Security.SNI))
			}
			parts = append(parts, "reality-public-key="+surgeEscape(in.Security.RealityPublicKey))
			if len(in.Security.RealityShortIDs) > 0 && in.Security.RealityShortIDs[0] != "" {
				parts = append(parts, "reality-short-id="+surgeEscape(in.Security.RealityShortIDs[0]))
			}
		case SecurityTLS:
			parts = append(parts, "tls=true")
			if in.Security.SNI != "" {
				parts = append(parts, "sni="+surgeEscape(in.Security.SNI))
			}
			if e.selfSigned() {
				parts = append(parts, "skip-cert-verify=true")
			}
			if len(in.Security.ALPN) > 0 {
				parts = append(parts, "alpn="+strings.Join(in.Security.ALPN, ","))
			}
		}
		switch in.Transport.Type {
		case TransportTCP:
		case TransportWS:
			parts = append(parts, "ws=true", "ws-path="+surgeEscape(firstNonEmptyString(in.Transport.Path, "/")))
			if in.Transport.Host != "" {
				parts = append(parts, "ws-headers=Host:"+surgeEscape(in.Transport.Host))
			}
		case TransportGRPC:
			if in.Security.Type == SecurityNone {
				return "", false
			}
			parts = append(parts, "grpc=true")
			if in.Transport.ServiceName != "" {
				parts = append(parts, "grpc-service-name="+surgeEscape(in.Transport.ServiceName))
			}
		case TransportXHTTP:
			parts = append(parts, "xhttp=true", "xhttp-path="+surgeEscape(firstNonEmptyString(in.Transport.Path, "/")))
			if in.Transport.Host != "" {
				parts = append(parts, "xhttp-host="+surgeEscape(in.Transport.Host))
			}
			if in.Transport.Mode != "" && in.Transport.Mode != defaultXHTTPMode {
				parts = append(parts, "xhttp-mode="+surgeEscape(in.Transport.Mode))
			}
		default:
			return "", false
		}
		return name + " = " + strings.Join(parts, ", "), true
	case ProtocolVMess:
		parts = append(parts, "vmess", host, strconv.Itoa(e.Port), "username="+surgeEscape(in.Settings.UUID), "vmess-aead=true")
	case ProtocolTrojan:
		parts = append(parts, "trojan", host, strconv.Itoa(e.Port), "password="+surgeEscape(in.Settings.Password))
	default:
		return "", false
	}
	if in.Transport.Type == TransportWS {
		parts = append(parts, "ws=true", "ws-path="+surgeEscape(in.Transport.Path))
		if in.Transport.Host != "" {
			parts = append(parts, "ws-headers=Host:"+surgeEscape(in.Transport.Host))
		}
	}
	if in.Security.Type == SecurityTLS {
		if in.Protocol == ProtocolVMess {
			parts = append(parts, "tls=true")
		}
		parts = append(parts, "sni="+surgeEscape(in.Security.SNI))
		if e.selfSigned() {
			// R18-R2-C2-01：Surge 行同样渲染跳过校验，须警告。
			warnSkipCertVerifyRender("Surge 配置行", "skip-cert-verify=true", e.Name, hostPort(e.Host, e.Port), "自签")
			parts = append(parts, "skip-cert-verify=true")
		}
	}
	return name + " = " + strings.Join(parts, ", "), true
}

var singboxUAVersion = regexp.MustCompile(`sing-box[ /]v?(\d+)\.(\d+)`)

// SingboxClientHasSnell reports whether a client UA names sing-box 1.14 or
// later, e.g. "SFA (sing-box 1.14.3; language zh_CN)". An unparseable UA
// returns false (fail-closed: old clients never receive Snell nodes).
func SingboxClientHasSnell(ua string) bool {
	return singboxClientAtLeast(ua, 14)
}

// SingboxClientHasNaive reports whether a client UA names sing-box 1.13
// or later — the first release with the naive outbound. An unparseable
// UA returns false (fail-closed: old clients never receive Naive nodes,
// R9X-005 连带格).
func SingboxClientHasNaive(ua string) bool {
	return singboxClientAtLeast(ua, 13)
}

func singboxClientAtLeast(ua string, minor int) bool {
	m := singboxUAVersion.FindStringSubmatch(strings.ToLower(ua))
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	return major > 1 || (major == 1 && mi >= minor)
}

// FormatForUserAgent picks a subscription format from the client's UA.
func FormatForUserAgent(ua string) string {
	ua = strings.ToLower(ua)
	switch {
	case strings.Contains(ua, "shadowrocket"):
		return FormatShadowrocket
	case strings.Contains(ua, "loon"):
		return FormatLoon
	case strings.Contains(ua, "quantumult"):
		return FormatQX
	case strings.Contains(ua, "sing-box") || strings.Contains(ua, "singbox") || strings.Contains(ua, "sfa") || strings.Contains(ua, "sfi") || strings.Contains(ua, "sfm"):
		return FormatSingbox
	case strings.Contains(ua, "stash"):
		return FormatStash
	case strings.Contains(ua, "clash") || strings.Contains(ua, "mihomo") || strings.Contains(ua, "meta"):
		return FormatClash
	case strings.Contains(ua, "surge") || strings.Contains(ua, "surfboard") || strings.Contains(ua, "egern"):
		// Surfboard 与 Egern 消费 Surge 格式配置。
		return FormatSurge
	}
	return FormatBase64
}

// Subscription renders every supported endpoint in the requested format and
// returns the body with its content type.
func Subscription(format string, endpoints []Endpoint, opts SubOptions) (string, string, error) {
	// Stash 读 Mihomo 模板：自己没选时沿用 Mihomo 的模板，但模板里有
	// 只有 Mihomo 能读的 .mrs 规则集时不沿用，改走内置渲染。
	if format == FormatStash && strings.TrimSpace(opts.Templates[TemplateStash]) == "" {
		if tpl := opts.Templates[TemplateClash]; strings.TrimSpace(tpl) != "" && !clashTemplateUsesMRS(tpl) {
			opts.Templates = mergeTemplates(opts.Templates, TemplateStash, tpl)
		}
	}
	if slot := templateFor(format); slot != "" && strings.TrimSpace(opts.Templates[slot]) != "" {
		tpl, kind := opts.Templates[slot], TemplateKindOf(slot)
		endpoints = uniqueNamesExcept(withNotices(ApplySubOptions(endpoints, opts), opts), templateTakenNames(kind, tpl))
		body, err := templateProfile(slot, tpl, endpoints, opts)
		if err != nil {
			return "", "", fmt.Errorf("订阅模板出错：%v", err)
		}
		contentType := map[string]string{TemplateClash: "text/yaml; charset=utf-8",
			TemplateSingbox: "application/json; charset=utf-8", TemplateSurge: "text/plain; charset=utf-8"}[kind]
		return body, contentType, nil
	}
	endpoints = uniqueNames(withNotices(ApplySubOptions(endpoints, opts), opts))
	switch format {
	case FormatBase64:
		lines := make([]string, 0, len(endpoints))
		for _, e := range endpoints {
			if uri, ok := ShareURI(e); ok {
				lines = append(lines, uri)
			}
		}
		return base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n"))), "text/plain; charset=utf-8", nil
	case FormatClash:
		return clashProfile(endpoints, opts, false), "text/yaml; charset=utf-8", nil
	case FormatStash:
		return clashProfile(endpoints, opts, true), "text/yaml; charset=utf-8", nil
	case FormatShadowrocket:
		return shadowrocketProfile(endpoints), "text/yaml; charset=utf-8", nil
	case FormatLoon:
		return loonList(endpoints, opts), "text/plain; charset=utf-8", nil
	case FormatQX:
		return qxList(endpoints, opts), "text/plain; charset=utf-8", nil
	case FormatSingbox:
		body, err := singboxProfile(endpoints, opts)
		return body, "application/json; charset=utf-8", err
	case FormatSurge:
		lines := []string{"[Proxy]"}
		names := []string{}
		for _, e := range endpoints {
			if line, ok := SurgeLine(e); ok {
				lines = append(lines, line)
				names = append(names, strings.SplitN(line, " = ", 2)[0])
			}
		}
		lines = append(lines, "", "[Proxy Group]")
		if len(names) > 0 {
			lines = append(lines, "节点选择 = select, "+strings.Join(names, ", "))
		} else {
			lines = append(lines, "节点选择 = select, DIRECT")
		}
		lines = append(append(append(lines, "", "[Rule]"), "GEOIP,LAN,DIRECT", "FINAL,节点选择"), "")
		return strings.Join(lines, "\n"), "text/plain; charset=utf-8", nil
	}
	return "", "", fmt.Errorf("不支持的订阅格式 %s", format)
}

// stash writes rule sets as YAML and leaves out the Mihomo-only DNS and
// sniffer settings. The clash format (stash=false) renders through
// clashProxyMihomo, Stash through ClashProxy — the difference is the
// imported-node format gate inside proxyClashFor (R10-01).
func clashProfile(endpoints []Endpoint, opts SubOptions, stash bool) string {
	render := ClashProxy
	if !stash {
		render = clashProxyMihomo
	}
	proxies := []interface{}{}
	names := []interface{}{}
	for _, e := range endpoints {
		if p, ok := render(e); ok {
			proxies = append(proxies, p)
			names = append(names, e.Name)
		}
	}
	selectList := append([]interface{}{"自动选择"}, names...)
	autoList := names
	if len(names) == 0 {
		selectList = []interface{}{"DIRECT"}
		autoList = []interface{}{"DIRECT"}
	}
	profile := yamlNode{
		{"mixed-port", 7890},
		{"allow-lan", false},
		{"mode", "rule"},
		{"log-level", "warning"},
	}
	profile = append(profile,
		yamlField{"proxies", proxies},
		yamlField{"proxy-groups", []interface{}{
			yamlNode{{"name", "节点选择"}, {"type", "select"}, {"proxies", selectList}},
			yamlNode{{"name", "自动选择"}, {"type", "url-test"}, {"url", "https://www.gstatic.com/generate_204"},
				{"interval", 300}, {"proxies", autoList}},
		}},
	)
	profile = append(profile, yamlField{"rules", []interface{}{"GEOIP,LAN,DIRECT,no-resolve", "MATCH,节点选择"}})
	return marshalYAML(profile)
}

func singboxProfile(endpoints []Endpoint, opts SubOptions) (string, error) {
	outbounds := []interface{}{}
	names := []interface{}{}
	for _, e := range endpoints {
		if obs, ok := singboxOutboundsWith(e, opts.SingboxSnell, opts.SingboxNaive); ok {
			for _, o := range obs {
				outbounds = append(outbounds, o)
			}
			names = append(names, e.Name)
		}
	}
	selectList := append([]interface{}{"自动选择"}, names...)
	autoList := names
	if len(names) == 0 {
		selectList = []interface{}{"direct"}
		autoList = []interface{}{"direct"}
	}
	groups := []interface{}{
		map[string]interface{}{"type": "selector", "tag": "节点选择", "outbounds": selectList},
		map[string]interface{}{"type": "urltest", "tag": "自动选择", "outbounds": autoList,
			"url": "https://www.gstatic.com/generate_204", "interval": "5m"},
	}
	allOutbounds := append(append(groups, outbounds...), map[string]interface{}{"type": "direct", "tag": "direct"})
	dedupeSingboxCompanionTags(allOutbounds, nil)
	cfg := map[string]interface{}{
		"log": map[string]interface{}{"level": "warn"},
		"inbounds": []interface{}{
			map[string]interface{}{"type": "tun", "tag": "tun-in", "address": []string{"172.19.0.1/30", "fdfe:dcba:9876::1/126"},
				"auto_route": true, "strict_route": true},
			map[string]interface{}{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": 2080},
		},
		"outbounds": allOutbounds,
		"route": map[string]interface{}{
			"auto_detect_interface": true,
			"final":                 "节点选择",
			"rules": []interface{}{
				map[string]interface{}{"action": "sniff"},
				map[string]interface{}{"protocol": "dns", "action": "hijack-dns"},
				map[string]interface{}{"ip_is_private": true, "outbound": "direct"},
			},
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}

// dedupeSingboxCompanionTags repairs ShadowTLS companion tags that
// collide in an assembled sing-box profile (RR4-C2-02). The companion
// tag is derived from the node's name at render time ("X (shadowtls)"),
// outside every name dedupe, so a node literally named "X (shadowtls)"
// — or a template tag of that name — puts two outbounds under one tag
// and sing-box rejects the whole profile. Only the derived companion
// moves, with the same " #N" suffix algorithm as uniqueNamesExcept
// (pre-existing names never move), and the inner outbound's detour
// follows the rename. taken holds names occupied outside outbounds
// (a template's endpoint tags), which a companion must not take
// either.
func dedupeSingboxCompanionTags(outbounds []interface{}, taken map[string]bool) {
	count := map[string]int{}
	for _, o := range outbounds {
		if m, ok := o.(map[string]interface{}); ok {
			if tag, _ := m["tag"].(string); tag != "" {
				count[tag]++
			}
		}
	}
	for tag := range taken {
		count[tag]++
	}
	for _, o := range outbounds {
		m, ok := o.(map[string]interface{})
		if !ok || m["type"] != "shadowtls" {
			continue
		}
		tag, _ := m["tag"].(string)
		if tag == "" || count[tag] <= 1 {
			continue
		}
		name := tag
		for k := 2; count[name] > 0; k++ {
			name = fmt.Sprintf("%s #%d", tag, k)
		}
		for _, o2 := range outbounds {
			if m2, ok := o2.(map[string]interface{}); ok && m2["detour"] == tag {
				m2["detour"] = name
			}
		}
		m["tag"] = name
		count[tag]--
		count[name] = 1
	}
}

// uniqueNames suffixes duplicate endpoint names; Clash proxy names and
// sing-box tags must be unique or the whole profile is rejected.
func uniqueNames(endpoints []Endpoint) []Endpoint {
	out := make([]Endpoint, len(endpoints))
	seen := map[string]bool{"节点选择": true, "自动选择": true, "direct": true, "DIRECT": true, "REJECT": true}
	for i, e := range endpoints {
		base := strings.TrimSpace(e.Name)
		if base == "" {
			base = fmt.Sprintf("node-%d", i+1)
		}
		name := base
		for n := 2; seen[name]; n++ {
			name = fmt.Sprintf("%s #%d", base, n)
		}
		seen[name] = true
		e.Name = name
		out[i] = e
	}
	return out
}

// uniqueNamesExcept suffixes duplicate names and names in taken (the group
// names of a subscription template, which node names must not shadow).
func uniqueNamesExcept(endpoints []Endpoint, taken []string) []Endpoint {
	out := make([]Endpoint, len(endpoints))
	seen := map[string]bool{"direct": true, "DIRECT": true, "REJECT": true}
	for _, n := range taken {
		seen[n] = true
	}
	for i, e := range endpoints {
		base := strings.TrimSpace(e.Name)
		if base == "" {
			base = fmt.Sprintf("node-%d", i+1)
		}
		name := base
		for n := 2; seen[name]; n++ {
			name = fmt.Sprintf("%s #%d", base, n)
		}
		seen[name] = true
		e.Name = name
		out[i] = e
	}
	return out
}

func clashQUICFamily(e Endpoint) yamlNode {
	in := e.Inbound
	p := yamlNode{
		{"name", e.Name},
		{"type", in.Protocol},
		{"server", strings.Trim(e.Host, "[]")},
		{"port", e.Port},
		{"udp", true},
	}
	switch in.Protocol {
	case ProtocolHysteria2:
		p = append(p, yamlField{"password", in.Settings.Password}, yamlField{"alpn", []string{"h3"}})
		if lo, hi := e.hopRange(); lo > 0 {
			p = append(p, yamlField{"ports", fmt.Sprintf("%d-%d", lo, hi)}, yamlField{"hop-interval", 30})
		}
	case ProtocolTUIC:
		p = append(p,
			yamlField{"uuid", in.Settings.UUID},
			yamlField{"password", in.Settings.Password},
			yamlField{"alpn", []string{"h3"}},
			yamlField{"congestion-controller", "bbr"},
			yamlField{"udp-relay-mode", "native"})
	case ProtocolAnyTLS:
		p = append(p, yamlField{"password", in.Settings.Password}, yamlField{"client-fingerprint", in.Security.Fingerprint})
	}
	p = append(p, yamlField{"sni", in.Security.SNI})
	if e.selfSigned() {
		// R18-R2-C2-01：Clash QUIC 族配置同样渲染跳过校验，须警告。
		warnSkipCertVerifyRender("Clash 配置", "skip-cert-verify: true", e.Name, hostPort(e.Host, e.Port), "自签")
		p = append(p, yamlField{"skip-cert-verify", true})
	}
	return p
}

func mieruClientProxy(e Endpoint) Proxy {
	s := e.Inbound.Settings
	tr := "TCP"
	if e.Inbound.Transport.Type == TransportUDP {
		tr = "UDP"
	}
	p := Proxy{"type": "mieru", "server": e.Host, "port": e.Port, "transport": tr, "username": s.Username, "password": s.Password, "udp": true}
	p.set("multiplexing", s.MieruMultiplexing)
	if s.MieruHandshakeMode != "" && s.MieruHandshakeMode != MieruHandshakeStandard {
		p["handshake-mode"] = s.MieruHandshakeMode
	}
	p.set("mtu", s.MTU)
	return p
}
