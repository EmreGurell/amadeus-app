package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"amadeus/internal/harness/tools"
)

// withImages gives a fake provider the ToolResultImages capability the three
// real adapters have.
type withImages struct{ Provider }

func (withImages) Describe() ProviderInfo {
	return ProviderInfo{Name: "fake-images", Capabilities: Capabilities{Tools: true, ToolResultImages: true}}
}

// memMedia is an in-memory MediaStore.
type memMedia struct {
	mu      sync.Mutex
	blobs   map[string][]byte
	puts    int
	failPut bool
}

func newMemMedia() *memMedia { return &memMedia{blobs: map[string][]byte{}} }

func (m *memMedia) PutMedia(data []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failPut {
		return "", errors.New("disk dolu")
	}
	m.puts++
	sum := sha256.Sum256(data)
	d := hex.EncodeToString(sum[:])
	m.blobs[d] = append([]byte(nil), data...)
	return d, nil
}

func (m *memMedia) ReadMedia(d string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.blobs[d]
	if !ok {
		return nil, errors.New("yok")
	}
	return b, nil
}

func pngFile(t *testing.T, dir, name string, side int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = byte(i * 7)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func imageRegistry(t *testing.T, dir string) *tools.Registry {
	t.Helper()
	wd, err := tools.NewWorkdir(dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	reg.Register(tools.NewReadMediaFile(wd))
	return reg
}

// ref is a reference with n prepared bytes.
func ref(i, n int) MediaRef {
	return MediaRef{MIME: "image/png", SHA256: fmt.Sprintf("%064x", i), Width: 100, Height: 50, Bytes: n, Name: fmt.Sprintf("p%d.png", i)}
}

// imageConversation has one tool result per image, each answering its own
// assistant call.
func imageConversation(n, bytesEach int) []Message {
	msgs := []Message{{Role: RoleUser, Content: "bak"}}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs,
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, tools.ToolReadMediaFile, `{"path":"x"}`)}},
			Message{Role: RoleTool, ToolCallID: id, ToolName: tools.ToolReadMediaFile, Content: "özet", Media: []MediaRef{ref(i, bytesEach)}},
		)
	}
	return msgs
}

