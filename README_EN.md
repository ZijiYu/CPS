# CPS — Claude Personal Share

**Claude OAuth weekly usage estimates, per-account limits, and automatic account rotation for CLIProxyAPI / VibeProxy.**

[简体中文](README.md) · **English**

[![Validate](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml/badge.svg)](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26.10%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

CPS reuses the Claude OAuth credentials already configured in your proxy and maintains a local weekly ledger for each account. When estimated usage reaches an account's limit, the plugin selects another available account. The allowance becomes available again after a confirmed official weekly reset. Its Chinese dashboard runs inside CPAMC, with no separate frontend deployment.

> [!IMPORTANT]
> The default limit is **10 percentage points** of the account's official weekly allowance, adjustable globally or per account. Usage is estimated from changes in official weekly utilization. Concurrent use elsewhere, reporting delays, and rounding affect the result, and a single request can exceed the threshold. **This does not provide exact attribution of local usage or guarantee that actual consumption stays below the configured limit.**

## Features

- **Weekly limit per account:** 10 percentage points by default, adjustable globally or per account.
- **Automatic rotation and recovery:** move to the next account at the limit; restore it after a confirmed official weekly reset.
- **Account in use and manual switching:** the dashboard highlights the serving account; choose one by hand or return to the automatic order.
- **Dashboard in CPAMC:** reuses the console login (interface in Chinese).

## Sample

![Sample CPS dashboard: default weekly limit, the account in use, and each account's usage this week](docs/assets/dashboard.png)

Sample data: account A has reached its limit, B is in use with a request running, and C has its own 15% limit and can be chosen with **「切换到此账户」** (Switch to this account).

## Quick start

Requires VibeProxy on Apple Silicon (or CLIProxyAPI 8.1.7 / Linux) with working Claude OAuth credentials. Building needs Go 1.26.10+, a C compiler, and make.

```bash
git clone https://github.com/ZijiYu/CPS.git && cd CPS
make build
./dist/cps-install --enable
```

The installer backs up your configuration and any existing plugin. If VibeProxy does not load the plugin, quit and reopen it. Then sign in to the console with **Remember password** enabled and open **「Claude 周份额」** (Claude Weekly Share) from its menu.

For standalone CLIProxyAPI, manual installation, and Linux paths, see the [user guide](docs/GUIDE_EN.md#installation).

## How it works

Before and after each request, the plugin reads the account's official weekly utilization and adds the difference to a local ledger. Once the ledger reaches the limit, the account is no longer selected. When quota reads are rate limited, usage is estimated from tokens and reconciled at the next reading. See [metering and limitations](docs/GUIDE_EN.md#metering-and-limitations).

## Documentation

- [User guide](docs/GUIDE_EN.md): installation, dashboard, metering, configuration, storage and backups, development
- [Management API](docs/API.md) · [Architecture](docs/ARCHITECTURE.md) · [Official quota data boundaries](docs/CLAUDE-QUOTA.md) · [Legacy API budgeting](docs/LEGACY-API-BUDGET.md) (these four are in Chinese)
- [Report an issue](https://github.com/ZijiYu/CPS/issues)

Licensed under MIT. See [LICENSE](LICENSE), [NOTICE](NOTICE), and [third-party licenses](THIRD_PARTY_LICENSES.txt). This is an independent plugin, unaffiliated with Anthropic or the VibeProxy maintainers.
