package tools

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
)

// Repeat-loop guard (H2.6). A model sometimes asks for the same call with the
// same arguments again and again and gets the same answer each time: the same
// file re-read, the same failing command re-run. Until H2.6 the only brake was
// the turn cap (100). The guard nudges, it never blocks: from the third
// identical call with an identical result inside the window, the result gets
// one fixed warning line appended. Same call with a different result is not a
// loop - polling a job with Monitor or re-running a test while fixing code is
// exactly that - so the result is part of the key.
const (
	// repeatWindow is how many of the most recent dispatches (the current one
	// included) are looked at. Ten is enough to catch an A,B,A,B,A,B cycle
	// and short enough that a file re-read much later, after real work in
	// between, does not count.
	repeatWindow = 10
	// repeatWarnAt is the occurrence (of the same call with the same result
	// inside the window) from which the warning is appended.
	repeatWarnAt = 3
)

// repeatWarning is the line appended to a repeated result. Fixed wording so
// a test, a log reader and the model all see the same text; %d is which
// occurrence this is (3, 4, ...).
const repeatWarning = "[uyarı: bu çağrıyı aynı argümanlarla %d. kez yaptın ve sonuç aynı; tekrar etmek yerine farklı bir yol dene]"

// repeatEntry is one dispatch, as digests: neither the arguments nor the
// output are kept, so the guard's memory is a fixed 9 x 64 bytes whatever the
// tools return.
type repeatEntry struct {
	call   [sha256.Size]byte
	result [sha256.Size]byte
}

// repeatGuard remembers the last repeatWindow-1 dispatches of one registry.
// The zero value is ready to use and safe for concurrent use.
type repeatGuard struct {
	mu     sync.Mutex
	recent [repeatWindow - 1]repeatEntry
	n      int // how many slots of recent are filled
	next   int // ring position the next entry is written to
}

// observe records call and its result and returns how many times this call
// with this result now appears in the window, this one included (1 = first).
func (g *repeatGuard) observe(call Call, res Result) int {
	e := repeatEntry{call: callDigest(call), result: resultDigest(res)}

	g.mu.Lock()
	defer g.mu.Unlock()
	count := 1
	for i := 0; i < g.n; i++ {
		if g.recent[i] == e {
			count++
		}
	}
	g.recent[g.next] = e
	g.next = (g.next + 1) % len(g.recent)
	if g.n < len(g.recent) {
		g.n++
	}
	return count
}

// callDigest identifies a call by its canonical tool name and its arguments
// as canonical JSON: key order and whitespace do not make two calls
// different. Arguments that are not valid JSON are taken byte for byte
// (trimmed); the tool will reject them, and repeating that is a loop too.
func callDigest(call Call) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(CanonicalToolName(call.Name)))
	h.Write([]byte{0})
	h.Write(canonicalJSON(call.Input))
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

func canonicalJSON(raw json.RawMessage) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		// Dispatch treats no arguments as {} too.
		return []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber() // 1 and 1.0 stay as written; no float rounding
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return trimmed
	}
	// encoding/json writes map keys sorted and without insignificant space.
	out, err := json.Marshal(v)
	if err != nil {
		return trimmed
	}
	return out
}

// resultDigest covers everything the caller sees of a result.
func resultDigest(res Result) [sha256.Size]byte {
	h := sha256.New()
	fmt.Fprintf(h, "%t\x00%s\x00%d\x00", res.IsError, res.Code, len(res.Output))
	h.Write([]byte(res.Output))
	for _, c := range res.Content {
		fmt.Fprintf(h, "\x00%d\x00", len(c))
		h.Write(c)
	}
	h.Write([]byte{0})
	h.Write(res.StructuredContent)
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

// withRepeatWarning appends the warning as the output's last line. Appended
// after the tool's own output budget (each tool truncates before it returns),
// so no head + tail cut can drop it.
func withRepeatWarning(output string, occurrence int) string {
	line := fmt.Sprintf(repeatWarning, occurrence)
	if output == "" {
		return line
	}
	return output + "\n\n" + line
}
