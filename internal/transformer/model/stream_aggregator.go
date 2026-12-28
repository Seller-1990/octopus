package model

import (
	"sort"
	"strings"
)

type StreamAggregator struct {
	started           bool
	id                string
	created           int64
	model             string
	systemFingerprint string
	serviceTier       string
	usage             *Usage
	accs              map[int]*choiceAccumulator
}

// Add 在接收分片时直接折叠进累加器，不保留各分片的结构体切片：
// 长流或高并发流下，内存占用从 O(分片数 × 结构体大小) 降为 O(最终聚合文本大小)。
func (a *StreamAggregator) Add(chunk *InternalLLMResponse) {
	if a == nil || chunk == nil || chunk.Object == "[DONE]" {
		return
	}
	if !a.started {
		a.started = true
		a.created = chunk.Created
		a.systemFingerprint = chunk.SystemFingerprint
		a.serviceTier = chunk.ServiceTier
	}
	if chunk.ID != "" {
		a.id = chunk.ID
	}
	if chunk.Model != "" {
		a.model = chunk.Model
	}
	if chunk.Usage != nil {
		a.usage = chunk.Usage
	}
	if len(chunk.Choices) > 0 && a.accs == nil {
		a.accs = make(map[int]*choiceAccumulator)
	}
	for _, choice := range chunk.Choices {
		acc := a.accs[choice.Index]
		if acc == nil {
			acc = &choiceAccumulator{choice: &Choice{Index: choice.Index, Message: &Message{}}}
			a.accs[choice.Index] = acc
		}
		mergeChoiceDelta(acc, choice)
	}
}

func (a *StreamAggregator) Reset() {
	if a == nil {
		return
	}
	*a = StreamAggregator{}
}

type choiceAccumulator struct {
	choice     *Choice
	content    strings.Builder
	reasoning  strings.Builder
	audioData  strings.Builder
	audioTrans strings.Builder
}

func (a *StreamAggregator) Response() *InternalLLMResponse {
	if a == nil || !a.started {
		return nil
	}
	result := &InternalLLMResponse{
		ID:                a.id,
		Object:            "chat.completion",
		Created:           a.created,
		Model:             a.model,
		SystemFingerprint: a.systemFingerprint,
		ServiceTier:       a.serviceTier,
		Usage:             a.usage,
	}
	result.Choices = make([]Choice, 0, len(a.accs))
	indices := make([]int, 0, len(a.accs))
	for idx := range a.accs {
		indices = append(indices, idx)
	}
	sort.Ints(indices)
	for _, idx := range indices {
		acc := a.accs[idx]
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

func (a *StreamAggregator) BuildAndReset() *InternalLLMResponse {
	response := a.Response()
	a.Reset()
	return response
}

func mergeChoiceDelta(acc *choiceAccumulator, choice Choice) {
	existingChoice := acc.choice
	if choice.Delta != nil {
		delta := choice.Delta
		if delta.Role != "" {
			existingChoice.Message.Role = delta.Role
		}
		if delta.Content.Content != nil {
			acc.content.WriteString(*delta.Content.Content)
		}
		if len(delta.Content.MultipleContent) > 0 {
			existingChoice.Message.Content.MultipleContent = append(existingChoice.Message.Content.MultipleContent, delta.Content.MultipleContent...)
		}
		if len(delta.Images) > 0 {
			existingChoice.Message.Content.MultipleContent = append(existingChoice.Message.Content.MultipleContent, delta.Images...)
		}
		if delta.Audio != nil {
			if existingChoice.Message.Audio == nil {
				existingChoice.Message.Audio = &struct {
					Data       string `json:"data,omitempty"`
					ExpiresAt  int64  `json:"expires_at,omitempty"`
					ID         string `json:"id,omitempty"`
					Transcript string `json:"transcript,omitempty"`
				}{}
			}
			if delta.Audio.ID != "" {
				existingChoice.Message.Audio.ID = delta.Audio.ID
			}
			if delta.Audio.ExpiresAt > 0 {
				existingChoice.Message.Audio.ExpiresAt = delta.Audio.ExpiresAt
			}
			acc.audioData.WriteString(delta.Audio.Data)
			acc.audioTrans.WriteString(delta.Audio.Transcript)
		}
		if reasoning := delta.GetReasoningContent(); reasoning != "" {
			acc.reasoning.WriteString(reasoning)
		}
		for _, toolCall := range delta.ToolCalls {
			existingChoice.Message.ToolCalls = MergeToolCallDelta(existingChoice.Message.ToolCalls, toolCall)
		}
		if delta.Refusal != "" {
			existingChoice.Message.Refusal = delta.Refusal
		}
	}
	if choice.FinishReason != nil {
		existingChoice.FinishReason = choice.FinishReason
	}
	if choice.Logprobs != nil {
		if existingChoice.Logprobs == nil {
			existingChoice.Logprobs = &LogprobsContent{}
		}
		existingChoice.Logprobs.Content = append(existingChoice.Logprobs.Content, choice.Logprobs.Content...)
	}
}

func MergeToolCallDelta(toolCalls []ToolCall, delta ToolCall) []ToolCall {
	mergeInto := func(i int) {
		if delta.ID != "" {
			toolCalls[i].ID = delta.ID
		}
		if delta.Type != "" {
			toolCalls[i].Type = delta.Type
		}
		if delta.Function.Name != "" {
			if toolCalls[i].Function.Name == "" || toolCalls[i].Function.Name == delta.Function.Name {
				toolCalls[i].Function.Name = delta.Function.Name
			} else {
				toolCalls[i].Function.Name += delta.Function.Name
			}
		}
		if delta.Function.Arguments != "" {
			toolCalls[i].Function.Arguments += delta.Function.Arguments
		}
	}

	// 1. Exact ID match at the same index always identifies the same tool call.
	if delta.ID != "" {
		for i, tc := range toolCalls {
			if tc.Index == delta.Index && tc.ID == delta.ID {
				mergeInto(i)
				return toolCalls
			}
		}
	}

	// 2. A delta carrying a new ID may only claim an un-ID'd placeholder whose
	// function name does not conflict with it; a conflicting name belongs to a
	// separate tool call reusing the index.
	if delta.ID != "" {
		for i, tc := range toolCalls {
			if tc.Index != delta.Index || tc.ID != "" {
				continue
			}
			if delta.Function.Name != "" && tc.Function.Name != "" && delta.Function.Name != tc.Function.Name {
				continue
			}
			mergeInto(i)
			return toolCalls
		}
		return append(toolCalls, delta)
	}

	// 3. Un-ID'd deltas are fragments of the latest in-progress call at this index.
	for i := len(toolCalls) - 1; i >= 0; i-- {
		if toolCalls[i].Index == delta.Index {
			mergeInto(i)
			return toolCalls
		}
	}
	return append(toolCalls, delta)
}
