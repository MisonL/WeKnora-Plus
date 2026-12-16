# 知识库级权限（per-KB permissions）

- 状态：implemented（方案 A，随 r40 发布）
- 实施日期：2026-12-15
- 日期：2026-12-14
- 关联：待办 #36 第三项；现状 `kb_shares`（组织级共享）

## 现状

- 同空间内所有成员默认可见全部知识库：`ListKnowledgeBasesByTenantID` 按 `tenant_id`
  取全量，路由守卫只区分 Viewer/Contributor/Admin 的**动作**权限。
- 跨空间访问靠 `kb_shares`：把 KB 共享给一个组织，级别 viewer/editor/admin，
  生效值 = `min(share.Permission, 该空间在组织里的角色, 空间角色上限)`。
- 没有「只让某几个人看某个知识库」的能力；要隔离只能拉组织，会连带组织内所有人。

## 目标

知识库不再只有「全空间可见」一种形态，KB 所有者可以按成员授予或限制访问，
最小闭环能回答：谁能看这个库、谁能写这个库、改动在哪里审。

## 方案

### A. 私有知识库 + 成员列表（推荐）

- KB 增加 `access_mode`：`workspace`（默认，保持现状）与 `restricted`。
- `restricted` 时维护成员授权 `kb_grants(kb_id, user_id, permission)`，
  权限级别沿用 `OrgMemberRole`（viewer/editor/admin）。
- 生效规则：owner/空间 Admin 始终可见可管理；其余成员按 grant 取级别；
  无 grant 不可见（列表不返回、详情 403、检索与聊天按 `kb_ids` 过滤）。
- 组织共享与成员授权叠加时取较高者；API key 仍走自己的 `knowledge_base_ids`
  白名单，不受此功能影响。

### B. 仅显式授权（不改变默认可见）

在 `kb_shares` 之外增加「共享给成员」，但默认全空间仍可见。实现最小，
解决不了隔离需求，只在需要额外授权编辑时有用。

### C. 只管「谁能编辑」

访问仍全可见，只新增编辑者名单。介于 A/B 之间，产品价值有限。

已选方案 A（用户 2026-12-14 拍板），默认 `workspace` 保证升级后行为不变；
只有显式切换到 `restricted` 的库才走成员名单。

## 设计（方案 A，已实现）

- 迁移：`knowledge_bases.access_mode`（默认 `workspace`）；新表 `kb_grants`
  （versioned 000149 / sqlite 000064），部分唯一索引
  `(knowledge_base_id, user_id) WHERE deleted_at IS NULL`。
- 唯一判定入口：`internal/application/access.ResolveKB` 接受可选
  `KBGrantLookup`，同空间且 `restricted` 时按
  「空间 Admin/Owner 与创建者放行 → 取 grant → grant 级别须满足所需级别 →
  否则 Forbidden」判定；machine principal（API key、空 userID）保持放行。
  跨空间仍走 `kb_shares`，`FilterVisible` 对跨空间库直接放行（共享即授权）。
- 路由：`KBAccessRead/Write` 系列守卫统一传入 grant 查找；聊天/检索等
  body-scoped 目标由 `session.Handler.ensureExplicitKBTargetsVisible` 校验，
  后续 @mention（steer follow-up）同样校验，越权目标被丢弃并记 warn。
- 列表与全局检索：`ListKnowledgeBases` 用 `FilterVisible`；`/knowledge/batch`
  与 `/knowledge/search` 在服务返回后按行过滤，保证 restricted 库文档不出现
  （分页 total/has_more 可能偏大，属已知取舍）。
- 管理接口（JWT 仅空间 Admin；带 `manage_kbs` 或 full-access 的 API key 也可调用，
  与 KB 管理其他接口同一策略）：
  - `GET /knowledge-bases/:id/access`（模式、创建者、授权成员及用户名/邮箱）
  - `PUT /knowledge-bases/:id/grants/:user_id`（viewer/editor）
  - `DELETE /knowledge-bases/:id/grants/:user_id`
  - `PATCH /knowledge-bases/:id/access-mode`