func TestImageResultIsStoredAndReferenced(t *testing.T) {
	dir := t.TempDir()
	pic := pngFile(t, dir, "a.png", 20)
	store := newMemMedia()
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("m1", tools.ToolReadMediaFile, `{"path":"a.png"}`)}},
	}}
	res, err := newLoop(t, withImages{p}, imageRegistry(t, dir), WithMediaStore(store), WithImageInput(true)).
		Run(context.Background(), RunRequest{Prompt: "bak", TurnID: "t1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := res.Messages[2]
	sum := sha256.Sum256(pic)
	want := MediaRef{MIME: "image/png", SHA256: hex.EncodeToString(sum[:]), Width: 20, Height: 20, Bytes: len(pic), Name: "a.png"}
	if len(tool.Media) != 1 || tool.Media[0] != want || strings.Contains(tool.Content, "[not:") || tool.TurnID != "t1" {
		t.Fatalf("tool message = %+v", tool)
	}
	// The second request carries the reference and the reader.
	req := p.request(1)
	if req.Media == nil || len(req.Messages[2].Media) != 1 {
		t.Fatalf("request = %+v", req.Messages[2])
	}
	// N39: the stamped turn is found, its end recorded on the last message.
	if !HasTurn(res.Messages, "t1") || TurnEndOf(res.Messages, "t1") == nil {
		t.Fatal("turn marks lost on an image turn")
	}
}

func TestImageNotStoredGivesANote(t *testing.T) {
	dir := t.TempDir()
	pngFile(t, dir, "a.png", 8)
	for _, tc := range []struct {
		name  string
		store MediaStore
	}{
		{"no store", nil},
		{"write fails", &memMedia{blobs: map[string][]byte{}, failPut: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []Option{WithImageInput(true)}
			if tc.store != nil {
				opts = append(opts, WithMediaStore(tc.store))
			}
			p := &scriptedProvider{turns: []ProviderResult{
				{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("m1", tools.ToolReadMediaFile, `{"path":"a.png"}`)}},
			}}
			res, err := newLoop(t, withImages{p}, imageRegistry(t, dir), opts...).Run(context.Background(), RunRequest{Prompt: "bak"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tool := res.Messages[2]; len(tool.Media) != 0 || !strings.HasSuffix(tool.Content, "\n"+tools.ImageNotStoredNote) {
				t.Fatalf("tool message = %+v", tool)
			}
		})
	}
}

// A conversation holding references from a model that saw images, sent to
// one that does not: every image becomes a placeholder line in the request,
// the saved conversation stays as it was.
func TestRequestToAModelWithoutImageInputCarriesPlaceholders(t *testing.T) {
	saved := imageConversation(2, 100)
	before, _ := MarshalMessages(saved)
	p := &scriptedProvider{}
	if _, err := newLoop(t, withImages{p}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(false)).
		Run(context.Background(), RunRequest{Prompt: "devam", Messages: saved}, nil); err != nil {
		t.Fatal(err)
	}
	after, _ := MarshalMessages(saved)
	if !bytes.Equal(before, after) {
		t.Fatal("the saved conversation was modified")
	}
	req := p.request(0)
	for i, m := range req.Messages {
		if len(m.Media) != 0 {
			t.Fatalf("message %d still carries images", i)
		}
	}
	if got := req.Messages[2].Content; got != "özet\n[görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: p0.png 100x50]" {
		t.Fatalf("placeholder = %q", got)
	}
}

func TestMediaDropCountMovesInBatches(t *testing.T) {
	for _, tc := range []struct{ n, want int }{
		{0, 0}, {1, 0}, {20, 0}, {21, 10}, {30, 10}, {31, 20}, {45, 30},
	} {
		if got := mediaDropCount(imageConversation(tc.n, 1000)); got != tc.want {
			t.Errorf("%d images: drop %d, want %d", tc.n, got, tc.want)
		}
	}
	// Bytes: 15 images of 1.5 MB (2 MB base64) are 30 MB, over the bound;
	// dropping 10 leaves 10 MB.
	if got := mediaDropCount(imageConversation(15, 1_500_000)); got != 10 {
		t.Errorf("byte bound: drop %d, want 10", got)
	}
	// Growing a conversation never moves the cut back, only forward in
	// whole batches.
	prev := 0
	for n := 0; n <= 70; n++ {
		got := mediaDropCount(imageConversation(n, 3_000_000))
		if got < prev || got%mediaRequestDropBatch != 0 && got != n {
			t.Fatalf("%d images: drop %d after %d", n, got, prev)
		}
		prev = got
	}
}

func TestRequestBudgetCutIsDeterministic(t *testing.T) {
	saved := imageConversation(25, 1000)
	l := newLoop(t, withImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	a := l.requestMessages(saved)
	b := l.requestMessages(append([]Message(nil), saved...))
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two cuts of one conversation differ")
	}
	kept, cut := 0, 0
	for _, m := range a {
		kept += len(m.Media)
		if strings.Contains(m.Content, "[eski görsel bu istekten çıkarıldı") {
			cut++
		}
	}
	if kept != 15 || cut != 10 {
		t.Fatalf("kept %d, cut %d", kept, cut)
	}
	// The oldest ten go: the first image result is cut, the eleventh kept.
	if len(a[2].Media) != 0 || len(a[22].Media) != 1 {
		t.Fatal("not the oldest images were cut")
	}
	if len(saved[2].Media) != 1 {
		t.Fatal("the saved conversation was modified")
	}
	// Under the budget the conversation goes as it is, not copied.
	small := imageConversation(3, 1000)
	if got := l.requestMessages(small); &got[0] != &small[0] {
		t.Fatal("a conversation within the budget was copied")
	}
}

func TestPruningDropsImageReferences(t *testing.T) {
	msgs := imageConversation(3, 1000)
	msgs = append(msgs, Message{Role: RoleAssistant, Content: "bitti"})
	out, changed := pruneToolResults(msgs, 0, 0, mediaCost{})
	if !changed {
		t.Fatal("short image results were not pruned")
	}
	for i, m := range out {
		if m.Role == RoleTool && (len(m.Media) != 0 || !strings.HasPrefix(m.Content, prunedToolResultPrefix)) {
			t.Fatalf("message %d = %+v", i, m)
		}
	}
	if len(msgs[2].Media) != 1 {
		t.Fatal("pruning modified its input")
	}
	// Results the model has not seen keep their images.
	unseen := imageConversation(1, 1000)
	if out, _ := pruneToolResults(unseen, 0, 0, mediaCost{}); len(out[2].Media) != 1 {
		t.Fatal("an unseen image result was pruned")
	}
}

func TestSummaryRequestSeesImageLinesNotImages(t *testing.T) {
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "özet metni"}}}
	l := newLoop(t, withImages{p}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	var usage RunResult
	if _, _, err := l.summarize(context.Background(), RunRequest{}, "", nil, imageConversation(2, 10), &usage); err != nil {
		t.Fatal(err)
	}
	req := p.request(0)
	for _, m := range req.Messages {
		if len(m.Media) != 0 {
			t.Fatal("summary request carries an image")
		}
	}
	if got := req.Messages[4].Content; got != "özet\n[görsel: p1.png 100x50]" {
		t.Fatalf("image line = %q", got)
	}
	if tr := string(renderTranscript(imageConversation(1, 10))); !strings.Contains(tr, "özet\n[görsel: p0.png 100x50]\n") {
		t.Fatalf("transcript = %s", tr)
	}
}

