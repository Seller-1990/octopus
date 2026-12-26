import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiClient } from '../client';
import { SITE_INVALIDATION_QUERY_KEYS } from './site-query-keys';
import { siteOpsStatusRefetchInterval } from '@/components/modules/site/ops/site-ops-state';

export const SITE_OPS_TRIAGE_REFETCH_MS = 30_000;
export const SITE_OPS_STATUS_RUNNING_REFETCH_MS = 3_000;

export const TRIAGE_CATEGORIES = [
  'unauthorized',
  'risk_control',
  'rate_limited',
  'network_timeout',
  'upstream_error',
] as const;

export type TriageCategory = (typeof TRIAGE_CATEGORIES)[number];
export type TriageSuggestedAction =
  | 'reauth_or_retry'
  | 'switch_proxy_or_cooldown'
  | 'respect_retry_after'
  | 'retry_subset'
  | 'inspect_and_retry';

export type SyncWriteMode = 'merge' | 'align_remote';

export type SyncPreviewChangedGroup = {
  group_key: string;
  name: string;
  old_multiplier: number | null;
  new_multiplier: number | null;
};

export type SyncPreviewAccount = {
  account_id: number;
  site_id: number;
  site_name: string;
  account_name: string;
  ok: boolean;
  error: string | null;
  category: string | null;
  added_models: string[];
  removed_models: string[];
  added_groups: string[];
  changed_groups: SyncPreviewChangedGroup[];
};

export type SyncPreviewTotals = {
  account_count: number;
  ok_count: number;
  error_count: number;
  added: number;
  removed: number;
  changed: number;
};

export type SyncPreview = {
  accounts: SyncPreviewAccount[];
  totals: SyncPreviewTotals;
  scope_note?: string | null;
};

export type SyncSubsetResponse = {
  started?: boolean;
  account_ids?: number[];
  running?: boolean;
  message?: string | null;
};

export type TriageAccount = {
  account_id: number;
  site_id: number;
  site_name: string;
  account_name: string;
  class: string | null;
  last_error: string | null;
  last_failure_at: string | null;
  next_retry_at: string | null;
};

export type TriageGroup = {
  category: TriageCategory;
  suggested_action: TriageSuggestedAction;
  count: number;
  accounts: TriageAccount[];
};

export type SiteHealthTriage = {
  groups: TriageGroup[];
  total_affected: number;
  quarantined_count: number;
  omitted_groups?: number;
};

export type SyncLastBatch = {
  phase: string | null;
  total: number;
  attempted: number;
  success: number;
  partial: number;
  failed: number;
  skipped: number;
  finished_at: string | null;
};

export type SiteSyncStatus = {
  running: boolean;
  last_sync_at: string | null;
  last_checkin_at: string | null;
  quarantined_count: number;
  last_batch: SyncLastBatch | null;
};

