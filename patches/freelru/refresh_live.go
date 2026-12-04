package freelru

import "time"

// NextExpiration returns a lower bound for the earliest entry expiration.
func (c *Cache[K, V]) NextExpiration() time.Time {
	var expire int64
	if c.sharded == nil {
		c.synced.mu.Lock()
		expire = c.synced.lru.nextExpire
		c.synced.mu.Unlock()
	} else {
		for shard := range c.sharded.lrus {
			c.sharded.mus[shard].Lock()
			candidate := c.sharded.lrus[shard].nextExpire
			c.sharded.mus[shard].Unlock()
			if candidate != 0 && (expire == 0 || candidate < expire) {
				expire = candidate
			}
		}
	}
	if expire == 0 {
		return time.Time{}
	}
	return time.UnixMilli(expire)
}

// GetAndRefreshOrAddLive refreshes an unexpired entry or creates its replacement.
func (c *Cache[K, V]) GetAndRefreshOrAddLive(key K, constructor func() (V, bool)) (V, bool, bool) {
	if c.sharded == nil {
		cache := c.synced
		hash := cache.lru.hash(key)
		cache.mu.Lock()
		value, updated, ok, _ := cache.lru.getAndRefreshOrAddLive(hash, key, constructor)
		cache.mu.Unlock()
		return value, updated, ok
	}
	cache := c.sharded
	hash := cache.hash(key)
	shard := (hash >> 16) & cache.mask
	cache.mus[shard].Lock()
	value, updated, ok, currentTime := cache.lrus[shard].getAndRefreshOrAddLive(hash, key, constructor)
	cache.mus[shard].Unlock()
	if !updated && ok {
		cache.sweepExpired(shard, currentTime)
	}
	return value, updated, ok
}

// RefreshLiveValue only refreshes the expected entry while it is still live.
func (c *Cache[K, V]) RefreshLiveValue(key K, value V) {
	if c.sharded == nil {
		cache := c.synced
		hash := cache.lru.hash(key)
		cache.mu.Lock()
		cache.lru.refreshLiveValue(hash, key, value)
		cache.mu.Unlock()
		return
	}
	cache := c.sharded
	hash := cache.hash(key)
	shard := (hash >> 16) & cache.mask
	cache.mus[shard].Lock()
	cache.lrus[shard].refreshLiveValue(hash, key, value)
	cache.mus[shard].Unlock()
}

func (lru *LRU[K, V]) refreshLiveValue(hash uint32, key K, value V) {
	pos, currentTime, ok := lru.livePosition(hash, key)
	if ok && lru.elements[pos].value == value {
		lru.refreshPosition(pos, currentTime)
	}
}

func (lru *LRU[K, V]) getAndRefreshOrAddLive(hash uint32, key K, constructor func() (V, bool)) (V, bool, bool, int64) {
	pos, currentTime, ok := lru.livePosition(hash, key)
	if !ok {
		return lru.getAndRefreshOrAdd(hash, key, constructor)
	}
	lru.refreshPosition(pos, currentTime)
	lru.metrics.Hits++
	return lru.elements[pos].value, true, true, 0
}

// A lookup and its refresh share one clock sample under the same cache lock.
func (lru *LRU[K, V]) livePosition(hash uint32, key K) (uint32, int64, bool) {
	pos, ok := lru.findKeyNoExpire(hash, key)
	if !ok {
		return emptyBucket, 0, false
	}
	currentTime := now()
	if expire := lru.elements[pos].expire; expire != 0 && expire <= currentTime {
		lru.removeAt(pos)
		return emptyBucket, 0, false
	}
	return pos, currentTime, true
}

func (lru *LRU[K, V]) refreshPosition(pos uint32, currentTime int64) {
	if pos != lru.head {
		lru.unlinkElement(pos)
		lru.setHead(pos)
	}
	lru.refreshLifetimeAt(pos, currentTime)
}