// The byte bound sits under Bedrock's 20 MB request limit, the narrowest
// documented, with room left for text.
func TestRequestByteBoundIsUnderTheNarrowestRequestLimit(t *testing.T) {
	if mediaRequestMaxBase64Bytes > 20_000_000-8_000_000 {
		t.Fatalf("byte bound %d leaves less than 8 MB of a 20 MB request", mediaRequestMaxBase64Bytes)
	}
}

// Exactly at the byte bound nothing is cut; one base64 quantum over it the
// oldest batch goes, and the same conversation always cuts the same way.
func TestMediaDropCountAtTheByteBound(t *testing.T) {
	// 12 images of 750,000 bytes are 1,000,000 base64 bytes each: 12 MB.
	at := imageConversation(12, mediaRequestMaxBase64Bytes/12/4*3)
	if got := mediaDropCount(at); got != 0 {
		t.Fatalf("at the bound: drop %d, want 0", got)
	}
	// One more byte in the newest image adds 4 base64 bytes.
	over := imageConversation(12, mediaRequestMaxBase64Bytes/12/4*3)
	over[len(over)-1].Media[0].Bytes++
	for range 3 {
		if got := mediaDropCount(over); got != mediaRequestDropBatch {
			t.Fatalf("over the bound: drop %d, want %d", got, mediaRequestDropBatch)
		}
	}
	l := newLoop(t, withImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()), WithImageInput(true))
	if got := l.requestMessages(at); &got[0] != &at[0] {
		t.Fatal("a conversation at the bound was copied")
	}
	a, b := l.requestMessages(over), l.requestMessages(append([]Message(nil), over...))
	if !reflect.DeepEqual(a, b) {
		t.Fatal("two cuts of one conversation differ")
	}
	kept := 0
	for _, m := range a {
		kept += len(m.Media)
	}
	if kept != 2 {
		t.Fatalf("kept %d images, want 2", kept)
	}
}

