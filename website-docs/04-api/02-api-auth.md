# API 参考：认证与用户

提供注册、登录、令牌刷新、个人资料和邀请处理接口。认证要求随接口而异，公开接口在各条目中标注。

除特别标注外，本组接口在认证中间件之后仅要求“已登录”（无角色下限）。免认证接口见各条目。

### 会话传输（r42 起）

Web 主站登录后不再把令牌交给页面脚本：登录、刷新与 OIDC 兑换响应通过 `Set-Cookie` 下发
`weknora_access_token`（Path `/`，HttpOnly，SameSite=Lax，24 小时）与
`weknora_refresh_token`（Path `/api/v1/auth`，HttpOnly，SameSite=Lax，7 天），页面以 cookie
访问 `/api/*`。客户端用请求头 `X-WeKnora-Session-Transport: cookie`（浏览器主站）或
`bearer`（桌面 shell / CLI）声明传输方式；声明 `cookie` 时响应体不再包含 `token` /
`refresh_token`，声明 `bearer` 时不种 cookie。携带 cookie 的非安全方法请求（POST / PUT /
DELETE）必须同源：浏览器会自动携带 `Origin`，跨站请求返回 403。桌面 shell 与 CLI 继续使用
Bearer 令牌，行为不变。

## 认证（/api/v1/auth）

### POST /api/v1/auth/register

用途：注册新用户（自助注册模式）。免认证。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `username` | string | 是 | 用户名，2–50 字符 |
| `email` | string | 是 | 邮箱 |
| `password` | string | 是 | 密码（8–32 位，字母+数字；复杂模式另需大小写和特殊字符） |

是否自动创建个人空间由服务端的 `auth.default_tenant_mode` 决定，请求体不能指定。`invite_register`（仅限邀请注册）和 `invite_only`（禁止注册）模式下返回 403。

响应：201 `{"success":true,"message":"...","user":{User}}`

```bash
curl -X POST $BASE/api/v1/auth/register -H 'Content-Type: application/json' \
  -d '{"username":"alice","email":"a@ex.com","password":"secret123"}'
```

### POST /api/v1/auth/register-by-invite

仅 `self_serve` 和 `invite_register` 模式允许凭有效邀请链接注册；`invite_only` 模式返回 403。

用途：通过邀请/分享链接 token 注册并加入空间。免认证，IP 限流 30 次/分钟。Handler: `internal/handler/auth_register_by_invite.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `token` | string | 是（`binding:"required"`） | 邀请 token |
| `email` | string | 是（`binding:"required,email"`） | 邮箱 |
| `username` | string | 是（`binding:"required"`） | 用户名 |
| `password` | string | 是（`binding:"required,min=6"`） | 密码（8–32 位，字母+数字；复杂模式另需大小写和特殊字符） |

响应：201，同 Login（`user/active_tenant/memberships/token/refresh_token`）。

```bash
curl -X POST $BASE/api/v1/auth/register-by-invite -H 'Content-Type: application/json' \
  -d '{"token":"<invite_token>","email":"a@ex.com","username":"alice","password":"secret123"}'
```

### POST /api/v1/auth/registration-code

用途：匿名申请注册邮箱一次性验证码。免认证，与注册接口共用匿名 IP 限流桶（30 次/分钟）。Handler: `internal/handler/auth_registration_otp.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | string | 是 | 邮箱 |

响应：200 `{"success":true,"message":"If the address is eligible, a verification code has been sent"}`。格式有效的地址恒返回同一文案（已注册、被限频或开关关闭都一样，避免枚举账号状态）；格式错误返回 400。验证码为 6 位数字，10 分钟有效；同一地址 60 秒冷却、滚动 1 小时最多 5 次。开关为系统设置 `auth.registration_otp`；启用后 `register` 与 `register-by-invite` 的请求体需增加 `otp` 字段。

```bash
curl -X POST $BASE/api/v1/auth/registration-code -H 'Content-Type: application/json' -d '{"email":"a@ex.com"}'
```

### POST /api/v1/auth/invitations/lookup

