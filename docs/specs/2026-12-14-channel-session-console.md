# 渠道会话记录台产品化

- 状态：implemented（随 r40 发布）
- 日期：2026-12-14
- 负责人：维护者
- 关联：`tools/agent-history`（临时只读看板 history dashboard，需求原型来源）

## 1. 背景与目标

企微等 IM 渠道的会话已经完整落在 WeKnora 库里（`sessions` + `messages` +
`im_channel_sessions`，按「平台 × 发送人 × 群 × Agent」一人一条）。产品 Web 端目前
只是「顺带能看到」：侧边栏按平台分文件夹，管理员能点开历史；但没有发送人身份、
没有按人/时间/单群聊筛选、没有正文检索和导出。

临时看板 `history dashboard`（production-host 上的独立服务）补齐了这些运维真正需要的能⼒。本规格
讨论怎样把这些能⼒按产品方式做进 WeKnora，最终下线临时服务。

目标：
1. 管理员在 Web 端获得与看板等价的核心查阅能力（列表、身份、筛选、转录、引用）。
2. 渠道会话保持只读，不能从 Web 端向渠道里发消息。
3. 不引入新的数据同步链路：直接读现有表。

非目标（本阶段）：
- 不做跨租户/跨企业的会话汇聚。
- 不把渠道会话暴露给普通成员或 API key。
- 不做渠道消息的二次分发（转发到其他渠道）。

## 2. 现状（已核实，2026-12-14）

### 2.1 后端

- 列表：`GET /api/v1/sessions?source=<platform>&agent_id=`。
  - `internal/application/service/session.go:420-429`：API / IM / embed 来源要求
    Admin+，并清空用户作用域；其它来源仍按当前用户过滤。
  - `internal/application/repository/session.go:225-257`：`source` 支持
    `web` / `embed` / `embed:<id>` / `api`，其余按 `ics.platform = ?` 匹配；
    响应行带 `im_platform`、`im_chat_id`、`im_thread_id`、`im_user_id`、
    `im_agent_id`、`im_channel_id`。
- 详情：`GET /api/v1/sessions/:id`。
  - `internal/application/service/session.go:95-134`：`loadSessionForRead` 对
    Admin 提供渠道会话兜底读取；`:84` 明确「Chat runtime writes keep the strict
    owner scope」，即写入仍按 owner 严格隔离。
- 消息：`GET /api/v1/messages/:session_id/load`，同样走
  `loadSessionForRead`（`internal/application/service/message.go:145`）。
- 正文检索：`POST /api/v1/messages/search` 支持 keyword / hybrid，但
  `params.OwnerID` 默认取当前用户（`internal/application/service/message.go:626-628`），
  管理员搜不到 IM 会话正文。
- 会话 ID 规则：IM 会话 `user_id` 存渠道侧身份（企微是加密 `open_userid`），
  群聊用 `thread_id` 区分；创建见 `internal/im/service.go` 的
  `resolveUserSession` / `resolveThreadSession`。

### 2.2 前端

- `frontend/src/components/menu.vue`：`listAllIMChannels()` 得到已配置平台，
  每个平台一个会话桶；桶里是普通会话列表（标题 = 首个提问），支持分页与按 Agent 过滤。
- 会话详情复用聊天页：Markdown 渲染与引用芯片已具备。
- 目前不展示 `im_user_id`，也没有平台/单群聊/时间/未解析筛选、正文搜索、导出。

### 2.3 临时看板能力（需求原型）

`tools/agent-history` 目前提供：

- 列表：渠道 / Agent / 单聊群聊 / 时间窗口 / 未解析筛选；按人姓名、备注、ID、正文搜索；
  按天分组与首问预览；游标分页。
- 身份：企微自建应用 token → `batch/openuserid_to_userid` → `user/get`，
  显示「姓名（别名）」；可见范围外（60011）显示「成员…尾号」+ 未解析徽章；
  姓名缓存（有名 1h / 无名 10min）。
- 详情：安全 Markdown、`<kb doc chunk/>` 引用芯片、同群其他提问人跳转、
  按人头像色块、长回答折叠、复制 ID/链接/全文。
- 备注：共享 labels.json（人工覆盖显示名）。
- 导出：CSV 列表（BOM+注入防护）、单会话 Markdown/JSON、正文合集、打印/PDF。
- 对外接口：HTTP JSON / OpenAPI / 无状态 MCP（list_filters、list_sessions、
  get_session、set_label、refresh_names）。
