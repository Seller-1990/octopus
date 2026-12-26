'use client';

import { useTranslations } from 'next-intl';
import { CheckCircle2, Circle, Loader2, RotateCcw } from 'lucide-react';
import type { SiteSyncStatus } from '@/api/endpoints/site-ops';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { batchUnsuccessfulCount } from './site-ops-state';

const STAGE_KEYS = ['groups', 'models', 'quote', 'projection'] as const;

type StageTimelineProps = {
  status: SiteSyncStatus | null;
  announcement: string;
  onRetrySubset: () => void;
  onBackToPreview: () => void;
  retrying: boolean;
};

export function StageTimeline({
  status,
  announcement,
  onRetrySubset,
  onBackToPreview,
  retrying,
}: StageTimelineProps) {
  const t = useTranslations('siteOps.timeline');
  const running = status?.running === true;
  const batch = status?.last_batch ?? null;
  const unsuccessful = batchUnsuccessfulCount(status);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold text-foreground">{t('title')}</h3>
          <Badge variant="outline" className={running ? 'border-primary/50 text-primary' : 'border-emerald-600/40 text-emerald-800'}>
            {running ? <Loader2 className="mr-1 size-3 animate-spin" /> : <CheckCircle2 className="mr-1 size-3" />}
            {running ? t('running') : t('finished')}
          </Badge>
        </div>
        <span className="text-xs text-muted-foreground">{t('pollingNote')}</span>
      </div>

      <div className="rounded-2xl border border-border/70 bg-card p-4">
        <ol className="space-y-3">
          {STAGE_KEYS.map((stageKey, index) => {
            const stageState = running
              ? index === 0
                ? 'active'
                : 'pending'
              : batch
                ? 'done'
                : 'pending';
            return (
              <li key={stageKey} className="flex items-center gap-3">
                <span
                  className={cn(
                    'flex size-7 shrink-0 items-center justify-center rounded-full border',
                    stageState === 'done' && 'border-emerald-600/40 bg-emerald-50 text-emerald-800',
                    stageState === 'active' && 'border-primary/60 bg-primary/10 text-primary animate-pulse',
                    stageState === 'pending' && 'border-border text-muted-foreground',
                  )}
                >
                  {stageState === 'done' ? (
                    <CheckCircle2 className="size-4" />
                  ) : stageState === 'active' ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : (
                    <Circle className="size-3" />
                  )}
                </span>
                <span className={cn('text-sm', stageState === 'done' ? 'font-medium text-foreground' : 'text-muted-foreground')}>
                  {t(`stages.${stageKey}`)}
                </span>
              </li>
            );
          })}
        </ol>
      </div>

      {batch ? (
        <div className="grid grid-cols-2 gap-2 rounded-2xl border border-border/70 bg-card p-4 sm:grid-cols-3">
          <div className="text-xs text-muted-foreground">{t('total')}: <span className="font-semibold text-foreground tabular-nums">{batch.total}</span></div>
          <div className="text-xs text-muted-foreground">{t('attempted')}: <span className="font-semibold text-foreground tabular-nums">{batch.attempted}</span></div>
          <div className="text-xs text-emerald-800">{t('success')}: <span className="font-semibold tabular-nums">{batch.success}</span></div>
          <div className="text-xs text-amber-800">{t('partial')}: <span className="font-semibold tabular-nums">{batch.partial}</span></div>
          <div className="text-xs text-rose-800">{t('failed')}: <span className="font-semibold tabular-nums">{batch.failed}</span></div>
          <div className="text-xs text-muted-foreground">{t('skipped')}: <span className="font-semibold text-foreground tabular-nums">{batch.skipped}</span></div>
        </div>
      ) : (
        <div className="rounded-2xl border border-dashed border-border bg-card p-4 text-xs text-muted-foreground">
          {t('noBatch')}
        </div>
      )}

      <div aria-live="polite" className="rounded-2xl border border-primary/30 bg-primary/5 px-4 py-3 text-sm font-medium text-foreground">
        {announcement}
      </div>

      <div className="flex flex-wrap justify-end gap-2">
        <Button variant="outline" onClick={onBackToPreview}>
          {t('backToPreview')}
        </Button>
        {!running && unsuccessful > 0 ? (
          <Button onClick={onRetrySubset} disabled={retrying} className="bg-primary text-primary-foreground hover:bg-primary/90">
            <RotateCcw className="size-4" />
            {t('retrySubset')}
          </Button>
        ) : null}
      </div>
    </div>
  );
}
