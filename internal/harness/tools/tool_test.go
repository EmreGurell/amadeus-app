package tools

import (
	"encoding/json"
	"testing"
)

// TestResultHasRichContent covers the OA-02 addition (design doc 4.3) in
// isolation from mcpclient, which is the only real producer of a rich
// Result - the native Ok/Fail helpers must keep returning a Result that
// reports no rich content at all.
func TestResultHasRichContent(t *testing.T) {
	if Ok("merhaba").HasRichContent() {
		t.Fatal("Ok(...) reports rich content, want false")
	}
	if Fail(ClassNotFound, "x").HasRichContent() {
		t.Fatal("Fail(...) reports rich content, want false")
	}
	if (Result{}).HasRichContent() {
		t.Fatal("zero-value Result reports rich content, want false")
	}
	if !(Result{Content: []json.RawMessage{[]byte(`{}`)}}).HasRichContent() {
		t.Fatal("Result with one Content block reports no rich content, want true")
	}
	if !(Result{StructuredContent: json.RawMessage(`{}`)}).HasRichContent() {
		t.Fatal("Result with StructuredContent reports no rich content, want true")
	}
}
