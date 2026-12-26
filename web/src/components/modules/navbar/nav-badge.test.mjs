import assert from 'node:assert/strict';
import test from 'node:test';
import { computeNavHealthBadge } from './nav-badge.ts';

test('counts failed sync accounts on enabled sites only', () => {
  assert.equal(computeNavHealthBadge([
    {
      enabled: true,
      accounts: [
        { enabled: true, last_sync_status: 'failed' },
        { enabled: true, last_sync_status: 'synced' },
        { enabled: false, last_sync_status: 'failed' },
      ],
    },
    {
      enabled: true,
      accounts: [{ enabled: true, last_sync_status: 'failed' }],
    },
    {
      enabled: false,
      accounts: [{ enabled: true, last_sync_status: 'failed' }],
    },
  ]), 2);
});

test('returns zero when no cached data or no failed syncs', () => {
  assert.equal(computeNavHealthBadge(null), 0);
  assert.equal(computeNavHealthBadge(undefined), 0);
  assert.equal(computeNavHealthBadge([]), 0);
  assert.equal(computeNavHealthBadge([{ enabled: true, accounts: [{ enabled: true, last_sync_status: 'synced' }] }]), 0);
});
