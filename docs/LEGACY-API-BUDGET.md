# 已弃用：API 等价金额预算

本页保留早期版本的技术说明，不能满足按 Claude Team 官方周额度累计 10% 的需求。只有显式配置 `metering_mode: calibrated_api_equivalent_estimate` 才使用此旧计量逻辑。当前默认模式不使用这里的金额或模型费率。

# CPS — Claude Personal Share

**为通过 CLIProxyAPI / VibeProxy 使用的 Claude OAuth 账户，维护独立的个人周用量账本。**

每个账户设定一个个人周预算；本地用完后自动选下一个账户，直到确认该账户的上游周额度已经重置，才开启新的本地周预算。自带中文管理界面，可从 CPAMC 的「Claude 周份额」菜单进入。

插件 ID：`claude-weekly-share`。仓库 CPS 现用于本插件；旧 Codex Profile Switcher 文件已被替换，历史提交仍保留。

> **先理解计量边界。** Claude OAuth 可以查询整个账户的周使用率与重置时间，但没有提供“这台代理单独用了官方周额度的多少百分比”。多人同时使用时，不能把账户整体百分比的变化算给你。本插件只累计本 CPA 实例实际请求的 Token，以你配置的模型价格折算成 **API 等价成本**。个人上限固定为手动校准周容量的 **10%**。这不是 Anthropic 官方周总容量，也不保证恰好消耗真实订阅周额度的 10%。如果你与共享方要求不可超过真实 10%，应先约定可计量的个人预算；缺少这一依据时，请保留未配置状态。

## 功能

- **独立本地账本**：输入、输出、缓存读取、缓存写入分开记录，其他地方的账户消耗不计入本地账目。
- **每账户每周期一次预算**：用完后等待周重置，不会绕一圈再给同一个账户另一份 10%。
- **自动切换**：优先级相同的账户按稳定 ID 顺序使用，预算、预占或可用性不满足时选择其他账户。
- **重置确认**：后台读取 Claude 周周期；仅时间到了、OAuth Token 刷新或页面刷新，都不会清零个人账本。
- **请求预占**：发往上游前持久化预占金额，默认每账户最多一个在途请求，减少并发超支。
- **保守处理缺失数据**：预算未配置、额度查询失败或过期、归属不明、用量未确认时暂停使用该账户。
- **持久化**：使用 bbolt 事务数据库，重启不清空账目；未结算的在途请求会保留预占并暂停该账户。
- **中文管理页**：设置每账户校准容量、改名、暂停、查看本周账目、额度证据、重置时间和操作记录；可导出概览 JSON。
- **凭证复用**：通过 CPA 宿主读取已有 Claude OAuth 凭证，不要求再次输入 Claude 密码，不写回或刷新凭证。
- **重复凭证合并**：相同规范化 email 的 Claude 凭证共用一个个人账本，避免复制凭证文件得到额外预算。

## 当前支持范围

| 项目 | 范围 |
| --- | --- |
| 宿主 | **CLIProxyAPI v8.0.56、v8.1.7**，native C ABI 1；SDK 固定使用 v8.1.7 |
| 客户端外壳 | **VibeProxy 1.8.358（内置 CPA 8.0.56）** 已通过本机真实宿主测试；管理页由 CPAMC 加载 |
| 上游账户 | 已在 CPA 中登录的 Claude OAuth 账户，需要宿主提供稳定的 email |
| 计量范围 | **本 CPA 实例的全部 Claude 请求**，不按客户端 API Key 再分用户 |
| macOS | Apple Silicon / `darwin_arm64` |
| Linux | `linux_amd64`、`linux_arm64`，提供 CI 构建；本地验证环境为 macOS ARM64 |
| 暂不提供 | Intel macOS、Windows、CPA Home 远端调度、多实例共享同一账本 |

Intel macOS 的 Go 宿主与 Go 动态库存在运行时 TLS 槽冲突，因此本版本不发布未经验证的 Intel 构建。不要把其他平台的动态库改扩展名后安装。

已验证的宿主版本为 8.0.56 和 8.1.7，其他版本不能仅凭版本号更大就认定兼容。8.0.56 尚不支持 `TerminateScope=credential`：调度后再次检查预算失败时，会拒绝当前请求；后续请求会重新选择可用账户。8.1.7 支持在同一请求内尝试下一凭证。两个版本均保留持久化预占和预算不足时的拒绝，不会回退绕过预算。

