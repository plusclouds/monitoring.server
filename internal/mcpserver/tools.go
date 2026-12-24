package mcpserver

import (
	"encoding/json"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type noArgs struct{}

type paging struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page"`
	Limit  int    `json:"limit,omitempty" jsonschema:"page size, 1 to 500"`
}

type listDevicesArgs struct {
	Type         string   `json:"type,omitempty" jsonschema:"device type, such as server or network"`
	SiteID       string   `json:"site_id,omitempty"`
	ParentID     string   `json:"parent_id,omitempty"`
	Availability []string `json:"availability,omitempty" jsonschema:"only devices with one of these availabilities"`
	Tag          []string `json:"tag,omitempty" jsonschema:"tags as key=value; all must match"`
	paging
}

type deviceArgs struct {
	DeviceID string `json:"device_id" jsonschema:"device UUID"`
}

type checkArgs struct {
	CheckID string `json:"check_id" jsonschema:"check UUID"`
}

type listChecksArgs struct {
	DeviceID string `json:"device_id,omitempty"`
	Plugin   string `json:"plugin,omitempty"`
	Enabled  *bool  `json:"enabled,omitempty"`
	paging
}

type selection struct {
	DeviceID string   `json:"device_id,omitempty" jsonschema:"a device_id or a check_id is required"`
	CheckID  string   `json:"check_id,omitempty"`
	Name     []string `json:"name,omitempty" jsonschema:"metric names"`
	Object   string   `json:"object,omitempty" jsonschema:"object key within a collector check"`
}

type listSeriesArgs struct {
	selection
	paging
}

type queryArgs struct {
	selection
	From         string `json:"from,omitempty" jsonschema:"RFC 3339; default an hour before to"`
	To           string `json:"to,omitempty" jsonschema:"RFC 3339; default now"`
	Step         int    `json:"step,omitempty" jsonschema:"bucket size in seconds"`
	Agg          string `json:"agg,omitempty" jsonschema:"avg (default), min, max, sum, stddev or a percentile such as p95"`
	Resolution   string `json:"resolution,omitempty" jsonschema:"raw, 5m or 1h"`
	MovingWindow int    `json:"moving_window,omitempty"`
}

type summaryArgs struct {
	selection
	From       string   `json:"from,omitempty" jsonschema:"RFC 3339; default an hour before to"`
	To         string   `json:"to,omitempty" jsonschema:"RFC 3339; default now"`
	Percentile []string `json:"percentile,omitempty" jsonschema:"extra percentiles such as p90"`
	Window     int      `json:"window,omitempty"`
}

type listIncidentsArgs struct {
	Status     string `json:"status,omitempty" jsonschema:"open, acknowledged, resolved, or active (open or acknowledged)"`
	Severity   string `json:"severity,omitempty" jsonschema:"warning or critical"`
	DeviceID   string `json:"device_id,omitempty"`
	CheckID    string `json:"check_id,omitempty"`
	Suppressed *bool  `json:"suppressed,omitempty"`
	ObjectKey  string `json:"object_key,omitempty"`
	paging
}

type incidentArgs struct {
	IncidentID string `json:"incident_id" jsonschema:"incident UUID"`
}

type pluginArgs struct {
	Type string `json:"type" jsonschema:"plugin type, such as icmp or http"`
}

type listCredentialsArgs struct {
	Type string `json:"type,omitempty"`
	paging
}

type addHostArgs struct {
	Name     string            `json:"name"`
	Type     string            `json:"type" jsonschema:"network, server, bmc, camera, web, hypervisor_pool, hypervisor_host, vm, iot, ups, pdu, sensor, llm_endpoint, llm_application or other"`
	Address  string            `json:"address,omitempty" jsonschema:"IP, host name or URL"`
	Tags     map[string]string `json:"tags,omitempty"`
	Notes    string            `json:"notes,omitempty"`
	SiteID   string            `json:"site_id,omitempty"`
	ParentID string            `json:"parent_id,omitempty" jsonschema:"device that contains this one"`
}

