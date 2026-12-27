package computer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"amadeus/internal/envfilter"
)

// Reply is one answer of the driver.
type Reply struct {
	Refused string // the driver's own code for a refusal; "" when it did it
	Text    string
	Data    json.RawMessage
	Image   []byte
	Mime    string
}

// Driver is the program that reads and presses windows.
type Driver interface {
	Call(ctx context.Context, tool string, args map[string]any) (Reply, error)
	Close()
}

// The person gives CuaDriver the two macOS permissions; they stay with its
// maker's signature and never become the gateway's.
const personsDriver = "/Applications/CuaDriver.app"

// driverApps are where CuaDriver may be: a copy of our own, which stays at the
// version measured when the person's updates itself, then the person's.
func driverApps() []string {
	apps := []string{personsDriver}
	if home, err := os.UserHomeDir(); err == nil {
		apps = append([]string{filepath.Join(home, ".amadeus", "drivers", "CuaDriver.app")}, apps...)
	}
	return apps
}

// The versions whose answers were measured; another says them otherwise, so it
// is refused by name. 0.23 gave every click at a point to the app twice.
const driverVersion = "0.86."

// driverSigned is the signature the program must carry: its maker's.
const driverSigned = `=anchor apple generic and identifier "com.trycua.driver" and certificate leaf[subject.OU] = "YCK386LBJ7"`

// driverTools are all the driver may do for us. launch_app is not among them:
// the manifest does not keep it to its apps (measured on 0.23.2, it started
// one that was not listed).
var driverTools = []string{"check_permissions", "list_windows", "get_window_state", "click", "set_value", "press_key", "scroll", "invoke_menu", "end_session"}

type cua struct {
	run, socket string
	session     *mcp.ClientSession
	cancel      context.CancelFunc
}

func driverEnv(home string) []string {
	return []string{"HOME=" + home, "PATH=/usr/bin:/bin", "LANG=en_US.UTF-8", "CUA_DRIVER_RS_TELEMETRY_ENABLED=false", "DO_NOT_TRACK=1", "CUA_DRIVER_RS_UPDATE_CHECK=false"}
}

func driverProgram(app string) string {
	return filepath.Join(app, "Contents", "MacOS", "cua-driver")
}

// CheckDriver is why the driver cannot be used; nil when it can.
func CheckDriver(ctx context.Context) error {
	_, err := findDriver(ctx, driverApps())
	return err
}

// findDriver is the first of apps that can be used, or why none can.
func findDriver(ctx context.Context, apps []string) (string, error) {
	why := ErrNotInstalled
	for _, app := range apps {
		out, err := system(ctx, "/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", filepath.Join(app, "Contents", "Info.plist"))
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(string(out)); !strings.HasPrefix(v, driverVersion) {
			why = fmt.Errorf("%w (kurulu: %.20s, beklenen: %sx)", ErrVersion, v, driverVersion)
			continue
		}
		if _, err := system(ctx, "/usr/bin/codesign", "--verify", "-R", driverSigned, app); err != nil {
			return "", ErrSignature // not passed over: something changed it
		}
		return app, nil
	}
	return "", why
}

