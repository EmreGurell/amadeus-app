package systemresources

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"time"
)

type Host struct {
	MemoryTotalBytes uint64     `json:"memory_total_bytes"`
	MemoryUsedBytes  uint64     `json:"memory_used_bytes"`
	LoadAverage      [3]float64 `json:"load_average"`
}
type Sample struct {
	PID, PPID, PGID int
	RSSBytes        uint64
	CPUPercent      float64
	Command         string
}
type Process struct {
	PID        int     `json:"pid"`
	PPID       int     `json:"ppid"`
	PGID       int     `json:"pgid"`
	Kind       string  `json:"kind"`
	RSSBytes   uint64  `json:"rss_bytes"`
	CPUPercent float64 `json:"cpu_percent"`
	CanStop    bool    `json:"can_stop"`
	Owner
}
type Snapshot struct {
	CollectedAt   time.Time `json:"collected_at"`
	Host          Host      `json:"host"`
	TotalRSSBytes uint64    `json:"total_rss_bytes"`
	Processes     []Process `json:"processes"`
}
type Source interface {
	Read(context.Context) (Host, []Sample, error)
}
type Service struct {
	Source     Source
	Registry   *Registry
	GatewayPID int
	Timeout    time.Duration
}

func NewService(source Source, r *Registry, pid int) *Service {
	return &Service{source, r, pid, 2 * time.Second}
}
func (s *Service) Snapshot(ctx context.Context) (Snapshot, error) {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	host, samples, err := s.Source.Read(ctx)
	if err != nil {
		return Snapshot{}, errors.New("resource collection unavailable")
	}
	out := Snapshot{CollectedAt: time.Now().UTC(), Host: host, Processes: []Process{}}
	byPID := map[int]Sample{}
	for _, p := range samples {
		byPID[p.PID] = p
	}
	appPID := 0
	if gateway, ok := byPID[s.GatewayPID]; ok {
		if parent, ok := byPID[gateway.PPID]; ok && isApp(parent.Command) {
			appPID = parent.PID
		}
	}
	groups := map[int]owned{}
	for _, p := range s.Registry.List() {
		groups[p.PID] = p
	}
	for _, p := range samples {
		row := Process{PID: p.PID, PPID: p.PPID, PGID: p.PGID, RSSBytes: p.RSSBytes, CPUPercent: p.CPUPercent}
		switch {
		case p.PID == s.GatewayPID:
			row.Kind = "gateway"
		case appPID > 0 && p.PID == appPID:
			row.Kind = "app"
		case appPID > 0 && p.PPID == appPID && filepath.Base(p.Command) == "node":
			row.Kind = "backend"
		default:
			group, ok := groups[p.PGID]
			if !ok {
				continue
			}
			row.Kind = "agent"
			row.Owner = group.Owner
			row.CanStop = p.PID == group.PID
		}
		out.Processes = append(out.Processes, row)
		out.TotalRSSBytes += p.RSSBytes
	}
	sort.Slice(out.Processes, func(i, j int) bool { return out.Processes[i].PID < out.Processes[j].PID })
	return out, nil
}
func isApp(command string) bool {
	base := filepath.Base(command)
	// Cargo package name is the bundle executable; productName is only the app label.
	return base == "dashboard-v2" || base == "Amadeus" || base == "amadeus"
}
