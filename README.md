# CPS — Claude Personal Share

**为 CLIProxyAPI / VibeProxy 提供 Claude OAuth 周用量估算、账户限额与自动切换。**

**简体中文** · [English](README_EN.md)

[![Validate](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml/badge.svg)](https://github.com/ZijiYu/CPS/actions/workflows/ci.yml)
[![Go](https://img.shields.io/badge/Go-1.26.10%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

CPS 复用代理中已有的 Claude OAuth 凭证，为每个账户维护本地周账本。累计估算用量达到上限后，插件切换到下一个可用账户；确认官方周重置后，再恢复该账户的可用份额。中文管理页面内嵌于 CPAMC，无需单独部署前端。

> [!IMPORTANT]
> 默认上限为官方周额度的 **10 个百分点**，可全局修改或为账户单独设置。用量来自官方周使用率的增量估算；他人并发、统计延迟和读数精度都会影响结果，单次请求也可能越过上限。**这不是精确的独立用量归因，也不保证实际消耗始终低于设定上限。**

[快速开始](#快速开始) · [管理页面](#管理页面) · [计量方式与边界](#计量方式与边界) · [配置参考](#配置参考) · [开发与验证](#开发与验证)

## 功能

- **按账户设置上限**：默认 10 个百分点，可设为 0.1–100；支持账户单独覆盖，修改后保留当周已用量。
- **自动切换与恢复**：达到本地上限或上游额度不可用时选择其他可用账户；恢复份额需要官方新周证据。
- **当前账户与手动切换**：管理页高亮正在使用的账户，标出使用顺位和进行中的请求；可手动指定账户，或恢复自动顺序。
- **中文 CPAMC 管理页**：复用控制台登录，查看本地估算、官方剩余、重置时间与操作记录，支持改名、暂停和 JSON 概览导出。
- **额度查询限流处理**：按账户限制查询频率并在失败后退避；满足新鲜度和余量条件时复用读数，后续用官方增量校正临时估算。
- **本地持久化与安装备份**：同一规范化 email 的凭证共用账本；安装器合并配置并备份原文件，旧金额账本单独保留。

## 快速开始

### 1. 确认宿主与平台

| 环境 | 范围 |
| --- | --- |
| VibeProxy **1.8.358**，内置 CPA **8.0.56** | Apple Silicon 本机实际宿主测试 |
| CLIProxyAPI **8.1.7** | Apple Silicon；SDK 固定使用此版本 |
| Linux | 支持 amd64 / arm64 构建；CI 在 amd64 测试两个官方宿主 |
| 暂不支持 | Intel macOS、Windows、CPA Home、多实例共享账本 |

宿主需已有可用的 Claude OAuth 凭证，并启用 Management API。CPS 是运行于宿主中的原生插件。

### 2. 从源码构建

需要 **Go 1.26.10+、C 编译器和 make**。macOS 可使用 Xcode Command Line Tools 提供的 clang。开发检查另需 Node.js，原生宿主测试与打包需 Python 3。

```bash
git clone https://github.com/ZijiYu/CPS.git
cd CPS
make build
```

产物为 `dist/claude-weekly-share.dylib`（macOS）或 `dist/claude-weekly-share.so`（Linux），以及安装器 `dist/cps-install`。插件 ID 为 `claude-weekly-share`，请保留动态库名称。

> 当前源码版本为 **0.1.2**。仓库中旧的 `v1.0.2` Release 属于此前的 Codex Profile Switcher，不适用于本插件。旧项目已从当前文件树移除，Git 历史保留。

### 3. 安装到 VibeProxy

```bash
./dist/cps-install --dry-run --enable
./dist/cps-install --enable
```

安装器会：

1. 在 Apple Silicon 上，将动态库放入 `~/.cli-proxy-api/plugins/darwin/arm64/`。
2. 合并持久化的 `~/.cli-proxy-api/config.yaml`，保留已有管理密钥及其他插件设置。
3. 在 `~/.cli-proxy-api/cps-backups/<时间>/` 备份原配置及原插件；配置备份权限为 0600。
4. 将计量模式设为 `official_percentage_delta`，默认账本目录为配置文件旁的 `cps-data/`。`--enable` 启用估算限额；不加该参数时首次安装保持停用，已有启用状态保留。

安装器不修改 VibeProxy 应用包、OAuth 文件或自动生成的 `merged-config.yaml`，也不自行退出应用。VibeProxy 可自动重载持久化覆盖；如未加载，退出并重新打开。

已有自定义 `plugins.dir` 时，安装器拒绝覆盖，请手动安装到原目录。确保输入动态库与当前系统和架构一致。

启用前应接受上述估算误差。可以先在临时实例用 `./dist/cps-install --config /path/to/test/config.yaml --enable` 验证页面与请求链路。若主动选择严格模式，因缺少精确归因数据，当前所有 Claude 请求都会被拒绝。

### 独立 CLIProxyAPI / 手动安装

停止对应服务，复制当前平台动态库，例如 macOS：

```bash
mkdir -p "$HOME/.cli-proxy-api/plugins/darwin/arm64"
install -m 755 dist/claude-weekly-share.dylib \
  "$HOME/.cli-proxy-api/plugins/darwin/arm64/claude-weekly-share.dylib"
```

Linux 使用 `plugins/linux/amd64/` 或 `plugins/linux/arm64/` 及 `.so`。把 [示例配置](configs/example.yaml) 合并进持久化配置，替换真实绝对路径。独立 CPA 的安装器可指定 `--config /path/to/config.yaml`。

宿主需启用 Management API，沿用现有 CPAMC 管理密钥。旧字段为 `remote-management.secret-key`，v8 为 `management.secret-key`，避免维护冲突字段。

安装前可加 `--dry-run` 预览。`--library /absolute/path/to/claude-weekly-share.so` 可指定动态库；默认从当前工作目录的 `dist/` 读取对应平台文件。安装完成后重新启动服务。

## 管理页面

启用插件后可在 CPAMC →「Claude 周份额」打开，或访问：

```text
http://localhost:8318/v0/resource/plugins/claude-weekly-share/index.html
```

独立 CPA 常用端口为 `8317`，以实际配置为准。管理页目前为中文。0.1.2 移除了插件独立的管理密钥输入框，自动复用同源 VibeProxy／CPAMC 已保存的登录会话；刷新插件页面也会自动连接。

首次使用请在原控制台登录并勾选「记住密码」，然后从菜单打开本插件。未登录、会话失效或未保存登录时，本页只提供返回原控制台的入口，不要求在插件重复输入密钥。控制台退出登录后，插件会清空页面中的账户数据并断开。

会话绑定浏览器和网站地址：`localhost:8318` 与 `127.0.0.1:8318` 属于不同来源。VibeProxy 的 Open Dashboard 默认使用 `localhost`，建议始终从该控制台菜单进入。跨来源部署目前没有认证桥接，需在插件所在来源的控制台完成登录。

插件仅只读复用 CPAMC 当前 v2 会话，不另存密钥，不把密钥放入 URL、静态页面或导出数据；后台 Management API 仍由宿主验证管理密钥。已停用或被 CPAMC 淘汰的旧版登录记录不会被恢复。

页面将以下信息分开：

- 本地采样增量估算，例如 **3.2% / 10%**；严格模式显示「无法归因」，不是伪造的 0%。
- 整个席位官方周剩余：由官方使用率计算，与本地份额独立。
- 官方周重置时间、轮询状态、错误与操作记录。

官方模式的账户设置只修改名称、暂停状态与本账户周上限，拒绝 `weekly_capacity_usd`。改名、重新登录、页面刷新不产生新额度。

账户按顺位使用：宿主优先级高的在前，相同时按凭证 ID，第一个可用的账户接收新请求，用到上限后换下一个。管理页高亮「当前使用」的账户，并标出顺位和「请求中」。在账户卡片上点「切换到此账户」可手动指定账户，「恢复自动」回到自动顺序；指定的账户不可用时自动回落，恢复后重新优先使用。切换从下一个请求起生效，不会丢失 Claude Code 的对话上下文，但不同账户不共享提示缓存，新账户的第一个请求需要重新建立缓存。

## 计量方式与边界

目标是为每个 OAuth 席位设定本地周使用上限，达到后切换账户，确认官方周重置后恢复。当前官方数据无法精确区分本代理与其他来源的消耗。

份额默认是 10 个百分点。管理页顶部的「修改默认上限」可以改这个默认值，每个账户的「账户设置」里还可以单独填一个上限，留空则跟随默认值；范围 0.1 至 100。两者都保存在本地账本里，修改不会清空本周已用账目，调低后已用量达到新上限的账户会立即停用。

Team 当前分 Standard / Premium 席位，Pro 是个人套餐名称。套餐名称及五小时额度倍数不能用于推导固定的周 Token 容量。

实际只读检查中，OAuth 提供 `seven_day.utilization` 与 `resets_at`，但 `usage_scopes`、`seven_day_breakdown`、`weekly_scoped_shares` 都为空，无法精确计算本地占该席位官方周额度的比例。详情见 [官方额度的数据边界](docs/CLAUDE-QUOTA.md)。

**默认模式无需订阅价格、金额预算或手填总容量。** `official_percentage_delta` 按各账户的官方周使用率增量计量；限流时的临时估算使用本周期已观测的百分比与 Token 权重比例，后续再用官方读数校正，不推导固定周 Token 容量。

精确归因尚不可用。可选 `official_weekly_share` 是严格模式：数据不足就拒绝请求。不要把默认增量估算描述为精确官方计量。

### 默认估算流程

1. 选出尚未达到上限、上游可用的账户，保留宿主账户优先级。
2. 请求前取得官方周读数并持久化起始值；查询受每账户频率限制，间隔内复用缓存读数。同一账户只允许一个未结算请求窗口。
3. 请求结束后默认等待 2 秒，再尝试读取，将 `max(0, 结束读数 - 起始读数)` 加到本地账本。例如 **40% → 43%**，本地估算增加 **3 个百分点**，不会计入此前的 40%。
4. 无法及时取得结束读数时，按本周期已观测的百分比与 Token 权重比例暂估并释放账户。证据不足时暂估可能为 0；下一次有效读数用该段官方增量替换临时估算。
5. 累计达到上限后停止选用该账户；一次请求可能让 9 个百分点变为 11 个百分点。所有账户都不可用时拒绝请求。
6. 仅旧周到期且官方给出显著向后的新周时间时开启新周期。五小时额度重置或 OAuth 续期不恢复本周份额。

正常采样不计入空闲时段的增长；存在待校正的暂估区间时，后续读数覆盖整个区间，其中可能包含空闲时间或他人的消耗。**临时估算期间，上限最迟要到下一次成功读数校正后才生效。**

**误差边界：** 他人在采样或校正区间同时使用会使估算偏高；官方统计延迟、舍入及区间外迟到的消耗也可能导致漏计。2 秒等待不能证明全部消耗已入账，「保守估算」不是数学上的确定上界，也不能保证实际独立消耗绝不超过设定上限。插件只记录安装启用后的请求，不能追溯此前本地用量。

### 宿主版本差异

8.0.56 不支持 `TerminateScope=credential`，调度后的复查失败会拒绝当前请求，下次请求重新调度。8.1.7 支持在同一请求尝试下一凭证。两个版本均保留拒绝保护；兼容宿主并不代表已经解决官方额度归因。

## 配置参考

将 [示例配置](configs/example.yaml) 合并进**持久化** `config.yaml`，不要编辑 `merged-config.yaml`。周上限在管理页设置并保存在本地账本。

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `metering_mode` | `official_percentage_delta` | 默认增量估算；`official_weekly_share` 为严格拒绝模式 |
| `settle_delay` | `2s` | 请求结束后等待再读官方用量，范围 0 至 30 秒；不能保证读数完全更新 |
| `data_dir` | `plugins/data/claude-weekly-share` | 建议绝对路径；运行时不可更改。安装器默认使用配置文件旁的 `cps-data/` |
| `settle_timeout` | `10s` | 采样延迟之后等待读数的上限，范围 0 至 5 分钟；查询闸门无法及时开放时可提前暂估，下次读数校正 |
| `poll_interval` | `5m` | 官方额度轮询，范围 1 分钟至 1 小时 |
| `quota_min_interval` | `1m` | 每账户在此间隔内最多查询 2 次（一个请求窗口的前后各一次），范围 10 秒至轮询间隔；查询失败按此间隔倍增退避，上限为轮询间隔，另遵循 `Retry-After`（最长 1 小时） |
| `max_quota_age` | `15m` | 读数有效期，不小于轮询间隔，最长 24 小时 |
| `fallback_headroom_percent` | `10` | 查询暂时失败时，仅当上一次读数仍有效、周周期未到期，且周额度与已知五小时额度均至少剩这些百分点，才沿用它继续路由 |

`priority: 100` 是宿主插件顺序，不是份额比例。停用、卸载插件或绕过插件的调用不受其保护；关闭管理页面不影响后台运行。

早期金额计量只在显式设置 `metering_mode: calibrated_api_equivalent_estimate` 时使用，不能满足官方 10% 需求。保留它用于历史账本和回归测试，详见 [旧金额计量说明](docs/LEGACY-API-BUDGET.md)。

## 网络、数据与备份

后台使用已有 OAuth Token 查询固定 HTTPS 端点 `https://api.anthropic.com/api/oauth/usage`，拒绝重定向，不刷新或写回凭证。读取凭证的 `proxy_url`，其次使用进程代理环境变量；`none` / `direct` 显式直连。CPA 全局 `proxy-url` 不自动传入插件客户端。

百分比数据库为 `data_dir/weekly.db`，与旧金额及账户元数据 `ledger.db` 分开，绝不混用单位。目录按 0700、数据库按 0600 创建。不保存 Token、客户端 API Key、提示词或回复正文。备份前停止 CPA，再复制整个目录。JSON 导出仅为概览，不是数据库备份。不要复制成两套同时运行的账本。历史周期与去重记录暂不自动清理。重启时仍在执行、无法确认结束的请求会暂停该账户到新周；已经结束但只缺结束快照的请求可由后台补结算。

周重置以官方 `seven_day.resets_at` 与新鲜证据为依据，OAuth 续期、五小时恢复、页面刷新或本地时间经过都不会清零账本。确认周期仍然不能解决独立份额归因。

## 开发与验证

```bash
make test check build
python3 scripts/abi_smoke.py dist/claude-weekly-share.dylib
python3 scripts/host_smoke.py /path/to/cli-proxy-api dist/claude-weekly-share.dylib
python3 scripts/compat_smoke.py --version 8.0.56 --version 8.1.7 \
  --library dist/claude-weekly-share.dylib
```

兼容脚本下载官方 Release 并核对 SHA-256，再用临时配置、合成凭证及 loopback 上游测试。测试覆盖百分比采样的 A → B 切换与达到上限后的拒绝、严格模式拒绝及旧模式回归。百分比 HTTPS 模拟使用 `cpsintegration` 标签构建的测试库，仅允许其信任临时测试 CA；正式库不包含该入口，官方端点与 TLS 验证保持固定。这些测试不读取本机 OAuth、不消耗真实模型额度，不能被当成官方份额精度的验证。

```bash
npm ci
npx playwright install chromium
npm run test:ui
make package VERSION=0.1.2
```

已有 Chrome 可设置 `CPS_CHROME` 为其可执行文件路径。Linux 的扩展名改为 `.so`。

商店索引为 [`registry.json`](https://raw.githubusercontent.com/ZijiYu/CPS/main/registry.json)；只有发布附带本插件平台 ZIP 与 `checksums.txt` 的 Release 后，商店安装才可用。旧 `v1.0.2` Release 不提供这些产物。

## 文档与许可

[管理 API](docs/API.md) · [架构与状态机](docs/ARCHITECTURE.md) · [官方额度限制](docs/CLAUDE-QUOTA.md) · [旧金额计量](docs/LEGACY-API-BUDGET.md) · [问题反馈](https://github.com/ZijiYu/CPS/issues)

MIT License，见 [LICENSE](LICENSE)、[NOTICE](NOTICE) 与 [第三方许可](THIRD_PARTY_LICENSES.txt)。本项目是独立插件，与 Anthropic 或 VibeProxy 维护者无隶属关系。
