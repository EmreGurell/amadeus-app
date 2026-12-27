package modelcaps

import (
	"context"
	"errors"
	"math/bits"
	"reflect"
	"slices"
	"testing"
)

// full knows every field; fields must stay in step with Caps.
func full() Caps {
	return Caps{
		ContextWindow: 100, MaxOutput: 10, ImageInput: Yes, ImageCost: patch32(150), Tools: No,
		Reasoning: Reasoning{Efforts: []string{"low"}, Default: "low"}, PromptCache: PromptCacheExplicit,
	}
}

// Every Caps field has its own bit and is handled by Known, Or and only: a
// field added without them would silently never merge.
func TestEveryCapsFieldIsMerged(t *testing.T) {
	var all Field
	src := reflect.ValueOf(full())
	for i := range src.NumField() {
		name := src.Type().Field(i).Name
		if src.Field(i).IsZero() {
			t.Fatalf("full() leaves %s zero", name)
		}
		var one Caps
		reflect.ValueOf(&one).Elem().Field(i).Set(src.Field(i))
		bit := one.Known()
		if bits.OnesCount(uint(bit)) != 1 || all&bit != 0 {
			t.Fatalf("%s: Known = %b (seen %b), want one new bit", name, bit, all)
		}
		all |= bit
		if got := (Caps{}).Or(one); !reflect.DeepEqual(got, one) {
			t.Errorf("%s: unknown.Or = %+v", name, got)
		}
		if got := full().Or(Caps{}); !reflect.DeepEqual(got, full()) {
			t.Errorf("Or(unknown) changed %+v", got)
		}
		if got := full().only(bit); !reflect.DeepEqual(got, one) {
			t.Errorf("%s: only = %+v", name, got)
		}
		if got := full().only(^bit).Known() & bit; got != 0 {
			t.Errorf("%s survives only(everything else)", name)
		}
	}
	if (Caps{}).Known() != 0 || full().Known() != all {
		t.Fatalf("Known: zero %b, full %b, all %b", (Caps{}).Known(), full().Known(), all)
	}
}

func TestOrKeepsTheUpperLayer(t *testing.T) {
	upper := Caps{
		ContextWindow: 1, MaxOutput: 1, ImageInput: No, ImageCost: tiles(1, 2), Tools: Yes,
		Reasoning: Reasoning{Efforts: []string{}}, PromptCache: PromptCacheNone,
	}
	if got := upper.Or(full()); !reflect.DeepEqual(got, upper) {
		t.Fatalf("a known field (a no, an empty effort list) was overruled: %+v", got)
	}
	// Reasoning moves whole: no default from one layer with the efforts of
	// another.
	if got := (Caps{Reasoning: Reasoning{Default: "max"}}).Or(full()).Reasoning; got.Efforts != nil || got.Default != "max" {
		t.Fatalf("reasoning mixed: %+v", got)
	}
	// A negative number is no answer.
	if got := (Caps{ContextWindow: -5}).Or(Caps{ContextWindow: -7}); got.ContextWindow != 0 {
		t.Fatalf("negative window = %d", got.ContextWindow)
	}
}

func TestLookupUnknownModelKnowsNothing(t *testing.T) {
	for _, q := range []Query{{}, {Model: "qwen3:8b"}, {Adapter: OpenAIResponses, Model: "deepseek-v9"}, {Adapter: "unknown", Model: "x"}} {
		if got := Lookup(q); got.Known() != 0 {
			t.Errorf("%+v = %+v, want nothing known", q, got)
		}
	}
}

// Which adapter asks matters where a row is a fact about that adapter's
// backend, and only there.
func TestLookupAdapterScope(t *testing.T) {
	for _, tc := range []struct {
		q      Query
		window int
		sees   Support
		cost   ImageCostKind
	}{
		{Query{AnthropicMessages, "claude-opus-5"}, 1_000_000, Yes, ImageCostPatch28},
		{Query{OpenAIResponses, "claude-opus-5"}, 0, Yes, ImageCostPatch28},
		{Query{OllamaChat, "claude-opus-5"}, 0, Unknown, ImageCostPatch28},
		{Query{"", "claude-opus-5"}, 0, Yes, ImageCostPatch28},
		{Query{OpenAIResponses, "gpt-5.5"}, 272_000, Yes, ImageCostPatch32},
		{Query{AnthropicMessages, "gpt-5.5"}, 0, Yes, ImageCostPatch32},
		// Case is folded for every field (H3.1d, N61 #5); a routing prefix
		// is removed for the cost alone, as the separate tables did (#4).
		{Query{AnthropicMessages, "Claude-Opus-5"}, 1_000_000, Yes, ImageCostPatch28},
		{Query{OpenAIResponses, " GPT-5.5"}, 272_000, Yes, ImageCostPatch32},
		{Query{OpenAIResponses, "openai/gpt-5"}, 0, Unknown, ImageCostTiles},
	} {
		got := Lookup(tc.q)
		if got.ContextWindow != tc.window || got.ImageInput != tc.sees || got.ImageCost.Kind != tc.cost {
			t.Errorf("%+v = %+v", tc.q, got)
		}
	}
}

