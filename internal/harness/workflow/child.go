package workflow

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dop251/goja"
)

// The child's half. It opens no file, no socket and no process: the script
// reaches the outside only through the messages below.

const (
	scriptName = "workflow"
	// The script is the body of an async function. The prefix stays on the
	// script's first line, so line numbers are the script's own.
	scriptPrefix = "(async () => {"
	scriptSuffix = "\n})()"
)

// ChildMain is the whole workflow-run sub-command. It does nothing when it was
// not started by a parent: with arguments, on a terminal, or without a run
// message on stdin. It returns the process's exit code.
func ChildMain(args []string, in *os.File, out io.Writer) int {
	if len(args) > 0 {
		return 0
	}
	if info, err := in.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
		return 0
	}
	dec := json.NewDecoder(in)
	var run message
	if err := dec.Decode(&run); err != nil || run.T != msgRun {
		return 0
	}
	// One slot for every call a run may have in flight, so the reader never
	// blocks and the parent's end of stdin is always noticed.
	results := make(chan message, 1024)
	go func() {
		for {
			var m message
			if err := dec.Decode(&m); err != nil {
				// The parent is gone: nobody waits for this run.
				os.Exit(0)
			}
			results <- m
		}
	}()
	if run.MemLimit > 0 {
		go watchMemory(run.MemLimit)
	}
	var mu sync.Mutex
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	send := func(m message) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(m); err != nil {
			os.Exit(1)
		}
	}
	send(runScript(run, results, send))
	// The parent kills the process once it has read the result; waiting here
	// keeps the pipe whole until then.
	for range results {
	}
	return 0
}

// watchMemory ends the process when its heap and stacks pass limit.
func watchMemory(limit uint64) {
	debug.SetMemoryLimit(int64(limit / 4 * 3))
	var stats runtime.MemStats
	for range time.Tick(10 * time.Millisecond) {
		runtime.ReadMemStats(&stats)
		if stats.HeapAlloc+stats.StackInuse > limit {
			os.Exit(exitMemory)
		}
	}
}

type pendingCall struct {
	resolve, reject func(any) error
	at              string // where the script made the call, "line:column"
	parse           bool   // the answer is JSON, handed over as a value
}

type script struct {
	vm        *goja.Runtime
	stringify goja.Callable
	parse     goja.Callable
	errorCtor goja.Value
	send      func(message)
	names     []string
	funcs     map[string]goja.Value
	pending   map[int]pendingCall
	nextID    int
	logLines  int
	logBytes  int
}

// Get, Set, Has, Delete and Keys make `tools` (goja.DynamicObject).
func (s *script) Get(key string) goja.Value {
	// "then" must stay absent, or returning `tools` would be awaited.
	if key == "then" || key == "toJSON" || key == "toString" || key == "valueOf" {
		return nil
	}
	if f, ok := s.funcs[key]; ok {
		return f
	}
	return s.vm.ToValue(func(goja.FunctionCall) goja.Value {
		panic(s.vm.NewTypeError("tools.%s yok: yalnız %s kullanılabilir", key, strings.Join(s.names, ", ")))
	})
}
func (s *script) Set(string, goja.Value) bool { return false }
func (s *script) Has(key string) bool         { return slices.Contains(s.names, key) }
func (s *script) Delete(string) bool          { return false }
func (s *script) Keys() []string              { return slices.Clone(s.names) }

func (s *script) call(name string) func(goja.FunctionCall) goja.Value {
	return func(fc goja.FunctionCall) goja.Value {
		args := "{}"
		if a := fc.Argument(0); !goja.IsUndefined(a) && !goja.IsNull(a) {
			v, err := s.stringify(goja.Undefined(), a)
			if err != nil || goja.IsUndefined(v) {
				panic(s.vm.NewTypeError("tools.%s: argüman JSON'a çevrilemedi", name))
			}
			args = v.String()
		}
		if !strings.HasPrefix(args, "{") {
			panic(s.vm.NewTypeError("tools.%s: argüman bir nesne olmalı", name))
		}
		if len(args) > maxArgsBytes {
			panic(s.vm.NewTypeError("tools.%s: argüman çok büyük", name))
		}
		return s.request(name, args, false)
	}
}

// request sends one call to the parent and returns the promise of its answer.
func (s *script) request(name, args string, parse bool) goja.Value {
	promise, resolve, reject := s.vm.NewPromise()
	s.nextID++
	c := pendingCall{resolve: resolve, reject: reject, parse: parse}
	for _, f := range s.vm.CaptureCallStack(4, nil) {
		if f.SrcName() == scriptName {
			p := f.Position()
			c.at = position(p.Line, p.Column)
			break
		}
	}
	s.pending[s.nextID] = c
	s.send(message{T: msgCall, ID: s.nextID, Tool: name, Args: json.RawMessage(args)})
	return s.vm.ToValue(promise)
}

