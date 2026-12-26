'use client';

import { useState } from 'react';
import { useTranslations } from 'next-intl';
import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  FlaskConical,
  Loader2,
  RefreshCw,
} from 'lucide-react';
import type { SyncPreview, SyncPreviewAccount, SyncWriteMode } from '@/api/endpoints/site-ops';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import {
  formatMultiplier,
  hasPreviewChanges,
  previewAccountIds,
} from './site-ops-state';

type SyncPreviewViewProps = {
  preview: SyncPreview | null;
  isLoading: boolean;
  error: Error | null;
  mode: SyncWriteMode;
  onModeChange: (mode: SyncWriteMode) => void;
  onRetry: () => void;
  onConfirm: () => void;
  submitNotice: string;
  statusNotice: string;
  submitting: boolean;
  statusRunning: boolean;
};

function DiffStatCard({
  label,
  value,
  tone,
}: {
  label: string;
  value: number;
  tone: 'add' | 'remove' | 'change';
}) {
  return (
    <div
      className={cn(
        'rounded-2xl border px-4 py-3',
        tone === 'add' && 'border-emerald-300/70 bg-emerald-50/70 text-emerald-950',
        tone === 'remove' && 'border-rose-300/70 bg-rose-50/70 text-rose-950',
        tone === 'change' && 'border-amber-300/70 bg-amber-50/70 text-amber-950',
      )}
    >
      <div className="text-xs font-medium opacity-80">{label}</div>
      <div className="mt-1 text-2xl font-semibold tabular-nums">{value}</div>
    </div>
  );
}

