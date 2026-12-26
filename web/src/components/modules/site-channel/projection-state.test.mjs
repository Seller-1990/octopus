import assert from "node:assert/strict";
import test from "node:test";
import { resolveGroupProjectionView } from "./projection-state.ts";

function resolve(group) {
    return resolveGroupProjectionView({
        group,
        multiplierText: '2x',
        defaultPolicyReason: '当前分组倍率超过默认上限，策略暂时阻止投影。',
        defaultSuspendedDescription: '该分组缺少可用 Key 或上游当前无可用模型。重新同步成功后会自动恢复投影。',
        defaultStaleDescription: '最近一次同步未能确认最新模型，当前 managed channel 保持启用。',
    });
}

test('suspended offers real resync and disables projection toggle', () => {
    const view = resolve({
        projection_suspended: true,
        policy_blocked: false,
        projection_disabled: false,
        model_sync_status: 'failed',
        projection_suspend_reason: '上游返回 401',
        model_sync_message: '',
        group_multiplier: 1,
        multiplier_known: true,
    });
    assert.equal(view.kind, 'suspended');
    assert.equal(view.tone, 'danger');
    assert.equal(view.titleKey, 'projectionBanner.suspendedTitle');
    assert.equal(view.description, '上游返回 401');
    assert.deepEqual(view.primaryAction, { kind: 'sync_account', labelKey: 'projectionBanner.syncNow' });
    assert.equal(view.canToggle, false);
});

test('policy_blocked routes to multiplier cap settings and disables projection toggle', () => {
    const view = resolve({
        projection_suspended: false,
        policy_blocked: true,
        projection_disabled: false,
        model_sync_status: 'synced',
        projection_suspend_reason: '',
        policy_block_reason: '分组倍率超过上限',
        model_sync_message: '',
        group_multiplier: 8,
        multiplier_known: true,
    });
    assert.equal(view.kind, 'policy_blocked');
    assert.equal(view.tone, 'danger');
    assert.equal(view.titleKey, 'projectionBanner.policyBlockedTitle');
    assert.equal(view.description, '分组倍率超过上限 · 2x');
    assert.deepEqual(view.primaryAction, { kind: 'open_policy_settings', labelKey: 'projectionBanner.openPolicySettings' });
    assert.equal(view.canToggle, false);
});

test('stale offers resync confirmation and keeps projection toggle available', () => {
    const view = resolve({
        projection_suspended: false,
        policy_blocked: false,
        projection_disabled: false,
        model_sync_status: 'stale',
        projection_suspend_reason: '',
        model_sync_message: '上次同步超时',
        group_multiplier: 1,
        multiplier_known: true,
    });
    assert.equal(view.kind, 'stale');
    assert.equal(view.tone, 'warning');
    assert.equal(view.titleKey, 'projectionBanner.staleTitle');
    assert.equal(view.description, '上次同步超时');
    assert.deepEqual(view.primaryAction, { kind: 'sync_account', labelKey: 'projectionBanner.syncConfirm' });
    assert.equal(view.canToggle, true);
});

test('projection_disabled explains manual choice and keeps toggle available', () => {
    const view = resolve({
        projection_suspended: false,
        policy_blocked: false,
        projection_disabled: true,
        model_sync_status: 'synced',
        projection_suspend_reason: '',
        model_sync_message: '',
        group_multiplier: 1,
        multiplier_known: true,
    });
    assert.equal(view.kind, 'projection_disabled');
    assert.equal(view.tone, 'neutral');
    assert.equal(view.titleKey, 'projectionBanner.disabledTitle');
    assert.equal(view.primaryAction, null);
    assert.equal(view.canToggle, true);
});

test('normal has no banner action and allows projection toggle', () => {
    const view = resolve({
        projection_suspended: false,
        policy_blocked: false,
        projection_disabled: false,
        model_sync_status: 'synced',
        projection_suspend_reason: '',
        model_sync_message: '',
        group_multiplier: 1,
        multiplier_known: true,
    });
    assert.equal(view.kind, 'normal');
    assert.equal(view.tone, 'neutral');
    assert.equal(view.titleKey, null);
    assert.equal(view.primaryAction, null);
    assert.equal(view.canToggle, true);
});

test('no selected group resolves to normal', () => {
    const view = resolve(null);
    assert.equal(view.kind, 'normal');
    assert.equal(view.canToggle, true);
    assert.equal(view.primaryAction, null);
});
