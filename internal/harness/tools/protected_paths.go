package tools

// Protected paths (H5.1e): the one table of paths no agent tool may reach
// freely. The file tools (SecretPath, checkSecretPath, forbiddenAccessRoot)
// and the approval gate (Bash and Write/Edit) read the same rows. The table
// is code, not configuration.
//
// Three classes:
//
//   - secret: read and write are refused without a card in every mode. The
//     file tools refuse them with ErrSecretPath; the gate refuses a Bash
//     command that names one.
//   - protected: reading is free; a write opens a once-only card in every
//     mode, or - for Amadeus's own permission files and state (WriteDenied)
//     - is refused without a card.
//   - read_ask (K4): a read opens a once-only card in every mode (Read,
//     ReadMediaFile and a Bash command that may read the file; Grep leaves
//     the file out); a write is decided as any other write.
//
// Like the blocklist this is an accident preventer, not a sandbox: a program
// that opens a path it was not given on the command line is not seen.

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// userHomeDir is os.UserHomeDir ($HOME on Unix).
var userHomeDir = os.UserHomeDir

// PathClass is a protected path's class.
type PathClass string

const (
	// PathSecret: read and write refused without a card, every mode.
	PathSecret PathClass = "secret"
	// PathProtected: write asks once (or is refused, WriteDenied); read is free.
	PathProtected PathClass = "protected"
	// PathReadAsk: reading asks once in every mode (K4); writing is decided
	// as any other write.
	PathReadAsk PathClass = "read_ask"
)

// ProtectedPath is one row of the table.
type ProtectedPath struct {
	// ID names the row in refusals, cards and audit lines (protected:<id>).
	ID    string
	Class PathClass
	// Reason is the short Turkish reason shown with the refusal or card.
	Reason string
	// WriteDenied: a protected-class row whose write is refused without a
	// card rather than asked.
	WriteDenied bool

	// components: any path component equal to one of these (case folded on
	// every platform, as SecretPath always did).
	components []string
	// name: any path component for which it returns true.
	name func(component string) bool
	// leaf: the last path component only (a directory of that name is not
	// the row's: a virtualenv called .env is no environment file).
	leaf func(component string) bool
	// insideOnly: the row applies only inside the session root, never outside
	// it or when no root is known (the opposite of grantedOnly).
	insideOnly bool
	// home: paths relative to the home directory; the row covers each of
	// them and everything under it (boundary-aware, compared like every other
	// path of the package: case folded on darwin and windows).
	home []string
	// grantedOnly: the row applies only outside the session root (an
	// approval-opened root for the file tools), never inside it.
	grantedOnly bool
	// rootGuard: forbiddenAccessRoot refuses an access root overlapping one
	// of the home paths.
	rootGuard bool
	// rootOnly: the row only guards access roots; no path matches it.
	rootOnly bool
	// external: the paths are known only at run time (the gate's own files,
	// the harness state roots); the caller matches them.
	external bool
}

