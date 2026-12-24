package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/plusclouds/monitoring.server/internal/config"
)

// bearer is the headers an MCP client sends: the key, then name-value pairs.
type bearer []string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b[0])
	for i := 1; i+1 < len(b); i += 2 {
		r.Header.Set(b[i], b[i+1])
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (e *env) mcp(key string, headers ...string) *mcp.ClientSession {
	e.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	s, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: e.url + "/mcp", HTTPClient: &http.Client{Transport: append(bearer{key}, headers...)}, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = s.Close() })
	return s
}

func tool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any, wantError bool) map[string]any {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError != wantError {
		t.Fatalf("%s: isError = %v: %s", name, res.IsError, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v: %s", name, err, text)
	}
	return out
}

func TestMCP(t *testing.T) {
	e := setup(t, true, func(c *config.Config) { c.API.MCP = true })
	e.must(e.do("POST", "/mcp", "", map[string]any{}), 401)

	admin := e.mcp(e.adminKey)
	list, err := admin.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 16 {
		t.Errorf("%d tools", len(list.Tools))
	}

	host := tool(t, admin, "add_host", map[string]any{"name": "web1", "type": "server", "address": "192.0.2.1",
		"tags": map[string]any{"env": "test"}}, false)
	id := host["id"].(string)
	check := tool(t, admin, "add_check", map[string]any{"device_id": id, "name": "ping", "plugin": "icmp"}, false)
	if check["device_id"] != id {
		t.Errorf("check: %v", check)
	}
	if n := auditCount(t, "device.create"); n != 1 {
		t.Errorf("%d audit events", n)
	}

	found := tool(t, admin, "list_devices", map[string]any{"tag": []any{"env=test"}, "limit": 10}, false)
	if items := found["items"].([]any); len(items) != 1 {
		t.Errorf("devices: %v", found)
	}
	tool(t, admin, "get_check", map[string]any{"check_id": check["id"]}, false)
	tool(t, admin, "list_incidents", map[string]any{"status": "active"}, false)
	tool(t, admin, "list_metric_series", map[string]any{"device_id": id}, false)
	tool(t, admin, "summarize_metrics", map[string]any{"device_id": id}, false)
	plugins := tool(t, admin, "list_plugins", nil, false)
	if _, ok := plugins["items"].([]any)[0].(map[string]any)["config_schema"]; ok {
		t.Error("list_plugins returns schemas")
	}
	tool(t, admin, "get_plugin", map[string]any{"type": "icmp"}, false)

	// The API's validation and roles apply to tool calls.
	tool(t, admin, "add_check", map[string]any{"device_id": id, "name": "x", "plugin": "no.such"}, true)
	key := e.must(e.do("POST", "/v1/api-keys", e.adminKey, map[string]any{"name": "ro", "role": "read-only"}), 201)
	ro := e.mcp(key.body["key"].(string))
	tool(t, ro, "list_devices", nil, false)
	denied := tool(t, ro, "add_host", map[string]any{"name": "web2", "type": "server"}, true)
	if !strings.Contains(denied["type"].(string), "forbidden") && denied["status"] != float64(403) {
		t.Errorf("denied: %v", denied)
	}
}

func TestMCPOffByDefault(t *testing.T) {
	e := setup(t, true)
	e.must(e.do("POST", "/mcp", e.adminKey, map[string]any{}), 404)
}

// A platform key is scoped by the headers it sends with the MCP requests.
func TestMCPPlatformKeyTenants(t *testing.T) {
	e := setup(t, false, func(c *config.Config) { c.API.MCP = true })
	for _, id := range []string{"a", "b"} {
		e.must(e.do("PUT", "/v1/tenants/by-external-id/"+id, e.platformKey, map[string]any{"name": id}), 201)
	}
	a := e.mcp(e.platformKey, "X-Tenant-External-ID", "a")
	b := e.mcp(e.platformKey, "X-Tenant-External-ID", "b")
	host := tool(t, a, "add_host", map[string]any{"name": "web1", "type": "server"}, false)
	if items := tool(t, b, "list_devices", nil, false)["items"].([]any); len(items) != 0 {
		t.Errorf("tenant b sees %v", items)
	}
	tool(t, b, "get_device", map[string]any{"device_id": host["id"]}, true)
	tool(t, b, "add_check", map[string]any{"device_id": host["id"], "name": "p", "plugin": "icmp"}, true)
}

// MCP requests draw from the key's rate limit, whatever they ask for.
func TestMCPRateLimit(t *testing.T) {
	e := setup(t, true, func(c *config.Config) {
		c.API.MCP = true
		c.Platform.TenantDefaults.APIRatePerMinute = 6 // a burst of one
	})
	e.must(e.do("POST", "/mcp", e.adminKey, map[string]any{}), 400)
	e.must(e.do("POST", "/mcp", e.adminKey, map[string]any{}), 429)
}
