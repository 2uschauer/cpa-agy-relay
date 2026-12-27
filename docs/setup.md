# AgyRelay setup guide

[Home](../README.md) · [Reference](reference.md) · [简体中文](setup.zh-CN.md)

Use CPA v8 with dynamic plugin support. The Linux `no-plugin` build cannot load AgyRelay. Install the [official Antigravity CLI](https://antigravity.google/product/antigravity-cli) where CPA runs. For containers, check [Docker paths and storage](#docker) first. The screenshots show the Chinese interface.

## 1. Install the plugin

Open **Plugins → Store** in the CPA panel. Search for **AgyRelay**, confirm the ID `cpa-agy-relay` and repository `longafterx/cpa-agy-relay`, then click **Install**. Verify the repository name if the panel asks you to confirm a third-party plugin. You can also [install manually](#manual-installation).

![Install button for AgyRelay in the CPA store](images/zh-install.png)

## 2. Check the agy path

Open **Plugins → Installed**, enable AgyRelay and select the gear icon. Keep the default path if CPA can already find `agy` via `PATH`.

![AgyRelay settings and enable switch](images/zh-edit-plugin.png)

Run `command -v agy` on Linux or macOS to find the executable. Enter its full path in `binary_path` and save. You can leave `workdir` empty.

![The binary_path field and Save button](images/zh-agy-path.png)

## 3. Sign in with Google

On Linux or macOS, sign in to the CPA panel on the same site with **Remember password** enabled. Use a trusted browser because the accounts page reads your saved management login. On Windows, use [manual sign-in](#windows).

1. Open **AgyRelay accounts** in the sidebar and click **Add account**.
2. Click **Open Google sign-in**. To sign in from another browser, copy the link.
3. Paste Google’s authorization code back into the accounts page and click **Add**. Once the account shows as enabled, [send your first request](../README.md#send-your-first-request).

![Google sign-in with a sample link and authorization code field](images/zh-google-login.png)

## Docker

Use `docker exec <container> sh -c 'command -v agy'` to find the executable inside the container. Persist CPA’s `auth-dir` and the plugin’s `accounts_dir` in separate directories, such as `/data/auth` and `/data/agy-accounts`. Keeping the account homes inside `auth-dir` makes CPA scan internal CLI files. See [account migration](reference.md#multiple-accounts).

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
      binary_path: "/opt/agy/bin/agy"
```

## Build from source

Install Go 1.23 or later, Make and a C compiler. The following commands build for the current platform and write a ZIP and its SHA-256 checksum to `dist/`.

```sh
git clone https://github.com/longafterx/cpa-agy-relay.git
cd cpa-agy-relay
make package
```

To build a specific version, check out its tag and pass the version number without the leading `v`. For example, run `git switch --detach v0.12.0` followed by `make package VERSION=0.12.0`.

[Security](../SECURITY.md) · [Development](reference.md#development)
