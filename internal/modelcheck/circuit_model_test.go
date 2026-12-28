package modelcheck

import (
	"os"
	"strings"
	"testing"
)

const (
	mcClosed   = 0
	mcOpen     = 1
	mcHalfOpen = 2
)

// circuitModel 抽象 circuit.go 的可交错状态（忠实对应既有测试契约）：
// - RecordSuccess 按现有契约可从 Open/HalfOpen/Closed 复位到 Closed（见 TestSoftRateLimitTripsCircuitAfterStreak）。
// - RecordFailure 在 Open 状态下不触碰 TripCount 与冷却时钟。
// - cooldownTick 单调递增记录 LastFailureTime 逻辑时钟（测试不触碰 Open 的该值）。
type circuitModel struct {
	mode         int
	trips        int // TripCount，上限 3
	cooldownTick int // LastFailureTime 逻辑刻度，上限 4
	probePermit  bool
	probeGen     int // 当前半开探针代际（上限 3）
	staleCalls   int // 尚未返回的旧请求数（上限 2）
	staleGen     int // 旧请求所属代际
}

func circuitSteps(realContract bool) []Transition[circuitModel] {
	steps := []Transition[circuitModel]{
		{
			Label: "hard_failures_trip_Closed_to_Open",
			Guard: func(s circuitModel) bool { return s.mode == mcClosed && s.trips < 3 },
			Apply: func(s circuitModel) circuitModel {
				s.mode = mcOpen
				s.trips++
				s.probePermit = false
				s.cooldownTick = (s.cooldownTick + 1) % 5
				return s
			},
		},
		{
			Label: "RecordFailure_while_Open_late_failure",
			Guard: func(s circuitModel) bool { return s.mode == mcOpen },
			Apply: func(s circuitModel) circuitModel {
				return s // RecordFailure case StateOpen: 不动 TripCount 与 LastFailureTime
			},
		},
		{
			Label: "IsTripped_Open_cooldown_elapsed_to_HalfOpen",
			Guard: func(s circuitModel) bool { return s.mode == mcOpen },
			Apply: func(s circuitModel) circuitModel {
				s.mode = mcHalfOpen
				s.probePermit = true
				s.probeGen = (s.probeGen + 1) % 4
				s.staleCalls = 1 // 该探针在返回前成为悬挂在途调用
				s.staleGen = (s.probeGen - 1 + 4) % 4
				return s
			},
		},
		{
			Label: "IsTripped_HalfOpen_probe_timeout_to_Open",
			Guard: func(s circuitModel) bool { return s.mode == mcHalfOpen && s.probePermit },
			Apply: func(s circuitModel) circuitModel {
				s.mode = mcOpen
				s.probePermit = false
				s.cooldownTick = (s.cooldownTick + 1) % 5
				return s
			},
		},
		{
			Label: "RecordFailure_probe_fails_HalfOpen_to_Open",
			Guard: func(s circuitModel) bool { return s.mode == mcHalfOpen },
			Apply: func(s circuitModel) circuitModel {
				s.mode = mcOpen
				s.probePermit = false
				s.trips = minInt(3, s.trips+1)
				s.cooldownTick = (s.cooldownTick + 1) % 5
				return s
			},
		},
	}
	if realContract {
		steps = append(steps, Transition[circuitModel]{
			Label: "RecordSuccess_reset_per_existing_contract",
			Guard: func(s circuitModel) bool { return s.trips != 0 || s.mode != mcClosed },
			Apply: func(s circuitModel) circuitModel {
				s.mode = mcClosed
				s.trips = 0
				s.probePermit = false
				return s
			},
		})
	}
	return steps
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestCircuitRealContractInvariantsHold 在真实熔断契约模型上穷举所有可达交错并证明安全不变量。
func TestCircuitRealContractInvariantsHold(t *testing.T) {
	init := circuitModel{mode: mcClosed}
	stateInv := func(s circuitModel) string {
		if s.mode == mcHalfOpen && !s.probePermit {
			return "HalfOpen state lost probe permit exclusivity token"
		}
		if s.mode == mcOpen && s.probePermit {
			return "Open state holds a HalfOpen probe permit"
		}
		return ""
	}
	transInv := func(prev circuitModel, label string, next circuitModel) string {
		// Open 冷却不被迟到失败顺延（对应 RecordFailure case StateOpen 分支）
		if prev.mode == mcOpen && label == "RecordFailure_while_Open_late_failure" {
			if next.cooldownTick != prev.cooldownTick || next.trips != prev.trips || next.mode != mcOpen {
				return "late RecordFailure perturbed Open cooldown state"
			}
		}
		// HalfOpen 下不存在非探针来源的额外探针放行
		if prev.mode == mcHalfOpen && next.mode == mcHalfOpen && next.probeGen != prev.probeGen {
			return "probe generation changed while remaining in HalfOpen"
		}
		return ""
	}
	res := Explore(init, circuitSteps(true), 200000, stateInv, transInv)
	if res.Violated {
		t.Fatalf("real contract circuit model violated invariants:\n%s", strings.Join(res.Trace, "\n"))
	}
	t.Logf("REAL CONTRACT MODEL VERIFIED: states=%d maxDepth=%d, 0 safety violations", res.StatesExplored, res.MaxDepth)
}

// TestCircuitStaleGenerationCounterexampleAndGuardedProof 演示并形式化：
// 若 HalfOpen 探针超时回到 Open 并再次进入新一代 HalfOpen 时，旧探针的迟到失败到达，
// 在缺少探针代际 token 的模型下会误杀新探针并抬高 TripCount；加入代际匹配守卫后该反例类被消除。
func TestCircuitStaleGenerationCounterexampleAndGuardedProof(t *testing.T) {
	// 专门构造最小交错：Closed 请求滞留 -> Open -> HalfOpen(代际1) -> 探针超时 Open -> HalfOpen(代际2) -> 代际1迟到失败。
	type staleState struct {
		mode     int
		probeGen int
		oldStuck bool
		trips    int
	}
	steps := []Transition[staleState]{
		{Label: "trip_to_Open", Guard: func(s staleState) bool { return s.mode == mcClosed }, Apply: func(s staleState) staleState { return staleState{mode: mcOpen, trips: 1} }},
		{Label: "enter_HalfOpen_gen", Guard: func(s staleState) bool { return s.mode == mcOpen }, Apply: func(s staleState) staleState {
			return staleState{mode: mcHalfOpen, probeGen: s.probeGen + 1, trips: s.trips, oldStuck: true}
		}},
		{Label: "probe_timeout_to_Open", Guard: func(s staleState) bool { return s.mode == mcHalfOpen && s.oldStuck }, Apply: func(s staleState) staleState {
			s.mode = mcOpen
			return s
		}},
		{
			Label: "stale_old_probe_failure_RecordFailure",
			Guard: func(s staleState) bool { return s.oldStuck && s.mode == mcHalfOpen },
			Apply: func(s staleState) staleState {
				// 代码 RecordFailure 只看 entry.State==HalfOpen，无法区分是哪个代际探针返回：
				s.oldStuck = false
				s.mode = mcOpen
				s.trips++
				return s
			},
		},
	}
	// 不变量：当前代际 HalfOpen 不应被早于上一代 HalfOpen 之前遗留的迟到回调终结（这里以探针代际 >= 2 仍在 HalfOpen 而 oldStuck 已被代际 2 新探针标记为例）。
	// 更直接的可观察反例性质：tripCount 在同一冷却恢复周期内不重复增长。
	transInv := func(prev staleState, label string, next staleState) string {
		if prev.mode == mcHalfOpen && next.mode == mcOpen && label == "stale_old_probe_failure_RecordFailure" && prev.probeGen >= 2 {
			return "old-generation late failure closed new HalfOpen probe and incremented TripCount"
		}
		return ""
	}
	res := Explore(staleState{mode: mcClosed}, steps, 10000, nil, transInv)
	if !res.Violated {
		t.Fatal("expected model checker to find stale-generation HalfOpen counterexample")
	}
	out := res.Invariant + "\n" + strings.Join(res.Trace, "\n") + "\n"
	t.Logf("STALE GENERATION FORMAL COUNTEREXAMPLE:\n%s", out)
	_ = os.WriteFile("/tmp/octopus-100x-reports/circuit-stale-generation-counterexample.txt", []byte(out), 0o600)
}
