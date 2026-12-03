// R4-P2-3：订阅面坏行（入站服务端密钥无法用当前密钥解密）的点名接线。
//
// 后端跳读坏行后，回执在 code 0 的 Msg 里点名密钥问题、并在 data 顶层
// 单列 decryptFailedInboundIds；但前端此前根本不读——Msg 在 code 0
// 时直接丢弃、decryptFailedInboundIds 在 getSubscriptions 的分页解包
// 里被丢掉。面板上只剩含坏行的订阅节点数变 0，更糟的是原因行还会误
// 报"所选入站均不存在"：后端 subSourcesGone 只看跳读后的行，订阅选
// 中的入站全是坏行时解析出的 ID 为空、判真——入站明明存在，只是密钥
// 解不开。
//
// 本文件只做呈现层纠正，不动后端接口与回执结构：横幅点名坏行 ID，原
// 因行在回执有坏行且正报"所选入站均不存在"时显示密钥提示。
// 注意：列表视图的 inboundIds 是按跳读后的行解析的（坏行 ID 已被滤
// 掉），"我的订阅"视图根本不带入站 ID，前端无法再按订阅精确归属坏
// 行——故按回执级坏行 ID 点名（横幅与原因行同文案，可供核对）；订阅
// 选中的是已删除入站、而坏行在同页其他订阅里时，原因行也会显示密钥
// 提示，以横幅所列 ID 为准核对。

/** 后端 subZeroEndpointReason 在源全缺时报的"均不存在"原因。 */
export const SOURCES_GONE_ZERO_ENDPOINT_REASON =
  "所选入站均不存在，拉取为空";

/** 后端 subMeteringStatus 在源全缺时报的"均不存在"原因。 */
export const SOURCES_GONE_METERING_REASON = "所选入站均不存在，流量不计量";

/** 坏行 ID 的点名格式：#1、#2。 */
export function formatDecryptFailedInboundIds(ids: number[]): string {
  return ids.map((id) => `#${id}`).join("、");
}

/**
 * R4-P2-3：坏行密钥提示（人话）。管理员页指去入站页坏行表删除或重
 * 录；用户页（"我的订阅"/"我的入站"）请联系管理员处理。
 */
export function decryptFailedInboundMessage(
  ids: number[],
  audience: "admin" | "user",
): string {
  const named = formatDecryptFailedInboundIds(ids);
  return audience === "admin"
    ? `入站 ${named} 服务端密钥无法用当前密钥解密，请去入站页坏行表删除或重录`
    : `入站 ${named} 服务端密钥无法用当前密钥解密，请联系管理员去入站页坏行表删除或重录`;
}

/**
 * R4-P2-3：纠正"所选入站均不存在"误报。reason 不是该句、或回执无
 * 坏行时原样返回（无坏行时页面与原来一致）；否则显示密钥提示。
 */
export function correctSourcesGoneReason(
  reason: string | undefined,
  failedIds: number[],
  audience: "admin" | "user",
): string | undefined {
  if (!reason || failedIds.length === 0) return reason;
  if (
    reason !== SOURCES_GONE_ZERO_ENDPOINT_REASON &&
    reason !== SOURCES_GONE_METERING_REASON
  ) {
    return reason;
  }
  return decryptFailedInboundMessage(failedIds, audience);
}
