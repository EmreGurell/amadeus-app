package mcpbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"amadeus/internal/agents"
	"amadeus/internal/harness/tools"
	"amadeus/internal/mcpmediation"
	"amadeus/internal/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// H8.3 against real SDK servers: a loopback HTTP one and a stdio helper
// process (this test binary re-executing itself), through the real client.

const runAsResourceServerEnv = "AMADEUS_MCPBRIDGE_TEST_RESOURCE_SERVER"

func TestMain(m *testing.M) {
	if os.Getenv(runAsResourceServerEnv) != "" {
		if err := newResourceTestServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

func newResourceTestServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "res-live", Version: "0.0.1"}, &mcp.ServerOptions{PageSize: 2})
	text := func(uri string, parts ...string) mcp.ResourceHandler {
		return func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			out := &mcp.ReadResourceResult{}
			for i, p := range parts {
				out.Contents = append(out.Contents, &mcp.ResourceContents{URI: fmt.Sprintf("%s#%d", uri, i), MIMEType: "text/plain", Text: p})
			}
			return out, nil
		}
	}
	for i := 0; i < 5; i++ { // ten resources over five pages of two
		uri := fmt.Sprintf("mem://notes/%d.md", i)
		server.AddResource(&mcp.Resource{URI: uri, Name: fmt.Sprintf("not %d", i), MIMEType: "text/markdown"}, text(uri, fmt.Sprintf("not içeriği %d", i)))
	}
	server.AddResource(&mcp.Resource{URI: "mem://multi", Name: "çok parça"}, text("mem://multi", "birinci", "ikinci"))
	server.AddResource(&mcp.Resource{URI: "mem://long", Name: "uzun"}, text("mem://long", "BAŞ\n"+strings.Repeat("orta satır\n", 10_000)+"SON"))
	server.AddResource(&mcp.Resource{URI: "mem://pic", Name: "resim"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "mem://pic", MIMEType: "image/png", Blob: pngBytes(20, 20)}}}, nil
	})
	server.AddResource(&mcp.Resource{URI: "mem://zip", Name: "arşiv"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "mem://zip", MIMEType: "application/zip", Blob: []byte("PK\x03\x04binary")}}}, nil
	})
	server.AddResource(&mcp.Resource{URI: "mem://boom", Name: "hatalı"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return nil, fmt.Errorf("sunucu patladı")
	})
	server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "mem://t/{id}", Name: "şablon"}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "şablon: " + req.Params.URI}}}, nil
	})
	return server
}

func pngBytes(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		img.Set(x, 0, color.RGBA{R: 200, A: 255})
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// liveConnections are the same server over two transports.
func liveConnections(t *testing.T) map[string]map[string]any {
	t.Helper()
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return newResourceTestServer() }, nil))
	t.Cleanup(srv.Close) // registered first, so it runs after the sessions close
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]map[string]any{
		"http":  {"transport": "http", "url": srv.URL},
		"stdio": {"transport": "stdio", "command": exe, "env": map[string]any{runAsResourceServerEnv: "1"}},
	}
}

func liveSkill(id string, connection map[string]any) skills.Skill {
	return skills.Skill{ID: id, Name: "Canlı " + id, Type: "mcp", Connection: connection, MCPPolicy: resPolicy(nil)}
}

func TestLiveBridgeListsAndReads(t *testing.T) {
	for name, connection := range liveConnections(t) {
		t.Run(name, func(t *testing.T) {
			table := skillTable(t, liveSkill("live", connection))
			m, err := Prepare(context.Background(), PrepareRequest{Agent: agents.Agent{ID: "coder", SkillIDs: []string{"live"}}, Skills: table, Workdir: "/w", Resources: true})
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			rec := &recordingRecorder{}

			s := decodeList(t, dispatch(t, m, rec, mcpmediation.ListResourcesTool, `{}`)).Servers[0]
			if s.Status != "ok" || len(s.Resources) != 10 || len(s.Templates) != 1 || s.Truncated {
				t.Fatalf("list = %+v (multi page: want 10 resources, 1 template)", s)
			}

			multi := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://multi"))
			if multi.IsError || strings.Index(multi.Output, "birinci") < 0 || strings.Index(multi.Output, "birinci") > strings.Index(multi.Output, "ikinci") {
				t.Fatalf("multi = %+v", multi)
			}
			if got := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://t/42")); !strings.Contains(got.Output, "şablon: mem://t/42") {
				t.Fatalf("template read = %q", got.Output)
			}
			pic := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://pic"))
			if !strings.Contains(strings.Join(contentStrings(pic), ""), `"type":"image"`) {
				t.Fatalf("image read = %+v", pic)
			}
			zip := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://zip"))
			if !strings.Contains(zip.Output, "application/zip") || strings.Contains(strings.Join(contentStrings(zip), ""), "PK") || strings.Contains(zip.Output, "PK\x03") {
				t.Fatalf("binary read = %+v", zip)
			}
			boom := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://boom"))
			if !boom.IsError || strings.Contains(boom.Output, "127.0.0.1") {
				t.Fatalf("server error = %+v", boom)
			}
			bad := dispatch(t, m, rec, mcpmediation.ReadResourceTool, readArgs("live", "mem://yok"))
			if !bad.IsError {
				t.Fatalf("a resource the server does not have = %+v", bad)
			}
		})
	}
}

func TestLiveNativeReadsWithTheBudget(t *testing.T) {
	for name, connection := range liveConnections(t) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			req := nativeResReq(t, []string{"live"}, liveSkill("live", connection))
			req.Spill = func() tools.SpillTarget { return tools.SpillTarget{Dir: dir} }
			n, err := PrepareNative(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			defer n.Close()
			if got := schemaNames(n); len(got) != 2 {
				t.Fatalf("tools = %v (the server has no tools, only resources)", got)
			}
			long := findTool(n, mcpmediation.ReadResourceTool).Execute(approvedCtx(), json.RawMessage(readArgs("live", "mem://long")))
			if long.IsError || len(long.Output) > nativeResultBudget+2000 || !strings.Contains(long.Output, "BAŞ") || !strings.Contains(long.Output, "SON") {
				t.Fatalf("long read = %d bytes error %v", len(long.Output), long.IsError)
			}
			list := decodeList(t, findTool(n, mcpmediation.ListResourcesTool).Execute(approvedCtx(), json.RawMessage(`{}`)))
			if list.Servers[0].Status != "ok" || len(list.Servers[0].Resources) != 10 {
				t.Fatalf("list = %+v", list.Servers[0])
			}
		})
	}
}