function asRecord(value: unknown): Record<string, unknown> {
  return value && typeof value === 'object' && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

function asArray(value: unknown): unknown[] {
  return Array.isArray(value) ? value : [];
}

function asString(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function asNullableString(value: unknown): string | null {
  return typeof value === 'string' && value.length > 0 ? value : null;
}

function asNumber(value: unknown): number {
  return typeof value === 'number' && Number.isFinite(value) ? value : 0;
}

function asNullableNumber(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function asStringList(value: unknown): string[] {
  return asArray(value).filter((item): item is string => typeof item === 'string');
}

function asIdList(value: unknown): number[] {
  return asArray(value).filter(
    (item): item is number => typeof item === 'number' && Number.isFinite(item),
  );
}

export function parseSyncPreview(raw: unknown): SyncPreview {
  const payload = asRecord(raw);
  const accounts = asArray(payload.accounts).map((item): SyncPreviewAccount => {
    const account = asRecord(item);
    return {
      account_id: asNumber(account.account_id),
      site_id: asNumber(account.site_id),
      site_name: asString(account.site_name),
      account_name: asString(account.account_name),
      ok: account.ok === true,
      error: asNullableString(account.error),
      category: asNullableString(account.category),
      added_models: asStringList(account.added_models),
      removed_models: asStringList(account.removed_models),
      added_groups: asStringList(account.added_groups),
      changed_groups: asArray(account.changed_groups).map(
        (groupItem): SyncPreviewChangedGroup => {
          const group = asRecord(groupItem);
          return {
            group_key: asString(group.group_key),
            name: asString(group.name),
            old_multiplier: asNullableNumber(group.old_multiplier),
            new_multiplier: asNullableNumber(group.new_multiplier),
          };
        },
      ),
    };
  });
  const totals = asRecord(payload.totals);
  return {
    accounts,
    totals: {
      account_count: asNumber(totals.account_count),
      ok_count: asNumber(totals.ok_count),
      error_count: asNumber(totals.error_count),
      added: asNumber(totals.added),
      removed: asNumber(totals.removed),
      changed: asNumber(totals.changed),
    },
    scope_note: asNullableString(payload.scope_note),
  };
}

export function parseSyncSubsetResponse(raw: unknown): SyncSubsetResponse {
  const payload = asRecord(raw);
  return {
    started: typeof payload.started === 'boolean' ? payload.started : undefined,
    account_ids: Array.isArray(payload.account_ids)
      ? asIdList(payload.account_ids)
      : undefined,
    running: typeof payload.running === 'boolean' ? payload.running : undefined,
    message: asNullableString(payload.message),
  };
}

export function parseSiteHealthTriage(raw: unknown): SiteHealthTriage {
  const payload = asRecord(raw);
  const groups = asArray(payload.groups).map((item): TriageGroup => {
    const group = asRecord(item);
    const category = asString(group.category);
    const accounts = asArray(group.accounts).map(
      (accountItem): TriageAccount => {
        const account = asRecord(accountItem);
        return {
          account_id: asNumber(account.account_id),
          site_id: asNumber(account.site_id),
          site_name: asString(account.site_name),
          account_name: asString(account.account_name),
          class: asNullableString(account.class),
          last_error: asNullableString(account.last_error),
          last_failure_at: asNullableString(account.last_failure_at),
          next_retry_at: asNullableString(account.next_retry_at),
        };
      },
    );
    return {
      category: (TRIAGE_CATEGORIES as readonly string[]).includes(category)
        ? (category as TriageCategory)
        : 'upstream_error',
      suggested_action: asTriageSuggestedAction(group.suggested_action),
      count: asNumber(group.count),
      accounts,
    };
  });
  return {
    groups,
    total_affected: asNumber(payload.total_affected),
    quarantined_count: asNumber(payload.quarantined_count),
    omitted_groups: asNullableNumber(payload.omitted_groups) ?? undefined,
  };
}

function asTriageSuggestedAction(value: unknown): TriageSuggestedAction {
  switch (value) {
    case 'reauth_or_retry':
    case 'switch_proxy_or_cooldown':
    case 'respect_retry_after':
    case 'retry_subset':
    case 'inspect_and_retry':
      return value;
    default:
      return 'inspect_and_retry';
  }
}

export function parseSiteSyncStatus(raw: unknown): SiteSyncStatus {
  const payload = asRecord(raw);
  const batchRaw = payload.last_batch;
  const lastBatch: SyncLastBatch | null =
    batchRaw && typeof batchRaw === 'object' && !Array.isArray(batchRaw)
      ? (() => {
          const batch = asRecord(batchRaw);
          return {
            phase: asNullableString(batch.phase),
            total: asNumber(batch.total),
            attempted: asNumber(batch.attempted),
            success: asNumber(batch.success),
            partial: asNumber(batch.partial),
            failed: asNumber(batch.failed),
            skipped: asNumber(batch.skipped),
            finished_at: asNullableString(batch.finished_at),
          };
        })()
      : null;
  return {
    running: payload.running === true,
    last_sync_at: asNullableString(payload.last_sync_at),
    last_checkin_at: asNullableString(payload.last_checkin_at),
    quarantined_count: asNumber(payload.quarantined_count),
    last_batch: lastBatch,
  };
}

export function useSiteSyncPreview() {
  return useMutation({
    mutationFn: async (accountIds: number[] = []) =>
      parseSyncPreview(
        await apiClient.post<unknown>('/api/v1/site/sync/preview', {
          account_ids: accountIds,
        }),
      ),
  });
}

export function useSiteSyncSubset() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (accountIds: number[]) =>
      parseSyncSubsetResponse(
        await apiClient.post<unknown>('/api/v1/site/sync/subset', {
          account_ids: accountIds,
        }),
      ),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['site-ops', 'status'] });
    },
  });
}

export function useSiteHealthTriage(enabled: boolean) {
  return useQuery({
    queryKey: ['site-ops', 'triage'],
    queryFn: async () =>
      parseSiteHealthTriage(await apiClient.get<unknown>('/api/v1/site/health/triage')),
    enabled,
    refetchInterval: enabled ? SITE_OPS_TRIAGE_REFETCH_MS : false,
    refetchIntervalInBackground: false,
  });
}

export function useSiteSyncStatus(enabled: boolean) {
  return useQuery({
    queryKey: ['site-ops', 'status'],
    queryFn: async () =>
      parseSiteSyncStatus(await apiClient.get<unknown>('/api/v1/site/sync/status')),
    enabled,
    refetchInterval: (query) =>
      siteOpsStatusRefetchInterval(query.state.data?.running),
    refetchIntervalInBackground: false,
  });
}

export function invalidateSiteOpsCompletion(queryClient: ReturnType<typeof useQueryClient>) {
  for (const queryKey of SITE_INVALIDATION_QUERY_KEYS) {
    queryClient.invalidateQueries({ queryKey });
  }
  queryClient.invalidateQueries({ queryKey: ['site-ops'] });
}