// protectedPaths is the table. Secret rows come first: a path that falls
// under both classes is secret.
var protectedPaths = []ProtectedPath{
	// ---- secret: carried over unchanged from secret_path.go and
	// forbiddenAccessRoot ----
	{ID: "ssh", Class: PathSecret, Reason: "SSH anahtarları ve yapılandırması", components: []string{".ssh"}, home: []string{".ssh"}, rootGuard: true},
	{ID: "aws", Class: PathSecret, Reason: "AWS kimlik bilgileri", components: []string{".aws"}, home: []string{".aws"}, rootGuard: true},
	{ID: "gnupg", Class: PathSecret, Reason: "GnuPG anahtarları", components: []string{".gnupg"}, home: []string{".gnupg"}, rootGuard: true},
	{ID: "secrets", Class: PathSecret, Reason: "gizli bilgi dizini", components: []string{".secrets"}, home: []string{".secrets"}, rootGuard: true},
	{ID: "private-key", Class: PathSecret, Reason: "özel SSH anahtarı", name: privateKeyName},
	{ID: "amadeus-secrets", Class: PathSecret, Reason: "Amadeus gizli bilgileri", home: []string{".amadeus/secrets"}, rootGuard: true},
	{ID: "library", Class: PathSecret, Reason: "macOS kullanıcı kitaplığı (yalnız erişim kökü olarak)", home: []string{"Library"}, rootGuard: true, rootOnly: true},
	// ---- secret: new in H5.1e, anchored at home ----
	{ID: "kube", Class: PathSecret, Reason: "Kubernetes kimlik bilgileri", home: []string{".kube"}},
	{ID: "docker-config", Class: PathSecret, Reason: "Docker kayıt kimlik bilgileri", home: []string{".docker/config.json"}},
	{ID: "gh-config", Class: PathSecret, Reason: "GitHub CLI token'ı", home: []string{".config/gh"}},
	{ID: "gcloud-config", Class: PathSecret, Reason: "Google Cloud kimlik bilgileri", home: []string{".config/gcloud"}},
	{ID: "netrc", Class: PathSecret, Reason: "ağ parolaları (.netrc)", home: []string{".netrc"}},
	{ID: "git-credentials", Class: PathSecret, Reason: "git parolaları", home: []string{".git-credentials"}},
	{ID: "pypirc", Class: PathSecret, Reason: "PyPI token'ı", home: []string{".pypirc"}},
	// Carried over: the project secret names (.env*, .npmrc, *.pem, *.key,
	// credentials*…), only outside the session root. After the home rows so
	// ~/.netrc is named netrc rather than this.
	{ID: "project-secret", Class: PathSecret, Reason: "ortam ve kimlik dosyası (çalışma dizini dışında)", name: secretFileName, grantedOnly: true},
	// ---- read_ask: reading asks once (K4) ----
	// The environment files the row above leaves free inside the root. After
	// it, so outside the root project-secret still decides.
	{ID: "project-env", Class: PathReadAsk, Reason: "çalışma dizinindeki ortam dosyası okunacak (API anahtarı ve parola içerebilir)", leaf: EnvFileName, insideOnly: true},
	// ---- protected: write asks once ----
	{ID: "git", Class: PathProtected, Reason: "git dizini (hook ve yapılandırma kod çalıştırır)", components: []string{".git"}},
	{ID: "shell-rc", Class: PathProtected, Reason: "kabuk başlangıç dosyası (her yeni kabukta çalışır)",
		home: []string{".zshrc", ".zshenv", ".zprofile", ".bashrc", ".bash_profile", ".profile"}},
	{ID: "gitconfig", Class: PathProtected, Reason: "genel git yapılandırması (komut çalıştırabilir)", home: []string{".gitconfig"}},
	{ID: "agent-config", Class: PathProtected, Reason: "ajan CLI ayarları ve izinleri", components: []string{".claude", ".codex", ".gemini"}},
	{ID: "mcp-json", Class: PathProtected, Reason: "MCP sunucu tanımları (program çalıştırır)", components: []string{".mcp.json"}},
	// ---- protected: write refused (Amadeus's own) ----
	{ID: "amadeus-permissions", Class: PathProtected, WriteDenied: true, Reason: "Amadeus'un izin dosyası (allowlist, kurallar, onay kaydı)", external: true},
	{ID: "harness-state", Class: PathProtected, WriteDenied: true, Reason: "harness durum dizini", external: true},
}

// ProtectedPaths returns a copy of the table, in order.
func ProtectedPaths() []ProtectedPath {
	return append([]ProtectedPath(nil), protectedPaths...)
}

// ProtectedPathByID returns the row named id.
func ProtectedPathByID(id string) (ProtectedPath, bool) {
	for _, r := range protectedPaths {
		if r.ID == id {
			return r, true
		}
	}
	return ProtectedPath{}, false
}

// PathContext is what ProtectedPathFor compares a path against.
type PathContext struct {
	// Homes are the spellings of the home directory (as given and resolved).
	// Empty: no home row matches.
	Homes []string
	// Roots are the spellings of the session root. A path inside none of them
	// is "granted" (the project secret names apply); with no root every path
	// is.
	Roots []string
}

func (c PathContext) granted(path string) bool {
	for _, r := range c.Roots {
		if r != "" && pathWithinRoot(r, path) {
			return false
		}
	}
	return true
}

// ProtectedPathFor returns the first row path (absolute, cleaned here)
// falls under for a read, secret rows first: ProtectedPathForAccess with
// write false.
func ProtectedPathFor(path string, ctx PathContext) (ProtectedPath, bool) {
	return ProtectedPathForAccess(path, ctx, false)
}

// ProtectedPathForAccess returns the first row path (absolute, cleaned here)
// falls under for the access, secret rows first. A write skips the read_ask
// rows, which say nothing about writing: .git/.env written is the git row's,
// read it is project-env's. Rows known only at run time (external) and
// access-root guards (rootOnly) never match here.
func ProtectedPathForAccess(path string, ctx PathContext, write bool) (ProtectedPath, bool) {
	path = filepath.Clean(path)
	parts := strings.Split(path, string(filepath.Separator))
	var granted, grantedKnown bool
	for _, r := range protectedPaths {
		if r.external || r.rootOnly || (write && r.Class == PathReadAsk) {
			continue
		}
		if r.grantedOnly || r.insideOnly {
			if !grantedKnown {
				granted, grantedKnown = ctx.granted(path), true
			}
			if r.grantedOnly && !granted || r.insideOnly && granted {
				continue
			}
		}
		if r.matchesComponents(parts) || r.matchesHome(path, ctx.Homes) ||
			r.leaf != nil && r.leaf(parts[len(parts)-1]) {
			return r, true
		}
	}
	return ProtectedPath{}, false
}

