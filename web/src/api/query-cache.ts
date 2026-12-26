import type { QueryClient } from "@tanstack/react-query";

let getQueryClient: (() => QueryClient | null | undefined) | null = null;

export function setQueryClientGetter(getter: (() => QueryClient | null | undefined) | null) {
  getQueryClient = getter;
}

export function clearQueryCache() {
  getQueryClient?.()?.clear();
}