插件开关关闭、插件卸载、另一个调度插件覆盖本插件或其他绕过插件链路的请求，都不受本插件保护。

## 先确定你的预算

举例：你与共享方约定，某账户每周给你的个人额度按本地 API 等价成本计为 **$10**。

在管理界面把这个账户的「校准周总容量」填为 **100**，个人上限就为 `100 × 10% = $10`。这个 100 是你们约定的校准参考值，**不是订阅费，也不是插件从 Claude 查询出的官方容量**。

假设本地账本已用 $10，而别人使用后全账户还剩 60%，本插件仍然停止使用这个账户。其他账户依次同样处理。只有该账户真正进入新的上游周周期后，个人预算才恢复。

不要用「订阅价格 × 10%」推导调用预算，也不要用「全账户从 40% 涨到 50%」推导你个人用了 10%。本插件不做这种换算。

## 从源码安装（当前可用）

### 1. 准备构建工具

- Go **1.26.10 或更新版本**。
- C 编译器：Apple Silicon macOS 使用 Xcode Command Line Tools 的 clang；Linux 使用 gcc 或 clang。
- `make`；打包或运行原生加载测试时需要 Python 3。
- Node.js 仅用于 `make check` 的前端语法检查，不是插件运行依赖。

```bash
git clone https://github.com/ZijiYu/CPS.git
cd CPS
make test
make check
make build
```

macOS 产物：`dist/claude-weekly-share.dylib`；Linux 产物：`dist/claude-weekly-share.so`。同时生成配置合并工具 `dist/cps-install`。

### 可选：自动安装并合并配置

```bash
./dist/cps-install --dry-run
./dist/cps-install
```

安装器保留已有管理密钥、其他插件、模型价格和账本目录，写入前备份配置。它只写持久化的 `config.yaml`，不会修改应用包、OAuth 文件或 `merged-config.yaml`。首次安装保持插件停用，防止零预算直接阻断现有请求；已有插件的启用状态会保留。插件的 API 等价预算不能满足“精确占官方套餐周额度 10%”的要求，详见 [官方额度的计量限制](docs/CLAUDE-QUOTA.md)。

独立 CPA 可以指定持久化配置路径，例如 `./dist/cps-install --config /path/to/config.yaml`。如果已有自定义 `plugins.dir`，安装器会拒绝覆盖，按下文手动安装到原目录即可。确认已配置可接受的预算口径后，`--enable` 可以启用；新账户预算为零时仍会拒绝。

### 2. 安装动态库

停止 VibeProxy / CPA 服务后，在 Apple Silicon macOS 上执行：

```bash
mkdir -p "$HOME/.cli-proxy-api/plugins/darwin/arm64"
install -m 755 dist/claude-weekly-share.dylib \
  "$HOME/.cli-proxy-api/plugins/darwin/arm64/claude-weekly-share.dylib"
```

Linux 则把 `.so` 放到宿主实际使用的 `plugins/linux/amd64/` 或 `plugins/linux/arm64/`。插件 ID 来自动态库文件名，必须保留 `claude-weekly-share`，不能改成 `CPS.dylib`。

### 3. 配置 VibeProxy / CPA

VibeProxy 的持久化覆盖文件是 `~/.cli-proxy-api/config.yaml`。把 [configs/example.yaml](configs/example.yaml) 中的 `plugins` 配置**合并**进去，保留已有的其他插件和设置。不要直接改会被重新生成的 `merged-config.yaml`。

示例中的 `/ABSOLUTE/PATH/...` 必须替换为你机器上的真实绝对路径。例：

```yaml
plugins:
  enabled: true
  dir: "/Users/YOUR_NAME/.cli-proxy-api/plugins"
  configs:
    claude-weekly-share:
      enabled: true
      priority: 100
      data_dir: "/Users/YOUR_NAME/.cli-proxy-api/cps-data"
      poll_interval: "5m"
      max_quota_age: "15m"
      request_reserve_usd: 0.50
      max_inflight_per_account: 1
      prices:
        "claude-sonnet-4-6*":
          input: 3.00
          output: 15.00
          cache_read: 0.30
          cache_write: 6.00
```