// envExamples are the environment file names that hold no secret by
// convention: templates checked into the repository.
var envExamples = []string{".env.example", ".env.sample", ".env.template", ".env.dist", ".env.defaults"}

// EnvFileName reports whether name is an environment file (.env, .env.*)
// other than a template (envExamples), letter case folded (K4, row
// project-env). Trailing blanks and dots are trimmed first: Windows opens
// ".env. " as .env, and asking once too often is harmless.
func EnvFileName(name string) bool {
	name = strings.TrimRight(name, " .")
	for _, example := range envExamples {
		if strings.EqualFold(name, example) {
			return false
		}
	}
	return strings.EqualFold(name, ".env") || foldPrefix(name, ".env.")
}

// readAskPath reports whether a file tool reading path - as named (alias)
// and as resolved (real) - reaches a read_ask row: an environment file inside
// the Workdir's root. Grep, which opens no card, leaves such a file out.
func (w *Workdir) readAskPath(alias, real string) bool {
	ctx := PathContext{Roots: []string{w.root}}
	for _, p := range []string{alias, real} {
		if row, ok := ProtectedPathFor(p, ctx); ok && row.Class == PathReadAsk {
			return true
		}
	}
	return false
}

func (r ProtectedPath) matchesComponents(parts []string) bool {
	if len(r.components) == 0 && r.name == nil {
		return false
	}
	for _, part := range parts {
		if r.matchesName(part) {
			return true
		}
	}
	return false
}

func (r ProtectedPath) matchesName(part string) bool {
	for _, c := range r.components {
		if strings.EqualFold(part, c) {
			return true
		}
	}
	return r.name != nil && r.name(part)
}

func (r ProtectedPath) matchesHome(path string, homes []string) bool {
	for _, h := range homes {
		if h == "" {
			continue
		}
		for _, rel := range r.home {
			if pathWithinRoot(filepath.Join(h, filepath.FromSlash(rel)), path) {
				return true
			}
		}
	}
	return false
}

// privateKeyPrefixes start the names of SSH key files; privateKeyName and the
// Bash sandbox's profile (exec_sandbox.go) both read this one list.
var privateKeyPrefixes = []string{"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"}

// privateKeyName is an SSH private key file name (id_rsa, id_ed25519…, not
// the .pub half).
func privateKeyName(name string) bool {
	for _, prefix := range privateKeyPrefixes {
		if foldPrefix(name, prefix) && !foldSuffix(name, ".pub") {
			return true
		}
	}
	return false
}

// secretComponent reports whether one path component is a secret by name
// alone (SecretPath): the component rows, and the project secret names when
// granted.
func secretComponent(part string, granted bool) bool {
	for _, r := range protectedPaths {
		if r.Class != PathSecret || r.rootOnly || r.external || (r.grantedOnly && !granted) {
			continue
		}
		if r.matchesName(part) {
			return true
		}
	}
	return false
}

// homeSecretPath reports whether path lies under a secret row anchored at
// home (~/.kube, ~/.netrc, ~/.amadeus/secrets…), with home as the process
// sees it now, as given and resolved.
func homeSecretPath(path string) bool {
	homes := HomeSpellings()
	if len(homes) == 0 {
		return false
	}
	path = filepath.Clean(path)
	for _, r := range protectedPaths {
		if r.Class == PathSecret && !r.rootOnly && !r.external && r.matchesHome(path, homes) {
			return true
		}
	}
	return false
}

// rootGuardHomePaths are the home-relative paths an access root may not
// overlap (forbiddenAccessRoot), in table order.
func rootGuardHomePaths() []string {
	var out []string
	for _, r := range protectedPaths {
		if r.rootGuard {
			out = append(out, r.home...)
		}
	}
	return out
}

// homeResolved caches the resolved spelling of each home directory seen, so
// a check costs no file system call once home is known.
var homeResolved sync.Map // string -> string

// HomeSpellings is the home directory ($HOME, os.UserHomeDir) as given and,
// when it differs, symlink-resolved. Empty when there is no home.
func HomeSpellings() []string {
	home, err := userHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(home) {
		return nil
	}
	home = filepath.Clean(home)
	real, ok := homeResolved.Load(home)
	if !ok {
		resolved, err := filepath.EvalSymlinks(home)
		if err != nil {
			return []string{home}
		}
		real, _ = homeResolved.LoadOrStore(home, resolved)
	}
	if r := real.(string); r != home {
		return []string{home, r}
	}
	return []string{home}
}
