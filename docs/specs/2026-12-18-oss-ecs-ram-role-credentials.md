# OSS ECS 实例 RAM 角色凭据

- 状态：implemented
- 日期：2026-12-18
- 负责人：维护者
- 关联：OSS ECS 实例角色支持

## 目标

允许 OSS 环境后端直接从阿里云 ECS 元数据服务获取实例 RAM 角色凭据，使部署可以省去静态 AccessKey 和 SecretKey。需要更窄权限时，可再使用实例凭据调用 STS AssumeRole。

## 范围

- 新增 `OSS_AUTH_TYPE=ecs_ram_role`，仅供环境来源的全局 OSS 后端使用。
- 通过 IMDSv2 获取角色名与临时凭据，保留服务端返回的真实过期时间。
- 将元数据凭据接入现有单飞刷新、失败退避、有效缓存续用、指标和预签名寿命限制。
- 支持通过 `OSS_ROLE_ARN` 选择可选的二次 AssumeRole。
- 更新环境变量透传、配置说明、诊断响应和规格索引。

## 设计决策

- 默认 IMDS 地址为 `http://100.100.100.200`。`OSS_IMDS_ENDPOINT` 只从进程环境读取，并只允许 loopback、link-local 或 ECS 元数据地址。工作区配置没有对应字段。
- 默认需要 IMDSv2。只有显式设置 `OSS_IMDS_ALLOW_V1=true` 才允许 token 请求失败后尝试 IMDSv1。
- 配置 `OSS_ECS_ROLE_NAME` 时直接取指定角色；未配置时，元数据必须返回且只返回一个角色。
- `ecs_ram_role` 下 `OSS_ACCESS_KEY` 与 `OSS_SECRET_KEY` 必须同时留空。出现任意静态密钥字段都会被拒绝，避免静态与实例身份混用。
- 没有 `OSS_ROLE_ARN` 时，IMDS 凭据直接用于 OSS。有 ARN 时，实例凭据通过 credentials-go 的 `WithCredentialsProvider` 作为 STS AssumeRole 基础身份。
- 元数据响应里的 `Expiration` 是刷新和预签名链接期限的依据。错误与日志只输出固定错误类别、状态码和凭据模式，不回显密钥、令牌或响应正文。
- 两种 RAM 角色认证都不创建 bucket，启动只读探测要求 bucket 已存在。

## 边界情况

- 工作区来源的 `ram_role_arn` 和 `ecs_ram_role` 会在存储后端校验与文件服务工厂入口拒绝；工作区 OSS 引擎配置也拒绝角色认证。
- 没有配置角色名且 IMDS 返回零个或多个角色时失败。
- token 或凭据响应失败、格式无效、内容过大或凭据已过期时失败关闭。没有仍有效的缓存凭据时，存储请求返回明确的 ECS 实例角色凭据不可用错误。
- 短暂刷新失败期间继续使用仍有效的缓存凭据，并遵循现有退避间隔。缓存过期后不会退回匿名或静态凭据。
- IMDS 请求配置建连与总超时，限制响应大小，并拒绝跨主机重定向。

## 管理界面

- 新增系统管理页「存储凭据」（Settings → 系统管理 → 存储凭据，section key `storage-credentials`）：`frontend/src/views/system/StorageCredentialDiagnostics.vue` 只读展示 `GET /api/v1/system/admin/diagnostics/sts` 返回的字段 —— 认证方式、凭据模式、角色凭据是否配置、缓存凭据剩余有效期、刷新成功/失败次数、最近成功/失败（相对时长 + 绝对时间）、最近错误码、最近刷新耗时、进程启动时间，并提供刷新按钮。
- 界面仅 SystemAdmin 可见：section 已加入 `frontend/src/config/settingsAccess.ts` 的 `SYSTEM_ADMIN_SETTINGS_SECTIONS`，后端路由本身在 `RequireSystemAdmin` 组内；不显示密钥、令牌、角色 ARN、存储桶或端点（与诊断接口的字段集合一致）。
- 页面状态：首次加载显示 loading，失败显示错误态与重试；已有数据时刷新失败保留原数据并在上方显示错误条；`credential_expires_in_s = 0` 显示「当前无缓存凭据」而不是 0 秒；`age_s = -1`（无记录）与 `last_error_code` 为空分别显示「无记录」「—」；枚举值未知时回落本地化「未知」并在缺失翻译时退回原始值。
- 枚举映射与时长拆分放在 `frontend/src/views/system/storageCredentialDiagnostics.ts`，由 `storageCredentialDiagnostics.test.ts`（node:test）覆盖；文案在六个 locale 的 `auth.ts`（`storageCredentials.*`）与 `agent.ts`（`assistant.settingsPages['storage-credentials']`）中同步，`localeKeyAudit.test.ts` 校验键集合一致。

## 测试

- `internal/application/service/file` 使用 `httptest` 覆盖 IMDSv2 token 与凭据请求、token 复用和临近过期刷新、IMDSv1 默认拒绝及显式启用、角色配置和自动发现、零个/多个角色、格式错误与超大响应、重定向拒绝和凭据错误/日志脱敏。
- 凭据 provider 测试覆盖真实到期时间、提前刷新、预签名期限限制、临时失败继续服务、退避、过期后失败关闭，以及 STS AssumeRole 的实例凭据基础 provider。
- `internal/types` 与 `internal/application/service/file` 覆盖用户来源和工作区角色配置拒绝、无 AK/SK 的环境工厂构建与诊断模式。
- `internal/container` 覆盖已有环境别名在启动迁移时仍从进程环境刷新 ECS 角色配置，即使旧工作区快照包含静态凭据。
- 前端：`storageCredentialDiagnostics.test.ts` 覆盖枚举映射与时长拆分；`localeKeyAudit.test.ts` 覆盖六语言键一致；`config/settingsAccess.test.ts` 与 `views/settings/settingsNavigation.test.ts` 已把新 section 纳入断言；`vue-tsc --build` 与 `vite build` 通过。
- 指定验证命令为 `go build ./...`、目标包 `go vet` 与 `go test`、变更文件的 `gofmt -l`，以及前端 `tsx --test`、`vue-tsc --build`、`vite build`。
