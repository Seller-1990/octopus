import assert from "node:assert/strict";
import test from "node:test";
import { QueryClient } from "@tanstack/react-query";
import { clearQueryCache, setQueryClientGetter } from "./query-cache.ts";

test("logout clears the shared query cache after the previous account loaded site, apiKey and log data", () => {
  const queryClient = new QueryClient();
  setQueryClientGetter(() => queryClient);

  queryClient.setQueryData(["sites", "list"], [{ id: 1, name: "previous-account-site" }]);
  queryClient.setQueryData(["apikeys", "list"], [{ id: 2, name: "previous-account-key" }]);
  queryClient.setQueryData(["logs", "list"], [{ id: 3, message: "previous-account-log" }]);

  clearQueryCache();

  assert.equal(queryClient.getQueryData(["sites", "list"]), undefined);
  assert.equal(queryClient.getQueryData(["apikeys", "list"]), undefined);
  assert.equal(queryClient.getQueryData(["logs", "list"]), undefined);
  assert.equal(queryClient.getQueryCache().getAll().length, 0);
});

test("clearing cache without a registered provider is a safe no-op", () => {
  setQueryClientGetter(null);
  assert.doesNotThrow(() => clearQueryCache());
});
