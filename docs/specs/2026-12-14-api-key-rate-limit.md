# API Key 调用限流

- 状态：implemented
- 日期：2026-12-14
- 关联：待办 #36（API Key 限流）

## 目标

给租户 API Key 增加可选的每分钟与每日调用上限，控制集成方对平台的请求量，
避免单个密钥把工作区的模型、检索与写入能力打满。不改变现有密钥行为：默认
`0` 表示不限制。

## 语义

- 字段：`rate_limit_per_minute`、`daily_quota`，均为非负整数，`0` = 不限。
- 每分钟上限：滑动 60 秒窗口。
- 每日上限：滚动 24 小时窗口（不是自然日），避免零点瞬间重置；前端文案按
  「每 24 小时」表述。
- 超限响应：HTTP 429，`Retry-After`（每分钟超限 60 秒、每日超限 3600 秒），
  响应体 `{"error": "..."}` 与现有网关一致。
- 平台级 API Key 不受密钥级限额影响（由运维控制台管理）。
- 轮换密钥（rotate）沿用原密钥的全部配置，包括两项限额；旧密钥吊销与新密钥创建在
  同一数据库事务内完成。轮换产生新的 `KeyID`，该 key 的分钟/滚动 24 小时计数随之
  从零开始（配额不是按租户共享）。

## 实现

- 存储：`tenant_api_keys` 新增两列；迁移 `versioned/000148`、`sqlite/000063`，
  均带 `DEFAULT 0`，旧密钥行为不变。
- 鉴权上下文：`middleware.Auth` 构造 `TenantAPIKeyScope` 时带上两项限额。
- 执行点：`middleware.NewAPIKeyRateLimiters` 在 `NewRouter` 创建一次，同一实例的
  middleware 挂在 `/api/v1` 组（`APIKeyRouteAuthorizer` 之后）和 `/files` 文件代理
  （`AllowFileServeAPIKey` 之后），因此无权限路由不会消耗额度，且两处共享同一份
  分钟/日额度（含无 Redis 时的进程内兜底计数）；JWT 请求直接放行。
- 限流器复用 `internal/ratelimit`（Redis 滑动窗口 + 进程内兜底），Redis 不可用时
  退化为单实例内存计数。两项预算先检查（`WouldAllow`，不记账）再扣额，因此被日配额
  拒绝的请求不消耗分钟槽，反之亦然。并发争抢最后一个槽时残余只落在分钟槽（扣额顺序
  分钟在前、日配额在后）：被分钟限额拒掉的并发请求不会吃掉 24 小时才恢复的日配额，
  最坏只损失一个 60 秒内恢复的分钟槽。共享限流器不自建清理 goroutine：本地兜底条目
  由请求路径最多每分钟清理一次；Redis 连接/超时报错后打开 5 秒短熔断（调用方自己取消的
  请求不算），避免同一请求的 peek 与扣额各付一次重试预算，也避免客户端断连被用来关闭
  共享计数。
- Redis 键前缀包含 `WEKNORA_REDIS_NAMESPACE`（设置时追加为
  `apikey:ratelimit:min:<ns>:<keyId>` / `apikey:quota:day:<ns>:<keyId>`），多个部署
  共用同一 Redis 时不会因数字 key ID 相同而互相占用额度。
- 管理接口：创建/更新接受两项限额（负值或超过上限（每分钟 10000、每 24 小时 100000）拒绝，400）；列表/详情返回。

## 边界

- 覆盖 `/api/v1` 组与 `/files` 文件代理；`/embed`、`/r/` 等路由走各自的限流/鉴权，不在此限额内。
- 每日窗口为滚动 24 小时，和报表里的「自然日」口径不同。
- 限流键按密钥 ID，前缀带部署命名空间。

## 测试

- `internal/middleware`：无 scope/无限额放行；每分钟与每日超限返回 429 与
  `Retry-After`；不同密钥额度互不影响；日配额拒绝不消耗分钟槽、分钟拒绝不消耗日配额
  （本地与 Redis 各一条顺序用例）；200 并发下只有 1 个请求获得分钟槽时，日配额只被
  扣 1 次（Redis ZCARD 与本地两条路径各一条并发用例）。
- `internal/ratelimit`：取消的调用方不触发熔断；熔断窗口内不发 Redis 命令，到期后
  恢复探测并重新记账。
- `internal/router`：`/files` 第二次请求返回 429 且带 `Retry-After`（`router_files_test.go`）。
- `internal/handler`：限额取值边界校验。
- `internal/application/service`：创建、更新、轮换携带限额。
- `internal/database`：SQLite 迁移到 63 并具备新列。
