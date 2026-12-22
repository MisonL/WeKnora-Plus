# API Key 额度用量展示

- 状态：implemented
- 日期：2026-12-18
- 关联：fork issue #19（2026-12-17「管理端应该要有额度管理功能」）
- 前置规格：[2026-12-14-api-key-rate-limit.md](2026-12-14-api-key-rate-limit.md)

## 目标

在 API Key 管理界面直接看到「设置的上限」与「窗口内已用」：租户 Owner+ 在空间设置中
查看每个 Key 的用量并可重置；SystemAdmin 在系统管理中跨空间只读查看各空间 Key 的
额度与用量。读取用量不消耗额度，口径与 [前置规格](2026-12-14-api-key-rate-limit.md)
完全一致：`/api/v1` 与 `/files` 中每一次带 Key 且通过网关的请求，在有限额的窗口里计 1 次；
两个限额都为 0 的 Key 不参与计数。

## 设计

- 复用 `middleware.NewAPIKeyRateLimiters` 在 `NewRouter` 中创建的唯一实例：handler 新增
  可选 `APIKeyUsageStore` 依赖，由 router 用 `BindAPIKeyUsage` 注入。不能另建一个
  limiter：无 Redis 时每个实例各有自己的本地计数，另建实例会让界面与限流结果不一致。
- `ratelimit.Limiter` 新增两个方法：
  - `Used`：Redis Lua 仅 `ZREMRANGEBYSCORE` + `ZCARD`（不新增成员、不写键），本地则按
    窗口 cutoff 清点 `timestamps`，同样不记账；与 Allow/WouldAllow 共用同一套 Redis
    熔断/探测语义。
  - `Reset`：删除 Redis 窗口键，同时清理本地 entry；Redis 失败照实返回（否则界面显示
    已清零而共享计数还在），但本地计数无条件清除。本地 entry 的移除用 `CompareAndDelete`
    并只在槽位仍指向该 entry 时生效：并发检查或重置可能已替换出新的 entry，无条件
    `Delete` 会把新 entry 里刚记的命中一起删掉，导致本地计数上限被突破。
- `APIKeyRateLimiters` 对上暴露 `Usage(ctx, keyID) (minuteUsed, dailyUsed int64)` 与
  `Reset(ctx, keyID) error`，窗口键的构造与 Middleware 完全一致（含
  `WEKNORA_REDIS_NAMESPACE`），不再重复拼接前缀。

## 接口

### 租户内（Owner+，JWT）

- `GET /api/v1/tenants/:id/api-keys`：每条 Key 在原有字段上新增可选
  `usage: {minute_used, daily_used}`。未设置某项限额（0）时对应计数显示 0；未注入
  usage store 时整个 `usage` 字段省略。
- `POST /api/v1/tenants/:id/api-keys/:key_id/reset-usage`：清空该 Key 的分钟与
  24 小时计数。先用租户的 Key 列表确认归属，外来 Key 返回 404；成功返回
  `{"success":true}`，限流存储不可用返回 500。只清计数，不改限额配置。

### 系统管理端（SystemAdmin，JWT）

- `GET /api/v1/system/admin/api-key-usage?limit=&after=`：跨空间列表，返回
  `{success, data: [{tenant_id, tenant_name, id, name, rate_limit_per_minute, daily_quota, usage, last_used_at, expires_at, created_at}], has_more, limit, next_cursor}`。
  只读，没有重置端点；平台级 Key 不受密钥级限额约束，不出现在列表中。不返回任何
  Key 明文或掩码值。总览不再先列举全部空间再逐个取完整 Key 列表：service 的
  `ListAPIKeysPage(afterID, limit)` 向 repository 取一页跨空间 Key（SQL 层
  `scope_type='tenant' AND revoked_at IS NULL`，可按 `id < afterID` 续页，按主键
  `id DESC` 从新到旧，多取一行判断 `has_more`）。`limit` 缺省 100、最大 500（非法或
  越界回落到缺省/上限）。翻页用 keyset 游标而不是 OFFSET：`after` 传上一页返回的
  `next_cursor`（本页最后一行的 id），缺省 0 表示从最新一行开始，非法或负数回落 0；
  `next_cursor` 恒为本页最后一行的 id（空页回显请求的 after，不推进会无限翻页）。主键
  键集不随排序值的插入/吊销漂移，翻页期间新增或吊销 Key 不会让已加载行重复或跳过。
  Key 的 id 是有符号 BIGINT 列，因此游标超过该域（如 `after=18446744073709551615`）
  同样按非法处理回落 0：handler 与 repository 都会把它当「从最新一行开始」，避免把
  driver 拒绝绑定的 uint64 递到 SQL 层变成 500。
  空间名只对本页出现的租户去重后调 `GetTenantsByIDs` 查询；只为本页返回的行读取计数
  （每行至多两次窗口读）。

## 前端

- 空间设置 → 发布集成 → API 集成：列表新增「用量」列，显示本分钟与 24 小时的
  `已用/上限（剩 N）`；两个窗口都未设限则显示「未设限额」。提供刷新按钮；编辑抽屉
  显示当前用量，并可确认后重置。编辑/保存/轮换/删除后随列表刷新同步用量。
  列表加载、重置后刷新、重置流程与总览分页由 `apiKeyUsage.ts` 里的状态机函数
  （`runGuardedListLoad` / `runUsageRefresh` / `runUsageReset` / `loadUsageOverviewPage`，
  总览三个按钮再由 `createUsageOverviewController` 组合）承载，抽屉行的同步走
  `syncEditingKeyRow`，组件只注入请求和写状态的回调。任一最新整表响应落地时都按
  **当前编辑中的 Key id** 同步抽屉，因此「重置 A 期间切到 B」也不会让列表与抽屉显示
  同一个 Key 的两套用量。请求带序号护栏（`createRequestSeqGuard`）：
  只有最新一次请求可以写数据、报错或清 loading（旧请求的 finally 不会提前隐藏加载
  态），重置前发出的旧列表响应不会再覆盖重置后的用量。列表加载与抽屉刷新共用同一
  护栏，也共用同一个 loading 回调（`runUsageRefresh` 同样通过 `setLoading` 开局置
  真、仅最新序号在 finally 清假），因此「重置未完成时保存配置」这类先列表后刷新、
  或先刷新后列表的交错都会在最后一条请求落地时结束加载态，不会卡住 spinner。重置
  成功后先刷新再提示：刷新失败提示「已重置但刷新失败，请点击刷新重试」
  （`apiKeyUsageRefreshFailed`），不再无条件报「用量已重置」。
