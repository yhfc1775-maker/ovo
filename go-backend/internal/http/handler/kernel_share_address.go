package handler

import (
	"net"
	"net/netip"
	"strings"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
)

// Share address resolution (DB-2): an
// inbound's share/subscription address comes from its ShareAddressMode —
// auto (the node's default address), the node's IPv4, the node's IPv6,
// or a custom host (ShareHost). The mode only picks the address source;
// it never changes which inbounds are served or to whom.

func inboundShareMode(row *model.NodeInbound) string {
	mode := strings.TrimSpace(row.ShareAddressMode)
	if (mode == "" || mode == "auto") && strings.TrimSpace(row.ShareHost) != "" {
		return "custom" // Addresses saved before this setting keep their override.
	}
	switch mode {
	case "ipv4", "ipv6", "custom":
		return mode
	default:
		// "" and anything outside the save surface's enum: stored
		// values that bypassed the save validation (backups restored
		// before the import-side whitelist, direct writes) normalize
		// to auto at every read face (R3-E-02) — the raw string must
		// never reach views or the F-A-02 log line, where a crafted
		// mode could forge log entries. Resolution already treated
		// unknown modes as auto, so no endpoint outcome changes.
		return "auto"
	}
}

func nodeShareIP(node *model.Node, ipv6 bool) string {
	if node == nil {
		return ""
	}
	value := node.ServerIPV4.String
	if ipv6 {
		value = node.ServerIPV6.String
	}
	for _, host := range []string{value, node.ServerIP} {
		addr, err := netip.ParseAddr(stripShareHostPort(host))
		if err == nil && addr.Is6() == ipv6 && !addr.Is4In6() {
			return addr.String()
		}
	}
	return ""
}

// stripHostPortOnce strips a single trailing :port from a stored host
// value (R35-FIX-F02): net.SplitHostPort handles "host:port" and
// "[v6]:port"; an unbracketed IPv6 host:port ("2001:db8::1:8080") is
// not a valid host:port pair for SplitHostPort, so the PC-03 reading
// applies — last segment decimal + prefix a valid IP → host:port
// (same reading processServerAddress applies, control_plane.go:2167).
// Anything else passes through with brackets trimmed, like
// stripShareHostPort. A genuine bare IPv6 ending in a decimal group
// is indistinguishable from host:port here; callers must only use
// this where the value is known to possibly carry a port and a port
// will be appended (target construction), never for
// bare-host display or dial-host selection.
func stripHostPortOnce(value string) string {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	if ip := net.ParseIP(value); ip != nil && ip.To4() == nil {
		if idx := strings.LastIndex(value, ":"); idx > 0 {
			if hostPart, portPart := value[:idx], value[idx+1:]; isDecimalPort(portPart) && net.ParseIP(hostPart) != nil {
				return hostPart
			}
		}
	}
	return strings.Trim(value, "[]")
}

// isBareDialHost reports whether host is a single bare host value fit
// to have a port appended: no colon at all (hostname / IPv4), or one
// IP literal (bracketed or bare IPv6, zone included). A value that
// still carries ":port:port" or other multi-colon garbage that is not
// one IP literal is not — it must be refused, not spliced into a dial
// address (R35-FIX-F02).
func isBareDialHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" {
		return false
	}
	if !strings.Contains(host, ":") {
		return true
	}
	_, err := netip.ParseAddr(host)
	return err == nil
}

// stripShareHostPort strips a trailing :port from a stored node address
// (R25-X-01): IsValidNodeAddress explicitly allows host:port — the agent
// install flow uses the panel address with port as the WS target, and
// operators copy the same string into the node address. The share
// renderers need a bare host, so derivation strips the port here instead
// of letting ValidateImportHost reject the whole endpoint. A value that
// is not a host:port pair (bare host, bare IP, bracketed IPv6 without a
// port) passes through unchanged — brackets are still trimmed as before —
// and anything malformed after stripping is still rejected by the
// pull-time guard, which this helper never bypasses.
func stripShareHostPort(value string) string {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return strings.Trim(value, "[]")
}

// stripShareHostPortList strips a trailing :port from each comma-separated
// item of a multi-value host list (R31-L1-E01): a tunnel inIp such as
// "198.51.100.77:8443,2001:db8::1" must be stripped per item —
// stripShareHostPort on the whole string is a no-op because
// net.SplitHostPort fails on the comma. Empty items are preserved as-is
// so the item count/shape of the input is unchanged; a port-only item
// (":8443") strips to "" like the single-value helper.
func stripShareHostPortList(value string) string {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		parts[i] = stripShareHostPort(part)
	}
	return strings.Join(parts, ",")
}

