package approval

import (
	"path/filepath"
	"strings"
)

// bashPlan is what the permission check concludes about one Bash command
// (H5.1b): the signatures of the programs and actions it runs, and whether a
// standing permission may cover it at all.
type bashPlan struct {
	// signatures holds one signature body ("go test") per command that runs,
	// in order: every command of a chain or pipeline, the inner command of
	// a wrapper, the commands of a `-c` script. For a command that cannot be
	// proven (once), they only label the card.
	signatures []string
	// argvs runs parallel to signatures: the exact words (wrappers opened,
	// quotes removed) of the command each signature stands for, nil where the
	// signature is only a label. Allow rules (H5.1c) are matched on these.
	argvs [][]string
	// once: no session or standing permission applies, and "always" is not
	// offered. why is the first reason found.
	once bool
	why  string
	// texts and reasons run parallel to signatures (K2): the command each
	// signature stands for as written, and why that command alone is
	// once-only ("" when it is not). global is a reason that holds for the
	// whole call (the workdir argument out of scope); every part is then
	// once-only for it.
	texts   []string
	reasons []string
	global  string
}

// planBash plans command, run in dir (Bash's workdir argument, "" for the
// session root) under the session root root. An empty root is an unknown
// scope: then any cd, pushd, popd or workdir makes the call once-only.
//
// A standing permission applies only to a command that can be proven
// (decision 6, provableChain): plain words, and only simple commands joined
// by && || ; or | (no newline, as before). Each command is then reduced to the program it
// really runs: transparent wrappers are opened, a `bash -c '<plain text>'`
// script is parsed again, and a program whose call cannot be covered by a
// permission (privilege, re-interpreters, rm and friends, options that change
// the target) makes the whole call once-only. All signatures still have to be
// permitted (Gate.permitted).
func planBash(command, dir, root string) bashPlan {
	p := &bashPlanner{root: root}
	commands, ok := provableChain(command)
	if !ok {
		p.unprovable(command, dir, root)
		return p.plan
	}
	if root != "" {
		p.state, p.scoped = bashStart(root, dir)
		if !p.scoped && dir != "" {
			p.onceFor("çalışma dizini kapsam dışında")
		}
	} else if dir != "" {
		p.onceFor("çalışma dizini: kapsam bilinmiyor")
	}
	p.plan.global = p.plan.why
	for _, c := range commands {
		p.text = c.text
		p.run(c.words, 0, c.pipeline)
	}
	return p.plan
}

// unprovableWhy is the reason a command the parser cannot prove is once-only.
const unprovableWhy = "kanıtlanamayan kabuk biçimi"

// unprovable plans a command that is not a provable chain: the whole call is
// once-only and the signatures only label the card (labelSignatures, as
// before). For the card's parts (K2) each piece is judged alone: one that is
// a provable command by itself keeps its own reason (or none), any other
// piece is once-only as unprovable.
func (p *bashPlanner) unprovable(command, dir, root string) {
	p.plan.signatures = labelSignatures(command)
	p.onceFor(unprovableWhy)
	segments := splitSegments(command)
	if len(segments) != len(p.plan.signatures) {
		p.plan.global = unprovableWhy
		return
	}
	for _, seg := range segments {
		p.plan.argvs = append(p.plan.argvs, nil)
		p.plan.texts = append(p.plan.texts, seg)
		why := unprovableWhy
		if commands, ok := provableChain(seg); ok && len(commands) == 1 {
			alone := planBash(seg, dir, root)
			why = alone.why
		}
		p.plan.reasons = append(p.plan.reasons, why)
	}
}

// bashSignatures are the signature bodies of command, for the card and the
// grants (Classify). They do not depend on where the command runs.
func bashSignatures(command string) []string {
	return planBash(command, "", "").signatures
}

type bashPlanner struct {
	plan   bashPlan
	root   string
	scoped bool    // state is known
	state  cdState // where the shell stands
	// text is the command being planned as written; local is the first
	// reason found while planning the current command (run), for its parts.
	text  string
	local string
}

func (p *bashPlanner) onceFor(why string) {
	if !p.plan.once {
		p.plan.once, p.plan.why = true, why
	}
	if p.local == "" {
		p.local = why
	}
}

func (p *bashPlanner) add(signature string) {
	p.addCommand(signature, nil)
}

// addCommand adds the signature of a command whose words are exactly args.
func (p *bashPlanner) addCommand(signature string, args []string) {
	p.plan.signatures = append(p.plan.signatures, signature)
	p.plan.argvs = append(p.plan.argvs, args)
	p.plan.texts = append(p.plan.texts, p.text)
	p.plan.reasons = append(p.plan.reasons, "")
}

// run plans one command whose words are known exactly. A reason found while
// planning it marks the parts it added that a nested run did not mark
// already (K2).
func (p *bashPlanner) run(args []string, depth int, pipeline bool) {
	start, outer := len(p.plan.signatures), p.local
	p.local = ""
	defer func() {
		if p.local != "" {
			for i := start; i < len(p.plan.reasons); i++ {
				if p.plan.reasons[i] == "" {
					p.plan.reasons[i] = p.local
				}
			}
		}
		p.local = outer
	}()
	p.runCommand(args, depth, pipeline)
}

