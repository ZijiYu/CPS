# 管理 API

所有动态接口位于 `/v0/management/plugins/claude-weekly-share/`，由 CPA 宿主强制验证管理密钥：

```http
Authorization: Bearer <CPA_MANAGEMENT_KEY>
```

0.1.2 的网页自动从同源 CPAMC 当前 v2 已保存登录中取得管理密钥，不再提供独立输入框。它不会取消上述服务端鉴权，也不会另外保存管理密钥。缺少会话或收到 401/403 时，返回原控制台登录；控制台退出后清空插件视图。

资源页 `/v0/resource/plugins/claude-weekly-share/index.html`、`app.js`、`style.css` 仅包含静态文件，不包含账户数据。资源路径不能执行设置或刷新操作。

## GET status

默认 `metering: official_percentage_delta`。每个账户的 `local_used_percent` 是采样窗口增量累计估算，`local_limit_percent` 是该账户当前生效的周上限，`share_percent` 是该账户单独设置的上限（跟随默认值时为 null），`reason` 表示可用、待结算或达到上限。顶层 `share_percent` 是默认上限，初始为 10。

账户按使用顺位排列：`order` 是顺位（最近一次选号时的主机优先级与凭证 ID 顺序；尚未选号时按凭证 ID），`active` 标出当前使用的账户（手动固定且可用的账户优先，其次是最近一次选中且仍可用或正在处理请求的账户，否则为下一个请求会选中的账户），`in_flight` 表示该账户正有请求在处理，`pinned` 表示该账户被手动固定，`last_used_at` 是本进程最近一次选中它的时间。顶层 `pinned_id` 是手动固定的账户，自动顺序时为空字符串。`official_share_supported: false` 表示缺少精确独立官方归因，不代表估算功能停用。顶部 `local_share_used_percent` 不汇总多个账户，保持 null。

可选严格模式 `metering: official_weekly_share` 时，账户原因是 `official_share_attribution_unavailable`，本地使用比例为 null。两种非金额模式的 `budget_microusd: 0` 均不能被当成官方容量。旧金额字段只用于历史兼容。

显式旧模式返回 `metering: calibrated_api_equivalent_estimate`；其他公共字段包括 `version`、`share_percent`、运行配置、账户列表、事件与生成时间。

账户字段中，`provider_used_percent` 是**整个账户**的官方周使用率；`usage.spent_microusd` 是本代理的 API 等价已用；`budget_microusd` 是该账户校准容量乘以其生效份额（默认 10%）。它们没有相同的测量含义。

`usage.reserved_microusd` 为尚未结算的预占。`reason` 是当前预算可用性原因，例如 `ready`、`local_budget_exhausted`、`usage_unconfirmed`、`quota_stale`。

## POST account

官方模式只接受 `id`、`label`、`paused`、`share_percent`；出现 `weekly_capacity_usd` 将返回 400。下面的容量参数仅适用于显式旧模式：

```json
{
  "id": "从 status.accounts[].id 取得的稳定账户摘要",
  "label": "账户 A",
  "weekly_capacity_usd": 100,
  "paused": false,
  "share_percent": 12.5
}
```

`share_percent` 是该账户自己的周上限，单位为百分点，范围 0.1 至 100。省略该字段保持原值，传 0 表示改回跟随默认上限。

容量必须为 0 至 1,000,000；0 表示未配置可用预算。名称最多 80 字符。此操作保留当周已用和预占，写入一条审计事件。容量与暂停值为完整替换，调用方应发送当前所需的全部字段。

没有清空当周计数或提前恢复已用份额的接口。

## POST pin

手动指定新请求使用的账户：

```json
{ "id": "从 status.accounts[].id 取得的稳定账户摘要" }
```

传空字符串恢复自动顺序。未知账户返回 404，缺少 `id` 返回 400。固定的账户不可用（暂停、用尽、证据过期等）时，选号回落到自动顺序，固定设置保留，账户恢复可用后重新优先使用它。正在处理的请求不受影响，切换从下一个请求起生效；不同账户之间不共享提示缓存，切换后的第一个请求会重新建立缓存。

## POST share

设置默认周上限，作用于所有没有单独设置上限的账户：

```json
{ "share_percent": 20 }
```

范围 0.1 至 100，超出返回 400。此操作保留当周已用，写入一条审计事件；已用量达到新上限的账户会立即停用，调高则重新可用。

## POST refresh

提交 `{}` 排队执行后台查询，返回 HTTP 202。查询受一分钟冷却限制；不会清零账本，不会发送模型探测请求，不会重置 Claude 上游额度。

## GET export

返回与 status 相同结构的 JSON 概览，便于保存到本地。它不是完整数据库备份，也不能用于恢复预占和去重记录。

## 错误

- 401/403：宿主拒绝管理密钥。
- 400：设置参数、容量或账户 ID 无效。
- 405：该动态接口不支持此方法。
- 413：账户设置请求体超过 8 KiB。
- 503：账本暂不可读。

错误不返回 OAuth Token、客户端 API Key 或原始上游认证响应。
