package httpapi

import (
	"amadeus/internal/browser"
	"amadeus/internal/harness/engine"
	"amadeus/internal/harness/tools"
)

// EnableBrowser turns the Browser tool on (the gateway's -browser, H9.1a). dir
// is the managed directory with the browser, which always runs in its cage
// whatever -bash-sandbox says. Called once at start, before any turn is built.
func (d *HarnessDeps) EnableBrowser(dir string) {
	if d == nil || d.Engine == nil {
		return
	}
	d.Engine.Browser = &engine.BrowserDeps{Dir: dir, Service: browser.New(browser.Config{
		Dir: dir, Cage: tools.BrowserCagePolicy, BlockedIP: tools.BlockedIP, LoginKey: browser.LoginKey(dir),
	})}
}

// StopBrowser ends the browser with its process group (the gateway's
// shutdown). A no-op when it is off.
func StopBrowser(d *HarnessDeps) {
	if d != nil && d.Engine != nil && d.Engine.Browser != nil && d.Engine.Browser.Service != nil {
		d.Engine.Browser.Service.Close()
	}
}
