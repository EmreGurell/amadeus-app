package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"
)

// A room message POST whose reply is lost on the network is retried by the client;
// without a key the retry would post the message (and dispatch the agents) twice.
// The client sends the same client_message_id for every attempt of one message.
// The gateway remembers the successful reply for a while, makes a concurrent
// duplicate wait for the first attempt, and refuses the key if it comes back with
// a different message. The memory is per process: a gateway restart forgets it,
// which is acceptable for a retry that follows the original within seconds.
const (
	maxClientMessageIDLength = 128
	roomPostDedupeTTL        = 10 * time.Minute
	roomPostDedupeMaxEntries = 2048
)

var errClientMessageIDReused = errors.New("client_message_id başka bir mesajla kullanılmış")

type roomPostEntry struct {
	fingerprint string
	done        chan struct{} // closed when the first attempt finished
	response    *roomPostMessageResponse
	storedAt    time.Time
}

type roomPostDedupe struct {
	mu      sync.Mutex
	entries map[string]*roomPostEntry
	now     func() time.Time
}

func newRoomPostDedupe() *roomPostDedupe {
	return &roomPostDedupe{entries: map[string]*roomPostEntry{}, now: time.Now}
}

// roomPostReplays is shared by every room: keys include the room id.
var roomPostReplays = newRoomPostDedupe()

func roomPostFingerprint(message string, dispatchTo []string) string {
	to := append([]string(nil), dispatchTo...)
	sort.Strings(to)
	sum := sha256.Sum256([]byte(message + "\x00" + strings.Join(to, "\x00")))
	return hex.EncodeToString(sum[:])
}

// begin registers the first attempt for key (owner == true) or returns what an
// earlier attempt left. A finished earlier attempt yields its stored reply; one
// still running is waited for, and if it failed the caller becomes the owner.
func (d *roomPostDedupe) begin(ctx context.Context, key, fingerprint string) (owner bool, replay *roomPostMessageResponse, err error) {
	for {
		d.mu.Lock()
		d.evictLocked()
		entry, ok := d.entries[key]
		if !ok {
			d.entries[key] = &roomPostEntry{fingerprint: fingerprint, done: make(chan struct{}), storedAt: d.now()}
			d.mu.Unlock()
			return true, nil, nil
		}
		if entry.fingerprint != fingerprint {
			d.mu.Unlock()
			return false, nil, errClientMessageIDReused
		}
		select {
		case <-entry.done:
			response := entry.response
			d.mu.Unlock()
			if response != nil {
				return false, response, nil
			}
			continue // the earlier attempt failed and removed itself; try again
		default:
		}
		wait := entry.done
		d.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return false, nil, ctx.Err()
		}
	}
}

// finish records the owner's outcome. Only a successful reply is kept; a failure
// frees the key so the client's retry runs for real.
func (d *roomPostDedupe) finish(key string, response *roomPostMessageResponse) {
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, ok := d.entries[key]
	if !ok {
		return
	}
	if response == nil {
		delete(d.entries, key)
	} else {
		entry.response = response
		entry.storedAt = d.now()
	}
	close(entry.done)
}

func (d *roomPostDedupe) evictLocked() {
	now := d.now()
	for key, entry := range d.entries {
		select {
		case <-entry.done:
			if now.Sub(entry.storedAt) > roomPostDedupeTTL {
				delete(d.entries, key)
			}
		default:
		}
	}
	for len(d.entries) >= roomPostDedupeMaxEntries {
		var oldestKey string
		var oldest time.Time
		for key, entry := range d.entries {
			select {
			case <-entry.done:
				if oldestKey == "" || entry.storedAt.Before(oldest) {
					oldestKey, oldest = key, entry.storedAt
				}
			default:
			}
		}
		if oldestKey == "" {
			return // everything left is in flight
		}
		delete(d.entries, oldestKey)
	}
}
