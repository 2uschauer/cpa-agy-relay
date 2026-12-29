# <img src="internal/plugin/assets/agy-relay.svg" width="34" alt=""> AgyRelay

**English** · [简体中文](README.zh-CN.md) · [Download](https://github.com/longafterx/cpa-agy-relay/releases/latest) · [Setup](docs/setup.md) · [Reference](docs/reference.md)

**Use Google Antigravity models in Codex and other clients.** AgyRelay is a CLIProxyAPI (CPA) plugin. Keep your CPA URL and API key, then select `agy-relay/default` to start a chat.

The official `agy` CLI handles Google sign-in. You can add multiple accounts and check each account’s quota. Your client approves and runs tool calls.

## Quick start

The accounts page requires **CPA v8.1.29 or later** with dynamic plugin support. For Docker, append `- ./agy-relay:/agy-relay` to the CPA service’s `volumes` and recreate the container. Keep existing mounts and [back up any existing accounts first](docs/setup.md#docker).

The standard package supports native ABIs v1 and v2. CPA selects the entry point at load time. The accounts page shows the active ABI next to the CLI details. [Compatibility and rollback](docs/reference.md#plugin-abi-and-rollback)

1. **Install the plugin.** Open **Plugins → Store** in CPA, search for **AgyRelay** (`cpa-agy-relay`) and install it.
2. **Install the CLI.** Enable AgyRelay under **Plugins → Installed**. Sign in to CPA with **Remember password** enabled. On the same site, use **AgyRelay accounts → Install agy** to download and verify the [official CLI](https://antigravity.google/product/antigravity-cli). AgyRelay reuses existing installations. You can specify `binary_path` in the gear menu.
3. **Sign in with Google.** Open **AgyRelay accounts → Add account**, sign in with Google and paste the authorization code.

Panel sign-in supports Linux and macOS. [Manual sign-in on Windows](docs/setup.md#windows) · [Docker paths and storage](docs/setup.md#docker)

To use CPA's proxy for Google sign-in, set the proxy URL in CPA, then turn on **Use CPA proxy** in **AgyRelay accounts** before installing the CLI or adding an account. This opt-in setting covers CLI checks and downloads and server requests for all accounts. The Google sign-in page still uses your browser's network. [Proxy setup and scope](docs/reference.md#use-the-cpa-proxy)

## Send your first request

Start a new chat with `agy-relay/default`. To test a local CPA instance from your terminal, set `CPA_API_KEY` to your CPA key and run the following command.

```bash
curl -sS http://127.0.0.1:8317/v1/responses \
  -H "Authorization: Bearer $CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "agy-relay/default",
    "input": "Reply with just OK."
  }'
```

Look for `OK` in the response’s `output`. Check `/v1/models` for the models your account can use.

## Explore

- **Clients** · [Streaming](docs/reference.md#example-request) · [Images and attachments](docs/reference.md#images-and-attachments) · [Tool calls](docs/reference.md#client-side-tool-calling) · [Resume a conversation](docs/reference.md#conversation-resumption)
- **Accounts** · [Account routing](docs/reference.md#multiple-accounts) · [Usage and quotas](docs/reference.md#usage-limits)
- **Deployment** · [Configuration](docs/reference.md#configuration) · [Process reuse and recycling (v0.12.0+)](docs/reference.md#process-lifetime-and-account-switching) · [Security](SECURITY.md)

---

Independently maintained, based on [CLIProxy Antigravity](https://github.com/adeebahmad01/cliproxy-antigravity) · [Contributing](CONTRIBUTING.md) · [MIT license](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.md)
