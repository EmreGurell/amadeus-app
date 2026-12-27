package modelcatalog

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"amadeus/internal/accounts"
	"amadeus/internal/agyacp"
	"amadeus/internal/envfilter"
	"amadeus/internal/gwtemp"
)

const (
	antigravityExecutable = "agy"
	antigravityTimeout    = 30 * time.Second
	antigravityExitGrace  = 3 * time.Second
)

// listAntigravity opens a session on agy's protocol server and reads the
// models it offers: `agy models` prints a list for people. No message is sent.
func (c *Catalog) listAntigravity(ctx context.Context, account accounts.Account) ([]Model, error) {
	configPath, err := c.configPath(account)
	if err != nil {
		return nil, err
	}
	// The program the account's turns run.
	command := account.Command
	if command == "" {
		command = antigravityExecutable
	}
	path, err := c.lookPath(command)
	if err != nil {
		return nil, errors.New("antigravity executable is unavailable")
	}
	if err := agyacp.Prepare(configPath); err != nil {
		return nil, err
	}
	parent, err := gwtemp.Dir()
	if err != nil {
		return nil, err
	}
	cwd, err := os.MkdirTemp(parent, "amadeus-antigravity-models-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(cwd)
	ctx, cancel := context.WithTimeout(ctx, antigravityTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, agyacp.Args(configPath)...)
	cmd.Dir, cmd.WaitDelay = cwd, antigravityExitGrace
	// The same names a turn's process gets: an API key of the gateway's
	// environment must not change which account answers.
	cmd.Env = []string{}
	for _, name := range envfilter.BaseNames() {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.New("antigravity model catalog command failed")
	}
	conn := agyacp.NewConn(stdin, stdout, nil)
	var session agyacp.Session
	err = conn.Initialize(ctx)
	if err == nil {
		err = conn.Call(ctx, "session/new", agyacp.SessionParams(cwd, "", nil), &session)
	}
	_ = stdin.Close()
	kill := time.AfterFunc(antigravityExitGrace, cancel)
	select {
	case <-conn.Done():
	case <-time.After(2 * antigravityExitGrace): // a descendant kept the pipe; Wait closes it
	}
	_ = cmd.Wait()
	kill.Stop()
	if err != nil {
		return nil, errors.New("antigravity model catalog command failed")
	}
	imageInput := true
	var models []Model
	for _, m := range session.ModelList() {
		models = append(models, Model{ID: m.ID, Label: m.Label, ReasoningEfforts: m.Efforts, DefaultReasoningEffort: m.DefaultEffort, ImageInput: &imageInput})
	}
	if len(models) == 0 {
		return nil, errors.New("antigravity model catalog is empty")
	}
	return models, nil
}
