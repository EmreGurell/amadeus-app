package openaicompat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness"
	"amadeus/internal/redact"
)

// shortKey is 3 bytes: no shape redact.Text has a pattern for, and short
// enough that a server quoting it looks like ordinary prose. It is hidden only
// because the adapter knows it is this account's key.
const shortKey = "abc"

// sseDeltas is a stream whose field arrives in these fragments.
func sseDeltas(field string, parts ...string) string {
	var b strings.Builder
	for _, part := range parts {
		value, err := json.Marshal(part)
		if err != nil {
			panic(err)
		}
		fmt.Fprintf(&b, "data: {\"choices\":[{\"index\":0,\"delta\":{%q:%s}}]}\n\n", field, value)
	}
	b.WriteString(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n")
	return b.String()
}

// deltasOf records every delta of one event type on its own, so a test can
// see where the stream was cut as well as what it said.
func deltasOf(kind string, out *[]string) func(harness.ProviderEvent) {
	return func(ev harness.ProviderEvent) {
		if ev.Type == kind {
			*out = append(*out, ev.Delta)
		}
	}
}

// The key is masked in the answer and in the reasoning however the server
// splits it over chunks, and the text around it comes through untouched.
func TestKeyIsMaskedAcrossStreamFragments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		parts []string
		want  string
	}{
		{"one fragment", []string{"önce abc sonra"}, "önce " + redact.Mark + " sonra"},
		{"two fragments", []string{"önce a", "bc sonra"}, "önce " + redact.Mark + " sonra"},
		{"three fragments", []string{"önce a", "b", "c sonra"}, "önce " + redact.Mark + " sonra"},
		{"one fragment per byte", []string{"a", "b", "c"}, redact.Mark},
		{"at the very end", []string{"önce ", "ab", "c"}, "önce " + redact.Mark},
		{"twice over", []string{"a", "bcabc", "abx"}, redact.Mark + redact.Mark + "abx"},
		// A held-back tail that turns out not to begin the key is released.
		{"a prefix that goes nowhere", []string{"önce a", "x sonra"}, "önce ax sonra"},
		{"a prefix left at the end", []string{"önce ab"}, "önce ab"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, field := range []string{"content", "reasoning_content"} {
				srv := serve(t, sseDeltas(field, tc.parts...))
				// deepseek keeps reasoning, so both fields land in the result.
				p := New(named(t, "deepseek"), shortKey, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
				kind, got := harness.EventText, func(r harness.ProviderResult) string { return r.Content }
				if field == "reasoning_content" {
					kind, got = harness.EventThinking, func(r harness.ProviderResult) string { return r.Reasoning }
				}
				var seen []string
				res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, deltasOf(kind, &seen))
				if err != nil {
					t.Fatal(err)
				}
				if got(res) != tc.want {
					t.Errorf("%s = %q, want %q", field, got(res), tc.want)
				}
				// The events say the same thing as the result, and no
				// single one carries the key.
				if joined := strings.Join(seen, ""); joined != tc.want {
					t.Errorf("%s events = %q, want %q", field, joined, tc.want)
				}
				for _, d := range seen {
					if strings.Contains(d, shortKey) {
						t.Errorf("%s event %q carries the key", field, d)
					}
				}
			}
		})
	}
}

// A tool call's name and arguments are masked too, however they were split:
// both go into the saved conversation and the request log.
func TestKeyIsMaskedInToolCalls(t *testing.T) {
	chunk := func(call string) string {
		return `data: {"choices":[{"index":0,"delta":{"tool_calls":[` + call + `]}}]}` + "\n\n"
	}
	stream := chunk(`{"index":0,"id":"c1","function":{"name":"Read_abc","arguments":"{\"p\":\"x a"}}`) +
		chunk(`{"index":0,"function":{"arguments":"b"}}`) +
		chunk(`{"index":0,"function":{"arguments":"c y\"}"}}`) +
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"

	srv := serve(t, stream)
	p := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	var ev events
	res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, collect(&ev))
	if err != nil {
		t.Fatal(err)
	}
	wantName := "Read_" + redact.Mark
	wantInput := `{"p":"x ` + redact.Mark + ` y"}`
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != wantName || string(res.ToolCalls[0].Input) != wantInput {
		t.Fatalf("calls = %+v, want %s %s", res.ToolCalls, wantName, wantInput)
	}
	if want := []string{wantName + " " + wantInput}; !reflect.DeepEqual(ev.tools, want) {
		t.Errorf("events = %v, want %v", ev.tools, want)
	}
}

