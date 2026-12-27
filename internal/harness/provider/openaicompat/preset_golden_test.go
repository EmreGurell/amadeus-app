package openaicompat

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Every preset's request without an effort, byte for byte (H3.6d): the files
// were written by the code before efforts existed, so a request that chose
// none, and the provider's prompt cache prefix with it, did not move.
func TestPresetGoldenRequestBodies(t *testing.T) {
	for _, name := range []string{"openrouter", "deepseek", "moonshot", "lmstudio", "openai-compat"} {
		srv, body := probeServer(t, sse(fixture(t, "no_usage.sse")))
		p := New(named(t, name), testKey, WithBaseURL(srv.URL+"/v1/"), WithHTTPClient(srv.Client()))
		if _, err := p.Complete(context.Background(), goldenRequest(mapMedia{}), nil); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("testdata", "request."+name+".golden.json")
		if *updateGolden {
			if err := os.WriteFile(path, *body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(*body, want) {
			t.Errorf("%s body\n got %s\nwant %s", name, *body, want)
		}
	}
}
