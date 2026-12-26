'use client';

import { useEffect, useId, useRef, useState } from 'react';
import { useTranslations } from 'next-intl';
import { X, RefreshCw, ChevronDown, ChevronRight, Activity } from 'lucide-react';
import { getLogDetail, type ChannelAttempt, type RelayLog } from '@/api/endpoints/log';
import { formatAttemptFailure } from '@/lib/attempt-failure';
import { cn } from '@/lib/utils';
import { classifyAttemptOutcome, classifyLogOutcome, countRecoveredFailures } from './log-outcome';

const ATTEMPT_BAR_CLASS: Record<string, string> = {
    success: 'bg-emerald-600 dark:bg-emerald-400',
    client_canceled: 'bg-slate-500 dark:bg-slate-400',
    timeout: 'bg-amber-600 dark:bg-amber-400',
    failed: 'bg-red-700 dark:bg-red-400',
    inactive: 'border border-dashed border-slate-400 dark:border-slate-500 bg-transparent',
};

const ATTEMPT_LABEL_KEY: Record<string, string> = {
    success: 'attemptSuccess',
    client_canceled: 'attemptCanceled',
    timeout: 'attemptTimeout',
    failed: 'attemptFailed',
    inactive: 'attemptInactive',
};

const ATTRIBUTION_KEY: Record<string, string> = {
    upstream: 'attributionUpstream',
    client: 'attributionClient',
    relay: 'attributionRelay',
    policy: 'attributionPolicy',
};

const OUTCOME_LABEL_KEY: Record<string, string> = {
    success: 'success',
    client_canceled: 'clientCanceled',
    upstream_timeout: 'upstreamTimeout',
    upstream_failed: 'upstreamFailed',
    indeterminate: 'indeterminate',
};

const OUTCOME_STYLE_CLASS: Record<string, string> = {
    success: 'outcome-badge-success',
    client_canceled: 'outcome-badge-cancel',
    upstream_timeout: 'outcome-badge-timeout',
    upstream_failed: 'outcome-badge-fail',
    indeterminate: 'outcome-badge-pending',
};

function formatMs(ms: number): string {
    return `${Math.round(ms)} ms`;
}

function attemptBarWidth(duration: number, maxDuration: number): string {
    if (maxDuration <= 0) return '100%';
    return `${Math.max(2, Math.min(100, (duration / maxDuration) * 100))}%`;
}

