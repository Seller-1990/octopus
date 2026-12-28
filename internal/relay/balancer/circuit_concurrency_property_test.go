package balancer

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// P-HALFOPEN-EXCLUSIVE: Open 冷却结束转入 HalfOpen 的并发竞争中，
// 恰好有且仅有 1 个调用方拿到试探放行（tripped=false），其余全部放行拒绝（tripped=true）。
func TestCircuitBreakerHalfOpenConcurrentSingleProbeProperty(t *testing.T) {
	const rounds = 100
	const goroutines = 32
	for r := 0; r < rounds; r++ {
		chID, keyID := 910000+r, 1
		modelName := "halfopen-prop"
		key := circuitKey(chID, keyID, modelName)

		// 直接放入一个冷却已过的 Open 条目以隔离竞态交错而非时间等待。
		entry := &circuitEntry{
			State:           StateOpen,
			TripCount:       1,
			LastFailureTime: time.Now().Add(-2 * GetCooldown(1)),
		}
		globalBreaker.Store(key, entry)

		var allowed atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if tripped, _ := IsTripped(chID, keyID, modelName); !tripped {
					allowed.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()

		entry.mu.Lock()
		state := entry.State
		entry.mu.Unlock()
		globalBreaker.Delete(key)

		if got := allowed.Load(); got != 1 {
			t.Fatalf("round %d: HalfOpen probe permits granted = %d, want exactly 1 (state=%v)", r, got, state)
		}
		if state != StateHalfOpen {
			t.Fatalf("round %d: expected state HalfOpen after admission race, got %v", r, state)
		}
	}
}

// P-OPEN-NO-EXTEND: Open 冷却期内并发的在途迟到失败不得顺延 LastFailureTime 或增加 TripCount。
func TestCircuitBreakerOpenConcurrentLateFailureCooldownInvariantProperty(t *testing.T) {
	const rounds = 50
	for r := 0; r < rounds; r++ {
		chID, keyID := 920000+r, 1
		modelName := "open-cooldown-prop"
		key := circuitKey(chID, keyID, modelName)
		threshold := getThreshold()
		for i := int64(0); i < threshold; i++ {
			RecordFailure(chID, keyID, modelName, FailureHard)
		}
		v, _ := globalBreaker.Load(key)
		entry := v.(*circuitEntry)
		entry.mu.Lock()
		lastFailureBefore := entry.LastFailureTime
		tripsBefore := entry.TripCount
		entry.mu.Unlock()

		var wg sync.WaitGroup
		for g := 0; g < 32; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				kind := FailureHard
				if id%2 == 1 {
					kind = FailureSoftRateLimit
				}
				RecordFailure(chID, keyID, modelName, kind)
			}(g)
		}
		wg.Wait()

		entry.mu.Lock()
		lastFailureAfter := entry.LastFailureTime
		tripsAfter := entry.TripCount
		stateAfter := entry.State
		entry.mu.Unlock()
		globalBreaker.Delete(key)

		if !lastFailureAfter.Equal(lastFailureBefore) {
			t.Fatalf("round %d: late failures extended LastFailureTime during Open: before=%v after=%v", r, lastFailureBefore, lastFailureAfter)
		}
		if tripsAfter != tripsBefore || stateAfter != StateOpen {
			t.Fatalf("round %d: late failures mutated Open trip count/state: trips %d->%d state=%v", r, tripsBefore, tripsAfter, stateAfter)
		}
	}
}
