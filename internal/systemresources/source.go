package systemresources

import (
	"context"
	"errors"
	"math"
	"runtime"
	"strconv"
	"strings"

	"amadeus/internal/envfilter"
)

type CommandRunner interface {
	Output(context.Context, string, ...string) ([]byte, error)
}
type ExecRunner struct{}

func (ExecRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := envfilter.CommandContext(ctx, name, args...)
	cmd.Env = machineLocaleEnv(envfilter.HelperEnviron())
	return cmd.Output()
}

// machineLocaleEnv pins the C locale for commands whose output is parsed: with
// a decimal-comma locale (tr_TR, de_DE) macOS ps prints CPU as "1,5".
func machineLocaleEnv(parent []string) []string {
	env := make([]string, 0, len(parent)+2)
	for _, kv := range parent {
		if strings.HasPrefix(kv, "LC_") || strings.HasPrefix(kv, "LANG=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LC_ALL=C", "LANG=C")
}

// parseDecimal accepts a decimal comma as a fallback in case a locale still
// leaks into the command output.
func parseDecimal(s string) (float64, error) {
	if strings.Count(s, ",") == 1 && !strings.Contains(s, ".") {
		s = strings.Replace(s, ",", ".", 1)
	}
	return strconv.ParseFloat(s, 64)
}

type MacSource struct{ Runner CommandRunner }

func (s *MacSource) Read(ctx context.Context) (Host, []Sample, error) {
	r := s.Runner
	if r == nil {
		if runtime.GOOS != "darwin" {
			return Host{}, nil, errors.New("unsupported resource platform")
		}
		r = ExecRunner{}
	}
	ps, err := r.Output(ctx, "ps", "-axo", "pid=,ppid=,pgid=,rss=,%cpu=,comm=")
	if err != nil {
		return Host{}, nil, err
	}
	processes, err := parseProcesses(ps)
	if err != nil {
		return Host{}, nil, err
	}
	mem, err := r.Output(ctx, "sysctl", "-n", "hw.memsize")
	if err != nil {
		return Host{}, nil, err
	}
	total, err := strconv.ParseUint(strings.TrimSpace(string(mem)), 10, 64)
	if err != nil || total == 0 {
		return Host{}, nil, errors.New("invalid memory size")
	}
	vm, err := r.Output(ctx, "vm_stat")
	if err != nil {
		return Host{}, nil, err
	}
	used, err := parseMemory(vm, total)
	if err != nil {
		return Host{}, nil, err
	}
	load, err := r.Output(ctx, "sysctl", "-n", "vm.loadavg")
	if err != nil {
		return Host{}, nil, err
	}
	values := strings.Fields(strings.Trim(string(load), "{} \n\t"))
	if len(values) != 3 {
		return Host{}, nil, errors.New("invalid load average")
	}
	host := Host{MemoryTotalBytes: total, MemoryUsedBytes: used}
	for i, v := range values {
		n, err := parseDecimal(v)
		if err != nil || !finite(n) {
			return Host{}, nil, errors.New("invalid load average")
		}
		host.LoadAverage[i] = n
	}
	return host, processes, nil
}
func finite(n float64) bool { return n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0) }
func parseProcesses(data []byte) ([]Sample, error) {
	out := []Sample{}
	seen := map[int]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return nil, errors.New("invalid process table")
		}
		var p Sample
		var err error
		p.PID, err = strconv.Atoi(fields[0])
		if err != nil || p.PID <= 0 || seen[p.PID] {
			return nil, errors.New("invalid process id")
		}
		seen[p.PID] = true
		p.PPID, err = strconv.Atoi(fields[1])
		if err != nil || p.PPID < 0 {
			return nil, errors.New("invalid parent id")
		}
		p.PGID, err = strconv.Atoi(fields[2])
		if err != nil || p.PGID < 0 {
			return nil, errors.New("invalid group id")
		}
		rss, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil || rss > math.MaxUint64/1024 {
			return nil, errors.New("invalid rss")
		}
		p.RSSBytes = rss * 1024
		p.CPUPercent, err = parseDecimal(fields[4])
		if err != nil || !finite(p.CPUPercent) {
			return nil, errors.New("invalid cpu")
		}
		p.Command = strings.Join(fields[5:], " ")
		out = append(out, p)
	}
	return out, nil
}
func parseMemory(data []byte, total uint64) (uint64, error) {
	text := string(data)
	_, tail, ok := strings.Cut(text, "page size of ")
	if !ok {
		return 0, errors.New("missing page size")
	}
	fields := strings.Fields(tail)
	if len(fields) == 0 {
		return 0, errors.New("invalid page size")
	}
	page, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || page == 0 {
		return 0, errors.New("invalid page size")
	}
	counts := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch key {
		case "Pages free", "Pages inactive", "Pages speculative":
			n, err := strconv.ParseUint(strings.Trim(strings.TrimSpace(value), "."), 10, 64)
			if err != nil {
				return 0, errors.New("invalid page count")
			}
			counts[key] = n
		}
	}
	if len(counts) != 3 {
		return 0, errors.New("missing memory pages")
	}
	available := uint64(0)
	for _, n := range counts {
		if n > (total-available)/page {
			return 0, errors.New("invalid memory pages")
		}
		available += n * page
	}
	// Inactive and speculative pages are reclaimable; report total minus these
	// and free pages. This includes wired and compressed memory.
	return total - available, nil
}
