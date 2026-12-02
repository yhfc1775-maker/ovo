interface TunnelChainNode {
  nodeId: number;
  protocol?: string;
}

interface TunnelFormInput {
  name: string;
  type: number;
  inNodeId: TunnelChainNode[];
  outNodeId?: TunnelChainNode[];
  chainNodes?: TunnelChainNode[][];
  trafficRatio: number;
  forwardMode?: "agent" | "nftables";
  engine?: string;
  probeTargetHost?: string;
  probeTargetPort?: number;
}

interface TunnelNodeInput {
  id: number;
  name: string;
  status: number;
  forwardMode?: "agent" | "nftables";
  /** IX 专线标记（C-C2-01）：1＝该节点位于只能走非 TLS 传输的 IX 专线链路上。 */
  isIX?: number;
}

// IX 专线禁用的段协议（C-C2-01）：IX 链路传不了 TLS，TLS 系
// （含 TLS 之上的 WS/MWS 封装）一律禁行；tcp/udp/mtcp/kcp/ws/
// mws 不做 TLS 握手，不受限。
const IX_TLS_PROTOCOLS = new Set(["tls", "mtls", "wss", "mwss"]);

// getIXTLSViolation 返回当前表单的 IX 专线违规文案，无违规返回
// null：type-2 隧道任一段节点打了 IX 标记、且任一段协议是 TLS
// 系时违规。type-1 无链路运行时不拦（与后端同口径）。
export const getIXTLSViolation = (
  form: TunnelFormInput,
  nodes: TunnelNodeInput[],
): string | null => {
  if (form.type !== 2) {
    return null;
  }
  const segments = [
    ...(form.inNodeId || []),
    ...(form.outNodeId || []),
    ...(form.chainNodes || []).flat(),
  ].filter((item) => item.nodeId !== -1);
  const ixNode = segments
    .map((item) => nodes.find((n) => n.id === item.nodeId))
    .find((node) => node?.isIX === 1);

  if (!ixNode) {
    return null;
  }
  const bad = segments.find((item) =>
    IX_TLS_PROTOCOLS.has((item.protocol || "tls").toLowerCase()),
  );

  if (!bad) {
    return null;
  }

  return `节点「${ixNode.name}」已标记为 IX 专线，该链路不支持 TLS 加密传输（段协议 ${(bad.protocol || "tls").toLowerCase()}）：请把隧道协议改为 TCP/UDP 等非 TLS 协议，或取消该节点的 IX 专线标记`;
};

const isValidProbeIPv4 = (host: string) => {
  const parts = host.split(".");

  return (
    parts.length === 4 &&
    parts.every((part) => {
      if (!/^\d+$/.test(part)) {
        return false;
      }
      if (part.length > 1 && part.startsWith("0")) {
        return false;
      }

      const value = Number(part);

      return value >= 0 && value <= 255;
    })
  );
};

const isIPv4LikeProbeHost = (host: string) =>
  /^[0-9.]+$/.test(host) && host.includes(".");

const isValidProbeIPv6 = (host: string) => {
  let value = host;

  if (host.startsWith("[") || host.endsWith("]")) {
    if (!host.startsWith("[") || !host.endsWith("]")) {
      return false;
    }
    value = host.slice(1, -1);
  }

  if (!value.includes(":") || value.includes("[") || value.includes("]")) {
    return false;
  }

  try {
    const url = new URL(`http://[${value}]`);

    return url.hostname.length > 0;
  } catch {
    return false;
  }
};

const isSchemeLikeProbeHost = (host: string) => {
  if (isValidProbeIPv6(host)) {
    return false;
  }

  const colonIndex = host.indexOf(":");

  if (colonIndex <= 0) {
    return false;
  }

  return /^[A-Za-z][A-Za-z0-9+.-]*$/.test(host.slice(0, colonIndex));
};

const isValidProbeDomain = (host: string) => {
  if (!host || host.length > 253) {
    return false;
  }

  return host.split(".").every((label) => {
    if (
      !label ||
      label.length > 63 ||
      label.startsWith("-") ||
      label.endsWith("-")
    ) {
      return false;
    }

    return /^[A-Za-z0-9-]+$/.test(label);
  });
};

const isValidProbeTargetHost = (host: string) => {
  if (isValidProbeIPv6(host) || isValidProbeIPv4(host)) {
    return true;
  }
  if (host.includes(":") || isIPv4LikeProbeHost(host)) {
    return false;
  }

  return isValidProbeDomain(host);
};

export const createTunnelFormDefaults = () => {
  return {
    name: "",
    type: 1,
    inNodeId: [],
    outNodeId: [],
    chainNodes: [],
    // C-01（流量审计）：新建隧道计费缺省双向（2）——配额按总量计，
    // 下载须计入；单向（1，仅上传）仍可显式选。
    flow: 2,
    trafficRatio: 1.0,
    forwardMode: "agent",
    engine: "",
    inIp: "",
    ipPreference: "",
    probeTargetHost: "",
    probeTargetPort: 0,
    status: 1,
  };
};