// explore is explore(query, options), agent is agent(task, options).
func (s *script) explore(fc goja.FunctionCall) goja.Value { return s.ask(ExploreCall, "query", fc) }
func (s *script) agent(fc goja.FunctionCall) goja.Value   { return s.ask(AgentCall, "task", fc) }

// ask sends name(text, options) as one flat object, the text under key, to the
// parent, which decides whether there is such a call and what the options may say.
func (s *script) ask(name, key string, fc goja.FunctionCall) goja.Value {
	first := fc.Argument(0)
	if _, ok := first.Export().(string); !ok {
		panic(s.vm.NewTypeError("%s: %s bir string olmalı", name, key))
	}
	in := s.vm.NewObject()
	if opts := fc.Argument(1); !goja.IsUndefined(opts) && !goja.IsNull(opts) {
		o, ok := opts.(*goja.Object)
		if !ok || o.ClassName() != "Object" {
			panic(s.vm.NewTypeError("%s: seçenekler bir nesne olmalı", name))
		}
		for _, option := range o.Keys() {
			_ = in.Set(option, o.Get(option))
		}
	}
	// Last, so an option cannot replace it.
	_ = in.Set(key, first)
	v, err := s.stringify(goja.Undefined(), in)
	if err != nil || goja.IsUndefined(v) || len(v.String()) > maxArgsBytes {
		panic(s.vm.NewTypeError("%s: argümanlar JSON'a çevrilemedi ya da çok büyük", name))
	}
	return s.request(name, v.String(), true)
}

// text is v as one piece of text: a string as it is, anything else as JSON,
// else its String().
func (s *script) text(v goja.Value) string {
	out := "[yazdırılamadı]"
	s.vm.Try(func() {
		if _, ok := v.Export().(string); !ok {
			if _, isErr := errorObject(v); !isErr {
				if j, err := s.stringify(goja.Undefined(), v); err == nil && !goja.IsUndefined(j) {
					out = j.String()
					return
				}
			}
		}
		out = v.String()
	})
	return out
}

func (s *script) log(fc goja.FunctionCall) goja.Value {
	if s.logLines > maxLogLines || s.logBytes >= maxLogBytes {
		return goja.Undefined()
	}
	parts := make([]string, len(fc.Arguments))
	for i, a := range fc.Arguments {
		parts[i] = s.text(a)
	}
	line := strings.Join(parts, " ")
	s.logLines++
	// One line past the limit is sent, so the parent knows something was cut.
	line = cut(line, maxLogBytes-s.logBytes+1)
	s.logBytes += len(line)
	s.send(message{T: msgLog, Text: line})
	return goja.Undefined()
}

func errorObject(v goja.Value) (*goja.Object, bool) {
	o, ok := v.(*goja.Object)
	if !ok || o.ClassName() != "Error" {
		return nil, false
	}
	return o, true
}

var (
	framePos  = regexp.MustCompile(`workflow:(\d+):(\d+)`)
	syntaxPos = regexp.MustCompile(`^(?:SyntaxError: )?(.*) at workflow:(\d+):(\d+)`)
	usesLoad  = regexp.MustCompile(`\b(import|require)\b`)
)

// position is "line:column" in the script's own terms.
func position(line, column int) string {
	if line == 1 {
		column = max(1, column-len(scriptPrefix))
	}
	return strconv.Itoa(line) + ":" + strconv.Itoa(column)
}

func withPosition(text, at string) string {
	line, column, ok := strings.Cut(at, ":")
	if !ok {
		return text
	}
	return fmt.Sprintf("%s (satır %s, sütun %s)", text, line, column)
}

// describe is the note of an uncaught error.
func (s *script) describe(reason goja.Value) string {
	text, at := "bilinmeyen hata", ""
	s.vm.Try(func() {
		if reason == nil {
			return
		}
		text = reason.String()
		o, ok := reason.(*goja.Object)
		if !ok {
			return
		}
		if stack := o.Get("stack"); stack != nil {
			if m := framePos.FindStringSubmatch(stack.String()); m != nil {
				line, _ := strconv.Atoi(m[1])
				column, _ := strconv.Atoi(m[2])
				at = position(line, column)
			}
		}
		if v := o.Get("at"); v != nil && !goja.IsUndefined(v) {
			at = v.String()
		}
	})
	return withPosition(cut(text, 4000), at)
}

