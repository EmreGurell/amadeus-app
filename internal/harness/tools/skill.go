package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Progressive disclosure of prompt skills (H2.9c). The native system prompt
// carries only a catalog - each assigned skill's name and short description -
// and the Skill tool hands the model the full instructions as a tool result
// when a skill fits the task. Every harness examined does the same: a body in
// the system prompt fills the context up front, and editing one skill's text
// rewrote the whole cached prefix. The catalog is name + description only, so
// a body edit no longer moves the prefix; only changing which skills an agent
// has does, once.
const (
	// SkillHeaderPrefix opens every skill body the model sees, whether the
	// Skill tool loaded it or the user picked the skill for one chat message
	// (internal/httpapi's <skill_talimatlari> block on CLI turns). One shape
	// for both, and compaction recognizes a loaded body by its first line.
	SkillHeaderPrefix = "### Skill: "
	// SkillContentMaxRunes caps one skill body, the same per-skill limit the
	// chat message block has always used: a skill longer than this is cut,
	// and the cut is said.
	SkillContentMaxRunes = 24_000
	// skillCatalogDescMaxRunes caps one catalog description (Kimi's 250;
	// dsh allows 500, Claude Code 1536). A description is a "when to use"
	// line, not instructions - those are what the tool is for. A summary
	// derived from an empty description's body has the same cap.
	skillCatalogDescMaxRunes = 250
	// skillCatalogMaxRunes caps the whole catalog section - tags, directive
	// and entries (Codex's 8000-character fallback budget). Over it,
	// descriptions are dropped from the last entry backwards; if the names
	// alone still do not fit, the last entries are left out and one line
	// says how many.
	skillCatalogMaxRunes = 8_000
)

const (
	skillCatalogOpen  = "<skill_katalogu>\n"
	skillCatalogClose = "</skill_katalogu>"
	// skillCatalogDirective asks for the load every time a skill bears on
	// the work: a small model that knows a skill's name tends to act from
	// the name alone, so the directive says outright that the name is not
	// the instructions.
	skillCatalogDirective = "Bu ajana atanmış skill'ler aşağıda; yalnız adları ve ne zaman kullanılacakları yazıyor. " +
		"Bir skill elindeki işle ilgiliyse, iş küçük de olsa, işe başlamadan önce " + ToolSkill + " aracıyla yükle ve talimatına uy. " +
		"Bir skill'in adını ya da açıklamasını bilmek talimatını bilmek değildir; talimat yalnız yüklenince görünür.\n"
)

// SkillEntry is one prompt skill assigned to the session's agent: what the
// catalog lists and what the tool loads. Only the agent's own skills are
// ever handed to NewSkill, so another agent's skill cannot be loaded by name.
type SkillEntry struct {
	// ID is the skill record's id: the tie-break of the catalog order and
	// of numbering same-named skills.
	ID          string
	Name        string
	Description string
	Content     string
	// base is Name as the record has it, before OrderSkillEntries made it
	// unique; a loose call matching the base of several entries is refused.
	base string
}

// SkillHeader is the first line of a skill body as the model sees it.
func SkillHeader(name string) string { return SkillHeaderPrefix + name }