以上价格只演示配置格式和你可以采用的记账口径，不声明当前官方价格。按你实际选择的**上游模型 ID**和与共享方约定的费率修改。未配置价格的模型会被阻止，没有全模型免费兜底。

宿主还需要已启用 Management API，并设置管理密钥。沿用现有 CPAMC 密钥即可；旧配置使用 `remote-management.secret-key`，v8 配置使用 `management.secret-key`，避免同时维护冲突字段。

停用其他接管 Claude 的 scheduler 插件，并确认本插件具有最高调度优先级。`priority: 100` 是插件执行顺序，不是个人份额，也不会改变账户自身优先级。

### 4. 启动并设置每账户预算

1. 启动 VibeProxy / CPA。
2. 进入 CPAMC → **Claude 周份额**。也可以访问：
   - VibeProxy 常见后端地址：`http://127.0.0.1:8318/v0/resource/plugins/claude-weekly-share/index.html`。
   - 独立 CPA 常见地址：`http://127.0.0.1:8317/v0/resource/plugins/claude-weekly-share/index.html`。
   - 端口以你的实际 CPA 后端为准。
3. 输入与 CPAMC 相同的**管理密钥**。它只留在当前页面内存，不保存到浏览器存储。
4. 等待后台发现已有的 Claude OAuth 账户。没有 email 的凭证不会建立可用账本。
5. 每个新账户的校准容量默认是 **0**，会显示「待设置预算」并停止调度。
6. 为每个账户设置已约定的校准容量。个人上限自动取 10%，不能在界面中改成无限制。
7. 确认模型价格已配置、额度证据新鲜，账户显示「预算可用」后再调用代理。

不要在测试前批量填写猜测的容量。后台界面中的「全账户周剩余」与「本地已用 / 个人预算」是两组独立数据。

### 5. 验证保护已启用

通过宿主已认证的 `GET /v0/management/plugins`，确认本插件是 `registered: true` 且 `effective_enabled: true`。`GET /v0/management/plugins/claude-weekly-share/status` 应返回 `share_percent: 10` 和 `metering: calibrated_api_equivalent_estimate`。

首次部署建议先用未配置预算的账户确认请求被拒绝，再给一个账户设置小的**已约定**预算进行试用。不要依靠界面页面是否能打开来判断保护是否在运行。

## 通过插件商店安装

本仓库提供自定义商店索引：

```text
https://raw.githubusercontent.com/ZijiYu/CPS/main/registry.json
```

**索引不是二进制。只有仓库发布了带平台 ZIP 和 `checksums.txt` 的 Release 后，商店安装才可用。** 没有 Release 时请使用上面的源码安装方式。

可以在 CPA 的插件商店来源中添加该地址，或在现有配置的 `plugins.store-sources` 列表追加此 URL。随后在商店搜索 `claude-weekly-share`。

发布包格式：`claude-weekly-share_<版本>_<系统>_<架构>.zip`。ZIP 根目录包含对应动态库。发布者推送 `v0.1.0` 等数字版本标签后，仓库 Release workflow 会进行构建、测试、打包和校验。

## 计量与预占规则

输入与缓存计数沿用固定宿主 CPA v8.1.7 的 Claude Messages 用量语义：普通输入、缓存读取、缓存创建彼此独立；输出已经包含 thinking，不重复累加 reasoning。

```text
API 等价成本 = 普通输入 × input 费率
            + 输出 × output 费率
            + 缓存读取 × cache_read 费率
            + 缓存创建 × cache_write 费率
```

费率单位为 USD / 百万 Token。内部按整数 micro-USD 计量并向上取整，避免浮点累计误差。长 TTL 缓存创建目前统一按 `cache_write` 计价；如需保守记账，请采用你支持的 TTL 中较高费率。

发往上游前，会先检查：`已用 + 在途预占 + 本次预占 ≤ 个人周预算`，然后把预占写入数据库，再放行请求。收到用量回调后用实际 Token 对预占结算；同一回调不会重复计费。正常回调有短暂排队时，账户可能短暂显示「用量待确认」，结算到达后自动解除。