func TestEstimateCountsImages(t *testing.T) {
	text := Message{Role: RoleTool, Content: "özet"}
	img := text
	img.Media = []MediaRef{{Width: 1568, Height: 1568}, {Width: 0, Height: 0}}
	// An unknown-size image costs what the largest prepared image costs.
	for _, model := range []string{"", "claude-sonnet-5-5", "gpt-4o-mini"} {
		mc := mediaCostFor(model)
		want := 2 * mc.tokens(MediaRef{Width: 1568, Height: 1568})
		if got := estimateMessage(img, mc) - estimateMessage(text, mc); got != want {
			t.Fatalf("%q: image tokens = %d, want %d", model, got, want)
		}
	}
}

// One 1568 px square, the largest image tools prepare, under each model's
// documented cost (OpenAI guides/images-vision and Anthropic vision, read
// 2026-11-22).
func TestMediaCostFollowsTheModel(t *testing.T) {
	sq := MediaRef{Width: 1568, Height: 1568}
	for _, c := range []struct {
		model string
		want  int
		why   string
	}{
		{"claude-opus-5-5", 3136, "anthropic: 56*56 patches of 28 px"},
		{"anthropic/claude-haiku-5-5", 3136, "routing prefix ignored"},
		{"gpt-5", 630, "tiles 70+4*140 (768x768 is 2x2 tiles)"},
		{"gpt-5-codex", 630, "gpt-5 by suffix"},
		{"gpt-5.1", 630, "tiles 70+4*140"},
		{"gpt-5-mini", 2882, "patches 49*49*1.2 rounded up"},
		{"gpt-5-nano", 3602, "patches 49*49*1.5 rounded up"},
		{"gpt-5.4-mini", 2882, "its own row, not gpt-5.4's"},
		{"gpt-5.5", 2882, "patches 49*49*1.2"},
		{"gpt-4o", 765, "tiles 85+4*170"},
		{"gpt-4o-2024-08-06", 765, "snapshot date suffix"},
		{"gpt-4o-mini", 25501, "tiles 2833+4*5667"},
		{"gpt-4o-mini-2024-07-18", 25501, "not gpt-4o"},
		{"gpt-4.1-nano", 5907, "patches 49*49*2.46"},
		{"o3", 675, "tiles 75+4*150"},
		{"llava:13b", 5907, "cautious: ollama"},
		{"gpt-5.3-codex", 5907, "cautious: not in the tables (and not gpt-5)"},
		{"", 5907, "cautious: no model"},
	} {
		if got := mediaCostFor(c.model).tokens(sq); got != c.want {
			t.Errorf("%q = %d, want %d (%s)", c.model, got, c.want, c.why)
		}
	}
	// OpenAI's worked examples for a 1.2 patch model (gpt-6-astra, high):
	// 1024x1024 is 1,024 patches, 1,229 tokens; 4096x512 is 2,048 patches,
	// 2,458 tokens.
	astra := mediaCostFor("gpt-6-astra")
	if got := astra.tokens(MediaRef{Width: 1024, Height: 1024}); got != 1229 {
		t.Errorf("astra 1024x1024 = %d, want 1229", got)
	}
	if got := astra.tokens(MediaRef{Width: 4096, Height: 512}); got != 2458 {
		t.Errorf("astra 4096x512 = %d, want 2458", got)
	}
}

