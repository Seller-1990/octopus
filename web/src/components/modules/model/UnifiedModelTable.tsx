'use client';

import { useMemo, useState } from 'react';
import { AlertCircle, ChevronDown, ChevronRight, RefreshCw, Search, SearchX } from 'lucide-react';
import { useTranslations } from 'next-intl';
import { usePriceCompare } from '@/api/endpoints/model-pricing';
import {
    useModelCatalog,
    useSyncModelCatalog,
} from '@/api/endpoints/model-catalog';
import { toast } from '@/components/common/Toast';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { cn } from '@/lib/utils';
import {
    type AvailabilityFilter,
    type CanonicalCompareEntry,
    type ComparableQuote,
    type UnifiedSortKey,
    buildCanonicalCompareEntries,
    filterCanonicalCompareEntries,
    getQuoteCheck,
    sortCanonicalCompareEntries,
} from './model-compare-state';
import { formatUSD, PriceComparePanel } from './PriceComparePanel';

function errorMessage(error: unknown) {
    return error instanceof Error ? error.message : String(error);
}

function quoteKey(quote: ComparableQuote): string {
    return `${quote.site_id}:${quote.site_account_id ?? ''}:${quote.group_key}:${quote.quote_id}`;
}

export function UnifiedModelTable({
    initialExpandedModel,
}: {
    initialExpandedModel?: string | null;
}) {
    const t = useTranslations('model.workspace');
    const tu = useTranslations('model.unified');
    const catalog = useModelCatalog();
    const syncCatalog = useSyncModelCatalog();

    const [availability, setAvailability] = useState<AvailabilityFilter>('all');
    const [query, setQuery] = useState('');
    const [sortKey, setSortKey] = useState<UnifiedSortKey>('best_usd_asc');
    const [expandedModel, setExpandedModel] = useState<string | null>(initialExpandedModel ?? null);
    const [detailModel, setDetailModel] = useState<string | null>(null);

    const aliasToCanonical = useMemo(() => {
        const map = new Map<string, string>();
        for (const model of catalog.data ?? []) {
            map.set(model.name.toLowerCase(), model.name);
            for (const alias of model.aliases) map.set(alias.alias.toLowerCase(), model.name);
            for (const candidate of model.route_candidates) {
                map.set(candidate.upstream_model_name.toLowerCase(), model.name);
            }
        }
        return map;
    }, [catalog.data]);

    // 全量比价行与 PriceComparePanel 共用 usePriceCompare，零新增价格公式。
    const { data: compareData } = usePriceCompare('');
    const quotesByModel = useMemo(() => {
        const map = new Map<string, ComparableQuote[]>();
        for (const row of compareData?.rows ?? []) {
            const canonical = aliasToCanonical.get(row.site_name.toLowerCase());
            if (!canonical) continue;
            const list = map.get(canonical) ?? [];
            list.push(row);
            map.set(canonical, list);
        }
        return map;
    }, [compareData?.rows, aliasToCanonical]);

    const entries = useMemo(
        () => buildCanonicalCompareEntries(catalog.data ?? [], quotesByModel),
        [catalog.data, quotesByModel],
    );
    const visible = useMemo(
        () => sortCanonicalCompareEntries(
            filterCanonicalCompareEntries(entries, availability, query),
            sortKey,
        ),
        [entries, availability, query, sortKey],
    );

    const sync = () => {
        syncCatalog.mutate(undefined, {
            onSuccess: (result) =>
                toast.success(t('syncComplete'), {
                    description: t('syncResult', {
                        canonical: result.canonical_created,
                        candidates: result.candidates_created + result.candidates_updated,
                    }),
                }),
            onError: (error) => toast.error(t('syncFailed'), { description: errorMessage(error) }),
        });
    };

    const segments: Array<{ id: AvailabilityFilter; label: string; count: number }> = [
        { id: 'all', label: tu('filter.all'), count: entries.length },
        { id: 'priced', label: tu('filter.priced'), count: entries.filter((entry) => entry.quoteCount > 0).length },
        { id: 'unpriced', label: tu('filter.unpriced'), count: entries.filter((entry) => entry.quoteCount === 0).length },
    ];

    return (
        <div className="flex h-full min-h-0 flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-2 px-1">
                <div>
                    <h2 className="text-sm font-semibold">{tu('title')}</h2>
                    <p className="text-xs tabular-nums text-muted-foreground">
                        {tu('modelCount', { count: visible.length })}
                    </p>
                </div>
                <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    aria-label={tu('sync')}
                    title={tu('sync')}
                    onClick={sync}
                    disabled={syncCatalog.isPending}
                >
                    <RefreshCw className={cn(syncCatalog.isPending && 'animate-spin')} />
                </Button>
            </div>

            <div className="flex flex-wrap items-center gap-2 shrink-0">
                <div role="group" aria-label={tu('filter.ariaLabel')} className="inline-flex rounded-lg border bg-card p-1">
                    {segments.map((segment) => {
                        const active = availability === segment.id;
                        return (
                            <button
                                key={segment.id}
                                type="button"
                                aria-pressed={active}
                                onClick={() => setAvailability(segment.id)}
                                className={cn(
                                    'inline-flex min-h-8 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition-colors',
                                    active
                                        ? 'bg-primary text-primary-foreground'
                                        : 'text-muted-foreground hover:bg-muted hover:text-foreground',
                                )}
                            >
                                {segment.label}
                                <span className="tabular-nums opacity-75">{segment.count}</span>
                            </button>
                        );
                    })}
                </div>

                <div className="relative min-w-[200px] flex-1">
                    <Search className="text-muted-foreground absolute top-1/2 left-3 size-4 -translate-y-1/2" />
                    <Input
                        value={query}
                        onChange={(event) => setQuery(event.target.value)}
                        placeholder={tu('searchPlaceholder')}
                        aria-label={tu('searchPlaceholder')}
                        className="pl-9"
                    />
                </div>

                <label className="inline-flex min-h-9 items-center gap-2 rounded-md border bg-card px-2.5 text-xs text-muted-foreground">
                    <span className="shrink-0">{tu('sortLabel')}</span>
                    <select
                        value={sortKey}
                        onChange={(event) => setSortKey(event.target.value as UnifiedSortKey)}
                        aria-label={tu('sortLabel')}
                        className="bg-transparent py-1 text-xs font-medium text-foreground outline-none"
                    >
                        <option value="best_usd_asc">{tu('sort.bestUsdAsc')}</option>
                        <option value="name">{tu('sort.name')}</option>
                        <option value="quote_count_desc">{tu('sort.quoteCountDesc')}</option>
                    </select>
                </label>
            </div>

            {catalog.error && !catalog.data ? (
                <div role="alert" className="rounded-md border border-destructive/30 bg-destructive/10 p-4 text-sm text-destructive">
                    <AlertCircle className="mb-2 size-4" />
                    <p>{tu('loadFailed', { message: errorMessage(catalog.error) })}</p>
                    <Button type="button" variant="outline" size="sm" className="mt-3" onClick={() => void catalog.refetch()}>
                        {tu('retry')}
                    </Button>
                </div>
            ) : (
                <div className="min-h-0 flex-1 overflow-y-auto rounded-lg border bg-card">
                    <table className="w-full min-w-[900px] text-sm">
                        <thead className={cn('bg-muted/50 text-muted-foreground text-xs', 'sticky top-0 z-10')}>
                            <tr>
                                <th className="px-3 py-2 text-left">{tu('columns.model')}</th>
                                <th className="px-3 py-2 text-right">{tu('columns.quotes')}</th>
                                <th className="px-3 py-2 text-right">{tu('columns.bestOutput')}</th>
                                <th className="px-3 py-2 text-right">{tu('columns.range')}</th>
                                <th className="px-3 py-2 text-right">{tu('columns.action')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {visible.map((entry) => (
                                <CanonicalPriceRow
                                    key={entry.model.id}
                                    entry={entry}
                                    expanded={expandedModel === entry.model.name}
                                    onToggle={() => setExpandedModel((current) =>
                                        current === entry.model.name ? null : entry.model.name)}
                                    onOpenDetail={() => setDetailModel(entry.model.name)}
                                />
                            ))}
                        </tbody>
                    </table>
                    {!catalog.isLoading && visible.length === 0 ? (
                        <div className="grid min-h-40 place-items-center px-4 text-center text-sm text-muted-foreground">
                            <div>
                                <SearchX className="mx-auto mb-2 size-5" />
                                {tu('empty')}
                            </div>
                        </div>
                    ) : null}
                </div>
            )}
            <div className="h-1 pb-24 md:hidden" aria-hidden />
            {detailModel ? (
                <DetailCompareDialog key={detailModel} model={detailModel} onClose={() => setDetailModel(null)} />
            ) : null}
        </div>
    );
}

function CanonicalPriceRow({
    entry,
    expanded,
    onToggle,
    onOpenDetail,
}: {
    entry: CanonicalCompareEntry;
    expanded: boolean;
    onToggle: () => void;
    onOpenDetail: () => void;
}) {
    const tu = useTranslations('model.unified');
    const tp = useTranslations('model.priceCompare');
    const panelId = `model-compare-inline-${entry.model.id}`;
    const pendingCount = entry.unknownMultiplierCount + entry.unknownPriceCount;

    return (
        <>
            <tr className={cn('border-t align-middle', expanded && 'bg-muted/40')}>
                <td className="px-3 py-2">
                    <div className="min-w-0">
                        <div className="flex flex-wrap items-center gap-1.5">
                            <span className="font-medium">{entry.model.name}</span>
                            {entry.quoteCount === 0 ? (
                                <Badge variant="outline">{tu('badge.unpriced')}</Badge>
                            ) : null}
                            {pendingCount > 0 ? (
                                <Badge variant="secondary">
                                    {tu('badge.pendingMultiplier', { count: pendingCount })}
                                </Badge>
                            ) : null}
                        </div>
                        {entry.aliasText ? (
                            <p className="text-muted-foreground mt-0.5 max-w-xl truncate text-xs" title={entry.aliasText}>
                                {entry.aliasText}
                            </p>
                        ) : null}
                    </div>
                </td>
                <td className="px-3 py-2 text-right tabular-nums">
                    <span className="font-medium">{entry.quoteCount}</span>
                    <span className="text-muted-foreground text-xs"> / {entry.model.route_candidates.length}</span>
                </td>
                <td className="px-3 py-2 text-right font-medium tabular-nums">
                    {formatUSD(entry.bestOutputUsd)}
                </td>
                <td className="px-3 py-2 text-right whitespace-nowrap tabular-nums">
                    {formatRange(entry.lowestRangeUsd, entry.highestRangeUsd)}
                </td>
                <td className="px-3 py-2 text-right">
                    <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        aria-expanded={expanded}
                        aria-controls={panelId}
                        onClick={onToggle}
                    >
                        {tu('compareInline')}
                        {expanded ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
                    </Button>
                </td>
            </tr>
            {expanded ? (
                <tr className="border-t">
                    <td colSpan={5} className="bg-muted/20 px-4 py-3">
                        <div id={panelId} className="space-y-2">
                            <InlineCompare
                                modelName={entry.model.name}
                                onOpenDetail={onOpenDetail}
                                multiplierUnknownLabel={tp('multiplierUnknown')}
                                priceUnknownLabel={tu('badge.priceUnknown')}
                                summaryLabel={tu('inline.summary')}
                                emptyLabel={tu('inline.empty')}
                                detailLabel={tu('openDetail')}
                            />
                        </div>
                    </td>
                </tr>
            ) : null}
        </>
    );
}

function formatRange(min: number | null, max: number | null) {
    if (min === null || max === null) return '—';
    return min === max ? formatUSD(min) : `${formatUSD(min)} – ${formatUSD(max)}`;
}

function sortInlineQuotes(quotes: ReadonlyArray<ComparableQuote>): ComparableQuote[] {
    const rank = { known: 0, multiplier_unknown: 1, price_unknown: 2 };
    return [...quotes].sort((left, right) =>
        rank[getQuoteCheck(left)] - rank[getQuoteCheck(right)]
        || (left.output_usd ?? Infinity) - (right.output_usd ?? Infinity)
        || left.quote_id - right.quote_id);
}

function InlineCompare({
    modelName,
    onOpenDetail,
    multiplierUnknownLabel,
    priceUnknownLabel,
    summaryLabel,
    emptyLabel,
    detailLabel,
}: {
    modelName: string;
    onOpenDetail: () => void;
    multiplierUnknownLabel: string;
    priceUnknownLabel: string;
    summaryLabel: string;
    emptyLabel: string;
    detailLabel: string;
}) {
    const tp = useTranslations('model.priceCompare');
    const tu = useTranslations('model.unified');
    const { data, isFetching, isError } = usePriceCompare(modelName);
    const rows = useMemo(() => sortInlineQuotes(data?.rows ?? []), [data?.rows]);
    const summary = data?.summary;
    const knownCheapestId = useMemo(() => {
        let best: ComparableQuote | null = null;
        for (const row of rows) {
            if (getQuoteCheck(row) !== 'known') continue;
            if (!best || (row.output_usd as number) < (best.output_usd as number)) best = row;
        }
        return best?.quote_id ?? null;
    }, [rows]);

    return (
        <div className="space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="text-muted-foreground flex flex-wrap items-center gap-2 text-xs">
                    <span>{summaryLabel}</span>
                    {summary && summary.row_count > 0 ? (
                        <span className="tabular-nums">
                            {formatUSD(summary.min_output_usd)} / {formatUSD(summary.median_output_usd)} / {formatUSD(summary.max_output_usd)}
                        </span>
                    ) : null}
                </div>
                <Button type="button" variant="ghost" size="sm" onClick={onOpenDetail}>
                    {detailLabel}
                </Button>
            </div>

            {isFetching && rows.length === 0 ? (
                <p className="text-muted-foreground text-xs">{tu('inline.loading')}</p>
            ) : null}
            {isError ? (
                <p role="alert" className="text-destructive text-xs">{tu('inline.loadFailed')}</p>
            ) : null}
            {rows.length > 0 ? (
                <div className="overflow-x-auto rounded-md border bg-card">
                    <table className="w-full min-w-[760px] text-xs">
                        <thead className="bg-muted/40 text-muted-foreground">
                            <tr>
                                <th className="px-2.5 py-1.5 text-left">{tp('columns.site')}</th>
                                <th className="px-2.5 py-1.5 text-left">{tp('columns.group')}</th>
                                <th className="px-2.5 py-1.5 text-right">{tp('columns.groupMultiplier')}</th>
                                <th className="px-2.5 py-1.5 text-right">{tp('columns.inputUSD')}</th>
                                <th className="px-2.5 py-1.5 text-right">{tp('columns.outputUSD')}</th>
                                <th className="px-2.5 py-1.5 text-right">{tp('columns.observedAt')}</th>
                            </tr>
                        </thead>
                        <tbody>
                            {rows.map((row) => {
                                const check = getQuoteCheck(row);
                                return (
                                    <tr
                                        key={quoteKey(row)}
                                        className={cn('border-t', check === 'known' && row.quote_id === knownCheapestId && 'bg-primary/5 font-medium')}
                                    >
                                        <td className="px-2.5 py-1.5">
                                            <div className="flex items-center gap-1.5">
                                                <span>{row.site_name || `#${row.site_id}`}</span>
                                                {row.site_account_name ? (
                                                    <span className="text-muted-foreground">/ {row.site_account_name}</span>
                                                ) : null}
                                                {check === 'known' && row.quote_id === knownCheapestId ? (
                                                    <Badge variant="secondary">{tp('cheapest')}</Badge>
                                                ) : null}
                                            </div>
                                        </td>
                                        <td className="px-2.5 py-1.5">
                                            <div className="flex items-center gap-1.5">
                                                <span>{row.group_key}</span>
                                                {row.manual_override ? (
                                                    <Badge variant="outline">{tp('manual')}</Badge>
                                                ) : null}
                                            </div>
                                        </td>
                                        <td className="px-2.5 py-1.5 text-right tabular-nums">
                                            {row.group_multiplier}×
                                            {check === 'multiplier_unknown' ? (
                                                <span className="text-muted-foreground ml-1">({multiplierUnknownLabel})</span>
                                            ) : null}
                                            {check === 'price_unknown' ? (
                                                <span className="text-muted-foreground ml-1">({priceUnknownLabel})</span>
                                            ) : null}
                                        </td>
                                        <td className="px-2.5 py-1.5 text-right tabular-nums">
                                            {formatUSD(row.input_usd)}
                                        </td>
                                        <td className="px-2.5 py-1.5 text-right tabular-nums">{formatUSD(row.output_usd)}</td>
                                        <td className={cn('px-2.5 py-1.5 text-right whitespace-nowrap', row.stale && 'text-muted-foreground')}>
                                            {new Date(row.observed_at).toLocaleString()}
                                            {row.stale ? ` (${tp('stale')})` : null}
                                        </td>
                                    </tr>
                                );
                            })}
                        </tbody>
                    </table>
                </div>
            ) : !isFetching ? (
                <p className="text-muted-foreground text-xs">{emptyLabel}</p>
            ) : null}
        </div>
    );
}

function DetailCompareDialog({ model, onClose }: { model: string; onClose: () => void }) {
    const tu = useTranslations('model.unified');
    return (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4" role="dialog" aria-modal="true" aria-label={tu('detailTitle')}>
            <div className="flex max-h-[90vh] w-full max-w-6xl flex-col gap-3 rounded-xl border bg-background p-4 shadow-xl">
                <div className="flex items-center justify-between gap-3">
                    <h3 className="text-sm font-semibold">{tu('detailTitle')} · {model}</h3>
                    <Button type="button" variant="ghost" size="sm" onClick={onClose}>
                        {tu('closeDetail')}
                    </Button>
                </div>
                <div className="min-h-0 flex-1 overflow-hidden">
                    <PriceComparePanel initialModel={model} />
                </div>
            </div>
        </div>
    );
}
