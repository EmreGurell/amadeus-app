package router

import (
	"errors"
	"fmt"
	"strings"
)

// ErrUnsafeCodexArgs marks CLI arguments that cannot be used with the
// Amadeus approval bridge.
var ErrUnsafeCodexArgs = errors.New("router: Codex option is incompatible with the approval bridge")

// NormalizeCodexCLIArgs keeps only Codex options the router itself emits for
// model selection, reasoning effort, and fast service tier. Bridge-owned
// options are carried separately and are never accepted from an agent.
func NormalizeCodexCLIArgs(args []string) ([]string, error) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag, inlineValue, hasInlineValue := strings.Cut(arg, "=")
		switch flag {
		case "--model", "-m":
			value := inlineValue
			if !hasInlineValue {
				if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
					return nil, fmt.Errorf("%w: missing model value", ErrUnsafeCodexArgs)
				}
				i++
				value = args[i]
			}
			if value == "" || strings.HasPrefix(value, "-") {
				return nil, fmt.Errorf("%w: invalid model value", ErrUnsafeCodexArgs)
			}
			if hasInlineValue {
				out = append(out, flag+"="+value)
			} else {
				out = append(out, flag, value)
			}
		case "-c":
			value := inlineValue
			if !hasInlineValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("%w: missing config override", ErrUnsafeCodexArgs)
				}
				i++
				value = args[i]
			}
			if !safeCodexOverride(value) {
				return nil, fmt.Errorf("%w: %q", ErrUnsafeCodexArgs, value)
			}
			if hasInlineValue {
				out = append(out, "-c="+value)
			} else {
				out = append(out, "-c", value)
			}
		default:
			return nil, fmt.Errorf("%w: %q", ErrUnsafeCodexArgs, arg)
		}
	}
	return out, nil
}

func safeCodexOverride(value string) bool {
	key, setting, ok := strings.Cut(value, "=")
	if !ok || setting == "" {
		return false
	}
	switch key {
	case "model_reasoning_effort":
		return IsAllowedEffort("codex", setting)
	case "service_tier":
		return setting == "priority"
	default:
		return false
	}
}