- 审计：`kb.access_mode_changed`、`kb.grant_added`、`kb.grant_permission_changed`、
  `kb.grant_removed`，前端已注册六语言标签。
- 前端：KB 编辑器新增「访问权限」页（仅空间 Admin 可见）；切换 restricted 需
  二次确认；成员远程搜索 + 授权/改级别/移除，创建者打标且不可移除。

## 评审修正（2026-12-15）

- 管理接口（grants / access-mode）按**原始调用租户**校验：KB access 守卫会把请求执行租户
  改写为 KB 所属空间，若沿用执行租户比较，被共享空间的管理员可接管授权列表与访问模式。
- 多库检索与跨库 wiki 搜索统一走 `access.ResolveKB`（`AuthorizeKBAccess` 委托），
  restricted 库不会再因为「同空间 Viewer」被放行；执行上下文里已解析的共享授权继续复用。
- editor 授权可真正编辑：KB 访问守卫先于 `OwnedKBOrAdmin` 执行，显式成员授权/共享
  在 ownership 守卫与 Contributor 角色门槛处放行；工作区默认访问不受影响。
- 同空间组织共享不绕过 restricted（share 回退只用于跨空间）。
- `FilterVisible` 对 API key 与合成用户放行（机器主体按密钥自身白名单判定）。
- 聊天/检索的显式 `knowledge_ids`（含 @file）解析到父 KB 后同样做 restricted 校验。
- move-targets 列表、body-scoped 写操作（批量删除/标签/移动/复制）补齐 grant 查找。
- API key、空 userID、合成用户在 restricted 判定中保持放行。
- 二轮复审：scoped tag 目标（`tag_scopes`）不进 `kb_ids`，现在把其 KB 一并送
  `AuthorizeTenantAPIKeyKnowledgeTargets` 与 `ensureExplicitKBTargetsVisible`
  （chat / knowledge-search / follow-up 三处），restricted 库不能靠标签过滤绕过。
- 二轮复审：KB 管理路由（PUT/PATCH `/knowledge-bases/:id`、profile 生成、
  `/initialization/initialize|config/:kbId`）改用 `StrictKBAdmin` 系列守卫，
  成员 editor 授权/共享 editor 不再放行库配置与改名；删除仍由 handler 的
  「所有者租户 + Admin」判定兜底。编辑内容（文档、FAQ、分块、索引重建）不变。
- 二轮复审：`mcp_endpoint` 选库、MCP server 工具解析、IM 出站资源三处
  `ResolveKB` 补传 `KBPermissionService`，被授权的成员通过这些通道能读到
  restricted 库（此前按 fail-closed 全部拒绝）。
- 二轮复审（同类漏口）：`/agents/:id/suggested-questions` 直接读 chunk 文本并返回
  KB/文档 id，客户端显式传的 `kb_ids`、`knowledge_ids`、`tag_scopes` 此前只按
  「同空间 Viewer」放行。服务层新增 `authorizeSuggestionTargets`，显式目标逐个走
  `ResolveKB`（含成员 grant）；智能体自身配置的库仍按绑定即委托，不在此列。
- 二轮复审（接线测试）：补接线级用例——`parseQARequest` 与 `SearchKnowledge` 的
  tag scope 拒绝、steer follow-up 的 tag mention 回滚、建议问题服务的
  kb/document/tag 显式目标拒绝、PUT/PATCH/profile 生成与 initialization
  initialize/config 路由对 editor 授权返回 403、creator 调用仍 200。
  helper 级用例保留，但不再作为唯一防线；每条均做过故障注入确认会红。
- 二轮复审（纵深）：`UpdateKnowledgeBase` / `PatchKnowledgeBase` /
  `GenerateKnowledgeBaseProfile` 增加 `ensureKBAdministrationTenant`，与
  `DeleteKnowledgeBase` 同口径把跨空间编辑器挡在 handler；跨空间 share admin
  保持既有可管理能力，storage 重绑定仍仅限所有者空间。
