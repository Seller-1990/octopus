import type { Site, SiteAccount } from "@/api/endpoints/site";

export type CheckinFilterStatus =
  | "all"
  | "enabled"
  | "success"
  | "partial"
  | "failed"
  | "idle"
  | "disabled"
  | "reserve"
  | "sync_failed"
  | "site_all"
  | "checkin_all";

export type CheckinActiveFilterStatus = Exclude<CheckinFilterStatus, "all">;
export type DerivedCheckinStatus =
  | "success"
  | "partial"
  | "failed"
  | "idle"
  | "disabled";

export type CheckinSummary = {
  total: number;
  success: number;
  partial: number;
  failed: number;
  idle: number;
  disabled: number;
  reserve: number;
};

function normalizeExecutionStatus(status?: string | null) {
  return status || "idle";
}

export function createEmptyCheckinSummary(): CheckinSummary {
  return {
    total: 0,
    success: 0,
    partial: 0,
    failed: 0,
    idle: 0,
    disabled: 0,
    reserve: 0,
  };
}

export function sitePlatformSupportsCheckin(
  platform: Site["platform"],
  externalCheckinUrl?: string | null,
) {
  if (externalCheckinUrl && externalCheckinUrl.trim().length > 0) {
    return true;
  }
  switch (platform) {
    case "done-hub":
    case "sub2api":
    case "api":
      return false;
    default:
      return true;
  }
}

export function accountHasCheckinEnabled(
  account: Pick<SiteAccount, "auto_checkin">,
  platform: Site["platform"],
  externalCheckinUrl?: string | null,
) {
  return sitePlatformSupportsCheckin(platform, externalCheckinUrl) && account.auto_checkin;
}

export function accountIsDisabled(
  site: Pick<Site, "enabled">,
  account: Pick<SiteAccount, "enabled">,
) {
  return !site.enabled || !account.enabled;
}

function happenedToday(value?: string | null, now = new Date()) {
  if (!value) return false;
  const date = new Date(value);
  if (Number.isNaN(date.getTime()) || date.getFullYear() <= 1) {
    return false;
  }

  return (
    date.getFullYear() === now.getFullYear() &&
    date.getMonth() === now.getMonth() &&
    date.getDate() === now.getDate()
  );
}

export function deriveCheckinStatus(
  site: Pick<Site, "enabled" | "platform" | "external_checkin_url">,
  account: Pick<
    SiteAccount,
    | "enabled"
    | "auto_checkin"
    | "last_checkin_at"
    | "last_checkin_status"
    | "last_sync_status"
  >,
  now = new Date(),
): DerivedCheckinStatus | null {
  if (accountIsDisabled(site, account)) {
    return "disabled";
  }

  if (!accountHasCheckinEnabled(account, site.platform, site.external_checkin_url)) {
    return null;
  }

  // 同步部分成功是正常状态（如部分分组缺 Key/模型），独立呈现，
  // 不并入失败/未执行，但只对属于签到维度的账号生效。
  if (normalizeExecutionStatus(account.last_sync_status) === "partial") {
    return "partial";
  }

  if (!happenedToday(account.last_checkin_at, now)) {
    return "idle";
  }

  switch (normalizeExecutionStatus(account.last_checkin_status)) {
    case "success":
      return "success";
    case "skipped":
      // 站点未开放签到 / 平台不支持：中性，不计失败（v1.8.7 反馈：
      // 「签到功能未启用」的站点此前显示为红色失败）
      return "idle";
    case "failed":
      return "failed";
    default:
      return "idle";
  }
}

export function accountMatchesCheckinFilters(
  site: Pick<Site, "enabled" | "platform" | "is_reserve" | "external_checkin_url">,
  account: Pick<
    SiteAccount,
    | "enabled"
    | "auto_checkin"
    | "last_checkin_at"
    | "last_checkin_status"
    | "last_sync_status"
  >,
  filterStatuses: CheckinActiveFilterStatus[],
  now = new Date(),
) {
  if (filterStatuses.length === 0) {
    return true;
  }

  const wantsReserve = filterStatuses.includes("reserve");
  const wantsSyncFailed = filterStatuses.includes("sync_failed");
  const statusFilters = filterStatuses.filter(
    (f) => f !== "reserve" && f !== "sync_failed",
  ) as DerivedCheckinStatus[];

  // OR logic: if multiple filter dimensions are active, account matches if it satisfies ANY
  if (wantsSyncFailed && statusFilters.length > 0) {
    const hasSyncFailure =
      normalizeExecutionStatus(account.last_sync_status) === "failed";
    const status = deriveCheckinStatus(site, account, now);
    const matchesStatus = status != null && statusFilters.includes(status);
    if (!hasSyncFailure && !matchesStatus) return false;
    if (wantsReserve && !site.is_reserve) return false;
    return true;
  }

  // Single dimension: sync_failed only
  if (wantsSyncFailed) {
    const hasSyncFailure =
      normalizeExecutionStatus(account.last_sync_status) === "failed";
    if (!hasSyncFailure) return false;
  }

  // Single dimension: checkin status only
  if (statusFilters.length > 0) {
    const status = deriveCheckinStatus(site, account, now);
    if (!status || !statusFilters.includes(status)) {
      return false;
    }
  }
  if (wantsReserve && !site.is_reserve) {
    return false;
  }
  return true;
}

export function buildCheckinSummary(
  sites: Site[] | undefined,
  now = new Date(),
): CheckinSummary {
  const summary = createEmptyCheckinSummary();

  for (const site of sites ?? []) {
    for (const account of site.accounts ?? []) {
      const status = deriveCheckinStatus(site, account, now);
      if (!status) {
        continue;
      }

      summary.total += 1;
      summary[status] += 1;
      if (site.is_reserve) {
        summary.reserve += 1;
      }
    }
  }

  return summary;
}