用途：匿名查询邀请 token 对应的空间信息（注册前预览）。免认证，IP 限流。Handler: `internal/handler/auth_register_by_invite.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `token` | string | 是（`binding:"required"`） | 邀请 token |

响应：200 `{"success":true,"data":{"tenant_id","tenant_name","role","expires_at"}}`

```bash
curl -X POST $BASE/api/v1/auth/invitations/lookup -H 'Content-Type: application/json' -d '{"token":"<invite_token>"}'
```

### POST /api/v1/auth/login

用途：邮箱密码登录。免认证。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `email` | string | 是（`binding:"required"`） | 邮箱 |
| `password` | string | 是（`binding:"required"`） | 密码 |

响应：200 `{"success":true,"user":{...},"active_tenant":{...},"memberships":[...],"token":"...","refresh_token":"..."}`

新设备验证（r43 起，系统设置 `auth.new_device_verification`，默认关）：开启后，来自未信任设备的密码登录不直接签发会话，返回
`200 {"success":true,"device_verification_required":true,"challenge_id":"<uuid>"}`；浏览器客户端同时收到 `weknora_login_device` cookie，桌面壳等 `X-WeKnora-Session-Transport: bearer` 客户端在响应体收到 `device_token`（不种任何 cookie，也没有可持久保存的设备凭据，因此每次密码登录都会触发验证码；已建立的会话通过 refresh token 延续不受影响）。随后用 `POST /api/v1/auth/login/verify` 提交邮件验证码完成登录。邮箱验证门禁（`auth.require_email_verification`）开启且邮箱未验证时返回 403 `{"success":false,"code":"email_not_verified"}`。邮件通道不可用时未信任设备的登录返回 503 语义；账号级预算耗尽返回 429 且 `Retry-After: 3600`。

限流：登录有独立的按 IP 计数桶（30 次/分钟），不再与匿名邀请查询/注册共用；超限返回 429，并带 `Retry-After`（按滑动窗口中最旧一次请求推算）。

```bash
curl -X POST $BASE/api/v1/auth/login -H 'Content-Type: application/json' -d '{"email":"a@ex.com","password":"secret123"}'
```

### POST /api/v1/auth/login/verify

用途：新设备登录验证——用邮件验证码兑换会话（r43 起，对应 `POST /auth/login` 返回 `device_verification_required` 的场景）。免认证，与 `/auth/login` 共用登录 IP 限流桶。Handler: `internal/handler/login_device.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `challenge_id` | string | 是 | 登录响应返回的挑战 ID |
| `code` | string | 是 | 邮件中的 6 位数字验证码（10 分钟有效，单挑战最多 5 次比较） |
| `device_token` | string | 条件 | 仅 `X-WeKnora-Session-Transport: bearer` 客户端必填，取自登录响应的 `device_token`；浏览器客户端以 `weknora_login_device` cookie 作为设备凭据，忽略该字段 |

响应：200，同 Login（cookie 传输时令牌不下发 body）。验证码错误、过期或缺少设备凭据统一返回 400；邮箱验证门禁拦截返回 403 `code=email_not_verified`；邮件服务或存储故障返回 503。验证通过后浏览器设备被记为信任设备，后续密码登录不再需要验证码；bearer 客户端（桌面壳）每次密码登录仍需验证码。

```bash
curl -X POST $BASE/api/v1/auth/login/verify -H 'Content-Type: application/json' -b cookies.txt -c cookies.txt -d '{"challenge_id":"<challenge_id>","code":"123456"}'
```

### POST /api/v1/auth/auto-setup

用途：原生桌面 Lite 自动建号、建空间及登录。必须携带桌面原生桥接提供的每进程随机 `X-WeKnora-Desktop-Token`，不接受匿名 HTTP 请求。普通浏览器使用注册/登录接口。Handler: `internal/handler/auth.go`

响应：200，同 Login；缺少或错误的桌面凭据返回 401。

### GET /api/v1/auth/config

用途：查询注册模式等认证配置。免认证。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"registration_mode":"self_serve|invite_register|invite_only","complex_password_enabled":false,"mail_enabled":true,"registration_otp":false,"allowed_email_domains":["example.com"]}`。`mail_enabled` 表示出站邮件通道当前是否启用；`registration_otp` 表示注册是否需要邮箱验证码（r42 起）；`allowed_email_domains` 是注册允许的企业邮箱域列表（为空表示不限制，r43 起）。

```bash
curl $BASE/api/v1/auth/config
```

### POST /api/v1/auth/switch-tenant

用途：切换当前活跃空间并换发 token。需登录（无空间也可调用）。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `tenant_id` | uint64 | 是（`binding:"required"`） | 目标空间 ID |
| `refresh_token` | string | 否 | 用于换发新 token |

响应：200，同 Login。

换签成功会把目标空间写入账号级「最近活跃租户」偏好，下次登录（密码/OIDC/换设备）与 refresh 都回到该空间。refresh JWT 不含 `tenant_id`，因此偏好写入失败则整次换签失败、不会发出新 token。API 客户端无需再补发 `PUT /auth/me/preferences`。Web UI 切空间不走本接口。一次换签会改变该用户所有设备的下次落点。

```bash
curl -X POST $BASE/api/v1/auth/switch-tenant -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"tenant_id":2}'
```

### GET /api/v1/auth/oidc/config

用途：查询 OIDC 是否启用及显示名。免认证。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"enabled":bool,"provider_display_name":"..."}`

```bash
curl $BASE/api/v1/auth/oidc/config
```

### GET /api/v1/auth/oidc/start

