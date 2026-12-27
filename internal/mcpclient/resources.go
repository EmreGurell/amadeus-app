package mcpclient

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrMethodNotFound is a server answering a request with JSON-RPC's "method
// not found" (it does not offer that part of resources).
var ErrMethodNotFound = errors.New("mcpclient: sunucu bu yöntemi bilmiyor")

// ResourcesSupported reports whether the server's initialize answer declared
// the resources capability. A server that did not is never asked for them.
func (s *Session) ResourcesSupported() bool {
	res := s.cs.InitializeResult()
	return res != nil && res.Capabilities != nil && res.Capabilities.Resources != nil
}

// ListResources reads the server's resources page by page, at most maxToolPages
// pages and max entries. truncated says the list went on past what was read.
func (s *Session) ListResources(ctx context.Context, max int) (items []*mcp.Resource, truncated bool, err error) {
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxToolPages {
			return items, true, nil
		}
		res, err := s.cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, false, resourceError("list resources", err)
		}
		for _, r := range res.Resources {
			if len(items) >= max {
				return items, true, nil
			}
			items = append(items, r)
		}
		if res.NextCursor == "" {
			return items, false, nil
		}
		cursor = res.NextCursor
	}
}

// ListResourceTemplates is ListResources for resource templates.
func (s *Session) ListResourceTemplates(ctx context.Context, max int) (items []*mcp.ResourceTemplate, truncated bool, err error) {
	cursor := ""
	for page := 0; ; page++ {
		if page >= maxToolPages {
			return items, true, nil
		}
		res, err := s.cs.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{Cursor: cursor})
		if err != nil {
			return nil, false, resourceError("list resource templates", err)
		}
		for _, r := range res.ResourceTemplates {
			if len(items) >= max {
				return items, true, nil
			}
			items = append(items, r)
		}
		if res.NextCursor == "" {
			return items, false, nil
		}
		cursor = res.NextCursor
	}
}

// ReadResource sends resources/read for uri as it is: the client opens
// nothing itself, the server decides what the uri means.
func (s *Session) ReadResource(ctx context.Context, uri string) (*mcp.ReadResourceResult, error) {
	if uri == "" {
		return nil, fmt.Errorf("mcpclient: read resource: uri boş")
	}
	res, err := s.cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, resourceError("read resource", err)
	}
	return res, nil
}

func resourceError(what string, err error) error {
	var rpc *jsonrpc.Error
	if errors.As(err, &rpc) && rpc.Code == jsonrpc.CodeMethodNotFound {
		return fmt.Errorf("mcpclient: %s: %w: %w", what, ErrMethodNotFound, err)
	}
	return fmt.Errorf("mcpclient: %s: %w", what, err)
}