- 三轮修正（2026-12-16）：`KBPermissions` 新增 `CheckKB`（带 KB 的 `access_mode` /
  `creator_id`），同空间 restricted 库不再以「同空间 Viewer」放行，而是按
  Admin/creator/machine 放行 + 成员 grant 判定（`KBPermissionService` 作为
  `KBGrantLookup` 注入 session/knowledge/tag 服务）；`Check` 仅保留给只持有 KB ID
  的历史调用。`resolveKnowledgeBasesFromAgent("all")`、`buildSearchTargets`、
  `selectChatModelID`、建议问题的 `groupKBIDsByEffectiveTenant` 与共享文档/分块读取
  （`GetKnowledgeBatchWithSharedAccess`、`fetchKnowledgeDataWithShared`、
  `listChunksByIDWithShared`、`resolveKBReadTenant`）统一按实际 KB 过滤。
  同空间智能体（含默认 all 模式内置智能体与 selected 配置）同样受 restricted 约束，
  需成员授权；仅跨空间共享智能体的既有授权（`SharedAgentGrant`）按共享范围委托。
- 四轮修正（2026-12-16）：`kbWritableIDs` 改为加载 KB 元数据并用
  `KBPermissions.CheckWriteKB` 判定（同空间 restricted 需 Admin/creator/机器主体或
  Editor 成员授权，viewer grant 不能经智能体 wiki 工具获得写权限）；元数据加载失败
  时 fail closed（不再回退到 caller 租户）；embed 渠道按本节「本期不做」保持原有
  只读放行，不随 restricted 收紧（`KBPermissions`、`ResolveKB`、`FilterVisible`
  同步豁免）。
- 五轮修正（2026-12-16）：embed 只读与 RBAC 开关无关——`kbWritableIDs` 在
  `EnableRBAC=false`（角色检查只记日志）时仍直接拒绝 `AuthSourceEmbed`，避免嵌入访客
  经智能体 wiki 工具写同租户 workspace 库。

## 影响面（实现前逐项核对）

- 列表/详情：`ListKnowledgeBasesByTenantID`、`GetKnowledgeBaseByID` 的守卫。
- 检索与聊天：knowledge-chat / agent-chat 按 `kb_ids` 取库前的可见性过滤。
- 迁移与检索索引：restricted 库的向量检索必须沿用同一可见集合，不能只过滤列表。
- 组织共享：`CheckTenantKBPermission` 与新的成员授权合并规则。
- 分享链接与 embed：是否需要随 KB 模式收紧（本期保持现状，单独评审）。

## 本期不做

- 组织共享与成员授权的级别合并仍按现有 `kb_shares` 规则叠加，不新增「取较高者」。
- 分享链接与 embed 不随 KB 模式收紧（与 `kb_shares` 一致，另行评审）。
- MCP endpoint 按管理员显式配置委托：未配置 `KnowledgeBaseIDs` 的「全库」endpoint
  会包含 restricted 库，与 API key/合成用户「机器主体按密钥自身白名单判定」的口径
  一致，不额外套成员 grant；需要收口时应给 endpoint 配置明确的库清单。
- 列表/搜索在过滤后的分页总数不做精确重算。

## 风险

- 访问判定分散在列表、详情、检索、聊天、分享、embed 多处，漏一处就是越权；
  必须先把判定收敛到单一服务，再用矩阵测试覆盖。
- 默认 `workspace` 时行为零变化，降低上线风险；切换 restricted 时 UI 弹二次
  确认，明确「未授权成员将立即失去访问」。
- 验证：`access`、`service`、`handler` 单测（含 restricted 矩阵与逐行过滤）、
  sqlite 迁移到 64、swagger 再生、前端 type-check 与 i18n 审计通过。