// A short key a server quotes back is hidden as well as a long one: the old
// eight-byte floor left it in the clear.
func TestShortKeyIsMaskedInAnErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		fmt.Fprintf(w, `{"error":{"message":"refused key %s"}}`, shortKey)
	}))
	defer srv.Close()
	p := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	_, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err == nil || strings.Contains(err.Error(), shortKey) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), redact.Mark) {
		t.Errorf("nothing was marked as hidden: %v", err)
	}
}

// A keyless account (a local server) has no secret to hide, so the answer
// arrives exactly as it was sent: the same fragments, in the same order.
func TestKeylessAccountIsNotFiltered(t *testing.T) {
	parts := []string{"önce a", "b", "c sonra"}
	srv := serve(t, sseDeltas("content", parts...))
	p := New(named(t, "lmstudio"), "", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	var seen []string
	res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, deltasOf(harness.EventText, &seen))
	if err != nil {
		t.Fatal(err)
	}
	if res.Content != "önce abc sonra" {
		t.Errorf("content = %q", res.Content)
	}
	if !reflect.DeepEqual(seen, parts) {
		t.Errorf("events = %q, want %q", seen, parts)
	}
}

// A stream the key never appears in keeps its events byte for byte: with no
// fragment that could begin the key there is nothing to hold back.
func TestAStreamWithoutTheKeyIsUnchanged(t *testing.T) {
	// No fragment ends on a prefix of either key.
	parts := []string{"Merhaba, ", "iyi ", "dünya."}
	for _, key := range []string{"", shortKey, testKey} {
		srv := serve(t, sseDeltas("content", parts...))
		p := New(named(t, "openai-compat"), key, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
		var seen []string
		res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, deltasOf(harness.EventText, &seen))
		if err != nil {
			t.Fatal(err)
		}
		if res.Content != "Merhaba, iyi dünya." || !reflect.DeepEqual(seen, parts) {
			t.Errorf("key %q: content %q, events %q", key, res.Content, seen)
		}
	}
}

// A fragment ending on what could be the start of the key is only delayed:
// the text is unchanged and its order holds, the cut just moves.
func TestAPossiblePrefixIsOnlyDelayed(t *testing.T) {
	srv := serve(t, sseDeltas("content", "Merhaba", " dünya."))
	p := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	var seen []string
	res, err := p.Complete(context.Background(), harness.ProviderRequest{Model: "m"}, deltasOf(harness.EventText, &seen))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Merhab", "a dünya."}
	if res.Content != "Merhaba dünya." || !reflect.DeepEqual(seen, want) {
		t.Errorf("content %q, events %q, want %q", res.Content, seen, want)
	}
}

// Whatever the cuts, the fragments say what masking the whole text says. Keys
// that overlap themselves, and keys that occur in the mark, included.
func TestMaskDoesNotDependOnTheCuts(t *testing.T) {
	for _, key := range []string{"abc", "aab", "aba", "aa", "a", "]a", "giz", redact.Mark} {
		for _, text := range []string{"aaabcab", "abababaab", "aaaaa", "]a]a]", "x" + redact.Mark + "a", "gizgigiz", "düzümsü"} {
			p := &Provider{key: key}
			want := p.mask(text)
			for i := 0; i <= len(text); i++ {
				for j := i; j <= len(text); j++ {
					m := p.keyMask()
					if got := m.write(text[:i]) + m.write(text[i:j]) + m.write(text[j:]) + m.release(); got != want {
						t.Errorf("key %q, %q|%q|%q = %q, want %q", key, text[:i], text[i:j], text[j:], got, want)
					}
				}
			}
		}
	}
}

