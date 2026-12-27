// Package boundedmap is a map safe for concurrent use that holds at most a
// fixed number of entries, dropping the oldest one (by first insertion) to
// make room. For the process-wide caches of answers asked of a server, which
// would otherwise grow with every endpoint and model ever seen.
package boundedmap

import "sync"

// Map holds at most its bound's entries; the zero value is not usable (New).
type Map[K comparable, V any] struct {
	mu    sync.Mutex
	max   int
	items map[K]V
	order []K // insertion order, oldest first
}

// New is an empty Map holding at most bound entries (at least 1).
func New[K comparable, V any](bound int) *Map[K, V] {
	return &Map[K, V]{max: max(bound, 1), items: map[K]V{}}
}

// Get is the value under k.
func (m *Map[K, V]) Get(k K) (V, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.items[k]
	return v, ok
}

// Put sets k to v. A new key that would pass the bound drops the oldest
// entry first; an existing key keeps its place.
func (m *Map[K, V]) Put(k K, v V) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.put(k, v)
}

// PutIfAbsent sets k to v only when k has no value, and returns the value k
// then has: the first writer's, when two race.
func (m *Map[K, V]) PutIfAbsent(k K, v V) V {
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.items[k]; ok {
		return old
	}
	m.put(k, v)
	return v
}

// Delete removes k.
func (m *Map[K, V]) Delete(k K) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.items[k]; !ok {
		return
	}
	delete(m.items, k)
	for i, o := range m.order {
		if o == k {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

// Len is the number of entries.
func (m *Map[K, V]) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}

func (m *Map[K, V]) put(k K, v V) {
	if _, ok := m.items[k]; !ok {
		for len(m.items) >= m.max && len(m.order) > 0 {
			delete(m.items, m.order[0])
			m.order = m.order[1:]
		}
		m.order = append(m.order, k)
	}
	m.items[k] = v
}
