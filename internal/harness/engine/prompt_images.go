package engine

import (
	"context"

	"amadeus/internal/harness"
	"amadeus/internal/harness/modelcaps"
)

// PromptImages is what a session of a Request would do with images attached
// to its prompt (harness.RunRequest.PromptMedia, H3.6b), decided without
// building it.
type PromptImages struct {
	// Model is the model the session would run, as Build picks it.
	Model string
	// Support is Build's decision about that model's image input
	// (modelCaps: the request, the provider's live list, the embedded table),
	// narrowed to No when the adapter cannot send a user message's images or
	// there is no media store, as harness.Loop.PromptImageSupport narrows it.
	Support harness.ImageInputSupport
	// SourceFailed: the provider's live list was asked and could not answer;
	// Support is then what the lower layers know.
	SourceFailed bool
}

// PromptImagesOf answers PromptImages for req: the agent, account, model and
// adapter Build resolves, the same layers in the same order. ctx bounds the
// live source; a list the provider already answered is read from its cache
// (modelcatalog's), so a repeated question does not reach the provider. An
// error is one Build would fail with too (no such agent, no active account,
// no adapter for the brand).
func (d *Deps) PromptImagesOf(ctx context.Context, req Request) (PromptImages, error) {
	agent, account, _, err := d.Resolve(req)
	if err != nil {
		return PromptImages{}, err
	}
	prov, err := d.buildProvider(account, "", "")
	if err != nil {
		return PromptImages{}, err
	}
	info := harness.Describe(prov)
	out := PromptImages{Model: firstNonEmpty(req.Model, account.NativeModel(agent.Brand, agent.Model))}
	support := d.modelCapsCtx(ctx, req, account, info.Name, out.Model, modelcaps.FieldImageInput, func() { out.SourceFailed = true }).ImageInput
	out.Support = support
	if support == harness.ImageInputYes && (!info.Capabilities.UserImages || !info.Capabilities.ToolResultImages || d.Media == nil) {
		out.Support = harness.ImageInputNo
	}
	return out, nil
}
