export interface NavHealthSite {
    enabled?: boolean;
    accounts?: Array<{ enabled?: boolean; last_sync_status?: string | null }>;
}

export function computeNavHealthBadge(sites: readonly NavHealthSite[] | null | undefined): number {
    let count = 0;
    for (const site of sites ?? []) {
        if (site.enabled === false) continue;
        const healthyAccounts = (site.accounts ?? []).filter((account) => account.enabled !== false);
        if (healthyAccounts.length === 0) continue;
        for (const account of healthyAccounts) {
            if (account.last_sync_status === 'failed') count += 1;
        }
    }
    return count;
}
