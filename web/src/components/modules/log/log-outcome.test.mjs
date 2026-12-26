import assert from 'node:assert/strict';
import test from 'node:test';
import {
  classifyAttemptOutcome,
  classifyLogOutcome,
  countRecoveredFailures,
} from './log-outcome.ts';
import { shortFailureReason } from '../../../lib/attempt-failure';

test('reuses shortFailureReason from attempt-failure', () => {
  assert.equal(shortFailureReason('upstream timeout', 504), 'gateway_timeout');
  assert.equal(shortFailureReason('context canceled'), 'client_canceled');
});

function makeLog(overrides = {}) {
  return {
    id: 1,
    outcome: undefined,
    success: undefined,
    error: '',
    transport_termination: undefined,
    completion_evidence: undefined,
    attempts: undefined,
    ...overrides,
  };
}

function makeAttempt(overrides = {}) {
  return {
    attempt_num: 1,
    channel_name: 'chan-a',
    model_name: 'gpt-4o',
    status: 'failed',
    duration: 120,
    ...overrides,
  };
}

test('client_canceled maps to neutral classification and never to upstream failure', () => {
  assert.equal(classifyLogOutcome(makeLog({ outcome: 'client_canceled' })), 'client_canceled');
  assert.equal(
    classifyLogOutcome(makeLog({ success: false, error: 'context canceled by client' })),
    'client_canceled',
  );
  assert.equal(
    classifyLogOutcome(makeLog({
      outcome: 'failed',
      success: false,
      attempts: [makeAttempt({ status: 'client_canceled', attribution: 'client', msg: 'client canceled' })],
    })),
    'client_canceled',
  );
  assert.equal(classifyAttemptOutcome(makeAttempt({ status: 'client_canceled', attribution: 'client' })), 'client_canceled');
});

test('timeout and upstream 500 failures are distinguished', () => {
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', success: false, error: 'upstream error: 504: gateway_timeout' })),
    'upstream_timeout',
  );
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', success: false, error: 'deadline exceeded' })),
    'upstream_timeout',
  );
  assert.equal(
    classifyLogOutcome(makeLog({ success: false, error: 'i/o timeout' })),
    'upstream_timeout',
  );
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', success: false, error: 'internal server error' })),
    'upstream_failed',
  );
  assert.equal(
    classifyLogOutcome(makeLog({
      outcome: 'failed',
      attempts: [makeAttempt({ status: 'failed', status_code: 500, msg: 'internal error' })],
    })),
    'upstream_failed',
  );
});

test('HTTP status codes 504 and 408 are timeouts, 200 is not', () => {
  assert.equal(classifyAttemptOutcome(makeAttempt({ status_code: 504 })), 'timeout');
  assert.equal(classifyAttemptOutcome(makeAttempt({ status_code: 408 })), 'timeout');
  assert.equal(classifyAttemptOutcome(makeAttempt({ status_code: 200, status: 'success' })), 'success');
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', error: 'HTTP 408', attempts: [makeAttempt({ status_code: 408 })] })),
    'upstream_timeout',
  );
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', error: 'HTTP 504', attempts: [makeAttempt({ status_code: 504 })] })),
    'upstream_timeout',
  );
  assert.equal(
    classifyLogOutcome(makeLog({ outcome: 'failed', error: 'HTTP 200', attempts: [makeAttempt({ status_code: 200, status: 'failed', msg: 'bad payload' })] })),
    'upstream_failed',
  );
});

test('final success after retries classifies as success and counts recovered failures', () => {
  const log = makeLog({
    outcome: 'success',
    success: true,
    attempts: [
      makeAttempt({ attempt_num: 1, status: 'failed', status_code: 502 }),
      makeAttempt({ attempt_num: 2, status: 'circuit_break' }),
      makeAttempt({ attempt_num: 3, status: 'success', status_code: 200 }),
    ],
  });
  assert.equal(classifyLogOutcome(log), 'success');
  assert.equal(countRecoveredFailures(log), 2);
  assert.equal(countRecoveredFailures(makeLog({ success: true })), 0);
});

test('indeterminate is not misreported as upstream failure and empty msg never throws', () => {
  assert.equal(classifyLogOutcome(makeLog({ outcome: 'indeterminate' })), 'indeterminate');
  assert.equal(classifyLogOutcome(makeLog({})), 'indeterminate');
  assert.equal(classifyLogOutcome(makeLog({ error: '', attempts: [makeAttempt({ msg: '' })] })), 'upstream_failed');
  assert.equal(classifyAttemptOutcome(makeAttempt({ msg: undefined, status: 'skipped' })), 'inactive');
});
