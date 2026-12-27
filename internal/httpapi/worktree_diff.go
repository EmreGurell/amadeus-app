// Amadeus#27 6e-2: a human reviewing a loop task's result today has to go
// into the worktree themselves to see what actually changed - TaskReview.tsx
// (6e-1) shows WHICH branch/commit a task started from, but not what moved
// since. This is the read side: given a worktree path and the commit it
// started from (both already recorded on the task row, 6e-1), diff it.
//
// Deliberately lives on the GATEWAY, not the dashboard-backend: a task's
// worktree is a real directory on whichever machine actually ran it, and
// only that machine's own gateway process has filesystem access to it - the
// backend can proxy this (gatewayUrl(), same pattern vault-config.service.ts
// already uses) but never read the worktree directly itself, the same
// reason task claiming is a poll/pull model rather than the centre reaching
// into an arbitrary environment's filesystem.
package httpapi

import (
	"net/http"
	"regexp"
	"strings"

	"amadeus/internal/envfilter"
)

// maxDiffBytes/maxDiffFiles bound one response - a large refactor or a
// generated-file commit must not turn a review click into multi-megabyte
// JSON or a request that never returns. Truncation is always reported
// explicitly (never silently) - spec's "yanlış tamamlanma iddiası yok"
// extends to "diff'in tamamı bu değil" olduğunu gizlememeye de.
const (
	maxDiffBytes = 512 << 10
	maxDiffFiles = 1000
)

// commitSHAPattern matches what worktree.ResolveRef actually produces (a
// full 40-char hex SHA, Amadeus#27 6e-1) - never accepted as a loose git
// revision expression. A `from` value starting with "-" would otherwise be
// parsed by git as a FLAG, not a revision (e.g. "--upload-pack=...") -
// requiring a real SHA shape closes that off entirely, it is not merely a
// format nicety.
var commitSHAPattern = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

type worktreeDiffFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

type worktreeDiffResponse struct {
	Files          []worktreeDiffFile `json:"files"`
	FilesTruncated bool               `json:"files_truncated"`
	Diff           string             `json:"diff"`
	DiffTruncated  bool               `json:"diff_truncated"`
}

func handleWorktreeDiff(w http.ResponseWriter, req *http.Request, allowedWorkdirRoots []string) {
	if req.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "only GET is supported")
		return
	}
	path := req.URL.Query().Get("path")
	from := req.URL.Query().Get("from")
	if path == "" || from == "" {
		writeError(w, http.StatusBadRequest, "path and from are required")
		return
	}
	if !commitSHAPattern.MatchString(from) {
		writeError(w, http.StatusBadRequest, "from must be a commit SHA (7-40 hex chars)")
		return
	}
	resolved, err := validateWorkdir(path, allowedWorkdirRoots)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	nameStatus, err := runGitDiff(resolved, "--name-status", "-z", from, "--")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "git diff --name-status: "+err.Error())
		return
	}
	files, filesTruncated := parseNameStatus(nameStatus)

	// --no-ext-diff/--no-textconv: never shell out to a configured external
	// diff driver or textconv filter for this repo - same discipline
	// internal/taskrunner/verification.go's own diff calls already use.
	// No --binary: a binary file's patch would otherwise bloat the response
	// for something a text diff viewer cannot usefully render anyway;
	// plain `git diff` already reports "Binary files ... differ" instead.
	diff, err := runGitDiff(resolved, "--no-ext-diff", "--no-textconv", from, "--")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "git diff: "+err.Error())
		return
	}
	diffTruncated := false
	if len(diff) > maxDiffBytes {
		diff = diff[:maxDiffBytes]
		diffTruncated = true
	}

	writeJSON(w, http.StatusOK, worktreeDiffResponse{
		Files: files, FilesTruncated: filesTruncated,
		Diff: diff, DiffTruncated: diffTruncated,
	})
}

func runGitDiff(repoDir string, args ...string) (string, error) {
	cmd := envfilter.Command("git", append([]string{"-C", repoDir, "diff"}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// parseNameStatus decodes `git diff --name-status -z`'s NUL-separated
// records. Most statuses (A/M/D/T/...) are a 2-field record
// ("<status>\x00<path>\x00"), but a rename or copy (status starting with
// R/C, e.g. "R100") is a 3-field record ("<status>\x00<old>\x00<new>\x00") -
// git's own doc for --name-status/-z (git-diff(1), "diff-format" section).
// Assuming every record is 2 fields would misalign the entire rest of the
// list the moment a single rename appears in the diff.
func parseNameStatus(raw string) ([]worktreeDiffFile, bool) {
	fields := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	var files []worktreeDiffFile
	truncated := false
	for i := 0; i < len(fields); {
		status := fields[i]
		if status == "" {
			i++
			continue
		}
		if len(files) >= maxDiffFiles {
			truncated = true
			break
		}
		isRenameOrCopy := status[0] == 'R' || status[0] == 'C'
		if isRenameOrCopy && i+2 < len(fields) {
			files = append(files, worktreeDiffFile{Status: status, Path: fields[i+1] + " -> " + fields[i+2]})
			i += 3
			continue
		}
		if i+1 >= len(fields) {
			break
		}
		files = append(files, worktreeDiffFile{Status: status, Path: fields[i+1]})
		i += 2
	}
	if files == nil {
		files = []worktreeDiffFile{}
	}
	return files, truncated
}