// OrderSkillEntries puts entries in the order the catalog lists them and
// gives each a name unique among them. The order is the gateway's own - by
// name, case-insensitive, then by id - because the backend hands the
// assignment over in no guaranteed order, and the catalog is part of the
// system prompt's cached prefix. Skills whose names are equal, or equal
// under the tool's loose rule (case, spaces, hyphens, underscores), keep the
// first name in that order and the rest become "name (2)", "name (3)" -
// otherwise the second could never be loaded. A repeated id is listed once.
// SkillCatalog and NewSkill both apply it, so they always agree.
func OrderSkillEntries(entries []SkillEntry) []SkillEntry {
	out := make([]SkillEntry, 0, len(entries))
	seenID := map[string]bool{}
	for _, e := range entries {
		if e.ID != "" {
			if seenID[e.ID] {
				continue
			}
			seenID[e.ID] = true
		}
		e.Name = strings.TrimSpace(e.Name)
		e.base = e.Name
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	taken := map[string]bool{}
	for i := range out {
		name := out[i].Name
		for n := 2; taken[normalizeSkillName(name)]; n++ {
			name = fmt.Sprintf("%s (%d)", out[i].base, n)
		}
		taken[normalizeSkillName(name)] = true
		out[i].Name = name
	}
	return out
}

// skillCatalogTagRe matches the catalog's own tags inside a name or a
// description, so neither can close the section early (the same
// neutralization the chat skill block and the instruction file block use).
var skillCatalogTagRe = regexp.MustCompile(`(?i)<\s*(/?)\s*skill_katalogu(?:\s[^<>]{0,64})?>`)

// SkillCatalog renders the system prompt section listing entries, "" when
// there are none. Deterministic: OrderSkillEntries fixes the order and the
// names whatever order entries come in, and the same set always gives the
// same bytes. Bodies never appear here; the whole section stays within
// skillCatalogMaxRunes.
func SkillCatalog(entries []SkillEntry) string {
	entries = OrderSkillEntries(entries)
	if len(entries) == 0 {
		return ""
	}
	names := make([]string, len(entries))
	descs := make([]string, len(entries))
	total := 0
	for i, e := range entries {
		names[i] = catalogLine(e.Name)
		descs[i] = truncateRunes(catalogLine(catalogDescription(e)), skillCatalogDescMaxRunes)
		total += entryRunes(names[i], descs[i])
	}
	budget := skillCatalogMaxRunes - runeLen(skillCatalogOpen) - runeLen(skillCatalogDirective) - runeLen(skillCatalogClose)
	// Over budget: drop descriptions from the end, so the first skills keep
	// theirs and every name stays loadable.
	for i := len(entries) - 1; i >= 0 && total > budget; i-- {
		if descs[i] == "" {
			continue
		}
		total -= entryRunes(names[i], descs[i]) - entryRunes(names[i], "")
		descs[i] = ""
	}
	// Names alone still over: keep the first entries that fit beside the
	// line counting the rest. Those can still be loaded; an unknown name
	// gets every name back in the tool's error.
	listed := len(entries)
	if total > budget {
		listed, total = 0, 0
		for i := range entries {
			n := entryRunes(names[i], "")
			if total+n+runeLen(skillCatalogMoreLine(len(entries)-i-1)) > budget {
				break
			}
			total += n
			listed++
		}
	}
	var b strings.Builder
	b.WriteString(skillCatalogOpen)
	b.WriteString(skillCatalogDirective)
	for i := 0; i < listed; i++ {
		b.WriteString("- ")
		b.WriteString(names[i])
		if descs[i] != "" {
			b.WriteString(": ")
			b.WriteString(descs[i])
		}
		b.WriteByte('\n')
	}
	if listed < len(entries) {
		b.WriteString(skillCatalogMoreLine(len(entries) - listed))
	}
	b.WriteString(skillCatalogClose)
	return b.String()
}

// skillCatalogMoreLine says how many skills the catalog had no room for.
func skillCatalogMoreLine(n int) string {
	return fmt.Sprintf("- … ve %d skill daha (katalogda yer kalmadı; adları %s aracının hata iletisinde)\n", n, ToolSkill)
}

// entryRunes is one catalog line's length with its "- " and newline.
func entryRunes(name, desc string) int {
	n := 3 + runeLen(name)
	if desc != "" {
		n += 2 + runeLen(desc)
	}
	return n
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// catalogDescription is what the catalog says about e: its description, or
// for a skill without one, a summary taken from its body - the name alone
// rarely tells the model when to load it. Only an empty description is
// replaced, so only for such a skill does a body edit (of that first line)
// move the catalog.
func catalogDescription(e SkillEntry) string {
	if strings.TrimSpace(e.Description) != "" {
		return e.Description
	}
	return skillBodySummary(e.Content, e.base)
}

// skillMarkupRe matches markdown markers at the start of a line - headings,
// quotes, list bullets and numbers - and skillInlineMarkupRe the emphasis
// and code marks inside it.
var (
	skillMarkupRe       = regexp.MustCompile(`^(?:[#>]+|[-*+]\s|\d+[.)]\s)\s*`)
	skillInlineMarkupRe = regexp.MustCompile("[*_`~]+")
)

// skillBodySummary is the first meaningful line of body: past a leading
// front matter block, markdown marks and control characters removed, a line
// that only repeats the skill's name skipped. "" when there is none.
// Deterministic; the catalog caps its length.
func skillBodySummary(body, name string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				lines = lines[i+1:]
				break
			}
		}
	}
	for _, line := range lines {
		line = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, line)
		line = strings.TrimSpace(line)
		for {
			next := strings.TrimSpace(skillMarkupRe.ReplaceAllString(line, ""))
			if next == line {
				break
			}
			line = next
		}
		line = strings.Join(strings.Fields(skillInlineMarkupRe.ReplaceAllString(line, "")), " ")
		if !strings.ContainsFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue
		}
		if normalizeSkillName(line) == normalizeSkillName(name) {
			continue
		}
		return line
	}
	return ""
}

// catalogLine flattens s to one neutralized line: a catalog entry is one
// list item, whatever whitespace the author's description had.
func catalogLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return skillCatalogTagRe.ReplaceAllString(s, `<\${1}skill_katalogu>`)
}

// truncateRunes cuts s to max runes, the last one an ellipsis.
func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

type skillTool struct {
	entries []SkillEntry
}

// NewSkill builds the Skill tool over entries, the agent's own prompt
// skills, named as the catalog names them (OrderSkillEntries). Register it
// only when entries is non-empty: a session without skills keeps exactly the
// tool list it had before H2.9c.
func NewSkill(entries []SkillEntry) Tool {
	return &skillTool{entries: OrderSkillEntries(entries)}
}

