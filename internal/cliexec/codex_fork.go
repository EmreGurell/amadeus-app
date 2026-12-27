package cliexec

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agents"
	"amadeus/internal/router"
)

// A Codex chat branches the same way a Claude one does (H2.8c), through a
// different door (N45, .context/h2-8e-codex-probe.md, codex-cli 0.160.1):
// `codex exec fork` can only branch from a thread's end, but app-server's
// thread/fork takes lastTurnId, the turn to branch through (inclusive). A
// thread/fork alone, with no turn started, writes the branch to disk, and
// `codex exec resume <branch>` then runs on it like on any thread. So a branch
// is a short app-server exchange (initialize → initialized → thread/fork)
// followed by the turn's usual streamed `exec resume` on the new thread.
//
// thread/fork fails before anything reaches the model (seen live: "no rollout
// found for thread id …", "turn not found: …"; the server may also not start
// or not know the method), so the turn still runs the old way in the same
// call. Once the branch exists the turn is committed to it: `exec resume` may
// have reached the model by the time it fails, and that is reported, never
// run a second time.
//
// The branch's rollout is not self-contained: it points into the parent's
// rollout by byte offset (session_meta.history_base), so the parent's file
// must stay. Nothing in the gateway or backend deletes Codex rollouts.

// codexForkTimeout bounds the whole thread/fork exchange (a variable only so
// tests can shorten it). It reads one rollout and writes two lines; a server
// that takes longer is treated as unable to branch.
var codexForkTimeout = 30 * time.Second

// runCodexFork is RunForkStream for a Codex account: the branch when the
// request fits one and thread/fork opens it, otherwise the rebuilt turn on a
// new thread. Either way images are watched as the turn would have them
// without a branch request (router.StreamFork.WatchCodexImageGen).
func (e *Executor) runCodexFork(ctx context.Context, account accounts.Account, fork router.StreamFork, prompt string, args []string, workDir string, agent *agents.Agent, onStart func() error, onEvent func(router.StreamEvent)) (router.Result, error) {
	// onStart marks the turn's attachments as sent; it runs once, whichever
	// of the two runs the turn.
	if onStart != nil {
		if err := onStart(); err != nil {
			return router.Result{}, err
		}
	}
	branchArgs, fits := codexForkTurnArgs(args, fork.Attachments)
	if fits && fork.ParentCLISessionID != "" && fork.Anchor != "" && fork.Prompt != "" {
		threadID, err := e.codexForkThread(ctx, account, fork, args, workDir, agent)
		if err == nil {
			return e.runStream(ctx, account, fork.Prompt, branchArgs, workDir, threadID, agent, fork.WatchCodexImageGen, nil, func(event router.StreamEvent) {
				if event.Type == "session" {
					event.ForkMode = router.ForkModeSession
				}
				onEvent(event)
			})
		}
		if ctx.Err() != nil {
			// The turn itself was cancelled or timed out: that is its
			// failure, not a reason to run it again.
			return router.Result{}, err
		}
		log.Printf("cliexec: codex (account %s): branch could not be opened (%s), running the turn on a new thread",
			account.ID, forkFailureReason(err.Error()))
	}
	return e.runStream(ctx, account, prompt, args, workDir, "", agent, fork.WatchCodexImageGen, nil, func(event router.StreamEvent) {
		if event.Type == "session" {
			event.ForkMode = router.ForkModeRebuilt
		}
		onEvent(event)
	})
}

// codexForkTurnArgs are the branch turn's exec flags: the chat's own, with the
// rebuilt turn's images (-i, every earlier message's) swapped for the branch
// message's own; the branch already holds the earlier ones. Codex takes
// images as flags only, so an attachment of any other kind cannot be sent
// this way and the branch is not tried (httpapi puts text files in the
// prompt; PDFs never reach a Codex chat turn).
func codexForkTurnArgs(args []string, attachments []router.StreamAttachment) ([]string, bool) {
	_, out := splitCodexImageArgs(args)
	for _, attachment := range attachments {
		if attachment.Kind != "image" || attachment.Path == "" {
			return nil, false
		}
		out = append(out, "-i", attachment.Path)
	}
	return out, true
}

