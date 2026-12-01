# 架构与状态机

0.1.1 默认 `official_percentage_delta`。`internal/weekly` 将每个本地请求开始/结束时的官方百分比增量存入独立的 `weekly.db`，按百万分之一百分点记账。上限由 `internal/ledger` 保存：一个默认值（初始 10 个百分点）和可选的每账户值，每次读取与开窗时传入 `internal/weekly`，因此修改立即生效且不改动已记用量。同账户单一采样窗口，结束后默认等待 2 秒。空闲期变化不计入。新周需官方周期证据；重启遗留且未确认结束的请求冻结到新周。

额度查询经过每账户的闸门（`internal/plugin/gate.go`）：`quota_min_interval` 内最多 2 次查询，即一个请求窗口的前后采样；间隔内的其他请求复用上一次读数。查询失败按间隔倍增退避。失败本身不暂停账户：上一次读数仍在 `max_quota_age` 内且两个窗口都留有 `fallback_headroom_percent` 余量时继续路由，否则照旧暂停。

请求结束后在 `settle_timeout` 内等不到官方读数时，按该请求的 Token 权重本地结算并释放账户。换算比例只取自本周期已由官方增量结算的部分，证据不足 20 万输入等价 Token 时暂估为 0。这笔暂估在下一次官方读数到达时被「自该段起点以来的官方增量」整体替换，该段内其他人的消耗会一并计入。

`official_weekly_share` 是可选严格模式，精确归因尚不可用时拒绝。`official_share_supported: false` 表示不支持精确独立归因。以下金额预占状态机仅适用于显式旧模式 `calibrated_api_equivalent_estimate`。数据边界见 [CLAUDE-QUOTA.md](CLAUDE-QUOTA.md)。

## 组成

```mermaid
flowchart LR
  C[客户端] --> H[CPA 宿主]
  H --> S[本地预算调度]
  S --> G[after-auth 事务预占]
  G --> U[Claude 上游]
  U --> R[本地 usage 回调]
  R --> DB[(bbolt 周账本)]
  Q[后台 OAuth 额度查询] --> DB
  DB --> S
  UI[CPAMC 插件页面] --> API[宿主管理密钥保护的 API]
  API --> DB
```

`cmd/cps-plugin` 只负责 C ABI 与 JSON 信封。`internal/plugin` 处理宿主协议、价格、归属和后台查询。`internal/ledger` 拥有持久化状态及预算事务。`internal/web` 内嵌管理页面，不需要单独部署前端。

## 记账单位

账本使用整数 micro-USD 的 API 等价单位。模型价格必须由管理员明确配置。个人上限是校准周容量乘以该账户的份额（默认 10%）。这个百分比以配置的容量为分母，不是对 Anthropic 订阅额度的精确测量。

## 身份与周期

账户键为 `SHA256("claude:" + normalize(email))` 的前 128 bit。不同凭证文件、不同 access token，但相同 email 的账户共用预算。email 缺失时不开放路由。此方案不区分同一 email 的不同组织席位，会保守地共用预算。

上游周 `resets_at` 在首次确认时成为周期 ID。OAuth Token 续期与周期无关。旧 deadline 已过且新鲜查询确认显著更后的 weekly deadline 时开启新账本；旧周期账目与在途预占仍然保存，迟到回调归到旧周期。

## 请求状态

1. Scheduler 只从宿主提供的可选账户中选择，保留宿主账户 priority 顺序，同级按稳定 auth ID 排列。
2. 没有可用的 Claude 账户时返回 `Handled=true, Reject=true`，不委托原生调度绕过预算。
3. after-auth guard 再检查身份、价格、周期、证据有效性、暂停、可用预算和并发。
4. 在一个 bbolt 写事务中检查并写入预占；guard 失败用 `TerminateScope=credential` 要求宿主尝试下一凭证。
5. 预占保存 request ID、selection ID、auth ID、账户、周期和**当时的模型费率**。修改配置不会重算已经发出的请求。
6. usage 根据 selection ID 与 auth ID 精确归属，按独立 Token 计数结算并去重。固定宿主的 usage RequestID 是执行器新建的 UUID，与拦截器的生命周期 RequestID 不同；两者不会被误认为同一 ID。不使用全账户百分比增量。
7. request.complete 先于异步 usage 到达时保留预占并标记待确认；有效回调结算后自动解除。
8. 缺失、无法归属、非标准档位或不可计量 usage 保留预占。重启时所有遗留预占标记不确定。

只有成功到达的本地用量记录参与计账。这个插件不能覆盖宿主未提供记录、宿主内部未暴露的重试和其他绕过插件的访问，因此不声称严格保证真实订阅份额。

## 数据表

| bbolt bucket | 数据 |
| --- | --- |
| accounts | 账户摘要、校准容量、暂停、当前周期、上游证据 |
| periods | 每账户每周期已用、预占、Token 汇总和冻结原因 |
| reservations | 每次已放行上游尝试的持久化预占 |
| receipts | 回调去重与等价成本记录 |
| events | 最近 500 条操作事件 |

数据库锁阻止同一路径的双进程写入。多个不同路径/机器是独立账本，不能共同实现一份预算。历史 periods、receipts 暂无自动清理策略。

## 默认暂停条件

容量 0、上游周期未知、证据过期、查询失败且无可沿用的读数、五小时/周整体额度耗尽、管理员暂停、本地预算用尽、剩余不足预占、归属缺失、未结算请求、预占被实际用量超过。

五小时状态只是可用性条件；不会把个人周用量清零。页面关闭不是插件停用，后台查询仍运行。全局插件开关关闭则不再提供任何保护。

## 验证范围

Go 测试覆盖：外部使用率变化不计入本地账本、并发预占、重复回调、跨周结算、周期确认、重启与迟到回调、预占过冲、缺省拒绝、调度拒绝兜底、缓存/思考计量、重复 OAuth 身份与资源路由边界。

原生 ABI 测试加载真正的共享库。可选官方宿主测试验证插件注册、管理鉴权和静态资源；双账户测试通过合成凭证与 loopback 上游验证账户切换、宿主 usage 结算与预算不足后的拒绝。没有用真实共享账户做端到端额度扣减实验；API 等价预算与官方订阅份额的关系需要独立确认。