type addCheckArgs struct {
	DeviceID         string            `json:"device_id"`
	Name             string            `json:"name"`
	Plugin           string            `json:"plugin" jsonschema:"a type from list_plugins"`
	Config           map[string]any    `json:"config,omitempty" jsonschema:"must match the plugin's config_schema"`
	IntervalSeconds  int               `json:"interval_seconds,omitempty" jsonschema:"default: the plugin's"`
	TimeoutSeconds   int               `json:"timeout_seconds,omitempty"`
	Enabled          *bool             `json:"enabled,omitempty" jsonschema:"default true"`
	Thresholds       []map[string]any  `json:"thresholds,omitempty" jsonschema:"rules: {metric, warning: {op, value}, critical: {op, value}, for: '5m', object, hysteresis}; op is > >= < <= == != between outside"`
	FailureCount     int               `json:"failure_count,omitempty"`
	RecoveryCount    int               `json:"recovery_count,omitempty"`
	IsHostCheck      bool              `json:"is_host_check,omitempty" jsonschema:"the check that says whether the device is up"`
	UnknownCritical  bool              `json:"unknown_is_critical,omitempty"`
	RunbookURL       string            `json:"runbook_url,omitempty"`
	CredentialsByUse map[string]string `json:"credentials,omitempty" jsonschema:"role (usually auth) to credential UUID from list_credentials"`
}

// pluginSummaries drops the schemas from the plugin list; get_plugin has them.
func pluginSummaries(raw []byte) ([]byte, error) {
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	for _, p := range list.Items {
		delete(p, "config_schema")
		delete(p, "metrics")
	}
	return json.Marshal(list)
}

func register(s *mcp.Server, c *client) {
	get := func(name, title, path, description string) endpoint {
		return endpoint{name: name, title: title, method: http.MethodGet, path: path, description: description}
	}

	add[listDevicesArgs](s, c, get("list_devices", "List hosts", "/v1/devices", "List hosts and other devices."))
	add[deviceArgs](s, c, get("get_device", "Get host", "/v1/devices/{device_id}", "One device with its status."))
	add[listChecksArgs](s, c, get("list_checks", "List checks", "/v1/checks", "List checks."))
	add[checkArgs](s, c, get("get_check", "Get check", "/v1/checks/{check_id}", "One check's configuration."))
	add[checkArgs](s, c, get("get_check_state", "Get check state", "/v1/checks/{check_id}/state",
		"A check's current state. Returns no-state until its first result."))

	add[listSeriesArgs](s, c, get("list_metric_series", "List metric series", "/v1/metrics/series",
		"Which metrics are stored for a device or check."))
	add[queryArgs](s, c, get("query_metrics", "Query metrics", "/v1/metrics/query", "Metric values over time."))
	add[summaryArgs](s, c, get("summarize_metrics", "Summarize metrics", "/v1/metrics/summary",
		"Statistics of metrics over a window, computed from raw samples."))

	add[listIncidentsArgs](s, c, get("list_incidents", "List alerts", "/v1/incidents",
		"List alerts (incidents), newest first. status=active for current ones."))
	add[incidentArgs](s, c, get("get_incident", "Get alert", "/v1/incidents/{incident_id}",
		"One alert with its comments."))

	plugins := get("list_plugins", "List check types", "/v1/plugins", "The check types this engine supports.")
	plugins.edit = pluginSummaries
	add[noArgs](s, c, plugins)
	add[pluginArgs](s, c, get("get_plugin", "Get check type", "/v1/plugins/{type}",
		"One check type with its config_schema, metrics and credential types."))
	add[listCredentialsArgs](s, c, get("list_credentials", "List credentials", "/v1/credentials",
		"Stored credentials, without their secrets."))
	add[paging](s, c, get("list_sites", "List sites", "/v1/sites", "List sites."))

	add[addHostArgs](s, c, endpoint{
		name: "add_host", title: "Add host", method: http.MethodPost, path: "/v1/devices",
		description: "Add a host or other device. Needs the operator role. Not idempotent: look with list_devices first.",
	})
	add[addCheckArgs](s, c, endpoint{
		name: "add_check", title: "Add check", method: http.MethodPost, path: "/v1/devices/{device_id}/checks",
		description: "Add a check to a device. Needs the operator role. Read get_plugin first for the config.",
	})
}
