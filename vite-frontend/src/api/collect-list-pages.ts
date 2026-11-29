import type { ApiResponse } from "./network";

/**
 * Fetch bounded server pages while retaining complete lists for local
 * search, grouping and cross-entity selectors. Never expose a partial
 * success. Lives in its own module (no runtime imports) so it can be
 * unit-tested with plain node:test (AUD-22, 2.1.35 audit).
 */
export async function collectListPages<T extends { id: number }>(
  fetchPage: (current: number, size: number) => Promise<ApiResponse<T[]>>,
): Promise<ApiResponse<T[]>> {
  const size = 200;
  const rows: T[] = [];
  const seen = new Set<number>();

  for (let current = 1; ; current++) {
    const response = await fetchPage(current, size);

    if (response.code !== 0) return response;
    if (!Array.isArray(response.data) || response.data.length > size) {
      return { code: -1, msg: "列表分页响应无效，请刷新后重试", data: [] };
    }
    for (const row of response.data) {
      if (seen.has(row.id)) {
        return { code: -1, msg: "列表在读取期间发生变化，请重试", data: [] };
      }
      seen.add(row.id);
      rows.push(row);
    }
    if (response.data.length < size) return { ...response, data: rows };
  }
}
