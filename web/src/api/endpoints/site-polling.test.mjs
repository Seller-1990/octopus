import assert from "node:assert/strict";
import test from "node:test";
import {
  SITE_BATCH_IDLE_REFETCH_MS,
  SITE_LIST_IDLE_REFETCH_MS,
  SITE_STATUS_IDLE_REFETCH_MS,
  siteBatchRefetchInterval,
} from "./site-polling.ts";

test("site list idle polling is relaxed from 30s to 60s", () => {
  assert.equal(SITE_LIST_IDLE_REFETCH_MS, 60_000);
});

test("site status and batch summary idle polling stay at 120s", () => {
  assert.equal(SITE_STATUS_IDLE_REFETCH_MS, 120_000);
  assert.equal(SITE_BATCH_IDLE_REFETCH_MS, 120_000);
  assert.equal(siteBatchRefetchInterval(), SITE_BATCH_IDLE_REFETCH_MS);
});
