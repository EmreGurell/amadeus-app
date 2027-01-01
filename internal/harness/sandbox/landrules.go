package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Landlock, the Linux cage, only opens: what is not granted is closed, and a
// grant on a directory opens everything below it. The policy's ordered rules
// ("open, but not this, but then this again") are therefore worked out into the
// directories to grant: where something below must stay closed, its children
// are granted one by one instead.
//
// What this cannot do, unlike the macOS profile:
//   - Rules by pattern (.git/hooks and .git/config, a key by its file name) and
//     on one file that does not exist yet are not enforced. The file tools still
//     guard them.
//   - Nothing can be created directly in a directory granted child by child.

// landRule is one path rule: nil leaves that side as the rules before it.
type landRule struct {
	Path  string `json:"p"`
	Read  *bool  `json:"r,omitempty"`
	Write *bool  `json:"w,omitempty"`
}

// landSpec is what the launcher needs, passed as one argument.
type landSpec struct {
	Rules []landRule `json:"rules"`
	// List: trees whose directories can be listed whatever the rules say.
	List []string `json:"list,omitempty"`
	// NoTCP closes TCP except connecting to Port (0: none); UDP too where the
	// kernel can (Linux 7).
	NoTCP bool `json:"no_tcp,omitempty"`
	Port  int  `json:"port,omitempty"`
	// Programs, with Sealed: the only files that may be started.
	Sealed   bool     `json:"sealed,omitempty"`
	Programs []string `json:"programs,omitempty"`
}

var yes, no = true, false

// landDevices are written as a matter of course.
var landDevices = []string{"/dev/null", "/dev/zero", "/dev/full", "/dev/tty", "/dev/ptmx", "/dev/pts"}

var landTemp = []string{"/tmp", "/var/tmp", "/dev/shm"}

// landlockSpec is Profile for Landlock: the same policy, the same order.
func landlockSpec(p Policy) (landSpec, error) {
	spec := landSpec{NoTCP: p.DenyNetwork, Port: p.ProxyPort, Sealed: p.Sealed}
	if p.LocalNetwork {
		return spec, errors.New("sandbox: a list of sites for commands is not supported on Linux")
	}
	var err error
	path := func(s string) string {
		real, e := checkedPath(s)
		if e != nil {
			err = errors.Join(err, e)
			return ""
		}
		return realPath(real)
	}
	add := func(s string, r, w *bool) {
		if real := path(s); real != "" {
			spec.Rules = append(spec.Rules, landRule{real, r, w})
		}
	}
	add("/", &yes, &no)

	var roots []string
	for _, r := range p.WriteRoots {
		roots = append(roots, path(r))
	}
	if !p.OwnRootsOnly {
		roots = append(roots, landTemp...)
		for _, h := range p.Home {
			for _, rel := range HomeCacheDirs {
				roots = append(roots, path(filepath.Join(h, filepath.FromSlash(rel))))
			}
		}
	}
	for _, r := range append(append([]string{}, roots...), landDevices...) {
		if r != "" {
			add(r, nil, &yes)
		}
	}
	for _, h := range p.Home {
		for _, hidden := range HomeHidden {
			dir := path(filepath.Join(h, filepath.FromSlash(hidden.Rel)))
			add(dir, &no, &no)
			if !hidden.Reopen {
				continue
			}
			for _, r := range roots {
				if r != "" && under(r, dir) {
					add(r, &yes, &yes)
				}
			}
			for _, child := range hidden.Stay {
				add(filepath.Join(dir, child), &no, &no)
			}
		}
	}
	for _, r := range p.Rules {
		if r.Kind == Regex || r.Op == AllowMeta {
			continue
		}
		real := path(r.Value)
		if real == "" {
			continue
		}
		// A rule on a directory alone has no meaning here: rights reach down.
		if info, e := os.Stat(real); r.Kind == Literal && e == nil && info.IsDir() {
			continue
		}
		switch r.Op {
		case AllowWrite:
			add(real, nil, &yes)
		case DenyWrite:
			add(real, nil, &no)
		case AllowRead:
			add(real, &yes, nil)
		case DenyRead:
			add(real, &no, nil)
		}
	}
	for _, s := range p.ProtectWrite {
		add(s, nil, &no)
	}
	for _, s := range p.ProtectAll {
		add(s, &no, &no)
	}
	if p.Private != "" {
		add(p.Private, &no, &no)
	}
	for _, s := range p.ListDirs {
		spec.List = append(spec.List, path(s))
	}
	for _, s := range p.Programs {
		spec.Programs = append(spec.Programs, path(s))
	}
	return spec, err
}

// under reports whether p is dir or below it (both clean and absolute).
func under(p, dir string) bool {
	return p == dir || dir == "/" || strings.HasPrefix(p, dir+"/")
}

// landGrant opens Path and all below it.
type landGrant struct {
	Path        string
	Read, Write bool
}

type landWalker struct {
	rules  []landRule
	places []string // the rules' paths that exist
	grants []landGrant
}

// landGrants works the rules out against the files there are now.
func landGrants(rules []landRule) []landGrant {
	w := landWalker{rules: rules}
	for _, r := range rules {
		if _, err := os.Lstat(r.Path); err == nil {
			w.places = append(w.places, r.Path)
		}
	}
	w.places = dedupe(w.places)
	w.walk("/", false, false)
	return w.grants
}

func (w *landWalker) at(p string) (read, write bool) {
	for _, r := range w.rules {
		if !under(p, r.Path) {
			continue
		}
		if r.Read != nil {
			read = *r.Read
		}
		if r.Write != nil {
			write = *r.Write
		}
	}
	return read, write
}

// walk grants what p may have beyond what a directory above already gave.
func (w *landWalker) walk(p string, haveRead, haveWrite bool) {
	read, write := w.at(p)
	wholeRead, wholeWrite := read, write
	var opens []string // places below that need a grant of their own
	for _, place := range w.places {
		if place == p || !under(place, p) {
			continue
		}
		r, wr := w.at(place)
		wholeRead, wholeWrite = wholeRead && r, wholeWrite && wr
		if r && !read || wr && !write {
			opens = append(opens, place)
		}
	}
	g := landGrant{p, wholeRead && !haveRead, wholeWrite && !haveWrite}
	if g.Read || g.Write {
		w.grants = append(w.grants, g)
	}
	haveRead, haveWrite = haveRead || wholeRead, haveWrite || wholeWrite
	split := read && !haveRead || write && !haveWrite
	if !split && len(opens) == 0 {
		return
	}
	kids, _ := os.ReadDir(p) // unreadable: nothing below is granted
	for _, k := range kids {
		// A link's target is granted (or not) where it really is.
		if k.Type()&os.ModeSymlink != 0 {
			continue
		}
		child := filepath.Join(p, k.Name())
		leads := split
		for _, o := range opens {
			leads = leads || under(o, child)
		}
		if leads {
			w.walk(child, haveRead, haveWrite)
		}
	}
}
