# 新设备首次登录二次验证（#17 阶段 3，Phase 1）

- 状态：implemented（Phase 1，随下一个版本发布）
- 日期：2026-12-21
- 关联：issue #17 第 3、4 项；#14（出站邮件）

## 目标

密码校验通过后，若登录来自本账号未信任的设备，不直接建立会话，先向账号邮箱发送一次性验证码，验证通过才签发会话，并把该设备记为信任设备。已信任设备与开关关闭时行为完全不变。

## 范围（Phase 1）

- 开关：系统设置 `auth.new_device_verification`（bool，默认关，env `AUTH_NEW_DEVICE_VERIFICATION`）。开启后要求出站邮件通道（`mail.enabled`）可用；邮件不可用时 **fail-closed**：密码登录直接返回 503 语义（不签发会话、不泄露账号状态以外信息），与注册验证码同一取舍。
- 设备标识：服务端下发长期 cookie `weknora_login_device`（HttpOnly、SameSite=Lax、Secure 随代理、1 年），值为 32 字节随机 hex；服务端只按 `sha256(value)` 存储，不落明文。用户清 cookie 等同于新设备。
- 信任记录：`trusted_login_devices(user_id, device_hash)` 唯一；验证码通过后写入。管理员撤销设备（Phase 2 UI/API）不在本期。
- 挑战：`login_verification_challenges(user_id, device_hash)` 每个 (用户, 设备) 只保留最新一条；6 位数字、10 分钟有效、最多 5 次比较；重复请求 retire 上一条并重新计限。
- 入口：只作用于密码登录（`POST /auth/login`）。OIDC/CAS/auto-setup/邀请注册登录路径不经过该检查（Phase 2 再评估），文档与开关说明中写明。
- 前端：登录页收到 `device_verification_required` 后整体切换到验证码面板（不叠在密码表单上，避免挑战期间重复提交），提交 `POST /auth/login/verify` 完成登录；可返回密码登录或切到注册页，两端都会清掉挑战状态。提示里的邮箱做星号遮蔽。
- 设置页：`auth.new_device_verification` 归入「访问与注册」分组，属高影响项；六个语言的标签与说明均已补齐。

## 接口

- `POST /auth/login`：原有字段不变。需要二次验证时返回 `200 {"success":true,"device_verification_required":true,"challenge_id":"…"}`，不写会话 cookie、不返回令牌；不需要时行为与现在一致。
- `POST /auth/login/verify`：`{"challenge_id","code"}`；成功返回与登录相同形状（cookie 传输时令牌不放 body），失败统一 400「验证码无效或已过期」，多次失败同样文案。请求缺少有效的设备 cookie 时直接 400，不消耗挑战次数；验证成功时沿用登录的会话接管（`X-WeKnora-Session-Takeover`）语义。

## 安全

- 验证码只存 `sha256(salt+code)`，常量时间比较；日志不记录验证码与邮箱明文（沿用既有脱敏）。
- 挑战与设备绑定：验证时必须同时提交发放挑战时的设备 cookie，防止把别人的验证码拿到自己设备上使用。
- 限速：`/auth/login` 与 `/auth/login/verify` 共用登录桶（30 次/分钟/IP）；挑战本身有 5 次/10 分钟的尝试上限。
- 防枚举：只有密码正确后才可能收到验证码提示，错误密码与未知邮箱行为不变。
- 开关打开但邮件不可用时 fail-closed，且开启动作本身不做“静默降级”。

## 已知边界

- 信任是永久的，直到用户清除 cookie 或管理员撤销（Phase 2）；不做定期重验。
- 设备指纹只用一个随机 cookie，不采集 UA/IP 指纹；清 cookie 或换浏览器即视为新设备。
- 撤销全部信任设备的能力（管理员/用户自助）为 Phase 2。
- 需要二次验证时，登录服务仍会先按原路径 mint 一对令牌（随后丢弃、绝不下发），因此 `auth_tokens` 会多一条未送达的会话记录，随过期自然消失；这样做是为了不动 `Login` 的既有鉴权路径。
- 挑战表与会话表目前都没有定期清理任务；行数随“新设备登录尝试”增长，量级与登录次数同阶，暂不构成容量问题，Phase 2 再评估 TTL 清理。

## 验证

- 服务（`internal/application/service/login_verification_test.go`）：关闭开关不产生任何副作用；已信任设备只刷新 last_seen 不发信；新设备创建挑战并发送密封验证码；邮件不可用/设置读取失败时 fail-closed；入队失败烧掉已建挑战；正确验证码消费并信任设备；错误码计数并在第 5 次后烧毁；设备不匹配、过期、未知 challenge、超长输入一律拒绝。
- 仓储（`internal/application/repository/login_verification_postgres_test.go`，需 `WEKNORA_REPOSITORY_TEST_POSTGRES_DSN`）：并发下尝试上限不被突破、验证码只能消费一次、信任幂等且按账号隔离、Retire 只烧有效挑战。已在本机 PostgreSQL 16 上实跑通过。
- Handler（`internal/handler/login_device_test.go`）：关闭开关行为不变且不下发设备 cookie；开启且新设备返回挑战、不写会话 cookie；不可用时 503；验证成功签发会话；错误码与缺设备 cookie 400 且不签发会话。
- 迁移：SQLite 版本号 66→67，`internal/database` 版本化 schema 测试通过；versioned 迁移 000152 已在真实 PG 上建表验证。
- 前端：`vue-tsc` 通过；`localeKeyAudit`（六语言）与 `systemSettingsSections`（新键归组唯一）通过；登录页验证码流程按组件交互走查。
- Swagger：重新生成 `docs/swagger.json` / `docs/swagger.yaml`，`go test ./docs/...` 通过。