// codexForkThread opens the branch: a new thread holding fork.Parent's turns
// up to and including fork.Anchor. It returns the new thread's id once the
// server has answered and exited, so the rollout is complete on disk before
// `exec resume` reads it.
func (e *Executor) codexForkThread(ctx context.Context, account accounts.Account, fork router.StreamFork, args []string, workDir string, agent *agents.Agent) (string, error) {
	// The parent's CODEX_HOME: an agent's own home holds its threads, the
	// account's holds the rest (accounts.CodexAgentHome). The branch is
	// written next to it, where the turn's `exec resume <branch>` looks.
	env, extra, err := e.agentAccountEnv(account, agent, fork.ParentCLISessionID, nil)
	if err != nil {
		return "", err
	}
	forkCtx, cancel := context.WithTimeout(ctx, codexForkTimeout)
	defer cancel()
	session := &codexForkSession{params: codexForkParams(fork, args, workDir)}
	run, err := e.runCodexAppServer(forkCtx, cancel, account, env, extra, workDir, func(rpc *codexRPCConn, stdout io.Reader) {
		session.rpc = rpc
		session.run(stdout)
	})
	if err != nil {
		return "", err
	}
	if session.threadID != "" {
		return session.threadID, nil
	}
	if forkCtx.Err() != nil && !run.lingered {
		return "", fmt.Errorf("thread/fork timed out: %w", forkCtx.Err())
	}
	if session.failure == "" {
		session.failure = "app-server closed without answering thread/fork"
		if strings.TrimSpace(run.stderr) != "" {
			session.failure += ": " + forkFailureReason(run.stderr)
		}
	}
	return "", errors.New(session.failure)
}

// codexForkParams is thread/fork's params. Model, effort and service tier are
// the chat's (as compaction passes them, codexCompactResumeParams); the
// folder and permissions are a Codex exec turn's: the chat's folder, its
// sandbox flag when it has one, and approval never (exec cannot answer an
// approval). The branch turn's own `exec resume` applies its flags again; the
// fork's copy keeps the thread's stored settings from saying otherwise.
// excludeTurns: the reply would otherwise carry the whole history.
func codexForkParams(fork router.StreamFork, args []string, workDir string) map[string]any {
	params := codexCompactResumeParams(fork.ParentCLISessionID, args)
	params["lastTurnId"] = fork.Anchor
	params["approvalPolicy"] = "never"
	if workDir != "" {
		params["cwd"] = workDir
	}
	if sandbox := codexSandboxArg(args); sandbox != "" {
		params["sandbox"] = sandbox
	}
	return params
}

// codexSandboxArg is the value of exec's -s/--sandbox in args, if any.
func codexSandboxArg(args []string) string {
	sandbox := ""
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if flag != "-s" && flag != "--sandbox" {
			continue
		}
		if !inline {
			if i+1 >= len(args) {
				break
			}
			i++
			value = args[i]
		}
		sandbox = value
	}
	return sandbox
}

// codexForkSession drives initialize → initialized → thread/fork and keeps
// the new thread's id, or why there is none.
type codexForkSession struct {
	params   map[string]any
	rpc      *codexRPCConn
	threadID string
	failure  string
}

func (s *codexForkSession) run(stdout io.Reader) {
	if err := s.rpc.initialize(); err != nil {
		s.failure = "initialize could not be sent"
		return
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64*1024), streamMaxScanLine)
	for sc.Scan() {
		var msg codexRPCMessage
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg.isRequest() {
			s.rpc.refuse(msg)
			continue
		}
		id, ok := msg.responseID()
		if !ok {
			continue // a notification: nothing in one decides a fork
		}
		if msg.Error != nil {
			step := map[int]string{codexRPCInitialize: "initialize", codexRPCFork: "thread/fork"}[id]
			if step != "" {
				s.failure = step + ": " + msg.Error.Message
				return
			}
			continue
		}
		switch id {
		case codexRPCInitialize:
			if s.rpc.initialized() != nil || s.rpc.request(codexRPCFork, "thread/fork", s.params) != nil {
				s.failure = "thread/fork could not be sent"
				return
			}
		case codexRPCFork:
			var result struct {
				Thread struct {
					ID string `json:"id"`
				} `json:"thread"`
			}
			// The id goes to `exec resume`'s argv, before "--": it must not
			// read as a flag, and it names a rollout file.
			if json.Unmarshal(msg.Result, &result) != nil || !safeCodexPathComponent(result.Thread.ID) || strings.HasPrefix(result.Thread.ID, "-") {
				s.failure = "thread/fork answered without a usable thread id"
				return
			}
			s.threadID = result.Thread.ID
			return
		}
	}
}
