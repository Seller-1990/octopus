import assert from 'node:assert/strict';
import test from 'node:test';

import {
    buildCanonicalCompareEntries,
    filterCanonicalCompareEntries,
    isKnownMultiplierQuote,
    selectCanonicalCompareEntries,
    sortCanonicalCompareEntries,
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

function makeQuote(quote_id, overrides = {}) {
    return {
        quote_id,
        site_id: quote_id,
        site_name: `site-${quote_id}`,
        site_account_name: '',
        group_key: 'default',
        observed_at: '2026-12-26T00:00:00Z',
        stale: false,
        manual_override: false,
        input_usd: 1,
        output_usd: 2,
        group_multiplier: 1,
        group_multiplier_known: true,
        ...overrides,
    };
}

test('unknown multiplier and invalid prices never become the lowest effective price', () => {
    const model = makeModel(1, 'gpt-5');
    const quotes = [
        makeQuote(1, { output_usd: 0.2, input_usd: 0.1, group_multiplier_known: false, group_multiplier: 0.2 }),
        makeQuote(2, { output_usd: null, input_usd: null, group_multiplier_known: true }),
        makeQuote(3, { output_usd: 3, input_usd: 1.5 }),
        makeQuote(4, { output_usd: 2, input_usd: 1 }),
    ];
    const [entry] = buildCanonicalCompareEntries([model], new Map([['gpt-5', quotes]]));

    assert.equal(isKnownMultiplierQuote(quotes[0]), false);
    assert.equal(entry.quoteCount, 4);
    assert.equal(entry.knownQuoteCount, 2);
    assert.equal(entry.unknownMultiplierCount, 1);
    assert.equal(entry.unknownPriceCount, 1);
    assert.equal(entry.bestQuote.quote_id, 4);
    assert.equal(entry.bestOutputUsd, 2);
    assert.equal(entry.lowestRangeUsd, 2);
    assert.equal(entry.highestRangeUsd, 3);
});

test('all-unknown-multiplier quotes leave the best price empty without inventing a range', () => {
    const model = makeModel(1, 'only-unknown');
    const quotes = [makeQuote(1, { group_multiplier_known: false })];
    const [entry] = buildCanonicalCompareEntries([model], new Map([['only-unknown', quotes]]));

    assert.equal(entry.quoteCount, 1);
    assert.equal(entry.knownQuoteCount, 0);
    assert.equal(entry.bestQuote, null);
    assert.equal(entry.bestOutputUsd, null);
    assert.equal(entry.lowestRangeUsd, null);
    assert.equal(entry.highestRangeUsd, null);
});

test('availability segments split priced and unpriced models exactly', () => {
    const models = [makeModel(1, 'a'), makeModel(2, 'b'), makeModel(3, 'c')];
    const byModel = new Map([['a', [makeQuote(1)]]]);
    const entries = buildCanonicalCompareEntries(models, byModel);

    assert.deepEqual(
        filterCanonicalCompareEntries(entries, 'priced', '').map((entry) => entry.model.name),
        ['a'],
    );
    assert.deepEqual(
        filterCanonicalCompareEntries(entries, 'unpriced', '').map((entry) => entry.model.name),
        ['b', 'c'],
    );
    assert.equal(filterCanonicalCompareEntries(entries, 'all', '').length, 3);
});

test('price range uses only known quotes and handles empty quotes deterministically', () => {
    const models = [makeModel(1, 'empty'), makeModel(2, 'single'), makeModel(3, 'range')];
    const byModel = new Map([
        ['single', [makeQuote(1, { output_usd: 4.5 })]],
        ['range', [
            makeQuote(2, { output_usd: 8 }),
            makeQuote(3, { output_usd: 1.25 }),
            makeQuote(4, { output_usd: 3 }),
        ]],
    ]);
    const entries = buildCanonicalCompareEntries(models, byModel);

    assert.deepEqual(
        entries.map((entry) => [entry.lowestRangeUsd, entry.highestRangeUsd]),
        [[null, null], [4.5, 4.5], [1.25, 8]],
    );
});

test('sorting is stable by name tie-break for price and quote count', () => {
    const models = [
        makeModel(1, 'zebra'),
        makeModel(2, 'alpha'),
        makeModel(3, 'mute'),
        makeModel(4, 'beta'),
    ];
    const byModel = new Map([
        ['zebra', [makeQuote(1, { output_usd: 5 }), makeQuote(2, { output_usd: 9 })]],
        ['alpha', [makeQuote(3, { output_usd: 5 })]],
        ['mute', [makeQuote(4, { output_usd: 20 })]],
        ['beta', [makeQuote(5, { output_usd: 2 })]],
    ]);
    const entries = buildCanonicalCompareEntries(models, byModel);

    assert.deepEqual(
        sortCanonicalCompareEntries(entries, 'best_usd_asc').map((entry) => entry.model.name),
        ['beta', 'alpha', 'zebra', 'mute'],
    );
    assert.deepEqual(
        sortCanonicalCompareEntries(entries, 'quote_count_desc').map((entry) => entry.model.name),
        ['zebra', 'alpha', 'beta', 'mute'],
    );
    assert.deepEqual(
        sortCanonicalCompareEntries(entries, 'name').map((entry) => entry.model.name),
        ['alpha', 'beta', 'mute', 'zebra'],
    );
});

test('search matches canonical name, aliases and upstream channel model names', () => {
    const models = [
        makeModel(1, 'gpt-5', ['gpt5-chat'], ['azure/gpt-5-pro', 'openai/gpt-5']),
        makeModel(2, 'claude-sonnet'),
    ];
    const byModel = new Map([['gpt-5', [makeQuote(1)]]]);

    for (const keyword of ['gpt-5', 'GPT5-CHAT', 'azure/gpt-5-pro', 'openai/gpt-5']) {
        const result = selectCanonicalCompareEntries(models, byModel, {
            availability: 'all',
            query: keyword,
            sortKey: 'best_usd_asc',
        });
        assert.deepEqual(result.map((entry) => entry.model.id), [1], keyword);
    }
    assert.equal(
        selectCanonicalCompareEntries(models, byModel, {
            availability: 'priced',
            query: 'azure/gpt-5-pro',
            sortKey: 'best_usd_asc',
        }).length,
        1,
    );
});
