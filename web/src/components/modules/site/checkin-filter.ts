import type { CheckinActiveFilterStatus } from "./checkin-status";
import type { BatchFailureCategory } from "./batch-failure";
import type { Site, SiteAccount } from "@/api/endpoints/site";

export type SiteDimensionFilter = "all" | "enabled" | "disabled" | "reserve" | "sync_failed";

export type CheckinDimensionFilter =
  | "all"
  | "success"
  | "partial"
  | "failed"
  | "idle"
  | "sync_failed"
  | "reserve";

export type CheckinFilterSelection = {
  siteDimension: SiteDimensionFilter;
  checkinDimension: CheckinDimensionFilter;
  failureFilters: BatchFailureCategory[];
  syncFailureFilters: BatchFailureCategory[];
};

export type FilterableSite = Pick<Site, "enabled" | "platform" | "is_reserve">;
export type FilterableAccount = Pick<
  SiteAccount,
  | "enabled"
  | "auto_checkin"
  | "last_checkin_at"
  | "last_checkin_status"
  | "last_sync_status"
>;

export type FilterAccountInput<TAccount extends FilterableAccount = FilterableAccount> = {
  site: FilterableSite;
  account: TAccount & { id: number };
};

export type FailureAccountIdMaps = {
  failureAccountIds: Record<BatchFailureCategory, Set<number>>;
  syncFailureAccountIds: Record<BatchFailureCategory, Set<number>>;
};

export type CheckinFilterDeps = {
  matchesCheckinFilters: (
    site: FilterableSite,
    account: FilterableAccount,
    filterStatuses: CheckinActiveFilterStatus[],
    now: Date,
  ) => boolean;
  deriveStatus: (
    site: FilterableSite,
    account: FilterableAccount,
    now: Date,
  ) => "success" | "partial" | "failed" | "idle" | "disabled" | null;
};

export const defaultCheckinFilterDeps: CheckinFilterDeps = {
  matchesCheckinFilters: () => true,
  deriveStatus: () => null,
};

export function createEmptyFilterSelection(): CheckinFilterSelection {
  return {
    siteDimension: "all",
    checkinDimension: "all",
    failureFilters: [],
    syncFailureFilters: [],
  };
}

export function toggleFilterStatus(
  status: CheckinActiveFilterStatus,
  selection: CheckinFilterSelection,
): CheckinFilterSelection {
  if (status === "enabled" || status === "disabled" || status === "reserve" || status === "sync_failed") {
    const nextSiteDimension = selection.siteDimension === status ? "all" : status;
    return {
      ...selection,
      siteDimension: nextSiteDimension,
      syncFailureFilters: nextSiteDimension === "sync_failed" ? selection.syncFailureFilters : [],
    };
  }

  if (status === "success" || status === "partial" || status === "failed" || status === "idle") {
    return {
      ...selection,
      checkinDimension: selection.checkinDimension === status ? "all" : status,
      failureFilters: [],
    };
  }

  return selection;
}

export function toggleFailureFilter(
  category: BatchFailureCategory,
  selection: CheckinFilterSelection,
): CheckinFilterSelection {
  const active = selection.failureFilters.includes(category);
  return {
    ...selection,
    checkinDimension: active ? selection.checkinDimension : "failed",
    failureFilters: active
      ? selection.failureFilters.filter((item) => item !== category)
      : [...selection.failureFilters, category],
  };
}

export function toggleSyncFailureFilter(
  category: BatchFailureCategory,
  selection: CheckinFilterSelection,
): CheckinFilterSelection {
  const active = selection.syncFailureFilters.includes(category);
  return {
    ...selection,
    siteDimension: active ? selection.siteDimension : "sync_failed",
    syncFailureFilters: active
      ? selection.syncFailureFilters.filter((item) => item !== category)
      : [...selection.syncFailureFilters, category],
  };
}

export function resolveAllChipState(
  dimension: "site" | "checkin",
  selection: CheckinFilterSelection,
) {
  const siteAll =
    selection.siteDimension === "all" && selection.syncFailureFilters.length === 0;
  const checkinAll =
    siteAll && selection.checkinDimension === "all" && selection.failureFilters.length === 0;
  return dimension === "site" ? siteAll : checkinAll;
}

export function filterActiveState(
  status: CheckinActiveFilterStatus,
  selection: CheckinFilterSelection,
): boolean {
  if (status === "sync_failed") {
    return selection.siteDimension === "sync_failed" || selection.syncFailureFilters.length > 0;
  }
  if (status === "failed") {
    return selection.checkinDimension === "failed" || selection.failureFilters.length > 0;
  }
  if (status === "enabled" || status === "disabled" || status === "reserve") {
    return selection.siteDimension === status;
  }
  return selection.checkinDimension === status;
}

export function computeFilteredAccounts<TEntry extends FilterAccountInput>(
  entries: TEntry[],
  selection: CheckinFilterSelection,
  now = new Date(),
  failureMaps?: FailureAccountIdMaps,
  deps: CheckinFilterDeps = defaultCheckinFilterDeps,
): TEntry[] {
  const { siteDimension, checkinDimension, failureFilters, syncFailureFilters } = selection;
  const hasSiteFilter = siteDimension !== "all" || syncFailureFilters.length > 0;
  const hasCheckinFilter = checkinDimension !== "all" || failureFilters.length > 0;
  if (!hasSiteFilter && !hasCheckinFilter) {
    return entries;
  }

  return entries.filter(({ site, account }) => {
    if (hasSiteFilter) {
      if (siteDimension === "enabled" && !site.enabled) return false;
      if (siteDimension === "disabled" && site.enabled) return false;
      if (siteDimension === "reserve" && !site.is_reserve) return false;
      if (siteDimension === "sync_failed" || syncFailureFilters.length > 0) {
        const hasSyncFailure = account.last_sync_status === "failed";
        const hasSyncCategory = syncFailureFilters.some((category) =>
          failureMaps?.syncFailureAccountIds[category]?.has(account.id),
        );
        if (!hasSyncFailure && !hasSyncCategory) return false;
        if (siteDimension === "reserve" && !site.is_reserve) return false;
      }
    }

    if (hasCheckinFilter) {
      const checkinStatuses: CheckinActiveFilterStatus[] = [];
      if (checkinDimension !== "all" && checkinDimension !== "sync_failed" && checkinDimension !== "reserve") {
        checkinStatuses.push(checkinDimension);
      }
      if (failureFilters.length > 0) {
        const hasFailureCategory = failureFilters.some((category) =>
          failureMaps?.failureAccountIds[category]?.has(account.id),
        );
        if (!hasFailureCategory) return false;
        // 状态与失败分类同时激活时取交集，避免跨维度 OR 把不匹配状态的账号放进来。
        if (checkinStatuses.length > 0) {
          const status = deps.deriveStatus(site, account, now);
          if (!status || !checkinStatuses.includes(status)) return false;
        }
      } else if (checkinStatuses.length > 0) {
        if (!deps.matchesCheckinFilters(site, account, checkinStatuses, now)) {
          return false;
        }
      }
    }

    return true;
  });
}
