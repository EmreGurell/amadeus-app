package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A fresh worktree holds tracked files only. IncludeFile, at the top of the
// repository, names the ignored files a worker's copy should start with
// (node_modules, a local config): .gitignore syntax, the file other agent tools
// read too. Nothing is run and nothing is installed.
const IncludeFile = ".worktreeinclude"

const (
	maxIncludeFileBytes = 64 << 10
	maxIncludedEntries  = 400_000
	// maxIncludedBytes bounds what is really copied; a clone costs no space.
	maxIncludedBytes = 4 << 30
	// includeTimeout bounds one CopyIncluded, matching included.
	includeTimeout = 2 * time.Minute
	// maxIncludeListed bounds the names a report lists.
	maxIncludeListed = 5
)

// IncludeReport says what CopyIncluded did.
type IncludeReport struct {
	// Copied are the top entries that came over (at most maxIncludeListed of
	// CopiedTotal), Files the files in them.
	Copied      []string
	CopiedTotal int
	Files       int
	// Secrets are matched files that stay behind whatever the list says.
	Secrets      []string
	SecretsTotal int
	// Failed says why an entry, or the rest of the list, did not come over.
	Failed []string
	// Leftover is set when something that had to go could not be removed from the
	// worktree (perhaps a secret): the worker must not start in it.
	Leftover error
}

func (r *IncludeReport) copied(entry string) {
	r.CopiedTotal++
	if len(r.Copied) < maxIncludeListed {
		r.Copied = append(r.Copied, entry)
	}
}

func (r *IncludeReport) secret(p string) {
	r.SecretsTotal++
	if len(r.Secrets) < maxIncludeListed {
		r.Secrets = append(r.Secrets, p)
	}
}

func (r *IncludeReport) failed(format string, args ...any) {
	if len(r.Failed) < maxIncludeListed {
		r.Failed = append(r.Failed, fmt.Sprintf(format, args...))
	}
}

