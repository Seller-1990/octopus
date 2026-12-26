import assert from "node:assert/strict";
import test from "node:test";
import { readFileSync } from "node:fs";
import { stripTypeScriptTypes } from "node:module";
import {
  SITE_OPS_STATUS_RUNNING_REFETCH_MS,
  TRIAGE_CATEGORY_ACTION,
  TRIAGE_CATEGORY_ORDER,
  TRIAGE_CATEGORY_TONE,
  TRIAGE_SUGGESTED_ACTIONS,
  batchUnsuccessfulCount,
  collectTriageAccountIds,
  filterPreviewAccounts,
  formatMultiplier,
  formatRetryCountdown,
  normalizeTriageGroups,
  previewAccountIds,
  resolveConfirmAccountIds,
  siteOpsStatusRefetchInterval,
  summarizePreviewDiff,
  triageActionI18nKey,
  triageCategoryI18nKey,
  triageCategoryOrder,
} from "./site-ops-state.ts";

async function loadParsers() {
  const source = readFileSync(
    new URL("../../../../api/endpoints/site-ops.ts", import.meta.url),
    "utf8",
  );
  const boundary = source.slice(
    0,
    source.indexOf("export function useSiteSyncPreview("),
  );
  const js = stripTypeScriptTypes(boundary).replace(
    /import\s+\{[^}]*\}\s+from\s+['"][^'"]+['"];?/g,
    "",
  );
  return import(`data:text/javascript;base64,${Buffer.from(js).toString("base64")}`);
}

test("triage groups follow fixed category order and count matches account rows", () => {
  const groups = [
    { category: "upstream_error", suggested_action: "inspect_and_retry", count: 99, accounts: [{ account_id: 5 }] },
    { category: "rate_limited", suggested_action: "respect_retry_after", count: 99, accounts: [{ account_id: 3 }, { account_id: 4 }] },
    { category: "unauthorized", suggested_action: "reauth_or_retry", count: 7, accounts: [] },
  ];
  const normalized = normalizeTriageGroups(groups);
  assert.deepEqual(normalized.map((group) => group.category), [
    "unauthorized",
    "rate_limited",
    "upstream_error",
  ]);
  assert.deepEqual(normalized.map((group) => group.count), [7, 2, 1]);
  assert.equal(normalized.filter((group) => group.accounts.length > 0).every((group) => group.count === group.accounts.length), true);
  assert.deepEqual(collectTriageAccountIds(normalized), [3, 4, 5]);
  assert.deepEqual(TRIAGE_CATEGORY_ORDER, [
    "unauthorized",
    "risk_control",
    "rate_limited",
    "network_timeout",
    "upstream_error",
  ]);
  assert.equal(triageCategoryOrder("unexpected"), TRIAGE_CATEGORY_ORDER.length);
});

test("category to suggested_action and tone mapping is complete", () => {
  const expectedActions = {
    unauthorized: "reauth_or_retry",
    risk_control: "switch_proxy_or_cooldown",
    rate_limited: "respect_retry_after",
    network_timeout: "retry_subset",
    upstream_error: "inspect_and_retry",
  };
  assert.deepEqual(TRIAGE_CATEGORY_ACTION, expectedActions);
  for (const category of TRIAGE_CATEGORY_ORDER) {
    assert.ok(TRIAGE_SUGGESTED_ACTIONS.includes(TRIAGE_CATEGORY_ACTION[category]));
    assert.ok(TRIAGE_CATEGORY_TONE[category]);
    assert.equal(triageCategoryI18nKey(category), `siteOps.triage.category.${category}`);
    assert.equal(
      triageActionI18nKey(TRIAGE_CATEGORY_ACTION[category]),
      `siteOps.triage.action.${TRIAGE_CATEGORY_ACTION[category]}`,
    );
  }
});

test("preview diff totals are summed from account rows and scoped by account ids", () => {
  const preview = {
    accounts: [
      {
        account_id: 1,
        site_id: 10,
        site_name: "Site A",
        account_name: "alpha",
        ok: true,
        error: null,
        category: null,
        added_models: ["m1", "m2"],
        removed_models: ["m3"],
        added_groups: ["g1"],
        changed_groups: [{ group_key: "g1", name: "G1", old_multiplier: 1, new_multiplier: 1.5 }],
      },
      {
        account_id: 2,
        site_id: 10,
        site_name: "Site A",
        account_name: "beta",
        ok: false,
        error: "401 unauthorized",
        category: "unauthorized",
        added_models: [],
        removed_models: ["m4"],
        added_groups: [],
        changed_groups: [],
      },
    ],
    totals: { account_count: 0, ok_count: 0, error_count: 0, added: 0, removed: 0, changed: 0 },
    scope_note: "默认未隔离账号",
  };
  assert.deepEqual(summarizePreviewDiff(preview), {
    account_count: 2,
    ok_count: 1,
    error_count: 1,
    added: 2,
    removed: 2,
    changed: 1,
  });
  const scoped = filterPreviewAccounts(preview, [2, 999]);
  assert.deepEqual(previewAccountIds(scoped), [2]);
  assert.deepEqual(scoped.totals, {
    account_count: 1,
    ok_count: 0,
    error_count: 1,
    added: 0,
    removed: 1,
    changed: 0,
  });
  assert.deepEqual(resolveConfirmAccountIds(preview, [2]), [2]);
  assert.deepEqual(resolveConfirmAccountIds(preview, null), [1, 2]);
  assert.equal(formatMultiplier(null), "—");
  assert.equal(formatMultiplier(1.25), "1.25");
});

