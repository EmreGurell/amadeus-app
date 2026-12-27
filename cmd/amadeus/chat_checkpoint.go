package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"amadeus/internal/harness/checkpoint"
)

// beginTurn starts a new checkpoint turn (H2.5b) before each prompt: chat
// keeps one Build (or one bridge) for the whole session, so without this every
// prompt would land in one record and /geri-al would undo all of them.
func (s *chatSession) beginTurn() string {
	return s.checkpoint.BeginTurn("")
}

// afterTurn prints one line when the turn changed files through Write/Edit,
// next to the turn summary, so the user knows /geri-al has something to undo.
func (s *chatSession) afterTurn(turnID string) {
	store := s.checkpoint.Store()
	if store == nil || turnID == "" {
		return
	}
	last, ok := store.LatestTurn(s.opts.sessionID)
	if !ok || last.TurnID != s.checkpoint.TurnID() {
		return
	}
	fmt.Fprintln(s.out, s.style.dim(fmt.Sprintf("· %d dosya değişti - /geri-al ile geri alınır", last.FileCount)))
}

// undo is /geri-al: go back to before the last turn that changed files.
// "/geri-al zorla" also restores files changed since that turn.
func (s *chatSession) undo(args []string) {
	store := s.checkpoint.Store()
	if store == nil {
		fmt.Fprintln(s.out, s.style.dim("geri alma kapalı (-no-history ya da checkpoint dizini açılamadı)"))
		return
	}
	force := false
	for _, a := range args {
		switch strings.ToLower(a) {
		case "zorla", "--force", "-f":
			force = true
		default:
			fmt.Fprintln(s.out, s.style.dim("kullanım: /geri-al [zorla]"))
			return
		}
	}
	last, ok := store.LatestTurn(s.opts.sessionID)
	if !ok {
		fmt.Fprintln(s.out, s.style.dim("geri alınacak dosya değişikliği yok"))
		return
	}
	// Only inside the session's workdir: the manifest names absolute paths
	// and anything with Bash could have edited it.
	root := s.workRoot
	if root == "" {
		root = s.opts.workDir
	}
	rep, err := store.Restore(s.opts.sessionID, last.TurnID, checkpoint.RestoreOptions{
		Force: force, AllowedRoots: []string{root},
	})
	switch {
	case errors.Is(err, checkpoint.ErrConflict):
		lines := []string{fmt.Sprintf("geri alınmadı: %d dosya o turdan sonra değişmiş, hiçbir dosyaya dokunulmadı", len(rep.Conflicts))}
		for _, c := range rep.Conflicts {
			lines = append(lines, "  "+s.relPath(c.Path)+" ("+c.Reason+")")
		}
		lines = append(lines, "yine de geri almak için: /geri-al zorla")
		fmt.Fprintln(s.out, s.style.err(strings.Join(lines, "\n")))
		return
	case err != nil:
		fmt.Fprintln(s.out, s.style.err("geri alınamadı: "+err.Error()))
		return
	case rep.NothingToDo:
		lines := []string{"yapılacak bir şey yok: dosyalar zaten o turdan önceki halinde ya da geri alınamıyor"}
		for _, p := range rep.Skipped {
			lines = append(lines, "  atlandı      "+s.relPath(p.Path)+" ("+p.Reason+")")
		}
		fmt.Fprintln(s.out, s.style.dim(strings.Join(lines, "\n")))
		return
	}
	fmt.Fprintln(s.out, s.style.dim(s.describeRestore(rep)))
}

func (s *chatSession) describeRestore(rep checkpoint.Report) string {
	lines := []string{fmt.Sprintf("geri alındı: %d dosya geri yazıldı, %d dosya silindi", len(rep.Restored), len(rep.Deleted))}
	for _, p := range rep.Restored {
		lines = append(lines, "  geri yazıldı "+s.relPath(p))
	}
	for _, p := range rep.Deleted {
		lines = append(lines, "  silindi      "+s.relPath(p))
	}
	for _, p := range rep.Skipped {
		lines = append(lines, "  atlandı      "+s.relPath(p.Path)+" ("+p.Reason+")")
	}
	if rep.Forced && len(rep.Conflicts) > 0 {
		lines = append(lines, fmt.Sprintf("  (%d dosyadaki sonraki değişiklik zorla ezildi)", len(rep.Conflicts)))
	}
	if len(rep.Unrecoverable) > 0 {
		lines = append(lines, "  geri alınamaz biçimde ezildi (o anki hali saklanamadı, ileri alınamaz):")
		for _, p := range rep.Unrecoverable {
			lines = append(lines, "    "+s.relPath(p.Path)+" ("+p.Reason+")")
		}
	}
	lines = append(lines, rep.Note)
	return strings.Join(lines, "\n")
}

// relPath shows a recorded (absolute, resolved) path relative to the workdir
// when it is inside it.
func (s *chatSession) relPath(p string) string {
	for _, root := range []string{s.workRoot, s.opts.workDir} {
		if root == "" {
			continue
		}
		if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return rel
		}
	}
	return p
}