// A prefix row names a family: the name ends at the prefix or goes on after a
// separator ("-", ".", an Ollama tag's ":", a Vertex snapshot's "@"), so
// gpt-50 is not gpt-5 (H3.1d, N61 #6). Window, image input and the Claude
// window rows read it the same way, case folded (#5).
func TestPrefixIsAWholeNamePart(t *testing.T) {
	for _, tc := range []struct {
		q      Query
		window int
		sees   Support
	}{
		{Query{OpenAIResponses, "gpt-5"}, 272_000, Yes},
		{Query{OpenAIResponses, "gpt-5-mini"}, 272_000, Yes},
		{Query{OpenAIResponses, "gpt-5.3"}, 272_000, Yes},
		{Query{OpenAIResponses, "gpt-5:latest"}, 272_000, Yes},
		{Query{OpenAIResponses, "gpt-50"}, 0, Unknown},
		{Query{OpenAIResponses, "gpt-5o"}, 0, Unknown},
		{Query{OpenAIResponses, "GPT-50"}, 0, Unknown},
		{Query{OpenAIChat, "openai/gpt-50"}, 0, Unknown},
		{Query{OpenAIChat, "openai/gpt-5.5"}, 272_000, Yes},
		{Query{"", "gpt-4.10"}, 0, Unknown},
		{Query{"", "gpt-4o2"}, 0, Unknown},
		{Query{"", "o4-minimal"}, 0, Unknown},
		{Query{"", "o4-mini-2025-04-16"}, 0, Yes},
		{Query{AnthropicMessages, "claude-opus-5"}, 1_000_000, Yes},
		{Query{AnthropicMessages, "CLAUDE-OPUS-5-5"}, 1_000_000, Yes},
		{Query{AnthropicMessages, "claude-opus-4-6"}, 1_000_000, Yes},
		{Query{AnthropicMessages, "claude-opus-4-6@20260115"}, 1_000_000, Yes},
		// Not the line its start names: the family's floor, or Claude's.
		{Query{AnthropicMessages, "claude-opus-4-60"}, 200_000, Yes},
		{Query{AnthropicMessages, "claude-opus-50"}, 200_000, Yes},
		{Query{AnthropicMessages, "claude-30"}, 200_000, Yes},
		{Query{AnthropicMessages, "claude-opus-4.6"}, 200_000, Yes},
	} {
		got := Lookup(tc.q)
		if got.ContextWindow != tc.window || got.ImageInput != tc.sees {
			t.Errorf("%+v = window %d, image %v; want %d, %v", tc.q, got.ContextWindow, got.ImageInput, tc.window, tc.sees)
		}
	}
}

func TestLookupReasoning(t *testing.T) {
	want := []string{"low", "medium", "high", "xhigh", "max"}
	for _, model := range []string{"claude-opus-5-5", "mystery-1", ""} {
		got := Lookup(Query{AnthropicMessages, model}).Reasoning
		if !slices.Equal(got.Efforts, want) || got.Default != "" {
			t.Errorf("%q = %+v", model, got)
		}
		// The table is not handed out.
		got.Efforts[0] = "x"
	}
	for _, adapter := range []string{"", OpenAIResponses, OllamaChat} {
		if got := Lookup(Query{adapter, "claude-opus-5-5"}).Reasoning; got.Efforts != nil || got.Default != "" {
			t.Errorf("%q adapter = %+v, want unknown", adapter, got)
		}
	}
}

// sample is an id a pattern names.
func (p pattern) sample() string {
	switch {
	case p.re != nil:
		return "gpt-6-astra"
	case p.prefix+p.family+p.dated+p.contains != "":
		return p.prefix + p.family + p.dated + p.contains
	}
	return "any"
}

