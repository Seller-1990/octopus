package helper

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
)

// FuzzReadModelFetchBodyBoundaries 验证 readModelFetchBody 的边界不变量（固化 PR #27 的 16384 字节修复）：
//
//	P1: 2xx 且 len(body) <= limit 时成功返回完整字节（含 len == limit 恰好等于上限、以及恰好 16384 字节），不报超限错误；
//	P2: 2xx 且 len(body) > limit（limit>=0）时返回 errModelFetchBodyTooLarge 且不返回部分 body；
//	P3: Content-Length 头（-1、精确值、偏大值）不影响判定结果；
//	P4: 非 2xx 返回至多 16384 字节错误预览且 err == nil。
func FuzzReadModelFetchBodyBoundaries(f *testing.F) {
	f.Add(16383, 16384, 0, 200)
	f.Add(16384, 16384, 0, 200)
	f.Add(16385, 16384, 1, 200)
	f.Add(65536, 65536, 2, 201)
	f.Add(0, 0, 0, 200)
	f.Add(16384, 0, 0, 400)
	f.Add(20000, 100, 2, 429)

	f.Fuzz(func(t *testing.T, bodyLen, limit, clMode, status int) {
		// cap work size so fuzz stays fast
		if bodyLen < 0 {
			bodyLen = -bodyLen % (4 << 20)
		} else {
			bodyLen = bodyLen % (4 << 20)
		}
		if limit < 0 {
			limit = limit % 65536 // negative limits stay negative
		} else {
			limit = limit % (4 << 20)
		}
		code := 200 + int(status%3) // 200..202 (2xx)
		if status >= 100 {
			code = 400 + int(status%100) // 400..499 non-2xx
		}

		payload := bytes.Repeat([]byte{'x'}, int(bodyLen))
		var cl int64
		switch clMode % 3 {
		case 0:
			cl = -1
		case 1:
			cl = int64(bodyLen)
		default:
			cl = int64(bodyLen) + 4096
		}
		resp := &http.Response{
			StatusCode:    code,
			ContentLength: cl,
			Body:          io.NopCloser(bytes.NewReader(payload)),
		}
		got, err := readModelFetchBody(resp, int(limit))
		if code >= 200 && code < 300 {
			if limit >= 0 && bodyLen <= limit {
				if err != nil || !bytes.Equal(got, payload) {
					t.Fatalf("P1 violated: len=%d limit=%d cl=%d status=%d: err=%v, gotLen=%d", bodyLen, limit, cl, code, err, len(got))
				}
			} else {
				if !errors.Is(err, errModelFetchBodyTooLarge) {
					t.Fatalf("P2 violated: len=%d limit=%d cl=%d status=%d: expected too-large error, got err=%v", bodyLen, limit, cl, code, err)
				}
				if len(got) != 0 {
					t.Fatalf("P2 violated: expected nil/empty body on too-large error, got len=%d", len(got))
				}
			}
		} else {
			wantLen := bodyLen
			if wantLen > maxModelFetchErrorBytes {
				wantLen = maxModelFetchErrorBytes
			}
			if err != nil || len(got) != wantLen {
				t.Fatalf("P4 violated: status=%d len=%d: got err=%v len=%d, want err=nil len=%d", code, bodyLen, err, len(got), wantLen)
			}
		}
	})
}
