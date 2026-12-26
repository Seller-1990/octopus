'use client';

import { useCallback, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { useTranslations } from 'next-intl';
import { Inbox, RefreshCw, ShieldCheck, XIcon } from 'lucide-react';
import {
  invalidateSiteOpsCompletion,
  useSiteHealthTriage,
  useSiteSyncPreview,
  useSiteSyncStatus,
  useSiteSyncSubset,
  type SyncPreview,
  type SiteSyncStatus,
  type SyncWriteMode,
} from '@/api/endpoints/site-ops';
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog';
import { toast } from '@/components/common/Toast';
import { StageTimeline } from './StageTimeline';
import { SyncPreviewView } from './SyncPreviewView';
import { TriageInbox } from './TriageInbox';
import {
  collectTriageAccountIds,
  resolveConfirmAccountIds,
} from './site-ops-state';

type SiteOpsDialogProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  initialTab?: 'preview' | 'triage';
  initialAccountIds?: number[];
};

type View = 'preview' | 'timeline';

function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error && error.message ? error.message : fallback;
}

type CompletionState = {
  previousRunning: boolean;
  announcedBatchKey: string | null;
};

function isSyncAlreadyRunning(error: unknown): boolean {
  if (!error || typeof error !== 'object') return false;
  const candidate = error as { code?: unknown; message?: unknown };
  return candidate.code === 409 || (
    typeof candidate.message === 'string' &&
    /running|already|正在运行|正在執行|in progress/i.test(candidate.message)
  );
}