- 性能手段：`pg_trgm` 正文索引（生产已建）、count/page 并发、详情最近 1000 条、
  gzip、TTL 缓存、连接池 8 + statement_timeout 60s。

## 3. 差距对照

| 能力 | 产品现状 | 临时看板 |
| --- | --- | --- |
| 按平台列 IM 会话 | 已有（Admin+，侧边栏桶） | 有 |
| 发送人身份 | 无（只有标题） | 有（含别名/未解析标记） |
| 单聊/群聊、时间、未解析筛选 | 无 | 有 |
| 正文关键字/语义检索 | 仅标题；正文检索被 owner 限制 | 有（正文 + 姓名） |
| 同群其他提问人 | 无 | 有 |
| 备注（人工覆盖身份） | 无 | 有 |
| 导出 CSV / Markdown / JSON | 无 | 有 |
| 只读边界 | 内容只读（聊天写入按 owner 隔离）；管理员可重命名/删除 | 完全只读 |
| 对外 API / MCP | 无 | 有 |

结论：**后端读取链路已存在**，产品化主要工作是「身份 + 检索 + 独立管理页 + 导出」，
不需要新的同步/入库链路。

## 4. 方案比较

| 方案 | 做法 | 优点 | 缺点 |
| --- | --- | --- | --- |
| A. 侧边栏增强 | 在现有会话桶上加筛选、身份、正文搜索 | 改动小、无需新路由 | 管理场景塞进聊天界面；列表语义（普通会话）被稀释；移动端拥挤 |
| B. 独立管理页（推荐） | 新增 Admin+ 的「渠道会话」页，复用 sessions/messages API | 与聊天解耦、可加导出/审计、权限清晰 | 新页面工作量 |
| C. 保留独立服务 | 看板继续独立部署，产品只做链接 | 立即可用 | 两套权限/部署/升级；生产库再挂一个服务 |

推荐 **B**，分两期：

- 一期（MVP）：列表 + 身份 + 筛选 + 只读转录 + 同群跳转 + 平台/Agent 过滤。
- 二期：正文搜索、备注、导出、审计、MCP/API。

## 5. 设计

### 5.1 路由与入口

- 新页面 `/console/channel-sessions`（名称待定，建议「渠道会话」/「会话记录」）。
- 仅 `Admin` 及以上可见；`Owner`/`Admin` 菜单入口，其它角色不渲染且服务端 403。
- 页面不进入普通聊天侧边栏，避免把管理视图混进个人会话。

### 5.2 列表

- 筛选：平台（来源渠道）、Agent、单聊/群聊、最近 N 天、未解析、关键词。
- 关键词一期只匹配标题（现状能力）；正文检索放二期，见 5.4。
- 分页：沿用 `/sessions` 的 page/page_size；如需 keyset 再单独加，不阻塞 MVP。
- 行内显示：身份（姓名/别名/尾号）、平台、Agent、首问摘要、消息数、最后活跃时间、
  未解析徽章。
- 群聊按发送人分行（数据模型本身如此），点击进入该发送人的单条会话。

### 5.3 身份解析

新增可选集成配置（不配置时降级为「成员…尾号」）：

- 设置项（`internal/application/service/system_setting.go` 注册，Category 建议
  `integration`）：`wecom.contact.corp_id`、`wecom.contact.secret`（secret 类型，
  复用现有设置加密）、`wecom.contact.agent_id`（可选）。
- 解析服务：`open_userid → userid → 姓名(别名)`，失败 60011 记为「超出可见范围」；
  Redis 缓存（有名 1h / 无名 10min），单次请求并发上限与超时，失败不阻塞列表。
- 作用域：只解析本租户渠道里出现的身份；不落库明文姓名，缓存键用租户 + 平台 + 身份哈希。
- 不做自动建联系人、不回写 WeCom。

### 5.4 正文检索（二期）

- 新增管理员模式：`POST /messages/search` 增加 `scope=channel`（或 `source=<platform>`），
  服务端要求 Admin+ 并清空 owner 限制；非管理员忽略该参数。
- SQL 复用 `messages.content` 的 LIKE / 向量路径；大表建议沿用 `pg_trgm` GIN 索引，
  但索引创建要人工执行（`CREATE INDEX CONCURRENTLY`），不放进自动迁移。
- 语义检索依赖聊天历史知识库，IM 会话是否入索引需单独确认，MVP 不做。

### 5.5 只读边界（已核实）

