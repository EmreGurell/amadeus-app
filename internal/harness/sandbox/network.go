package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"amadeus/internal/guardproxy"
)

// Network says what a caged command reaches on the internet (H5.2c). It means
// something only while the cage is on.
type Network string

const (
	// NetworkOpen: everything (the default).
	NetworkOpen Network = "open"
	// NetworkSites: the sites of the list, through the gateway's proxy.
	NetworkSites Network = "sites"
)

// NetworkSettingFileName is the file the choice and the person's own sites are
// kept in, next to SettingFileName and closed to the cage like it.
const NetworkSettingFileName = "sandbox-network.json"

// MaxSites bounds the person's own list.
const MaxSites = 500

var (
	ErrSitesFull = errors.New("liste dolu")
	errNetwork   = errors.New("sandbox network setting")
)

// DefaultSites are always on the list, each with everything below it: where the
// common tools get code and packages from. Not here, on purpose: hosts where
// anyone can open a store of their own under the same name
// (storage.googleapis.com, amazonaws.com).
var DefaultSites = []string{
	"bitbucket.org", "github.com", "githubusercontent.com", "gitlab.com",
	"registry.npmjs.org", "registry.yarnpkg.com", "nodejs.org",
	"pypi.org", "files.pythonhosted.org",
	"proxy.golang.org", "sum.golang.org", "go.dev", "golang.org",
	"crates.io", "static.rust-lang.org",
	"rubygems.org", "cdn.cocoapods.org",
	"repo.maven.apache.org", "repo1.maven.org", "plugins.gradle.org", "services.gradle.org",
	"formulae.brew.sh", "ghcr.io",
}

// NetworkSetting is the choice and the person's own sites.
type NetworkSetting struct {
	Network Network  `json:"network"`
	Sites   []string `json:"sites"`
}

func (s NetworkSetting) clone() NetworkSetting {
	s.Sites = append([]string{}, s.Sites...)
	return s
}

var (
	netMu      sync.RWMutex
	netSetting = NetworkSetting{Network: NetworkOpen}
)

// CurrentNetwork is the setting in force.
func CurrentNetwork() NetworkSetting {
	netMu.RLock()
	defer netMu.RUnlock()
	return netSetting.clone()
}

// SetNetwork puts a setting in force: the choice from the next command, the
// sites from the next connection.
func SetNetwork(s NetworkSetting) {
	if s.Network == "" {
		s.Network = NetworkOpen
	}
	netMu.Lock()
	netSetting = s.clone()
	netMu.Unlock()
}

// SiteAllowed reports whether a command limited to the list may reach host.
func SiteAllowed(host string) bool {
	netMu.RLock()
	defer netMu.RUnlock()
	return guardproxy.Under(host, DefaultSites) || guardproxy.Under(host, netSetting.Sites)
}

// WithSite is s with site (guardproxy.ParseSite's form) on the list or off it.
func (s NetworkSetting) WithSite(site string, allowed bool) (NetworkSetting, error) {
	next := s.clone()
	next.Sites = slices.DeleteFunc(next.Sites, func(one string) bool { return one == site })
	if allowed && !guardproxy.Under(site, DefaultSites) {
		if len(next.Sites) >= MaxSites {
			return s, ErrSitesFull
		}
		next.Sites = append(next.Sites, site)
		slices.Sort(next.Sites)
	}
	return next, nil
}

// LoadNetwork reads the saved setting; a missing file is the default. One that
// cannot be understood limits the commands to DefaultSites and is an error: a
// broken file must not open what the person closed.
func LoadNetwork(path string) (NetworkSetting, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return NetworkSetting{Network: NetworkOpen}, nil
	}
	closed := NetworkSetting{Network: NetworkSites}
	if err != nil {
		return closed, fmt.Errorf("%w: %w", errNetwork, err)
	}
	var s NetworkSetting
	if err := json.Unmarshal(data, &s); err != nil {
		return closed, fmt.Errorf("%w: %w", errNetwork, err)
	}
	if s.Network != NetworkOpen && s.Network != NetworkSites {
		return closed, fmt.Errorf("%w: unknown choice %q", errNetwork, s.Network)
	}
	for _, site := range s.Sites {
		if parsed, err := guardproxy.ParseSite(site); err != nil || parsed != site {
			return closed, fmt.Errorf("%w: %q is not a site", errNetwork, site)
		}
	}
	return s, nil
}

// SaveNetwork writes the setting whole, like SaveSetting.
func SaveNetwork(path string, s NetworkSetting) error {
	data, err := json.Marshal(s.clone())
	if err != nil {
		return err
	}
	return writeSetting(path, data)
}

// writeSetting writes the file atomically (a temporary file in the same
// directory, then a rename) with owner-only permissions.
func writeSetting(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".sandbox-setting-*")
	if err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // a no-op once renamed
	err = tmp.Chmod(0o600)
	if err == nil {
		_, err = tmp.Write(append(data, '\n'))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		return fmt.Errorf("sandbox setting: %w", err)
	}
	return nil
}