function AccountDiffRow({ account }: { account: SyncPreviewAccount }) {
  const t = useTranslations('siteOps.preview');
  const [expanded, setExpanded] = useState(!account.ok);
  const changed = hasPreviewChanges(account);

  return (
    <div className="rounded-2xl border border-border/70 bg-card p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <button
          type="button"
          onClick={() => setExpanded((current) => !current)}
          aria-expanded={expanded}
          className="flex min-w-0 items-center gap-2 text-left text-sm font-medium text-foreground hover:text-primary"
        >
          {expanded ? (
            <ChevronDown className="size-4 shrink-0" />
          ) : (
            <ChevronRight className="size-4 shrink-0" />
          )}
          <span className="truncate">{account.site_name} / {account.account_name}</span>
        </button>
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge variant="outline" className={account.ok ? 'border-emerald-600/40 text-emerald-800' : 'border-rose-600/40 text-rose-800'}>
            {account.ok ? 'OK' : 'ERR'}
          </Badge>
          {!account.ok && account.category ? (
            <Badge variant="outline" className="border-rose-600/40 text-rose-800">
              {t('errorCategory')}: {account.category}
            </Badge>
          ) : null}
          {account.ok && !changed ? (
            <span className="text-xs text-muted-foreground">{t('noChanges')}</span>
          ) : null}
        </div>
      </div>

      {expanded ? (
        <div className="mt-3 space-y-2 border-t border-border/60 pt-3 text-xs">
          {!account.ok ? (
            <div className="flex items-start gap-2 rounded-xl bg-rose-50/80 p-2 text-rose-900">
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
              <div className="min-w-0">
                <div className="font-medium">{t('accountError')}</div>
                {account.error ? <div className="mt-0.5 break-all">{account.error}</div> : null}
              </div>
            </div>
          ) : null}

          {account.added_models.length > 0 ? (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-emerald-800">{t('added')}</span>
              {account.added_models.map((model) => (
                <Badge key={model} variant="outline" className="border-emerald-600/40 text-emerald-900">
                  {model}
                </Badge>
              ))}
            </div>
          ) : null}

          {account.removed_models.length > 0 ? (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-rose-800">{t('removed')}</span>
              {account.removed_models.map((model) => (
                <Badge key={model} variant="outline" className="border-rose-600/40 text-rose-900">
                  {model}
                </Badge>
              ))}
            </div>
          ) : null}

          {account.added_groups.length > 0 ? (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="font-medium text-foreground">{t('addedGroups')}</span>
              {account.added_groups.map((group) => (
                <Badge key={group} variant="outline">{group}</Badge>
              ))}
            </div>
          ) : null}

          {account.changed_groups.length > 0 ? (
            <div className="space-y-1">
              <div className="font-medium text-amber-900">{t('changed')}</div>
              <div className="flex flex-wrap gap-1.5">
                {account.changed_groups.map((group, index) => (
                  <Badge
                    key={`${group.group_key}:${index}`}
                    variant="outline"
                    className="border-amber-600/40 text-amber-950"
                  >
                    {group.name || group.group_key}: {formatMultiplier(group.old_multiplier)} → {formatMultiplier(group.new_multiplier)}
                  </Badge>
                ))}
              </div>
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

export function SyncPreviewView({
  preview,
  isLoading,
  error,
  mode,
  onModeChange,
  onRetry,
  onConfirm,
  submitNotice,
  statusNotice,
  submitting,
  statusRunning,
}: SyncPreviewViewProps) {
  const t = useTranslations('siteOps.preview');
  const accounts = preview?.accounts ?? [];
  const confirmCount = previewAccountIds(preview ?? { accounts: [], totals: { account_count: 0, ok_count: 0, error_count: 0, added: 0, removed: 0, changed: 0 }, scope_note: null });
  const confirmLabel = mode === 'merge' ? t('confirmMerge', { count: confirmCount.length }) : t('confirmAlign', { count: confirmCount.length });

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <Badge variant="outline" className="border-primary/40 bg-primary/10 text-primary font-semibold">
          <FlaskConical className="mr-1 size-3.5" />
          {t('dryRunBadge')}
        </Badge>
        <span className="text-xs text-muted-foreground">
          {t('scopeLabel')}: {preview?.scope_note || t('defaultScope')}
        </span>
        <Button variant="ghost" size="sm" onClick={onRetry} disabled={isLoading}>
          <RefreshCw className={cn('size-3.5', isLoading && 'animate-spin')} />
          {t('retryLoad')}
        </Button>
      </div>

      {isLoading ? (
        <div className="flex items-center gap-2 rounded-2xl border border-border/70 bg-card p-6 text-sm text-muted-foreground">
          <Loader2 className="size-4 animate-spin" />
          {t('loading')}
        </div>
      ) : error ? (
        <div className="rounded-2xl border border-rose-300 bg-rose-50/80 p-4 text-sm text-rose-900">
          <div className="font-semibold">{t('loadError')}</div>
          <div className="mt-1 break-all">{error.message}</div>
          <Button variant="outline" size="sm" className="mt-3" onClick={onRetry}>
            {t('retryLoad')}
          </Button>
        </div>
      ) : preview ? (
        <>
          <div className="grid grid-cols-3 gap-3">
            <DiffStatCard label={t('added')} value={preview.totals.added} tone="add" />
            <DiffStatCard label={t('removed')} value={preview.totals.removed} tone="remove" />
            <DiffStatCard label={t('changed')} value={preview.totals.changed} tone="change" />
          </div>

          {accounts.length === 0 ? (
            <div className="rounded-2xl border border-dashed border-border bg-card p-6 text-center text-sm text-muted-foreground">
              {t('empty')}
            </div>
          ) : (
            <div className="space-y-2">
              {accounts.map((account) => (
                <AccountDiffRow key={account.account_id} account={account} />
              ))}
            </div>
          )}
        </>
      ) : null}

      <div className="space-y-2 rounded-2xl border border-border/70 bg-card p-4">
        <div className="text-sm font-semibold text-foreground">{t('writeTitle')}</div>
        <label
          className={cn(
            'flex cursor-pointer gap-3 rounded-xl border p-3 transition-colors',
            mode === 'merge' ? 'border-primary bg-primary/5' : 'border-border/70 hover:bg-muted/40',
          )}
        >
          <input
            type="radio"
            aria-label={t('mode.mergeTitle')}
            name="site-ops-write-mode"
            checked={mode === 'merge'}
            onChange={() => onModeChange('merge')}
            className="mt-1 accent-[var(--primary)]"
          />
          <span className="space-y-1">
            <span className="block text-sm font-semibold text-foreground">{t('mode.mergeTitle')}</span>
            <span className="block text-xs text-muted-foreground">{t('mode.mergeDescription')}</span>
          </span>
        </label>
        <label
          className={cn(
            'flex cursor-pointer gap-3 rounded-xl border-2 p-3 transition-colors',
            mode === 'align_remote'
              ? 'border-amber-600 bg-amber-50/70'
              : 'border-amber-400/60 bg-amber-50/30 hover:bg-amber-50/60',
          )}
        >
          <input
            type="radio"
            aria-label={t('mode.alignTitle')}
            name="site-ops-write-mode"
            checked={mode === 'align_remote'}
            onChange={() => onModeChange('align_remote')}
            className="mt-1 accent-amber-700"
          />
          <span className="space-y-1">
            <span className="block text-sm font-semibold text-amber-950">{t('mode.alignTitle')}</span>
            <span className="block text-xs text-amber-900">{t('mode.alignDescription')}</span>
            <span className="block text-xs font-semibold text-amber-900">{t('mode.alignScopeWarning')}</span>
          </span>
        </label>
      </div>

      <div className="flex flex-wrap items-center justify-end gap-2">
        {confirmCount.length === 0 ? (
          <span className="text-xs text-muted-foreground">{t('disabledEmpty')}</span>
        ) : null}
        <Button
          onClick={onConfirm}
          disabled={confirmCount.length === 0 || submitting || statusRunning}
          className="bg-primary text-primary-foreground hover:bg-primary/90"
        >
          {submitting ? <Loader2 className="size-4 animate-spin" /> : null}
          {confirmLabel}
        </Button>
      </div>
      {submitNotice || statusNotice ? (
        <p className="text-right text-xs text-amber-800" role="alert">{submitNotice || statusNotice}</p>
      ) : null}
    </div>
  );
}