// The cautious profile is never below any documented cost it covers
// (Anthropic's 28 px patches, OpenAI's 32 px patches at the largest
// multiplier, gpt-4o's tiles), whichever binds for the shape.
func TestCautiousMediaCostIsTheLargestCoveredCost(t *testing.T) {
	for _, c := range []struct {
		w, h, want int
		binds      string
	}{
		{1568, 1568, 5907, "openai patch: 49*49*2.46"},
		{1568, 200, 844, "openai patch: 49*7*2.46"},
		{29, 28, 255, "openai tile: 85 + 1 tile"},
		{1000, 1000, 2520, "openai patch: 32*32*2.46 rounded up"},
		{2048, 600, 2992, "openai patch: 64*19*2.46 over tiles 85+4*170"},
	} {
		r := MediaRef{Width: c.w, Height: c.h}
		got := mediaCost{}.tokens(r)
		if got != c.want {
			t.Errorf("%dx%d = %d, want %d (%s)", c.w, c.h, got, c.want, c.binds)
		}
		if got < mediaCostAnthropic.tokens(r) || got < mediaCostFor("gpt-4o").tokens(r) || got < mediaCostFor("gpt-5-nano").tokens(r) {
			t.Errorf("%dx%d = %d, below a covered cost", c.w, c.h, got)
		}
	}
}

// The same conversation crosses the compaction threshold on gpt-4o-mini and
// stays under it on Claude: the decision maybeCompact makes follows the
// model.
func TestCompactionThresholdFollowsTheModel(t *testing.T) {
	msgs := []Message{{Role: RoleUser, Content: "bak"}}
	for i := range 6 {
		id := fmt.Sprintf("c%d", i)
		msgs = append(msgs,
			Message{Role: RoleAssistant, ToolCalls: []ToolCall{toolCall(id, tools.ToolReadMediaFile, `{"path":"x"}`)}},
			Message{Role: RoleTool, ToolCallID: id, ToolName: tools.ToolReadMediaFile, Content: "özet",
				Media: []MediaRef{{MIME: "image/png", SHA256: fmt.Sprintf("%064x", i), Width: 1568, Height: 1568, Bytes: 1000}}},
		)
	}
	compacts := func(model string) (bool, int) {
		l := newLoop(t, withImages{&scriptedProvider{}}, tools.NewRegistry(), WithModel(model), WithContextWindow(200_000))
		cs := l.newContextState("", msgs)
		est := cs.estimate("", nil, msgs)
		return est > l.plan(cs.window, est, false).threshold, est
	}
	// 6 x 3,136 on Claude is about 19K; 6 x 25,501 on gpt-4o-mini about 153K.
	if over, est := compacts("claude-sonnet-5-5"); over {
		t.Fatalf("claude: estimate %d crossed the threshold", est)
	}
	if over, est := compacts("gpt-4o-mini"); !over {
		t.Fatalf("gpt-4o-mini: estimate %d stayed under the threshold", est)
	}
	if over, est := compacts(""); over {
		t.Fatalf("no model (cautious): estimate %d crossed the threshold", est)
	}
}

func TestForkCopiesImageReferences(t *testing.T) {
	msgs := imageConversation(1, 10)
	out, err := ForkMessages(msgs, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out[2].Media, msgs[2].Media) {
		t.Fatal("branch lost its image references")
	}
	out[2].Media[0].Name = "değişti"
	if msgs[2].Media[0].Name != "p0.png" {
		t.Fatal("branch shares the reference slice with its parent")
	}
}

func TestResolveMedia(t *testing.T) {
	store := newMemMedia()
	d, _ := store.PutMedia([]byte("resim"))
	good := MediaRef{SHA256: d, Width: 3, Height: 4, Name: "a.png"}
	gone := MediaRef{SHA256: fmt.Sprintf("%064x", 9), Width: 5, Height: 6}
	m := Message{Role: RoleTool, Content: "x", Media: []MediaRef{good, gone}}
	parts, missing := ResolveMedia(store, m)
	if len(parts) != 1 || string(parts[0].Data) != "resim" || missing != "[görsel artık yok: görsel 5x6]" {
		t.Fatalf("parts %d, missing %q", len(parts), missing)
	}
	// Bytes that do not match the digest are never sent.
	store.blobs[d] = []byte("başka")
	if parts, missing := ResolveMedia(store, m); len(parts) != 0 || !strings.Contains(missing, "[görsel artık yok: a.png 3x4]") {
		t.Fatalf("corrupt blob: parts %d, missing %q", len(parts), missing)
	}
	// No reader, an error result.
	if parts, _ := ResolveMedia(nil, m); len(parts) != 0 {
		t.Fatal("nil reader returned parts")
	}
	m.IsError = true
	if parts, missing := ResolveMedia(store, m); parts != nil || missing != "" {
		t.Fatal("an error result carries images")
	}
}

