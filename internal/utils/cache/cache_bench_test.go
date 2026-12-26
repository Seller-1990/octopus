package cache

import (
	"fmt"
	"testing"
)

func BenchmarkCacheGetSetString(b *testing.B) {
	c := New[string, int](128)
	for i := range 1024 {
		c.Set(fmt.Sprintf("channel:model:%d", i), i)
	}
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = fmt.Sprintf("channel:model:%d", i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		c.Get(keys[i&1023])
		i++
	}
}
