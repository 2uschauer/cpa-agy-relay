# Security Policy & Execution Sandboxing

`cpa-agy-relay` is designed with strict security and process isolation standards for execution within the CLIProxyAPI host environment.

---

## 1. Architectural Purpose

`cpa-agy-relay` deliberately operates as an external CLI runner for Google's official Antigravity CLI (`agy`).

**Why this architecture is chosen:**
- **Zero Token Extraction**: The plugin strictly avoids reading, persisting, exporting, or managing Antigravity OAuth tokens, refresh tokens, or session credentials.
- **Official Client Isolation**: Authentication, session state, access tokens, and API protocol handshakes remain contained entirely inside the official `agy` binary and Google's designated user cache.

### Managed CLI installations

Treat the entire runtime volume as executable, private state. Anyone who can replace its CLI or change account homes can affect requests running with CPA’s privileges. Keep the volume outside `auth-dir` and web roots, restrict access to the CPA user and trusted administrators, and protect backups. Use a separate writable volume per CPA instance. Preserve hard links when backing up the managed binaries. Keep both the account homes and the corresponding CPA registration files.

The authenticated runtime endpoint accepts only predefined actions. It does not accept a URL, command or path from the browser. The installer uses Google’s HTTPS CLI manifest and release bucket, rejects redirects, verifies SHA-512, bounds download and decompression sizes and checks the version in a temporary HOME. The checksum verifies integrity relative to the manifest. There is no independent release signature check. Local rollback rechecks the stored binary hash. Protect the local metadata as well as the executable.

When CPA proxy routing is enabled, version checks and downloads use that explicit proxy. A missing or failed proxy stops the operation. Grant access to `antigravity-cli-auto-updater-974169037036.us-central1.run.app` and `storage.googleapis.com` for installation. The plugin does not run a remote installation script or access the Docker socket.

### Outbound proxy

When `use_cpa_proxy` is on, the plugin passes CPA's proxy URL to its `agy` children in upper- and lower-case proxy environment variables. Only loopback hosts are on the bypass list. Processes allowed to inspect those environments may see credentials embedded in the URL. Restrict access to CPA's configuration and account user. The accounts page shows only the protocol and endpoint. Use a trusted proxy since it sees destinations and can inspect traffic if its interception certificate is trusted on the host.

Proxy environment variables depend on the CLI honoring them. Use a container or host egress policy if you require network-level enforcement. Attachment requests use an explicit proxy transport. The server resolves the target locally, rejects non-public addresses and sends a checked IP to the proxy while retaining the original host for TLS verification. Browser authorization and client tools use their own network settings.

---

## 2. Process Lifecycle & Orphan Prevention

The plugin shares a resident `agy acp` across compatible sessions for one physical account HOME. Different logins require separate homes. The process budget covers starting, running and retiring ACP children until the operating system reaps them. It defaults to one per plugin instance. Login, quota, version and fallback model commands and short-lived permission helpers run separately.

- **Dedicated Process Groups**: Every spawned `agy` execution is assigned to its own dedicated process group (`Setpgid: true` on POSIX/Unix systems; `CREATE_NEW_PROCESS_GROUP` on Windows).
- A timeout or rejected stream update cancels the affected turn. Pending tools keep the resident busy. If a session fails to close, the resident drains its other sessions and retires. A process failure interrupts all its sessions. The relay invalidates pending tool IDs without replaying delivered actions.
- Idle residents expire after five minutes by default. After 64 successful session opens or restores, a resident drains pending work and exits so the OS can reclaim per-session resources retained by the CLI.
- The process pool tracks ACP residents. A separate registry tracks auxiliary commands. The plugin stops both during shutdown.
- **Pipe Drain Deadlock Prevention**: Commands enforce a strict `WaitDelay` to guarantee that abandoned I/O pipes cannot cause process hangs.

---

## 3. Command-Path & Binary Validation

To prevent command injection, binary substitution, or PATH manipulation attacks:

- **Strict Binary Allowlist**: The `binary_path` setting strictly requires the executable base name to be `agy` or `antigravity` (or `.exe`). Any attempt to configure arbitrary executables (e.g. `/bin/sh`, `curl`, `cmd.exe`, `powershell.exe`) is rejected at configuration parsing time.
- **Metacharacter Rejection**: Paths containing shell metacharacters (`;`, `&`, `|`, `$`, `` ` ``, `<`, `>`, `\n`, `\r`) are rejected unconditionally.
- **No Intermediate Shell**: Commands are executed directly via `exec.CommandContext` without invoking an intermediate shell interpreter (`sh -c` or `cmd.exe /c`), preventing argument or shell injection vulnerabilities.
- **Stdin Streaming**: User prompts and chat history payloads are passed exclusively via standard input (`stdin`), never via command-line arguments, preventing exposure in process listings (`ps`) and bypassing OS `ARG_MAX` length constraints.

---

## 4. Filesystem & Working Directory Guardrails

- **Canonical Path Resolution**: Configured working directories (`workdir`) are cleaned and resolved to absolute paths (`filepath.Clean` and `filepath.Abs`) to prevent directory traversal (`../`).
- **Directory Verification**: The resolved path is verified to exist and be a valid directory before execution.
- **ACP attachments**: Images travel as ACP image blocks. File-backed media use a bounded cache with per-request references.
- Give each independent login its own AGY home. Credential files resolving to the same HOME share CLI state and MCP capacity. The plugin warns on duplicate enabled homes and retains both credentials.

---

## 5. Sandboxing & Permission Model

- The relay uses one IPv4 loopback HTTP listener while native-capable residents exist. The plugin selects the address and rejects foreign Host headers and requests carrying an Origin. Each turn has a random MCP route and bearer token. A separate resident secret authenticates the pre-tool hook. These credentials do not grant access to a Google account.
- Only registered tools for the active ACP session can be approved. The hook sends the conversation ID, step, tool name and call ID. The relay checks MCP call metadata against the session, rejects unknown tools and unregisters the route at turn end. Session setup, prefix seeding and ordinary text prompts have no tool permissions.
- Forwarded ACP sessions share their resident’s private working directory, disable default customizations and ignore the legacy `dangerously_skip_permissions` switch. The plugin checks the pre-tool hook configuration before sending prompts. Prompt mode denies native tools. MCP permissions are limited to the active client catalog.
- The optional batch wrapper validates the filtered tool names and argument schemas before delivery. Only the client executes actions. Batch IDs expire together and can be claimed once by the originating account and client.
- The bridge-local result reader accepts only a random handle and byte range. It cannot access paths, URLs or another bridge. It is excluded from client dispatch and batch targets. Handles expire after five minutes or at turn end. Only an exact history match can issue new handles from resubmitted text. The history index holds fingerprints, session references and message positions in memory.
- Hook enforcement depends on the CLI. Use a least-privileged service account and restrict access to the host.
- **Sandbox Mode**: When `sandbox: true` is configured in `config.yaml`, the `--sandbox` flag is passed to `agy`, enforcing strict workspace boundaries on internal tool execution.

---

## Reporting Vulnerabilities

If you discover a potential security issue in this plugin, please report it via private GitHub Security Advisories on [longafterx/cpa-agy-relay](https://github.com/longafterx/cpa-agy-relay/security/advisories/new) or by opening an issue on the repository.
