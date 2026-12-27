package chatresume

import (
	"errors"
	"io/fs"
	"os"
)

// ErrorClass is a short, fixed name for err, for a log line: never the
// error's text, which may carry a path (an *fs.PathError of the intents'
// directory), a chat id or a recipe. Empty for nil.
func ErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrClosed):
		return "closed"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrRevision):
		return "revision"
	case errors.Is(err, ErrFinal):
		return "final"
	case errors.Is(err, ErrFiring):
		return "firing"
	case errors.Is(err, ErrUntrustedSource):
		return "untrusted_source"
	case errors.Is(err, ErrTooSoon):
		return "too_soon"
	case errors.Is(err, ErrTooFar):
		return "too_far"
	case errors.Is(err, ErrRecipeTooLarge):
		return "recipe_too_large"
	case errors.Is(err, ErrInvalid):
		return "invalid"
	case errors.Is(err, ErrUnreadableRecord):
		return "unreadable_record"
	case errors.Is(err, ErrAlreadyUsed):
		return "already_used"
	case errors.Is(err, ErrObsolete):
		return "obsolete"
	case errors.Is(err, ErrStarted):
		return "started"
	case errors.Is(err, errTransition):
		return "transition"
	case errors.Is(err, fs.ErrPermission):
		return "fs_permission"
	case errors.Is(err, fs.ErrNotExist):
		return "fs_not_exist"
	case errors.Is(err, fs.ErrExist):
		return "fs_exist"
	}
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	switch {
	case errors.As(err, &pathErr), errors.As(err, &linkErr), errors.As(err, &syscallErr):
		return "fs"
	}
	return "other"
}