// For one field the first matching row wins, so a row whose own id an earlier
// row already answers could never be reached.
func TestNoRowIsShadowed(t *testing.T) {
	for i, r := range table {
		known := r.caps.Known()
		if bits.OnesCount(uint(known)) == 0 {
			t.Errorf("row %d states nothing", i)
		}
		q := Query{Model: r.pattern.sample()}
		if len(r.only) > 0 {
			q.Adapter = r.only[0]
		}
		if !r.matches(q) {
			t.Errorf("row %d does not match its own sample %q", i, q.Model)
		}
		for j := range i {
			if table[j].caps.Known()&known != 0 && table[j].matches(q) {
				t.Errorf("row %d (%q) is shadowed by row %d (%+v)", i, q.Model, j, table[j].pattern)
			}
		}
	}
}

type fakeSource struct {
	provides Field
	caps     Caps
	err      error
	asked    []string
}

func (s *fakeSource) Provides() Field { return s.provides }

func (s *fakeSource) Capabilities(_ context.Context, model string) (Caps, error) {
	s.asked = append(s.asked, model)
	return s.caps, s.err
}

func TestResolveLayerOrder(t *testing.T) {
	q := Query{AnthropicMessages, "claude-opus-5"} // table: sees, 1M
	unknown := Query{OpenAIResponses, "gpt-6-luna"}
	for _, tc := range []struct {
		name     string
		q        Query
		override Support
		live     Support
		want     Support
		asked    int
	}{
		{"table alone", q, Unknown, Unknown, Yes, 1},
		{"live no beats the table's yes", q, Unknown, No, No, 1},
		{"override no beats live yes", q, No, Yes, No, 0},
		{"override yes beats live no", q, Yes, No, Yes, 0},
		{"live yes beats unknown", unknown, Unknown, Yes, Yes, 1},
		{"live no is not unknown", unknown, Unknown, No, No, 1},
		{"nobody knows", unknown, Unknown, Unknown, Unknown, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{provides: FieldImageInput, caps: Caps{ImageInput: tc.live}}
			got := Resolver{Override: Caps{ImageInput: tc.override}, Source: src}.Resolve(context.Background(), tc.q, FieldImageInput)
			if got.ImageInput != tc.want || len(src.asked) != tc.asked {
				t.Fatalf("= %v after %d questions, want %v after %d", got.ImageInput, len(src.asked), tc.want, tc.asked)
			}
			if got.Known()&^FieldImageInput != 0 {
				t.Fatalf("unwanted fields answered: %+v", got)
			}
		})
	}
}

// The layers fill each other field by field: one answer may come from three
// of them.
func TestResolveFillsFieldByField(t *testing.T) {
	src := &fakeSource{provides: FieldContextWindow | FieldImageInput, caps: Caps{ContextWindow: 5_000, ImageInput: No, Tools: Yes}}
	r := Resolver{Override: Caps{ImageInput: Yes}, Source: src}
	got := r.Resolve(context.Background(), Query{AnthropicMessages, "claude-opus-5"},
		FieldImageInput|FieldContextWindow|FieldImageCost|FieldMaxOutput)
	want := Caps{ImageInput: Yes, ContextWindow: 5_000, ImageCost: ImageCost{Kind: ImageCostPatch28}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("= %+v, want %+v", got, want)
	}
	if !slices.Equal(src.asked, []string{"claude-opus-5"}) {
		t.Fatalf("asked %v", src.asked)
	}
	// A field the source does not speak to is no reason to ask it.
	src.asked = nil
	if r.Resolve(context.Background(), Query{Model: "x"}, FieldReasoning|FieldImageInput); len(src.asked) != 0 {
		t.Fatalf("asked %v", src.asked)
	}
}

func TestResolveSourceError(t *testing.T) {
	boom := errors.New("sunucu yok")
	src := &fakeSource{provides: FieldImageInput, caps: Caps{ImageInput: No}, err: boom}
	var told []error
	r := Resolver{Source: src, OnSourceError: func(err error) { told = append(told, err) }}
	// The failed answer is ignored and the layers below decide: the table's
	// yes, or nothing for a model (or an adapter) it has no row for.
	for q, want := range map[Query]Support{
		{AnthropicMessages, "claude-opus-5"}: Yes,
		{OpenAIResponses, "gpt-6-luna"}:      Unknown,
		{OllamaChat, "claude-opus-5"}:        Unknown,
	} {
		told = nil
		if got := r.Resolve(context.Background(), q, FieldImageInput).ImageInput; got != want {
			t.Errorf("%+v = %v, want %v", q, got, want)
		}
		if len(told) != 1 || told[0] != boom {
			t.Errorf("%+v: told %v", q, told)
		}
	}
	// Nobody to tell is fine.
	Resolver{Source: src}.Resolve(context.Background(), Query{Model: "x"}, FieldImageInput)
}