func (p *bashPlanner) runCommand(args []string, depth int, pipeline bool) {
	if depth > maxUnwrap {
		p.add(defaultSignature(args))
		p.onceFor("sarmalayıcı derinliği aşıldı")
		return
	}
	name := args[0]
	if name == "" || strings.ContainsAny(name, " \t") {
		// A quoted name with a blank in it (`'go test'`) would sign as the
		// program and verb it is not: Bash:go test.
		p.add(defaultSignature(args))
		p.onceFor("program adı boşluk içeriyor")
		return
	}
	if strings.Contains(name, "/") {
		// A path keeps its own signature, as before; it never borrows the
		// bare name's grant. A path to a program the tables know is not
		// opened: once-only.
		p.add(defaultSignature(args))
		if base := filepath.Base(name); knownProgram(base) {
			p.onceFor("yolla çağrılan " + base)
		}
		if p.scoped {
			if real, ok := symlinkedProgram(name, p.state.physical); ok {
				p.onceFor(name + ": symlink, " + real + " çalıştırır")
			}
		}
		return
	}
	if w := wrapperFor(name); w != nil {
		i, why := w.inner(args)
		switch {
		case why != "":
			p.add(defaultSignature(args))
			p.onceFor(why)
		case i >= len(args):
			p.add(defaultSignature(args))
		default:
			p.run(args[i:], depth+1, pipeline)
		}
		return
	}
	if isPrivilege(name) {
		p.onceFor(name + ": yetki yükseltir")
		i := privilegeInner(args)
		if i < 0 || depth+1 > maxUnwrap {
			p.add(name)
			return
		}
		// The form before H5.1b: the program behind the name (`sudo rm`),
		// after its options and wrappers.
		inner := &bashPlanner{}
		inner.run(args[i:], depth+1, pipeline)
		for _, s := range inner.plan.signatures {
			program, _, _ := strings.Cut(s, " ")
			p.add(name + " " + program)
		}
		return
	}
	if isShell(name) {
		if reparsedShells[name] && len(args) == 3 && args[1] == "-c" && depth+1 <= maxUnwrap {
			if commands, ok := provableChain(args[2]); ok {
				// The script runs in a new shell: its cd does not reach
				// the commands after it.
				// The card names a part as written: the bash -c command.
				saved, scoped := p.state, p.scoped
				for _, c := range commands {
					p.run(c.words, depth+1, pipeline || c.pipeline)
				}
				p.state, p.scoped = saved, scoped
				return
			}
		}
		p.add(defaultSignature(args))
		p.onceFor(name + ": kabuk (yalnız düz metin tek -c açılır)")
		return
	}
	if rule, ok := reinterprets(args); ok {
		p.add(defaultSignature(args))
		p.onceFor(rule + ": başka komut ya da kod çalıştırır")
		return
	}
	if noStanding(name) {
		p.add(defaultSignature(args))
		p.onceFor(name + ": kalıcı izne dönüşemez")
		return
	}
	switch name {
	case "cd", "pushd", "popd":
		p.addCommand(defaultSignature(args), args)
		p.changeDirectory(args, pipeline)
		return
	}
	scan := scanOptions(args)
	if scan.once != "" {
		p.onceFor(scan.once)
	}
	p.addCommand(signatureAt(args, scan.sub), args)
}

// changeDirectory follows a cd (N11): a literal target that stays inside the
// session's write scope under both the logical and the physical reading is
// as before; anything else is once-only.
func (p *bashPlanner) changeDirectory(args []string, pipeline bool) {
	switch {
	case !p.scoped:
		p.onceFor(args[0] + ": kapsam bilinmiyor")
	case pipeline:
		p.onceFor(args[0] + " boru hattında")
	case args[0] == "popd":
		p.onceFor("popd: hedef yığından gelir")
	case len(args) != 2 || args[1] == "" || strings.HasPrefix(args[1], "-") || strings.HasPrefix(args[1], "+"):
		p.onceFor(args[0] + ": hedef düz bir dizin değil")
	default:
		next, ok := cdTo(p.state, args[1], p.root)
		if !ok {
			p.onceFor(args[0] + " " + args[1] + ": kapsam dışına çıkıyor")
			return
		}
		p.state = next
	}
}

// knownProgram reports whether a table has a row for name: called by path,
// such a program is once-only rather than opened.
func knownProgram(name string) bool {
	return wrapperFor(name) != nil || isPrivilege(name) || isShell(name) || noStanding(name) ||
		optionTableFor(name) != nil || reinterpreterName(name)
}

// symlinkedProgram resolves a program named by path (name holds a /) from
// dir, the directory the shell stands in, with filepath.EvalSymlinks (the
// file is never read). It reports the program the path really is when that is
// a program the tables know under another last component: `./clean` linked to
// /bin/rm is rm. A path that does not exist or does not resolve keeps the
// earlier decision. A bare name looked up in PATH is not resolved.
func symlinkedProgram(name, dir string) (string, bool) {
	path := shellPath(name)
	if !filepath.IsAbs(path) {
		if dir == "" {
			return "", false
		}
		path = filepath.Join(dir, path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false
	}
	base := filepath.Base(real)
	if base == filepath.Base(name) || !knownProgram(base) {
		return "", false
	}
	return base, true
}

// defaultSignature is the signature rule before H5.1b on exact words: the
// program, and the second word when it looks like a verb.
func defaultSignature(args []string) string {
	return signatureAt(args, legacySub(args))
}

func signatureAt(args []string, sub int) string {
	if sub < 0 || sub >= len(args) {
		return args[0]
	}
	return args[0] + " " + args[sub]
}
