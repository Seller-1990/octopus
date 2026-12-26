import assert from "node:assert/strict";
import test from "node:test";
import { selectBootstrapPrefetches } from "./bootstrap-prefetch.ts";

const paths = (items) => items.map((item) => item.path);

test("root route prefetches only dashboard stats and hourly stats", () => {
  assert.deepEqual(paths(selectBootstrapPrefetches("/", false)), [
    "/api/v1/stats/total",
    "/api/v1/stats/hourly",
  ]);
});

test("site routes prefetch only site list and lightweight status", () => {
  assert.deepEqual(paths(selectBootstrapPrefetches("/site", false)), [
    "/api/v1/site/list",
    "/api/v1/site/last-sync-time",
    "/api/v1/site/last-checkin-time",
  ]);
  assert.deepEqual(paths(selectBootstrapPrefetches("/site/details", false)), [
    "/api/v1/site/list",
    "/api/v1/site/last-sync-time",
    "/api/v1/site/last-checkin-time",
  ]);
});

test("other routes do not prefetch the dashboard or site heavy queries", () => {
  for (const pathname of ["/channel", "/model", "/setting", "/sites-extra"]) {
    assert.deepEqual(selectBootstrapPrefetches(pathname, false), []);
  }
});

test("API key mode prefetches only dashboard stats on root", () => {
  assert.deepEqual(paths(selectBootstrapPrefetches("/", true)), [
    "/api/v1/apikey/stats",
  ]);
  assert.deepEqual(selectBootstrapPrefetches("/site", true), []);
});
