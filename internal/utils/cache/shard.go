package cache

import (
	"sync"
)

// shardEntry 记录 map 值及该键在预分配 FIFO 双向链表中的槽位下标（maxLen<=0 无界模式下下标恒为 -1）。
type shardEntry[V any] struct {
	val  V
	node int
}

// fifoNode 是预分配切片上的一个侵入式链表节点。删除或淘汰时立即归还空闲链并清空 key，
// 因此链表中的节点与 map 中的键一一对应，不存在陈旧槽位残留。
type fifoNode[K comparable] struct {
	prev, next int
	key        K
}

// shard 有界模式（maxLen > 0）归纳不变量（所有字段均在 lock 保护下访问）：
//
//	I1: map 中每个键 k 的 entry.node 指向一个有效节点，nodes[entry.node].key == k；
//	    从 listHead 沿 next 遍历恰好经过 len(hashmap) 个互异节点，以 listTail 结尾，顺序即插入先后（FIFO）。
//	I2: 空闲链 freeHead（沿 next 遍历）恰好包含 maxLen - len(hashmap) 个节点，且与活动链表节点集合不相交。
//	证明要点（对 setLocked/del/clear 归纳）：新键插入仅当 len(hashmap)==maxLen 时先摘除并回收队首节点，
//	否则从空闲链取一个未用节点；插入后该节点进入活动链表尾部并写入 map，两个操作原子完成且各占一个节点。
//	更新已存在键、删除已存在键都只同步调整链表与 map 与空闲链，不破坏节点归属划分。因此：
//	  (1) len(hashmap) <= maxLen 恒成立（全局 c.Len() <= maxEntries）；
//	  (2) 当且仅当 len(hashmap) == maxLen 且插入新键时才驱逐最旧活键；存活键不会因历史删除残留槽位被提前驱逐。
type shard[K comparable, V any] struct {
	hashmap  map[K]shardEntry[V]
	lock     sync.RWMutex
	maxLen   int
	nodes    []fifoNode[K]
	freeHead int
	listHead int
	listTail int
}

func newShard[K comparable, V any](maxLen int) *shard[K, V] {
	s := &shard[K, V]{
		hashmap:  make(map[K]shardEntry[V]),
		maxLen:   maxLen,
		listHead: -1,
		listTail: -1,
		freeHead: -1,
	}
	if maxLen > 0 {
		s.nodes = make([]fifoNode[K], maxLen)
		s.resetFreeListLocked()
	}
	return s
}

func (c *shard[K, V]) resetFreeListLocked() {
	c.listHead = -1
	c.listTail = -1
	c.freeHead = 0
	var zero K
	for i := range c.nodes {
		c.nodes[i].prev = i - 1
		c.nodes[i].next = i + 1
		c.nodes[i].key = zero
	}
	c.nodes[len(c.nodes)-1].next = -1
}

// unlinkLocked 将节点 idx 从活动双向链表摘除（不改其 key 与 next 占用前的值）。
func (c *shard[K, V]) unlinkLocked(idx int) {
	p, n := c.nodes[idx].prev, c.nodes[idx].next
	if p >= 0 {
		c.nodes[p].next = n
	} else {
		c.listHead = n
	}
	if n >= 0 {
		c.nodes[n].prev = p
	} else {
		c.listTail = p
	}
}

// pushTailLocked 把空闲链取出的节点放到活动链表尾部。
func (c *shard[K, V]) pushTailLocked(idx int, k K) {
	c.nodes[idx].key = k
	c.nodes[idx].prev = c.listTail
	c.nodes[idx].next = -1
	if c.listTail >= 0 {
		c.nodes[c.listTail].next = idx
	} else {
		c.listHead = idx
	}
	c.listTail = idx
}

// releaseNodeLocked 在已摘除 map 与 unlink 后，把节点归还空闲链并清空 key。
func (c *shard[K, V]) releaseNodeLocked(idx int) {
	var zero K
	c.nodes[idx].key = zero
	c.nodes[idx].prev = -1
	c.nodes[idx].next = c.freeHead
	c.freeHead = idx
}

func (c *shard[K, V]) setLocked(k K, v V) {
	if c.maxLen <= 0 {
		c.hashmap[k] = shardEntry[V]{val: v, node: -1}
		return
	}
	if e, exists := c.hashmap[k]; exists {
		e.val = v
		c.hashmap[k] = e
		return
	}
	if len(c.hashmap) >= c.maxLen && c.listHead >= 0 {
		victimIdx := c.listHead
		victimKey := c.nodes[victimIdx].key
		c.unlinkLocked(victimIdx)
		delete(c.hashmap, victimKey)
		c.releaseNodeLocked(victimIdx)
	}
	idx := c.freeHead
	c.freeHead = c.nodes[idx].next
	c.pushTailLocked(idx, k)
	c.hashmap[k] = shardEntry[V]{val: v, node: idx}
}

func (c *shard[K, V]) set(k K, v V) {
	c.lock.Lock()
	c.setLocked(k, v)
	c.lock.Unlock()
}

func (c *shard[K, V]) get(k K) (V, bool) {
	c.lock.RLock()
	item, exist := c.hashmap[k]
	c.lock.RUnlock()
	if !exist {
		var zero V
		return zero, false
	}
	return item.val, true
}

func (c *shard[K, V]) getOrSet(k K, v V) (V, bool) {
	c.lock.Lock()
	defer c.lock.Unlock()
	if item, exist := c.hashmap[k]; exist {
		return item.val, true
	}
	c.setLocked(k, v)
	return v, false
}

func (c *shard[K, V]) del(k K) int {
	c.lock.Lock()
	defer c.lock.Unlock()
	e, found := c.hashmap[k]
	if !found {
		return 0
	}
	delete(c.hashmap, k)
	if c.maxLen > 0 {
		c.unlinkLocked(e.node)
		c.releaseNodeLocked(e.node)
	}
	return 1
}

func (c *shard[K, V]) clear() {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.hashmap = make(map[K]shardEntry[V], len(c.hashmap))
	if c.maxLen > 0 {
		c.resetFreeListLocked()
	}
}

func (c *shard[K, V]) getAll() map[K]V {
	c.lock.RLock()
	defer c.lock.RUnlock()
	result := make(map[K]V, len(c.hashmap))
	for k, v := range c.hashmap {
		result[k] = v.val
	}
	return result
}

func (c *shard[K, V]) len() int {
	c.lock.RLock()
	defer c.lock.RUnlock()
	return len(c.hashmap)
}
