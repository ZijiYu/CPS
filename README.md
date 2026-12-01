# CPS — Claude Personal Share

Claude OAuth 周额度插件，可直接加载到 CLIProxyAPI / VibeProxy，提供中文 CPAMC 管理页。

**0.1.1 默认使用官方周使用率增量的保守估算。** 累计本地请求采样窗口内的增量，达到 10 个百分点后切换账户；确认官方周重置后恢复。其他人并发、统计延迟和读数精度会造成误差，单次请求可能越过 10%，不是精确的独立份额硬上限。

## 目标与计量限制

目标是每个 OAuth 席位只让本地代理使用其官方周额度的一个份额，达到后换下一个席位，确认该席位周重置后恢复；其他地方的消耗不能算作本地消耗。

份额默认是 10 个百分点。管理页顶部的「修改默认上限」可以改这个默认值，每个账户的「账户设置」里还可以单独填一个上限，留空则跟随默认值；范围 0.1 至 100。两者都保存在本地账本里，修改不会清空本周已用账目，调低后已用量达到新上限的账户会立即停用。下文的「10 个百分点」均指这个默认值。

Team 当前分 Standard / Premium 席位，Pro 是个人套餐名称。套餐名称及五小时额度倍数不能用于推导固定的周 Token 容量。

实际只读检查中，OAuth 提供 `seven_day.utilization` 与 `resets_at`，但 `usage_scopes`、`seven_day_breakdown`、`weekly_scoped_shares` 都为空，无法精确计算本地占该席位官方周额度的比例。详情见 [官方额度的数据边界](docs/CLAUDE-QUOTA.md)。

**Token 数、订阅费、API 价格表、手填金额不再用于计算份额。** 默认 `metering_mode: official_percentage_delta` 直接使用官方读数，因此 Standard、Premium 或其他套餐都按各自的官方周使用率计量，无需填写总容量或手动维护套餐换算系数。

精确归因尚不可用。可选 `official_weekly_share` 是严格模式：数据不足就拒绝请求。不要把默认增量估算描述为精确官方计量。

## 百分比估算如何工作

1. 选出尚未达到 10 个百分点、上游可用的账户。
2. 发往模型前同步查询官方周读数，持久化本次请求的起始值；同一账户只允许一个采样窗口。
3. 请求结束后默认等待 2 秒，再查询官方读数，将 `max(0, 结束读数 - 起始读数)` 加到本地账本。例如从 40% 到 43%，本地估算增加 **3 个百分点**，与账户此前已用的 40% 分开。
4. 累计达到 10 个百分点后暂停该账户并选择下一个；一次请求可能让 9% 直接变为 11%，会记录实际估算值并停止后续调用。
5. 空闲时段的全账户增长不计入本地账本。查询失败或采样未完成时保留在途状态，避让该账户；后台取得新鲜结束读数后结算。
6. 仅旧周到期且官方给出显著向后的新周时间时开启新周期。五小时额度重置或 OAuth 续期不恢复本周份额。

**误差边界：** 他人在采样窗口同时使用，会使本地估算偏高、提前停用。官方统计更新延迟、舍入精度及窗口外迟到的消耗也可能导致漏计；2 秒等待不能证明全部消耗已入账。所以“保守估算”不是数学上的确定上界，也不能保证实际独立消耗绝不超过 10%。插件仅从安装后开始记录，不能追溯此前本地使用量。

## 已实现的功能

- 复用 CPA 已有 Claude OAuth 凭证，规范化 email 的相同凭证共用账本。
- 后台查询官方周使用率、重置时间和五小时状态。
- 中文后台、管理密钥鉴权、改名、暂停、概览导出。
- 百分比账本、请求前后采样、自动切换、周重置恢复；可另选严格模式。
- 保留旧金额账本，不将历史金额转换成官方百分比。
- 配置合并安装器、配置备份、真实宿主兼容测试。

## 已验证的宿主

| 环境 | 范围 |
| --- | --- |
| VibeProxy **1.8.358**，内置 CPA **8.0.56** | Apple Silicon 本机实际宿主测试 |
| CLIProxyAPI **8.1.7** | Apple Silicon；SDK 固定使用此版本 |
| Linux | 支持 amd64 / arm64 构建；CI 在 amd64 测试两个官方宿主 |
| 暂不支持 | Intel macOS、Windows、CPA Home、多实例共享账本 |

8.0.56 不支持 `TerminateScope=credential`，调度后的复查失败会拒绝当前请求，下次请求重新调度。8.1.7 支持在同一请求尝试下一凭证。两个版本均保留拒绝保护；兼容宿主并不代表已经解决官方额度归因。

插件 ID 为 `claude-weekly-share`，动态库不能改名为 `CPS.dylib`。旧 Codex Profile Switcher 已从当前文件树移除，Git 历史保留。

## 构建

需要 Go 1.26.10 或更新版本、C 编译器和 make；开发检查另需 Node.js，原生测试需 Python 3。macOS 使用 Xcode Command Line Tools 的 clang。

```bash
git clone https://github.com/ZijiYu/CPS.git
cd CPS
make test check build
```

产物为 macOS 的 `dist/claude-weekly-share.dylib` 或 Linux 的 `.so`，以及安装器 `dist/cps-install`。

## 安装到 VibeProxy

```bash
./dist/cps-install --dry-run
./dist/cps-install --enable
```

安装器会：