- 会话内容只读：聊天运行时写入按 owner 严格隔离（`internal/application/service/session.go:84`
  注释「Chat runtime writes keep the strict owner scope」），管理员不能向渠道会话发消息。
- 管理操作**不是**只读：`UpdateSession` 与 `DeleteSession` 走
  `loadSessionForManage`（`session.go:27-58`），明确允许 Web 控制台管理员重命名/删除
  同租户的渠道会话。这是有意设计的管理能力，不是缺陷。
- 产品决定（待确认）：
  - 保留管理员重命名/删除，作为会话治理能力，二期补审计日志；
  - 或按严格只读收紧 `loadSessionForManage` 对渠道会话的处理，另开评审。
  MVP 按「保留」实现，并在 UI 上把这两个动作放进显式菜单，避免误操作。
- 需要补的验证：置顶、清空历史等其它端点对渠道会话的实际效果，逐个写测试固化。

### 5.6 导出（二期）

- 单会话 Markdown/JSON、列表 CSV（UTF-8 BOM、公式注入防护）。
- 导出记录操作人、会话 ID、条数，写审计日志。

## 6. 数据与迁移

- MVP **不需要迁移**：`sessions`、`messages`、`im_channel_sessions`、`im_channels`、
  `custom_agents` 已足够。
- 二期：
  - 备注表 `im_contact_labels`（tenant_id、platform、identity_hash、display_name、
    updated_by、updated_at），唯一键 `(tenant_id, platform, identity_hash)`。
  - 正文索引为运维脚本，不进迁移。

## 7. 接口草案

优先复用现有接口，只加最小增量：

```
GET  /api/v1/sessions?source=wecom&agent_id=&page=&page_size=
      # 已有；响应已带 im_* 字段
GET  /api/v1/sessions/:id
GET  /api/v1/messages/:session_id/load?limit=
POST /api/v1/messages/search            # 二期：scope=channel（Admin+）
GET  /api/v1/channel-sessions/identities?platform=wecom&ids=<hash,...>
      # 新增：批量身份解析（服务端缓存），避免前端逐条查
GET  /api/v1/channel-sessions/filters   # 新增：平台/Agent/时间范围等筛选项
```

身份解析也可直接在列表响应里附带 `display_name`，但会耦合列表性能；建议独立批量接口，
前端按页批量拉一次。

## 8. 权限、隐私与合规

- 仅 `Admin`/`Owner`；API key 默认不可达（路由策略显式拒绝），需要时另行评审。
- 转录含员工/客户信息：列表与详情页标记「仅管理员可见」，导出记录审计。
- 企微可见范围外（60011）显示尾号并标记未解析，不猜测身份。
- 缓存与日志：身份哈希替代原始 `open_userid` 落日志；secret 只经设置项解密使用。
- 保留期沿用会话数据保留策略；本功能不引入新的副本。

## 9. 性能

- 列表：SQL 侧过滤 + 分页；身份批量解析走缓存，冷启动按页并发受限。
- 详情：复用现有分页加载；IM 会话可能很长，前端分页/折叠，避免一次拉全量。
- 参考看板实测：2M 消息库上正文搜索从秒级降到 0.2s 内（trigram）；列表 0.2s 级；
  详情大会话限制最近 1000 条后 155KB/30ms 量级。
- 生产库仍由应用主连接池承载，管理页查询要沿用 statement_timeout 与限流。

## 10. 验收标准

1. Admin 能在 Web 端看到渠道会话列表，身份显示与看板一致（含未解析标记）。
2. 平台 / Agent / 单聊群聊 / 时间 / 关键词筛选生效，分页正确。
3. 打开会话能看到完整转录、引用芯片、同群其他提问人跳转。
4. 非管理员访问页面与接口均 403；API key 访问 403。
5. 页面不能向渠道会话发送消息；重命名/删除只作为管理员显式操作，并有测试固化。
6. 在 1000 会话 / 10 万消息量级下，列表首屏 p95 < 500ms、详情首屏 < 300ms。
7. 迁移/部署不新增后台任务；关闭功能不影响现有聊天。

## 11. 风险

- 身份解析依赖企业微信自建应用与可见范围；配置缺失时只能显示尾号（可接受）。
- 大表正文检索需要索引维护；没有索引时应限制为标题搜索或提示管理员。
- 工作区多租户：身份解析必须限定本租户渠道，避免跨租户泄露。
- 临时看板与产品并行期间存在两套读路径；验收后应下线看板，避免长期双维护。

