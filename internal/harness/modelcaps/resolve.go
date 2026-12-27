package modelcaps

import "context"

// Source is live knowledge about a model, stated by the provider that serves
// it (a server asked directly, the provider's own model list). Which source
// serves an adapter is the adapter's registry entry
// (provider/registry.CapabilitySource); nothing that asks one looks at its
// name.
type Source interface {
	// Provides is the fields the source can answer. It is asked only when
	// one of them is wanted and still unknown.
	Provides() Field
	// Capabilities answers for one model; fields it does not know stay zero.
	// The answer may take a request, which the source bounds itself. After
	// an error its answer is ignored.
	Capabilities(ctx context.Context, model string) (Caps, error)
}

// SettlingSource is a Source whose answer can settle fields it leaves
// unknown: for those the embedded table is not asked, and they stay unknown.
// A server that is not the one the table describes answers so (an Ollama
// server behind an OpenAI compatible endpoint: a local model named "gpt-4o"
// is not GPT-4o).
type SettlingSource interface {
	Source
	// CapabilitiesSettled is Capabilities and the fields its answer
	// settles; they stay settled after an error too.
	CapabilitiesSettled(ctx context.Context, model string) (Caps, Field, error)
}

// Resolver is the one order model facts are decided in. Field by field, the
// first of these that knows wins:
//
//  1. Override: what the request or the caller says;
//  2. Source: the provider's live statement;
//  3. the embedded table (Lookup), unless the source settled the field
//     (SettlingSource);
//  4. unknown.
//
// "No" is an answer, "unknown" is not: a layer that says no is not overruled
// by a lower one that says yes.
type Resolver struct {
	Override Caps
	// Source may be nil.
	Source Source
	// OnSourceError, when set, is told why Source could not answer; the
	// layers below decide then.
	OnSourceError func(error)
}

// Resolve answers the wanted fields of q and no other: for a field that was
// not wanted the source was not asked, so a lower layer's answer for it might
// not be the one that wins.
func (r Resolver) Resolve(ctx context.Context, q Query, want Field) Caps {
	caps := r.Override
	var settled Field
	if missing := want &^ caps.Known(); r.Source != nil && r.Source.Provides()&missing != 0 {
		var live Caps
		var err error
		if s, ok := r.Source.(SettlingSource); ok {
			live, settled, err = s.CapabilitiesSettled(ctx, q.Model)
		} else {
			live, err = r.Source.Capabilities(ctx, q.Model)
		}
		if err == nil {
			caps = caps.Or(live)
		} else if r.OnSourceError != nil {
			r.OnSourceError(err)
		}
	}
	return caps.Or(Lookup(q).only(^settled)).only(want)
}