1. 将动态库放入 `~/.cli-proxy-api/plugins/darwin/arm64/`。
2. 合并持久化的 `~/.cli-proxy-api/config.yaml`，保留已有管理密钥及其他插件设置。
3. 在 `~/.cli-proxy-api/cps-backups/<时间>/` 备份原配置及原插件；配置备份权限为 0600。
4. 使用 `metering_mode: official_percentage_delta`。`--enable` 启用估算限额；不加该参数时首次安装保持停用，已有启用状态保留。

安装器不修改 VibeProxy 应用包、OAuth 文件或自动生成的 `merged-config.yaml`，也不自行退出应用。VibeProxy 可自动重载持久化覆盖；如未加载，退出并重新打开。

已有自定义 `plugins.dir` 时，安装器拒绝覆盖，请手动安装到原目录。确保输入动态库与当前系统和架构一致。

启用前应接受上述估算误差。可以先在临时实例用 `./dist/cps-install --config /path/to/test/config.yaml --enable` 验证页面与请求链路。若主动选择严格模式，因缺少精确归因数据，当前所有 Claude 请求都会被拒绝。

## 手动安装 / 独立 CPA

停止对应服务，复制当前平台动态库，例如 macOS：

```bash
mkdir -p "$HOME/.cli-proxy-api/plugins/darwin/arm64"
install -m 755 dist/claude-weekly-share.dylib \
  "$HOME/.cli-proxy-api/plugins/darwin/arm64/claude-weekly-share.dylib"
```

Linux 使用 `plugins/linux/amd64/` 或 `plugins/linux/arm64/` 及 `.so`。把 [示例配置](configs/example.yaml) 合并进持久化配置，替换真实绝对路径。独立 CPA 的安装器可指定 `--config /path/to/config.yaml`。

宿主需启用 Management API，沿用现有 CPAMC 管理密钥。旧字段为 `remote-management.secret-key`，v8 为 `management.secret-key`，避免维护冲突字段。

## 管理页面

启用插件的测试实例可在 CPAMC →「Claude 周份额」打开，或访问：

```text
http://localhost:8318/v0/resource/plugins/claude-weekly-share/index.html
```

独立 CPA 常用端口为 8317，以实际配置为准。0.1.2 移除了插件独立的管理密钥输入框，自动复用同源 VibeProxy／CPAMC 已保存的登录会话；刷新插件页面也会自动连接。

首次使用请在原控制台登录并勾选「记住密码」，然后从菜单打开本插件。未登录、会话失效或未保存登录时，本页只提供返回原控制台的入口，不要求在插件重复输入密钥。控制台退出登录后，插件会清空页面中的账户数据并断开。

会话绑定浏览器和网站地址：`localhost:8318` 与 `127.0.0.1:8318` 属于不同来源。VibeProxy 的 Open Dashboard 默认使用 `localhost`，建议始终从该控制台菜单进入。跨来源部署目前没有认证桥接，需在插件所在来源的控制台完成登录。

插件仅只读复用 CPAMC 当前 v2 会话，不另存密钥，不把密钥放入 URL、静态页面或导出数据；后台 Management API 仍由宿主验证管理密钥。已停用或被 CPAMC 淘汰的旧版登录记录不会被恢复。

页面将以下信息分开：

- 本地采样增量估算，例如 **3.2% / 10%**；严格模式显示「无法归因」，不是伪造的 0%。
- 整个席位官方周剩余：由官方使用率计算，与本地份额独立。
- 官方周重置时间、轮询状态、错误与操作记录。

官方模式的账户设置只修改名称、暂停状态与本账户周上限，拒绝 `weekly_capacity_usd`。改名、重新登录、页面刷新不产生新额度。

## 配置参考

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `metering_mode` | `official_percentage_delta` | 默认增量估算；`official_weekly_share` 为严格拒绝模式 |
| `settle_delay` | `2s` | 请求结束后等待再读官方用量，范围 0 至 30 秒；不能保证读数完全更新 |
| `data_dir` | `plugins/data/claude-weekly-share` | 建议使用绝对路径；运行时不可更改 |
| `settle_timeout` | `10s` | 采样延迟之后再等官方读数的上限，范围 0 至 5 分钟；等不到就按该请求的 Token 暂估，下次读数时校正 |
| `poll_interval` | `5m` | 官方额度轮询，范围 1 分钟至 1 小时 |
| `quota_min_interval` | `1m` | 每账户在此间隔内最多查询 2 次（一个请求窗口的前后各一次），范围 10 秒至轮询间隔；查询失败按此间隔倍增退避，上限为轮询间隔，并遵循 `Retry-After` |
| `max_quota_age` | `15m` | 额度读数有效期，不小于轮询间隔 |
| `fallback_headroom_percent` | `10` | 查询暂时失败时，仅当有效期内的上一次读数在周额度和五小时额度上都至少剩这么多个百分点，才沿用它继续路由 |

`priority: 100` 是宿主插件顺序，不是份额比例。停用、卸载插件或绕过插件的调用不受其保护。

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

商店索引为 `https://raw.githubusercontent.com/ZijiYu/CPS/main/registry.json`；只有发布附带平台 ZIP 与 `checksums.txt` 的 Release 后，商店安装才可用。

更多：[管理 API](docs/API.md) · [架构](docs/ARCHITECTURE.md) · [官方额度限制](docs/CLAUDE-QUOTA.md)。MIT，见 [LICENSE](LICENSE) 和 [NOTICE](NOTICE)。
