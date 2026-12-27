package receipt

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// defaultUsageRooms bounds the rooms RoomUsage keeps sums for.
const defaultUsageRooms = 200

// Usage is what a set of sub-agent turns spent, summed from receipt lines.
//
// CostUSD is nil when no counted turn reported a cost. When only some did, it
// is the sum of those (a lower bound) and CostEstimated is true: the gateway
// has no price table, so a turn without a reported cost cannot be priced.
type Usage struct {
	Turns                int      `json:"turns"`
	InputTokens          int      `json:"input_tokens"`
	OutputTokens         int      `json:"output_tokens"`
	CacheReadInputTokens int      `json:"cache_read_input_tokens"`
	CostUSD              *float64 `json:"cost_usd"`
	CostEstimated        bool     `json:"cost_estimated"`
}

// RoomUsage is one room's sub-agent usage: per participant session and in
// total. Since is the time of the first line counted, nil when none was.
type RoomUsage struct {
	BySession map[string]Usage
	Total     Usage
	Since     *time.Time
}

// usageAcc is Usage while it is being summed.
type usageAcc struct {
	turns, in, out, cacheRead int
	cost                      float64
	costed                    int  // lines that reported a cost
	missing                   bool // a line that spent something reported none
}

func (a *usageAcc) add(o usageAcc) {
	a.turns += o.turns
	a.in += o.in
	a.out += o.out
	a.cacheRead += o.cacheRead
	a.cost += o.cost
	a.costed += o.costed
	a.missing = a.missing || o.missing
}

func (a usageAcc) usage() Usage {
	u := Usage{Turns: a.turns, InputTokens: a.in, OutputTokens: a.out, CacheReadInputTokens: a.cacheRead}
	if a.costed > 0 {
		c := a.cost
		u.CostUSD = &c
		u.CostEstimated = a.missing
	}
	return u
}

// fileUsage is what one receipt file added to one room's sums. offset is the
// end of the last complete line read, so an appended file is read on from it.
type fileUsage struct {
	size      int64
	mtime     time.Time
	offset    int64
	bySession map[string]*usageAcc
	since     *time.Time
}

// roomUsageEntry is one room's sums. Daily files older than usageOpenDays are
// closed: nothing is appended to them any more, so what they held is folded
// into frozen and they are never looked at again. Only the last few days are
// kept per file, which bounds both the memory per room and the stats per call.
type roomUsageEntry struct {
	files         map[string]*fileUsage
	frozen        map[string]*usageAcc
	frozenSince   *time.Time
	frozenThrough string // base name of the newest folded file
	used          uint64
}

// usageOpenDays is how long a daily file may still grow: a line is filed
// under its own timestamp's day, so only a turn's last line near midnight
// (or another time zone) lands in a past day's file.
const usageOpenDays = 2

// usageCache keeps small per-room sums, each validated against the receipt
// files' size and mtime, with the least recently used room dropped past
// maxRooms.
type usageCache struct {
	mu       sync.Mutex
	rooms    map[string]*roomUsageEntry
	tick     uint64
	maxRooms int
	scans    int              // file reads, for tests
	now      func() time.Time // nil: time.Now
}

