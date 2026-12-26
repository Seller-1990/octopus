'use client';

import { useEffect, useState } from 'react';
import { useTranslations } from 'next-intl';
import { AlertTriangle, CheckCircle2, Inbox, Loader2, RefreshCw, ShieldAlert } from 'lucide-react';
import type { SiteHealthTriage, TriageAccount, TriageGroup } from '@/api/endpoints/site-ops';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import {
  formatRetryCountdown,
  normalizeTriageGroups,
  TRIAGE_CATEGORY_TONE,
  type TriageTone,
} from './site-ops-state';

type TriageInboxProps = {
  triage: SiteHealthTriage | null;
  isLoading: boolean;
  error: Error | null;
  onRefresh: () => void;
  onPreviewAccounts: (accountIds: number[]) => void;
  onDirectRetry: (accountIds: number[]) => void;
  submitting: boolean;
};

function toneClass(tone: TriageTone): string {
  switch (tone) {
    case 'danger':
      return 'border-rose-300/80 bg-rose-50/70 text-rose-950';
    case 'warning':
      return 'border-amber-300/80 bg-amber-50/70 text-amber-950';
    case 'info':
      return 'border-sky-300/80 bg-sky-50/70 text-sky-950';
    default:
      return 'border-border bg-card text-foreground';
  }
}

function RetryCountdown({ nextRetryAt }: { nextRetryAt: string | null }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!nextRetryAt) return;
    const timer = window.setInterval(() => setNow(Date.now()), 30_000);
    return () => window.clearInterval(timer);
  }, [nextRetryAt]);
  const label = formatRetryCountdown(nextRetryAt, now);
  if (!label) return null;
  return <span className="text-xs text-muted-foreground">{label}</span>;
}

function TriageGroupCard({
  group,
  onPreviewAccounts,
  onDirectRetry,
  submitting,
}: {
  group: TriageGroup;
  onPreviewAccounts: (accountIds: number[]) => void;
  onDirectRetry: (accountIds: number[]) => void;
  submitting: boolean;
}) {
  const t = useTranslations('siteOps.triage');
  const [selected, setSelected] = useState<number[]>([]);
  const selectedSet = new Set(selected);
  const tone = TRIAGE_CATEGORY_TONE[group.category];
  const accountIds = group.accounts.map((account) => account.account_id);
  const allSelected = accountIds.length > 0 && accountIds.every((id) => selectedSet.has(id));

  function toggleAccount(accountId: number) {
    setSelected((current) =>
      current.includes(accountId)
        ? current.filter((id) => id !== accountId)
        : [...current, accountId],
    );
  }

  return (
    <section className={cn('rounded-2xl border p-4', toneClass(tone))}>
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="outline" className={cn('border-current/30 bg-white/60 font-semibold', toneClass(tone))}>
              {t(`category.${group.category}`)}
            </Badge>
            <span className="text-xs font-semibold tabular-nums">{group.count}</span>
          </div>
          <p className="text-xs opacity-90">
            {t(`action.${group.suggested_action}`)}
          </p>
        </div>
        <div className="flex flex-wrap items-center justify-end gap-1.5">
          <Button
            variant="outline"
            size="sm"
            disabled={accountIds.length === 0 || submitting}
            onClick={() => onPreviewAccounts(accountIds)}
          >
            {t('syncGroup', { count: group.count })}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            disabled={accountIds.length === 0 || submitting}
            onClick={() => onDirectRetry(accountIds)}
          >
            {t('retryGroup')}
          </Button>
        </div>
      </div>

      <div className="mt-3 space-y-2">
        {group.accounts.map((account: TriageAccount) => (
          <div
            key={account.account_id}
            className="flex flex-wrap items-start gap-2 rounded-xl border border-current/15 bg-white/60 p-2.5 text-xs"
          >
            <input
              type="checkbox"
              checked={selectedSet.has(account.account_id)}
              onChange={() => toggleAccount(account.account_id)}
              aria-label={`${account.site_name} / ${account.account_name}`}
              className="mt-0.5 accent-[var(--primary)]"
            />
            <div className="min-w-0 flex-1 space-y-1">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="font-semibold text-foreground">
                  {account.site_name} / {account.account_name}
                </span>
                {account.class ? <Badge variant="outline">{account.class}</Badge> : null}
                <RetryCountdown nextRetryAt={account.next_retry_at} />
              </div>
              {account.last_error ? (
                <div className="truncate text-muted-foreground" title={account.last_error}>
                  {t('errorDetail')}: {account.last_error}
                </div>
              ) : null}
            </div>
          </div>
        ))}
      </div>

      <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
        <label className="flex items-center gap-1.5 text-xs text-foreground">
          <input
            type="checkbox"
            aria-label={t('selectAll')}
            checked={allSelected}
            disabled={accountIds.length === 0}
            onChange={() => setSelected(allSelected ? [] : accountIds)}
            className="accent-[var(--primary)]"
          />
          {t('selectAll')}
        </label>
        <Button
          size="sm"
          variant="outline"
          disabled={selected.length === 0 || submitting}
          onClick={() => onPreviewAccounts(selected)}
        >
          {t('previewSelected', { count: selected.length })}
        </Button>
      </div>
    </section>
  );
}

