package cache

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

// fifoModel 是单个分片在 maxLen > 0 时的精确有界 FIFO 参考模型：
//   - 键首次进入 map 时排到队尾；
//   - 对仍在 map 中的键 Set 只更新值、不改变队列位置；
//   - 队列满时插入新键，驱逐队首键；
//   - Del 立即从 map 与队列移除该键。
//
// 形式化不变量：
//
//	I1: len(vals) == len(order)，order 中无重复键，且 keys(order) == keys(vals)。
//	I2: len(vals) <= maxLen（对应全局 c.Len() <= maxEntries）。
//	I3: 任意键若当前在 vals 中，其值等于最近一次写入值（不被陈旧槽位提前误删）。
type fifoModel[V comparable] struct {
	maxLen int
	order  []int
	vals   map[int]V
}

func newFIFOModel[V comparable](maxLen int) *fifoModel[V] {
	return &fifoModel[V]{maxLen: maxLen, vals: map[int]V{}}
}

func (m *fifoModel[V]) insertNew(k int, v V) {
	if m.maxLen <= 0 {
		m.vals[k] = v
		return
	}
	if len(m.vals) >= m.maxLen {
		victim := m.order[0]
		m.order = m.order[1:]
		delete(m.vals, victim)
	}
	m.order = append(m.order, k)
	m.vals[k] = v
}

func (m *fifoModel[V]) set(k int, v V) {
	if _, ok := m.vals[k]; ok {
		m.vals[k] = v
		return
	}
	m.insertNew(k, v)
}

func (m *fifoModel[V]) getOrSet(k int, v V) (V, bool) {
	if cur, ok := m.vals[k]; ok {
		return cur, true
	}
	m.insertNew(k, v)
	return v, false
}

