package guardproxy

import (
	"errors"
	"net"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// ErrBadSite: what the person typed is not a site.
var ErrBadSite = errors.New("geçerli bir site yaz, örneğin ornek.com")

const maxSiteInput = 8 << 10

// ParseSite is what the person typed (a host or an address) as a rule: the
// host in ASCII, without a leading www. All of com.tr is refused.
func ParseSite(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxSiteInput {
		return "", ErrBadSite
	}
	host := HostKey(u.Hostname())
	if net.ParseIP(host) != nil {
		return host, nil
	}
	host, err = idna.Lookup.ToASCII(host)
	host = strings.TrimPrefix(host, "www.")
	if err != nil || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") {
		return "", ErrBadSite
	}
	if suffix, icann := publicsuffix.PublicSuffix(host); icann && suffix == host { // all of com.tr
		return "", ErrBadSite
	}
	return host, nil
}

// Under reports whether host is one of the sites or below one.
func Under(host string, sites []string) bool {
	host = HostKey(host)
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = HostKey(ascii)
	}
	for _, site := range sites {
		if host == site || strings.HasSuffix(host, "."+site) {
			return true
		}
	}
	return false
}

// ShownSite is a site as people write it.
func ShownSite(site string) string {
	if name, err := idna.Display.ToUnicode(site); err == nil {
		return name
	}
	return site
}
