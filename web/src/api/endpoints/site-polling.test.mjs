import assert from "node:assert/strict";
import test from "node:test";
import {
  SITE_BATCH_ACTIVE_REFETCH_MS,
  SITE_BATCH_IDLE_REFETCH_MS,
  SITE_LIST_IDLE_REFETCH_MS,
  SITE_STATUS_IDLE_REFETCH_MS,
  isSiteBatchActive,
  siteBatchRefetchInterval,
} from "./site-polling.ts";

test("site list idle polling is relaxed from 30s to 60s", () => {
  assert.equal(SITE_LIST_IDLE_REFETCH_MS, 60_000);
});

test("site status polling stays low frequency at 120s", () => {
  assert.equal(SITE_STATUS_IDLE_REFETCH_MS, 120_000);
  assert.equal(SITE_BATCH_IDLE_REFETCH_MS, 120_000);
});

test("running or pending batch summaries poll quickly", () => {
  assert.equal(isSiteBatchActive({ trigger: "running" }), true);
  assert.equal(isSiteBatchActive({ trigger: "pending" }), true);
  assert.equal(siteBatchRefetchInterval({ trigger: "running" }), SITE_BATCH_ACTIVE_REFETCH_MS);
  assert.equal(siteBatchRefetchInterval({ trigger: "pending" }), SITE_BATCH_ACTIVE_REFETCH_MS);
});

test("completed or canceled batch summaries poll slowly", () => {
  assert.equal(isSiteBatchActive({ trigger: "manual", finished_at: "2026-12-26T00:00:00Z" }), false);
  assert.equal(isSiteBatchActive({ trigger: "running", canceled: true }), false);
  assert.equal(isSiteBatchActive(null), false);
  assert.equal(
    siteBatchRefetchInterval({ trigger: "manual", finished_at: "2026-12-26T00:00:00Z" }),
    SITE_BATCH_IDLE_REFETCH_MS,
  );
});
