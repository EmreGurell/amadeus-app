package notes

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"amadeus/internal/memory/vaultread"
)

// maxLinkNotes bounds how many notes a look for links reads.
const maxLinkNotes = 5000

// Link is one [[wiki link]] of a note. Path is the note it leads to, empty
// when there is none.
type Link struct {
	Target string `json:"target"`
	Path   string `json:"path"`
}

var (
	wikiLink = regexp.MustCompile(`\[\[([^\[\]|#\n]+)(?:[|#][^\[\]\n]*)?\]\]`)
	codeSpan = regexp.MustCompile("(?s)```.*?(?:```|$)|~~~.*?(?:~~~|$)|`[^`\n]*`")
)

func linkTargets(body string) []string {
	var targets []string
	for _, m := range wikiLink.FindAllStringSubmatch(codeSpan.ReplaceAllString(body, ""), -1) {
		// Inside a table the bar of an alias is written \|.
		if target := strings.TrimSpace(strings.TrimSuffix(m[1], `\`)); target != "" && !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return targets
}

// Links are the notes the note at path names, in its order, and the notes that
// name it. A link names a note by path or, as Obsidian does, by file name
// alone; of several with that name the one nearest the root is meant.
func (s *Store) Links(notePath string) (links []Link, backlinks []string, err error) {
	alias, _, err := s.reader.ResolveNote(notePath)
	if err != nil {
		return nil, nil, err
	}
	all, _, err := s.reader.ListUnder("", maxLinkNotes)
	if err != nil {
		return nil, nil, err
	}
	key := func(p string) string {
		if strings.EqualFold(path.Ext(p), ".md") {
			p = p[:len(p)-3]
		}
		return vaultread.SameName(strings.TrimPrefix(p, "/"))
	}
	byPath, byName := map[string]string{}, map[string]string{}
	for _, n := range all {
		byPath[key(n.Path)] = n.Path
		name := key(path.Base(n.Path))
		if old, ok := byName[name]; !ok || strings.Count(n.Path, "/") < strings.Count(old, "/") {
			byName[name] = n.Path
		}
	}
	find := func(target string) string {
		if p, ok := byPath[key(target)]; ok {
			return p
		}
		if strings.Contains(target, "/") {
			return ""
		}
		return byName[key(target)]
	}
	links, backlinks = []Link{}, []string{}
	for _, n := range all {
		own := n.Path == alias
		for _, target := range linkTargets(n.Body) {
			switch p := find(target); {
			case own:
				links = append(links, Link{Target: target, Path: p})
			case p == alias && !slices.Contains(backlinks, n.Path):
				backlinks = append(backlinks, n.Path)
			}
		}
	}
	return links, backlinks, nil
}

// Search finds notes by the words in their path and text.
func (s *Store) Search(query string, limit int) ([]vaultread.SearchHit, error) {
	return s.reader.SearchUnder("", query, limit)
}