## 12. 工作量估算

- MVP：3–5 人日（后端身份解析 + 设置 + 列表注解 2 天；前端页面与筛选 2 天；测试 1 天）。
- 二期：2–3 人日（正文检索、备注、导出、审计）。

## 13. 待决问题

1. 页面命名与入口位置（侧边栏工具箱 vs 设置 → 管理）。
2. 身份解析使用哪个自建应用：生产已有「nora知识库」（AgentId 1000330），
   是否直接复用其 corp_id/secret，还是单独建一个只读通讯录应用。
3. 是否保留看板的对外 API/MCP 作为集成能力（建议先不做，避免两套契约）。
4. 导出与审计的保留要求（谁能导出、是否水印）。

## 14. 实施进展（2026-12-14 起）

- `internal/infrastructure/wecomcontact`：通讯录解析客户端（token 缓存、批量
  openuserid→userid、60011 归类为可见范围外、有名 1h/无名 10min 进程内缓存、
  并发上限 8、凭据脱敏），单测覆盖正常解析、不可见/无效身份、缓存、分批、脱敏。
- 设置项 `wecom.contact.corp_id` / `wecom.contact.secret`（secret 加密存储）/
  `wecom.contact.timeout_seconds`（Category `integration`，暂未做前端 tab，
  会落在「其他」组）；两者留空时回退 `mail.wecom.corp_id` /
  `mail.wecom.agent_secret`——多数部署与邮件共用同一个自建应用。
- `service.ChannelIdentityService`：按会话 ID 批量解析（GetSession 复用 Admin
  兜底读；非 wecom 渠道/空身份返回 unsupported；未配置 not_configured；上游失败
  lookup_failed，不阻塞页面）。单测覆盖去重、回退配置、未配置、平台不匹配、失败。
- `GET /api/v1/channel-sessions/identities?ids=`（Admin+，≤50 个/批）：API key
  默认拒绝（无路由策略），响应按会话 ID 返回 display_name / resolved / reason。
- 待办：前端「渠道会话」管理页（列表、筛选、只读转录、身份展示）、设置页
  integration 分组、置顶/清空等端点对渠道会话行为的测试固化。
### 14.1 二期进展（2026-12-15）

- 设置页：系统设置新增「企微通讯录」分节（`wecom.contact.corp_id/secret/timeout_seconds`，
  secret 加密不回显），六语言标签与说明齐全；留空仍回退邮件用的自建应用配置。
- 导出（前端本地生成，不求后端新接口）：
  - 列表 CSV：UTF-8 BOM + CRLF，RFC 4180 引号转义，`= + - @` 等公式前缀加 `'` 防注入；
    列含身份/会话类型/标题/智能体/渠道/最后活跃/会话 ID。
  - 单会话 Markdown/JSON：含身份、会话 ID、平台、Agent、类型与逐条消息。
  - 构建函数为纯函数并有 node:test 覆盖（BOM、转义、公式前缀、JSON 可解析）。
- 正文检索：`POST /api/v1/messages/search` 新增 `scope=channel`（仅空间 Admin/Owner，
  API key 一律 403，未知 scope 400）。服务端强制 keyword 模式，仓储层 JOIN
  `im_channel_sessions`，因此 Web/embed/API 会话即使同名也不会出现在结果里；
  前端新增正文搜索框与命中面板，点命中直接打开对应会话转录。
- 端点行为固化：新增测试覆盖「管理员可读渠道会话、Viewer 不可读、置顶对他人渠道会话
  0 行生效、清空消息仍按 owner 严格隔离」；改名/删除沿用既有 manage 路径（已有矩阵测试）。
- 备注（`im_contact_labels`，迁移 versioned 000150 / sqlite 000065）：
  - 键为 `sha256(platform + \0 + 用户身份)`，不落原始 open_userid；唯一键
    `(tenant_id, platform, identity_hash)`，覆盖写。
  - 管理接口（Admin+）：`PUT /channel-sessions/labels`（`{session_id, display_name}`，
    服务端从会话反查发送人，不接受前端传身份明文）、
    `DELETE /channel-sessions/labels/:session_id`；名称 1-64 个可见字符。
  - 身份解析优先备注（`source: "label"`），备注命中时跳过通讯录调用；通讯录未配置
    时备注仍生效。
  - 前端详情页：显示「备注」徽标，提供备注/修改备注/清除备注操作。
