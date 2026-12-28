package modelcheck

import (
	"fmt"
	"strings"
	"testing"
)

// Transition 描述一个原子状态迁移步骤。
type Transition[S comparable] struct {
	Label string
	Guard func(s S) bool
	Apply func(s S) S
}

// Result 保存显式状态 BFS 探索汇总与最短反例轨迹。
type Result[S comparable] struct {
	StatesExplored int
	MaxDepth       int
	Violated       bool
	Invariant      string
	Trace          []string
}

type parentLink[S comparable] struct {
	from  S
	label string
}

// Explore 从 initial 穷举所有可交错执行的步骤，对每个后继检查 stateInv，
// 并对每个迁移 (prev,label,next) 检查 transInv（自环 next==prev 也会检查 transInv）。
func Explore[S comparable](
	initial S,
	trans []Transition[S],
	maxStates int,
	stateInv func(s S) string,
	transInv func(prev S, label string, next S) string,
) Result[S] {
	visited := map[S]bool{initial: true}
	parent := map[S]parentLink[S]{}
	q := []S{initial}
	depthOf := map[S]int{initial: 0}
	maxDepth := 0

	for head := 0; head < len(q); head++ {
		cur := q[head]
		if d := depthOf[cur]; d > maxDepth {
			maxDepth = d
		}
		for _, tr := range trans {
			if !tr.Guard(cur) {
				continue
			}
			next := tr.Apply(cur)
			msg := ""
			if transInv != nil {
				msg = transInv(cur, tr.Label, next)
			}
			if msg == "" && stateInv != nil {
				msg = stateInv(next)
			}
			if msg != "" {
				trace := reconstruct(cur, parent)
				trace = append(trace, fmt.Sprintf("  %s (to %+v)  [VIOLATION: %s]", tr.Label, next, msg))
				return Result[S]{StatesExplored: len(visited), Violated: true, Invariant: msg, Trace: trace}
			}
			if next == cur || visited[next] {
				continue
			}
			visited[next] = true
			parent[next] = parentLink[S]{from: cur, label: tr.Label}
			depthOf[next] = depthOf[cur] + 1
			q = append(q, next)
			if len(visited) >= maxStates {
				return Result[S]{StatesExplored: len(visited), MaxDepth: maxDepth}
			}
		}
	}
	return Result[S]{StatesExplored: len(visited), MaxDepth: maxDepth}
}

func reconstruct[S comparable](cur S, parent map[S]parentLink[S]) []string {
	var rev []string
	for {
		link, ok := parent[cur]
		if !ok {
			break
		}
		rev = append(rev, fmt.Sprintf("  %s (from %+v)", link.label, link.from))
		cur = link.from
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return append([]string{"counterexample trace:"}, rev...)
}

type semState struct {
	cnt      int
	aRead    int
	bRead    int
	pcA, pcB int
}

func TestModelCheckerSelfTestOnKnownRace(t *testing.T) {
	buggySteps := []Transition[semState]{
		{Label: "A.read", Guard: func(s semState) bool { return s.pcA == 0 }, Apply: func(s semState) semState { s.aRead = s.cnt; s.pcA = 1; return s }},
		{Label: "A.write", Guard: func(s semState) bool { return s.pcA == 1 }, Apply: func(s semState) semState { s.cnt = s.aRead + 1; s.pcA = 2; return s }},
		{Label: "B.read", Guard: func(s semState) bool { return s.pcB == 0 }, Apply: func(s semState) semState { s.bRead = s.cnt; s.pcB = 1; return s }},
		{Label: "B.write", Guard: func(s semState) bool { return s.pcB == 1 }, Apply: func(s semState) semState { s.cnt = s.bRead + 1; s.pcB = 2; return s }},
	}
	inv := func(s semState) string {
		if s.pcA == 2 && s.pcB == 2 && s.cnt != 2 {
			return fmt.Sprintf("lost update: final counter=%d, want 2", s.cnt)
		}
		return ""
	}
	bad := Explore(semState{}, buggySteps, 10000, inv, nil)
	if !bad.Violated || len(bad.Trace) < 2 {
		t.Fatalf("model checker failed to find known non-atomic semaphore counterexample: %+v", bad)
	}
	t.Logf("SELF-TEST buggy protocol: %s\n%s", bad.Invariant, strings.Join(bad.Trace, "\n"))

	atomicSteps := []Transition[semState]{
		{Label: "A.atomic_inc", Guard: func(s semState) bool { return s.pcA == 0 }, Apply: func(s semState) semState { s.cnt++; s.pcA = 2; return s }},
		{Label: "B.atomic_inc", Guard: func(s semState) bool { return s.pcB == 0 }, Apply: func(s semState) semState { s.cnt++; s.pcB = 2; return s }},
	}
	good := Explore(semState{}, atomicSteps, 10000, inv, nil)
	if good.Violated || good.StatesExplored < 3 {
		t.Fatalf("atomic protocol unexpectedly failed: %+v", good)
	}
}
