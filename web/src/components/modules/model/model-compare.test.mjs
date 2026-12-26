import assert from 'node:assert/strict';
import test from 'node:test';

import {
    buildOverviewCompareEntries,
    filterOverviewCompareEntries,
    getQuoteCheck,
    isKnownMultiplierQuote,
    selectOverviewCompareEntries,
    sortOverviewCompareEntries,
} from './model-compare-state.ts';

function makeModel(id, name, aliases = [], upstreams = []) {
    return {
        id,
        name,
        normalized_name: name.toLowerCase(),
        aliases: aliases.map((alias) => ({ alias })),
        route_candidates: upstreams.map((upstream_model_name) => ({ upstream_model_name })),
    };
}

function makeOverviewQuote(overrides = {}) {
    return {
        route_candidate_id: 1,
        site_id: 10,
        comparable: true,
        cost_usd: 5,
        upstream_model_name: 'up',
        ...overrides,
    };
}

test('non-comparable zero-cost sentinel rows never become the cheapest reference price', () => {
    const model = makeModel(1, 'gpt-5');
    const overview = [{
        canonical_model_id: 1,
        prices: [
            makeOverviewQuote({ route_candidate_id: 11, comparable: false, cost_usd: 0 }),
            makeOverviewQuote({ route_candidate_id: 12, comparable: false, cost_usd: undefined }),
            makeOverviewQuote({ route_candidate_id: 13, comparable: true, cost_usd: 8 }),
            makeOverviewQuote({ route_candidate_id: 14, comparable: true, cost_usd: 6 }),
        ],
    }];
    const [entry] = buildOverviewCompareEntries([model], overview);
    assert.equal(entry.quoteCount, 4);
    assert.equal(entry.comparableQuoteCount, 2);
    assert.equal(entry.nonComparableCount, 2);
    assert.equal(entry.bestCostUsd, 6);
    assert.equal(entry.lowestRangeUsd, 6);
    assert.equal(entry.highestRangeUsd, 8);
});

test('all-non-comparable quotes leave best price and range null', () => {
    const model = makeModel(1, 'unknown-only');
    const overview = [{
        canonical_model_id: 1,
        prices: [makeOverviewQuote({ comparable: false, cost_usd: 0 })],
    }];
    const [entry] = buildOverviewCompareEntries([model], overview);
    assert.equal(entry.quoteCount, 1);
    assert.equal(entry.comparableQuoteCount, 0);
    assert.equal(entry.bestCostUsd, null);
    assert.equal(entry.lowestRangeUsd, null);
    assert.equal(entry.highestRangeUsd, null);
});

test('association is strictly by numeric canonical_model_id not site or text names', () => {
    const models = [makeModel(1, 'alpha'), makeModel(2, 'beta')];
    const overview = [{
        canonical_model_id: 2,
        prices: [makeOverviewQuote({ site_id: 999, cost_usd: 3, upstream_model_name: 'totally-unrelated' })],
    }];
    const [a, b] = buildOverviewCompareEntries(models, overview);
    assert.equal(a.quoteCount, 0);
    assert.equal(a.bestCostUsd, null);
    assert.equal(b.quoteCount, 1);
    assert.equal(b.bestCostUsd, 3);
});

test('availability segments split comparable priced and unpriced models exactly', () => {
    const models = [makeModel(1, 'a'), makeModel(2, 'b'), makeModel(3, 'c')];
    const overview = [
        { canonical_model_id: 1, prices: [makeOverviewQuote({ cost_usd: 2 })] },
        { canonical_model_id: 3, prices: [makeOverviewQuote({ comparable: false, cost_usd: 0 })] },
    ];
    const entries = buildOverviewCompareEntries(models, overview);
    assert.deepEqual(
        filterOverviewCompareEntries(entries, 'priced', '').map((entry) => entry.model.name),
        ['a'],
    );
    assert.deepEqual(
        filterOverviewCompareEntries(entries, 'unpriced', '').map((entry) => entry.model.name),
        ['b', 'c'],
    );
    assert.equal(filterOverviewCompareEntries(entries, 'all', '').length, 3);
});

