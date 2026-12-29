package plugin

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

type modelResponse struct {
	Provider string      `json:"Provider"`
	Models   []agy.Model `json:"Models"`
}

type authModelRequest struct {
	AuthID       string
	AuthProvider string
	Metadata     map[string]any
	Host         hostConfigSummary
}

type modelRouteResponse struct {
	Handled    bool
	TargetKind string
	Target     string `json:",omitempty"`
	Reason     string
}

// An invocation is synchronous. Only the decoded request and the stream output
// may outlive dispatch. In particular, never capture decode in an async closure.
type invocation struct {
	abi    uint32
	empty  bool
	decode func(any) error
	output agy.StreamOutput
}

func dispatch(method string, call invocation) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		var req lifecycleRequest
		if !call.empty {
			if err := call.decode(&req); err != nil {
				return nil, agy.NewError("invalid_config", "could not decode plugin configuration: "+err.Error(), 400)
			}
		}
		if req.SchemaVersion != 0 && req.SchemaVersion < schemaVersion {
			return nil, agy.NewError("unsupported_schema", fmt.Sprintf("AgyRelay requires plugin schema %d or later", schemaVersion), 400)
		}
		cfg, err := agy.ParseConfig(req.ConfigYAML)
		if err != nil {
			return nil, agy.NewError("invalid_config", err.Error(), 400)
		}
		accountsDir, _ := accountsDirFor(cfg)
		if err := agy.ConfigurePlugin(cfg, req.ConfigYAML, accountsDir); err != nil {
			return nil, err
		}
		ensureAuthFile(req.ConfigYAML, cfg)
		if method == pluginabi.MethodPluginRegister {
			log.Printf("%s: method=%s abi=%d schema=%d build=%s", agy.PluginID, method, call.abi, schemaVersion, agy.Version)
		}
		return pluginRegistration(), nil

	case pluginabi.MethodModelRegister:
		return modelResponse{Provider: agy.ProviderID, Models: agy.CachedModels(agy.CurrentConfig())}, nil

	case pluginabi.MethodModelStatic:
		var req struct{ Host hostConfigSummary }
		if !call.empty {
			if err := call.decode(&req); err != nil {
				return nil, agy.NewError("invalid_request", "could not decode static model request", 400)
			}
		}
		req.Host.syncProxy()
		return modelResponse{Provider: agy.ProviderID, Models: agy.CachedModels(agy.CurrentConfig())}, nil

	case pluginabi.MethodModelForAuth:
		var req authModelRequest
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode auth model request: "+err.Error(), 400)
		}
		agy.RememberAuthDir(req.Host.AuthDir)
		req.Host.syncProxy()
		models, err := agy.ModelsForAccount(req.Metadata)
		if err != nil {
			return nil, err
		}
		return modelResponse{Provider: agy.ProviderID, Models: models}, nil

	case pluginabi.MethodModelRoute:
		return modelRouteResponse{}, nil

	case pluginabi.MethodSchedulerPick:
		var req schedulerRequest
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode scheduler request: "+err.Error(), 400)
		}
		return pickConversationAccount(req)

	case pluginabi.MethodRequestInterceptBefore:
		var req struct {
			Model   string
			Headers http.Header
			Body    []byte
		}
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode interceptor request: "+err.Error(), 400)
		}
		var resp struct {
			Headers      http.Header `json:",omitempty"`
			ClearHeaders []string    `json:",omitempty"`
		}
		resp.Headers = conversationRoutingHeaders(req.Model, req.Body)
		// The scheduling hint is derived from the request, never from a client header.
		if req.Headers.Get(mcpNewHeader) != "" && resp.Headers.Get(mcpNewHeader) == "" {
			resp.ClearHeaders = []string{mcpNewHeader}
		}
		return resp, nil

	case pluginabi.MethodRequestInterceptAfter:
		return struct{}{}, nil

	case pluginabi.MethodExecutorIdentifier:
		return identifierResponse{Identifier: agy.ProviderID}, nil

	case pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream, pluginabi.MethodExecutorCountTokens:
		var req agy.Request
		if err := call.decode(&req); err != nil {
			kind := "executor"
			switch method {
			case pluginabi.MethodExecutorExecuteStream:
				kind = "streaming executor"
			case pluginabi.MethodExecutorCountTokens:
				kind = "count-tokens"
			}
			return nil, agy.NewError("invalid_request", "could not decode "+kind+" request: "+err.Error(), 400)
		}
		switch method {
		case pluginabi.MethodExecutorExecute:
			return agy.Execute(req)
		case pluginabi.MethodExecutorExecuteStream:
			return agy.StartStream(req, call.output)
		}
		estimated, err := agy.CountTokens(req)
		if err != nil {
			return nil, err
		}
		payload, _ := json.Marshal(map[string]int{"total_tokens": estimated})
		return agy.Response{Payload: payload, Headers: http.Header{"Content-Type": []string{"application/json"}}}, nil

	case pluginabi.MethodExecutorHTTPRequest:
		body, _ := json.Marshal(map[string]any{
			"error": map[string]string{
				"message": "raw executor HTTP bridging is not supported by cpa-agy-relay",
				"type":    "unsupported_operation",
			},
		})
		return pluginapi.ExecutorHTTPResponse{
			StatusCode: http.StatusNotImplemented,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       body,
		}, nil

	case pluginabi.MethodManagementRegister:
		return managementRegistrationResponse{
			Routes: []managementRoute{{
				Method:      http.MethodGet,
				Path:        limitsManagementPath,
				Description: "Antigravity usage limits (weekly and 5-hour quota per model group). Add ?refresh=1 to bypass the cache.",
			}, {
				Method:      http.MethodGet,
				Path:        accountsManagementPath,
				Description: "Antigravity accounts with their usage limits. Add ?refresh=1 to bypass the limits cache.",
			}, {
				Method:      http.MethodGet,
				Path:        proxyManagementPath,
				Description: "Current AgyRelay proxy settings without credentials.",
			}, {
				Method:      http.MethodGet,
				Path:        runtimeManagementPath,
				Description: "Local CLI version, installation source, mount and operation status.",
			}, {
				Method:      http.MethodPost,
				Path:        runtimeManagementPath,
				Description: "Check, install, update, reinstall or roll back the official CLI.",
			}},
			Resources: []resourceRoute{{
				Path:        accountsResourcePath,
				Menu:        "AgyRelay accounts",
				Description: "Add, disable and remove Antigravity CLI accounts and see their usage limits.",
			}},
		}, nil

	case pluginabi.MethodManagementHandle:
		var req managementRequest
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode management request: "+err.Error(), 400)
		}
		req.abi = call.abi
		return handleManagement(req), nil

	case pluginabi.MethodQuotaIdentifier:
		return identifierResponse{Identifier: agy.ProviderID}, nil

	case pluginabi.MethodQuotaDescribe:
		return pluginapi.QuotaDescribeResponse{SupportedProviders: []string{agy.ProviderID}, DisplayName: pluginDisplayName}, nil

	case pluginabi.MethodQuotaFetch:
		var req quotaFetchRequest
		if !call.empty {
			if err := call.decode(&req); err != nil {
				return nil, agy.NewError("invalid_request", "could not decode quota fetch request: "+err.Error(), 400)
			}
		}
		req.Host.syncProxy()
		cfg, err := agy.WithAccount(agy.CurrentConfig(), req.Metadata)
		if err != nil {
			return nil, err
		}
		if !cfg.LimitsTracking {
			return nil, agy.NewError("limits_tracking_disabled", "limits tracking is disabled in the cpa-agy-relay configuration", http.StatusServiceUnavailable)
		}
		// CPA sends the same RPC for a manual refresh and a page load, and its
		// quota cards have no way to label historical values as stale.
		limits, _, err := agy.CurrentLimits(cfg, true)
		if err != nil {
			return nil, err
		}
		quota := quotaFetchFromLimits(limits)
		if quota == nil {
			return nil, agy.NewError("agy_quota_unavailable", "Antigravity usage limits are unavailable", http.StatusBadGateway)
		}
		return quota, nil

	case pluginabi.MethodAuthIdentifier:
		return identifierResponse{Identifier: agy.ProviderID}, nil

	case pluginabi.MethodAuthParse:
		var req authParseRequest
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode auth parse request: "+err.Error(), 400)
		}
		agy.RememberAuthDir(req.Host.AuthDir)
		agy.ReconcileAccounts()
		return parseAgyAuth(req), nil

	case pluginabi.MethodAuthLoginStart:
		var req authLoginStartRequest
		if !call.empty {
			if err := call.decode(&req); err != nil {
				return nil, agy.NewError("invalid_request", "could not decode login start request: "+err.Error(), 400)
			}
		}
		agy.RememberAuthDir(req.Host.AuthDir)
		cfg := agy.CurrentConfig()
		if req.Host.ProxyURL != nil {
			cfg = cfg.WithLoginProxy(*req.Host.ProxyURL)
		}
		resp, err := startAgyLogin(cfg)
		if err != nil {
			if agy.AsError(err).Code == agy.CodeRequestScoped {
				return nil, err
			}
			return nil, agy.NewError("agy_login_failed", err.Error(), http.StatusBadGateway)
		}
		return resp, nil

	case pluginabi.MethodAuthLoginPoll:
		var req authLoginPollRequest
		if err := call.decode(&req); err != nil {
			return nil, agy.NewError("invalid_request", "could not decode login poll request: "+err.Error(), 400)
		}
		agy.RememberAuthDir(req.Host.AuthDir)
		return pollAgyLogin(req.State, agy.AuthDir()), nil

	case pluginabi.MethodAuthRefresh:
		var req authRefreshRequest
		if !call.empty {
			if err := call.decode(&req); err != nil {
				return nil, agy.NewError("invalid_request", "could not decode auth refresh request: "+err.Error(), 400)
			}
		}
		return refreshAgyAuth(req), nil

	case pluginabi.MethodQuotaReset:
		return pluginapi.QuotaResetResponse{Success: false, Message: "Antigravity quota cannot be reset by the plugin; it refreshes on the schedule reported by agy"}, nil

	case pluginabi.MethodPluginQuiesce:
		// CLIProxyAPI is replacing this instance (hot reload): release the resident agy processes
		// once in-flight turns finish, or they outlive the retired library.
		agy.Drain(10 * time.Minute)
		return struct{}{}, nil

	default:
		return nil, agy.NewError("unknown_method", fmt.Sprintf("unknown plugin method %q", method), 404)
	}
}