免登录，直接返回 302 和指向 IdP 的 Location，可供企业门户链接使用。无需先请求 JSON 授权地址；回调由请求 origin 构造为 `/api/v1/auth/oidc/callback`。回调后的登录结果与原 OIDC 链路一致。

```bash
curl -i "$BASE/api/v1/auth/oidc/start"
```

### GET /api/v1/auth/oidc/url

用途：获取 OIDC 授权跳转 URL。免认证。Handler: `internal/handler/auth.go`

| 查询参数 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `redirect_uri` | string | 是 | 回调地址，必须与本站同源（配置了 `FRONTEND_BASE_URL` 时与该 origin 比较，否则与本次请求的 `Host`/scheme 比较）或是站内相对路径；其它地址返回 400 |

响应：200 `{"success":true,"authorization_url":"...","nonce":"..."}`

```bash
curl "$BASE/api/v1/auth/oidc/url?redirect_uri=https://app.example.com/callback"
```

### GET /api/v1/auth/oidc/callback

用途：OIDC 授权回调（浏览器重定向进入）。免认证。Handler: `internal/handler/auth.go`

查询参数：`code`、`state`、`error`、`error_description`（均由 OIDC 提供方带回）。

响应：302 重定向到前端，成功携带 `#oidc_result=<base64url>`（内含一次性 `handoff`，SPA 通过 `POST /api/v1/auth/oidc/exchange` 兑换会话），失败携带 `#oidc_error=...`。

```bash
curl -i "$BASE/api/v1/auth/oidc/callback?code=xxx&state=yyy"
```

### POST /api/v1/auth/oidc/exchange

用途：用 OIDC 回调片段里的一次性 `handoff` 换取会话（r42 起回调不再直接交付令牌）。免认证；要求同源（浏览器 `Origin`），每个 handoff 只能兑换一次、2 分钟过期。Handler: `internal/handler/auth_oidc_handoff.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `handoff` | string | 是（`binding:"required"`） | 回调片段中 `handoff` 字段的值 |

响应：200，同 Login；声明 cookie 传输时通过 Set-Cookie 下发会话且响应体不含 token。无效或已兑换的 handoff 返回 401，存储不可用（如未配置共享 Redis 的多副本）返回 503。

```bash
curl -X POST $BASE/api/v1/auth/oidc/exchange -H 'Content-Type: application/json' \
  -H 'Origin: https://app.example.com' -d '{"handoff":"<handoff>"}'
```

### GET /api/v1/auth/session

用途：匿名探测会话状态。免认证，恒返回 200；供 SPA 启动时判断登录态，不触发 401 刷新路径。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"authenticated":bool,"refreshable":bool}`。`authenticated` 表示当前请求持有有效访问令牌（Bearer 头或 HttpOnly access cookie）；`refreshable` 仅在未认证且携带 refresh cookie 时为 true，提示客户端可以发起一次 cookie 刷新。

```bash
curl $BASE/api/v1/auth/session
```

### POST /api/v1/auth/refresh

用途：用 refresh token 换发新 token。免认证。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `refreshToken` | string | 否 | refresh token。cookie 会话（`X-WeKnora-Session-Transport: cookie`）可省略，服务端改用 `weknora_refresh_token` cookie 并要求同源；body 为空在 cookie 会话下是正常形态 |

响应：200。legacy body 令牌流程返回 `{"success":true,"access_token":"...","refresh_token":"..."}`；cookie 会话（请求带 cookie 或声明 cookie 传输）只返回 `{"success":true,"message":"Token refreshed successfully"}`，新令牌仅写入 Set-Cookie。刷新失败返回 401 且不清除 cookie（避免并发刷新中失败方清掉成功方刚写入的新会话）

限流：refresh 有独立按 IP 桶（120 次/分钟），与 login 的 30 次/分钟互不占用；超限返回 429（带 `Retry-After`）。两者分开计费意味着登录尝试不会耗掉换签额度，但同一出口 IP（NAT/代理后的一群用户）仍共享这 120 次额度，用尽后该地址的所有换签都会 429——客户端应把 429 视为可重试并保留会话，等待 `Retry-After` 后重试，而不是登出。

```bash
curl -X POST $BASE/api/v1/auth/refresh -H 'Content-Type: application/json' -d '{"refreshToken":"<rt>"}'
```

### GET /api/v1/auth/validate

用途：校验当前 token 是否有效。需登录（无空间可调用）。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"message":"Token is valid","user":{UserInfo}}`

```bash
curl $BASE/api/v1/auth/validate -H "Authorization: Bearer $TOKEN"
```

### POST /api/v1/auth/logout

用途：登出（失效当前会话）。免认证：handler 自行校验 Bearer 头、access cookie 与 refresh cookie（无效令牌或被会话代围栏挡下的凭据继续尝试下一个候选），恒清除两个会话 cookie；后端撤销失败返回 503 并保留未落定状态供客户端重试。无请求体。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"message":"Logout successful"}`