export const validateTunnelForm = (
  form: TunnelFormInput,
  nodes: TunnelNodeInput[],
  isEdit = false,
): Record<string, string> => {
  const errors: Record<string, string> = {};

  if (!form.name.trim()) {
    errors.name = "请输入隧道名称";
  } else if ([...form.name].length > 100) {
    // FT-10：与后端 mutations.go 同口径——非空＋≤100 字符（按 rune 计），
    // 此前前端单方面收紧为 2-50，存量合法名称编辑时未改名也过不了提交。
    errors.name = "隧道名称长度不能超过100个字符";
  }

  if (!form.inNodeId || form.inNodeId.length === 0) {
    errors.inNodeId = "请至少选择一个入口节点";
  } else if (!isEdit) {
    // Only enforce online check for new tunnels. During edit the backend
    // allows existing offline nodes (user may be removing them).
    const offlineInNodes = form.inNodeId.filter((item) => {
      const node = nodes.find((n) => n.id === item.nodeId);

      return node && node.status !== 1;
    });

    if (offlineInNodes.length > 0) {
      errors.inNodeId = "所有入口节点必须在线";
    }
  }

  if (form.trafficRatio < 0 || form.trafficRatio > 100.0) {
    errors.trafficRatio = "流量倍率须不小于 0 且不超过 100，支持小数（如 0.5），0 表示不计费";
  }

  const rawProbeHost = form.probeTargetHost || "";
  const probeHost = rawProbeHost.trim();
  const probePortInput = form.probeTargetPort;
  const probePort = Number(probePortInput ?? 0);
  const hasProbeHostInput = rawProbeHost.length > 0;
  const hasProbePort = probePortInput != null && probePortInput !== 0;

  if (hasProbeHostInput || hasProbePort) {
    if (!probeHost) {
      errors.probeTargetHost = "请输入测试目标 Host";
    } else if (
      probeHost.includes("://") ||
      /[\s/?#]/.test(rawProbeHost) ||
      isSchemeLikeProbeHost(probeHost)
    ) {
      errors.probeTargetHost = "Host 不能包含协议、端口、空格或路径";
    } else if (!isValidProbeTargetHost(probeHost)) {
      errors.probeTargetHost = "测试目标 Host 格式无效";
    }

    if (!Number.isInteger(probePort) || probePort < 1 || probePort > 65535) {
      errors.probeTargetPort = "端口必须是 1-65535";
    }
  }

  if (form.engine === "realm" && form.type !== 1) {
    errors.type = "realm 引擎仅支持端口转发隧道";
  }

  if (form.type === 2) {
    if (form.forwardMode === "nftables") {
      errors.type = "nftables 节点仅支持端口转发";
    }

    if (!form.outNodeId || form.outNodeId.length === 0) {
      errors.outNodeId = "请至少选择一个出口节点";
    } else {
      if (!isEdit) {
        const offlineOutNodes = form.outNodeId.filter((item) => {
          const node = nodes.find((n) => n.id === item.nodeId);

          return node && node.status !== 1;
        });

        if (offlineOutNodes.length > 0) {
          errors.outNodeId = "所有出口节点必须在线";
        }
      }

      const inNodeIds = form.inNodeId.map((item) => item.nodeId);
      const outNodeIds = form.outNodeId.map((item) => item.nodeId);
      const overlap = inNodeIds.filter((id) => outNodeIds.includes(id));

      if (overlap.length > 0) {
        errors.outNodeId = "隧道转发模式下，入口和出口不能有相同节点";
      }
    }
  }

  if (form.forwardMode === "nftables") {
    const nftEntryNodes = (form.inNodeId || []).filter((item) => {
      const node = nodes.find((n) => n.id === item.nodeId);

      return node?.forwardMode === "nftables";
    });

    if (nftEntryNodes.length > 0) {
      if (form.inNodeId.length !== 1) {
        errors.inNodeId = "nftables 节点仅支持单入口隧道";
      }
      if ((form.outNodeId || []).length > 0) {
        errors.outNodeId = "nftables 节点不支持出口节点配置";
      }
    }
  }

  // C-C2-01：IX 专线禁 TLS——与后端同口径，提交即拦。
  const ixViolation = getIXTLSViolation(form, nodes);

  if (ixViolation) {
    errors.protocol = ixViolation;
  }

  return errors;
};

export const getTunnelTypeDisplay = (type: number) => {
  switch (type) {
    case 1:
      return { text: "端口转发", color: "primary" };
    case 2:
      return { text: "隧道转发", color: "secondary" };
    default:
      return { text: "未知", color: "default" };
  }
};

export const getTunnelFlowDisplay = (flow: number) => {
  switch (flow) {
    case 1:
      return "单向计算";
    case 2:
      return "双向计算";
    default:
      return "未知";
  }
};
