package main

// `amadeus perms` (H5.1c): try the permission rules without a gateway.
//
//   - check: what the blocklist, the rules and the approval mode say about one
//     call, as JSON. The standing permissions (allowlist.json) are deliberately
//     not read, so the answer is about the rules, not about what someone once
//     clicked "always" on.
//   - validate: load a rules file the way the gateway does and list every rule
//     that is not loaded, with the reason; exit 1 when there is one.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"amadeus/internal/agents"
	"amadeus/internal/harness/approval"
	"amadeus/internal/harness/tools"
)

func runPerms(args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errors.New("kullanım: amadeus perms check [bayraklar] -- <komut…> | amadeus perms validate [dosya]")
	}
	switch args[0] {
	case "check":
		return runPermsCheck(args[1:], out, errOut)
	case "validate":
		return runPermsValidate(args[1:], out, errOut)
	default:
		return fmt.Errorf("bilinmeyen perms komutu %q (check ya da validate)", args[0])
	}
}

// permsCheckOutput is approval.Explanation plus what it was computed under.
type permsCheckOutput struct {
	approval.Explanation
	Mode string `json:"mode"`
	// AllowlistRead is always false: check never reads the standing
	// permissions, so "default" means "a grant or a card decides".
	AllowlistRead bool `json:"allowlist_read"`
}

func runPermsCheck(args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("perms check", flag.ContinueOnError)
	flags.SetOutput(errOut)
	mode := flags.String("mode", string(agents.ApprovalModeAsk), "onay modu: ask, auto_risky ya da full_auto")
	workdir := flags.String("workdir", "", "oturum kökü (cd/workdir ve auto_risky yol denetimi için; varsayılan: bulunulan dizin)")
	stateDir := flags.String("state-dir", filepath.Join(amadeusHome(), "harness"), "rules.json'ın bulunduğu durum dizini (gateway için onun -harness-dir'i)")
	rules := flags.String("rules", "", "kural dosyası (varsayılan: <state-dir>/rules.json)")
	tool := flags.String("tool", tools.ToolBash, "araç adı; Bash dışında -- sonrası aracın JSON girdisidir")
	if err := flags.Parse(args); err != nil {
		return errSilent{err}
	}
	rest := flags.Args()
	if len(rest) == 0 {
		return errors.New("perms check: -- sonrasında denenecek komut gerekli")
	}
	m := agents.ApprovalMode(*mode)
	if m == "" || !agents.ValidApprovalMode(m) {
		return fmt.Errorf("perms check: geçersiz mod %q (ask, auto_risky ya da full_auto)", *mode)
	}
	root := *workdir
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		root = wd
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	path := *rules
	if path == "" {
		path = filepath.Join(*stateDir, approval.RulesFileName)
	}

	name := tools.CanonicalToolName(*tool)
	var input []byte
	if name == tools.ToolBash {
		if input, err = json.Marshal(map[string]string{"command": strings.Join(rest, " ")}); err != nil {
			return err
		}
	} else {
		text := strings.Join(rest, " ")
		if !json.Valid([]byte(text)) {
			return fmt.Errorf("perms check: %s girdisi JSON olmalı", name)
		}
		input = []byte(text)
	}

	// No allowlist and nobody to ask: the gate answers from the blocklist,
	// the rules and the mode alone.
	rs := approval.NewRuleSet(path, nil)
	gate := approval.NewGate(approval.DenyAll, approval.WithRules(rs), approval.WithApprovalMode(m), approval.WithWorkdir(root))
	result := permsCheckOutput{Explanation: gate.Explain(tools.Call{Name: name, Input: input}), Mode: string(m)}
	if result.Signatures == nil {
		result.Signatures = []string{}
	}
	if result.Rules == nil {
		result.Rules = []string{}
	}
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	if result.Protected == nil {
		result.Protected = []approval.ProtectedUse{}
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(result)
}

func runPermsValidate(args []string, out, errOut io.Writer) error {
	flags := flag.NewFlagSet("perms validate", flag.ContinueOnError)
	flags.SetOutput(errOut)
	stateDir := flags.String("state-dir", filepath.Join(amadeusHome(), "harness"), "rules.json'ın bulunduğu durum dizini")
	if err := flags.Parse(args); err != nil {
		return errSilent{err}
	}
	path := filepath.Join(*stateDir, approval.RulesFileName)
	switch flags.NArg() {
	case 0:
	case 1:
		path = flags.Arg(0)
	default:
		return errors.New("perms validate: en çok bir dosya")
	}
	file, err := approval.ReadRuleFile(path)
	if err != nil {
		// The path stays out of the message: the user named it.
		var pathErr *fs.PathError
		switch {
		case errors.Is(err, os.ErrNotExist):
			return errors.New("perms validate: kural dosyası yok")
		case errors.As(err, &pathErr):
			return fmt.Errorf("perms validate: kural dosyası okunamadı: %v", pathErr.Err)
		}
		return fmt.Errorf("perms validate: kural dosyası yok sayılırdı: %v", err)
	}
	fmt.Fprintf(out, "yüklenen kural: %d\n", len(file.Rules))
	for _, r := range file.Rules {
		fmt.Fprintf(out, "  %s (%s %s)\n", r.ID, r.Decision, ruleScope(r))
	}
	for _, name := range file.Unknown {
		fmt.Fprintf(out, "uyarı: %s\n", approval.UnknownFieldWarning(name))
	}
	if len(file.Invalid) == 0 {
		return nil
	}
	fmt.Fprintf(out, "yüklenmeyen kural: %d\n", len(file.Invalid))
	for _, issue := range file.Invalid {
		fmt.Fprintf(out, "  %s\n", issue)
	}
	return errSilent{fmt.Errorf("%d geçersiz kural", len(file.Invalid))}
}

func ruleScope(r approval.Rule) string {
	if len(r.Prefix) == 0 {
		return r.Tool
	}
	return r.Tool + ": " + strings.Join(r.Prefix, " ")
}
