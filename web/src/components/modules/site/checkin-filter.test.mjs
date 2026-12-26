import assert from "node:assert/strict";
import test from "node:test";
import {
  computeFilteredAccounts,
  createEmptyFilterSelection,
  defaultCheckinFilterDeps,
  filterActiveState,
  resolveAllChipState,
  toggleFailureFilter,
  toggleFilterStatus,
  toggleSyncFailureFilter,
} from "./checkin-filter.ts";
import {
  accountMatchesCheckinFilters,
  deriveCheckinStatus,
} from "./checkin-status.ts";

const now = new Date("2026-08-04T12:00:00+08:00");

function entry(overrides = {}) {
  const {
    site = {},
    account = {},
    id = 1,
  } = overrides;
  return {
    site: {
      enabled: true,
      platform: "new-api",
      is_reserve: false,
      ...site,
    },
    account: {
      id,
      enabled: true,
      auto_checkin: true,
      last_checkin_at: "2026-08-04T09:00:00+08:00",
      last_checkin_status: "success",
      last_sync_status: "synced",
      ...account,
    },
  };
}

function filtered(entries, selection, extraMaps, nowValue = now) {
  const maps = extraMaps ?? {
    failureAccountIds: { credential: new Set(), risk: new Set(), transient: new Set(), other: new Set() },
    syncFailureAccountIds: { credential: new Set(), risk: new Set(), transient: new Set(), other: new Set() },
  };
  return computeFilteredAccounts(entries, selection, nowValue, maps, {
    ...defaultCheckinFilterDeps,
    deriveStatus: deriveCheckinStatus,
    matchesCheckinFilters: accountMatchesCheckinFilters,
  });
}

function ids(entries) {
  return entries.map(({ account }) => account.id);
}

test("enabled chip filters enabled sites, activates, and is exclusive with disabled", () => {
  const list = [
    entry({ id: 1, site: { enabled: true } }),
    entry({ id: 2, site: { enabled: false } }),
  ];
  const enabled = toggleFilterStatus("enabled", createEmptyFilterSelection());
  assert.equal(filterActiveState("enabled", enabled), true);
  assert.equal(filterActiveState("disabled", enabled), false);
  assert.deepEqual(ids(filtered(list, enabled)), [1]);

  const disabled = toggleFilterStatus("disabled", enabled);
  assert.equal(filterActiveState("disabled", disabled), true);
  assert.equal(filterActiveState("enabled", disabled), false);
  assert.deepEqual(ids(filtered(list, disabled)), [2]);

  const cleared = toggleFilterStatus("disabled", disabled);
  assert.equal(cleared.siteDimension, "all");
  assert.equal(filterActiveState("enabled", cleared), false);
  assert.deepEqual(ids(filtered(list, cleared)), [1, 2]);
});

test("site and checkin all chips never light up together", () => {
  const empty = createEmptyFilterSelection();
  assert.equal(resolveAllChipState("site", empty), true);
  assert.equal(resolveAllChipState("checkin", empty), true);

  const enabled = toggleFilterStatus("enabled", empty);
  assert.equal(resolveAllChipState("site", enabled), false);
  assert.equal(resolveAllChipState("checkin", enabled), false);

  const both = toggleFilterStatus("success", enabled);
  assert.equal(resolveAllChipState("site", both), false);
  assert.equal(resolveAllChipState("checkin", both), false);

  const siteOnlyAgain = toggleFilterStatus("success", both);
  assert.equal(resolveAllChipState("site", siteOnlyAgain), false);
  assert.equal(resolveAllChipState("checkin", siteOnlyAgain), false);

  const failure = toggleFailureFilter("credential", siteOnlyAgain);
  assert.equal(resolveAllChipState("site", failure), false);
  assert.equal(resolveAllChipState("checkin", failure), false);
  assert.equal(filterActiveState("failed", failure), true);

  const checkinOnly = toggleFilterStatus("success", createEmptyFilterSelection());
  assert.equal(resolveAllChipState("site", checkinOnly), true);
  assert.equal(resolveAllChipState("checkin", checkinOnly), false);
});

test("checkin failure and sync failure category chips keep their behavior", () => {
  const failureAccountIds = {
    credential: new Set([2]),
    risk: new Set([]),
    transient: new Set([]),
    other: new Set([]),
  };
  const syncFailureAccountIds = {
    credential: new Set([]),
    risk: new Set([]),
    transient: new Set([3]),
    other: new Set([]),
  };
  const list = [
    entry({ id: 1 }),
    entry({ id: 2, account: { last_checkin_status: "failed" } }),
    entry({ id: 3, account: { last_sync_status: "failed" } }),
  ];

  let selection = toggleFilterStatus("failed", createEmptyFilterSelection());
  assert.deepEqual(ids(filtered(list, selection, { failureAccountIds, syncFailureAccountIds })), [2]);

  selection = toggleFailureFilter("credential", selection);
  assert.deepEqual(ids(filtered(list, selection, { failureAccountIds, syncFailureAccountIds })), [2]);

  selection = toggleFailureFilter("credential", selection);
  assert.equal(selection.checkinDimension, "failed");

  selection = toggleFilterStatus("sync_failed", createEmptyFilterSelection());
  assert.deepEqual(ids(filtered(list, selection, { failureAccountIds, syncFailureAccountIds })), [3]);

  selection = toggleSyncFailureFilter("transient", selection);
  assert.deepEqual(ids(filtered(list, selection, { failureAccountIds, syncFailureAccountIds })), [3]);
});

test("checkin status and failure category intersect instead of unioning", () => {
  const list = [
    entry({ id: 1, account: { id: 1, last_checkin_status: "success" } }),
    entry({ id: 2, account: { id: 2, last_checkin_status: "failed" } }),
    entry({ id: 3, account: { id: 3, last_checkin_status: "success" } }),
  ];
  const extraMaps = {
    failureAccountIds: { credential: new Set([1, 2]), risk: new Set(), transient: new Set(), other: new Set() },
    syncFailureAccountIds: { credential: new Set(), risk: new Set(), transient: new Set(), other: new Set() },
  };
  const mixed = {
    ...createEmptyFilterSelection(),
    checkinDimension: "success",
    failureFilters: ["credential"],
  };
  assert.deepEqual(ids(filtered(list, mixed, extraMaps)), [1]);

  // 真实 UI 点击失败分类会把 checkinDimension 设为 failed，仍只保留分类内失败账号。
  const viaToggle = toggleFailureFilter("credential", createEmptyFilterSelection());
  assert.deepEqual(ids(filtered(list, viaToggle, extraMaps)), [2]);
});
