package settings

import (
	"sync"
	"time"

	"github.com/weiloon1234/Foundry-Go/clock"
	"github.com/weiloon1234/Foundry-Go/value"
)

// cache retains validated records for keys registered with Options.Cache. It
// is owned by one Manager: there is no process-global state. Each key has an
// epoch; invalidation advances it so a read that started before a write cannot
// install the value it observed afterwards. Records are immutable snapshots, and
// callers always decode fresh values from them.
type cache struct {
	mu      sync.Mutex
	clock   clock.Clock
	entries map[Name]cached
	epochs  map[Name]uint64
}
type cached struct {
	record  value.Optional[Record]
	expires time.Time
}

type cacheRead struct {
	epoch   uint64
	expires time.Time
}

func newCache(source clock.Clock) *cache {
	return &cache{clock: source, entries: make(map[Name]cached), epochs: make(map[Name]uint64)}
}

// lookup returns a fresh entry or the epoch and expiry for installing a read.
func (c *cache) lookup(name Name, ttl time.Duration) (value.Optional[Record], bool, cacheRead) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock.Now()
	entry, ok := c.entries[name]
	if ok && now.Before(entry.expires) {
		return entry.record, true, cacheRead{}
	}
	if ok {
		delete(c.entries, name)
	}
	return value.Optional[Record]{}, false, cacheRead{epoch: c.epochs[name], expires: now.Add(ttl)}
}
func (c *cache) remember(name Name, read cacheRead, record value.Optional[Record]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epochs[name] != read.epoch || !c.clock.Now().Before(read.expires) {
		return
	}
	c.entries[name] = cached{record: record, expires: read.expires}
}
func (c *cache) invalidate(names ...Name) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, name := range names {
		c.epochs[name]++
		delete(c.entries, name)
	}
}

// cached reports a hit only for cache-enabled keys.
func (m *Manager) cached(name Name) (value.Optional[Record], bool, cacheRead) {
	ttl := m.keys[name].cache
	if m.cache == nil || ttl <= 0 {
		return value.Optional[Record]{}, false, cacheRead{}
	}
	return m.cache.lookup(name, ttl)
}
func (m *Manager) remember(name Name, read cacheRead, record value.Optional[Record]) {
	if !read.expires.IsZero() {
		m.cache.remember(name, read, record)
	}
}

// Invalidate drops cached reads for the given keys in this manager. Writes made
// through the manager do this automatically; call it after changing a setting
// by other means, such as a migration or another process's notification.
func (m *Manager) Invalidate(keys ...Selection) error {
	if err := m.Validate(); err != nil {
		return err
	}
	names := make([]Name, 0, len(keys))
	for _, key := range keys {
		registration, err := m.selected(key)
		if err != nil {
			return err
		}
		names = append(names, registration.name)
	}
	m.invalidate(names...)
	return nil
}
func (m *Manager) invalidate(names ...Name) {
	if m.cache != nil {
		m.cache.invalidate(names...)
	}
}
