package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"amadeus/internal/memory/notes"
	"amadeus/internal/memory/vaultread"
	"amadeus/internal/redact"
)

// MemoryWrite (H4.4c) is how the model writes the person's own notes, the
// folder MemorySearch and MemoryRead look in. A new note and a line at the end
// of one are written without asking, since nothing the person wrote changes
// and both are undone on the notes page; changing or removing what stands asks
// first (approval.ClassifyIn). Every write goes through package notes: the
// path rules, the old text kept for the undo, never over a text it did not see.

// NotesHost carries a write to the notes' one store, where the gateway may
// have to keep it apart from a sync.
type NotesHost interface {
	WriteNote(ctx context.Context, write func(*notes.Store) (notes.Change, error)) (notes.Change, error)
}

// MemoryWrite's actions.
const (
	NoteCreate  = "create"
	NoteAppend  = "append"
	NoteReplace = "replace"
	NoteDelete  = "delete"
)

// noteInputMaxBytes bounds a call's input as it comes.
const noteInputMaxBytes = 6*notes.MaxBytes + (64 << 10)

// NoteInput is MemoryWrite's input.
type NoteInput struct {
	Action  string  `json:"action"`
	Path    string  `json:"path"`
	Content *string `json:"content"`
	OldText *string `json:"old_text"`
	NewText *string `json:"new_text"`
}