function AttemptRow({ attempt, t, maxDuration }: {
    attempt: ChannelAttempt;
    t: ReturnType<typeof useTranslations<'log.diagnostics'>>;
    maxDuration: number;
}) {
    const [msgOpen, setMsgOpen] = useState(false);
    const outcomeClass = classifyAttemptOutcome(attempt);
    const attributionKey = attempt.attribution ? ATTRIBUTION_KEY[attempt.attribution] : undefined;
    const hasMsg = typeof attempt.msg === 'string' && attempt.msg.trim().length > 0;
    const statusLabel = t(ATTEMPT_LABEL_KEY[outcomeClass]);
    const reason = outcomeClass === 'success'
        ? t('attemptSuccess')
        : outcomeClass === 'inactive'
            ? statusLabel
            : formatAttemptFailure(attempt);

    return (
        <li className="rounded-xl border border-border/70 bg-card/60 p-3 text-xs">
            <div className="flex flex-wrap items-center gap-2">
                <span className="rounded-md bg-muted px-1.5 py-0.5 font-mono text-[11px] font-medium text-foreground">
                    #{attempt.attempt_num}
                </span>
                <span className="min-w-0 truncate font-medium text-foreground" title={attempt.channel_name}>
                    {attempt.channel_name}
                </span>
                {attempt.model_name ? (
                    <span className="min-w-0 truncate text-muted-foreground" title={attempt.model_name}>
                        / {attempt.model_name}
                    </span>
                ) : null}
                <span className={cn('ml-auto shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium', OUTCOME_STYLE_CLASS[
                    outcomeClass === 'success' ? 'success'
                        : outcomeClass === 'client_canceled' ? 'client_canceled'
                            : outcomeClass === 'timeout' ? 'upstream_timeout'
                                : outcomeClass === 'failed' ? 'upstream_failed'
                                    : 'indeterminate'
                ])}>
                    {statusLabel}
                    {attempt.status_code ? ` · ${attempt.status_code}` : ''}
                </span>
            </div>

            <div className="mt-2.5 flex items-center gap-2">
                <div className="h-2 min-w-0 flex-1 overflow-hidden rounded-full bg-muted">
                    <div
                        className={cn('h-full rounded-full', ATTEMPT_BAR_CLASS[outcomeClass])}
                        style={{ width: attemptBarWidth(attempt.duration, maxDuration) }}
                    />
                </div>
                <span className="w-16 shrink-0 text-right tabular-nums text-muted-foreground">
                    {formatMs(attempt.duration)}
                </span>
            </div>

            <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-muted-foreground">
                <span className="truncate">{reason}</span>
                {attributionKey ? <span>{t('attribution')}: {t(attributionKey)}</span> : null}
                {attempt.completion_evidence ? (
                    <span className="truncate" title={attempt.completion_evidence}>
                        {t('evidence')}: {attempt.completion_evidence}
                    </span>
                ) : null}
                {hasMsg ? (
                    <button
                        type="button"
                        aria-expanded={msgOpen}
                        onClick={() => setMsgOpen((open) => !open)}
                        className="inline-flex items-center gap-0.5 font-medium text-foreground underline-offset-2 hover:underline"
                    >
                        {msgOpen ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
                        {t('message')}
                    </button>
                ) : null}
            </div>
            {hasMsg && msgOpen ? (
                <pre className="mt-2 max-h-40 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-border/60 bg-muted/40 p-2 font-mono text-[11px] text-foreground">
                    {attempt.msg}
                </pre>
            ) : null}
        </li>
    );
}

export function DiagnosticsDrawer({ log, triggerRef, onClose }: {
    log: RelayLog;
    triggerRef: React.RefObject<HTMLButtonElement | null>;
    onClose: () => void;
}) {
    const t = useTranslations('log.diagnostics');
    const titleId = useId();
    const panelRef = useRef<HTMLDivElement | null>(null);
    const closeRef = useRef<HTMLButtonElement | null>(null);
    const [detail, setDetail] = useState<RelayLog | null>(null);
    const [loading, setLoading] = useState(true);
    const [error, setError] = useState<string | null>(null);
    const [request, setRequest] = useState<{ id: number; token: number }>({ id: log.id, token: 0 });

    useEffect(() => {
        let cancelled = false;
        getLogDetail(request.id)
            .then((data) => {
                if (!cancelled) setDetail(data);
            })
            .catch((cause) => {
                if (!cancelled) setError(cause instanceof Error ? cause.message : String(cause));
            })
            .finally(() => {
                if (!cancelled) setLoading(false);
            });
        return () => {
            cancelled = true;
        };
    }, [request]);

    useEffect(() => {
        const trigger = triggerRef.current;
        const previousFocus = document.activeElement as HTMLElement | null;
        closeRef.current?.focus();
        const previousOverflow = document.body.style.overflow;
        document.body.style.overflow = 'hidden';

        const onKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                onClose();
                return;
            }
            if (event.key !== 'Tab' || !panelRef.current) return;
            const focusable = Array.from(
                panelRef.current.querySelectorAll<HTMLElement>(
                    'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
                ),
            ).filter((element) => element.offsetParent !== null);
            if (focusable.length === 0) return;
            const first = focusable[0];
            const last = focusable[focusable.length - 1];
            if (event.shiftKey && document.activeElement === first) {
                event.preventDefault();
                last.focus();
            } else if (!event.shiftKey && document.activeElement === last) {
                event.preventDefault();
                first.focus();
            }
        };

        document.addEventListener('keydown', onKeyDown);
        return () => {
            document.removeEventListener('keydown', onKeyDown);
            document.body.style.overflow = previousOverflow;
            const restoreTarget = trigger ?? previousFocus;
            restoreTarget?.focus();
        };
    }, [onClose, triggerRef]);

    const activeLog = detail ?? log;
    const outcomeClass = classifyLogOutcome(activeLog);
    const recoveredFailures = countRecoveredFailures(activeLog);
    const attempts = activeLog.attempts ?? [];
    const attemptCount = activeLog.total_attempts ?? attempts.length;
    const maxDuration = attempts.reduce((max, attempt) => Math.max(max, attempt.duration), 0);

    return (
        <div className="fixed inset-0 z-50 flex justify-end">
            <div
                className="absolute inset-0 bg-black/50"
                aria-hidden="true"
                onClick={onClose}
            />
            <div
                ref={panelRef}
                role="dialog"
                aria-modal="true"
                aria-labelledby={titleId}
                className="relative flex h-full w-full flex-col overflow-hidden border-l border-border bg-background text-foreground shadow-2xl sm:w-[560px]"
            >
                <div className="flex shrink-0 items-center gap-3 border-b border-border px-5 py-4">
                    <Activity className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                    <h2 id={titleId} className="min-w-0 flex-1 truncate text-sm font-semibold">
                        {t('title')}
                    </h2>
                    <button
                        ref={closeRef}
                        type="button"
                        onClick={onClose}
                        aria-label={t('close')}
                        className="rounded-lg p-1.5 text-muted-foreground hover:bg-muted hover:text-foreground"
                    >
                        <X className="size-4" />
                    </button>
                </div>

                <div className="flex-1 overflow-y-auto px-5 py-4 text-xs">
                    <div className="rounded-2xl border border-border bg-card p-4">
                        <div className="flex flex-wrap items-center gap-2">
                            <span className={cn('rounded-full px-2.5 py-1 text-xs font-semibold', OUTCOME_STYLE_CLASS[outcomeClass])}>
                                {t(OUTCOME_LABEL_KEY[outcomeClass])}
                            </span>
                            <span className="min-w-0 truncate font-medium text-foreground" title={activeLog.request_model_name}>
                                {activeLog.request_model_name}
                            </span>
                            {activeLog.outbound_protocol || activeLog.inbound_protocol ? (
                                <span className="rounded-md bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground">
                                    {activeLog.outbound_protocol || activeLog.inbound_protocol}
                                </span>
                            ) : null}
                        </div>
                        <dl className="mt-3 grid grid-cols-3 gap-2 text-muted-foreground">
                            <div>
                                <dt>{t('attemptCount')}</dt>
                                <dd className="mt-0.5 text-sm font-semibold tabular-nums text-foreground">{attemptCount}</dd>
                            </div>
                            <div>
                                <dt>{t('totalTime')}</dt>
                                <dd className="mt-0.5 text-sm font-semibold tabular-nums text-foreground">{formatMs(activeLog.use_time)}</dd>
                            </div>
                            <div>
                                <dt>{t('firstTokenTime')}</dt>
                                <dd className="mt-0.5 text-sm font-semibold tabular-nums text-foreground">
                                    {activeLog.ftut > 0 ? formatMs(activeLog.ftut) : '—'}
                                </dd>
                            </div>
                        </dl>
                        {recoveredFailures > 0 ? (
                            <p className="mt-3 rounded-lg bg-muted/60 px-3 py-2 text-muted-foreground">
                                {t('recoveredAfterFailures', { count: recoveredFailures })}
                            </p>
                        ) : null}
                    </div>

                    <div className="mt-5">
                        <h3 className="mb-2 text-xs font-semibold text-foreground">{t('waterfallTitle')}</h3>
                        {loading ? (
                            <div className="space-y-2" role="status" aria-label={t('loading')}>
                                {[0, 1, 2].map((index) => (
                                    <div key={index} className="h-12 animate-pulse rounded-xl bg-muted" />
                                ))}
                            </div>
                        ) : error ? (
                            <div className="rounded-xl border border-destructive/40 bg-destructive/10 p-3 text-destructive">
                                <p>{t('loadFailed', { message: error })}</p>
                                <button
                                    type="button"
                                    onClick={() => {
                                        setLoading(true);
                                        setError(null);
                                        setRequest((current) => ({ id: log.id, token: current.token + 1 }));
                                    }}
                                    className="mt-2 inline-flex items-center gap-1 rounded-md border border-current px-2 py-1 text-xs font-medium"
                                >
                                    <RefreshCw className="size-3" />
                                    {t('retry')}
                                </button>
                            </div>
                        ) : attempts.length === 0 ? (
                            <p className="rounded-xl border border-dashed border-border p-3 text-muted-foreground">
                                {t('noAttempts')}
                            </p>
                        ) : (
                            <ol className="space-y-2">
                                {attempts.map((attempt) => (
                                    <AttemptRow
                                        key={attempt.attempt_num}
                                        attempt={attempt}
                                        t={t}
                                        maxDuration={maxDuration}
                                    />
                                ))}
                            </ol>
                        )}
                    </div>
                </div>
            </div>
        </div>
    );
}
