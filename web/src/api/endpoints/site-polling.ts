export const SITE_LIST_IDLE_REFETCH_MS = 60_000;
export const SITE_STATUS_IDLE_REFETCH_MS = 120_000;
export const SITE_BATCH_IDLE_REFETCH_MS = 120_000;

// 后端 /batch-summary 仅在批次结束时写入最近摘要（trigger 为批次来源而非运行状态），
// 因此这里用固定低频后台轮询；手动同步/签到结束后由 SITE_INVALIDATION_QUERY_KEYS 立即失效刷新。
export function siteBatchRefetchInterval(
  idleMs = SITE_BATCH_IDLE_REFETCH_MS,
): number {
  return idleMs;
}
