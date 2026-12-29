# AgyRelay setup guide

[Home](../README.md) · [Reference](reference.md) · [简体中文](setup.zh-CN.md)

Use CPA v8.1.29 or later with dynamic plugin support. CPA v8.1.28 omits the plugin generation required by the page. The Linux `no-plugin` build cannot load AgyRelay. For containers, set up [Docker storage](#docker) first. The accounts page can install the [official Antigravity CLI](https://antigravity.google/product/antigravity-cli) on AMD64 and ARM64 Linux with glibc and on macOS. The screenshots show the Chinese interface.

## 1. Install the plugin

Open **Plugins → Store** in the CPA panel. Search for **AgyRelay**, confirm the ID `cpa-agy-relay` and repository `longafterx/cpa-agy-relay`, then click **Install**. Verify the repository name if the panel asks you to confirm a third-party plugin. You can also [install manually](#manual-installation).

![Install button for AgyRelay in the CPA store](images/zh-install.png)

## 2. Install or reuse agy

Enable AgyRelay under **Plugins → Installed**. Leave `binary_path` at its default value, `agy`.

![AgyRelay settings and enable switch](images/zh-edit-plugin.png)

Sign in on the same site with **Remember password** enabled. Open **AgyRelay accounts** and check the platform and mount. If you need a proxy, configure CPA’s network proxy and enable **Use CPA proxy** first. Click **Install agy** and wait for a version number. The plugin verifies the official package. You can leave the page during installation.

![Mounted data directory and Install agy button](images/zh-cli-install.png)

AgyRelay uses an existing CLI if it can find one. You can also open the gear menu and set `binary_path` to its full path inside the container. AgyRelay never replaces a manual installation.

![The binary_path field and Save button](images/zh-agy-path.png)

## 3. Sign in with Google

On Linux or macOS, sign in to the CPA panel on the same site with **Remember password** enabled. Use a trusted browser because the accounts page reads your saved management login. On Windows, use [manual sign-in](#windows).

1. Open **AgyRelay accounts** in the sidebar and click **Add account**.
2. Click **Open Google sign-in**. To sign in from another browser, copy the link.
3. Paste Google’s authorization code back into the accounts page and click **Add**. Once the account shows as enabled, [send your first request](../README.md#send-your-first-request).

![Google sign-in with a sample link and authorization code field](images/zh-google-login.png)

## Docker

Use a CPA image with plugin support. Keep the existing configuration, `auths`, plugin and log mounts. Append **one line** under the CPA service’s `volumes`.

```yaml
- ./agy-relay:/agy-relay
```

Give the CPA user read, write and execute access to `./agy-relay` on a filesystem that supports hard links. Restrict access to trusted users and keep it out of source control and public backups. For an existing container, follow the migration instructions below first. For a new deployment, run `docker compose up -d`, confirm **Mounted at /agy-relay** on the accounts page, then [install the CLI](#2-install-or-reuse-agy).

![Compose instructions when a volume is missing](images/zh-cli-mount.png)

- `/agy-relay/bin/agy` is the active executable. `versions/` holds the releases and `runtime.json` tracks the installation. Run `docker compose exec cli-proxy-api /agy-relay/bin/agy --version` with your service name to check the version.
- `accounts/<account>/.gemini/` holds the CLI’s sign-in and session state. The signing key lives under `config/conversation.key` and model caches under `cache/`. **Persist CPA’s `auth-dir` separately.** Its records track account status and HOME. Keep runtime data outside that directory.
- The panel inspects the container’s mount table and warns about temporary, read-only and `noexec` mounts. Reuse the same host directory or named volume when recreating the container. AgyRelay does not edit Docker settings on the host.
- Stop writes and back up the entire runtime directory, CPA’s `auth-dir` and any external account homes together. Use a tool such as tar that preserves hard links, hidden files and permissions. Restore to the same container paths. If the backup treats `bin/agy` and the corresponding version as two independent files, the panel treats the CLI as a manual installation to avoid overwriting it.

**Upgrading an existing container**　Stop writes and back up CPA’s `auth-dir`, each original account HOME and the existing signing key (usually `/root/.config/cpa-agy-relay/conversation.key`) before removing the container. Mount the homes at their original paths to preserve session affinity. If the old key remains visible, the first signing operation copies it and keeps the original. Otherwise, copy it into `config/conversation.key` on the new volume with mode `0600` before startup. Never overwrite an existing key. Adding a volume does not migrate existing accounts. See [account migration](reference.md#multiple-accounts) and [CLI version management](reference.md#manage-cli-versions).

## Windows

Sign in to Google with `agy.exe` and set `binary_path` to its path. Create `agy-relay-work.json` in CPA’s `auth-dir`. Replace the email and home path below. The `home` directory contains `.gemini` and must be accessible to the user running CPA. Use a separate home for each account.

```json
{
  "type": "agy-relay",
  "email": "work@example.com",
  "home": "C:/Users/Alice",
  "disabled": false
}
```

## Manual installation

Download the ZIP for CPA’s operating system and CPU architecture from [GitHub Releases](https://github.com/longafterx/cpa-agy-relay/releases/latest) and verify its checksum. Extract the library to CPA’s plugin directory (default `plugins/`). Keep its original name, `cpa-agy-relay.so` on Linux, `cpa-agy-relay.dylib` on macOS or `cpa-agy-relay.dll` on Windows.

Merge the fields you need into CPA’s `config.yaml` and adjust the path. Restart CPA and check **Plugins → Installed**.

```yaml
plugins:
  enabled: true
  configs:
    cpa-agy-relay:
      enabled: true
      binary_path: "agy"
```

## Build from source

Install Go 1.26.10 or later, Make and a C compiler. The following commands build for the current platform and write a ZIP and its SHA-256 checksum to `dist/`.

```sh
git clone https://github.com/longafterx/cpa-agy-relay.git
cd cpa-agy-relay
make package
```

The default `make package` builds one library with both native entry points. To prepare a standalone v1 rollback package, run `make package ABI=v1` from the same source. Its ZIP ends in `_v1.zip` and is written to `dist/v1/` with its own SHA-256 file. Both archives contain the same library name. Keep the backup outside the plugin directory. See [plugin ABI and rollback](reference.md#plugin-abi-and-rollback).

To build a specific version, check out its tag and pass the version number without the leading `v`. For example, run `git switch --detach v0.12.0` followed by `make package VERSION=0.12.0`.

[Security](../SECURITY.md) · [Development](reference.md#development)
