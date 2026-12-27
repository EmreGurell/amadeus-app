package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"amadeus/internal/callerenv"
)

const controlResponseLimit = 8 * 1024 * 1024

type controlConfig struct {
	apiURL        string
	gatewayURL    string
	tasksToken    string
	reviewerToken string
	gatewayToken  string
}

type controlRuntime map[string]string

type controlTask struct {
	ID               int      `json:"id"`
	Prompt           string   `json:"prompt"`
	RequestedAgentID *string  `json:"requested_agent_id"`
	AssignedAgentID  *string  `json:"assigned_agent_id"`
	Status           string   `json:"status"`
	Runner           string   `json:"runner"`
	Output           *string  `json:"output"`
	ErrorMessage     *string  `json:"error_message"`
	SessionID        string   `json:"session_id"`
	UpdatedAt        string   `json:"updated_at"`
	CreatedAt        string   `json:"created_at"`
	Warnings         []string `json:"warnings,omitempty"`
}

type controlAgent struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Brand   string `json:"brand"`
	Engine  string `json:"engine"`
	Running []any  `json:"running"`
}

type controlApproval struct {
	SessionID  string          `json:"session_id"`
	ApprovalID string          `json:"approval_id"`
	Engine     string          `json:"engine"`
	AgentID    string          `json:"agent_id"`
	Tool       string          `json:"tool"`
	Risk       string          `json:"risk"`
	Summary    string          `json:"summary"`
	Input      json.RawMessage `json:"input"`
	CreatedAt  string          `json:"created_at"`
}

type controlHTTPError struct {
	Status int
	Body   string
}

func (e *controlHTTPError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

// refuseAgentDecision stops a process an agent started (it carries the
// session's id) from answering approval cards or accepting/rejecting a task
// review: those decisions belong to the user. The variable is not a
// credential - a process can unset it - so this is the honest-caller guard;
// the gate-side separation is that no agent tool offers approval at all and
// the shell blocklist refuses `amadeus approve`.
func refuseAgentDecision(getenv func(string) string, command string, args []string) error {
	session := strings.TrimSpace(getenv(callerenv.EnvSession))
	if session == "" {
		return nil
	}
	sub := ""
	if command == "task" && len(args) > 0 {
		sub = args[0]
	}
	if command == "approve" || sub == "review" || sub == "cancel" {
		return fmt.Errorf("%s bir ajan oturumunun içinden çalıştırılamaz: onay, inceleme ve iptal kararı kullanıcıya aittir", strings.TrimSpace(command+" "+sub))
	}
	if sub == "create" {
		for _, a := range args[1:] {
			if a == "--" {
				break
			}
			name := strings.TrimLeft(a, "-")
			if strings.HasPrefix(a, "-") && (name == "pre-approve" || strings.HasPrefix(name, "pre-approve=")) {
				return fmt.Errorf("task create --pre-approve bir ajan oturumunun içinden kullanılamaz: önceden onay vermek kullanıcıya aittir")
			}
		}
	}
	return nil
}

func runControl(ctx context.Context, command string, args []string, out, errOut io.Writer) error {
	if err := refuseAgentDecision(os.Getenv, command, args); err != nil {
		return err
	}
	cfg, err := loadControlConfig()
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	switch command {
	case "status":
		return runControlStatus(ctx, client, cfg, args, out, errOut)
	case "agents":
		return runControlAgents(ctx, client, cfg, args, out, errOut)
	case "tasks":
		return runControlTasks(ctx, client, cfg, args, out, errOut)
	case "task":
		return runControlTask(ctx, client, cfg, args, out, errOut)
	case "approvals":
		return runControlApprovals(ctx, client, cfg, args, out, errOut)
	case "approve":
		return runControlApprove(ctx, client, cfg, args, out, errOut)
	case "harness":
		return runControlHarness(ctx, client, cfg, args, out, errOut)
	default:
		return fmt.Errorf("bilinmeyen kontrol komutu %q", command)
	}
}

func loadControlConfig() (controlConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return controlConfig{}, fmt.Errorf("kullanıcı dizini bulunamadı: %w", err)
	}
	runtimePath := filepath.Join(home, "Library", "Application Support", "@amadeus", "dashboard", "runtime.json")
	return loadControlConfigFrom(runtimePath, os.Getenv, readControlKeychain)
}

