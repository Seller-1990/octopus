package cache

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
)

func TestBoundedSingleShardExactFIFOProperty(t *testing.T) {
	const maxN = 50
	c := NewBounded[string, int](1, maxN)

	// Sequential inserts without churn: exact FIFO window.
	for i := 0; i < 300; i++ {
		c.Set(fmt.Sprintf("k%03d", i), i)
		if c.Len() > maxN {
			t.Fatalf("Len() = %d > maxN %d after %d inserts", c.Len(), maxN, i+1)
		}
	}
	for i := 0; i < 250; i++ {
		if _, ok := c.Get(fmt.Sprintf("k%03d", i)); ok {
			t.Fatalf("old key k%03d should have been evicted", i)
		}
	}
	for i := 250; i < 300; i++ {
		if v, ok := c.Get(fmt.Sprintf("k%03d", i)); !ok || v != i {
			t.Fatalf("recent key k%03d missing or wrong value (got %d, %t)", i, v, ok)
		}
	}

	// Overwriting an existing key (via Set or GetOrSet) must NOT evict other keys or refresh its FIFO position.
	c.Set("k299", 999)
	if v, _ := c.Get("k299"); v != 999 || c.Len() != maxN {
		t.Fatalf("overwrite failed: v=%d len=%d", v, c.Len())
	}
	if v, loaded := c.GetOrSet("k298", 12345); v != 298 || loaded != true {
		t.Fatalf("GetOrSet on existing key should return existing value: got %v loaded=%t", v, loaded)
	}
	// Insert one more new key -> evicts oldest k250, k298 and k299 still survive.
	c.Set("k300", 300)
	if _, ok := c.Get("k250"); ok {
		t.Fatal("expected oldest key k250 evicted after next insert")
	}
	if v, ok := c.Get("k298"); !ok || v != 298 {
		t.Fatalf("GetOrSet overwrote value or wrong eviction order: k298=%d ok=%t", v, ok)
	}
	if v, ok := c.Get("k299"); !ok || v != 999 {
		t.Fatalf("k299 overwritten value lost: v=%d ok=%t", v, ok)
	}
}

func TestBoundedPropertyChurnNeverExceedsExactBoundAndKeepsLiveKeys(t *testing.T) {
	rng := rand.New(rand.NewPCG(4242, 7))
	const (
		shards = 16
		maxN   = 1000
	)
	c := NewBounded[int, int](shards, maxN)
	for step := 0; step < 80000; step++ {
		key := rng.IntN(4000)
		switch rng.IntN(10) {
		case 0, 1, 2:
			if n := c.Del(key); n < 0 || n > 1 {
				t.Fatalf("Del returned invalid count %d", n)
			}
		case 3:
			c.Clear()
		case 4, 5:
			v := rng.IntN(1 << 20)
			got, loaded := c.GetOrSet(key, v)
			if cur, ok := c.Get(key); !ok || cur != got {
				t.Fatalf("GetOrSet result not retrievable immediately at step %d (loaded=%t): cur=%v ok=%t want %v", step, loaded, cur, ok, got)
			}
		default:
			v := rng.IntN(1 << 20)
			c.Set(key, v)
		}
		if c.Len() > maxN {
			t.Fatalf("step %d: Len() = %d exceeded exact maxN %d", step, c.Len(), maxN)
		}
	}
	// Multi-shard property: across repeated fills far beyond capacity, Len() never exceeds exact maxN.
	for round := 0; round < 50; round++ {
		c.Clear()
		for i := 0; i < maxN*10; i++ {
			c.Set(rng.IntN(maxN*20), i)
		}
		if c.Len() > maxN {
			t.Fatalf("round %d multi-shard hard bound exceeded: Len()=%d > %d", round, c.Len(), maxN)
		}
	}

	// Single-shard (deterministic) checks: overwrites of existing keys never evict, and refill after Clear keeps all keys.
	s := NewBounded[int, int](1, maxN)
	for i := 0; i < 50000; i++ {
		s.Set(i%maxN, i)
	}
	if s.Len() != maxN {
		t.Fatalf("single-shard overwriting %d existing keys changed Len() to %d", maxN, s.Len())
	}
	s.Clear()
	for i := 0; i < maxN; i++ {
		s.Set(i, i)
	}
	if s.Len() != maxN {
		t.Fatalf("single-shard after Clear filling maxN keys gave Len()=%d want %d", s.Len(), maxN)
	}
	for i := 0; i < maxN; i++ {
		if v, ok := s.Get(i); !ok || v != i {
			t.Fatalf("single-shard premature eviction of key %d (v=%d ok=%t)", i, v, ok)
		}
	}
}

func TestBoundedClearAndUnboundedCompatibility(t *testing.T) {
	c := NewBounded[int, int](4, 64)
	for i := 0; i < 1000; i++ {
		c.Set(i, i)
	}
	if c.Len() != 64 {
		t.Fatalf("expected Len()=64, got %d", c.Len())
	}
	c.Clear()
	if c.Len() != 0 {
		t.Fatalf("Clear did not empty cache, Len()=%d", c.Len())
	}
	single := NewBounded[int, int](1, 64)
	single.Clear()
	for i := 0; i < 64; i++ {
		single.Set(i, i)
	}
	if single.Len() != 64 {
		t.Fatalf("ring state after Clear failed to refill cleanly, Len()=%d", single.Len())
	}

	// Non-positive maxEntries means unbounded (same behavior as New).
	u := NewBounded[int, int](4, 0)
	for i := 0; i < 5000; i++ {
		u.Set(i, i)
	}
	if u.Len() != 5000 {
		t.Fatalf("NewBounded with maxEntries<=0 should be unbounded, got Len()=%d", u.Len())
	}
}

func TestBoundedConcurrentStressStaysWithinBound(t *testing.T) {
	const (
		maxN    = 512
		workers = 16
	)
	c := NewBounded[int, int](8, maxN)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(seed+1), 99))
			for i := 0; i < 10000; i++ {
				k := rng.IntN(3000)
				switch rng.IntN(5) {
				case 0:
					c.Del(k)
				case 1:
					c.GetOrSet(k, i)
				case 2:
					c.Get(k)
				default:
					c.Set(k, i)
				}
			}
		}(w)
	}
	wg.Wait()
	if c.Len() > maxN {
		t.Fatalf("after concurrent stress Len() = %d > %d", c.Len(), maxN)
	}
}