// streamed records every text event as kind:delta.
func streamed(out *[]string) func(harness.ProviderEvent) {
	return func(ev harness.ProviderEvent) {
		if ev.Type == harness.EventText || ev.Type == harness.EventThinking {
			*out = append(*out, ev.Type+":"+ev.Delta)
		}
	}
}

func delta(field, value string) string {
	return fmt.Sprintf("data: {\"choices\":[{\"delta\":{%q:%q}}]}\n\n", field, value)
}

// Text of the other kind does not overtake a held tail: the events keep the
// server's order. And when the first kind goes on and completes the key after
// all, neither its events together nor the result spell it.
func TestHeldTailKeepsItsPlace(t *testing.T) {
	text, thinking := harness.EventText+":", harness.EventThinking+":"
	end := `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, stream       string
		events             []string
		content, reasoning string
	}{
		{"reasoning before text", delta("reasoning_content", "düşünce a") + delta("content", "cevap") + end,
			[]string{thinking + "düşünce ", thinking + "a", text + "cevap"}, "cevap", "düşünce a"},
		{"text before reasoning", delta("content", "cevap ab") + delta("reasoning_content", "düşünce") + end,
			[]string{text + "cevap ", text + "ab", thinking + "düşünce"}, "cevap ab", "düşünce"},
		{"the key goes on afterwards", delta("reasoning_content", "ab") + delta("content", "x") + delta("reasoning_content", "c!") + end,
			[]string{thinking + "ab", text + "x", thinking + redact.Mark + "!"}, "x", redact.Mark + "!"},
		{"another text goes on afterwards", delta("reasoning_content", "ab") + delta("content", "x") + delta("reasoning_content", "d") + end,
			[]string{thinking + "ab", text + "x", thinking + "d"}, "x", "abd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := serve(t, tc.stream)
			var seen []string
			res, err := New(named(t, "deepseek"), shortKey, WithBaseURL(srv.URL)).
				Complete(context.Background(), harness.ProviderRequest{Model: "m"}, streamed(&seen))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(seen, tc.events) {
				t.Errorf("events %q, want %q", seen, tc.events)
			}
			if res.Content != tc.content || res.Reasoning != tc.reasoning {
				t.Errorf("content %q, reasoning %q", res.Content, res.Reasoning)
			}
		})
	}
}

// An answer that breaks off still announces what it had sent.
func TestHeldTailIsReleasedWhenTheStreamBreaks(t *testing.T) {
	for name, end := range map[string]string{"error": `data: {"error":{"code":503,"message":"m"}}` + "\n\n", "cut": ""} {
		srv := serve(t, delta("content", "yarım a")+end)
		var seen []string
		_, err := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL)).
			Complete(context.Background(), harness.ProviderRequest{Model: "m"}, streamed(&seen))
		if err == nil || strings.Join(seen, "") != harness.EventText+":yarım "+harness.EventText+":a" {
			t.Errorf("%s: events %q, err %v", name, seen, err)
		}
	}
}

// JSON can spell the key with escapes, and a number can be it; a call's id can
// quote it too. Arguments without it keep their bytes, escapes included.
func TestKeyIsMaskedInArgumentValues(t *testing.T) {
	for _, tc := range []struct{ key, args, want string }{
		{"abc", `{"p": "x \u0061bc <y>", "n": 12345678901234567890}`, `{"n":12345678901234567890,"p":"x ` + redact.Mark + ` <y>"}`},
		{"abc", `{"l":[{"a\u0062c":1}]}`, `{"l":[{"` + redact.Mark + `":1}]}`},
		{"a/c", `{"p":"a\/c"}`, `{"p":"` + redact.Mark + `"}`},
		{"123", `{"p":91234}`, `{"p":"9` + redact.Mark + `4"}`},
		{"abc", `{"p":"abc`, `{"p":"` + redact.Mark},
		{"abc", `{ "p" : "\u0061b <c>" }`, `{ "p" : "\u0061b <c>" }`},
		{"", `{ "p" : "\u0061bc" }`, `{ "p" : "\u0061bc" }`},
	} {
		p := &Provider{key: tc.key}
		if got := p.maskArguments(tc.args); got != tc.want {
			t.Errorf("key %q: %s = %s, want %s", tc.key, tc.args, got, tc.want)
		}
	}

	// Random bytes that spell the key: the replacement id must not.
	fixedRandom(t, 0x84, 0xf0, 0x1d, 0xbb, 0x7f, 0x65, 0x2a, 0xbc)
	srv := serve(t, oneChunk(`{"tool_calls":[{"index":0,"id":"call_abc","function":{"name":"Read","arguments":"{\"p\":\"\\u0061bc\"}"}}]}`, `"tool_calls"`))
	res, err := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL)).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	if err != nil || len(res.ToolCalls) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if c := res.ToolCalls[0]; c.ID != "cxll_84f01dbb7f652xbc" || string(c.Input) != `{"p":"`+redact.Mark+`"}` {
		t.Errorf("call = %s %s", c.ID, c.Input)
	}
}

// fixedRandom makes every call id of this test come from b.
func fixedRandom(t *testing.T, b ...byte) {
	old := randRead
	t.Cleanup(func() { randRead = old })
	randRead = func(p []byte) (int, error) { return copy(p, b), nil }
}

// A generated call id never contains the key, not even one the id's fixed
// prefix spells, and stays as it was when there is nothing to hide.
func TestKeyIsMaskedInGeneratedCallIDs(t *testing.T) {
	random := []byte{0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef}
	const plain = "call_0123456789abcdef"
	fixedRandom(t, random...)
	for key, want := range map[string]string{
		"":      plain,
		"x":     plain,
		"abd":   plain,
		"a":     "cxll_0123456789xbcdef",
		"_":     "callx0123456789abcdef",
		"0":     "call_x123456789abcdef",
		"ll":    "caxx_0123456789abcdef",
		"call_": "xall_0123456789abxdef",
		"abc":   "cxll_0123456789xbcdef",
	} {
		if got := (&Provider{key: key}).newCallID(); got != want {
			t.Errorf("key %q: id = %s, want %s", key, got, want)
		}
	}
	// Every key of one to three bytes that the id would have spelled.
	for n := 1; n <= 3; n++ {
		for i := 0; i+n <= len(plain); i++ {
			key := plain[i : i+n]
			if got := (&Provider{key: key}).newCallID(); strings.Contains(got, key) {
				t.Errorf("key %q: id = %s", key, got)
			}
		}
	}
	// Rewritten ids still differ when their random bytes do.
	p := &Provider{key: "a"}
	first := p.newCallID()
	random[7] = 0xee
	fixedRandom(t, random...)
	if second := p.newCallID(); second == first {
		t.Errorf("both ids = %s", first)
	}
}

// An in-stream error's names end up in the error's class as well as its text.
func TestKeyIsMaskedInAStreamError(t *testing.T) {
	srv := serve(t, `data: {"error":{"message":"m abc","type":"t_abc"}}`+"\n\n")
	_, err := New(named(t, "openai-compat"), shortKey, WithBaseURL(srv.URL)).Complete(context.Background(), harness.ProviderRequest{Model: "m"}, nil)
	var pe *harness.ProviderError
	if !errors.As(err, &pe) || strings.Contains(err.Error()+pe.Class, shortKey) || !strings.Contains(pe.Class, redact.Mark) {
		t.Fatalf("err = %v, class %+v", err, pe)
	}
}

// Masking shortens the text, so a body cut inside the key could bring the cut
// piece within the error's bound.
func TestKeyCutByTheBodyLimitIsDropped(t *testing.T) {
	key := strings.Repeat("uzunanahtar", 40) + "!"
	body := strings.Repeat(key, maxErrorBody/len(key)+1)
	p := New(named(t, "openai-compat"), key)
	if got := p.safeText(body[:maxErrorBody]); strings.Contains(got, "uzunanahtar") || len(got) >= maxErrorText {
		t.Errorf("%d bytes: %s", len(got), got)
	}
}