// RoomUsage sums the sub-agent turns of roomID over every receipt file.
// Only lines that carry the link fields count: a turn written before H6.1e
// has none, and the main chat's own lines (even a wake turn) are not a
// sub-agent's. A tool-call line is not a turn and holds no tokens.
//
// Work per call: one directory listing and one stat per file of the last
// usageOpenDays days (older ones are folded once and skipped). A file is read
// again only from the end of what was read when it grew, from the start when
// it shrank or changed otherwise; a room seen for the first time reads all
// files once, skipping lines without its id before decoding them.
//
// notBefore is when the room was created (zero: unknown). Daily files from
// before that day cannot hold the room's lines, so they are neither read nor
// remembered: the first read and the memory kept per room grow with the
// room's own lifetime, not with the receipt history.
func (w *Writer) RoomUsage(roomID string, notBefore time.Time) (RoomUsage, error) {
	c := &w.usage
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rooms == nil {
		c.rooms = map[string]*roomUsageEntry{}
	}
	if c.maxRooms <= 0 {
		c.maxRooms = defaultUsageRooms
	}
	c.tick++
	entry := c.rooms[roomID]
	if entry == nil {
		entry = &roomUsageEntry{files: map[string]*fileUsage{}}
		c.rooms[roomID] = entry
		for len(c.rooms) > c.maxRooms {
			c.evict(roomID)
		}
	}
	entry.used = c.tick

	names, err := filepath.Glob(filepath.Join(w.dir, "receipts-*.jsonl"))
	if err != nil {
		return RoomUsage{}, err
	}
	sort.Strings(names)
	// One day of slack: a file is named by its lines' own time zone.
	oldest := ""
	if !notBefore.IsZero() {
		oldest = fmt.Sprintf("receipts-%s.jsonl", notBefore.UTC().Add(-24*time.Hour).Format("2006-01-02"))
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	closedBefore := fmt.Sprintf("receipts-%s.jsonl", now().UTC().AddDate(0, 0, -usageOpenDays).Format("2006-01-02"))
	seen := make(map[string]bool, len(names))
	for _, path := range names {
		base := filepath.Base(path)
		if oldest != "" && base < oldest {
			continue
		}
		if entry.frozenThrough != "" && base <= entry.frozenThrough {
			continue
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return RoomUsage{}, fmt.Errorf("receipt: stat %s: %w", path, err)
		}
		seen[path] = true
		fu := entry.files[path]
		switch {
		case fu != nil && fu.size == info.Size() && fu.mtime.Equal(info.ModTime()):
			continue
		case fu == nil || info.Size() < fu.size:
			fu = &fileUsage{}
		case info.Size() == fu.size:
			// Same size, other mtime: rewritten in place.
			fu = &fileUsage{}
		}
		if err := c.scan(path, roomID, fu); err != nil {
			return RoomUsage{}, err
		}
		fu.size, fu.mtime = info.Size(), info.ModTime()
		entry.files[path] = fu
	}
	// Fold closed days, oldest first (names sort by date).
	for _, path := range names {
		base := filepath.Base(path)
		fu := entry.files[path]
		if fu == nil || base >= closedBefore {
			continue
		}
		for id, acc := range fu.bySession {
			if entry.frozen == nil {
				entry.frozen = map[string]*usageAcc{}
			}
			if entry.frozen[id] == nil {
				entry.frozen[id] = &usageAcc{}
			}
			entry.frozen[id].add(*acc)
		}
		if fu.since != nil && (entry.frozenSince == nil || fu.since.Before(*entry.frozenSince)) {
			entry.frozenSince = fu.since
		}
		entry.frozenThrough = base
		delete(entry.files, path)
	}
	for path := range entry.files {
		if !seen[path] {
			delete(entry.files, path)
		}
	}

	out := RoomUsage{BySession: map[string]Usage{}}
	sessions := map[string]*usageAcc{}
	var total usageAcc
	for id, acc := range entry.frozen {
		sessions[id] = &usageAcc{}
		sessions[id].add(*acc)
		total.add(*acc)
	}
	if entry.frozenSince != nil {
		t := *entry.frozenSince
		out.Since = &t
	}
	for _, fu := range entry.files {
		for id, acc := range fu.bySession {
			if sessions[id] == nil {
				sessions[id] = &usageAcc{}
			}
			sessions[id].add(*acc)
			total.add(*acc)
		}
		if fu.since != nil && (out.Since == nil || fu.since.Before(*out.Since)) {
			t := *fu.since
			out.Since = &t
		}
	}
	for id, acc := range sessions {
		out.BySession[id] = acc.usage()
	}
	out.Total = total.usage()
	return out, nil
}

// evict drops the least recently used room other than keep.
func (c *usageCache) evict(keep string) {
	oldest, oldestID := ^uint64(0), ""
	for id, e := range c.rooms {
		if id != keep && e.used < oldest {
			oldest, oldestID = e.used, id
		}
	}
	if oldestID != "" {
		delete(c.rooms, oldestID)
	}
}

// scan reads path from fu.offset and adds roomID's counted lines to fu.
func (c *usageCache) scan(path, roomID string, fu *fileUsage) error {
	c.scans++
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("receipt: open %s: %w", path, err)
	}
	defer f.Close()
	if _, err := f.Seek(fu.offset, io.SeekStart); err != nil {
		return fmt.Errorf("receipt: seek %s: %w", path, err)
	}
	needle, err := json.Marshal(roomID)
	if err != nil {
		return err
	}
	needle = append([]byte(`"room_id":`), needle...)
	rd := bufio.NewReader(f)
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("receipt: read %s: %w", path, err)
		}
		if len(line) == 0 || line[len(line)-1] != '\n' {
			// A partial last line is still being written: read it next time.
			return nil
		}
		fu.offset += int64(len(line))
		if !bytes.Contains(line, needle) {
			continue
		}
		var r Receipt
		if json.Unmarshal(line, &r) != nil || r.RoomID != roomID {
			continue
		}
		if r.Origin != OriginSubagent && r.Origin != OriginResultReminder {
			continue
		}
		if r.Result == ResultToolCall {
			continue
		}
		acc := fu.bySession[r.SessionID]
		if acc == nil {
			acc = &usageAcc{}
			if fu.bySession == nil {
				// Made on first use: most files hold nothing of this room.
				fu.bySession = map[string]*usageAcc{}
			}
			fu.bySession[r.SessionID] = acc
		}
		// A failed-over attempt is not a turn of its own.
		if r.Result != ResultRateLimited {
			acc.turns++
		}
		acc.in += r.InputTokens
		acc.out += r.OutputTokens
		acc.cacheRead += r.CacheReadInputTokens
		if r.CostUSD != nil {
			acc.cost += *r.CostUSD
			acc.costed++
		} else if r.Result == ResultSuccess || r.Result == ResultCanceled ||
			r.InputTokens+r.OutputTokens+r.CacheReadInputTokens > 0 {
			// Spent something and reported no cost, whatever the outcome:
			// the sum is then a lower bound.
			acc.missing = true
		}
		if ts := r.Timestamp; fu.since == nil || ts.Before(*fu.since) {
			fu.since = &ts
		}
		if err != nil { // io.EOF after a complete line
			return nil
		}
	}
}