func loadControlConfigFrom(runtimePath string, getenv func(string) string, readSecret func(string) (string, error)) (controlConfig, error) {
	runtime := controlRuntime{}
	data, err := os.ReadFile(runtimePath)
	if err == nil {
		if err := json.Unmarshal(data, &runtime); err != nil {
			return controlConfig{}, fmt.Errorf("runtime config okunamadı: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return controlConfig{}, fmt.Errorf("runtime config okunamadı: %w", err)
	}

	value := func(keys ...string) string {
		for _, key := range keys {
			if v := strings.TrimSpace(getenv(key)); v != "" {
				return v
			}
		}
		for _, key := range keys {
			if v := strings.TrimSpace(runtime[key]); v != "" {
				return v
			}
		}
		return ""
	}
	secret := func(envKeys []string, serviceKey string) (string, error) {
		if v := value(envKeys...); v != "" {
			return v, nil
		}
		service := strings.TrimSpace(runtime[serviceKey])
		if service == "" {
			return "", nil
		}
		v, err := readSecret(service)
		if err != nil {
			return "", fmt.Errorf("Anahtar Zinciri kaydı okunamadı (%s): %w", serviceKey, err)
		}
		return strings.TrimSpace(v), nil
	}

	cfg := controlConfig{
		apiURL:     value("AMADEUS_API_URL", "AMADEUS_TASKS_VPS_URL"),
		gatewayURL: value("AMADEUS_GATEWAY_URL"),
	}
	if cfg.apiURL == "" {
		cfg.apiURL = "http://127.0.0.1:3100"
	}
	if cfg.gatewayURL == "" {
		cfg.gatewayURL = "http://127.0.0.1:8080"
	}
	if cfg.tasksToken, err = secret([]string{"AMADEUS_TASKS_TOKEN"}, "AMADEUS_TASKS_TOKEN_KEYCHAIN_SERVICE"); err != nil {
		return controlConfig{}, err
	}
	if cfg.reviewerToken, err = secret([]string{"AMADEUS_REVIEWER_TOKEN"}, "AMADEUS_REVIEWER_TOKEN_KEYCHAIN_SERVICE"); err != nil {
		return controlConfig{}, err
	}
	if cfg.gatewayToken, err = secret([]string{"AMADEUS_GATEWAY_TOKEN", "AMADEUS_TOKEN"}, "AMADEUS_GATEWAY_TOKEN_KEYCHAIN_SERVICE"); err != nil {
		return controlConfig{}, err
	}
	if cfg.apiURL, err = secureControlBaseURL(cfg.apiURL); err != nil {
		return controlConfig{}, fmt.Errorf("dashboard API: %w", err)
	}
	if cfg.gatewayURL, err = secureControlBaseURL(cfg.gatewayURL); err != nil {
		return controlConfig{}, fmt.Errorf("gateway: %w", err)
	}
	return cfg, nil
}

func readControlKeychain(service string) (string, error) {
	cmd := exec.Command("/usr/bin/security", "find-generic-password", "-w", "-s", service)
	cmd.Stderr = io.Discard
	data, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func secureControlBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme == "" || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("geçersiz adres %q", raw)
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", fmt.Errorf("loopback dışındaki adres HTTPS kullanmalı: %s", u.Redacted())
	}
	return u.String(), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runControlStatus(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	if len(args) != 0 {
		return fmt.Errorf("status ek argüman kabul etmiyor")
	}
	type target struct {
		URL   string `json:"url"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
	}
	result := struct {
		API     target `json:"api"`
		Gateway target `json:"gateway"`
	}{API: target{URL: cfg.apiURL}, Gateway: target{URL: cfg.gatewayURL}}

	if _, err := controlRequest(ctx, client, cfg.apiURL, cfg.tasksToken, http.MethodGet, "/", nil); err != nil {
		result.API.Error = err.Error()
	} else {
		result.API.OK = true
	}
	if _, err := controlRequest(ctx, client, cfg.gatewayURL, cfg.gatewayToken, http.MethodGet, "/v1/agents", nil); err != nil {
		result.Gateway.Error = err.Error()
	} else {
		result.Gateway.OK = true
	}
	if jsonOut {
		if err := writeControlJSON(out, result); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(out, "dashboard\t%s\t%s\n", healthWord(result.API.OK), result.API.URL)
		fmt.Fprintf(out, "gateway\t%s\t%s\n", healthWord(result.Gateway.OK), result.Gateway.URL)
		if result.API.Error != "" {
			fmt.Fprintln(errOut, "dashboard:", result.API.Error)
		}
		if result.Gateway.Error != "" {
			fmt.Fprintln(errOut, "gateway:", result.Gateway.Error)
		}
	}
	if !result.API.OK || !result.Gateway.OK {
		return errSilent{fmt.Errorf("bir veya daha fazla servis erişilemiyor")}
	}
	return nil
}

func healthWord(ok bool) string {
	if ok {
		return "sağlıklı"
	}
	return "erişilemiyor"
}

func runControlAgents(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, _ io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	if len(args) != 0 {
		return fmt.Errorf("agents ek argüman kabul etmiyor")
	}
	data, err := controlRequest(ctx, client, cfg.gatewayURL, cfg.gatewayToken, http.MethodGet, "/v1/agents", nil)
	if err != nil {
		return err
	}
	var agents []controlAgent
	if err := json.Unmarshal(data, &agents); err != nil {
		return fmt.Errorf("ajan yanıtı çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, agents)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tAD\tMARKA\tMOTOR\tÇALIŞAN")
	for _, agent := range agents {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\n", agent.ID, agent.Name, agent.Brand, orDash(agent.Engine), len(agent.Running))
	}
	return w.Flush()
}

func runControlTasks(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	fs := flag.NewFlagSet("tasks", flag.ContinueOnError)
	fs.SetOutput(errOut)
	status := fs.String("status", "", "duruma göre filtrele")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("tasks konumsal argüman kabul etmiyor")
	}
	path := "/tasks"
	if *status != "" {
		path += "?status=" + url.QueryEscape(*status)
	}
	data, err := controlRequest(ctx, client, cfg.apiURL, cfg.tasksToken, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	var tasks []controlTask
	if err := json.Unmarshal(data, &tasks); err != nil {
		return fmt.Errorf("görev yanıtı çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, tasks)
	}
	return writeTasksTable(out, tasks)
}

func runControlTask(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("task alt komutu gerekli: show, create, cancel veya review")
	}
	switch args[0] {
	case "show":
		return runControlTaskShow(ctx, client, cfg, args[1:], out)
	case "create":
		return runControlTaskCreate(ctx, client, cfg, args[1:], out, errOut)
	case "cancel":
		return runControlTaskCancel(ctx, client, cfg, args[1:], out, errOut)
	case "review":
		return runControlTaskReview(ctx, client, cfg, args[1:], out, errOut)
	default:
		return fmt.Errorf("bilinmeyen task alt komutu %q", args[0])
	}
}

func runControlTaskShow(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	id, err := oneTaskID(args)
	if err != nil {
		return err
	}
	task, err := getControlTask(ctx, client, cfg, id)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeControlJSON(out, task)
	}
	writeTaskDetail(out, task)
	return nil
}

func runControlTaskCreate(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	fs := flag.NewFlagSet("task create", flag.ContinueOnError)
	fs.SetOutput(errOut)
	prompt := fs.String("p", "", "görev istemi")
	agent := fs.String("agent", "", "ajan kimliği")
	runner := fs.String("runner", "desktop", "desktop, server veya any")
	profile := fs.String("verification-profile", "", "doğrulama profili")
	var preApproved stringList
	fs.Var(&preApproved, "pre-approve", "önceden izin verilen araç imzası; tekrarlanabilir")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if fs.NArg() != 0 || strings.TrimSpace(*prompt) == "" {
		return fmt.Errorf("task create -p <istem> gerektirir")
	}
	body := map[string]any{"prompt": *prompt, "runner": *runner, "mode": "single"}
	if *agent != "" {
		body["agent_id"] = *agent
	}
	if *profile != "" {
		body["verification_profile"] = *profile
	}
	if len(preApproved) > 0 {
		body["pre_approved"] = []string(preApproved)
	}
	data, err := controlRequest(ctx, client, cfg.apiURL, cfg.tasksToken, http.MethodPost, "/tasks", body)
	if err != nil {
		return err
	}
	var task controlTask
	if err := json.Unmarshal(data, &task); err != nil {
		return fmt.Errorf("oluşturulan görev çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, task)
	}
	fmt.Fprintf(out, "TSK-%03d oluşturuldu · %s · %s\n", task.ID, task.Status, task.Runner)
	for _, warning := range task.Warnings {
		fmt.Fprintln(out, "uyarı:", warning)
	}
	return nil
}

func runControlTaskCancel(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	args = moveLeadingIDAfterFlags(args)
	fs := flag.NewFlagSet("task cancel", flag.ContinueOnError)
	fs.SetOutput(errOut)
	yes := fs.Bool("yes", false, "geri alınamaz iptali onayla")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if !*yes {
		return fmt.Errorf("iptal terminal durumuna geçirir; onay için --yes kullanın")
	}
	id, err := oneTaskID(fs.Args())
	if err != nil {
		return err
	}
	data, err := controlRequest(ctx, client, cfg.apiURL, cfg.tasksToken, http.MethodPost, fmt.Sprintf("/tasks/%d/cancel", id), map[string]any{})
	if err != nil {
		return err
	}
	var task controlTask
	if err := json.Unmarshal(data, &task); err != nil {
		return fmt.Errorf("iptal yanıtı çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, task)
	}
	fmt.Fprintf(out, "TSK-%03d iptal edildi · %s\n", task.ID, task.Status)
	return nil
}

func runControlTaskReview(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	args = moveLeadingIDAfterFlags(args)
	fs := flag.NewFlagSet("task review", flag.ContinueOnError)
	fs.SetOutput(errOut)
	accept := fs.Bool("accept", false, "sonucu kabul et")
	reject := fs.Bool("reject", false, "sonucu reddet")
	evidence := fs.String("evidence", "", "inceleme kanıtı")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if *accept == *reject {
		return fmt.Errorf("tam olarak biri gerekli: --accept veya --reject")
	}
	if strings.TrimSpace(*evidence) == "" {
		return fmt.Errorf("-evidence boş olamaz")
	}
	id, err := oneTaskID(fs.Args())
	if err != nil {
		return err
	}
	task, err := getControlTask(ctx, client, cfg, id)
	if err != nil {
		return err
	}
	if cfg.reviewerToken == "" {
		return fmt.Errorf("inceleme anahtarı bulunamadı; AMADEUS_REVIEWER_TOKEN veya runtime Anahtar Zinciri kaydı gerekli")
	}
	body := map[string]any{
		"accepted":            *accept,
		"evidence":            *evidence,
		"expected_updated_at": task.UpdatedAt,
	}
	data, err := controlRequest(ctx, client, cfg.apiURL, cfg.reviewerToken, http.MethodPost, fmt.Sprintf("/tasks/%d/review", id), body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &task); err != nil {
		return fmt.Errorf("inceleme yanıtı çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, task)
	}
	decision := "reddedildi"
	if *accept {
		decision = "kabul edildi"
	}
	fmt.Fprintf(out, "TSK-%03d %s · %s\n", task.ID, decision, task.Status)
	return nil
}

func runControlApprovals(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, _ io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	if len(args) != 0 {
		return fmt.Errorf("approvals ek argüman kabul etmiyor")
	}
	data, err := controlRequest(ctx, client, cfg.gatewayURL, cfg.gatewayToken, http.MethodGet, "/v1/harness/sessions?state=pending", nil)
	if err != nil {
		return err
	}
	var body struct {
		Sessions []controlApproval `json:"sessions"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return fmt.Errorf("onay yanıtı çözümlenemedi: %w", err)
	}
	if jsonOut {
		return writeControlJSON(out, body.Sessions)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ONAY\tOTURUM\tMOTOR\tAJAN\tARAÇ\tRİSK\tÖZET")
	for _, approval := range body.Sessions {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", approval.ApprovalID, approval.SessionID, approval.Engine, orDash(approval.AgentID), approval.Tool, approval.Risk, oneLine(approval.Summary, 60))
	}
	return w.Flush()
}

func runControlApprove(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	args = moveLeadingIDAfterFlags(args)
	fs := flag.NewFlagSet("approve", flag.ContinueOnError)
	fs.SetOutput(errOut)
	decision := fs.String("decision", "", "once, session, always veya deny")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if *decision != "once" && *decision != "session" && *decision != "always" && *decision != "deny" {
		return fmt.Errorf("-decision once, session, always veya deny olmalı")
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		return fmt.Errorf("approve <onay-id> -decision <karar> gerektirir")
	}
	approvalID := fs.Arg(0)
	data, err := controlRequest(ctx, client, cfg.gatewayURL, cfg.gatewayToken, http.MethodPost, "/v1/harness/approvals/"+url.PathEscape(approvalID), map[string]any{"decision": *decision})
	if err != nil {
		return err
	}
	if jsonOut {
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return fmt.Errorf("onay kararı çözümlenemedi: %w", err)
		}
		return writeControlJSON(out, value)
	}
	fmt.Fprintf(out, "%s → %s\n", approvalID, *decision)
	return nil
}

func runControlHarness(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] != "fork" {
		return fmt.Errorf("harness alt komutu: fork")
	}
	return runControlHarnessFork(ctx, client, cfg, args[1:], out, errOut)
}

// runControlHarnessFork opens a branch of a native harness session at a
// completed turn (the last one without -turn) and prints the new session id
// (H2.8d). The branch goes on with ordinary harness turns under that id.
func runControlHarnessFork(ctx context.Context, client *http.Client, cfg controlConfig, args []string, out, errOut io.Writer) error {
	jsonOut, args := takeJSONFlag(args)
	fs := flag.NewFlagSet("harness fork", flag.ContinueOnError)
	fs.SetOutput(errOut)
	session := fs.String("session", "", "dallanacak native harness oturumu")
	turn := fs.String("turn", "", "dalın dahil edeceği son tamamlanmış tur (boşsa oturumun sonu)")
	newSession := fs.String("new-session", "", "dalın oturum kimliği (boşsa gateway üretir)")
	if err := fs.Parse(args); err != nil {
		return errSilent{err}
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("harness fork konumsal argüman kabul etmiyor")
	}
	if strings.TrimSpace(*session) == "" {
		return fmt.Errorf("harness fork -session <id> gerektirir")
	}
	body := map[string]string{}
	if v := strings.TrimSpace(*turn); v != "" {
		body["turn_id"] = v
	}
	if v := strings.TrimSpace(*newSession); v != "" {
		body["new_session_id"] = v
	}
	data, err := controlRequest(ctx, client, cfg.gatewayURL, cfg.gatewayToken, http.MethodPost,
		"/v1/harness/sessions/"+url.PathEscape(strings.TrimSpace(*session))+"/fork", body)
	if err != nil {
		return err
	}
	var result struct {
		SessionID  string `json:"session_id"`
		ForkedFrom struct {
			SessionID string `json:"session_id"`
			TurnID    string `json:"turn_id,omitempty"`
		} `json:"forked_from"`
		Messages int `json:"messages"`
	}
	if err := json.Unmarshal(data, &result); err != nil || result.SessionID == "" {
		return fmt.Errorf("dallanma yanıtı çözümlenemedi: %s", oneLine(string(data), 200))
	}
	if jsonOut {
		return writeControlJSON(out, result)
	}
	fmt.Fprintln(out, result.SessionID)
	return nil
}

func getControlTask(ctx context.Context, client *http.Client, cfg controlConfig, id int) (controlTask, error) {
	data, err := controlRequest(ctx, client, cfg.apiURL, cfg.tasksToken, http.MethodGet, fmt.Sprintf("/tasks/%d", id), nil)
	if err != nil {
		return controlTask{}, err
	}
	var task controlTask
	if err := json.Unmarshal(data, &task); err != nil {
		return controlTask{}, fmt.Errorf("görev yanıtı çözümlenemedi: %w", err)
	}
	return task, nil
}

func controlRequest(ctx context.Context, client *http.Client, baseURL, token, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("istek kodlanamadı: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("istek hazırlanamadı: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s erişilemedi: %w", baseURL, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, controlResponseLimit))
	if err != nil {
		return nil, fmt.Errorf("yanıt okunamadı: %w", err)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &controlHTTPError{Status: res.StatusCode, Body: controlErrorText(data)}
	}
	return data, nil
}

func controlErrorText(data []byte) string {
	var body struct {
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(data, &body) == nil {
		if text, ok := body.Message.(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
		if body.Error != "" {
			return body.Error
		}
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return "boş hata yanıtı"
	}
	return oneLine(text, 500)
}

func takeJSONFlag(args []string) (bool, []string) {
	out := make([]string, 0, len(args))
	found := false
	for _, arg := range args {
		if arg == "--json" || arg == "-json" {
			found = true
			continue
		}
		out = append(out, arg)
	}
	return found, out
}

// The standard flag package stops at the first positional argument. These
// commands read more naturally as `task review TSK-1 --accept ...`, so accept
// that documented order as well as the traditional flags-first form.
func moveLeadingIDAfterFlags(args []string) []string {
	if len(args) < 2 || strings.HasPrefix(args[0], "-") {
		return args
	}
	return append(append([]string{}, args[1:]...), args[0])
}

func oneTaskID(args []string) (int, error) {
	if len(args) != 1 {
		return 0, fmt.Errorf("tek bir görev kimliği gerekli")
	}
	raw := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(args[0])), "TSK-")
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("geçersiz görev kimliği %q", args[0])
	}
	return id, nil
}

func writeControlJSON(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func writeTasksTable(out io.Writer, tasks []controlTask) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "GÖREV\tDURUM\tAJAN\tRUNNER\tGÜNCELLEME\tİSTEM")
	for _, task := range tasks {
		agent := pointerOr(task.AssignedAgentID, pointerOr(task.RequestedAgentID, "-"))
		fmt.Fprintf(w, "TSK-%03d\t%s\t%s\t%s\t%s\t%s\n", task.ID, task.Status, agent, orDash(task.Runner), task.UpdatedAt, oneLine(task.Prompt, 70))
	}
	return w.Flush()
}

func writeTaskDetail(out io.Writer, task controlTask) {
	fmt.Fprintf(out, "TSK-%03d · %s\n", task.ID, task.Status)
	fmt.Fprintf(out, "ajan: %s\n", pointerOr(task.AssignedAgentID, pointerOr(task.RequestedAgentID, "-")))
	fmt.Fprintf(out, "runner: %s\n", orDash(task.Runner))
	fmt.Fprintf(out, "güncelleme: %s\n", task.UpdatedAt)
	fmt.Fprintf(out, "istem: %s\n", task.Prompt)
	if task.Output != nil {
		fmt.Fprintf(out, "çıktı: %s\n", *task.Output)
	}
	if task.ErrorMessage != nil {
		fmt.Fprintf(out, "durum notu: %s\n", *task.ErrorMessage)
	}
}

func pointerOr(value *string, fallback string) string {
	if value == nil || strings.TrimSpace(*value) == "" {
		return fallback
	}
	return *value
}

func oneLine(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-1]) + "…"
}
