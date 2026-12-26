package relay

import (
	"context"
	"errors"

	"github.com/bestruirui/octopus/internal/relay/stream"
)

var (
	errLocalRelayBudgetExceeded = errors.New("local relay budget exceeded")
	errFirstTokenTimeout        = stream.ErrFirstTokenTimeout
	errUpstreamWSDialTimeout    = errors.New("upstream websocket dial timeout")
	errWSClientMaxAge           = errors.New("websocket client max age reached")
	errEmptyUpstreamResponse    = errors.New("upstream returned an empty response")
)

func contextError(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

func isLocalRelayBudgetExceeded(ctx context.Context, err error) bool {
	if errors.Is(err, errLocalRelayBudgetExceeded) {
		return true
	}
	if ctx == nil {
		return false
	}
	return errors.Is(context.Cause(ctx), errLocalRelayBudgetExceeded)
}

func isFirstTokenTimeout(ctx context.Context, err error) bool {
	if errors.Is(err, errFirstTokenTimeout) {
		return true
	}
	if ctx == nil {
		return false
	}
	return errors.Is(context.Cause(ctx), errFirstTokenTimeout)
}

func shouldRecordWSHealthFailure(ctx context.Context, err error) bool {
	if errors.Is(err, errUpstreamWSDialTimeout) {
		return true
	}
	if errors.Is(err, errLocalRelayBudgetExceeded) ||
		errors.Is(err, errFirstTokenTimeout) ||
		errors.Is(err, errWSClientMaxAge) {
		return false
	}
	return ctx == nil || ctx.Err() == nil
}

func isClientCancellation(ctx context.Context, err error) bool {
	if isLocalRelayBudgetExceeded(ctx, err) || isLocalRelayBudgetExceeded(ctx, contextError(ctx)) ||
		isFirstTokenTimeout(ctx, err) || isFirstTokenTimeout(ctx, contextError(ctx)) ||
		errors.Is(err, errUpstreamWSDialTimeout) || errors.Is(contextError(ctx), errUpstreamWSDialTimeout) ||
		errors.Is(err, errWSClientMaxAge) || errors.Is(contextError(ctx), errWSClientMaxAge) {
		return false
	}
	// 不看 err 是不是 DeadlineExceeded：上游拨号/读超时同样包装 DeadlineExceeded，
	// 此时请求方 ctx 仍存活，必须继续故障转移而不是当作客户端取消。请求自身的时限由下面的 ctx.Err() 判定（对齐上游 dff29952）。
	if errors.Is(err, context.Canceled) {
		return true
	}
	if ctx == nil {
		return false
	}
	return errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded)
}