func syntaxNote(err error, source string) string {
	note := err.Error()
	// goja words it "SyntaxError: <message> at workflow:L:C".
	if m := syntaxPos.FindStringSubmatch(note); m != nil {
		line, _ := strconv.Atoi(m[2])
		column, _ := strconv.Atoi(m[3])
		note = withPosition("sözdizimi hatası: "+m[1], position(line, column))
	}
	if usesLoad.MatchString(source) {
		note += " (import ve require kullanılamaz)"
	}
	return note
}

func runScript(run message, results <-chan message, send func(message)) (done message) {
	fail := func(note string) message { return message{T: msgDone, Status: StatusError, Note: note} }
	defer func() {
		if p := recover(); p != nil {
			done = fail(cut(fmt.Sprintf("yorumlayıcı durdu: %v", p), 4000))
		}
	}()
	vm := goja.New()
	vm.SetMaxCallStackSize(10_000)
	s := &script{vm: vm, send: send, names: run.Tools, funcs: map[string]goja.Value{}, pending: map[int]pendingCall{}, errorCtor: vm.Get("Error")}
	// Taken before the script runs, so it cannot replace it.
	s.stringify, _ = goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("stringify"))
	s.parse, _ = goja.AssertFunction(vm.Get("JSON").ToObject(vm).Get("parse"))
	for _, name := range s.names {
		s.funcs[name] = vm.ToValue(s.call(name))
	}
	if err := vm.Set("tools", vm.NewDynamicObject(s)); err != nil {
		return fail(err.Error())
	}
	if err := vm.Set("explore", s.explore); err != nil {
		return fail(err.Error())
	}
	if err := vm.Set("agent", s.agent); err != nil {
		return fail(err.Error())
	}
	if err := vm.Set("log", s.log); err != nil {
		return fail(err.Error())
	}
	program, err := goja.Compile(scriptName, scriptPrefix+run.Script+scriptSuffix, false)
	if err != nil {
		return fail(syntaxNote(err, run.Script))
	}
	value, err := vm.RunProgram(program)
	if err != nil {
		return fail(cut(err.Error(), 4000))
	}
	promise, ok := value.Export().(*goja.Promise)
	if !ok {
		return fail("betik bir fonksiyon gövdesi olmalı")
	}
	for promise.State() == goja.PromiseStatePending {
		if len(s.pending) == 0 {
			return fail("betik hiç çözülmeyecek bir sözü bekliyor")
		}
		m := <-results
		c, found := s.pending[m.ID]
		if m.T != msgResult || !found {
			continue
		}
		delete(s.pending, m.ID)
		if m.OK {
			value := vm.ToValue(m.Text)
			if c.parse {
				if parsed, perr := s.parse(goja.Undefined(), value); perr == nil {
					value = parsed
				}
			}
			err = c.resolve(value)
		} else {
			var reason *goja.Object
			reason, err = vm.New(s.errorCtor, vm.ToValue(m.Text))
			if err == nil {
				_ = reason.DefineDataProperty("at", vm.ToValue(c.at), goja.FLAG_TRUE, goja.FLAG_TRUE, goja.FLAG_FALSE)
				err = c.reject(reason)
			}
		}
		if err != nil {
			return fail(cut(err.Error(), 4000))
		}
	}
	if promise.State() == goja.PromiseStateRejected {
		return fail(s.describe(promise.Result()))
	}
	done = message{T: msgDone, Status: StatusOK}
	done.Result, done.Note = s.result(promise.Result())
	return done
}

// result is the script's return value as JSON: null for undefined, its String()
// when it cannot be JSON, cut to maxResultBytes (then a string, with a note).
func (s *script) result(v goja.Value) (json.RawMessage, string) {
	if v == nil || goja.IsUndefined(v) {
		return nil, ""
	}
	text, isJSON := "", false
	s.vm.Try(func() {
		if j, err := s.stringify(goja.Undefined(), v); err == nil && !goja.IsUndefined(j) {
			text, isJSON = j.String(), true
		}
	})
	if !isJSON {
		text = s.text(v)
	}
	note := ""
	if len(text) > maxResultBytes {
		text, isJSON, note = cut(text, maxResultBytes), false, "dönen değer çok büyük, kırpıldı"
	}
	if isJSON && json.Valid([]byte(text)) {
		return json.RawMessage(text), note
	}
	raw, _ := json.Marshal(text)
	return raw, note
}

// cut is s cut to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n = max(n, 0)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