// StartDriver runs a driver of the gateway's own beside any the person has: its
// own socket and home, no telemetry, no pointer drawn on the screen, and a
// manifest that names the apps it may touch. It is started by the system's
// open, so macOS asks its permissions of CuaDriver and not of the gateway.
func StartDriver(ctx context.Context, dir string, bundles []string) (_ Driver, err error) {
	app, err := findDriver(ctx, driverApps())
	if err != nil {
		return nil, err
	}
	run, err := newRunDir(dir)
	if err != nil {
		return nil, fmt.Errorf("computer: run directory: %w", err)
	}
	d := &cua{run: run, socket: filepath.Join(run, "s")}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	manifest := filepath.Join(run, "manifest.json")
	if err := os.WriteFile(manifest, driverManifest(bundles), 0o600); err != nil {
		return nil, err
	}
	args := []string{"-n", "-g", "-a", app}
	for _, v := range driverEnv(run) {
		if !strings.HasPrefix(v, "PATH=") {
			args = append(args, "--env", v)
		}
	}
	args = append(args, "--args", "serve", "--socket", d.socket, "--permission-mode", "bounded",
		"--capability-manifest", manifest, "--approve-capability-manifest", "--no-permissions-gate", "--no-automation-prompts", "--no-overlay")
	if _, err := system(ctx, "/usr/bin/open", args...); err != nil {
		return nil, fmt.Errorf("computer: driver start: %w", err)
	}
	for end := time.Now().Add(10 * time.Second); ; {
		if _, err := os.Stat(d.socket); err == nil {
			break
		}
		if time.Now().After(end) {
			return nil, ErrNoAnswer
		}
		if err := wait(ctx, 100*time.Millisecond); err != nil {
			return nil, err
		}
	}
	live, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	cmd := envfilter.CommandContext(live, driverProgram(app), "mcp", "--embedded", "--socket", d.socket)
	cmd.Env, cmd.Dir = driverEnv(run), run
	if d.session, err = mcp.NewClient(&mcp.Implementation{Name: "amadeus-gateway", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil); err != nil {
		return nil, fmt.Errorf("computer: driver connect: %w", err)
	}
	r, err := d.Call(ctx, "check_permissions", map[string]any{"prompt": false})
	if err != nil {
		return nil, err
	}
	var has struct {
		Access bool `json:"accessibility"`
		Screen bool `json:"screen_recording"`
	}
	if r.Refused != "" || json.Unmarshal(r.Data, &has) != nil {
		return nil, ErrNoAnswer
	}
	if !has.Access || !has.Screen {
		return nil, ErrPermissions
	}
	return d, nil
}

func driverManifest(bundles []string) []byte {
	apps := make([]map[string]any, 0, len(bundles))
	for _, b := range bundles {
		apps = append(apps, map[string]any{"bundle_id": b, "launch": false, "windows": "all", "terminate": "deny"})
	}
	raw, _ := json.Marshal(map[string]any{
		"version": 3, "expires_after": "12h", "idle_timeout": "1h",
		"allow":     map[string]any{"tools": driverTools},
		"resources": map[string]any{"apps": apps, "desktop": map[string]any{"display": false}},
	})
	return raw
}

func (d *cua) Call(ctx context.Context, tool string, args map[string]any) (Reply, error) {
	if !slices.Contains(driverTools, tool) {
		return Reply{}, fmt.Errorf("computer: %q is not a driver tool of ours", tool)
	}
	res, err := d.session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return Reply{}, fmt.Errorf("computer: driver: %w", err)
	}
	var r Reply
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			r.Text += c.Text
		case *mcp.ImageContent:
			r.Image, r.Mime = c.Data, c.MIMEType
		}
	}
	if r.Data, err = json.Marshal(res.StructuredContent); err != nil {
		return Reply{}, err
	}
	if res.IsError {
		var why struct {
			Code    string `json:"code"`
			Refusal struct {
				Code string `json:"code"`
			} `json:"refusal"`
		}
		_ = json.Unmarshal(r.Data, &why)
		if r.Refused = why.Refusal.Code; r.Refused == "" {
			r.Refused = why.Code
		}
		if r.Refused == "" {
			r.Refused = "error"
		}
	}
	return r, nil
}

func (d *cua) Close() {
	if d.cancel != nil {
		if d.session != nil {
			done := make(chan struct{})
			go func() { _ = d.session.Close(); close(done) }()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
		d.cancel()
	}
	stopRun(d.run)
}

const runPrefix = "run-"

// newRunDir makes the driver's own directory, after ending the drivers a dead
// gateway left behind.
func newRunDir(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	Sweep(dir)
	var b [4]byte
	_, _ = rand.Read(b[:])
	run := filepath.Join(dir, runPrefix+strconv.Itoa(os.Getpid())+"-"+hex.EncodeToString(b[:]))
	return run, os.Mkdir(run, 0o700)
}

// Sweep ends the drivers whose gateway is gone.
func Sweep(dir string) {
	kids, _ := os.ReadDir(dir)
	for _, k := range kids {
		rest, ok := strings.CutPrefix(k.Name(), runPrefix)
		pid, _, ok2 := strings.Cut(rest, "-")
		n, err := strconv.Atoi(pid)
		if ok && ok2 && err == nil && n > 0 && k.IsDir() && pidGone(n) {
			stopRun(filepath.Join(dir, k.Name()))
		}
	}
}

// stopRun ends the driver of one run directory and removes it. The process is
// looked for by its socket's path, which nothing else has on its command line.
func stopRun(run string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	socket := filepath.Join(run, "s")
	for try := 0; try < 20; try++ {
		pids := driverPIDs(ctx, socket)
		if len(pids) == 0 {
			break
		}
		for _, pid := range pids {
			stopPID(pid, try > 10)
		}
		if wait(ctx, 100*time.Millisecond) != nil {
			break
		}
	}
	_ = os.RemoveAll(run)
}

func driverPIDs(ctx context.Context, socket string) []int {
	out, err := system(ctx, "/bin/ps", "-axww", "-o", "pid=,command=")
	if err != nil {
		return nil
	}
	apps := driverApps()
	var pids []int
	for _, l := range strings.Split(string(out), "\n") {
		pid, command, _ := strings.Cut(strings.TrimSpace(l), " ")
		ours := slices.ContainsFunc(apps, func(app string) bool {
			return strings.HasPrefix(strings.TrimSpace(command), driverProgram(app)+" serve --socket "+socket+" ")
		})
		if n, err := strconv.Atoi(pid); err == nil && n > 1 && ours {
			pids = append(pids, n)
		}
	}
	return pids
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
