import assert from "node:assert/strict";
import test from "node:test";
import {
  accountHasCheckinEnabled,
  buildCheckinSummary,
  deriveCheckinStatus,
  sitePlatformSupportsCheckin,
} from "./checkin-status.ts";

const now = new Date("2026-08-04T12:00:00+08:00");

test("partial sync does not enter checkin filters when checkin is unsupported", () => {
  const status = deriveCheckinStatus(
    { enabled: true, platform: "api" },
    {
      enabled: true,
      auto_checkin: true,
      last_checkin_at: null,
      last_checkin_status: "idle",
      last_sync_status: "partial",
    },
    now,
  );

  assert.equal(status, null);
});

test("partial sync does not enter checkin filters when automatic checkin is off", () => {
  const status = deriveCheckinStatus(
    { enabled: true, platform: "new-api" },
    {
      enabled: true,
      auto_checkin: false,
      last_checkin_at: null,
      last_checkin_status: "idle",
      last_sync_status: "partial",
    },
    now,
  );

  assert.equal(status, null);
});

test("external checkin URL makes unsupported platforms checkable (property matrix)", () => {
  const platforms = [
    ["sub2api", false],
    ["done-hub", false],
    ["api", false],
    ["new-api", true],
    ["one-api", true],
    ["one-hub", true],
    ["anyrouter", true],
  ];
  const urls = [undefined, null, "", "   ", "  https://example.com/checkin  "];

  for (const [platform, nativeSupported] of platforms) {
    for (const externalUrl of urls) {
      const hasExternal = typeof externalUrl === "string" && externalUrl.trim().length > 0;
      const expected = nativeSupported || hasExternal;
      assert.equal(
        sitePlatformSupportsCheckin(platform, externalUrl),
        expected,
        `${platform} with external=${JSON.stringify(externalUrl)}`,
      );
      assert.equal(
        accountHasCheckinEnabled({ auto_checkin: true }, platform, externalUrl),
        expected,
        `accountHasCheckinEnabled ${platform} with external=${JSON.stringify(externalUrl)}`,
      );
      assert.equal(
        accountHasCheckinEnabled({ auto_checkin: false }, platform, externalUrl),
        false,
        "auto_checkin=false must stay disabled",
      );
    }
  }
});

test("external checkin results are reflected in status and summary instead of dropped", () => {
  const site = {
    enabled: true,
    is_reserve: false,
    platform: "sub2api",
    external_checkin_url: "https://sub2api.example.com/checkin",
  };
  const account = {
    enabled: true,
    auto_checkin: true,
    last_checkin_at: "2026-08-04T04:00:00.000Z",
    last_checkin_status: "success",
    last_sync_status: "success",
  };

  assert.equal(deriveCheckinStatus(site, account, now), "success");
  const summary = buildCheckinSummary([{ ...site, accounts: [account] }], now);
  assert.equal(summary.total, 1);
  assert.equal(summary.success, 1);
  assert.equal(summary.failed, 0);
});