// CopyIncluded copies the files IncludeFile names from the working tree of
// repoDir into the new worktree at root. Only what git ignores in the worktree
// comes over, so none of it can end up in the worker's commits; a file that is
// there already is never overwritten; secret (a slash path relative to the
// repository) and nested repositories stay behind, and so does a link that
// leads out of the repository. An entry that cannot be copied whole is taken
// back: half a dependency directory is worse than none. It never fails the
// caller: the report says what is missing.
func CopyIncluded(ctx context.Context, repoDir, root string, secret func(rel string) bool) IncludeReport {
	var report IncludeReport
	list := filepath.Join(repoDir, IncludeFile)
	info, err := os.Lstat(list)
	if errors.Is(err, os.ErrNotExist) {
		return report
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxIncludeFileBytes {
		report.failed("%s okunamadı (düz dosya ve en çok %d KB olmalı)", IncludeFile, maxIncludeFileBytes>>10)
		return report
	}
	ctx, cancel := context.WithTimeout(ctx, includeTimeout)
	defer cancel()
	entries, err := includedEntries(ctx, repoDir, root, list)
	if err != nil {
		report.failed("%s işlenemedi: %v", IncludeFile, err)
		return report
	}
	if len(entries) == 0 {
		return report
	}
	src, err := os.OpenRoot(repoDir)
	if err != nil {
		report.failed("kaynak açılamadı: %v", err)
		return report
	}
	defer src.Close()
	dst, err := os.OpenRoot(root)
	if err != nil {
		report.failed("worktree açılamadı: %v", err)
		return report
	}
	defer dst.Close()
	c := &includeCopy{ctx: ctx, src: src, dst: dst, secret: secret, report: &report}
	for _, entry := range entries {
		if err := c.entry(entry); err != nil {
			report.failed("%s: %v", entry, err)
			if c.ctx.Err() != nil || errors.Is(err, errIncludeLimit) || report.Leftover != nil {
				break
			}
		}
	}
	c.dropEscapingLinks()
	return report
}

// includedEntries are the paths IncludeFile matches in repoDir that git does not
// track there and ignores in the worktree; a directory matched as a whole is
// one entry, without its trailing slash.
func includedEntries(ctx context.Context, repoDir, root, list string) ([]string, error) {
	matched, err := includeGit(ctx, repoDir, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-from="+list, "--directory")
	if err != nil || len(matched) == 0 {
		return nil, err
	}
	// Asked in the worktree: its .gitignore is the commit's, which may differ
	// from the one in the inviting agent's tree.
	ignored, err := includeGit(ctx, root, matched, "check-ignore", "-z", "--stdin")
	if err != nil {
		return nil, err
	}
	var entries []string
	last := ""
	for _, entry := range strings.Split(string(ignored), "\x00") {
		entry = strings.TrimSuffix(entry, "/")
		if entry == "" || last != "" && strings.HasPrefix(entry, last+"/") {
			continue // git also lists directories inside a matched one
		}
		entries = append(entries, entry)
		last = entry
	}
	return entries, nil
}

// includeGit runs git until ctx ends. check-ignore's exit code 1 (nothing is
// ignored) is not an error.
func includeGit(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	cmd, cancel := safeGitCtx(ctx, args...)
	defer cancel()
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if args[0] == "check-ignore" && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("git %s: %w (%s)", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

var errIncludeLimit = errors.New("kopya sınırı aşıldı")

// includeCopy copies entries between two os.Roots: no path, also through a
// tracked link in the fresh checkout, leads out of either tree.
type includeCopy struct {
	ctx      context.Context
	src, dst *os.Root
	secret   func(string) bool
	report   *IncludeReport
	seen     int
	bytes    int64
	// made are the paths the current entry made one by one, links the links of
	// every entry.
	made, links []string
}

func (c *includeCopy) entry(entry string) error {
	info, err := c.src.Lstat(entry)
	if err != nil {
		return err
	}
	if c.staysBehind(entry) {
		return nil
	}
	// A link on the way (tracked, where the source has a directory now) would
	// send the files to a place git may not ignore.
	for p := path.Dir(entry); p != "."; p = path.Dir(p) {
		if info, err := c.dst.Lstat(p); err == nil && !info.IsDir() {
			return fmt.Errorf("%s worktree'de bir dizin değil", p)
		}
	}
	_, err = c.dst.Lstat(entry)
	fresh := errors.Is(err, os.ErrNotExist)
	if parent := path.Dir(entry); parent != "." {
		if err := c.dst.MkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	files, links := c.report.Files, len(c.links)
	c.made = nil
	copyEntry := c.copy
	if fresh && info.IsDir() && c.cloneDir(entry) {
		copyEntry = c.prune
	}
	if c.report.Leftover != nil {
		return c.report.Leftover
	}
	if err := copyEntry(entry, info); err != nil {
		c.report.Files, c.links = files, c.links[:links]
		if rmErr := c.takeBack(entry, fresh); rmErr != nil {
			c.report.Leftover = fmt.Errorf("%s yarım kaldı ve silinemedi: %w", entry, rmErr)
		}
		return err
	}
	if c.report.Files > files || len(c.links) > links {
		c.report.copied(entry)
	}
	return nil
}

// takeBack removes what a failed entry made: all of it when nothing was there
// before, else only the paths this call made.
func (c *includeCopy) takeBack(entry string, fresh bool) error {
	if fresh {
		return c.remove(entry)
	}
	var errs []error
	for i := len(c.made) - 1; i >= 0; i-- {
		if err := c.dst.Remove(c.made[i]); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// remove is RemoveAll that also empties directories without write permission
// (Go's module cache, some package managers' stores).
func (c *includeCopy) remove(p string) error {
	if c.dst.RemoveAll(p) == nil {
		return nil
	}
	c.openDirs(p)
	return c.dst.RemoveAll(p)
}

func (c *includeCopy) openDirs(p string) {
	info, err := c.dst.Lstat(p)
	if err != nil || !info.IsDir() {
		return
	}
	_ = c.dst.Chmod(p, info.Mode().Perm()|0o700)
	children, _ := readDir(c.dst, p, nil)
	for _, child := range children {
		if child.IsDir() {
			c.openDirs(path.Join(p, child.Name()))
		}
	}
}

// dropEscapingLinks removes the copied links that lead out of the worktree
// through another link. Asked last, when everything they can lead to is there;
// one that leads nowhere stays.
func (c *includeCopy) dropEscapingLinks() {
	for _, p := range c.links {
		if _, err := c.dst.Stat(p); err == nil || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := c.remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			c.report.Leftover = fmt.Errorf("%s dışarı açılıyor ve silinemedi: %w", p, err)
		}
	}
}

// cloneDir clones a whole directory in one call, where the volume can: a
// dependency directory of 100,000 files takes a second this way and half a
// minute file by file. prune then takes out what must stay behind, before the
// worker exists.
func (c *includeCopy) cloneDir(entry string) bool {
	if _, err := c.src.Lstat(path.Join(entry, ".git")); err == nil {
		return false
	}
	from, err := c.src.Open(path.Dir(entry))
	if err != nil {
		return false
	}
	defer from.Close()
	to, err := c.dst.Open(path.Dir(entry))
	if err != nil {
		return false
	}
	defer to.Close()
	if cloneDirInto(from, to, path.Base(entry)) {
		return true
	}
	// What a clone that failed half way left; the copy starts from nothing.
	if err := c.remove(entry); err != nil {
		c.report.Leftover = fmt.Errorf("%s yarım kaldı ve silinemedi: %w", entry, err)
	}
	return false
}

// prune removes from a cloned directory what copy would not have brought, and
// counts the rest.
func (c *includeCopy) prune(p string, info fs.FileInfo) error {
	if err := c.ctx.Err(); err != nil {
		return fmt.Errorf("süre doldu ya da iptal edildi: %w", err)
	}
	if c.seen++; c.seen > maxIncludedEntries {
		return fmt.Errorf("%w (%d girdi)", errIncludeLimit, maxIncludedEntries)
	}
	switch {
	case info.IsDir():
		if info.Mode().Perm()&0o700 != 0o700 {
			if err := c.dst.Chmod(p, info.Mode().Perm()|0o700); err != nil {
				return err
			}
		}
		if _, err := c.dst.Lstat(path.Join(p, ".git")); err == nil {
			return c.remove(p)
		}
		children, err := readDir(c.dst, p, nil)
		if err != nil {
			return err
		}
		for _, child := range children {
			rel := path.Join(p, child.Name())
			if c.staysBehind(rel) {
				if err := c.remove(rel); err != nil {
					return err
				}
				continue
			}
			info, err := child.Info()
			if err != nil {
				return err
			}
			if err := c.prune(rel, info); err != nil {
				return err
			}
		}
		return nil
	case info.Mode()&os.ModeSymlink != 0:
		if target, err := c.dst.Readlink(p); err != nil || !staysInside(p, target) {
			return c.dst.Remove(p)
		}
		c.links = append(c.links, p)
		return nil
	case info.Mode().IsRegular():
		c.report.Files++
		return nil
	}
	return c.dst.Remove(p)
}

// readDir lists p, sorted by name. With want it fails when p is no longer the
// directory want describes (swapped for a link since it was looked at).
func readDir(root *os.Root, p string, want fs.FileInfo) ([]os.DirEntry, error) {
	d, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	if want != nil {
		if now, err := d.Stat(); err != nil || !os.SameFile(now, want) {
			return nil, fmt.Errorf("%s kopyalanırken değişti", p)
		}
	}
	children, err := d.ReadDir(-1)
	slices.SortFunc(children, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return children, err
}

// staysInside says that the link at p (relative to the repository) with this
// target leads to a place in the repository, by name.
func staysInside(p, target string) bool {
	return !filepath.IsAbs(target) && filepath.IsLocal(filepath.Join(filepath.Dir(filepath.FromSlash(p)), target))
}

func (c *includeCopy) staysBehind(p string) bool {
	if strings.EqualFold(path.Base(p), ".git") {
		return true
	}
	if c.secret != nil && c.secret(p) {
		c.report.secret(p)
		return true
	}
	return false
}

func (c *includeCopy) copy(p string, info fs.FileInfo) error {
	if err := c.ctx.Err(); err != nil {
		return fmt.Errorf("süre doldu ya da iptal edildi: %w", err)
	}
	if c.seen++; c.seen > maxIncludedEntries {
		return fmt.Errorf("%w (%d girdi)", errIncludeLimit, maxIncludedEntries)
	}
	switch {
	case info.IsDir():
		return c.dir(p, info)
	case info.Mode()&os.ModeSymlink != 0:
		return c.link(p)
	case info.Mode().IsRegular():
		return c.file(p, info)
	}
	return nil // a socket, a pipe, a device
}

func (c *includeCopy) dir(p string, info fs.FileInfo) error {
	if _, err := c.src.Lstat(path.Join(p, ".git")); err == nil {
		return nil // a repository of its own
	}
	if err := c.dst.Mkdir(p, info.Mode().Perm()|0o700); err == nil {
		c.made = append(c.made, p)
	} else if now, lerr := c.dst.Lstat(p); lerr != nil || !now.IsDir() {
		return err // a link or a file of the checkout is in the way
	}
	children, err := readDir(c.src, p, info)
	if err != nil {
		return err
	}
	for _, child := range children {
		rel := path.Join(p, child.Name())
		if c.staysBehind(rel) {
			continue
		}
		info, err := child.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue // gone since the listing
		}
		if err != nil {
			return err
		}
		if err := c.copy(rel, info); err != nil {
			return err
		}
	}
	return nil
}

// link copies a relative link that stays in the repository (node_modules/.bin, a
// linked workspace package): in the worktree it leads to the worktree's own
// file. Any other link would lead the worker out of its copy.
func (c *includeCopy) link(p string) error {
	target, err := c.src.Readlink(p)
	if err != nil {
		return err
	}
	if !staysInside(p, target) {
		return nil
	}
	if err := c.dst.Symlink(target, p); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil
		}
		return err
	}
	c.made, c.links = append(c.made, p), append(c.links, p)
	return nil
}

func (c *includeCopy) file(p string, info fs.FileInfo) error {
	if _, err := c.dst.Lstat(p); err == nil {
		return nil
	}
	in, err := c.src.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	if now, err := in.Stat(); err != nil || !os.SameFile(now, info) {
		return fmt.Errorf("%s kopyalanırken değişti", p)
	}
	dir, err := c.dst.Open(path.Dir(p))
	if err != nil {
		return err
	}
	cloned := cloneInto(in, dir, path.Base(p))
	dir.Close()
	if cloned {
		c.made = append(c.made, p)
		c.report.Files++
		return nil
	}
	out, err := c.dst.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	c.made = append(c.made, p)
	_, err = io.Copy(out, budgetReader{c, in})
	if err == nil {
		err = out.Chmod(info.Mode().Perm()) // the umask took some of it
	}
	if err := errors.Join(err, out.Close()); err != nil {
		return err
	}
	c.report.Files++
	return nil
}

// budgetReader stops a copy at the call's time and byte limits, also inside one
// large or growing file.
type budgetReader struct {
	c  *includeCopy
	in io.Reader
}

func (b budgetReader) Read(p []byte) (int, error) {
	if err := b.c.ctx.Err(); err != nil {
		return 0, fmt.Errorf("süre doldu ya da iptal edildi: %w", err)
	}
	n, err := b.in.Read(p)
	if b.c.bytes += int64(n); b.c.bytes > maxIncludedBytes {
		return 0, fmt.Errorf("%w (%d GB)", errIncludeLimit, maxIncludedBytes>>30)
	}
	return n, err
}

const (
	maxSameEntries = 2000
	maxSameBytes   = 64 << 20
)

// sameAsSource reports whether everything at rel in the worktree is also, byte
// for byte, in the source repository's tree: what CopyIncluded brought and
// nobody changed. Removing it loses nothing. Too much to compare says no.
func sameAsSource(repoDir, root, rel string) bool {
	src, err := os.OpenRoot(repoDir)
	if err != nil {
		return false
	}
	defer src.Close()
	dst, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dst.Close()
	entries, size := 0, int64(0)
	var same func(p string) bool
	same = func(p string) bool {
		if entries++; entries > maxSameEntries {
			return false
		}
		a, errA := src.Lstat(p)
		b, errB := dst.Lstat(p)
		if errA != nil || errB != nil || a.Mode().Type() != b.Mode().Type() {
			return false
		}
		switch {
		case b.IsDir():
			children, err := readDir(dst, p, nil)
			if err != nil {
				return false
			}
			for _, child := range children {
				if !same(path.Join(p, child.Name())) {
					return false
				}
			}
			return true
		case b.Mode()&os.ModeSymlink != 0:
			x, errX := src.Readlink(p)
			y, errY := dst.Readlink(p)
			return errX == nil && errY == nil && x == y
		case b.Mode().IsRegular():
			if size += b.Size(); a.Size() != b.Size() || a.Mode() != b.Mode() || size > maxSameBytes {
				return false
			}
			x, errX := src.ReadFile(p)
			y, errY := dst.ReadFile(p)
			return errX == nil && errY == nil && bytes.Equal(x, y)
		}
		return false
	}
	return same(strings.TrimSuffix(rel, "/"))
}
