package taskrunner

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// outcomeJournal is where a task's final outcome waits when the backend could
// not be told about it.
//
// The work is already done by then - files written, commits made, calls sent -
// so the one thing that must not happen is running it again. Keeping the
// outcome in memory would lose it on the next restart and leave the task
// looking unfinished; keeping it on disk lets the same runner deliver it
// minutes or a reboot later, and lets it recognize a task it has already
// executed if the backend ever hands that task back.
//
// One small JSON file per task, named by task id. Written to a temp file and
// renamed, so a crash mid-write leaves either the old file or the new one,
// never half of either.
type outcomeJournal struct {
	dir string
}

// storedOutcome is one undelivered final report.
type storedOutcome struct {
	TaskID          int64     `json:"task_id"`
	RunnerID        string    `json:"runner_id"`
	SavedAt         time.Time `json:"saved_at"`
	Status          string    `json:"status"`
	Output          string    `json:"output"`
	AccountID       string    `json:"account_id,omitempty"`
	AssignedAgentID string    `json:"assigned_agent_id,omitempty"`
	ErrorMessage    string    `json:"error_message,omitempty"`
	WorktreePath    string    `json:"worktree_path,omitempty"`
}

func newOutcomeJournal(dir string) (*outcomeJournal, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("taskrunner: sonuç günlüğü dizini: %w", err)
	}
	return &outcomeJournal{dir: dir}, nil
}

func (j *outcomeJournal) path(taskID int64) string {
	return filepath.Join(j.dir, strconv.FormatInt(taskID, 10)+".json")
}

func (j *outcomeJournal) save(outcome storedOutcome) error {
	data, err := json.Marshal(outcome)
	if err != nil {
		return fmt.Errorf("taskrunner: sonuç serileştirilemedi: %w", err)
	}
	tmp, err := os.CreateTemp(j.dir, ".outcome-*")
	if err != nil {
		return fmt.Errorf("taskrunner: sonuç dosyası: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("taskrunner: sonuç yazılamadı: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, j.path(outcome.TaskID)); err != nil {
		return fmt.Errorf("taskrunner: sonuç kalıcılaştırılamadı: %w", err)
	}
	return nil
}

// list returns every stored outcome, oldest first. A file that cannot be read
// or parsed is reported as an error rather than skipped silently - an
// unreadable outcome is exactly the thing nobody may assume away.
func (j *outcomeJournal) list() ([]storedOutcome, []error) {
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, []error{fmt.Errorf("taskrunner: sonuç günlüğü okunamadı: %w", err)}
	}
	var outcomes []storedOutcome
	var problems []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(j.dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("taskrunner: %s: %w", entry.Name(), err))
			continue
		}
		var outcome storedOutcome
		if err := json.Unmarshal(data, &outcome); err != nil {
			problems = append(problems, fmt.Errorf("taskrunner: %s çözümlenemedi: %w", entry.Name(), err))
			continue
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, problems
}

func (j *outcomeJournal) has(taskID int64) bool {
	_, err := os.Stat(j.path(taskID))
	return err == nil
}

func (j *outcomeJournal) delete(taskID int64) error {
	if err := os.Remove(j.path(taskID)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("taskrunner: sonuç silinemedi: %w", err)
	}
	return nil
}

func storedFromPatch(taskID int64, runnerID string, patch taskPatch) storedOutcome {
	outcome := storedOutcome{
		TaskID: taskID, RunnerID: runnerID, SavedAt: time.Now(),
		Status: patch.Status, AccountID: patch.AccountID,
		AssignedAgentID: patch.AssignedAgentID, ErrorMessage: patch.ErrorMessage,
		WorktreePath: patch.WorktreePath,
	}
	if patch.Output != nil {
		outcome.Output = *patch.Output
	}
	return outcome
}

func (o storedOutcome) patch() taskPatch {
	return taskPatch{
		Status: o.Status, Output: stringPointer(o.Output), AccountID: o.AccountID,
		AssignedAgentID: o.AssignedAgentID, ErrorMessage: o.ErrorMessage,
		WorktreePath: o.WorktreePath,
	}
}
