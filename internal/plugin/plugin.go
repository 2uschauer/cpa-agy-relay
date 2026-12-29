// Package plugin adapts CPA lifecycle, management and executor calls to the agy runtime.
package plugin

import (
	_ "embed"
	"encoding/base64"
	"fmt"

	"github.com/longafterx/cpa-agy-relay/internal/agy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	schemaVersion     = 6
	pluginDisplayName = "AgyRelay"
)

//go:embed assets/agy-relay.svg
var logoSVG []byte

var logoDataURL = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(logoSVG)

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      pluginapi.Metadata     `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type registrationCapability struct {
	Scheduler                 bool     `json:"scheduler"`
	SchedulerAcrossPriorities bool     `json:"scheduler_across_priorities"`
	RequestInterceptor        bool     `json:"request_interceptor"`
	ModelRegistrar            bool     `json:"model_registrar"`
	ModelProvider             bool     `json:"model_provider"`
	ModelRouter               bool     `json:"model_router"`
	Executor                  bool     `json:"executor"`
	ExecutorModelScope        string   `json:"executor_model_scope"`
	ExecutorInputFormats      []string `json:"executor_input_formats"`
	ExecutorOutputFormats     []string `json:"executor_output_formats"`
	ManagementAPI             bool     `json:"management_api"`
	QuotaProvider             bool     `json:"quota_provider"`
	AuthProvider              bool     `json:"auth_provider"`
}

func pluginConfigFields() []pluginapi.ConfigField {
	defaults := agy.DefaultConfig()
	fields := []pluginapi.ConfigField{
		{
			Name: "binary_path", Type: "string", Default: defaults.BinaryPath,
			Description: "Path or command name for the official Antigravity CLI. Keep agy to allow installation from the accounts page when no system CLI is found.",
		},
		{
			Name: "data_dir", Type: "string", Default: defaults.DataDir,
			Description: "Absolute path for the CLI, new account homes, conversation key and model cache. Containers use /agy-relay. Mount it separately from CPA's auth-dir.",
		},
		{
			Name: "use_cpa_proxy", Type: "boolean", Default: defaults.UseCPAProxy,
			Description: "Use the CPA proxy for CLI updates, agy sign-in, model requests, usage checks and remote attachments. " +
				"Requires a valid CPA proxy URL. Changing the route restarts resident agy processes.",
		},
		{
			Name: "workdir", Type: "string", Default: defaults.Workdir,
			Description: "Base directory for relative inputs. ACP sessions use private tool-guarded directories.",
		},
		{
			Name: "request_timeout", Type: "string", Default: defaults.RequestTimeout,
			Description: "Time budget for an ACP turn or MCP tool chain. Use a positive duration such as 5m.",
		},
		{
			Name: "dangerously_skip_permissions", Type: "boolean", Default: defaults.DangerouslySkipPermissions,
			Description: "Legacy setting. Forwarded ACP requests always keep client-side permissions.",
		},
		{
			Name: "sandbox", Type: "boolean", Default: defaults.Sandbox,
			Description: "Enable to pass --sandbox to agy when the installed CLI supports it.",
		},
		{
			Name: "reasoning_effort", Type: "enum", Default: defaults.DefaultReasoningEffort,
			EnumValues: []string{"low", "medium", "high", "xhigh", "max"},
			Description: "Sets the reasoning effort for requests that omit it. " +
				"Leave empty to use the model's default for those requests.",
		},
		{
			Name: "limits_tracking", Type: "boolean", Default: defaults.LimitsTracking,
			Description: "Track account quota with the installed CLI (agy 1.1.11 or later). Quota lookups use no model tokens.",
		},
		{
			Name: "limits_management_only", Type: "boolean", Default: defaults.LimitsManagementOnly,
			Description: "Allow only management and quota queries to refresh usage, one account at a time. Chat reads fresh cached values. Requires enforce_limits to be off.",
		},
		{
			Name: "limits_refresh_interval", Type: "string", Default: defaults.LimitsRefreshInterval,
			Description: "Cache interval for background quota checks and passive reads (minimum 10s). Explicit refreshes and quota.fetch bypass it.",
		},
		{
			Name: "enforce_limits", Type: "boolean", Default: defaults.EnforceLimits,
			Description: "Return HTTP 429 before starting agy when the model's quota group is exhausted.",
		},
		{
			Name: "max_prompt_bytes", Type: "integer", Default: defaults.MaxPromptBytes,
			Description: "Prompts larger than this byte limit use max_prompt_action. " +
				"Zero disables splitting. Inline tool catalogs must still fit in 112 KiB.",
		},
		{
			Name: "max_prompt_action", Type: "enum", Default: defaults.MaxPromptAction,
			EnumValues: []string{agy.PromptActionSplit, agy.PromptActionError},
			Description: "With a nonzero limit, split accepts long prompts. " +
				"error rejects prompts over max_prompt_bytes with HTTP 413. " +
				"Accepted text over 112 KiB is split within the same ACP session on agy 1.5.17 or later.",
		},
		{
			Name: "stream_keepalive_interval", Type: "string", Default: defaults.StreamKeepaliveInterval,
			Description: "Send empty stream updates at this interval after agy starts a turn to keep proxies connected. " +
				"Use 15s or longer, or 0s to disable.",
		},
		{
			Name: "acp_max_processes", Type: "integer", Default: defaults.ACPMaxProcesses,
			Description: "Maximum simultaneous agy acp processes across account homes. A resident can handle multiple sessions. Must be positive.",
		},
		{
			Name: "acp_recycle_after_sessions", Type: "integer", Default: defaults.ACPRecycleAfterSessions,
			Description: "Drain and replace a resident after this many successful session opens or restores. Active tool chains finish first. Zero disables periodic recycling.",
		},
		{
			Name: "acp_idle_timeout", Type: "string", Default: defaults.ACPIdleTimeout,
			Description: "Close an idle ACP resident after this positive duration. Pending client tools keep it busy.",
		},
		{
			Name: "acp_process_wait_timeout", Type: "string", Default: defaults.ACPProcessWaitTimeout,
			Description: "Maximum wait for an ACP process slot when all residents are in use. A timeout returns a request-scoped 503.",
		},
		{
			Name: "acp_tool_transport", Type: "enum", Default: defaults.ACPToolTransport,
			EnumValues:  []string{"mcp", "prompt"},
			Description: "mcp registers session-scoped HTTP tools on the account resident (tested with agy 1.5.31). prompt uses text-based client calls.",
		},
		{
			Name: "mcp_batch", Type: "boolean", Default: defaults.MCPBatch,
			Description: "Offer relay_batch for independent client tools when parallel_tool_calls is explicitly true. Disabled by default.",
		},
		{
			Name: "mcp_max_concurrent", Type: "integer", Default: defaults.MCPMaxConcurrent,
			Description: "Maximum live native MCP turns across all accounts, including those awaiting client results. Must be positive.",
		},
		{
			Name: "mcp_max_concurrent_per_account", Type: "integer", Default: defaults.MCPMaxConcurrentPerAccount,
			Description: "Limit live native MCP turns per account home. Zero applies only the global limit.",
		},
		{
			Name: "mcp_result_timeout", Type: "string", Default: defaults.MCPResultTimeout,
			Description: "Wait for client results per native MCP call or batch, up to the remaining request_timeout. Use a positive duration such as 5m.",
		},
		{
			Name: "conv_debug_file", Type: "string", Default: defaults.ConvDebugFile,
			Description: "Leave empty to disable ACP session reuse logging. " +
				"Set a JSONL file path to log session lookups and message excerpts.",
		},
		{
			Name: "accounts_dir", Type: "string", Default: defaults.AccountsDir,
			Description: "Panel logins use data_dir/accounts or, without a data directory, ~/.agy-relay-accounts. " +
				"Set a directory to register its signed-in account homes for CPA rotation. " +
				"Keep it outside CPA's auth-dir to avoid importing internal JSON files as accounts.",
		},
	}
	for i, field := range fields {
		value := fmt.Sprint(field.Default)
		if value == "" {
			value = "empty"
		}
		fields[i].Description = "Defaults to " + value + ". " + field.Description
	}
	return fields
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             pluginDisplayName,
			Logo:             logoDataURL,
			Version:          agy.Version,
			Author:           "longafterx and contributors",
			GitHubRepository: "https://github.com/longafterx/cpa-agy-relay",
			ConfigFields:     pluginConfigFields(),
		},
		Capabilities: registrationCapability{
			Scheduler:                 true,
			SchedulerAcrossPriorities: true,
			RequestInterceptor:        true,
			ModelRegistrar:            true,
			ModelProvider:             true,
			ModelRouter:               false,
			Executor:                  true,
			ExecutorModelScope:        "oauth",
			ExecutorInputFormats:      []string{"responses", "codex"},
			ExecutorOutputFormats:     []string{"responses", "codex"},
			ManagementAPI:             true,
			QuotaProvider:             true,
			AuthProvider:              true,
		},
	}
}

// Shutdown handles the native library shutdown callback.
func Shutdown() { agy.Shutdown() }
