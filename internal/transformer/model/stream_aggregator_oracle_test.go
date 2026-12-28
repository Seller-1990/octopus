package model

import "sort"

type oracleAggregator struct {
	chunks []*InternalLLMResponse
}

func (a *oracleAggregator) Add(chunk *InternalLLMResponse) {
	if chunk == nil || chunk.Object == "[DONE]" {
		return
	}
	a.chunks = append(a.chunks, chunk)
}

func (a *oracleAggregator) Reset() {
	a.chunks = nil
}

// choiceAccumulator 在单次 Response() 合并过程中用 strings.Builder 累加增量
// 字符串字段，最后一次性物化。直接对 Message 字段做 `+=` 是 O(N²) 拷贝——
// 200KB 文本 / 1000 分片 ≈ 100MB memcpy，音频转写可达秒级停顿。
func (a *oracleAggregator) Response() *InternalLLMResponse {
	if a == nil || len(a.chunks) == 0 {
		return nil
	}

	firstChunk := a.chunks[0]
	result := &InternalLLMResponse{
		ID:                firstChunk.ID,
		Object:            "chat.completion",
		Created:           firstChunk.Created,
		Model:             firstChunk.Model,
		SystemFingerprint: firstChunk.SystemFingerprint,
		ServiceTier:       firstChunk.ServiceTier,
	}
	accs := make(map[int]*choiceAccumulator)

	for _, chunk := range a.chunks {
		if chunk == nil {
			continue
		}
		if chunk.ID != "" {
			result.ID = chunk.ID
		}
		if chunk.Model != "" {
			result.Model = chunk.Model
		}
		if chunk.Usage != nil {
			result.Usage = chunk.Usage
		}
		for _, choice := range chunk.Choices {
			acc := accs[choice.Index]
			if acc == nil {
				acc = &choiceAccumulator{choice: &Choice{Index: choice.Index, Message: &Message{}}}
				accs[choice.Index] = acc
			}
			mergeChoiceDelta(acc, choice)
		}
	}

	result.Choices = make([]Choice, 0, len(accs))
	indices := make([]int, 0, len(accs))
	for idx := range accs {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	for _, idx := range indices {
		acc := accs[idx]
		if acc.content.Len() > 0 {
			content := acc.content.String()
			acc.choice.Message.Content.Content = &content
		}
		if acc.reasoning.Len() > 0 {
			reasoning := acc.reasoning.String()
			acc.choice.Message.ReasoningContent = &reasoning
		}
		if acc.choice.Message.Audio != nil {
			acc.choice.Message.Audio.Data = acc.audioData.String()
			acc.choice.Message.Audio.Transcript = acc.audioTrans.String()
		}
		result.Choices = append(result.Choices, *acc.choice)
	}
	return result
}

func (a *oracleAggregator) BuildAndReset() *InternalLLMResponse {
	response := a.Response()
	a.Reset()
	return response
}

func newOracleAggregator() *oracleAggregator { return &oracleAggregator{} }
