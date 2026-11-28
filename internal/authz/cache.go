package authz

import (
	"container/list"
	"context"
	"sync"

	"github.com/gofrs/uuid"
)

// CachedStore keeps the grants a store returned, per user and access_version (spec §8). A change of a user's grants
// bumps users.access_version in the same transaction, the version is read with every request, so an entry made under
// an older version is never used: a revocation made on one replica takes effect on the next request of any other.
// The cache is bounded; the least recently used entries go first.
type CachedStore struct {
	next     GrantStore
	mu       sync.Mutex
	platform *lru[uuid.UUID, versioned[[]Grant]]
	events   *lru[eventKey, versioned[[]Grant]]
	all      *lru[uuid.UUID, versioned[map[uuid.UUID][]Grant]]
}

type eventKey struct{ user, event uuid.UUID }

type versioned[T any] struct {
	version int64
	value   T
}

// NewCachedStore wraps next; size bounds each of the three caches (a non-positive size is 10000).
func NewCachedStore(next GrantStore, size int) *CachedStore {
	if size <= 0 {
		size = 10000
	}
	return &CachedStore{
		next:     next,
		platform: newLRU[uuid.UUID, versioned[[]Grant]](size),
		events:   newLRU[eventKey, versioned[[]Grant]](size),
		all:      newLRU[uuid.UUID, versioned[map[uuid.UUID][]Grant]](size),
	}
}

// PlatformGrants implements GrantStore.
func (c *CachedStore) PlatformGrants(ctx context.Context, s Subject) ([]Grant, error) {
	c.mu.Lock()
	hit, ok := c.platform.get(s.UserID)
	c.mu.Unlock()
	if ok && hit.version == s.Version {
		return hit.value, nil
	}
	grants, err := c.next.PlatformGrants(ctx, s)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.platform.put(s.UserID, versioned[[]Grant]{s.Version, grants})
	c.mu.Unlock()
	return grants, nil
}

// EventGrants implements GrantStore.
func (c *CachedStore) EventGrants(ctx context.Context, s Subject, eventID uuid.UUID) ([]Grant, error) {
	key := eventKey{s.UserID, eventID}
	c.mu.Lock()
	hit, ok := c.events.get(key)
	c.mu.Unlock()
	if ok && hit.version == s.Version {
		return hit.value, nil
	}
	grants, err := c.next.EventGrants(ctx, s, eventID)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.events.put(key, versioned[[]Grant]{s.Version, grants})
	c.mu.Unlock()
	return grants, nil
}

// AllEventGrants implements GrantStore.
func (c *CachedStore) AllEventGrants(ctx context.Context, s Subject) (map[uuid.UUID][]Grant, error) {
	c.mu.Lock()
	hit, ok := c.all.get(s.UserID)
	c.mu.Unlock()
	if ok && hit.version == s.Version {
		return hit.value, nil
	}
	grants, err := c.next.AllEventGrants(ctx, s)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.all.put(s.UserID, versioned[map[uuid.UUID][]Grant]{s.Version, grants})
	c.mu.Unlock()
	return grants, nil
}

// lru is a least-recently-used map; the caller holds the lock.
type lru[K comparable, V any] struct {
	size  int
	order *list.List
	items map[K]*list.Element
}

type lruEntry[K comparable, V any] struct {
	key K
	val V
}

func newLRU[K comparable, V any](size int) *lru[K, V] {
	return &lru[K, V]{size: size, order: list.New(), items: map[K]*list.Element{}}
}

func (l *lru[K, V]) get(k K) (V, bool) {
	if el, ok := l.items[k]; ok {
		l.order.MoveToFront(el)
		return el.Value.(*lruEntry[K, V]).val, true
	}
	var zero V
	return zero, false
}

func (l *lru[K, V]) put(k K, v V) {
	if el, ok := l.items[k]; ok {
		el.Value.(*lruEntry[K, V]).val = v
		l.order.MoveToFront(el)
		return
	}
	l.items[k] = l.order.PushFront(&lruEntry[K, V]{k, v})
	if l.order.Len() > l.size {
		oldest := l.order.Back()
		l.order.Remove(oldest)
		delete(l.items, oldest.Value.(*lruEntry[K, V]).key)
	}
}