// The model's image input is asked lazily: never for a turn without images,
// once for a turn with several (parallel) image results.
func TestImageInputIsAskedOnlyWhenAnImageAppears(t *testing.T) {
	dir := t.TempDir()
	pngFile(t, dir, "a.png", 8)
	pngFile(t, dir, "b.png", 9)
	var mu sync.Mutex
	asked := 0
	ask := WithImageInputFunc(func() bool { mu.Lock(); asked++; mu.Unlock(); return true })

	plain := &scriptedProvider{turns: []ProviderResult{{StopReason: StopEndTurn, Content: "merhaba"}}}
	if _, err := newLoop(t, withImages{plain}, imageRegistry(t, dir), WithMediaStore(newMemMedia()), ask).
		Run(context.Background(), RunRequest{Prompt: "selam"}, nil); err != nil {
		t.Fatal(err)
	}
	if asked != 0 {
		t.Fatalf("asked %d times without an image", asked)
	}
	p := &scriptedProvider{turns: []ProviderResult{{StopReason: StopToolUse, ToolCalls: []ToolCall{
		toolCall("m1", tools.ToolReadMediaFile, `{"path":"a.png"}`),
		toolCall("m2", tools.ToolReadMediaFile, `{"path":"b.png"}`),
	}}}}
	res, err := newLoop(t, withImages{p}, imageRegistry(t, dir), WithMediaStore(newMemMedia()), ask).
		Run(context.Background(), RunRequest{Prompt: "bak"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if asked != 1 {
		t.Fatalf("asked %d times, want 1", asked)
	}
	// Parallel results keep the order of the calls, each with its image.
	if res.Messages[2].ToolCallID != "m1" || res.Messages[2].Media[0].Name != "a.png" ||
		res.Messages[3].ToolCallID != "m2" || res.Messages[3].Media[0].Name != "b.png" {
		t.Fatalf("results = %+v / %+v", res.Messages[2], res.Messages[3])
	}
}

// A reference keeps the base name of the path the tool was asked for, never
// its directories: the full path stays in the call's input, while the
// reference is copied into placeholders and the request log.
func TestImageReferenceKeepsOnlyTheBaseName(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "musteri-projesi", "ekranlar")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	pngFile(t, sub, "a.png", 20)
	abs := filepath.Join(sub, "a.png")
	input, _ := json.Marshal(map[string]string{"path": abs})
	p := &scriptedProvider{turns: []ProviderResult{
		{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("m1", tools.ToolReadMediaFile, string(input))}},
	}}
	res, err := newLoop(t, withImages{p}, imageRegistry(t, dir), WithMediaStore(newMemMedia()), WithImageInput(true)).
		Run(context.Background(), RunRequest{Prompt: "bak"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := res.Messages[2]
	if len(tool.Media) != 1 || tool.Media[0].Name != "a.png" {
		t.Fatalf("reference = %+v", tool.Media)
	}
	encoded, _ := json.Marshal(tool.Media)
	if strings.Contains(string(encoded), "musteri-projesi") || strings.Contains(string(encoded), dir) {
		t.Fatalf("reference carries the directory: %s", encoded)
	}
	// Placeholders built from it name the file only.
	if got := MediaMissingPlaceholder(tool.Media[0]); got != "[görsel artık yok: a.png 20x20]" {
		t.Fatalf("placeholder = %q", got)
	}
}

func TestMediaBaseName(t *testing.T) {
	long := strings.Repeat("ç", 100) + ".png"
	for _, c := range []struct{ in, want string }{
		{"a.png", "a.png"},
		{"/home/kisi/proje/ekran.png", "ekran.png"},
		{`C:\Users\kisi\ekran.png`, "ekran.png"},
		{"dir/", ""},
		{"..", ""},
		{"a\nb\x1b[31m.png", "ab[31m.png"},
		{"a\u202eb.png", "ab.png"},
		{long, strings.Repeat("ç", mediaNameMaxRunes)},
		{"", ""},
	} {
		if got := mediaBaseName(c.in); got != c.want {
			t.Errorf("mediaBaseName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// A reference saved with a full path still renders the base name.
	if got := mediaTextLine(MediaRef{Name: "/a/b/c.png", Width: 1, Height: 2}); got != "[görsel: c.png 1x2]" {
		t.Fatalf("text line = %q", got)
	}
}

// A model whose image input is unknown is treated as not seeing, but what
// the model is told says "unknown" and what would help, unlike a model known
// not to see: the tool result note and the request placeholder both differ.
func TestUnknownImageInputSaysSo(t *testing.T) {
	for _, tc := range []struct {
		name        string
		support     ImageInputSupport
		note        string
		placeholder string
	}{
		{"unknown", ImageInputUnknown, tools.UnknownImageInputNote, "[görsel bu modele verilmedi, modelin görsel desteği bilinmiyor: p0.png 100x50]"},
		{"known not to", ImageInputNo, tools.NoImageInputNote, "[görsel bu modele verilmedi, model görsel girdiyi desteklemiyor: p0.png 100x50]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pngFile(t, dir, "a.png", 20)
			p := &scriptedProvider{turns: []ProviderResult{
				{StopReason: StopToolUse, ToolCalls: []ToolCall{toolCall("m1", tools.ToolReadMediaFile, `{"path":"a.png"}`)}},
			}}
			support := tc.support
			res, err := newLoop(t, withImages{p}, imageRegistry(t, dir), WithMediaStore(newMemMedia()),
				WithImageInputSupport(func() ImageInputSupport { return support })).
				Run(context.Background(), RunRequest{Prompt: "bak"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tool := res.Messages[2]; len(tool.Media) != 0 || !strings.HasSuffix(tool.Content, "\n"+tc.note) {
				t.Fatalf("tool message = %+v", tool)
			}
			l := newLoop(t, withImages{&scriptedProvider{}}, tools.NewRegistry(), WithMediaStore(newMemMedia()),
				WithImageInputSupport(func() ImageInputSupport { return support }))
			if got := l.requestMessages(imageConversation(1, 100))[2].Content; got != "özet\n"+tc.placeholder {
				t.Fatalf("placeholder = %q", got)
			}
		})
	}
	if !strings.Contains(tools.UnknownImageInputNote, "bilinmiyor") || !strings.Contains(tools.UnknownImageInputNote, "geçilmeli") ||
		!strings.Contains(tools.NoImageInputNote, "geçilmeli") {
		t.Fatal("the notes do not say what would help")
	}
}

// A saved conversation whose reference carries a full path (old or
// hand-edited) is read back with the base name only, so no consumer of the
// decoded reference can see the directory.
func TestSavedMediaNameIsCleanedOnRead(t *testing.T) {
	raw := []byte(`[{"role":"tool","tool_call_id":"r","content":"a","media":[{"mime":"image/png","sha256":"d","width":1,"height":2,"bytes":3,"name":"/home/kisi/gizli/c.png"}]}]`)
	msgs, err := UnmarshalMessages(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := msgs[0].Media[0]; got.Name != "c.png" || got.SHA256 != "d" || got.Width != 1 || got.Bytes != 3 {
		t.Fatalf("decoded = %+v", got)
	}
	if got := MediaMissingPlaceholder(MediaRef{Name: "/home/kisi/gizli/c.png", Width: 1, Height: 2}); strings.Contains(got, "kisi") {
		t.Fatalf("placeholder = %q", got)
	}
}
