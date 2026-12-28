package relay

import (
	"bytes"
	"context"

	"github.com/bestruirui/octopus/internal/transformer/model"
	"github.com/bestruirui/octopus/internal/utils/log"
)

// passthroughMetricsObserver 增量解析直通 SSE 流以驱动 adapter 内部状态累计（usage、正文等）。
//
// 设计边界：
//   - 只处理旁路数据，客户端收到的原始字节由 RawSource 原样转发，不经过本结构，绝不改写或截断。
//   - 内存只保留“当前未完成行”和“当前事件的 data 字段累积”，上限受 maxEventSize 约束；
//     单事件超过 maxEventSize 时与基线 sse.Read 报错中止一致：停止后续指标解析并释放缓冲（不静默截断单事件）。
//   - 字段 dirty 规则对齐 go-sse event.go（data / event / 非 NUL id 置 dirty；retry 在 onRetry=nil 下不置 dirty），
//     EOF 时若 dirty 则发射残帧，与基线 sse.Read 的输出一一对应。
type passthroughMetricsObserver struct {
	maxEventSize int
	handleData   func(ctx context.Context, data []byte)
	onSkip       func(reason string)

	carry    []byte
	dataBuf  []byte
	dirty    bool
	started  bool
	disabled bool
	finished bool
}

func newPassthroughMetricsObserver(ra *relayAttempt) *passthroughMetricsObserver {
	maxSize := maxSSEEventSize
	o := &passthroughMetricsObserver{
		maxEventSize: maxSize,
		onSkip: func(reason string) {
			log.Debugf("passthrough metrics parse skipped: %s", reason)
		},
	}

	// Try stream event adapter first (preferred), 与旧 collectPassthroughMetrics 完全相同的调用序列。
	// 旁路只为 GetInternalResponse 聚合状态，客户端已拿到原始字节，无需再把入站事件编码成 SSE。
	inAgg, aggOk := ra.inAdapter.(model.StreamAggregationInbound)
	outEventAdapter, outOk := ra.outAdapter.(model.OutboundStreamEventTransformer)
	inEventAdapter, inOk := ra.inAdapter.(model.InboundStreamEventTransformer)
	switch {
	case outOk && aggOk:
		o.handleData = func(ctx context.Context, data []byte) {
			if events, terr := outEventAdapter.TransformStreamEvent(ctx, data); terr == nil && len(events) > 0 {
				inAgg.AggregateStreamEvents(events)
			}
		}
	case outOk && inOk:
		o.handleData = func(ctx context.Context, data []byte) {
			if events, terr := outEventAdapter.TransformStreamEvent(ctx, data); terr == nil && len(events) > 0 {
				_, _ = inEventAdapter.TransformStreamEvents(ctx, events)
			}
		}
	case aggOk:
		o.handleData = func(ctx context.Context, data []byte) {
			if chunk, terr := ra.outAdapter.TransformStream(ctx, data); terr == nil && chunk != nil {
				inAgg.AggregateStreamChunk(chunk)
			}
		}
	default:
		o.handleData = func(ctx context.Context, data []byte) {
			if chunk, terr := ra.outAdapter.TransformStream(ctx, data); terr == nil && chunk != nil {
				_, _ = ra.inAdapter.TransformStream(ctx, chunk)
			}
		}
	}
	return o
}

// observe 在 StreamProcessor 成功写出非空原始块后调用。chunk 仅在调用期间有效，不保留引用。
func (o *passthroughMetricsObserver) observe(ctx context.Context, chunk []byte) {
	o.feed(ctx, chunk, false)
}

// finish 在流退出后刷新 EOF 残帧（幂等）。解析器内部状态，不接触客户端连接。
func (o *passthroughMetricsObserver) finish(ctx context.Context) {
	if o.finished {
		return
	}
	o.finished = true
	o.feed(ctx, nil, true)
}

func (o *passthroughMetricsObserver) disable(reason string) {
	o.disabled = true
	o.carry = nil
	o.dataBuf = nil
	o.dirty = false
	if o.onSkip != nil {
		o.onSkip(reason)
	}
}

