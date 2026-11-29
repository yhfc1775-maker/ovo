import {
  encryptionSecretMatchesAuth,
  sniOptionalProtocols,
  visionAllowed,
  type InboundForm,
} from "./presets.ts";

export interface InboundFormValidateInput {
  form: InboundForm;
  /** The selected node has the chosen kernel installed. */
  installedKernel: boolean;
  /** The node exposes a usable IPv4 address for sharing. */
  shareV4: boolean;
  /** The node exposes a usable IPv6 address for sharing. */
  shareV6: boolean;
  /** Effective certificate mode (derived from kernelInfo.certModes). */
  certMode: string;
  /** Editing an existing inbound (vs creating one). */
  isEdit: boolean;
}

/**
 * Pure inbound-form validation, extracted from InboundFormModal so it can
 * be unit-tested (AUD-22, 2.1.35 audit). Returns the first error message,
 * or null when the form is valid. Mirrors the backend's rejection
 * conditions so users get a usable message before saving instead of a
 * bare save-time failure.
 */
export function validateInboundForm(input: InboundFormValidateInput): string | null {
  const { form, installedKernel, shareV4, shareV6, certMode, isEdit } = input;
  if (!form.nodeId) return "请选择节点";
  if (!installedKernel) return "该节点还没有安装所选内核";
  if (!form.name.trim()) return "请输入名称";
  // 与后端长度上限对齐（kernel.go：名称 ≤100、分享地址 ≤255）
  if (form.name.trim().length > 100) return "名称不能超过 100 个字符";
  if (form.shareHost.trim().length > 255)
    return "分享地址不能超过 255 个字符";
  if (form.shareAddressMode === "custom" && !form.shareHost.trim())
    return "请填写自定义分享地址";
  if (form.shareAddressMode === "ipv4" && !shareV4)
    return "节点未设置可用的 IPv4 地址";
  if (form.shareAddressMode === "ipv6" && !shareV6)
    return "节点未设置可用的 IPv6 地址";
  if (form.port.trim()) {
    const port = Number(form.port);

    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      return "端口必须在 1-65535 之间";
    }
  }
  // AUD-17 (2.1.35 audit): Mieru MTU 只在保存时被后端拒（范围
  // 1280-1500，仅 UDP 生效），且非数字经 Number() 得 NaN、JSON
  // 成 null，后端按 MTU==0 补默认 1400 静默丢弃。前端先拦。
  if (form.protocol === "mieru" && form.mieruMtu.trim()) {
    const mtu = Number(form.mieruMtu);

    if (!Number.isInteger(mtu) || mtu < 1280 || mtu > 1500) {
      return "MTU 必须为 1280-1500 的整数（仅 UDP 生效），留空为默认 1400";
    }
  }
  // 空闲超时：仅 Xray 内核；-1（不限）、0–86400 秒的整数，留空或填 0 为默认 300 秒。
  // -1 是“不限”哨兵值（后端 Normalize 接受，渲染为 365 天）；0 是合法的清除值（后端 Normalize 接受 0=清除），前后端同一口径（148-P3-1）。
  // 非 Xray 入站的存量值不在此拒绝：保存时自动清 0（见 toPayload，148-P3-2）。
  if (form.connIdleSeconds.trim()) {
    const v = Number(form.connIdleSeconds);

    if (!Number.isInteger(v) || v < -1 || v > 86400) {
      return "空闲超时须为 -1（不限）、0（默认）或 1–86400 秒的整数，留空或填 0 为默认 300 秒";
    }
  }
  if (
    form.securityType === "tls" &&
    !form.sni.trim() &&
    !sniOptionalProtocols.includes(form.protocol)
  ) {
    return "TLS 需要填写域名";
  }
  if (form.securityType === "tls" && certMode === "acme") {
    if (!form.sni.trim()) return "自动申请证书需要填写解析到该节点的域名";
    const needKey = !(isEdit && form.acmeDnsSet);

    if (form.acmeDns === "cloudflare" && needKey && !form.acmeDnsKey.trim()) {
      return "请填写 Cloudflare API Token";
    }
    if (
      form.acmeDns === "alidns" &&
      needKey &&
      (!form.acmeDnsKey.trim() || !form.acmeDnsSecret.trim())
    ) {
      return "请填写阿里云 AccessKey ID 和 Secret";
    }
  }
  if (form.protocol === "hysteria2" && form.portHopping.trim()) {
    const m = form.portHopping.trim().match(/^(\d+)\s*[-:]\s*(\d+)$/);

    if (
      !m ||
      Number(m[1]) < 1024 ||
      Number(m[2]) > 65535 ||
      Number(m[1]) >= Number(m[2])
    ) {
      return "端口跳跃格式为 起始-结束（1024-65535），例如 20000-30000";
    }

    // 与后端及 doc/guide/nodes.md 口径一致：跳跃范围不能包含入站端口本身
    if (form.port.trim()) {
      const selfPort = Number(form.port);

      if (
        Number.isInteger(selfPort) &&
        selfPort >= Number(m[1]) &&
        selfPort <= Number(m[2])
      ) {
        return "端口跳跃范围不能包含入站端口本身";
      }
    }
  }
  if (form.securityType === "tls" && certMode === "file") {
    if (!form.certFile.trim() || !form.keyFile.trim()) {
      return "请填写证书和私钥在节点上的路径";
    }
  }
  if (form.extra.trim()) {
    try {
      const parsed = JSON.parse(form.extra);

      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        return "高级配置必须是 JSON 对象";
      }
    } catch {
      return "高级配置不是合法的 JSON";
    }
  }
  // F-L3-01：Vision 仅 VLESS + TCP + TLS/Reality 安全层（或开启 VLESS
  // 加密）可用。编辑既有 Vision 入站改了传输/安全层后，开关随
  // visionAllowed 转假而隐藏、flowVision 状态仍在——保存前在此显式
  // 拦下并点名，不许把 flow 从 payload 里静默省略（后端 Normalize
  // 同口径拒绝兜底）。
  if (
    form.protocol === "vless" &&
    form.flowVision &&
    !visionAllowed(form)
  ) {
    return "当前传输/安全组合不支持 XTLS Vision 流控（仅 VLESS + TCP + TLS/Reality 安全层，或开启 VLESS 加密时可用）：请改回 TCP + TLS/Reality、开启 VLESS 加密，或关闭 Vision 流控";
  }
  // IRL-4：ENC 密钥长度与认证方式不匹配时后端必拒（x25519=32 字节 /
  // mlkem768=64 字节 seed），前端同口径先拦并指自救路径，免得用户
  // 只在保存后吃一个无从下手的报错。留空不拦（后端自动生成/回填）。
  if (
    form.encryptionEnabled &&
    form.encryptionSecret.trim() &&
    !encryptionSecretMatchesAuth(
      form.encryptionAuth,
      form.encryptionSecret,
    )
  ) {
    return "ENC 密钥长度与所选认证方式不匹配（X25519 需 32 字节、ML-KEM-768 需 64 字节的 base64url 密钥）：请点密钥框旁的「重新生成」换一把新密钥";
  }

  return null;
}
