// Package mcpserver exposes part of the REST API as Model Context Protocol
// tools. Every tool call is a request to the REST handler with the caller's
// own headers, so authentication, roles, tenant isolation, validation, rate
// limits and audit are the API's and cannot drift from it.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/plusclouds/monitoring.server/internal/buildinfo"
)

const instructions = `Monitoring engine. A device (host) has checks; a check runs a plugin and stores metric series; alerts are incidents.
To add a host: add_host, then add_check. Before add_check, read the plugin's config_schema with get_plugin.
Lists are paged: pass next_cursor back as cursor until it is null.`

// New returns the MCP endpoint (streamable HTTP, stateless). api serves the
// REST API under /v1. The caller of New authenticates and rate limits
// requests to it; one request carries one message.
func New(api http.Handler) http.Handler {
	cache := mcp.NewSchemaCache() // a server is built per request
	return refuseBatches(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "monitoring", Version: buildinfo.Version},
			&mcp.ServerOptions{Instructions: instructions, SchemaCache: cache})
		register(s, &client{api: api, in: r})
		return s
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// Every request needs a Bearer key, which a DNS rebinding page does
		// not have; the protection would refuse a reverse proxy on localhost.
		DisableLocalhostProtection: true,
	}))
}

// refuseBatches rejects JSON-RPC batches, which would run many tool calls
// for one request's rate limit token. MCP dropped them in 2025-06-18.
func refuseBatches(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read the request body", http.StatusRequestEntityTooLarge)
			return
		}
		if bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("[")) {
			http.Error(w, "JSON-RPC batches are not supported", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

// client calls the REST API on behalf of one MCP request.
type client struct {
	api http.Handler
	in  *http.Request
}

// forwarded are the headers that identify the caller (ADR-0012).
var forwarded = []string{"Authorization", "X-Tenant-ID", "X-Tenant-External-ID", "X-Actor-External-ID"}

type response struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *response) Header() http.Header         { return r.header }
func (r *response) WriteHeader(status int)      { r.status = status }
func (r *response) Write(b []byte) (int, error) { return r.body.Write(b) }

func (c *client) call(ctx context.Context, method, path string, query url.Values, body []byte) (int, []byte, error) {
	// The API reads the client address and request ID from the incoming
	// request's context; cancellation follows the tool call.
	rctx, cancel := context.WithCancel(c.in.Context())
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()

	// path is already escaped; parsing it keeps it so.
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(rctx, method, path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.RemoteAddr = c.in.RemoteAddr
	for _, h := range forwarded {
		if v := c.in.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res := &response{header: http.Header{}, status: http.StatusOK}
	c.api.ServeHTTP(res, req)
	return res.status, res.body.Bytes(), nil
}

// endpoint is one tool: a REST operation. Arguments named in path fill the
// path; the rest are query parameters of a GET or the JSON body of a POST.
type endpoint struct {
	name, title, description string
	method, path             string
	edit                     func([]byte) ([]byte, error) // rewrites a 2xx response
}

func add[In any](s *mcp.Server, c *client, e endpoint) {
	no := false
	t := &mcp.Tool{Name: e.name, Description: e.description, Annotations: &mcp.ToolAnnotations{
		Title: e.title, ReadOnlyHint: e.method == http.MethodGet, DestructiveHint: &no, OpenWorldHint: &no,
	}}
	mcp.AddTool(s, t, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, _ any, err error) {
		defer func() { // an unrecovered panic here would end the process
			if v := recover(); v != nil {
				slog.ErrorContext(ctx, "panic in MCP tool", "tool", e.name, "panic", fmt.Sprint(v))
				res, err = nil, errors.New("internal error")
			}
		}()
		return c.run(ctx, e, in)
	})
}

func (c *client) run(ctx context.Context, e endpoint, in any) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, nil, err
	}
	args := map[string]any{}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&args); err != nil {
		return nil, nil, err
	}

	path := e.path
	for name, v := range maps.Clone(args) {
		if hole := "{" + name + "}"; strings.Contains(path, hole) {
			path = strings.Replace(path, hole, url.PathEscape(fmt.Sprint(v)), 1)
			delete(args, name)
		}
	}

	var query url.Values
	var body []byte
	if e.method == http.MethodGet {
		query = url.Values{}
		for name, v := range args {
			list, ok := v.([]any)
			if !ok {
				list = []any{v}
			}
			for _, item := range list {
				query.Add(name, fmt.Sprint(item))
			}
		}
	} else if body, err = json.Marshal(args); err != nil {
		return nil, nil, err
	}

	status, out, err := c.call(ctx, e.method, path, query, body)
	if err != nil {
		return nil, nil, err
	}
	failed := status < 200 || status > 299
	if !failed && e.edit != nil {
		if out, err = e.edit(out); err != nil {
			return nil, nil, err
		}
	}
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}, nil, nil
}
