package plugin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
)

var limitsManagementPath = "/" + agy.ProviderID + "/limits"
var proxyManagementPath = "/" + agy.ProviderID + "/proxy"
var runtimeManagementPath = "/" + agy.ProviderID + "/runtime"

// Management API wire types. The host's structs carry no json tags, so Go field names are the keys.
type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

// resourceRoute is a browser page served without management auth, listed in the UI sidebar.
type resourceRoute struct {
	Path        string
	Menu        string
	Description string
}

type managementRoute struct {
	Method      string
	Path        string
	Description string
}

type managementRequest struct {
	Method  string
	Path    string
	Headers http.Header
	Query   map[string][]string
	Body    []byte
}

type managementResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

type limitsReport struct {
	Provider    string           `json:"provider"`
	Tracking    bool             `json:"tracking"`
	FetchedAt   string           `json:"fetched_at,omitempty"`
	Description string           `json:"description,omitempty"`
	Groups      []agy.LimitGroup `json:"groups"`
	Error       string           `json:"error,omitempty"`
}

func handleManagement(req managementRequest) managementResponse {
	// CPA's v8 plugin-routes dispatcher still passes /v0/management/<subpath>
	// to management.handle. The browser sends only v8 management requests.
	path := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(req.Path), "/v0/management"), "/")
	// Resource pages are served without management auth: only the static page lives there.
	if page, ok := strings.CutPrefix(path, "/v0/resource/plugins/"+agy.PluginID); ok {
		if page != accountsResourcePath {
			return jsonManagementResponse(http.StatusNotFound, map[string]string{"error": "unknown cpa-agy-relay resource"})
		}
		return accountsPageResponse()
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if path == runtimeManagementPath && method == http.MethodPost {
		return manageRuntime(req.Body)
	}
	if method != "" && method != http.MethodGet {
		return jsonManagementResponse(http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
	refresh := false
	if v := firstQueryValue(req.Query, "refresh"); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		refresh = true
	}

	switch path {
	case runtimeManagementPath:
		return jsonManagementResponse(http.StatusOK, agy.Runtime())
	case proxyManagementPath:
		return jsonManagementResponse(http.StatusOK, agy.CurrentConfig().ProxyStatus())
	case limitsManagementPath:
	case accountsManagementPath:
		return jsonManagementResponse(http.StatusOK, listAccounts(agy.CurrentConfig(), agy.AuthDir(), refresh))
	default:
		return jsonManagementResponse(http.StatusNotFound, map[string]string{"error": "unknown cpa-agy-relay management route"})
	}

	cfg := agy.CurrentConfig()
	report := limitsReport{Provider: agy.ProviderID, Tracking: cfg.LimitsTracking, Groups: []agy.LimitGroup{}}
	if !cfg.LimitsTracking {
		return jsonManagementResponse(http.StatusOK, report)
	}
	limits, fetchedAt, err := agy.CurrentLimits(cfg, refresh)
	if limits != nil {
		report.Description = limits.Description
		report.Groups = limits.Groups
	}
	if !fetchedAt.IsZero() {
		report.FetchedAt = fetchedAt.UTC().Format(time.RFC3339)
	}
	status := http.StatusOK
	if err != nil {
		report.Error = err.Error()
		if limits == nil {
			status = http.StatusBadGateway
		}
	}
	return jsonManagementResponse(status, report)
}

// Accept exactly one action. In particular, the browser cannot supply a
// release URL, executable path, command, version or proxy configuration.
func manageRuntime(body []byte) managementResponse {
	invalid := func() managementResponse {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "invalid_action"})
	}
	if len(body) > 128 || !json.Valid(body) {
		return invalid()
	}
	d := json.NewDecoder(bytes.NewReader(body))
	open, _ := d.Token()
	key, _ := d.Token()
	var action string
	if open != json.Delim('{') || key != "action" || d.Decode(&action) != nil || d.More() {
		return invalid()
	}
	if err := agy.StartRuntime(action); err != nil {
		e := agy.AsError(err)
		return jsonManagementResponse(e.HTTPStatus, map[string]string{"error": e.Code})
	}
	return jsonManagementResponse(http.StatusAccepted, map[string]string{"action": action})
}

func firstQueryValue(query map[string][]string, key string) string {
	if values := query[key]; len(values) > 0 {
		return strings.TrimSpace(values[0])
	}
	return ""
}

func jsonManagementResponse(status int, body any) managementResponse {
	raw, _ := json.Marshal(body)
	return managementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json"}, "Cache-Control": []string{"no-store"}},
		Body:       raw,
	}
}

// Quota provider wire types (CLIProxyAPI's pluginapi.Quota* structs).
type quotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
	SupportsReset      bool     `json:"supports_reset,omitempty"`
}

// quotaFetchRequest is the subset of pluginapi.QuotaFetchRequest needed to pick the account.
type quotaFetchRequest struct {
	Host     hostConfigSummary `json:"host"`
	Metadata map[string]any    `json:"metadata,omitempty"`
}

type quotaFetchResponse struct {
	Groups []quotaGroup `json:"groups,omitempty"`
}

type quotaGroup struct {
	DisplayName string        `json:"displayName,omitempty"`
	Buckets     []quotaBucket `json:"buckets,omitempty"`
}

type quotaBucket struct {
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

type quotaResetResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// CPA requires a numeric fraction, so historical windows with an unknown
// balance cannot be represented in a successful response.
func quotaFetchFromLimits(limits *agy.Limits) *quotaFetchResponse {
	if limits == nil || len(limits.Groups) == 0 {
		return nil
	}
	var out quotaFetchResponse
	for _, g := range limits.Groups {
		group := quotaGroup{DisplayName: g.Name}
		for _, b := range g.Buckets {
			remaining := 1.0
			if !b.Disabled {
				if b.RemainingFraction == nil {
					return nil
				}
				remaining = *b.RemainingFraction
			}
			group.Buckets = append(group.Buckets, quotaBucket{
				Window:            firstNonBlank(b.Window, b.ID),
				RemainingFraction: remaining,
				ResetTime:         b.ResetTime,
				Description:       firstNonBlank(b.Description, b.Name),
			})
		}
		out.Groups = append(out.Groups, group)
	}
	return &out
}

func firstNonBlank(value, fallback string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return fallback
}
