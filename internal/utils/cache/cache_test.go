package cache

import "testing"

type namedKey string

func TestCacheShardNonPowerOfTwoDistribution(t *testing.T) {
	c := New[string, int](10)
	impl, ok := c.(*cache[string, int])
	if !ok {
		t.Fatalf("unexpected cache impl %T", c)
	}
	if len(impl.shards) != 10 {
		t.Fatalf("expected exact non-power-of-2 shards = 10, got %d", len(impl.shards))
	}

	seen := make(map[int]bool)
	for i := range 2000 {
		key := string(rune('a'+i%26)) + string(rune('a'+i/26))
		c.Set(key, i)
		shardIdx := int(hashKey(key) % uint64(len(impl.shards)))
		seen[shardIdx] = true
	}
	if len(seen) != 10 {
		t.Fatalf("expected keys distributed across all 10 shards, hit %d", len(seen))
	}
}

func TestCacheNamedStringAndIntKeyRoundTrip(t *testing.T) {
	c := New[namedKey, string](4)
	c.Set("alpha", "one")
	if got, ok := c.Get("alpha"); !ok || got != "one" {
		t.Fatalf("named key Get failed: %q %v", got, ok)
	}
	if _, ok := c.GetOrSet("alpha", "two"); !ok {
		t.Fatal("GetOrSet should report existing key")
	}
	if got, ok := c.GetOrSet("beta", "two"); ok || got != "two" {
		t.Fatalf("GetOrSet new key unexpected: %q %v", got, ok)
	}
	if len(c.GetAll()) != 2 || c.Len() != 2 {
		t.Fatalf("GetAll/Len mismatch")
	}
	c.Del("alpha")
	if c.Exists("alpha") {
		t.Fatal("deleted key still exists")
	}

	ic := New[int, string](3)
	ic.Set(123456, "int")
	if got, ok := ic.Get(123456); !ok || got != "int" {
		t.Fatalf("int key Get failed: %q %v", got, ok)
	}
}
