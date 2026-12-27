// Package vaultconfig holds the gateway's connection to a single vault git
// repo. Nothing about which repo is hardcoded - it arrives at runtime from
// the dashboard backend's repo picker (POST /v1/config/vault) and is
// persisted so a gateway restart doesn't lose it.
package vaultconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Config is the vault repo the gateway is connected to.
type Config struct {
	RepoURL    string `json:"repo_url"`
	OAuthToken string `json:"oauth_token"`
}

// Store persists Config to a single 0600 JSON file - the same pattern used
// for the GitHub OAuth client secret and the dashboard's token store.
type Store struct {
	path string
}

// NewStore returns a Store backed by path (created on first Save).
func NewStore(path string) *Store {
	return &Store{path: path}
}

// Save writes cfg, creating the parent directory if needed.
func (s *Store) Save(cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("vaultconfig: mkdir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("vaultconfig: marshal: %w", err)
	}
	if err := os.WriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("vaultconfig: write: %w", err)
	}
	return nil
}

// Load reads the persisted Config, or (nil, nil) if none has been saved yet.
func (s *Store) Load() (*Config, error) {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vaultconfig: read: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("vaultconfig: unmarshal: %w", err)
	}
	return &cfg, nil
}