export function SiteOpsDialog({
  open,
  onOpenChange,
  initialTab = 'preview',
  initialAccountIds,
}: SiteOpsDialogProps) {
  const t = useTranslations('siteOps');
  const tPreview = useTranslations('siteOps.preview');
  const tTimeline = useTranslations('siteOps.timeline');
  const queryClient = useQueryClient();

  const [tab, setTab] = useState<'preview' | 'triage'>(initialTab);
  const [view, setView] = useState<View>('preview');
  const [previewScope, setPreviewScope] = useState<number[]>(initialAccountIds ?? []);
  const [preview, setPreview] = useState<SyncPreview | null>(null);
  const [retrySubmitMessage, setRetrySubmitMessage] = useState('');
  const [announcement, setAnnouncement] = useState('');
  const [, setCompletion] = useState<CompletionState>({
    previousRunning: false,
    announcedBatchKey: null,
  });
  const [previewAsync, setPreviewAsync] = useState<{
    loading: boolean;
    error: Error | null;
  }>({ loading: false, error: null });
  const [mode, setMode] = useState<SyncWriteMode>('merge');

  const previewMutation = useSiteSyncPreview();
  const subsetMutation = useSiteSyncSubset();
  const triageQuery = useSiteHealthTriage(open && tab === 'triage');
  const statusQuery = useSiteSyncStatus(open && view === 'timeline');
  const runPreview = previewMutation.mutateAsync;

  const loadPreview = useCallback((accountIds: number[]) => {
    setPreviewScope(accountIds);
    setRetrySubmitMessage('');
    setPreviewAsync({ loading: true, error: null });
    runPreview(accountIds).then((data) => {
      setPreview(data);
      setPreviewAsync({ loading: false, error: null });
    }).catch((error: unknown) => {
      setPreview(null);
      setPreviewAsync({
        loading: false,
        error: error instanceof Error ? error : new Error(String(error)),
      });
    });
  }, [runPreview]);

  const handleStatusSuccess = useCallback((status: SiteSyncStatus | undefined) => {
    if (!status) return;
    setCompletion((previous) => {
      if (previous.previousRunning === true && status.running === false) {
        void invalidateSiteOpsCompletion(queryClient);
        const batch = status.last_batch;
        if (batch) {
          const key = batch.finished_at ?? `${batch.total}:${batch.success}:${batch.partial}:${batch.failed}`;
          if (previous.announcedBatchKey !== key) {
            setAnnouncement(tTimeline('announcement', {
              success: batch.success,
              partial: batch.partial,
              failed: batch.failed,
            }));
            return { previousRunning: false, announcedBatchKey: key };
          }
        }
      }
      return { previousRunning: status.running, announcedBatchKey: previous.announcedBatchKey };
    });
  }, [queryClient, tTimeline]);

  handleStatusSuccess(statusQuery.data);

  const handleOpenChange = useCallback((nextOpen: boolean) => {
    onOpenChange(nextOpen);
    if (nextOpen) {
      setTab(initialTab);
      setView('preview');
      setPreview(null);
      setAnnouncement('');
      setRetrySubmitMessage('');
      setCompletion((current) => ({ ...current, previousRunning: false }));
      loadPreview(initialAccountIds ?? []);
    }
  }, [onOpenChange, initialTab, initialAccountIds, loadPreview]);

  const submitSubset = useCallback(async (accountIds: number[]) => {
    if (accountIds.length === 0) return;
    setRetrySubmitMessage('');
    try {
      await subsetMutation.mutateAsync(accountIds);
      setView('timeline');
      setCompletion((current) => ({ ...current, previousRunning: true }));
      setAnnouncement('');
      void statusQuery.refetch();
    } catch (error) {
      if (isSyncAlreadyRunning(error)) {
        const message = tPreview('alreadyRunning');
        setRetrySubmitMessage(message);
        toast.warning(message);
        setView('timeline');
        return;
      }
      const message = errorMessage(error, tPreview('submitFailed'));
      setRetrySubmitMessage(message);
      toast.error(message);
    }
  }, [subsetMutation, statusQuery, tPreview]);

  const handleConfirm = () => {
    if (!preview) return;
    const accountIds = resolveConfirmAccountIds(preview, previewScope.length > 0 ? previewScope : null);
    void submitSubset(accountIds);
  };

  const handlePreviewAccounts = (accountIds: number[]) => {
    if (accountIds.length === 0) return;
    setTab('preview');
    setView('preview');
    loadPreview(accountIds);
  };

  const handleDirectRetry = (accountIds: number[]) => {
    if (accountIds.length === 0) return;
    void submitSubset(accountIds);
  };

  const handleRetrySubset = async () => {
    const currentTriage = await triageQuery.refetch();
    const failedIds = collectTriageAccountIds(currentTriage.data?.groups ?? []);
    if (failedIds.length === 0) {
      toast.info(tTimeline('retryRefreshInbox'));
      setTab('triage');
      return;
    }
    await submitSubset(failedIds);
  };

  const statusRunning = statusQuery.data?.running === true;

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        showCloseButton={false}
        className="flex h-[min(92dvh,56rem)] w-screen max-w-full flex-col gap-0 overflow-hidden rounded-2xl border bg-card p-0 text-card-foreground sm:max-w-5xl"
      >
        <header className="flex shrink-0 items-start justify-between gap-4 border-b border-border/60 px-5 py-4 sm:px-6">
          <div className="min-w-0">
            <div className="flex items-center gap-2">
              <ShieldCheck className="size-5 text-primary" />
              <DialogTitle className="truncate text-xl font-bold">{t('title')}</DialogTitle>
            </div>
            <DialogDescription className="mt-1 text-sm text-muted-foreground">
              {t('description')}
            </DialogDescription>
          </div>
          <button
            type="button"
            onClick={() => onOpenChange(false)}
            aria-label={t('close')}
            title={t('close')}
            className="flex size-10 shrink-0 items-center justify-center rounded-lg text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <XIcon className="size-5" />
          </button>
        </header>

        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex shrink-0 items-center gap-2 border-b border-border/60 px-5 py-3 sm:px-6">
            <div role="tablist" aria-label={t('title')} className="flex items-center gap-1 rounded-lg bg-muted p-1">
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'preview'}
                onClick={() => {
                  setTab('preview');
                  setView('preview');
                }}
                className={`inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors ${tab === 'preview' ? 'bg-background text-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'}`}
              >
                <RefreshCw className="size-4" />
                {t('tabs.preview')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={tab === 'triage'}
                onClick={() => setTab('triage')}
                className={`inline-flex items-center gap-1.5 rounded-md px-3 py-1.5 text-sm font-medium transition-colors ${tab === 'triage' ? 'bg-background text-foreground shadow-xs' : 'text-muted-foreground hover:text-foreground'}`}
              >
                <Inbox className="size-4" />
                {t('tabs.triage')}
              </button>
            </div>
          </div>

          <div role="tabpanel" className="min-h-0 flex-1 overflow-y-auto px-5 py-5 sm:px-6">
            {tab === 'preview' ? (
              view === 'timeline' ? (
                <StageTimeline
                  status={statusQuery.data ?? null}
                  announcement={announcement}
                  onRetrySubset={() => void handleRetrySubset()}
                  onBackToPreview={() => {
                    setView('preview');
                    loadPreview(previewScope);
                  }}
                  retrying={subsetMutation.isPending}
                />
              ) : (
                <SyncPreviewView
                  preview={preview}
                  isLoading={previewAsync.loading}
                  error={previewAsync.error}
                  mode={mode}
                  onModeChange={setMode}
                  onRetry={() => loadPreview(previewScope)}
                  onConfirm={handleConfirm}
                  submitNotice={retrySubmitMessage}
                  statusNotice={statusRunning ? tPreview('alreadyRunning') : ''}
                  submitting={subsetMutation.isPending}
                  statusRunning={statusRunning}
                />
              )
            ) : (
              <TriageInbox
                triage={triageQuery.data ?? null}
                isLoading={triageQuery.isLoading || triageQuery.isFetching}
                error={(triageQuery.error as Error | null) ?? null}
                onRefresh={() => void triageQuery.refetch()}
                onPreviewAccounts={handlePreviewAccounts}
                onDirectRetry={handleDirectRetry}
                submitting={subsetMutation.isPending}
              />
            )}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