- 系统管理 → 平台 API Key：下方增加「跨空间 API Key 用量总览」只读表格，显示空间名、
  Key 名、用量、最后使用和创建时间。分页按游标加载（每页 200；「加载更多」把当前页
  的 `next_cursor` 作为 `after` 传回服务端，`has_more` 时显示按钮，刷新从 after=0
  重新开始；失败的续页不移动游标）；三个动作由 `createUsageOverviewController` 统一
  持有，表格里两个「重试」入口重放**上一次失败的那个动作**（续页失败就再请求同一游标
  并追加，刷新失败才从头加载），不会把已加载的 400 行缩回首页 200 行；加载/刷新失败时
  显示错误状态和重试按钮，已有数据时在表格上方保留错误条，不再把失败显示成空列表或
  悄悄保留旧数据。
- 六语言文案位于 `datasource.ts`（`integrations.api.apiKeyUsage*`）与 `auth.ts`
  （`platformApiKeys.usage*`），并通过 `localeKeyAudit.test.ts` 的键集合检查。

## 边界与缺省

- 无 Redis（Lite）时使用本实例的进程内计数：请求照常累计并会耗尽额度，重启后清零；计数键尚未产生或本地计数为空：显示 `0 / limit`，不报错。
- 读取用量只清理过期计数，不写入、不新增成员；并发请求下读取结果是快照。
- 限额调低后已用可能高于上限：剩余显示 0，不显示负数。
- Redis 故障期间界面与限流一样使用进程内兜底计数；多副本下两者都只反映本副本的
  本地计数，恢复后回到 Redis 共享计数。
- 重置是运维动作：任何持有该空间 Owner 权限的人都能重置任意本空间 Key 的计数；
  路由与 API Key 网关默认拒绝策略保持一致（新端点不向 API Key 开放）。

## 测试

- `internal/ratelimit`：本地/Redis 的 Used 不记账、Reset 清两个半边、熔断期间只读本地、
  Redis 失败照实返回；过期 entry 的清理只在槽位仍指向旧 entry 时生效（旧任务不得删掉
  新替换的 entry）；故障注入「Used 顺手记账」「Reset 不清本地」「改回无条件 Delete」
  时相关用例变红。
- `internal/middleware`：用量随受限请求变化、两个路由面共享计数、第二实例读到同一份
  Redis 窗口、重置后 429 变 200、命名空间键；故障注入「Reset 漏掉日窗口」时变红。
- `internal/handler`：列表按窗口展示用量、无限额 Key 不读计数、无 store 时省略 usage、
  重置的租户归属校验/非法 ID/存储失败；系统总览游标分页（`limit`/`after`/`has_more`/
  `next_cursor` 串起多页、非法与负数游标回落 0、越界与非法 limit 回落、只为页内行读
  计数），并断言 handler 只向 service 要一页（不再调 `ListAllTenants` 或按租户取完整
  列表）、空间名查询只针对本页租户且去重；`after` 取 `2^63-1` 原样转发、取 `2^63`
  与 `2^64-1` 回落首页；故障注入「跳过归属校验」时变红。
- `internal/application/repository`（SQLite 内存库）：`ListAPIKeysPage` 排除平台 Key 与
  已吊销 Key、按 `id DESC` 排序、`id < after` 与 limit 在数据库生效；游标稳定性用例
  在两页之间插入更新的 Key、吊销上一页的 Key，第二页仍只返回未被取过的旧行（去掉
  `id < ?` 或改回 OFFSET 时用例变红）；另有真实 SQL 绑定边界覆盖 `after=2^63-1` 与
  `after=2^63`（后者按有符号域外回落最新页，不再触发 driver 绑定错误）。
- `internal/application/service`：`ListAPIKeysPage` 多取一行得出 `has_more`、返回本页
  最后一行的 id 作为 next_cursor（空页回显请求游标），非正 limit 不落到无界查询。
- 前端（`node:test`）：`apiKeyUsage.ts` 的状态机用可控 Promise 覆盖过期响应不写数据/
  不报错/不清 loading、刷新 stale/failed/ok、重置失败与刷新失败的不同提示、列表加载
  与抽屉刷新两种交错顺序下的共享 loading 归属、总览按 next_cursor 续页与刷新替换/
  加载更多追加、续页失败不移动游标、控制器 retry 重放失败动作（续页失败重试同页并追加、
  刷新失败重试从头开始、无失败历史时从首页开始）、抽屉行按当前编辑 id 同步（含切到
  其它 Key 后的整表响应、无抽屉、行已从列表消失三种情形）、失败保留已加载行并显示错误、
  重试清错。
- `internal/router`：新重置端点纳入 API Key 默认拒绝清单。
- `frontend`：用量汇总/文案行纯函数、请求序号护栏与重置提示映射（六语言文案走
  `localeKeyAudit`），`vue-tsc` 通过。
- `make docs` 重新生成 swagger；`go test ./docs/...` 与 agent operations 用例通过。
