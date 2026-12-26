export interface BootstrapPrefetch {
  queryKey: readonly string[];
  path: string;
}

export function selectBootstrapPrefetches(
  pathname: string,
  isAPIKeyAuth: boolean,
): BootstrapPrefetch[] {
  if (isAPIKeyAuth) {
    return pathname === '/'
      ? [{ queryKey: ['apikey', 'dashboard', 'stats'], path: '/api/v1/apikey/stats' }]
      : [];
  }
  if (pathname === '/') {
    return [
      { queryKey: ['stats', 'total'], path: '/api/v1/stats/total' },
      { queryKey: ['stats', 'hourly'], path: '/api/v1/stats/hourly' },
    ];
  }
  if (pathname === '/site' || pathname.startsWith('/site/')) {
    return [
      { queryKey: ['sites', 'list'], path: '/api/v1/site/list' },
      { queryKey: ['sites', 'last-sync-time'], path: '/api/v1/site/last-sync-time' },
      { queryKey: ['sites', 'last-checkin-time'], path: '/api/v1/site/last-checkin-time' },
    ];
  }
  return [];
}