test("sync status refetch interval is 3000ms while running and false otherwise", () => {
  assert.equal(SITE_OPS_STATUS_RUNNING_REFETCH_MS, 3000);
  assert.equal(siteOpsStatusRefetchInterval(true), 3000);
  assert.equal(siteOpsStatusRefetchInterval(false), false);
  assert.equal(siteOpsStatusRefetchInterval(undefined), false);
  assert.equal(batchUnsuccessfulCount({ last_batch: { failed: 3, partial: 2 } }), 5);
  assert.equal(batchUnsuccessfulCount(null), 0);
});

test("next_retry_at countdown tolerates null, invalid and past timestamps", () => {
  const now = Date.parse("2026-12-26T12:00:00Z");
  assert.equal(formatRetryCountdown(null, now), "");
  assert.equal(formatRetryCountdown(undefined, now), "");
  assert.equal(formatRetryCountdown("not-a-date", now), "");
  assert.equal(formatRetryCountdown("", now), "");
  assert.equal(formatRetryCountdown("2026-12-26T11:00:00Z", now), "");
  assert.equal(formatRetryCountdown("2026-12-26T12:00:30Z", now), "30 秒后可重试");
  assert.equal(formatRetryCountdown("2026-12-26T12:05:00Z", now), "5 分钟后可重试");
  assert.equal(formatRetryCountdown("2026-12-26T14:00:00Z", now), "2 小时后可重试");
  assert.equal(formatRetryCountdown("2026-12-26T14:30:00Z", now), "2 小时 30 分钟后可重试");
});

test("endpoint parsers apply safe defaults for null and missing fields", async () => {
  const {
    parseSiteHealthTriage,
    parseSiteSyncStatus,
    parseSyncPreview,
    parseSyncSubsetResponse,
  } = await loadParsers();
  const preview = parseSyncPreview({
    accounts: [
      {
        account_id: 1,
        site_id: null,
        site_name: null,
        ok: false,
        error: null,
        category: null,
        added_models: null,
        removed_models: undefined,
        changed_groups: [null, { group_key: "g", name: null, old_multiplier: null, new_multiplier: 2 }],
      },
    ],
    totals: null,
    scope_note: null,
  });
  assert.equal(preview.accounts[0].site_id, 0);
  assert.equal(preview.accounts[0].site_name, "");
  assert.equal(preview.accounts[0].ok, false);
  assert.deepEqual(preview.accounts[0].added_models, []);
  assert.deepEqual(preview.accounts[0].changed_groups, [
    { group_key: "", name: "", old_multiplier: null, new_multiplier: null },
    { group_key: "g", name: "", old_multiplier: null, new_multiplier: 2 },
  ]);
  assert.equal(preview.totals.account_count, 0);
  assert.equal(preview.scope_note, null);

  const subset = parseSyncSubsetResponse({ running: true, account_ids: null, started: null });
  assert.equal(subset.running, true);
  assert.equal(subset.started, undefined);
  assert.equal(subset.account_ids, undefined);

  const triage = parseSiteHealthTriage({
    groups: [
      {
        category: "unexpected",
        suggested_action: null,
        count: null,
        accounts: [{ account_id: 2, last_error: null, next_retry_at: null }],
      },
    ],
    total_affected: null,
    quarantined_count: undefined,
  });
  assert.equal(triage.groups[0].category, "upstream_error");
  assert.equal(triage.groups[0].suggested_action, "inspect_and_retry");
  assert.equal(triage.groups[0].count, 0);
  assert.equal(triage.groups[0].accounts[0].last_error, null);
  assert.equal(triage.total_affected, 0);
  assert.equal(triage.quarantined_count, 0);

  const status = parseSiteSyncStatus({
    running: null,
    last_batch: { phase: null, total: 4, failed: null, finished_at: undefined },
  });
  assert.equal(status.running, false);
  assert.equal(status.last_sync_at, null);
  assert.equal(status.last_batch?.total, 4);
  assert.equal(status.last_batch?.failed, 0);
  assert.equal(status.last_batch?.finished_at, null);
  assert.equal(parseSiteSyncStatus(null).last_batch, null);
});