```bash
curl -X POST $BASE/api/v1/auth/logout -H "Authorization: Bearer $TOKEN"
```

### GET /api/v1/auth/me

用途：查询当前调用者身份（用户/空间/成员关系/能力）。需登录；API key 亦可（策略 `apiKeyAny()`，任何有效 key）。Handler: `internal/handler/auth.go`

响应：200 `{"success":true,"data":{"user":{UserInfo},"tenant":{TenantResponse},"memberships":[...],"tenant_required":bool,"capabilities":{"can_create_tenant":bool,"auto_accept_invitation":bool}}}`

```bash
curl $BASE/api/v1/auth/me -H "X-API-Key: $API_KEY"
```

### PUT /api/v1/auth/me/preferences

用途：更新个人偏好（最近活跃空间）。需登录。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `last_active_tenant_id` | *uint64 | 否 | 正整数设置/替换；`0` 清除（下次登录回 home）；省略则不改。`POST /auth/switch-tenant` 成功时服务端会写同一字段。 |

响应：200 `{"success":true,"data":{UserPreferences}}`

```bash
curl -X PUT $BASE/api/v1/auth/me/preferences -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"last_active_tenant_id":2}'
```

密码策略由 `GET /auth/config` 提供。复杂模式允许的特殊字符集为 `!@#$%^&*()_+-=[]{}|;:,.<>?`；不能只根据结构体 binding 的长度标签推导完整校验规则。

### POST /api/v1/auth/change-password

用途：修改密码。需登录。Handler: `internal/handler/auth.go`

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `old_password` | string | 是（`binding:"required"`） | 旧密码 |
| `new_password` | string | 是（`binding:"required"`） | 新密码（8–32 位，字母+数字；复杂模式另需大小写和特殊字符） |

响应：200 `{"success":true,"message":"Password changed successfully"}`

```bash
curl -X POST $BASE/api/v1/auth/change-password -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"old_password":"old","new_password":"NewPass123!"}'
```

修改密码必须提供正确的旧密码，新密码不能与旧密码相同。成功后撤销全部会话，需要重新登录。默认策略 8–32 位、字母和数字；复杂模式要求大小写字母、数字和特殊字符。错误详情可为 `invalid_old_password`、`password_policy`、`same_password`，均返回 400。

### POST /api/v1/me/invitations/accept-by-token

需登录，仅操作当前用户，无空间的新用户也可调用。请求 `{"token":"<invite-token>"}`；有效共享邀请使当前用户加入对应空间。无效、过期、撤销的链接返回 410；空 token 返回 400。成功响应为 `{success:true,data:{membership:{tenant_id,role,status,joined_at},tenant_name}}`，前端据此切换空间。

```bash
curl -X POST "$BASE/api/v1/me/invitations/accept-by-token" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"token":"<invite-token>"}'
```

## 我的邀请（/api/v1/me/invitations）

服务层保证“仅被邀请人可接受/拒绝”；无角色下限（无空间的新用户也可用）。Handler: `internal/handler/tenant_invitation.go`

### GET /api/v1/me/invitations

用途：列出发给我的邀请。

| 查询参数 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `include_terminal` | bool | 否 | `true` 时包含已完结的邀请 |

响应：200 `{"success":true,"data":{"invitations":[TenantInvitationResponse],"total":N}}`

```bash
curl $BASE/api/v1/me/invitations -H "Authorization: Bearer $TOKEN"
```

### GET /api/v1/me/invitations/pending-count

用途：待处理邀请计数（轻量轮询）。

响应：200 `{"success":true,"data":{"pending_count":N}}`

```bash
curl $BASE/api/v1/me/invitations/pending-count -H "Authorization: Bearer $TOKEN"
```

### POST /api/v1/me/invitations/:inv_id/accept

用途：接受邀请，写入成员关系。路径参数：`inv_id` 邀请 ID。无请求体。

响应：200 `{"success":true,"data":{"membership":{"tenant_id","role","status","joined_at"}}}`

```bash
curl -X POST $BASE/api/v1/me/invitations/12/accept -H "Authorization: Bearer $TOKEN"
```

### POST /api/v1/me/invitations/:inv_id/decline

用途：拒绝邀请。路径参数：`inv_id`。无请求体。

响应：200 `{"success":true}`

```bash
curl -X POST $BASE/api/v1/me/invitations/12/decline -H "Authorization: Bearer $TOKEN"
```

## 实现参考

路由注册：`internal/router/routes_auth_tenant.go` 的 `RegisterAuthRoutes` 与 `RegisterMyInvitationRoutes`。Handler：`internal/handler/auth.go`、`internal/handler/auth_register_by_invite.go`、`internal/handler/tenant_invitation.go`。