func (m *fifoModel[V]) del(keys ...int) int {
	n := 0
	for _, k := range keys {
		if _, ok := m.vals[k]; !ok {
			continue
		}
		n++
		delete(m.vals, k)
		for i, existing := range m.order {
			if existing == k {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	}
	return n
}

func (m *fifoModel[V]) clear() {
	m.order = nil
	m.vals = map[int]V{}
}

// TestBoundedCacheHardCapInvariantAllShardCounts 验证隐式不变量 I-C1：
// 对任意 shards > 0、maxEntries >= 1，任意键写入后全局 Len() <= maxEntries。
// 反例（修复前）：maxEntries < shards 时分摊出 maxLen=0 的分片走无界写入分支，全局 Len 可远超 maxEntries。
func TestBoundedCacheHardCapInvariantAllShardCounts(t *testing.T) {
	for _, tc := range []struct {
		shards, maxEntries int
	}{
		{8, 3}, {64, 10}, {16, 16}, {7, 13}, {128, 1}, {4, 6},
	} {
		t.Run(fmt.Sprintf("shards=%d,max=%d", tc.shards, tc.maxEntries), func(t *testing.T) {
			c := NewBounded[int, string](tc.shards, tc.maxEntries)
			for i := 0; i < tc.maxEntries*20; i++ {
				c.Set(i, fmt.Sprintf("v%d", i))
				if got := c.Len(); got > tc.maxEntries {
					t.Fatalf("invariant I-C1 violated: after inserting key %d, Len()=%d > maxEntries=%d (shards=%d)", i, got, tc.maxEntries, tc.shards)
				}
			}
		})
	}
}

// TestBoundedCacheDeleteReinsertPreservesLiveKeys 验证隐式不变量 I-C2：
// 存活的不同键总数未超过分片容量时，任何存活键不得被陈旧 ring 槽位提前驱逐。
// 反例（修复前）：容量 3 下 Set k1 → Del k1 → Set k1 → Set k2 → Set k3 共 3 个活键，
// 但第 5 步驱逐陈旧槽位里的 k1 导致 k1 丢失、Len()=2。
func TestBoundedCacheDeleteReinsertPreservesLiveKeys(t *testing.T) {
	c := NewBounded[int, string](1, 3)
	c.Set(1, "old")
	c.Del(1)
	c.Set(1, "reborn")
	c.Set(2, "v2")
	c.Set(3, "v3")
	for k, want := range map[int]string{1: "reborn", 2: "v2", 3: "v3"} {
		got, ok := c.Get(k)
		if !ok || got != want {
			t.Fatalf("invariant I-C2 violated: Get(%d)=(%q,%v), want (%q,true); live keys <= capacity must not be evicted by stale slots", k, got, ok, want)
		}
	}
	if c.Len() != 3 {
		t.Fatalf("Len()=%d, want 3", c.Len())
	}
}

// TestBoundedCacheMatchesFIFOOracle 用随机操作序列比对精确参考模型（shards=1 定义全局 FIFO）。
func TestBoundedCacheMatchesFIFOOracle(t *testing.T) {
	for seed := int64(1); seed <= 30; seed++ {
		rng := rand.New(rand.NewSource(seed))
		maxLen := 1 + rng.Intn(16)
		c := NewBounded[int, string](1, maxLen)
		m := newFIFOModel[string](maxLen)
		keys := 1 + rng.Intn(40)
		for step := 0; step < 2000; step++ {
			k := rng.Intn(keys)
			op := rng.Intn(10)
			switch {
			case op < 5:
				v := fmt.Sprintf("s%d-%d-%d", seed, step, k)
				c.Set(k, v)
				m.set(k, v)
			case op < 8:
				v := fmt.Sprintf("g%d-%d-%d", seed, step, k)
				gotV, gotLoaded := c.GetOrSet(k, v)
				wantV, wantLoaded := m.getOrSet(k, v)
				if gotV != wantV || gotLoaded != wantLoaded {
					t.Fatalf("seed %d step %d GetOrSet(%d): got (%q,%v) want (%q,%v)", seed, step, k, gotV, gotLoaded, wantV, wantLoaded)
				}
			case op < 9:
				gotN := c.Del(k)
				wantN := m.del(k)
				if gotN != wantN {
					t.Fatalf("seed %d step %d Del(%d): got %d want %d", seed, step, k, gotN, wantN)
				}
			default:
				c.Clear()
				m.clear()
			}
			all := c.GetAll()
			if c.Len() != len(m.vals) || len(all) != len(m.vals) || !reflect.DeepEqual(all, m.vals) {
				t.Fatalf("seed %d step %d state mismatch: got Len=%d entries=%v, model vals=%v order=%v", seed, step, c.Len(), all, m.vals, m.order)
			}
			if c.Len() > maxLen {
				t.Fatalf("seed %d step %d hard cap violated: Len=%d > %d", seed, step, c.Len(), maxLen)
			}
		}
	}
}

// FuzzBoundedCacheInvariants 差分验证有界缓存：
// 1) 任意 shards/maxEntries 组合下硬上限 Len() <= maxEntries（maxEntries>=1 时）；
// 2) shards=1 时与精确 FIFO 参考模型逐步等价。
func FuzzBoundedCacheInvariants(f *testing.F) {
	seeds := [][3]int{
		{8, 3, 0},
		{64, 1, 1},
		{3, 100, 2},
		{1, 3, 3},
		{13, 13, 4},
		{128, 5, 5},
	}
	for _, s := range seeds {
		f.Add(int64(s[0]), int64(s[1]), int64(s[2]))
	}
	f.Fuzz(func(t *testing.T, shards, maxEntries, seed int64) {
		sh := int((shards%128+128)%128) + 1
		mx := int((maxEntries%200+200)%200) + 1
		c := NewBounded[int, int](sh, mx)
		rng := rand.New(rand.NewSource(seed))
		m := newFIFOModel[int](mx)
		for step := 0; step < 500; step++ {
			k := rng.Intn(80)
			v := rng.Intn(1000000)
			op := rng.Intn(10)
			switch {
			case op < 5:
				c.Set(k, v)
				m.set(k, v)
			case op < 8:
				gotV, gotLoaded := c.GetOrSet(k, v)
				wantV, wantLoaded := m.getOrSet(k, v)
				if sh == 1 && (gotV != wantV || gotLoaded != wantLoaded) {
					t.Fatalf("shards=1 GetOrSet mismatch at step %d: got (%d,%v) want (%d,%v)", step, gotV, gotLoaded, wantV, wantLoaded)
				}
			case op < 9:
				gotN := c.Del(k)
				wantN := m.del(k)
				if sh == 1 && gotN != wantN {
					t.Fatalf("shards=1 Del count mismatch: got %d want %d", gotN, wantN)
				}
			default:
				if rng.Intn(8) == 0 {
					c.Clear()
					m.clear()
				}
			}
			if c.Len() > mx {
				t.Fatalf("hard cap violated: Len()=%d > maxEntries=%d (shards=%d)", c.Len(), mx, sh)
			}
			if sh == 1 {
				all := c.GetAll()
				if len(all) != len(m.vals) || !reflect.DeepEqual(all, m.vals) {
					t.Fatalf("shards=1 oracle mismatch at step %d: got %v, want %v", step, all, m.vals)
				}
			}
		}
	})
}