test('price range uses comparable cost_usd only and handles empty deterministically', () => {
    const models = [makeModel(1, 'empty'), makeModel(2, 'single'), makeModel(3, 'range')];
    const overview = [
        { canonical_model_id: 2, prices: [makeOverviewQuote({ cost_usd: 4.5 })] },
        {
            canonical_model_id: 3,
            prices: [
                makeOverviewQuote({ cost_usd: 8 }),
                makeOverviewQuote({ cost_usd: 1.25 }),
                makeOverviewQuote({ comparable: false, cost_usd: 0 }),
                makeOverviewQuote({ cost_usd: 3 }),
            ],
        },
    ];
    const entries = buildOverviewCompareEntries(models, overview);
    assert.deepEqual(
        entries.map((entry) => [entry.lowestRangeUsd, entry.highestRangeUsd]),
        [[null, null], [4.5, 4.5], [1.25, 8]],
    );
});

test('sorting is stable by name tie-break for bestCostUsd and quote count', () => {
    const models = [makeModel(1, 'zebra'), makeModel(2, 'alpha'), makeModel(3, 'mute'), makeModel(4, 'beta')];
    const overview = [
        { canonical_model_id: 1, prices: [makeOverviewQuote({ cost_usd: 5 }), makeOverviewQuote({ cost_usd: 9 })] },
        { canonical_model_id: 2, prices: [makeOverviewQuote({ cost_usd: 5 })] },
        { canonical_model_id: 3, prices: [makeOverviewQuote({ cost_usd: 20 })] },
        { canonical_model_id: 4, prices: [makeOverviewQuote({ cost_usd: 2 })] },
    ];
    const entries = buildOverviewCompareEntries(models, overview);
    assert.deepEqual(
        sortOverviewCompareEntries(entries, 'best_usd_asc').map((entry) => entry.model.name),
        ['beta', 'alpha', 'zebra', 'mute'],
    );
    assert.deepEqual(
        sortOverviewCompareEntries(entries, 'quote_count_desc').map((entry) => entry.model.name),
        ['zebra', 'alpha', 'beta', 'mute'],
    );
    assert.deepEqual(
        sortOverviewCompareEntries(entries, 'name').map((entry) => entry.model.name),
        ['alpha', 'beta', 'mute', 'zebra'],
    );
});

test('search matches canonical name, aliases and upstream channel model names', () => {
    const models = [
        makeModel(1, 'gpt-5', ['gpt5-chat'], ['azure/gpt-5-pro', 'openai/gpt-5']),
        makeModel(2, 'claude-sonnet'),
    ];
    const overview = [{ canonical_model_id: 1, prices: [makeOverviewQuote({ cost_usd: 4 })] }];
    for (const keyword of ['gpt-5', 'GPT5-CHAT', 'azure/gpt-5-pro', 'openai/gpt-5']) {
        const result = selectOverviewCompareEntries(models, overview, {
            availability: 'all',
            query: keyword,
            sortKey: 'best_usd_asc',
        });
        assert.deepEqual(result.map((entry) => entry.model.id), [1], keyword);
    }
});

test('inline per-model price compare still rejects unknown multiplier and unknown prices', () => {
    const base = {
        quote_id: 1,
        site_id: 1,
        site_name: 's',
        site_account_name: 'a',
        group_key: 'g',
        observed_at: '2026-12-26T00:00:00Z',
        stale: false,
        manual_override: false,
        group_multiplier: 1,
    };
    assert.equal(isKnownMultiplierQuote({ ...base, input_usd: 1, output_usd: 2, group_multiplier_known: false }), false);
    assert.equal(getQuoteCheck({ ...base, input_usd: 1, output_usd: 2, group_multiplier_known: false }), 'multiplier_unknown');
    assert.equal(getQuoteCheck({ ...base, input_usd: null, output_usd: 2, group_multiplier_known: true }), 'price_unknown');
    assert.equal(getQuoteCheck({ ...base, input_usd: 1, output_usd: 2, group_multiplier_known: true }), 'known');
});