**单次预占是配置值，不是经过证明的最大请求成本。** 如果一次实际请求的 API 等价成本超过了预占，本次仍可能使本地预算超出；插件会标记「单次预占不足」并暂停这个账户直到新周。请按最大请求规模设置足够的预占。剩余预算小于一次预占时会提前停止，保留未使用部分。此机制不能保证严格的 Token/金额硬上限，更不能保证真实订阅额度 10% 的硬上限。

Fast、Priority 等非标准计量档位当前不支持：在可见请求字段中发现会拒绝；用量回调中发现会保留预占并暂停本周期。其他插件或宿主在检查之后改写价格相关字段、上游额外工具费、不同上下文档位价格都可能影响等价估算，请限制为已约定的模型和标准模式。

## 周重置的具体行为

- 以每个账户 `seven_day.resets_at` 为依据，**不是本地周一零点**。
- 周到期之后继续等待新鲜额度证据，不能只凭电脑时间清零。
- 旧周重置时间已过，且新读数给出显著向后的周周期时，才创建新账本；分钟级时间抖动不创建新预算。
- 其他人新周先用掉了一部分额度，不妨碍确认新周期；不要求全账户必须正好显示 100% 剩余。
- 五小时额度恢复不会清零个人**周**账本；五小时耗尽仍会临时避让。
- OAuth 续期、重新登录、重启 CPA、刷新页面、修改账户名称都不会清零本周已用。
- 跨周结束的旧请求回调结算到旧周，不会扣到新周。
- 默认每 5 分钟检查一次。网络失败、401/403、查询接口限流或证据过期时暂停，恢复新鲜证据后自动重新判断。

## 配置参考

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `data_dir` | `plugins/data/claude-weekly-share` | 账本目录。VibeProxy 建议明确填写绝对路径；运行期间不可热切换目录 |
| `poll_interval` | `5m` | 后台额度查询间隔，范围 1 分钟至 1 小时 |
| `max_quota_age` | `15m` | 额度证据最大有效时长，不小于查询间隔 |
| `request_reserve_usd` | `0.50` | 每次上游尝试的 API 等价预占；必须大于 0 |
| `max_inflight_per_account` | `1` | 同账户最大在途数，范围 1 至 32 |
| `prices` | 空 | 上游模型 ID → 四类 Token 费率；支持 glob，精确匹配优先，其次较长规则优先 |

账户名称、校准容量和本地暂停设置保存于数据库，通过插件管理页修改。修改容量会重新计算当周预算，但保留已经消耗的金额和在途预占；不会给账户重新发一份完整预算。不存在一键清空本周账本的管理接口。

## 后台与数据保存

后台逻辑运行在 CPA 进程内，关闭页面不会停止记账。整个 CPA 服务停止时无法继续轮询，重新启动后会读取原账本并等待新鲜额度证据。

数据存储为 `data_dir/ledger.db`，包含账户身份摘要、校准设置、每周期汇总、预占、回调去重记录和最近 500 条操作事件。不保存 OAuth Token、客户端 API Key、提示词、回答正文或原始凭证 JSON。目录以 0700、数据库以 0600 创建。

备份前停止 CPA，再复制整个 `data_dir`；恢复到原路径后启动服务。不要把同一账本同时挂载给两个 CPA 实例，也不要复制成两套同时运行，否则两套账本无法共同约束份额。数据库文件锁会拒绝同一路径上的第二个进程。不同机器或不同数据目录仍然是独立预算，需要部署层面保证单一记账入口。

JSON 导出只是概览，**不是数据库备份**。回调去重记录和历史周期暂不自动清理；长期使用需留意数据库大小。不要在运行期间手动删除数据库来“修复”，这会丢失个人本周已用记录。

## 网络与登录

插件使用已有 OAuth `access_token` 读取固定 HTTPS 端点 `https://api.anthropic.com/api/oauth/usage`，不发送模型探测请求，也不兑换重置券。请求拒绝 HTTP 重定向。

额度查询读取凭证 JSON 中的 `proxy_url`，其次沿用进程的代理环境变量；`direct` / `none` 显式直连。CPA 的全局 `proxy-url` 不会自动传入本插件的 HTTP 客户端，必要时使用凭证代理或给宿主进程设置代理环境变量。自定义 `base_url` 凭证不进行此 OAuth 查询。凭证刷新仍由 VibeProxy / CPA 负责；插件不会自行续期或写回凭证。