func (t *skillTool) Name() string { return ToolSkill }

// ReadOnly implements ReadOnlyTool: it reads the session's own skill
// snapshot and changes nothing, so plan mode keeps it.
func (t *skillTool) ReadOnly() bool { return true }

// ParallelSafe implements ParallelSafeTool: the snapshot is immutable.
func (t *skillTool) ParallelSafe() bool { return true }

// Schema is static - no enum of names - so the tool list's bytes do not
// depend on which skills the agent has; only the catalog in the system
// prompt does.
func (t *skillTool) Schema() Schema {
	return Schema{
		Name: ToolSkill,
		Description: "Sistem istemindeki skill kataloğunda adı geçen bir skill'in tam talimatını yükler. " +
			"Bir skill işe uyuyorsa işe başlamadan önce çağır; sonuç skill'in talimatıdır, ona uy. " +
			"Yalnız katalogdaki skill'ler yüklenebilir.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "skill": {"type": "string", "minLength": 1, "description": "Katalogdaki skill adı"},
    "args": {"type": "string", "description": "Skill'e iletilecek isteğe bağlı argümanlar"}
  },
  "required": ["skill"],
  "additionalProperties": false
}`),
	}
}

// Execute always hands the body over. There is no "already loaded" answer: a
// user message is the only place a skill body could already sit, and its
// text is the user's (or whatever a tool pasted into it) - a line shaped
// like a skill block there must not keep the real instructions out. A
// second load costs tokens; pruning keeps only the newest one.
func (t *skillTool) Execute(_ context.Context, input json.RawMessage) Result {
	var in struct {
		Skill string `json:"skill"`
		Args  string `json:"args"`
	}
	if res, ok := decode(input, &in); !ok {
		return res
	}
	want := strings.TrimSpace(in.Skill)
	if want == "" {
		return Fail(ClassInvalidInput, "skill zorunlu; mevcut skill'ler: %s", t.names())
	}
	entry, res, ok := t.find(want)
	if !ok {
		return res
	}
	args := strings.TrimSpace(in.Args)
	argsLine := ""
	if args != "" {
		// No skill format in Amadeus defines an argument placeholder, so
		// the arguments travel as one closing line.
		argsLine = "\nArgümanlar: " + args
	}
	body := strings.TrimSpace(entry.Content)
	note := ""
	if runes := []rune(body); len(runes) > SkillContentMaxRunes {
		body = string(runes[:SkillContentMaxRunes])
		note = fmt.Sprintf("\n[Amadeus: skill gövdesi %d karakterde kesildi; özgün %d karakter]", SkillContentMaxRunes, len(runes))
	}
	return Ok(SkillHeader(entry.Name) + "\n" + body + note + argsLine)
}

// find resolves a name: exact against the catalog names first, then case-
// and separator-insensitive (a model may write "my-skill" for "My Skill" -
// the desktop's /name token does exactly that). A loose name that fits more
// than one entry - two catalog names, or the record name several same-named
// skills share - is refused with the candidates, never guessed.
func (t *skillTool) find(want string) (SkillEntry, Result, bool) {
	for _, e := range t.entries {
		if e.Name == want {
			return e, Result{}, true
		}
	}
	key := normalizeSkillName(want)
	var matches []SkillEntry
	for _, e := range t.entries {
		if normalizeSkillName(e.Name) == key || normalizeSkillName(e.base) == key {
			matches = append(matches, e)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], Result{}, true
	case 0:
		return SkillEntry{}, Fail(ClassNotFound, "bilinmeyen skill %q; bu ajana atanmış skill'ler: %s", want, t.names()), false
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = fmt.Sprintf("%q", m.Name)
		}
		return SkillEntry{}, Fail(ClassInvalidInput, "%q birden çok skill'e uyuyor: %s; katalogdaki adı tam yaz", want, strings.Join(names, ", ")), false
	}
}

func (t *skillTool) names() string {
	names := make([]string, len(t.entries))
	for i, e := range t.entries {
		names[i] = fmt.Sprintf("%q", e.Name)
	}
	return strings.Join(names, ", ")
}

// normalizeSkillName lower-cases name and folds every run of spaces, hyphens
// and underscores into one hyphen.
func normalizeSkillName(name string) string {
	var b strings.Builder
	sep := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if unicode.IsSpace(r) || r == '-' || r == '_' {
			sep = true
			continue
		}
		if sep && b.Len() > 0 {
			b.WriteByte('-')
		}
		sep = false
		b.WriteRune(r)
	}
	return b.String()
}

// LoadedSkillName returns the skill a Skill tool result carries the body of,
// read from its header line; false for anything else (an error, an "already
// loaded" answer, a pruned placeholder).
func LoadedSkillName(output string) (string, bool) {
	rest, ok := strings.CutPrefix(output, SkillHeaderPrefix)
	if !ok {
		return "", false
	}
	name, _, _ := strings.Cut(rest, "\n")
	name = strings.TrimSpace(name)
	return name, name != ""
}
