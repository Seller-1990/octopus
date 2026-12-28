package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/bestruirui/octopus/internal/model"
)

var errModelListFieldMissing = errors.New("decode response failed: response has no model list field (data/models)")

const (
	modelItemShapeOpenAI = iota
	modelItemShapeGemini
	modelItemShapeAnthropic
)

func isJSONSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func skipJSONSpaces(s []byte, i int) int {
	for i < len(s) && isJSONSpaceByte(s[i]) {
		i++
	}
	return i
}

func skipJSONStringEnd(s []byte, start int) int {
	for i := start + 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(s)
}

// skipJSONValueEnd returns the exclusive end of a JSON value at start.
// Precondition: s is syntactically valid JSON (verified via json.Valid).
func skipJSONValueEnd(s []byte, start int) int {
	switch s[start] {
	case '"':
		return skipJSONStringEnd(s, start)
	case '{', '[':
		depth := 0
		for i := start; i < len(s); i++ {
			switch s[i] {
			case '"':
				i = skipJSONStringEnd(s, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
		}
		return len(s)
	default:
		for i := start; i < len(s); i++ {
			c := s[i]
			if c == ',' || c == '}' || c == ']' || isJSONSpaceByte(c) {
				return i
			}
		}
		return len(s)
	}
}

// parseObjectMember reads one member of a JSON object. i points just after '{' or after a
// preceding comma. When i reaches '}', returns hasMember=false and next=i+1.
func parseObjectMember(s []byte, i int) (keyRaw []byte, valStart, valEnd, next int, hasMember bool) {
	i = skipJSONSpaces(s, i)
	if i >= len(s) || s[i] == '}' {
		return nil, 0, 0, i + 1, false
	}
	ke := skipJSONStringEnd(s, i)
	keyRaw = s[i+1 : ke-1]
	j := skipJSONSpaces(s, ke)
	j++ // ':'
	valStart = skipJSONSpaces(s, j)
	valEnd = skipJSONValueEnd(s, valStart)
	j = skipJSONSpaces(s, valEnd)
	if j < len(s) && s[j] == ',' {
		return keyRaw, valStart, valEnd, j + 1, true
	}
	return keyRaw, valStart, valEnd, j, true
}

// readTopMemberHeader reads a top-level member key and value start WITHOUT scanning the value
// span (avoids a full extra pass over a multi-megabyte array). Caller advances via advanceAfterValue.
func readTopMemberHeader(s []byte, i int) (keyRaw []byte, valStart int, hasMember bool) {
	i = skipJSONSpaces(s, i)
	if i >= len(s) || s[i] == '}' {
		return nil, 0, false
	}
	ke := skipJSONStringEnd(s, i)
	j := skipJSONSpaces(s, ke)
	j++ // ':'
	return s[i+1 : ke-1], skipJSONSpaces(s, j), true
}

func advanceAfterValue(s []byte, valEnd int) int {
	j := skipJSONSpaces(s, valEnd)
	if j < len(s) && s[j] == ',' {
		return j + 1
	}
	return j
}

// scanArraySpan returns the exclusive end (past ']') and element count of the array starting at vs.
// Precondition: json.Valid(s) is true and s[vs] == '['.
func scanArraySpan(s []byte, vs int) (arrEnd, count int) {
	pos := skipJSONSpaces(s, vs+1)
	for pos < len(s) && s[pos] != ']' {
		count++
		pos = skipJSONSpaces(s, skipJSONValueEnd(s, pos))
		if pos < len(s) && s[pos] == ',' {
			pos = skipJSONSpaces(s, pos+1)
		}
	}
	return pos + 1, count
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= 0x80 {
			return false
		}
	}
	return true
}

func foldASCIIByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func equalFoldASCIIKey(keyRaw []byte, target string) bool {
	if len(keyRaw) != len(target) {
		return false
	}
	for i := 0; i < len(keyRaw); i++ {
		if foldASCIIByte(keyRaw[i]) != foldASCIIByte(target[i]) {
			return false
		}
	}
	return true
}

func simpleFastKey(keyRaw []byte) bool {
	return bytes.IndexByte(keyRaw, '\\') < 0 && isASCIIBytes(keyRaw)
}

func unquoteFastJSONString(tok []byte) (string, bool) {
	if len(tok) < 2 || tok[0] != '"' {
		return "", false
	}
	inner := tok[1 : len(tok)-1]
	if bytes.IndexByte(inner, '\\') < 0 && isASCIIBytes(inner) {
		return string(inner), true
	}
	var out string
	if err := json.Unmarshal(tok, &out); err != nil {
		return "", false
	}
	return out, true
}

func decodeOptionalStringField(tok []byte, dst *string, writeValue bool) bool {
	if len(tok) == 0 {
		return false
	}
	if tok[0] == 'n' {
		return true
	}
	if tok[0] != '"' {
		return false
	}
	if writeValue {
		s, ok := unquoteFastJSONString(tok)
		if !ok {
			return false
		}
		*dst = s
	}
	return true
}

func validJSONIntOrNullToken(tok []byte) bool {
	if len(tok) == 0 {
		return false
	}
	if tok[0] == 'n' {
		return true
	}
	i := 0
	neg := false
	if tok[0] == '-' {
		neg = true
		i = 1
		if i >= len(tok) {
			return false
		}
	}
	var mag uint64
	for ; i < len(tok); i++ {
		c := tok[i]
		if c < '0' || c > '9' {
			return false
		}
		d := uint64(c - '0')
		if mag > (^uint64(0)-d)/10 {
			return false
		}
		mag = mag*10 + d
	}
	maxPos := uint64(1<<(strconv.IntSize-1) - 1)
	if neg {
		return mag <= maxPos+1
	}
	return mag <= maxPos
}

func scanModelItemMembers(s []byte, objStart, shape int, dstString *string) (int, bool) {
	for pos := objStart + 1; ; {
		keyRaw, vs, ve, next, hasMember := parseObjectMember(s, pos)
		if !hasMember {
			return next, true
		}
		pos = next
		if !simpleFastKey(keyRaw) {
			return 0, false
		}
		tok := s[vs:ve]
		switch shape {
		case modelItemShapeOpenAI:
			switch {
			case equalFoldASCIIKey(keyRaw, "id"):
				if !decodeOptionalStringField(tok, dstString, true) {
					return 0, false
				}
			case equalFoldASCIIKey(keyRaw, "object"), equalFoldASCIIKey(keyRaw, "owned_by"):
				if !decodeOptionalStringField(tok, nil, false) {
					return 0, false
				}
			case equalFoldASCIIKey(keyRaw, "created"):
				if !validJSONIntOrNullToken(tok) {
					return 0, false
				}
			}
		case modelItemShapeGemini:
			switch {
			case equalFoldASCIIKey(keyRaw, "name"):
				if !decodeOptionalStringField(tok, dstString, true) {
					return 0, false
				}
			case equalFoldASCIIKey(keyRaw, "displayName"), equalFoldASCIIKey(keyRaw, "description"):
				if !decodeOptionalStringField(tok, nil, false) {
					return 0, false
				}
			}
		case modelItemShapeAnthropic:
			switch {
			case equalFoldASCIIKey(keyRaw, "id"):
				if !decodeOptionalStringField(tok, dstString, true) {
					return 0, false
				}
			case equalFoldASCIIKey(keyRaw, "created_at"), equalFoldASCIIKey(keyRaw, "display_name"), equalFoldASCIIKey(keyRaw, "type"):
				if !decodeOptionalStringField(tok, nil, false) {
					return 0, false
				}
			}
		}
	}
}

func tryDecodeModelListFast(trimmed []byte, result modelListEnvelope) (bool, error) {
	if !json.Valid(trimmed) {
		return false, nil
	}
	switch env := result.(type) {
	case *openAIModelListEnvelope:
		var tmp openAIModelListEnvelope
		if !scanOpenAIModelListFast(trimmed, &tmp) {
			return false, nil
		}
		*env = tmp
		if env.Data == nil {
			return true, errModelListFieldMissing
		}
		return true, nil
	case *geminiModelListEnvelope:
		var tmp geminiModelListEnvelope
		if !scanGeminiModelListFast(trimmed, &tmp) {
			return false, nil
		}
		*env = tmp
		if env.Models == nil {
			return true, errModelListFieldMissing
		}
		return true, nil
	case *anthropicModelListEnvelope:
		var tmp anthropicModelListEnvelope
		if !scanAnthropicModelListFast(trimmed, &tmp) {
			return false, nil
		}
		*env = tmp
		if env.Data == nil {
			return true, errModelListFieldMissing
		}
		return true, nil
	default:
		return false, nil
	}
}

func scanOpenAIModelListFast(s []byte, env *openAIModelListEnvelope) bool {
	dataSeen := false
	for pos := 1; ; {
		keyRaw, vs, hasMember := readTopMemberHeader(s, pos)
		if !hasMember {
			return true
		}
		if !simpleFastKey(keyRaw) {
			return false
		}
		switch {
		case equalFoldASCIIKey(keyRaw, "object"):
			ve := skipJSONValueEnd(s, vs)
			if !decodeOptionalStringField(s[vs:ve], &env.Object, true) {
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "data"):
			if dataSeen {
				// encoding/json reuses slice backing arrays on duplicate keys; defer to stdlib.
				return false
			}
			dataSeen = true
			if s[vs] == 'n' {
				env.Data = nil
				pos = advanceAfterValue(s, vs+4)
				continue
			}
			if s[vs] != '[' {
				return false
			}
			arrEnd, count := scanArraySpan(s, vs)
			out := make([]model.OpenAIModel, count)
			idx := 0
			p := skipJSONSpaces(s, vs+1)
			for p < arrEnd-1 && s[p] != ']' {
				switch s[p] {
				case 'n':
					p = skipJSONSpaces(s, p+4)
				case '{':
					objEnd, ok := scanModelItemMembers(s, p, modelItemShapeOpenAI, &out[idx].ID)
					if !ok {
						return false
					}
					p = skipJSONSpaces(s, objEnd)
				default:
					return false
				}
				idx++
				if p < arrEnd-1 && s[p] == ',' {
					p = skipJSONSpaces(s, p+1)
				}
			}
			env.Data = out
			pos = advanceAfterValue(s, arrEnd)
		default:
			ve := skipJSONValueEnd(s, vs)
			pos = advanceAfterValue(s, ve)
		}
	}
}

func scanGeminiModelListFast(s []byte, env *geminiModelListEnvelope) bool {
	modelsSeen := false
	for pos := 1; ; {
		keyRaw, vs, hasMember := readTopMemberHeader(s, pos)
		if !hasMember {
			return true
		}
		if !simpleFastKey(keyRaw) {
			return false
		}
		switch {
		case equalFoldASCIIKey(keyRaw, "kind"):
			ve := skipJSONValueEnd(s, vs)
			if !decodeOptionalStringField(s[vs:ve], &env.Kind, true) {
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "nextPageToken"):
			ve := skipJSONValueEnd(s, vs)
			if !decodeOptionalStringField(s[vs:ve], &env.NextPageToken, true) {
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "models"):
			if modelsSeen {
				return false
			}
			modelsSeen = true
			if s[vs] == 'n' {
				env.Models = nil
				pos = advanceAfterValue(s, vs+4)
				continue
			}
			if s[vs] != '[' {
				return false
			}
			arrEnd, count := scanArraySpan(s, vs)
			out := make([]model.GeminiModel, count)
			idx := 0
			p := skipJSONSpaces(s, vs+1)
			for p < arrEnd-1 && s[p] != ']' {
				switch s[p] {
				case 'n':
					p = skipJSONSpaces(s, p+4)
				case '{':
					objEnd, ok := scanModelItemMembers(s, p, modelItemShapeGemini, &out[idx].Name)
					if !ok {
						return false
					}
					p = skipJSONSpaces(s, objEnd)
				default:
					return false
				}
				idx++
				if p < arrEnd-1 && s[p] == ',' {
					p = skipJSONSpaces(s, p+1)
				}
			}
			env.Models = out
			pos = advanceAfterValue(s, arrEnd)
		default:
			ve := skipJSONValueEnd(s, vs)
			pos = advanceAfterValue(s, ve)
		}
	}
}

func scanAnthropicModelListFast(s []byte, env *anthropicModelListEnvelope) bool {
	dataSeen := false
	for pos := 1; ; {
		keyRaw, vs, hasMember := readTopMemberHeader(s, pos)
		if !hasMember {
			return true
		}
		if !simpleFastKey(keyRaw) {
			return false
		}
		switch {
		case equalFoldASCIIKey(keyRaw, "first_id"):
			ve := skipJSONValueEnd(s, vs)
			if !decodeOptionalStringField(s[vs:ve], &env.FirstID, true) {
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "last_id"):
			ve := skipJSONValueEnd(s, vs)
			if !decodeOptionalStringField(s[vs:ve], &env.LastID, true) {
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "has_more"):
			ve := skipJSONValueEnd(s, vs)
			switch s[vs] {
			case 'n':
			case 't':
				env.HasMore = true
			case 'f':
				env.HasMore = false
			default:
				return false
			}
			pos = advanceAfterValue(s, ve)
		case equalFoldASCIIKey(keyRaw, "data"):
			if dataSeen {
				return false
			}
			dataSeen = true
			if s[vs] == 'n' {
				env.Data = nil
				pos = advanceAfterValue(s, vs+4)
				continue
			}
			if s[vs] != '[' {
				return false
			}
			arrEnd, count := scanArraySpan(s, vs)
			out := make([]model.AnthropicModel, count)
			idx := 0
			p := skipJSONSpaces(s, vs+1)
			for p < arrEnd-1 && s[p] != ']' {
				switch s[p] {
				case 'n':
					p = skipJSONSpaces(s, p+4)
				case '{':
					objEnd, ok := scanModelItemMembers(s, p, modelItemShapeAnthropic, &out[idx].ID)
					if !ok {
						return false
					}
					p = skipJSONSpaces(s, objEnd)
				default:
					return false
				}
				idx++
				if p < arrEnd-1 && s[p] == ',' {
					p = skipJSONSpaces(s, p+1)
				}
			}
			env.Data = out
			pos = advanceAfterValue(s, arrEnd)
		default:
			ve := skipJSONValueEnd(s, vs)
			pos = advanceAfterValue(s, ve)
		}
	}
}
