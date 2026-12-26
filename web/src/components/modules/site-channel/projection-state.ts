const STALE_MODEL_SYNC_STATUSES = ['idle', 'stale', 'failed', 'unresolved', 'missing_key', 'removed'];

export type ProjectionGroupInput = {
    projection_suspended: boolean;
    policy_blocked: boolean;
    projection_disabled: boolean;
    model_sync_status: string;
    projection_suspend_reason?: string;
    policy_block_reason?: string;
    model_sync_message?: string;
    group_multiplier?: number | null;
    multiplier_known?: boolean | null;
};

export type ProjectionStateKind =
    | 'suspended'
    | 'policy_blocked'
    | 'stale'
    | 'projection_disabled'
    | 'normal';

export type ProjectionActionKind = 'sync_account' | 'open_policy_settings';

export type ProjectionPrimaryAction = {
    kind: ProjectionActionKind;
    labelKey: string;
};

export type ProjectionStateView = {
    kind: ProjectionStateKind;
    tone: 'danger' | 'warning' | 'neutral';
    titleKey: string | null;
    description: string;
    primaryAction: ProjectionPrimaryAction | null;
    canToggle: boolean;
    fallbackReasonKey: string | null;
    fallbackDescriptionKey: string | null;
};

export type ProjectionStateInput = {
    group: ProjectionGroupInput | null;
    multiplierText: string;
    defaultPolicyReason: string;
    defaultSuspendedDescription: string;
    defaultStaleDescription: string;
};

export function resolveGroupProjectionView(input: ProjectionStateInput): ProjectionStateView {
    const { group, multiplierText, defaultPolicyReason, defaultSuspendedDescription, defaultStaleDescription } = input;

    if (group?.projection_suspended === true) {
        return {
            kind: 'suspended',
            tone: 'danger',
            titleKey: 'projectionBanner.suspendedTitle',
            description: group.projection_suspend_reason || group.model_sync_message || defaultSuspendedDescription,
            primaryAction: {
                kind: 'sync_account',
                labelKey: 'projectionBanner.syncNow',
            },
            canToggle: false,
            fallbackReasonKey: null,
            fallbackDescriptionKey: 'projectionBanner.suspendedDescription',
        };
    }

    if (group?.policy_blocked === true) {
        return {
            kind: 'policy_blocked',
            tone: 'danger',
            titleKey: 'projectionBanner.policyBlockedTitle',
            description: `${group.policy_block_reason || defaultPolicyReason} · ${multiplierText}`,
            primaryAction: {
                kind: 'open_policy_settings',
                labelKey: 'projectionBanner.openPolicySettings',
            },
            canToggle: false,
            fallbackReasonKey: 'projectionBanner.policyBlockedDescription',
            fallbackDescriptionKey: null,
        };
    }

    if (group && STALE_MODEL_SYNC_STATUSES.includes(group.model_sync_status)) {
        return {
            kind: 'stale',
            tone: 'warning',
            titleKey: 'projectionBanner.staleTitle',
            description: group.model_sync_message || defaultStaleDescription,
            primaryAction: {
                kind: 'sync_account',
                labelKey: 'projectionBanner.syncConfirm',
            },
            canToggle: true,
            fallbackReasonKey: null,
            fallbackDescriptionKey: 'projectionBanner.staleDescription',
        };
    }

    if (group?.projection_disabled === true) {
        return {
            kind: 'projection_disabled',
            tone: 'neutral',
            titleKey: 'projectionBanner.disabledTitle',
            description: '',
            primaryAction: null,
            canToggle: true,
            fallbackReasonKey: null,
            fallbackDescriptionKey: 'projectionBanner.disabledDescription',
        };
    }

    return {
        kind: 'normal',
        tone: 'neutral',
        titleKey: null,
        description: '',
        primaryAction: null,
        canToggle: true,
        fallbackReasonKey: null,
        fallbackDescriptionKey: null,
    };
}
