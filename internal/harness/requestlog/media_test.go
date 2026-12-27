package requestlog

import (
	"reflect"
	"strings"
	"testing"

	"amadeus/internal/harness"
)

// H2.9a-2: image references round-trip; a message without them encodes as
// before the field existed.
func TestCodecCarriesMediaReferences(t *testing.T) {
	plain := harness.Message{Role: harness.RoleTool, Content: "özet", ToolCallID: "t1"}
	enc, err := encodeMessage(plain)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"role":"tool","content":"özet","tool_call_id":"t1"}`; string(enc) != want {
		t.Fatalf("plain message encodes as %s, want %s", enc, want)
	}
	withMedia := plain
	withMedia.Media = []harness.MediaRef{
		{MIME: "image/png", SHA256: strings.Repeat("a", 64), Width: 3, Height: 4, Bytes: 99, Name: "x.png"},
		{MIME: "image/jpeg", SHA256: strings.Repeat("b", 64), Width: 1, Height: 2, Bytes: 7},
	}
	enc, err = encodeMessage(withMedia)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMessages(append(append([]byte("["), enc...), ']'))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got[0], withMedia) {
		t.Fatalf("round trip\n got %+v\nwant %+v", got[0], withMedia)
	}
}

// A reference whose Name is a full path (old or hand-edited) keeps only the
// file name in the request log, written or read back.
func TestCodecDropsDirectoryOfMediaName(t *testing.T) {
	m := harness.Message{Role: harness.RoleTool, Content: "özet", ToolCallID: "t1", Media: []harness.MediaRef{
		{MIME: "image/png", SHA256: strings.Repeat("a", 64), Width: 3, Height: 4, Bytes: 99, Name: "/home/kisi/gizli/x.png"},
	}}
	enc, err := encodeMessage(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(enc), "kisi") || !strings.Contains(string(enc), `"name":"x.png"`) {
		t.Fatalf("encoded = %s", enc)
	}
	stored := `[{"role":"tool","content":"özet","tool_call_id":"t1","media":[{"mime":"image/png","sha256":"` +
		strings.Repeat("a", 64) + `","width":3,"height":4,"bytes":99,"name":"C:\\Users\\kisi\\x.png"}]}]`
	got, err := decodeMessages([]byte(stored))
	if err != nil {
		t.Fatal(err)
	}
	if name := got[0].Media[0].Name; name != "x.png" {
		t.Fatalf("decoded name = %q, want x.png", name)
	}
}
