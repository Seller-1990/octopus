import type {
  SiteHealthTriage,
  SyncPreview,
  SyncPreviewAccount,
  SyncPreviewTotals,
  SyncWriteMode,
  TriageAccount,
  TriageCategory,
  TriageGroup,
  TriageSuggestedAction,
} from '@/api/endpoints/site-ops';

export const TRIAGE_CATEGORY_ORDER: readonly TriageCategory[] = [
  'unauthorized',
  'risk_control',
  'rate_limited',
  'network_timeout',
  'upstream_error',
];

export const TRIAGE_SUGGESTED_ACTIONS: readonly TriageSuggestedAction[] = [
  'reauth_or_retry',
  'switch_proxy_or_cooldown',
  'respect_retry_after',
  'retry_subset',
  'inspect_and_retry',
];

export const TRIAGE_CATEGORY_ACTION: Record<TriageCategory, TriageSuggestedAction> = {
  unauthorized: 'reauth_or_retry',
  risk_control: 'switch_proxy_or_cooldown',
  rate_limited: 'respect_retry_after',
  network_timeout: 'retry_subset',
  upstream_error: 'inspect_and_retry',
};

export type TriageTone = 'danger' | 'warning' | 'info' | 'neutral';

export const TRIAGE_CATEGORY_TONE: Record<TriageCategory, TriageTone> = {
  unauthorized: 'danger',
  risk_control: 'warning',
  rate_limited: 'warning',
  network_timeout: 'info',
  upstream_error: 'neutral',
};

export const SITE_OPS_STATUS_RUNNING_REFETCH_MS = 3_000;

export function siteOpsStatusRefetchInterval(
  running: boolean | undefined,
): number | false {
  return running ? SITE_OPS_STATUS_RUNNING_REFETCH_MS : false;
}

export function triageCategoryOrder(category: TriageCategory): number {
  const index = TRIAGE_CATEGORY_ORDER.indexOf(category);
  return index === -1 ? TRIAGE_CATEGORY_ORDER.length : index;
}

export function normalizeTriageGroups(groups: readonly TriageGroup[]): TriageGroup[] {
  return groups
    .map((group) => ({
      ...group,
      count: group.accounts.length > 0 ? group.accounts.length : Math.max(0, group.count),
    }))
    .sort((left, right) => triageCategoryOrder(left.category) - triageCategoryOrder(right.category));
}

export function collectTriageAccountIds(groups: readonly TriageGroup[]): number[] {
  return Array.from(
    new Set(groups.flatMap((group) => group.accounts.map((account) => account.account_id))),
  );
}

export function triageActionI18nKey(action: TriageSuggestedAction): string {
  return `siteOps.triage.action.${action}`;
}

export function triageCategoryI18nKey(category: TriageCategory): string {
  return `siteOps.triage.category.${category}`;
}

export function summarizePreviewDiff(preview: SyncPreview): SyncPreviewTotals {
  return preview.accounts.reduce<SyncPreviewTotals>(
    (totals, account) => {
      if (account.ok) totals.ok_count += 1;
      else totals.error_count += 1;
      totals.account_count += 1;
      totals.added += account.added_models.length;
      totals.removed += account.removed_models.length;
      totals.changed += account.changed_groups.length;
      return totals;
    },
    {
      account_count: 0,
      ok_count: 0,
      error_count: 0,
      added: 0,
      removed: 0,
      changed: 0,
    },
  );
}

export function filterPreviewAccounts(
  preview: SyncPreview,
  accountIds: readonly number[],
): SyncPreview {
  const selected = new Set(accountIds);
  const accounts = preview.accounts.filter((account) => selected.has(account.account_id));
  return {
    accounts,
    totals: summarizePreviewDiff({ ...preview, accounts }),
    scope_note: preview.scope_note ?? null,
  };
}

export function previewAccountIds(preview: SyncPreview): number[] {
  return preview.accounts.map((account) => account.account_id);
}

export function resolveConfirmAccountIds(
  preview: SyncPreview,
  selectedAccountIds: readonly number[] | null,
): number[] {
  if (selectedAccountIds && selectedAccountIds.length > 0) {
    return filterPreviewAccounts(preview, selectedAccountIds).accounts.map(
      (account) => account.account_id,
    );
  }
  return previewAccountIds(preview);
}

export function previewWriteModeLabelKey(mode: SyncWriteMode): string {
  return mode === 'merge' ? 'siteOps.preview.mode.mergeTitle' : 'siteOps.preview.mode.alignTitle';
}

export function formatMultiplier(value: number | null): string {
  return value === null ? '—' : String(value);
}

export function formatRetryCountdown(
  nextRetryAt: string | null | undefined,
  nowMs: number = Date.now(),
): string {
  if (!nextRetryAt) return '';
  const target = new Date(nextRetryAt).getTime();
  if (!Number.isFinite(target)) return '';
  const remainingSeconds = Math.ceil((target - nowMs) / 1000);
  if (remainingSeconds <= 0) return '';
  if (remainingSeconds < 60) return `${remainingSeconds} 秒后可重试`;
  const remainingMinutes = Math.ceil(remainingSeconds / 60);
  if (remainingMinutes < 60) return `${remainingMinutes} 分钟后可重试`;
  const hours = Math.floor(remainingMinutes / 60);
  const minutes = remainingMinutes % 60;
  return minutes > 0 ? `${hours} 小时 ${minutes} 分钟后可重试` : `${hours} 小时后可重试`;
}

export function isTriageCategory(value: string): value is TriageCategory {
  return (TRIAGE_CATEGORY_ORDER as readonly string[]).includes(value);
}

export function triageAccountsOfGroup(
  triage: SiteHealthTriage | null | undefined,
  category: TriageCategory,
): TriageAccount[] {
  return triage?.groups.find((group) => group.category === category)?.accounts ?? [];
}

export function batchUnsuccessfulCount(status: {
  last_batch: { failed: number; partial: number } | null;
} | null | undefined): number {
  if (!status?.last_batch) return 0;
  return Math.max(0, status.last_batch.failed) + Math.max(0, status.last_batch.partial);
}

export function hasPreviewChanges(account: SyncPreviewAccount): boolean {
  return (
    account.added_models.length > 0 ||
    account.removed_models.length > 0 ||
    account.added_groups.length > 0 ||
    account.changed_groups.length > 0
  );
}
