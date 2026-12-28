package model

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"testing"
)

func TestMergeToolCallDeltaCounterexampleC4(t *testing.T) {
	var out []ToolCall
	out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: "", Type: "function", Function: FunctionCall{Name: "get_weather", Arguments: `{"city":`}})
	out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: "call_search_1", Type: "function", Function: FunctionCall{Name: "web_search", Arguments: `{"q":`}})
	out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: "call_search_1", Type: "function", Function: FunctionCall{Name: "", Arguments: `"go"}`}})
	if len(out) != 2 {
		t.Fatalf("expected 2 distinct tool calls, got %d: %#v", len(out), out)
	}
	if out[0].Function.Name != "get_weather" {
		t.Fatalf("first call name corrupted: %q", out[0].Function.Name)
	}
	if out[1].Function.Name != "web_search" || out[1].Function.Arguments != `{"q":"go"}` {
		t.Fatalf("second call corrupted: %+v", out[1].Function)
	}
}

func TestMergeToolCallDeltaPropertyDistinctCallsNeverCrossContaminate(t *testing.T) {
	rng := rand.New(rand.NewSource(99173))
	for iter := 0; iter < 3000; iter++ {
		n := 2 + rng.Intn(5)
		type callSpec struct {
			id, name string
			parts    []string
		}
		specs := make([]callSpec, n)
		byID := make(map[string]callSpec, n)
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("call_%d_%d", iter, i)
			name := fmt.Sprintf("tool_fn_%d_%d", iter, i)
			full, _ := json.Marshal(map[string]any{"call": i, "text": fmt.Sprintf("value-%d", i)})
			parts := []string{string(full[:5]), string(full[5 : len(full)-2]), string(full[len(full)-2:])}
			specs[i] = callSpec{id: id, name: name, parts: parts}
			byID[id] = specs[i]
		}
		var stream []ToolCall
		// Index reuse across Responses output items (all reuse index 0), some first deltas missing ID.
		missingFirstID := rng.Intn(2) == 0
		for i, sp := range specs {
			for j, part := range sp.parts {
				d := ToolCall{Index: 0, Type: "function", Function: FunctionCall{Name: "", Arguments: part}}
				if j == 0 {
					d.Function.Name = sp.name
					if !missingFirstID || i != 0 {
						d.ID = sp.id
					}
				} else {
					d.ID = sp.id
				}
				stream = append(stream, d)
			}
		}
		var out []ToolCall
		for _, d := range stream {
			out = MergeToolCallDelta(out, d)
		}
		gotIDs := map[string]bool{}
		for _, tc := range out {
			if tc.ID == "" {
				continue
			}
			sp, ok := byID[tc.ID]
			if !ok {
				continue
			}
			gotIDs[tc.ID] = true
			if tc.Function.Name != sp.name {
				t.Fatalf("iter %d: ID %s has wrong name %q (want %q)", iter, tc.ID, tc.Function.Name, sp.name)
			}
			wantArgs := sp.parts[0] + sp.parts[1] + sp.parts[2]
			if tc.Function.Arguments != wantArgs {
				t.Fatalf("iter %d: ID %s args = %q, want %q (cross-call contamination)", iter, tc.ID, tc.Function.Arguments, wantArgs)
			}
		}
		for _, sp := range specs {
			if !gotIDs[sp.id] {
				t.Fatalf("iter %d: missing call %s in output", iter, sp.id)
			}
		}
	}
}

func FuzzMergeToolCallDeltaDistinctIDs(f *testing.F) {
	f.Add("call_a", "call_b")
	f.Fuzz(func(t *testing.T, id1, id2 string) {
		if id1 == "" || id2 == "" || id1 == id2 {
			return
		}
		var out []ToolCall
		out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: id1, Type: "function", Function: FunctionCall{Name: "fn_a", Arguments: `{"x":`}})
		out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: id2, Type: "function", Function: FunctionCall{Name: "fn_b", Arguments: `{"y":`}})
		out = MergeToolCallDelta(out, ToolCall{Index: 0, ID: id2, Type: "function", Function: FunctionCall{Arguments: `2}`}})
		for _, tc := range out {
			if tc.ID == id1 {
				if tc.Function.Name != "fn_a" || tc.Function.Arguments != `{"x":` {
					t.Fatalf("id1 polluted by id2: %+v", tc)
				}
			}
			if tc.ID == id2 {
				if tc.Function.Name != "fn_b" || tc.Function.Arguments != `{"y":2}` {
					t.Fatalf("id2 not assembled correctly: %+v", tc)
				}
			}
		}
	})
}
