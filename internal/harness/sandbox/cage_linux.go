package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"

	"amadeus/internal/gwtemp"
)

// The Linux cage is Landlock (landrules.go): a process gives up its own rights
// for good, with no privilege, so it also works in a container that has none.
// Wrap starts this program again as the launcher, which locks itself in and
// becomes the command. Landlock also keeps the command from looking into
// processes outside the cage (/proc/<pid>/environ, ptrace), the gateway's too.

// minABI is Landlock 3 (Linux 6.2): before it, emptying a file is not covered.
const minABI = 3

const (
	accessRead  = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR
	accessStart = unix.LANDLOCK_ACCESS_FS_EXECUTE
	accessWrite = unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_REFER |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE | unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG | unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM
	accessNever = unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK
	// accessFile are the rights a grant on a single file can hold.
	accessFile = unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_TRUNCATE | unix.LANDLOCK_ACCESS_FS_RESOLVE_UNIX | accessStart
)

func landlockABI() int {
	v, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(v)
}

func probeSystem() (bool, string) {
	if !helperReady {
		return false, "this program cannot start the sandbox's launcher"
	}
	if abi := landlockABI(); abi < minABI {
		return false, fmt.Sprintf("the kernel's Landlock is version %d, %d is needed (Linux 6.2 or newer)", abi, minABI)
	}
	if dir := realPath(os.TempDir()); under(dir, "/tmp") || under(dir, "/var/tmp") {
		return false, "the gateway's TMPDIR must not be /tmp: commands write there"
	}
	return true, ""
}

// Wrap returns the argv that runs `shell -c command` inside the cage the policy
// describes. The cleanup does nothing here.
func Wrap(p Policy, shell, command string) (argv []string, cleanup func(), err error) {
	return WrapArgv(p, shell, "-c", command)
}

// WrapArgv is Wrap for a program run directly: argv[0] is an absolute path.
func WrapArgv(p Policy, argv ...string) (full []string, cleanup func(), err error) {
	if len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return nil, nil, errors.New("sandbox: the program is not an absolute path")
	}
	if !helperReady {
		return nil, nil, errors.New("sandbox: no launcher in this program")
	}
	if p.Private == "" {
		p.Private = gwtemp.Path()
	}
	spec, err := landlockSpec(p)
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxInlineProfile {
		return nil, nil, errors.New("sandbox: too many rules")
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("sandbox: %w", err)
	}
	return append([]string{self, HelperCommand, string(data), "--"}, argv...), func() {}, nil
}

// helperMain never returns. Exit code 126 is the shell's "cannot run".
func helperMain(args []string) {
	err := func() error {
		if len(args) < 3 || args[1] != "--" {
			return errors.New("bad arguments")
		}
		var spec landSpec
		if err := json.Unmarshal([]byte(args[0]), &spec); err != nil {
			return errors.New("bad rules")
		}
		// The rights belong to a thread; the program it becomes keeps them.
		runtime.LockOSThread()
		if err := lockIn(spec); err != nil {
			return err
		}
		// The gateway's TMPDIR is closed to commands. A program with a
		// directory of its own (OwnRootsOnly) was given it by its caller.
		env := os.Environ()
		if private := os.Getenv("TMPDIR"); private != "" && !writable(spec.Rules, realPath(private)) {
			for i, kv := range env {
				if strings.HasPrefix(kv, "TMPDIR=") {
					env[i] = "TMPDIR=/tmp"
				}
			}
		}
		return syscall.Exec(args[2], args[2:], env)
	}()
	fmt.Fprintln(os.Stderr, "sandbox:", err)
	os.Exit(126)
}

func writable(rules []landRule, p string) bool {
	w := landWalker{rules: rules}
	_, ok := w.at(p)
	return ok
}

// ruleNetPort is LANDLOCK_RULE_NET_PORT (not in x/sys yet).
const ruleNetPort = 2

type netPortAttr struct {
	access uint64
	port   uint64
}

// lockIn gives up everything the spec does not open, for this thread.
func lockIn(spec landSpec) error {
	abi := landlockABI()
	if abi < minABI {
		return errors.New("Landlock is not available")
	}
	write := uint64(accessWrite)
	if abi >= 9 {
		// Sockets of programs outside, where the command cannot write anyway.
		write |= unix.LANDLOCK_ACCESS_FS_RESOLVE_UNIX
	}
	attr := unix.LandlockRulesetAttr{Handled_access_fs: accessRead | accessStart | accessNever | write}
	size := unsafe.Sizeof(attr.Handled_access_fs)
	if spec.NoTCP && abi < 4 {
		return errors.New("closing the network needs Linux 6.7 or newer")
	}
	if abi >= 4 {
		size += unsafe.Sizeof(attr.Handled_access_net)
		if spec.NoTCP {
			attr.Handled_access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
			if abi >= 10 {
				attr.Handled_access_net |= unix.LANDLOCK_ACCESS_NET_BIND_UDP | unix.LANDLOCK_ACCESS_NET_CONNECT_SEND_UDP
			}
		}
	}
	if abi >= 6 {
		size += unsafe.Sizeof(attr.Scoped)
		attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET | unix.LANDLOCK_SCOPE_SIGNAL
	}
	fd, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	if errno != 0 {
		return fmt.Errorf("Landlock rules: %w", errno)
	}
	ruleset := int(fd)

	read := uint64(accessRead | accessStart)
	if spec.Sealed {
		read = accessRead
	}
	for _, g := range landGrants(spec.Rules) {
		var access uint64
		if g.Read {
			access |= read
		}
		if g.Write {
			access |= write
		}
		if err := grantPath(ruleset, g.Path, access); err != nil {
			return err
		}
	}
	for _, p := range spec.List {
		if err := grantPath(ruleset, p, unix.LANDLOCK_ACCESS_FS_READ_DIR); err != nil {
			return err
		}
	}
	if spec.Sealed {
		// The system's program loader is started along with every program.
		loaders, _ := filepath.Glob("/lib*/ld-linux*")
		for _, p := range append(loaders, spec.Programs...) {
			if err := grantPath(ruleset, realPath(p), accessStart|unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil {
				return err
			}
		}
	}
	if spec.NoTCP && spec.Port != 0 {
		rule := netPortAttr{unix.LANDLOCK_ACCESS_NET_CONNECT_TCP, uint64(spec.Port)}
		if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, fd, ruleNetPort, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
			return fmt.Errorf("Landlock port: %w", errno)
		}
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no new privileges: %w", err)
	}
	if _, _, errno := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return fmt.Errorf("Landlock: %w", errno)
	}
	_ = unix.Close(ruleset)
	return nil
}

func grantPath(ruleset int, p string, access uint64) error {
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil // gone or not reachable: it stays closed
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		access &= accessFile
	}
	if access == 0 {
		return nil
	}
	rule := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(fd)}
	if _, _, errno := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("Landlock %s: %w", p, errno)
	}
	return nil
}
