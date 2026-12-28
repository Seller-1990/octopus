package modelcheck

import "testing"

// drainModel 建模 PR #29 停机 drain 协议：关闭准入 -> 取消根 context -> 等待在途完成或超时兜底返回。
type drainModel struct {
	closing             bool
	drainReturned       bool
	timedOutReturn      bool
	inFlight            int
	lateWriteAfterClean int
}

func drainTransitions() []Transition[drainModel] {
	return []Transition[drainModel]{
		{
			Label: "submit_new_task",
			Guard: func(s drainModel) bool { return !s.closing && s.inFlight < 3 },
			Apply: func(s drainModel) drainModel { s.inFlight++; return s },
		},
		{
			Label: "begin_drain_close_admission_and_cancel_root",
			Guard: func(s drainModel) bool { return !s.closing },
			Apply: func(s drainModel) drainModel { s.closing = true; return s },
		},
		{
			Label: "inflight_task_finish",
			Guard: func(s drainModel) bool { return s.inFlight > 0 },
			Apply: func(s drainModel) drainModel {
				s.inFlight--
				// 仅当 drain 是在超时兜底路径返回时才可能出现完成后还有迟到写入；
				// 若是 inFlight==0 的干净返回则 drain 不可能有在途任务残留。
				if s.drainReturned && !s.timedOutReturn {
					s.lateWriteAfterClean++
				}
				return s
			},
		},
		{
			Label: "drain_timeout_return_with_inflight_remaining",
			Guard: func(s drainModel) bool { return s.closing && !s.drainReturned && s.inFlight > 0 },
			Apply: func(s drainModel) drainModel { s.drainReturned = true; s.timedOutReturn = true; return s },
		},
		{
			Label: "drain_clean_return_zero_inflight",
			Guard: func(s drainModel) bool { return s.closing && !s.drainReturned && s.inFlight == 0 },
			Apply: func(s drainModel) drainModel { s.drainReturned = true; s.timedOutReturn = false; return s },
		},
	}
}

func TestDrainModelSafetyAndProgressInvariants(t *testing.T) {
	stateInv := func(s drainModel) string {
		if s.lateWriteAfterClean > 0 {
			return "task finished after clean zero-inflight drain return"
		}
		return ""
	}
	transInv := func(prev drainModel, label string, next drainModel) string {
		if prev.closing && next.inFlight > prev.inFlight {
			return "inFlight increased after drain closed admission"
		}
		return ""
	}
	res := Explore(drainModel{}, drainTransitions(), 200000, stateInv, transInv)
	if res.Violated {
		t.Fatalf("drain model violated safety invariants: %+v", res.Trace)
	}
	if res.StatesExplored < 10 {
		t.Fatalf("drain model explored too few states: %d", res.StatesExplored)
	}
	t.Logf("DRAIN MODEL VERIFIED: states=%d maxDepth=%d, 0 violations", res.StatesExplored, res.MaxDepth)

	// 反例自检：若 drain 在 inFlight>0 时直接报告完成却未标记为超时兜底（即旧协议 context.Background 下任务未随取消收敛却被视作结束），
	// 随后任务完成写入触发 lateWriteAfterClean > 0 反例。
	badSteps := []Transition[drainModel]{
		{Label: "submit", Guard: func(s drainModel) bool { return s.inFlight == 0 }, Apply: func(s drainModel) drainModel { s.inFlight = 1; return s }},
		{Label: "premature_drain_return_without_cancel", Guard: func(s drainModel) bool { return s.inFlight == 1 && !s.drainReturned }, Apply: func(s drainModel) drainModel {
			s.closing = true
			s.drainReturned = true
			s.timedOutReturn = false
			return s
		}},
		{Label: "late_finish_write", Guard: func(s drainModel) bool { return s.drainReturned && s.inFlight > 0 }, Apply: func(s drainModel) drainModel { s.inFlight--; s.lateWriteAfterClean++; return s }},
	}
	bad := Explore(drainModel{}, badSteps, 100, func(s drainModel) string {
		if s.lateWriteAfterClean > 0 {
			return "orphan task side effect observed after drain claimed clean completion"
		}
		return ""
	}, nil)
	if !bad.Violated {
		t.Fatal("expected model checker to find premature drain return orphan write counterexample")
	}
}