- 筛选补齐（2026-12-15）：`GET /sessions` 新增 `chat_id`（同群其他提问人）、
  `chat_kind=direct|group`、`days=1..365`（按 updated_at 回看最近 N 天）；
  `chat_id` 组合 `ics` 关联过滤，Web 会话不会命中；前端筛选栏加单聊/群聊与时间范围；
  详情页群聊显示同群其他提问人芯片，点击切换会话。
- 审计（2026-12-15）：`channel.label_set`、`channel.label_cleared`、
  `channel.messages_searched`（只记条数、上限、查询长度，不落查询原文）、
  `channel.exported`（`POST /channel-sessions/exports`，记录 kind、会话 ID、条数；
  导出文件仍在浏览器生成），写入租户审计 feed（`scope_type` 为空）；审计失败只记
  warn，不影响业务响应。
- 评审修正（2026-12-15）：
  - 身份与备注发送人统一从 `im_channel_sessions.user_id` 读取（`sessions.user_id` 对 IM 会话为空），
    否则 identities/labels 在真实数据上全部返回 unsupported。
  - `chat_id`/`chat_kind` 过滤要求空间 Admin+，且清空 per-user scope；Viewer 与 API key 不得借
    普通会话列表翻渠道转录。
  - 三轮修正（2026-12-16）：`agent_id` 过滤与 `chat_id`/`chat_kind` 同门禁；非 Admin 的按用户
    普通会话列表查询排除 `im_channel_sessions` 映射行，不再通过空 `sessions.user_id` 兜底
    看到渠道会话元数据/首问标题；测试补生产形态（渠道会话 `user_id` 为空）的无过滤/Agent
    过滤拒绝断言。
  - 单聊/群聊分类：`thread_id <> ''`，或企微用户模式（`platform=wecom` 且 `chat_id <> ''`）视为群；
    前端 `isGroupChat` 按同一规则。
  - 通讯录请求错误经 `RedactRequestError` 脱敏后再记录，避免 corpsecret/access_token 进日志。
  - 导出审计上报校验会话存在（不存在/跨租户 404），并须具备 `wecom` 渠道映射，
    普通 Web 会话不能记为渠道导出；「未解析」筛选仅作用于当前页并在控件提示。
  - 五轮前端修正（2026-12-16）：打开会话时把 `?s=<id>` 同步到地址栏，复制失败的
    「手动复制地址栏链接」提示与实际链接一致；深链按 403/404 给专用文案，网络/5xx 仍提示加载失败；
    会话行补 Space 激活与 `aria-current` 选中态，正文搜索命中项补 Space 激活；成员搜索加
    250ms 防抖并沿用请求序号；成员标签统一 ASCII 括号；会话行时间等元信息改用 secondary 对比度 token；Playground 命中 429 时显示
    本地化的等待秒数；Blob 下载延迟 1s 回收；Markdown 导出的标题与元信息做转义
    （换行折叠、Markdown 控制字符转义），会话正文保持原样。
  - 身份解析不阻塞列表（失败只回落 ID 尾巴）；「加载更早」在切换会话后丢弃回包，避免串写转录。
- 对外 API（2026-12-15）：`GET /channel-sessions`（列表）、`GET /channel-sessions/:session_id`、
  `GET /channel-sessions/identities` 对 full-access API key 只读开放；服务层同时复核
  `scope.FullAccess`，普通 chat/retrieve key 仍被拒绝。备注、导出审计不开放给 API key。
  深链补齐：复制链接指向非当前页/被筛选掉的会话时，前端改为直接拉单会话。
- 仍未做：对外 MCP 工具（涉及私聊内容，保持不做）；二期余项到此收口。

- 前端 MVP（2026-12-14）：`/platform/channel-sessions`（路由 `channelSessions`，
  菜单项仅 Admin+ 可见）；列表（source=wecom + agent/标题筛选 + 未解析开关 + 分页）、
  右侧只读转录（消息分页 50 条、更早按 `before_time` 续读）、助手消息用
  `chatMarkdownRenderer`（escape + DOMPurify 同款链路）、身份走批量 identities
  接口、深链 `?s=<id>` 与复制链接；API 模块 `src/api/console/channelSessions.ts`；
  助手函数 `src/views/console/channelSessionsHelpers.ts`（node:test 9 条）；
  i18n 六语言（`console.channelSessions.*` + `menu.channelSessions`）。
  `vue-tsc` 通过；localeKeyAudit 17 条通过；menu/router 相关源测试通过。