func (o *passthroughMetricsObserver) feed(ctx context.Context, chunk []byte, atEOF bool) {
	if o.disabled || o.finished && !atEOF {
		return
	}
	if len(chunk) > 0 {
		o.carry = append(o.carry, chunk...)
	}

	for {
		if atEOF && len(o.carry) > 0 && !bytes.ContainsAny(o.carry, "\r\n") {
			// go-sse 对 EOF 前无换行符的未终止尾帧报 unexpected end of input，不发射该事件。
			o.disable("unexpected end of input in trailing SSE event")
			return
		}
		line, adv, ok := nextSSELine(o.carry, atEOF)
		if !ok {
			break
		}
		o.carry = o.carry[adv:]
		if !o.started {
			line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
			o.started = true
		}
		if len(line) > o.maxEventSize {
			o.disable("sse field line exceeds max event size")
			return
		}
		if len(line) == 0 {
			o.emitIfDirty(ctx)
			continue
		}

		name, value := splitSSEField(line)
		switch string(name) {
		case "data":
			if len(o.dataBuf)+len(value)+1 > o.maxEventSize {
				o.disable("sse event data exceeds max event size")
				return
			}
			o.dataBuf = append(o.dataBuf, value...)
			o.dataBuf = append(o.dataBuf, '\n')
			o.dirty = true
		case "event":
			o.dirty = true
		case "id":
			if !bytes.ContainsRune(value, 0) {
				o.dirty = true
			}
		}
	}

	if atEOF {
		// 处理 atEOF 下可能剩余的非空尾行（nextSSELine 已消费非空行，这里兜底 0 字节尾行场景）。
		o.emitIfDirty(ctx)
	}

	// 避免长时间持有大块底层数组（例如单个 32KB 块处理完后只剩几十字节尾巴）。
	if len(o.carry) == 0 {
		if cap(o.carry) > 64*1024 {
			o.carry = nil
		}
	} else if cap(o.carry) > 4*len(o.carry) && cap(o.carry) > 64*1024 {
		compacted := make([]byte, len(o.carry))
		copy(compacted, o.carry)
		o.carry = compacted
	}
}

func (o *passthroughMetricsObserver) emitIfDirty(ctx context.Context) {
	if !o.dirty {
		return
	}
	payload := o.dataBuf
	if len(payload) > 0 {
		payload = payload[:len(payload)-1]
	}
	if o.handleData != nil {
		o.handleData(ctx, payload)
	}
	o.dataBuf = o.dataBuf[:0]
	o.dirty = false
}

// nextSSELine 返回下一条不含换行符的行及消费字节数。atEOF=false 时遇到末尾孤立 '\r'
// 会等待下一字节以确认是否为 '\r\n'（与 go-sse splitFunc 对 CRLF 的原子消费一致）。
func nextSSELine(data []byte, atEOF bool) (line []byte, advance int, ok bool) {
	if len(data) == 0 {
		return nil, 0, false
	}
	idx := bytes.IndexAny(data, "\r\n")
	if idx < 0 {
		if !atEOF {
			return nil, 0, false
		}
		return data, len(data), true
	}
	if data[idx] == '\n' {
		return data[:idx], idx + 1, true
	}
	// '\r'
	if idx+1 < len(data) {
		if data[idx+1] == '\n' {
			return data[:idx], idx + 2, true
		}
		return data[:idx], idx + 1, true
	}
	if !atEOF {
		return nil, 0, false
	}
	return data[:idx], idx + 1, true
}

// splitSSEField 按 SSE 规范切分 name/value：首个 ':' 分隔，value 去掉至多一个前导空格。
func splitSSEField(line []byte) (name, value []byte) {
	colon := bytes.IndexByte(line, ':')
	if colon < 0 {
		return line, nil
	}
	name = line[:colon]
	value = line[colon+1:]
	if len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	return name, value
}
