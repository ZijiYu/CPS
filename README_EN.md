# CPS — Claude Personal Share

**Claude OAuth weekly usage estimates, per-account limits, and automatic account rotation for CLIProxyAPI / VibeProxy.**

[简体中文](README.md) · **English**

[![Validate](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml/badge.svg)](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26.10%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

CPS reuses the Claude OAuth credentials already configured in your proxy and maintains a local weekly ledger for each account. When estimated usage reaches an account's limit, the plugin selects another available account. The allowance becomes available again after a confirmed official weekly reset. Its Chinese dashboard runs inside CPAMC, with no separate frontend deployment.

> [!IMPORTANT]
> The default limit is **10 percentage points** of the account's official weekly allowance, adjustable globally or per account. Usage is estimated from changes in official weekly utilization. Concurrent use elsewhere, reporting delays, and rounding affect the result, and a single request can exceed the threshold. **This does not provide exact attribution of local usage or guarantee that actual consumption stays below the configured limit.**

[Quick start](#quick-start) · [Dashboard](#dashboard) · [Metering and limitations](#metering-and-limitations) · [Configuration](#configuration) · [Development and validation](#development-and-validation)

## Features

- **Per-account limits:** a default of 10 percentage points, adjustable from 0.1 to 100, with optional account overrides. Changes preserve usage already recorded for the week.
- **Automatic rotation and recovery:** select another available account when the local limit is reached or upstream quota is unavailable. Restoring the weekly allowance requires official evidence of a new period.
- **Account in use and manual switching:** the dashboard highlights the account serving requests and shows each account's place in the order and any running request. You can choose an account by hand or return to the automatic order.
- **Chinese CPAMC dashboard:** reuse the console's login to view local estimates, official remaining quota, reset times, and activity. Rename or pause accounts and export a JSON overview.
- **Quota rate-limit handling:** throttle reads per account and back off after failures. Reuse sufficiently fresh snapshots with enough headroom, then reconcile provisional estimates when new official readings arrive.
- **Local persistence and installation backups:** credentials with the same normalized email share a ledger. The installer merges configuration and backs up existing files; legacy monetary ledgers remain separate.

## Quick start

### 1. Check your host and platform

| Environment | Validation or support scope |
| --- | --- |
| VibeProxy **1.8.358**, bundled CPA **8.0.56** | Tested with the actual host on Apple Silicon |
| CLIProxyAPI **8.1.7** | Apple Silicon; the SDK dependency is pinned to this version |
| Linux **amd64 / arm64** | Builds supported; CI tests both CPA versions above on amd64 |
| Not currently supported | Intel macOS, Windows, CPA Home, or a shared ledger across multiple instances |

Your host needs working Claude OAuth credentials and an enabled Management API. CPS is a native plugin that runs inside the proxy host.

### 2. Build from source

Install **Go 1.26.10+, a C compiler, and make**. On macOS, clang from Xcode Command Line Tools is sufficient. Development checks also need Node.js; native host tests and packaging need Python 3.

```bash
git clone https://github.com/ZijiYu/CPS.git
cd CPS
make build
```

Outputs are `dist/claude-weekly-share.dylib` (macOS) or `dist/claude-weekly-share.so` (Linux), plus the installer at `dist/cps-install`. The plugin ID is `claude-weekly-share`; keep the library filename unchanged.

> The current source version is **0.1.2**. The repository's older `v1.0.2` release belongs to the previous Codex Profile Switcher project and does not apply to this plugin. That project has been removed from the current tree but remains in Git history.

### 3. Install into VibeProxy

Preview the paths and configuration, then install:

```bash
./dist/cps-install --dry-run --enable
./dist/cps-install --enable
```

The installer:

1. Places the library in the platform plugin directory, `~/.cli-proxy-api/plugins/darwin/arm64/` on Apple Silicon.
2. Merges the persistent `~/.cli-proxy-api/config.yaml`, preserving the existing management key and other plugin settings.
3. Backs up the previous configuration and plugin under `~/.cli-proxy-api/cps-backups/<timestamp>/`. Configuration backups use `0600` permissions.
4. Sets `metering_mode: official_percentage_delta`, with the ledger in `cps-data/` beside the configuration file. `--enable` activates metering. Without it, a first installation stays disabled and an existing enabled state is preserved.

VibeProxy can reload its persistent configuration automatically. If the plugin does not load, quit and reopen the app. The installer leaves the app bundle, OAuth files, and generated `merged-config.yaml` untouched and does not quit the app for you.

If you have a custom `plugins.dir`, install manually into that directory instead. The library must match your operating system and architecture. To try the setup in a temporary instance first:

```bash
./dist/cps-install --config /absolute/path/to/test/config.yaml --enable
```

Enable the plugin only if you accept the estimation limits described below. Selecting strict mode currently rejects all Claude requests because exact attribution data is unavailable.

### Standalone CLIProxyAPI / manual installation

For standalone CPA, pass `--config /absolute/path/to/config.yaml` to select its persistent configuration. Add `--dry-run` to preview the installation. Use `--library /absolute/path/to/claude-weekly-share.so` to select a library explicitly; otherwise, the installer reads the platform-specific file from `dist/` in the current working directory.

For manual installation, stop the service, copy the library into the appropriate OS / architecture subdirectory of your plugin directory, and merge the [example configuration](configs/example.yaml). For example, on Apple Silicon with the default directory:

```bash
mkdir -p "$HOME/.cli-proxy-api/plugins/darwin/arm64"
install -m 755 dist/claude-weekly-share.dylib \
  "$HOME/.cli-proxy-api/plugins/darwin/arm64/claude-weekly-share.dylib"
```

On Linux, use `plugins/linux/amd64/` or `plugins/linux/arm64/` and the `.so` extension. Fill in real absolute paths in the configuration and restart the service afterward.

Reuse the existing CPAMC management key: older hosts use `remote-management.secret-key`, while v8 uses `management.secret-key`. Avoid maintaining conflicting fields.

## Dashboard

Sign in to the VibeProxy / CPAMC console with **Remember password** enabled, then open **「Claude 周份额」** (Claude Weekly Share) from its menu. You can also visit this URL on the same origin where you signed in:

```text
http://localhost:8318/v0/resource/plugins/claude-weekly-share/index.html
```

Standalone CPA commonly uses port `8317`; use the port in your configuration. **The dashboard currently uses Chinese; this English README documents the same interface.**

The dashboard displays local estimates separately from official account-wide usage:

| Metric | Meaning |
| --- | --- |
| Local weekly usage, such as **3.2% / 10%** | Estimated utilization recorded locally / the account's current limit, in percentage points |
| Official weekly remaining quota | Derived from utilization of the entire seat, including use elsewhere |

Use **「修改默认上限」** (Change default limit) for accounts without an override. In **「账户设置」** (Account settings), set an individual limit or leave it blank to follow the default. Limits range from 0.1 to 100 percentage points and are stored in the local ledger. Changes preserve recorded weekly usage. Lowering the limit immediately makes an account unavailable if its recorded usage has already reached it. Renaming an account, signing in again, or refreshing the page does not grant more allowance. Official metering modes reject the legacy `weekly_capacity_usd` setting.

Accounts are used in order: higher host priority first, then credential ID. The first available account receives new requests until it reaches its limit. The dashboard highlights the account **「当前使用」** (in use) and shows each account's position and any **「请求中」** (running) request. **「切换到此账户」** (Switch to this account) chooses an account by hand and **「恢复自动」** (Restore automatic) returns to the automatic order. If the chosen account cannot serve, routing falls back automatically and prefers it again once it recovers. A switch applies from the next request. It does not lose Claude Code's conversation context, but accounts do not share the prompt cache, so the first request on the new account rebuilds it.

The plugin reads the **current v2 saved CPAMC session on the same origin**. It has no separate key-entry field and does not store another copy of the key. If you are signed out, the session has expired, or Remember password was not enabled, return to the host console and sign in. Signing out of the console clears the plugin's account view and disconnects it. Obsolete or disabled login records are not restored. The host still validates the management key for backend API calls.

Browsers treat `localhost:8318` and `127.0.0.1:8318` as different origins. VibeProxy's Open Dashboard uses `localhost` by default, so use that console's menu consistently. There is no cross-origin authentication bridge; sign in to the console on the origin serving the plugin.

## Metering and limitations

The goal is to set a local weekly allowance for each OAuth seat, rotate accounts when it is reached, and restore it after an official weekly reset. Available official data cannot precisely distinguish this proxy's usage from other sources.

The OAuth data checked so far provides `seven_day.utilization` and `resets_at`, but no usable `usage_scopes`, `seven_day_breakdown`, or `weekly_scoped_shares`. Exact local attribution is therefore unavailable. Team Standard / Premium seats, the Pro plan name, and five-hour allowance multipliers also cannot establish a fixed weekly token capacity. See [official quota data boundaries](docs/CLAUDE-QUOTA.md) (Chinese).

**The default mode requires no subscription price, monetary budget, or manually entered total capacity.** It measures changes in each account's official weekly utilization. During throttling, provisional estimates use the relationship between observed percentage deltas and token weights in the current period, then reconcile against official readings. This does not infer a fixed weekly token capacity.

### Default estimation flow

1. Select an upstream-available account below its local limit, preserving the host's account priorities.
2. Obtain official weekly utilization before the request and persist the starting value. Reads are throttled per account; requests within the interval reuse cached readings. Each account permits only one unsettled request window at a time.
3. After the request, wait `2s` by default before attempting another read. Normal settlement adds `max(0, after − before)` to the ledger. For example, **40% → 43%** adds **3 percentage points** locally; the earlier 40% is not charged.
4. If a final reading cannot be obtained in time, provisionally settle using the ratio between observed percentage deltas and token weights in the current period, then release the account. With insufficient evidence, the provisional charge can be zero. The next valid snapshot replaces provisional charges with the official delta across that span.
5. Stop selecting the account once its ledger reaches the limit. One request can move usage from 9 to 11 percentage points. Reject requests if no account is available.
6. Start a new period only after the old week expires and official data confirms a substantially later weekly reset time. Five-hour resets and OAuth renewals do not restore the local weekly allowance.

Normal sampling excludes growth during idle periods. If a provisional span remains open, reconciliation covers the entire span and can include idle time or other people's consumption. **During provisional settlement, enforcement can lag until the next successful reading reconciles usage.**

**Estimation limits:** external use during a sampling or reconciliation span can overstate local usage. Reporting delays, rounding, and consumption reported after the span can cause undercounting. Waiting two seconds does not prove that all usage has been reported. A conservative estimate is not a guaranteed upper bound. The plugin records requests after installation and activation and cannot reconstruct earlier local consumption.

### Metering modes and host differences

| `metering_mode` | Behavior |
| --- | --- |
| `official_percentage_delta` (default) | Estimate official weekly utilization deltas and apply local thresholds with account rotation |
| `official_weekly_share` | Strict mode: reject requests without exact attribution data; currently cannot admit Claude requests |
| `calibrated_api_equivalent_estimate` | Legacy monetary mode for historical ledgers and regression tests; does not measure official weekly share. See [legacy API budgeting](docs/LEGACY-API-BUDGET.md) (Chinese) |

CPA **8.0.56** does not support `TerminateScope=credential`: a failed post-selection check rejects the current request, and the next request is scheduled again. CPA **8.1.7** can try the next credential within the same request. Both versions retain rejection safeguards. Host compatibility does not resolve usage attribution.

## Configuration

Merge the [example configuration](configs/example.yaml) into your **persistent** `config.yaml`. Do not edit `merged-config.yaml`. Set weekly limits in the dashboard; they are stored in the local ledger.

| Field | Default | Description |
| --- | --- | --- |
| `metering_mode` | `official_percentage_delta` | See the metering modes above |
| `data_dir` | `plugins/data/claude-weekly-share` | Prefer an absolute path; cannot change at runtime. The installer defaults to `cps-data/` beside the configuration file |
| `settle_delay` | `2s` | Delay before attempting a final reading, from 0 to 30 seconds; does not guarantee updated official statistics |
| `settle_timeout` | `10s` | Maximum wait for a reading after the delay, from 0 to 5 minutes; provisional settlement can happen earlier if the query gate cannot open in time |
| `poll_interval` | `5m` | Background polling interval, from 1 minute to 1 hour |
| `quota_min_interval` | `1m` | At most 2 reads per account per interval; from 10 seconds to the polling interval. Failures trigger exponential backoff up to the polling interval; `Retry-After` can extend it to at most 1 hour |
| `max_quota_age` | `15m` | Snapshot validity, at least the polling interval and at most 24 hours |
| `fallback_headroom_percent` | `10` | On a temporary query failure, continue routing only if the previous snapshot is still valid, its weekly period has not expired, and both weekly and known five-hour quotas have at least this many percentage points remaining |

`priority: 100` sets the host's plugin execution order. Disabling, uninstalling, or bypassing the plugin removes its protection. Closing the dashboard leaves background processing active.

## Network, storage, and backups

**Network.** The plugin queries the fixed HTTPS endpoint `https://api.anthropic.com/api/oauth/usage` using existing OAuth tokens. It rejects redirects and does not refresh or write back credentials. It uses the credential's `proxy_url` first, then process proxy environment variables. `none` / `direct` selects a direct connection. The host's global `proxy-url` is not automatically passed to the plugin client.

**Storage.** `data_dir/weekly.db` stores the percentage ledger; `ledger.db` stores account metadata and the legacy monetary ledger. Their units are kept separate. Directories are created with `0700` permissions and databases with `0600`. OAuth tokens, client API keys, prompts, and response bodies are not stored. Management keys are not included in URLs, static pages, or exports.

**Backup and recovery.** Stop CPA before copying the entire `data_dir`. A JSON export is an overview and cannot restore the full ledger. Do not run two copied ledgers simultaneously. Requests still running at restart whose completion cannot be confirmed keep the account unavailable until a new week. Completed requests awaiting a final snapshot can be settled in the background. Historical periods and deduplication records are not automatically pruned. A five-hour reset, OAuth renewal, page refresh, or the passage of local time does not clear the weekly ledger.

## Development and validation

```bash
make test check build
python3 scripts/abi_smoke.py dist/claude-weekly-share.dylib
python3 scripts/host_smoke.py /path/to/cli-proxy-api dist/claude-weekly-share.dylib
python3 scripts/compat_smoke.py --version 8.0.56 --version 8.1.7 \
  --library dist/claude-weekly-share.dylib
```

Replace `.dylib` with `.so` on Linux. Compatibility tests download official releases, verify SHA-256 checksums, and use temporary configuration, synthetic credentials, and a loopback upstream to check rotation, rejection, and legacy behavior. They do not read local OAuth credentials or consume real model quota. Percentage-mode HTTPS fixtures use a test library built with the `cpsintegration` tag and a temporary CA; production libraries omit that entry point. These tests do not validate the precision of official quota attribution.

```bash
npm ci
npx playwright install chromium
npm run test:ui
make package VERSION=0.1.2
```

To use an existing Chrome installation, set `CPS_CHROME` to its executable path. Packaging writes the platform ZIP and its checksum file to `dist/`.

The store index is [`registry.json`](https://raw.githubusercontent.com/ZijiYu/CPS/main/registry.json). Store installation requires a release containing this plugin's platform ZIPs and `checksums.txt`. The old `v1.0.2` release does not include those artifacts.

## Documentation and license

The detailed documents below are currently in Chinese:

- [Management API](docs/API.md)
- [Architecture and state machine](docs/ARCHITECTURE.md)
- [Official quota data boundaries](docs/CLAUDE-QUOTA.md)
- [Legacy API budgeting](docs/LEGACY-API-BUDGET.md)

[Report an issue](https://github.com/ZijiYu/CPS/issues).

Licensed under MIT. See [LICENSE](LICENSE), [NOTICE](NOTICE), and [third-party licenses](THIRD_PARTY_LICENSES.txt). This is an independent plugin, unaffiliated with Anthropic or the VibeProxy maintainers.
