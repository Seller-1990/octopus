export const SITE_LIST_IDLE_REFETCH_MS = 60_000;
export const SITE_STATUS_IDLE_REFETCH_MS = 120_000;
export const SITE_BATCH_ACTIVE_REFETCH_MS = 10_000;
export const SITE_BATCH_IDLE_REFETCH_MS = 120_000;

export type SiteBatchActivity = {
  trigger?: string;
  canceled?: boolean;
  finished_at?: string | null;
} | null | undefined;

export function isSiteBatchActive(summary: SiteBatchActivity): boolean {
  if (!summary) return false;
  if (summary.canceled) return false;
  const trigger = summary.trigger?.toLowerCase();
  if (trigger === "running" || trigger === "pending") return true;
  return Boolean(summary.finished_at) === false;
}

export function siteBatchRefetchInterval(
  summary: SiteBatchActivity,
  activeMs = SITE_BATCH_ACTIVE_REFETCH_MS,
  idleMs = SITE_BATCH_IDLE_REFETCH_MS,
): number {
  return isSiteBatchActive(summary) ? activeMs : idleMs;
}