// DecodeNoteInput reads a MemoryWrite call as Execute does and says what is
// wrong with it: the gate asks nothing about a call the tool refuses.
func DecodeNoteInput(input json.RawMessage) (NoteInput, error) {
	var in NoteInput
	if len(input) > noteInputMaxBytes {
		return in, errors.New("girdi çok büyük")
	}
	dec := json.NewDecoder(strings.NewReader(string(input)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return in, fmt.Errorf("girdi çözümlenemedi: %w", err)
	}
	if strings.TrimSpace(in.Path) == "" {
		return in, errors.New("path zorunlu")
	}
	switch in.Action {
	case NoteCreate, NoteAppend:
		if in.Content == nil || strings.TrimSpace(*in.Content) == "" {
			return in, fmt.Errorf("%s için content zorunlu", in.Action)
		}
	case NoteReplace:
		if in.OldText == nil || *in.OldText == "" || in.NewText == nil {
			return in, errors.New("replace için old_text ve new_text zorunlu")
		}
		if *in.OldText == *in.NewText {
			return in, errors.New("old_text ile new_text aynı")
		}
	case NoteDelete:
	default:
		return in, fmt.Errorf("action %q geçersiz; create, append, replace veya delete olmalı", in.Action)
	}
	return in, nil
}

type notesWriteTool struct {
	host   NotesHost
	scopes []string
	by     string
}

// NewNotesWrite returns MemoryWrite for an agent whose notes are scopes (empty:
// all of them); by is who the list of changes names.
func NewNotesWrite(host NotesHost, scopes []string, by string) Tool {
	if by = strings.TrimSpace(by); by == "" {
		by = "bot"
	}
	return &notesWriteTool{host: host, scopes: append([]string(nil), scopes...), by: by}
}

func (t *notesWriteTool) Name() string { return ToolMemoryWrite }

// Tier implements TieredTool: it writes the person's files.
func (t *notesWriteTool) Tier() Tier { return TierWrite }

// ShownInput implements ShownInputTool: the call's texts masked as they are
// written; {} for one the tool refuses.
func (t *notesWriteTool) ShownInput(input json.RawMessage) json.RawMessage {
	in, err := DecodeNoteInput(input)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	shown := map[string]string{"action": in.Action, "path": redact.Text(in.Path)}
	for key, text := range map[string]*string{"content": in.Content, "old_text": in.OldText, "new_text": in.NewText} {
		if text != nil {
			shown[key] = redact.Text(*text)
		}
	}
	data, err := json.Marshal(shown)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

func (t *notesWriteTool) Schema() Schema {
	return Schema{
		Name: ToolMemoryWrite,
		Description: "Kullanıcının kendi not klasöründeki Markdown notlarını yazar (Memory'den ayrıdır: o senin kısa kalıcı belleğindir, bu kullanıcının okuduğu notlardır). " +
			"Kullanıcı bir şeyi not etmeni, nota eklemeni ya da notunu düzeltmeni istediğinde kullan; istenmeden not açma. " +
			"Önce MemorySearch ile o konuda not var mı bak: varsa yenisini açma, sonuna ekle. " +
			"create yeni not açar, var olanın üzerine yazmaz; append sonuna ekler; ikisi sormadan yapılır ve kullanıcı Notlar ekranından geri alabilir. " +
			"replace (old_text notta tam bir kez geçmeli) ve delete kullanıcıya onay kartı açar.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {"type": "string", "enum": ["create", "append", "replace", "delete"]},
    "path": {"type": "string", "description": "Not klasörüne göreli yol, .md ile biter; ör. \"Projeler/Bahçe.md\""},
    "content": {"type": "string", "description": "create için notun tamamı, append için eklenecek metin (Markdown)"},
    "old_text": {"type": "string", "description": "replace: notta tam bir kez geçen metin, birebir"},
    "new_text": {"type": "string", "description": "replace: yerine konacak metin (silmek için boş)"}
  },
  "required": ["action", "path"],
  "additionalProperties": false
}`),
	}
}

var (
	errNoteScope = errors.New("notes: outside the agent's folders")
	errNoteMatch = errors.New("notes: old_text is not there exactly once")
)

func (t *notesWriteTool) Execute(ctx context.Context, input json.RawMessage) Result {
	in, err := DecodeNoteInput(input)
	if err != nil {
		return Fail(ClassInvalidInput, "%v", err)
	}
	if t.host == nil {
		return Fail(ClassNotFound, "not klasörü yapılandırılmamış")
	}
	masked := false
	mask := func(text string) string {
		out := redact.Text(text)
		masked = masked || out != text
		return out
	}
	made, err := t.host.WriteNote(ctx, func(s *notes.Store) (notes.Change, error) {
		if err := t.inScope(s.Reader(), in); err != nil {
			return notes.Change{}, err
		}
		switch in.Action {
		case NoteCreate:
			return s.Create(in.Path, strings.TrimRight(mask(*in.Content), "\n")+"\n", t.by)
		case NoteAppend:
			return s.Append(in.Path, mask(*in.Content), t.by)
		}
		note, err := s.Read(in.Path)
		if err != nil {
			return notes.Change{}, err
		}
		if in.Action == NoteDelete {
			return s.Delete(in.Path, note.Digest, t.by)
		}
		if strings.Count(note.Content, *in.OldText) != 1 {
			return notes.Change{}, errNoteMatch
		}
		return s.Replace(in.Path, strings.Replace(note.Content, *in.OldText, mask(*in.NewText), 1), note.Digest, t.by)
	})
	if err != nil {
		return noteWriteFailure(in, err)
	}
	words := map[string]string{NoteCreate: "Not oluşturuldu", NoteAppend: "Nota eklendi", NoteReplace: "Not değiştirildi", NoteDelete: "Not silindi"}
	out := fmt.Sprintf("%s: %s. Kullanıcı bunu Notlar ekranındaki Değişiklikler'den geri alabilir.", words[in.Action], made.Path)
	if masked {
		out += " Gizli bilgi biçimindeki metin yazılmadan önce maskelendi ([gizlendi])."
	}
	return Ok(out)
}

// inScope keeps an agent with chosen folders to them, by the path it gives and
// by the real place of the file. Unlike reading, folders that are not there do
// not open the rest.
func (t *notesWriteTool) inScope(reader *vaultread.Reader, in NoteInput) error {
	if len(t.scopes) == 0 {
		return nil
	}
	resolve := reader.ResolveNote
	if in.Action == NoteCreate {
		resolve = reader.ResolveNew
	}
	alias, full, err := resolve(in.Path)
	if err != nil {
		return err
	}
	root, err := resolveVaultRoot(reader)
	if err != nil {
		return err
	}
	real, err := filepath.Rel(root, full)
	if err != nil {
		return err
	}
	allowed := make(map[string]struct{}, len(t.scopes))
	for _, scope := range t.scopes {
		allowed[scope] = struct{}{}
	}
	if !vaultScopeAllowsPath(allowed, alias) || !vaultScopeAllowsPath(allowed, real) {
		return errNoteScope
	}
	return nil
}

func noteWriteFailure(in NoteInput, err error) Result {
	name := path.Base(filepath.ToSlash(in.Path))
	switch {
	case errors.Is(err, notes.ErrExists):
		return Fail(ClassInvalidInput, "%q adında bir not var; oku ve gerekiyorsa append ile ekle ya da başka ad seç", name)
	case errors.Is(err, errNoteMatch):
		return Fail(ClassInvalidInput, "old_text notta tam bir kez geçmiyor; MemoryRead ile notu yeniden oku ve birebir metin ver")
	case errors.Is(err, notes.ErrStale):
		return Fail(ClassInvalidInput, "not bu arada değişti; yeniden oku ve tekrar dene")
	case errors.Is(err, notes.ErrTooLarge):
		return Fail(ClassInvalidInput, "not 1 MB'tan büyük olamaz")
	case errors.Is(err, notes.ErrText):
		return Fail(ClassInvalidInput, "metin düz UTF-8 olmalı ve boş olmamalı")
	case errors.Is(err, errNoteScope):
		return Fail(ClassInvalidInput, "bu klasör senin not klasörlerinin dışında")
	case errors.Is(err, vaultread.ErrInvalidPath), errors.Is(err, vaultread.ErrExcluded), errors.Is(err, vaultread.ErrOutsideRoot):
		return Fail(ClassInvalidInput, "path geçersiz ya da kapalı: not klasörüne göreli, .md ile biten bir yol ver")
	case errors.Is(err, os.ErrNotExist):
		return Fail(ClassNotFound, "%q bulunamadı; yeni not için create kullan", name)
	default:
		// The error may name the full path; the model does not need it.
		return Fail(ClassNotFound, "not yazılamadı; not klasörüne şu an yazılamıyor olabilir")
	}
}
