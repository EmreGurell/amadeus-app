package httpapi

import (
	"testing"

	"amadeus/internal/harness/engine"
)

func TestEnableAndStopLSP(t *testing.T) {
	var nilDeps *HarnessDeps
	nilDeps.EnableLSP(t.TempDir()) // no panic
	StopLSP(nilDeps)

	d := &HarnessDeps{Engine: &engine.Deps{}}
	StopLSP(d) // off: a no-op
	if d.Engine.LSP != nil {
		t.Fatal("LSP on by itself")
	}
	dir := t.TempDir()
	d.EnableLSP(dir)
	if d.Engine.LSP == nil || d.Engine.LSP.Pool == nil || d.Engine.LSP.Dir != dir {
		t.Fatalf("%+v", d.Engine.LSP)
	}
	StopLSP(d)
	StopLSP(d) // twice is fine
}

// H8.4b: the note after an edit needs the LSP tool and is never on by itself.
func TestEnableLSPAfterEditNeedsLSP(t *testing.T) {
	var nilDeps *HarnessDeps
	nilDeps.EnableLSPAfterEdit() // no panic
	d := &HarnessDeps{Engine: &engine.Deps{}}
	d.EnableLSPAfterEdit()
	if d.Engine.LSP != nil {
		t.Fatal("the note turned the tool on")
	}
	d.EnableLSP(t.TempDir())
	t.Cleanup(func() { StopLSP(d) })
	if d.Engine.LSP.AfterEdit != nil {
		t.Fatal("the note is on by itself")
	}
	d.EnableLSPAfterEdit()
	if d.Engine.LSP.AfterEdit == nil {
		t.Fatal("the note did not turn on")
	}
}
