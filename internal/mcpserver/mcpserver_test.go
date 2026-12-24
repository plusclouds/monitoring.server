package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	specfile "github.com/plusclouds/monitoring.server/api"
)

// seen is what the REST handler received.
type seen struct {
	method, path, query, body string
	header                    http.Header
}

type headers map[string]string

func (h headers) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// connect serves the MCP endpoint over a fake REST API.
func connect(t *testing.T, h headers, status int, reply string) (*mcp.ClientSession, *seen) {
	t.Helper()
	got := &seen{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*got = seen{method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery, body: string(body), header: r.Header}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})
	ts := httptest.NewServer(New(api))
	t.Cleanup(ts.Close)
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: ts.URL, HTTPClient: &http.Client{Transport: h}, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, got
}

func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestRequestMapping(t *testing.T) {
	s, got := connect(t, nil, 200, `{}`)
	for _, c := range []struct {
		tool                      string
		args                      map[string]any
		method, path, query, body string
	}{
		{"list_devices", nil, "GET", "/v1/devices", "", ""},
		{"list_devices", map[string]any{"tag": []any{"a=1", "b=x&y"}, "limit": 2},
			"GET", "/v1/devices", "limit=2&tag=a%3D1&tag=b%3Dx%26y", ""},
		{"list_checks", map[string]any{"enabled": false}, "GET", "/v1/checks", "enabled=false", ""},
		{"query_metrics", map[string]any{"device_id": "d", "step": 1000000, "name": []any{"rtt"}},
			"GET", "/v1/metrics/query", "device_id=d&name=rtt&step=1000000", ""},
		// An argument cannot leave its path segment or add a query.
		{"get_device", map[string]any{"device_id": "a/b?c=1"}, "GET", "/v1/devices/a%2Fb%3Fc=1", "", ""},
		{"add_check", map[string]any{"device_id": "d", "name": "n", "plugin": "icmp", "config": map[string]any{"count": 3}},
			"POST", "/v1/devices/d/checks", "", `{"config":{"count":3},"name":"n","plugin":"icmp"}`},
	} {
		call(t, s, c.tool, c.args)
		if got.method != c.method || got.path != c.path || got.query != c.query || got.body != c.body {
			t.Errorf("%s %v: got %s %s ?%s %s", c.tool, c.args, got.method, got.path, got.query, got.body)
		}
	}
}

func TestForwardedHeaders(t *testing.T) {
	s, got := connect(t, headers{
		"Authorization": "Bearer k", "X-Tenant-ID": "t", "X-Tenant-External-ID": "te",
		"X-Actor-External-ID": "u", "Cookie": "c=1",
	}, 200, `{}`)
	call(t, s, "list_sites", nil)
	for _, h := range forwarded {
		if got.header.Get(h) == "" {
			t.Errorf("%s not forwarded", h)
		}
	}
	if got.header.Get("Cookie") != "" {
		t.Error("Cookie forwarded")
	}
}

func TestErrorsAreToolErrors(t *testing.T) {
	s, _ := connect(t, nil, 403, `{"status":403}`)
	for _, name := range []string{"list_sites", "list_plugins"} {
		if text, isError := call(t, s, name, nil); !isError || text != `{"status":403}` {
			t.Errorf("%s: %v %s", name, isError, text)
		}
	}
}

func TestPluginListHasNoSchemas(t *testing.T) {
	s, _ := connect(t, nil, 200, `{"items":[{"type":"icmp","config_schema":{},"metrics":[]}]}`)
	if text, _ := call(t, s, "list_plugins", nil); text != `{"items":[{"type":"icmp"}]}` {
		t.Errorf("%s", text)
	}
}

// Every tool names a REST operation of the spec, and only the two that add
// something are not read-only.
func TestToolsMatchSpec(t *testing.T) {
	// The per-path "parameters" key is a list, not an operation.
	var raw struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(specfile.Spec, &raw); err != nil {
		t.Fatal(err)
	}

	s, got := connect(t, nil, 200, `{"items":[]}`)
	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var writes []string
	for _, tool := range list.Tools {
		if !tool.Annotations.ReadOnlyHint {
			writes = append(writes, tool.Name)
		}
		args := map[string]any{}
		schema, _ := json.Marshal(tool.InputSchema)
		var in struct {
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(schema, &in); err != nil {
			t.Fatal(err)
		}
		for _, r := range in.Required {
			args[r] = "x"
		}
		if text, isError := call(t, s, tool.Name, args); isError {
			t.Fatalf("%s: %s", tool.Name, text)
		}
		path := strings.TrimPrefix(got.path, "/v1")
		found := false
		for p, ops := range raw.Paths {
			if _, ok := ops[strings.ToLower(got.method)]; ok && matches(p, path) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: %s %s is not in the spec", tool.Name, got.method, path)
		}
	}
	if strings.Join(writes, ",") != "add_check,add_host" {
		t.Errorf("write tools: %v", writes)
	}
}

// matches compares a spec path with a request path whose parameters are "x".
func matches(spec, path string) bool {
	a, b := strings.Split(spec, "/"), strings.Split(path, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && (!strings.HasPrefix(a[i], "{") || b[i] != "x") {
			return false
		}
	}
	return true
}

func TestPanicIsToolError(t *testing.T) {
	ts := httptest.NewServer(New(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	t.Cleanup(ts.Close)
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: ts.URL, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if text, isError := call(t, s, "list_sites", nil); !isError || strings.Contains(text, "boom") {
		t.Errorf("%v %s", isError, text)
	}
}

func TestBatchRefused(t *testing.T) {
	w := httptest.NewRecorder()
	New(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), "POST", "/mcp", strings.NewReader(" \n[{}]")))
	if w.Code != http.StatusBadRequest {
		t.Errorf("status %d", w.Code)
	}
}
