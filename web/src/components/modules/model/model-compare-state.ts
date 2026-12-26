export type AvailabilityFilter = 'all' | 'priced' | 'unpriced';
export type UnifiedSortKey = 'best_usd_asc' | 'name' | 'quote_count_desc';

export type SearchableModel = {
    id: number;
    name: string;
    normalized_name: string;
    aliases: ReadonlyArray<{ alias: string }>;
    route_candidates: ReadonlyArray<{ upstream_model_name: string }>;
};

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

export type CanonicalCompareEntry = {
    model: SearchableModel;
    searchText: string;
    aliasText: string;
    quotes: ComparableQuote[];
    quoteCount: number;
    knownQuoteCount: number;
    unknownMultiplierCount: number;
    unknownPriceCount: number;
    bestQuote: ComparableQuote | null;
    bestOutputUsd: number | null;
    bestInputUsd: number | null;
    lowestRangeUsd: number | null;
    highestRangeUsd: number | null;
};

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

export function buildCanonicalCompareEntries(
    models: ReadonlyArray<SearchableModel>,
    quotesByModel: ReadonlyMap<string, ReadonlyArray<ComparableQuote>>,
): CanonicalCompareEntry[] {
    return models.map((model) => {
        const quotes = [...(quotesByModel.get(model.name) ?? [])];
        const knownQuotes = quotes.filter(isKnownMultiplierQuote);
        let unknownMultiplierCount = 0;
        let unknownPriceCount = 0;
        for (const quote of quotes) {
            const check = getQuoteCheck(quote);
            if (check === 'multiplier_unknown') unknownMultiplierCount += 1;
            if (check === 'price_unknown') unknownPriceCount += 1;
        }
        let bestQuote: ComparableQuote | null = null;
        let lowestRangeUsd: number | null = null;
        let highestRangeUsd: number | null = null;

        for (const quote of knownQuotes) {
            const outputUsd = quote.output_usd as number;
            if (lowestRangeUsd === null || outputUsd < lowestRangeUsd) lowestRangeUsd = outputUsd;
            if (highestRangeUsd === null || outputUsd > highestRangeUsd) highestRangeUsd = outputUsd;
            if (
                bestQuote === null
                || outputUsd < (bestQuote.output_usd as number)
                || (outputUsd === bestQuote.output_usd && quote.quote_id < bestQuote.quote_id)
            ) {
                bestQuote = quote;
            }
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
            knownQuoteCount: knownQuotes.length,
            unknownMultiplierCount,
            unknownPriceCount,
            bestQuote,
            bestOutputUsd: bestQuote ? (bestQuote.output_usd as number) : null,
            bestInputUsd: bestQuote ? (bestQuote.input_usd as number) : null,
            lowestRangeUsd,
            highestRangeUsd,
        };
    });
}

export function filterCanonicalCompareEntries(
    entries: ReadonlyArray<CanonicalCompareEntry>,
    availability: AvailabilityFilter,
    query: string,
): CanonicalCompareEntry[] {
    const keyword = query.trim().toLowerCase();
    return entries.filter((entry) => {
        if (availability === 'priced' && entry.quoteCount === 0) return false;
        if (availability === 'unpriced' && entry.quoteCount > 0) return false;
        if (keyword && !entry.searchText.includes(keyword)) return false;
        return true;
    });
}

export function sortCanonicalCompareEntries(
    entries: ReadonlyArray<CanonicalCompareEntry>,
    sortKey: UnifiedSortKey,
): CanonicalCompareEntry[] {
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
        const leftPrice = left.bestOutputUsd;
        const rightPrice = right.bestOutputUsd;
        if (leftPrice !== null && rightPrice !== null && leftPrice !== rightPrice) {
            return leftPrice - rightPrice;
        }
        if (leftPrice !== null && rightPrice === null) return -1;
        if (leftPrice === null && rightPrice !== null) return 1;
        return left.model.name.localeCompare(right.model.name)
            || left.model.id - right.model.id;
    });
}

export function selectCanonicalCompareEntries(
    models: ReadonlyArray<SearchableModel>,
    quotesByModel: ReadonlyMap<string, ReadonlyArray<ComparableQuote>>,
    options: { availability: AvailabilityFilter; query: string; sortKey: UnifiedSortKey },
): CanonicalCompareEntry[] {
    const entries = buildCanonicalCompareEntries(models, quotesByModel);
    const filtered = filterCanonicalCompareEntries(entries, options.availability, options.query);
    return sortCanonicalCompareEntries(filtered, options.sortKey);
}