export function TriageInbox({
  triage,
  isLoading,
  error,
  onRefresh,
  onPreviewAccounts,
  onDirectRetry,
  submitting,
}: TriageInboxProps) {
  const t = useTranslations('siteOps.triage');
  const groups = normalizeTriageGroups(triage?.groups ?? []);
  const hasIssues = groups.length > 0;

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex items-center gap-2 rounded-2xl border border-border/70 bg-card px-4 py-2 text-sm">
          <Inbox className="size-4 text-primary" />
          <span className="text-muted-foreground">{t('totalAffected')}:</span>
          <span className="font-semibold tabular-nums">{triage?.total_affected ?? 0}</span>
        </div>
        <div className="flex items-center gap-2 rounded-2xl border border-rose-300/70 bg-rose-50/70 px-4 py-2 text-sm text-rose-950">
          <ShieldAlert className="size-4" />
          <span>{t('quarantined')}:</span>
          <span className="font-semibold tabular-nums">{triage?.quarantined_count ?? 0}</span>
        </div>
        <Button variant="ghost" size="sm" onClick={onRefresh} disabled={isLoading}>
          <RefreshCw className={cn('size-3.5', isLoading && 'animate-spin')} />
          {t('refresh')}
        </Button>
      </div>

      <p className="rounded-2xl border border-border/70 bg-muted/40 px-4 py-2 text-xs text-muted-foreground">
        {t('quarantineNote')}
      </p>

      {triage?.omitted_groups ? (
        <p className="text-xs text-muted-foreground">
          {t('omittedGroups', { count: triage.omitted_groups })}
        </p>
      ) : null}

      {isLoading ? (
        <div className="flex items-center gap-2 rounded-2xl border border-border/70 bg-card p-6 text-sm text-muted-foreground">
          <Loader2 className="size-4 animate-spin" />
          {t('loading')}
        </div>
      ) : error ? (
        <div className="rounded-2xl border border-rose-300 bg-rose-50/80 p-4 text-sm text-rose-900">
          <div className="flex items-center gap-2 font-semibold">
            <AlertTriangle className="size-4" />
            {t('loadError')}
          </div>
          <div className="mt-1 break-all">{error.message}</div>
          <Button variant="outline" size="sm" className="mt-3" onClick={onRefresh}>
            {t('refresh')}
          </Button>
        </div>
      ) : !hasIssues ? (
        <div className="flex items-center gap-3 rounded-2xl border border-emerald-300/70 bg-emerald-50/70 p-6 text-sm font-medium text-emerald-950">
          <CheckCircle2 className="size-5 shrink-0 text-emerald-700" />
          {t('empty')}
        </div>
      ) : (
        <div className="space-y-3">
          {groups.map((group: TriageGroup) => (
            <TriageGroupCard
              key={group.category}
              group={group}
              onPreviewAccounts={onPreviewAccounts}
              onDirectRetry={onDirectRetry}
              submitting={submitting}
            />
          ))}
        </div>
      )}
    </div>
  );
}
