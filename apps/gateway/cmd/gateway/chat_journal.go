package main

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"amadeus/internal/chatjournal"
	"amadeus/internal/httpapi"
)

const (
	chatJournalEnv         = "AMADEUS_CHAT_JOURNAL"
	chatJournalFile        = "chat-journal.db"
	chatJournalCloseBudget = 10 * time.Second
)

func envTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// chatJournalEnabled is the single switch for the shadow transcript journal:
// the -chat-journal flag or AMADEUS_CHAT_JOURNAL. The default is off.
func chatJournalEnabled(flagValue bool, getenv func(string) string) bool {
	return flagValue || envTruthy(getenv(chatJournalEnv))
}

// openChatJournal returns nil, touching nothing on disk, when the journal is
// off. When it is on it opens the store and closes turns a previous process
// left open (as "interrupted"). The journal is a shadow: any failure here is
// logged and the gateway runs without it rather than failing to start.
func openChatJournal(enabled bool, path, harnessDir string, logf func(string, ...any)) *httpapi.ChatJournal {
	if !enabled {
		return nil
	}
	if path == "" {
		if harnessDir == "" {
			logf("gateway: chat journal requested but neither -chat-journal-path nor -harness-dir is set; running without it")
			return nil
		}
		path = filepath.Join(harnessDir, chatJournalFile)
	}
	j, err := chatjournal.Open(path, chatjournal.Options{Logf: logf})
	if err != nil {
		logf("gateway: chat journal could not be opened (%v); running without it", err)
		return nil
	}
	if j.ReadOnly() {
		logf("gateway: chat journal at %s uses a newer schema; opened read-only, nothing will be written", filepath.Base(path))
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), chatJournalCloseBudget)
		n, err := j.RecoverInterrupted(ctx)
		cancel()
		if err != nil {
			logf("gateway: chat journal recovery failed: %v", err)
		} else if n > 0 {
			logf("gateway: chat journal closed %d turn(s) left open by the previous process as interrupted", n)
		}
	}
	logf("gateway: chat journal enabled (shadow writes, fence %d)", j.Fence())
	return httpapi.NewChatJournal(j)
}

// closeChatJournal flushes the queue within a fixed budget.
func closeChatJournal(c *httpapi.ChatJournal, logf func(string, ...any)) {
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), chatJournalCloseBudget)
	defer cancel()
	if err := c.J.Close(ctx); err != nil {
		logf("gateway: chat journal close: %v", err)
	}
}
