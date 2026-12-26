import type { ChannelAttempt } from '../../../api/endpoints/log';
import { shortFailureReason } from '../../../lib/attempt-failure';

export interface LogOutcomeInput {
    outcome?: 'success' | 'failed' | 'client_canceled' | 'indeterminate';
    success?: boolean;
    error?: string;
    transport_termination?: string;
    completion_evidence?: string;
    attempts?: ChannelAttempt[];
}

export type LogOutcomeClass =
    | 'success'
    | 'client_canceled'
    | 'upstream_timeout'
    | 'upstream_failed'
    | 'indeterminate';

export type AttemptOutcomeClass =
    | 'success'
    | 'client_canceled'
    | 'timeout'
    | 'failed'
    | 'inactive';

const TIMEOUT_REASONS = new Set(['timeout', 'gateway_timeout']);
const TIMEOUT_HTTP_CODES = new Set([408, 504]);
const CANCEL_TEXT = /client[_ -]?cancel|context[_ -]?cancel|canceled|cancelled|disconnect|broken pipe|connection reset by peer/i;
const TIMEOUT_TEXT = /deadline exceeded|timeout|timed out|i\/o timeout|context deadline/i;

function isCancelText(text: string | undefined | null): boolean {
    return !!text && CANCEL_TEXT.test(text);
}

function isTimeoutText(text: string | undefined | null): boolean {
    if (!text) return false;
    return TIMEOUT_TEXT.test(text) || TIMEOUT_REASONS.has(shortFailureReason(text));
}

function isTimeoutStatus(statusCode: number | undefined): boolean {
    return statusCode != null && TIMEOUT_HTTP_CODES.has(statusCode);
}

function isCanceledAttempt(attempt: ChannelAttempt): boolean {
    return attempt.status === 'client_canceled'
        || attempt.outcome === 'client_canceled'
        || attempt.attribution === 'client' && isCancelText(attempt.msg);
}

function isTimeoutAttempt(attempt: ChannelAttempt): boolean {
    if (attempt.status !== 'failed') return false;
    return isTimeoutStatus(attempt.status_code)
        || TIMEOUT_REASONS.has(shortFailureReason(attempt.msg, attempt.status_code))
        || isTimeoutText(attempt.msg);
}

export function classifyAttemptOutcome(attempt: ChannelAttempt): AttemptOutcomeClass {
    if (attempt.status === 'success') return 'success';
    if (attempt.status === 'circuit_break' || attempt.status === 'skipped') return 'inactive';
    if (isCanceledAttempt(attempt)) return 'client_canceled';
    if (isTimeoutAttempt(attempt)) return 'timeout';
    return 'failed';
}

export function countRecoveredFailures(log: Pick<LogOutcomeInput, 'attempts' | 'success' | 'outcome'>): number {
    if (log.outcome !== 'success' && log.success !== true) return 0;
    return (log.attempts ?? []).filter((attempt) =>
        attempt.status === 'failed' || attempt.status === 'circuit_break'
    ).length;
}

export function classifyLogOutcome(log: LogOutcomeInput): LogOutcomeClass {
    if (log.outcome === 'success' || log.success === true) return 'success';
    if (log.outcome === 'indeterminate') return 'indeterminate';

    const attempts = log.attempts ?? [];
    const cancelEvidence = [log.error, log.transport_termination, log.completion_evidence]
        .filter((text): text is string => typeof text === 'string' && text.length > 0);

    if (
        log.outcome === 'client_canceled'
        || (cancelEvidence.some(isCancelText) && !attempts.some((attempt) =>
            attempt.status === 'failed' && !isCanceledAttempt(attempt)))
        || attempts.some((attempt) => attempt.attribution === 'client' && isCancelText(attempt.msg))
    ) {
        return 'client_canceled';
    }

    if (log.outcome === 'failed' || log.success === false || log.error || attempts.length > 0) {
        const terminalAttempts = attempts.filter((attempt) =>
            attempt.status === 'failed' || attempt.status === 'client_canceled'
        );
        if (terminalAttempts.length > 0) {
            if (terminalAttempts.some((attempt) => classifyAttemptOutcome(attempt) === 'timeout')) {
                return 'upstream_timeout';
            }
            if (terminalAttempts.every((attempt) => classifyAttemptOutcome(attempt) === 'client_canceled')) {
                return 'client_canceled';
            }
            return 'upstream_failed';
        }
        const errorText = [log.error, log.transport_termination, log.completion_evidence].join(' ');
        if (log.error?.includes('HTTP 408') || log.error?.includes('HTTP 504')) return 'upstream_timeout';
        if (isTimeoutText(errorText)) return 'upstream_timeout';
        return 'upstream_failed';
    }

    return 'indeterminate';
}
