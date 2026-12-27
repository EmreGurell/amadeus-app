package router

import (
	"encoding/json"
	"fmt"

	"amadeus/internal/accounts"
)

var reasoningEfforts = map[string]map[string]struct{}{
	"claude":      {"low": {}, "medium": {}, "high": {}, "xhigh": {}, "max": {}},
	"codex":       {"low": {}, "minimal": {}, "medium": {}, "high": {}, "xhigh": {}, "max": {}, "ultra": {}},
	"antigravity": {"minimal": {}, "low": {}, "medium": {}, "high": {}, "xhigh": {}, "max": {}},
}

func IsAllowedEffort(brand, effort string) bool {
	_, ok := reasoningEfforts[brand][effort]
	return ok
}

func applyTargetArgs(brand string, args []string, model, effort string, fast bool) ([]string, error) {
	if model != "" {
		switch brand {
		case "claude", "antigravity":
			args = append(args, "--model", model)
		case "codex":
			args = append(args, "-m", model)
		case "ollama":
			// Ollama takes the selected model from accounts.Account.Model.
		default:
			return nil, fmt.Errorf("router: %s model seçimini desteklemiyor", brand)
		}
	}
	if effort != "" {
		if !IsAllowedEffort(brand, effort) {
			return nil, fmt.Errorf("router: bu marka için efor seçimi geçersiz")
		}
		if brand == "claude" || brand == "antigravity" {
			args = append(args, "--effort", effort)
		} else {
			args = append(args, "-c", "model_reasoning_effort="+effort)
		}
	}
	if fast {
		switch brand {
		case "claude":
			settings, err := json.Marshal(map[string]bool{"fastMode": true})
			if err != nil {
				return nil, fmt.Errorf("router: Claude fast settings could not be encoded: %w", err)
			}
			args = append(args, "--settings", string(settings))
		case "codex":
			args = append(args, "-c", "service_tier=priority")
		default:
			return nil, fmt.Errorf("router: bu marka fast modunu desteklemiyor")
		}
	}
	return args, nil
}

func validateRequestedAccount(pool *accounts.Table, brand, accountID string) error {
	if accountID == "" {
		return nil
	}
	account, ok := pool.Resolve(accountID)
	switch {
	case !ok:
		return fmt.Errorf("%w: account %q does not exist", ErrInvalidAccount, accountID)
	case !account.Active:
		return fmt.Errorf("%w: account %q is inactive", ErrInvalidAccount, accountID)
	case account.Brand != brand:
		return fmt.Errorf("%w: account %q belongs to brand %q, not %q", ErrInvalidAccount, accountID, account.Brand, brand)
	default:
		return nil
	}
}
