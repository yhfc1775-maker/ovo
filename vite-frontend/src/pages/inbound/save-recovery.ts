import { getInboundDecryptFailures, getInboundList } from "@/api";
import { NETWORK_LOST } from "@/api/error-message";

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/**
 * Saving an inbound restarts its kernel. When the browser reaches the panel
 * through that same node, the restart cuts the request before the answer
 * arrives although the change was saved. Ask again once the node is back:
 * true when the inbound's updatedTime moved past prevUpdated.
 */
export async function savedDespiteDrop(
  res: { code: number; msg: string },
  id: number | undefined,
  prevUpdated: number,
): Promise<boolean> {
  if (res.code !== -1 || res.msg !== NETWORK_LOST || !id) {
    return false;
  }
  for (const wait of [2000, 3000, 5000]) {
    await sleep(wait);
    const list = await getInboundList();

    if (list.code === 0) {
      const item = list.data?.find((i) => i.id === id);

      return Boolean(item && item.updatedTime !== prevUpdated);
    }
  }

  return false;
}

export const DROP_NOTICE =
  "已保存。保存时连接中断了，可能是内核重启时你正在用这个节点上网";

/**
 * R4-P2-8: re-record flow confirmation. When the saved row came from the
 * decrypt-failures table, the inbound list itself is fail-closed, so the
 * list-based savedDespiteDrop can never confirm: inbounds stays [] (the
 * page only writes it when the list succeeds) and the list keeps failing
 * while other bad rows remain. A saved re-record makes the row
 * decryptable again — the backend persists the new secrets before
 * restarting the kernel (inboundSave: SaveNodeInbound precedes
 * applyKernel), so by the time the receipt is lost the row has already
 * left the bad table. Absent from /inbound/decrypt-failures therefore
 * means the save landed; still listed after a successful fetch means it
 * did not. Only call this when the row was known-bad before the save
 * (the modal was opened from the bad table); with no bad rows an empty
 * table proves nothing.
 */
export async function rerecordedDespiteDrop(
  res: { code: number; msg: string },
  id: number | undefined,
): Promise<boolean> {
  if (res.code !== -1 || res.msg !== NETWORK_LOST || !id) {
    return false;
  }
  for (const wait of [2000, 3000, 5000]) {
    await sleep(wait);
    const failRes = await getInboundDecryptFailures();

    if (failRes.code === 0) {
      return !(failRes.data ?? []).some((i) => i.id === id);
    }
  }

  return false;
}
