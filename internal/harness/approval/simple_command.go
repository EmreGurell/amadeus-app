package approval

import "unicode"

// IsSimpleCommand reports whether command is safe to match against a standing
// bash permission. This is deliberately an allowlist: unknown syntax asks the
// user again instead of gaining the authority of a previously approved
// signature.
//
// Single and double quotes are only grouping characters here. Their contents
// use the same conservative allowlist, because distinguishing which shell
// expansions remain active in which quote style is not this check's job. In
// particular, '$' and backticks are rejected in both.
func IsSimpleCommand(command string) bool {
	commands, ok := provableChain(command)
	return ok && len(commands) == 1
}

func isSimpleTokenRune(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
		return true
	}
	switch r {
	case '-', '_', '.', '/', ':', '=', ',', '+', '%', '@':
		return true
	default:
		return false
	}
}

// IsSimpleChain reports whether command is a sequence of simple commands joined
// only by &&, ||, ; or |, so a standing permission can cover it.
//
// A chain adds no authority of its own: Classify already gives every segment
// its own signature and the gate permits the call only if ALL of them are
// permitted, exactly as if each command ran alone. What a chain must not hide
// is shell syntax, so every command still has to be simple (no substitution,
// globs, variables, assignments or comments, and no redirection but `2>&1`
// and the /dev/null forms, harmlessRedirect). Anything that would change how
// the chain runs is refused outright instead of being split:
//   - a background & and |&;
//   - an empty segment (leading, trailing or doubled operator);
//   - a compound statement (subshell, group, if/for/while/case, function);
//   - any whitespace but space and tab, so never a newline.
//
// Being simple is necessary, not sufficient: planBash also refuses a
// standing permission to wrappers, re-interpreters and the like.
func IsSimpleChain(command string) bool {
	_, ok := provableChain(command)
	return ok
}

// provableChain returns the commands of command when it is a simple chain
// (IsSimpleChain), the shape a standing permission can be checked against.
func provableChain(command string) ([]chainCommand, bool) {
	for _, r := range command {
		if unicode.IsSpace(r) && r != ' ' && r != '\t' {
			return nil, false
		}
	}
	return simpleChain(command)
}
