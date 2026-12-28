// This implementation is based on and modified from https://github.com/fanjindong/go-cache
package cache

import (
	"fmt"
	"reflect"
	"strconv"

	"github.com/cespare/xxhash/v2"
)

func keyToString[K comparable](key K) string {
	switch k := any(key).(type) {
	case string:
		return k
	case int:
		return strconv.Itoa(k)
	case int64:
		return strconv.FormatInt(k, 10)
	case uint64:
		return strconv.FormatUint(k, 10)
	}
	// 命名字符串类型（如 model.SettingKey）直接取底层字符串，避免 fmt.Sprintf 反射与额外拷贝。
	v := reflect.ValueOf(key)
	if v.IsValid() && v.Kind() == reflect.String {
		return v.String()
	}
	return fmt.Sprintf("%v", key)
}

func hashKey[K comparable](key K) uint64 {
	if s, ok := any(key).(string); ok {
		return xxhash.Sum64String(s)
	}
	return xxhash.Sum64String(keyToString(key))
}

type Cache[K comparable, V any] interface {
	Set(k K, v V)
	Get(k K) (V, bool)
	GetOrSet(k K, v V) (V, bool)
	GetAll() map[K]V
	Del(keys ...K) int
	Exists(keys ...K) bool
	Len() int
	Clear()
}

func New[K comparable, V any](shards int) Cache[K, V] {
	if shards <= 0 {
		shards = 1024
	}

	c := &cache[K, V]{
		shards: make([]*shard[K, V], shards),
	}
	for i := 0; i < shards; i++ {
		c.shards[i] = newShard[K, V](0)
	}

	return c
}

// NewBounded 创建按分片 FIFO 驱逐的有界缓存：当 maxEntries > 0 时，全局 Len() 严格不超过
// maxEntries（分片数收敛到 min(shards, maxEntries)，保证每个分片 maxLen >= 1 且 maxLen 之和为 maxEntries）。
// maxEntries <= 0 时回退为无界 New(shards)。
func NewBounded[K comparable, V any](shards int, maxEntries int) Cache[K, V] {
	if maxEntries <= 0 {
		return New[K, V](shards)
	}
	if shards <= 0 {
		shards = 16
	}
	if shards > maxEntries {
		shards = maxEntries
	}
	base, rem := maxEntries/shards, maxEntries%shards
	c := &cache[K, V]{
		shards: make([]*shard[K, V], shards),
	}
	for i := 0; i < shards; i++ {
		capN := base
		if i < rem {
			capN++
		}
		c.shards[i] = newShard[K, V](capN)
	}
	return c
}

type cache[K comparable, V any] struct {
	shards []*shard[K, V]
}

func (c *cache[K, V]) Set(k K, v V) {
	hashedKey := hashKey(k)
	shard := c.getShard(hashedKey)
	shard.set(k, v)
}

func (c *cache[K, V]) Get(k K) (V, bool) {
	hashedKey := hashKey(k)
	shard := c.getShard(hashedKey)
	return shard.get(k)
}

func (c *cache[K, V]) GetOrSet(k K, v V) (V, bool) {
	hashedKey := hashKey(k)
	shard := c.getShard(hashedKey)
	return shard.getOrSet(k, v)
}

func (c *cache[K, V]) GetAll() map[K]V {
	result := make(map[K]V)
	for _, shard := range c.shards {
		shardData := shard.getAll()
		for k, v := range shardData {
			result[k] = v
		}
	}
	return result
}

func (c *cache[K, V]) Del(ks ...K) int {
	var count int
	for _, k := range ks {
		hashedKey := hashKey(k)
		shard := c.getShard(hashedKey)
		count += shard.del(k)
	}
	return count
}

func (c *cache[K, V]) Exists(ks ...K) bool {
	for _, k := range ks {
		if _, found := c.Get(k); !found {
			return false
		}
	}
	return true
}

func (c *cache[K, V]) Len() int {
	var count int
	for _, shard := range c.shards {
		count += shard.len()
	}
	return count
}

func (c *cache[K, V]) getShard(hashedKey uint64) (shard *shard[K, V]) {
	// 直接取模支持任意分片数（非 2 的幂分片也能全部均匀参与，无位掩码截断或移位溢出问题）。
	return c.shards[hashedKey%uint64(len(c.shards))]
}

func (c *cache[K, V]) Clear() {
	for _, s := range c.shards {
		s.clear()
	}
}