## 常见问题

**账户整体还剩额度，为什么我被停用了？** 个人本地预算与整个共享账户的剩余额度独立。你自己的预算用完后，应等待周重置。

**为什么刚安装不能调用？** 默认所有账户校准容量为 0，价格表也为空。必须先配置可计量预算、模型费率，并取得新鲜额度证据。

**「剩余不足预占」但账面还剩钱？** 剩余预算不足以承担配置的一次预占。插件会提前停止。可在明确最大请求规模的前提下调整预占，不要通过反复清空数据绕过预算。

**「用量待确认」如何恢复？** 迟到的有效用量回调会自动结算并解除；重启前遗留或最终缺失用量的预占会一直保留到新周。界面没有忽略未知消耗后继续用的按钮。

**发现 OAuth 401/403？** 回到 VibeProxy / CPA 重新登录。账本身份根据 email 摘要识别，同一 email 的重新登录保留原预算。

**额度时间到了没有立即恢复？** 插件等待下一次成功查询确认新周。后台默认 5 分钟一次；「刷新额度证据」仅排队查询，最多每分钟一次，不会强制清零账目。

**能不能精确确保只用官方周额度 10%？** 不能。这个限制来自共享账户的计量数据与订阅容量不透明，写插件不会凭空增加上游数据。当前功能是你与共享方共同认可的本地预算管理。

**其他人也通过这台 CPA 调用，会不会算到我？** 会。本版本的“本地”范围是整个 CPA 实例的 Claude 请求。应让自己的调用使用独立 CPA 实例，其他人从其各自入口使用；不是让同一实例不同 API Key 自动各分 10%。

## 开发与测试

```bash
make test                         # Go race detector + 预算/并发/重置/计量测试
make check                        # go vet + JS 语法
make build
python3 scripts/abi_smoke.py dist/claude-weekly-share.dylib
python3 scripts/host_smoke.py /path/to/cli-proxy-api dist/claude-weekly-share.dylib
make package VERSION=0.1.0        # 当前平台 ZIP 与 SHA-256
```

界面浏览器测试使用合成账户，不连接真实 OAuth：

```bash
npm ci
npx playwright install chromium
npm run test:ui
```

已有 Chrome 时可设置 `CPS_CHROME` 为其可执行文件路径，跳过 Playwright 浏览器下载。测试覆盖登录失败、预算表单、保存后账目保留、安全文本渲染、手机布局与退出；截图写入忽略提交的 `dist/ui/`。

Linux 的原生测试改用 `.so`。测试使用临时数据库、空凭证列表或合成身份，不读取本机真实 OAuth，不消耗真实模型额度。`host_smoke.py` 使用你显式指定的官方宿主二进制，在临时 loopback 端口检查加载、鉴权和页面资源，结束后停止服务。

另外可以运行真实宿主下的双账户路由与结算测试：

```bash
CPS_TEST_HOST=/path/to/cli-proxy-api \
CPS_TEST_LIBRARY="$PWD/dist/claude-weekly-share.dylib" \
go test -v ./internal/plugin -run TestOfficialHostAccountSwitchAndMetering -count=1
```

该测试创建两个合成凭证、预置的本地额度证据和 loopback 模拟上游，验证 A → B 切换、真实宿主 usage 回调结算及两者都不足预算时拒绝继续访问上游。测试代理拒绝外部 CONNECT，不会把合成凭证发往 Claude。

更多说明：[架构与状态机](docs/ARCHITECTURE.md) · [管理 API](docs/API.md)。

## 参考与许可

- [CLIProxyAPI 插件开发文档](https://help.router-for.me/cn/plugin/development)
- [固定宿主 SDK v8.1.7](https://github.com/router-for-me/CLIProxyAPI/tree/v8.1.7/sdk/pluginapi)
- [Claude 官方用量限制说明](https://support.claude.com/en/articles/11647753-how-do-usage-and-length-limits-work)
- [Claude Code 本地成本与用量说明](https://code.claude.com/docs/en/costs)

MIT，详见 [LICENSE](LICENSE) 和 [NOTICE](NOTICE)。
