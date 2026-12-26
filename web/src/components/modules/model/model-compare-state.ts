export type AvailabilityFilter = 'all' | 'priced' | 'unpriced';
export type UnifiedSortKey = 'best_usd_asc' | 'name' | 'quote_count_desc';

export type SearchableModel = {
    id: number;
    name: string;
    normalized_name: string;
    aliases: ReadonlyArray<{ alias: string }>;
    route_candidates: ReadonlyArray<{ upstream_model_name: string }>;
};

// ComparableQuote 供行内展开的 /model/pricing/compare 行使用（每百万 token 分项 USD 价）。
export type ComparableQuote = {
    quote_id: number;
    site_id: number;
    site_account_id?: number | null;
    site_name: string;
    site_account_name: string;
    group_key: string;
    observed_at: string;
    stale: boolean;
    manual_override: boolean;
    input_usd?: number | null;
    output_usd?: number | null;
    group_multiplier: number;
    group_multiplier_known: boolean;
};

export type QuoteCheck = 'known' | 'multiplier_unknown' | 'price_unknown';

function finitePositive(value: number | null | undefined): value is number {
    return typeof value === 'number' && Number.isFinite(value) && value >= 0;
}

export function isKnownMultiplierQuote(quote: ComparableQuote): boolean {
    return quote.group_multiplier_known === true
        && finitePositive(quote.output_usd)
        && finitePositive(quote.input_usd);
}

export function getQuoteCheck(quote: ComparableQuote): QuoteCheck {
    if (!finitePositive(quote.output_usd) || !finitePositive(quote.input_usd)) return 'price_unknown';
    if (quote.group_multiplier_known !== true) return 'multiplier_unknown';
    return 'known';
}

// OverviewQuote 来自 /api/v1/model/catalog/prices 的 CatalogPriceSummary。
// cost_usd 是后端算好的每百万 token（输入+输出之和）美元参考成本；
// 不可比行的 cost_usd 在 Go 侧是零值 0，必须先看 comparable === true 才能采用。
export type OverviewQuote = {
    route_candidate_id: number;
    site_id: number;
    comparable: boolean;
    cost_usd?: number;
    upstream_model_name: string;
};

export type OverviewQuoteGroup = {
    canonical_model_id: number;
    prices: ReadonlyArray<OverviewQuote>;
};

export type OverviewCompareEntry = {
    model: SearchableModel;
    searchText: string;
    aliasText: string;
    quotes: OverviewQuote[];
    quoteCount: number;
    comparableQuoteCount: number;
    nonComparableCount: number;
    bestCostUsd: number | null;
    lowestRangeUsd: number | null;
    highestRangeUsd: number | null;
};

export function isComparableOverviewQuote(quote: OverviewQuote): boolean {
    return quote.comparable === true && finitePositive(quote.cost_usd);
}

export function buildOverviewCompareEntries(
    models: ReadonlyArray<SearchableModel>,
    overview: ReadonlyArray<OverviewQuoteGroup>,
): OverviewCompareEntry[] {
    // 严格按后端外键 canonical_model_id 关联，绝不用站点名或文本猜测模型归属。
    const byCanonicalId = new Map<number, OverviewQuote[]>();
    for (const group of overview) {
        if (!Number.isInteger(group.canonical_model_id)) continue;
        const list = byCanonicalId.get(group.canonical_model_id) ?? [];
        for (const quote of group.prices ?? []) list.push(quote);
        byCanonicalId.set(group.canonical_model_id, list);
    }

    return models.map((model) => {
        const quotes = byCanonicalId.get(model.id) ?? [];
        let comparableQuoteCount = 0;
        let nonComparableCount = 0;
        let lowestRangeUsd: number | null = null;
        let highestRangeUsd: number | null = null;
        let bestCostUsd: number | null = null;

        for (const quote of quotes) {
            if (!isComparableOverviewQuote(quote)) {
                nonComparableCount += 1;
                continue;
            }
            comparableQuoteCount += 1;
            const cost = quote.cost_usd as number;
            if (lowestRangeUsd === null || cost < lowestRangeUsd) lowestRangeUsd = cost;
            if (highestRangeUsd === null || cost > highestRangeUsd) highestRangeUsd = cost;
            if (bestCostUsd === null || cost < bestCostUsd) bestCostUsd = cost;
        }

        const aliases = model.aliases.map((alias) => alias.alias);
        const upstreamNames = model.route_candidates.map((candidate) => candidate.upstream_model_name);
        return {
            model,
            searchText: [model.name, model.normalized_name, ...aliases, ...upstreamNames]
                .join(' ')
                .toLowerCase(),
            aliasText: [...aliases, ...upstreamNames].join(' · '),
            quotes,
            quoteCount: quotes.length,
            comparableQuoteCount,
            nonComparableCount,
            bestCostUsd,
            lowestRangeUsd,
            highestRangeUsd,
        };
    });
}

export function filterOverviewCompareEntries(
    entries: ReadonlyArray<OverviewCompareEntry>,
    availability: AvailabilityFilter,
    query: string,
): OverviewCompareEntry[] {
    const keyword = query.trim().toLowerCase();
    return entries.filter((entry) => {
        if (availability === 'priced' && entry.comparableQuoteCount === 0) return false;
        if (availability === 'unpriced' && entry.comparableQuoteCount > 0) return false;
        if (keyword && !entry.searchText.includes(keyword)) return false;
        return true;
    });
}

export function sortOverviewCompareEntries(
    entries: ReadonlyArray<OverviewCompareEntry>,
    sortKey: UnifiedSortKey,
): OverviewCompareEntry[] {
    return [...entries].sort((left, right) => {
        if (sortKey === 'name') {
            return left.model.name.localeCompare(right.model.name)
                || left.model.id - right.model.id;
        }
        if (sortKey === 'quote_count_desc') {
            return right.quoteCount - left.quoteCount
                || left.model.name.localeCompare(right.model.name)
                || left.model.id - right.model.id;
        }
        const leftPrice = left.bestCostUsd;
        const rightPrice = right.bestCostUsd;
        if (leftPrice !== null && rightPrice !== null && leftPrice !== rightPrice) {
            return leftPrice - rightPrice;
        }
        if (leftPrice !== null && rightPrice === null) return -1;
        if (leftPrice === null && rightPrice !== null) return 1;
        return left.model.name.localeCompare(right.model.name)
            || left.model.id - right.model.id;
    });
}

export function selectOverviewCompareEntries(
    models: ReadonlyArray<SearchableModel>,
    overview: ReadonlyArray<OverviewQuoteGroup>,
    options: { availability: AvailabilityFilter; query: string; sortKey: UnifiedSortKey },
): OverviewCompareEntry[] {
    const entries = buildOverviewCompareEntries(models, overview);
    const filtered = filterOverviewCompareEntries(entries, options.availability, options.query);
    return sortOverviewCompareEntries(filtered, options.sortKey);
}