// stripListenAddrPort strips a trailing :port from a node listen address
// (R32-L4-E01 / R32-FIX-F01): operators paste the panel address
// ("203.0.113.7:9999") into TCP/UDPListenAddr, and the consumption
// sites splice "%s:%d" with the service port, so a ported value yields
// "203.0.113.7:9999:443" (too many colons) and the agent bind fails.
// Unlike stripShareHostPort this never trims brackets: the stored
// default "[::]" must pass through unchanged (stripShareHostPort would
// return "::" and rewrite the default's shape), and a bracketed IPv6
// with port ("[2001:db8::1]:9999") strips to its bare host. A value
// that is not a host:port pair (bare host/IP, bare IPv6, "[::]")
// passes through unchanged.
func stripListenAddrPort(value string) string {
	value = strings.TrimSpace(value)
	if host, _, err := net.SplitHostPort(value); err == nil {
		return host
	}
	return value
}

// normalizeShareHost returns the stored form of a share host value:
// whitespace-trimmed, with a single trailing dot removed (B2-01 — the
// FQDN root dot is a legitimate way to write a hostname, and stored
// values carrying it must normalize instead of failing the import
// surface's shape check). Brackets are kept as written; the value is
// canonicalized for validation and rendering by shareHostValue.
func normalizeShareHost(host string) string {
	return strings.TrimSuffix(strings.TrimSpace(host), ".")
}

// shareHostValue is the canonical form a share host is validated and
// rendered with (kernel.CanonicalShareHostValue): brackets stripped
// and a single trailing dot removed (B2-01), the dot strip applied on
// both sides of the bracket strip so [IPv6]. canonicalizes too
// (R3-A-01 — validation and rendering must see the same form). Two
// trailing dots still fail validation, as do underscore labels,
// Unicode IDN and loopback/link-local literals (169.254/16 via the
// netguard hard-deny layer; fe80::/10 via the strict
// PolicyHardDenyOrLoopback rejection of ClassLinkLocal — the share
// surface shares ValidateImportHost's standard, R3X-010 layering)
// — only the single root dot is normalized.
func shareHostValue(host string) string {
	return kernel.CanonicalShareHostValue(host)
}

// isLoopbackShareHost 报告 host 是否为回环 IP 字面量（E-01）：只
// 有字面量 IP 才可能是回环值，主机名 / 空值返回 false。调用方只
// 在 auto 解析的候选值上用它——custom / ipv4 / ipv6 的显式选择
// 不受影响。
func isLoopbackShareHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

func inboundShareAddress(row *model.NodeInbound, node *model.Node) string {
	switch inboundShareMode(row) {
	case "custom":
		return shareHostValue(row.ShareHost)
	case "ipv4":
		return nodeShareIP(node, false)
	case "ipv6":
		return nodeShareIP(node, true)
	default:
		if node == nil {
			return ""
		}
		// E-01：自节点环境的 ServerIP 可登记为 127.0.0.1；回环分享
		// 地址会被订阅构建器按 ValidateImportHost 过滤、订阅 0
		// 节点，所以 auto 解析到回环值时不止步，继续回退到节点
		// 登记的 ServerIPV4 / ServerIPV6。所有候选都是回环时不
		// 编造地址——原样返回回环值，构建器照旧跳过 + 日志，原因
		// 由 subZeroEndpointReason 点名。
		candidates := []string{stripShareHostPort(node.ServerIP), nodeShareIP(node, false), nodeShareIP(node, true)}
		for _, cand := range candidates {
			if cand != "" && !isLoopbackShareHost(cand) {
				return cand
			}
		}
		return firstNonEmpty(candidates...)
	}
}

// validateShareHostValue applies the import surface's host standard
// (kernel.ValidateImportHost) to a share host value: an IP literal or a
// hostname, and nothing carrying URI or line structure characters
// (@ / ? #, whitespace, control characters). The share renderers embed
// the host verbatim — ShareURI splices it into the authority segment
// and SurgeLine into a comma-separated line — so a malformed value
// would rewrite every subscriber's target host (F-A-01/C-01). Every
// ShareHost write surface and the pull-time guard share this check.
// The value is canonicalized first (shareHostValue): a single
// trailing dot is normalized away (B2-01); everything else the import
// standard rejects keeps being rejected.
func validateShareHostValue(host string) error {
	host = shareHostValue(host)
	if host == "" {
		return errText("请填写自定义分享地址")
	}
	return kernel.ValidateImportHost(host)
}

func validateShareAddress(mode, host string, node *model.Node) error {
	switch mode {
	case "auto":
		return nil
	case "custom":
		if err := validateShareHostValue(host); err != nil {
			return err
		}
	case "ipv4", "ipv6":
		if nodeShareIP(node, mode == "ipv6") == "" {
			return errText("节点未设置可用的 " + map[string]string{"ipv4": "IPv4", "ipv6": "IPv6"}[mode] + " 地址")
		}
	default:
		return errText("分享地址类型无效")
	}
	return nil
}
