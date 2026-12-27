// Package filelock serializes "check, then write" on one file across the
// harness: Edit and Write (internal/harness/tools) and checkpoint restore
// (internal/harness/checkpoint) take the same locks, so a restore never lands
// between an Edit's read and its write.
//
// A fixed set of mutexes picked by a hash of the resolved path: bounded, no
// map to grow or clean. Two spellings that resolve to different strings for
// one file (a hard link, a case difference on macOS) may take different locks;
// the staleness check still catches the loser in most orders, but not
// atomically. Process-wide on purpose: two sessions editing one file are
// serialized too.
package filelock

import (
	"hash/fnv"
	"sort"
	"sync"
)

var slots [64]sync.Mutex

func slot(abs string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(abs))
	return int(h.Sum32() % uint32(len(slots)))
}

// Lock locks abs's slot and returns the unlock.
func Lock(abs string) func() {
	m := &slots[slot(abs)]
	m.Lock()
	return m.Unlock
}

// LockAll locks the slots of every path at once, in slot order so two callers
// locking overlapping sets cannot deadlock, and returns the unlock. A caller
// that also holds another lock must take that one after LockAll, never before
// (Edit and Write take one slot, then the checkpoint session lock; restore
// takes its slots, then the session lock).
func LockAll(paths []string) func() {
	seen := make(map[int]bool, len(paths))
	idx := make([]int, 0, len(paths))
	for _, p := range paths {
		if s := slot(p); !seen[s] {
			seen[s] = true
			idx = append(idx, s)
		}
	}
	sort.Ints(idx)
	for _, i := range idx {
		slots[i].Lock()
	}
	return func() {
		for j := len(idx) - 1; j >= 0; j-- {
			slots[idx[j]].Unlock()
		}
	}
}
