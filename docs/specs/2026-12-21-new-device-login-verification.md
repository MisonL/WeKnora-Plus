# 新设备首次登录二次验证（#17 阶段 3，Phase 1）

- 状态：implemented（Phase 1，随 r43 发布，2026-12-22）
- 日期：2026-12-21
- 关联：issue #17 第 3、4 项；#14（出站邮件）

## 目标

密码校验通过后，若登录来自本账号未信任的设备，不直接建立会话，先向账号邮箱发送一次性验证码，验证通过才签发会话，并把该设备记为信任设备。已信任设备与开关关闭时行为完全不变。

## 范围（Phase 1）

- 开关：系统设置 `auth.new_device_verification`（bool，默认关，env `AUTH_NEW_DEVICE_VERIFICATION`）。开启后要求出站邮件通道（`mail.enabled`）可用；邮件不可用时 **fail-closed**：密码登录直接返回 503 语义（不签发会话、不泄露账号状态以外信息），与注册验证码同一取舍。
- 预算：单条挑战 5 次比较、10 分钟有效；账号级再加两道窗口限额（1 小时窗口）：最多发起 10 条挑战、最多消耗 20 次比较。重新登录会用新挑战替换旧的，但账号级计数不会因此清零——这是防止“持密码者反复重登重置 5 次上限”的关键。过期行的清理推迟一个窗口（`expires_at < now - 1h` 才删），否则 10 分钟后清理会把账号级计数一起抹掉。预算耗尽返回 429（`Retry-After: 3600`），与“邮件不可用”的 503 区分。
- 设备标识：浏览器（未声明 bearer）由服务端下发长期 cookie `weknora_login_device`（HttpOnly、SameSite=Lax、Secure 随代理、1 年），值为 32 字节随机 hex；服务端只按 `sha256(value)` 存储，不落明文。用户清 cookie 等同于新设备。桌面壳声明 `X-WeKnora-Session-Transport: bearer` 时既不读也不种该 cookie（其 WebView 不持久化 cookie），登录响应在 body 里返回 `device_token`（同一随机值），验证时原样回传；非 bearer 传输的请求忽略 body 里的 `device_token`。CLI（`weknora auth login`）与 Go SDK（`Client.Login`）没有设备凭据，也无法完成验证码步骤——开关开启后它们无法登录，文档（CHANGELOG/UPGRADE/website-docs）已写明。
- 信任记录：`trusted_login_devices(user_id, device_hash)` 唯一；验证码通过后写入。管理员撤销设备（Phase 2 UI/API）不在本期。
- 挑战：`login_verification_challenges(user_id, device_hash)` 的“每对 (用户, 设备) 至多一条可兑换”由**部分唯一索引** `uq_login_verification_challenges_live` 保证（单独放在迁移 000153/000068，已跑过 000152/000067 的库也能补建；建索引前先把同对的多条活行 retire 去重）；`ReplaceChallenge` 在一个事务里 retire 旧行并写入新行；6 位数字、10 分钟有效、最多 5 次比较。
- 入口：只作用于密码登录（`POST /auth/login`），包括 Web、桌面壳与 CLI/SDK 的密码登录。OIDC/CAS/auto-setup/邀请注册登录路径不经过该检查（Phase 2 再评估），文档与开关说明中写明。
- 前端：登录页收到 `device_verification_required` 后整体切换到验证码面板（不叠在密码表单上，避免挑战期间重复提交），提交 `POST /auth/login/verify` 完成登录；可返回密码登录或切到注册页，两端都会清掉挑战状态。提示里的邮箱做星号遮蔽。
- 设置页：`auth.new_device_verification` 归入「访问与注册」分组，属高影响项；六个语言的标签与说明均已补齐。

## 接口

- `POST /auth/login`：原有字段不变。需要二次验证时返回 `200 {"success":true,"device_verification_required":true,"challenge_id":"…"}`，不写会话 cookie、不返回令牌；bearer 传输额外返回 `device_token`（cookie 传输不返回该字段）。不需要时行为与现在一致。
- `POST /auth/login/verify`：`{"challenge_id","code"}`，bearer 传输必须同时带 `device_token`；成功返回与登录相同形状（cookie 传输时令牌不放 body），失败统一 400「验证码无效或已过期」，多次失败同样文案。请求缺少有效的设备证明（cookie 传输的 cookie、bearer 传输的 `device_token`）时直接 400，不消耗挑战次数。与密码路径一样受邮箱验证门禁约束：`auth.require_email_verification` 开启且邮箱未验证时返回 403 `code=email_not_verified` 并吊销刚签发的令牌对，不写会话 cookie。验证成功时沿用登录的会话接管（`X-WeKnora-Session-Takeover`）语义。
- 服务层：`PrepareChallenge` 先读开关（关闭时直接返回不需要验证，不因依赖缺失报错）；`VerifyChallenge` 开头复查开关——关闭时按无效码处理，设置读取失败时 fail-closed 返回不可用；邮件可用性统一走 `MailService.Configured(ctx)`（开关 + 所选 transport 的完整配置校验）。

## 安全

- 验证码只存 `sha256(salt+code)`，常量时间比较；日志不记录验证码与邮箱明文（沿用既有脱敏）。
- 挑战与设备绑定：验证时必须同时提交发放挑战时的设备 cookie，防止把别人的验证码拿到自己设备上使用。
- 限速：`/auth/login` 与 `/auth/login/verify` 共用登录桶（30 次/分钟/IP）；挑战本身 5 次/10 分钟，账号级 20 次比较/小时 + 10 条挑战/小时。
- 已信任设备在开关开启、邮件不可用时仍可正常密码登录：只有需要发码的新设备才受邮件可用性与发放预算约束。
- 会话接管（`X-WeKnora-Session-Takeover`）只在所有门禁通过后才生效：门禁拦截的登录不会推进会话代次，避免仅凭密码就能把账号所有会话踢下线。
- 防枚举：只有密码正确后才可能收到验证码提示，错误密码与未知邮箱行为不变。
- 开关打开但邮件不可用时 fail-closed，且开启动作本身不做“静默降级”。

## 已知边界

- 信任是永久的，直到用户清除 cookie 或管理员撤销（Phase 2）；不做定期重验。
- 设备指纹只用一个随机 cookie，不采集 UA/IP 指纹；清 cookie 或换浏览器即视为新设备。
- 撤销全部信任设备的能力（管理员/用户自助）为 Phase 2。
- 需要二次验证时，登录服务仍会先按原路径 mint 一对令牌，但会在返回挑战前**主动吊销**这一对（用脱离请求取消的 5 秒上下文，客户端断开也能落库），不让它成为“签发但无人使用”的有效会话。代价是每次新设备登录多两条已吊销的 token 行；`auth_tokens` 目前没有生产清理任务，行会保留，Phase 2 一并处理。
- 过期的挑战在每次发放新挑战时顺带删除（保留一个窗口用于预算计数），账号级窗口预算让表的增长速度有上界。
- 账号级比较预算是“读-判-写”，并发 verify 可能短暂超出 20 次约等于在途请求数；单挑战 5 次的上限与 IP 限速仍在，实际可猜速率不受影响，接受该残留。
- verify 在 mint 会话前就已消费挑战并信任设备；若随后 mint 失败返回 503，同一验证码不能再用（400），但设备已被信任，用户重新用密码登录即可直接进入。前端提示保留面板并要求返回重登。
- 桌面壳（bearer）没有可持久保存的设备凭据：每次密码登录都使用新生成的 device id 并需要邮箱验证码，验证成功写入 `trusted_login_devices` 的记录不会被后续登录复用（会留下少量孤儿信任行），已建立的会话通过 refresh token 延续不受影响；Phase 2 再评估可复用的桌面设备凭据与清理。
- 邀请注册的自动登录不经过本检查（只覆盖密码登录），与 OIDC/CAS 一致。
- 设备闸门的响应带 `device_verification_required:true`，前端会话协作层（`withSessionMutation`）据此把它视为「尚未签发会话」，不写替换标记、也不通知其他标签页；verify 成功时才按真实登录处理。
- 演练测试头 `X-WeKnora-Mail-Test: 1` 无需鉴权即可给密码重置/邀请邮件主题加 `[TEST]` 前缀；不改变收件人、正文或任何限速，已写入 UPGRADE r43 说明，仅建议受控演练客户端使用。

## 验证

- 服务（`internal/application/service/login_verification_test.go`）：关闭开关不产生任何副作用，且开关关闭时不依赖 repo/mail 装配；已信任设备只刷新 last_seen 不发信；新设备创建挑战并发送密封验证码；邮件不可用（`MailService.Configured` 为假）/设置读取失败/依赖缺失时 fail-closed；入队失败烧掉已建挑战；正确验证码消费并信任设备；错误码计数并在第 5 次后烧毁；设备不匹配、过期、未知 challenge、超长输入一律拒绝；`VerifyChallenge` 在开关关闭后拒绝旧码、设置读取失败时 fail-closed（两处均做过变异验证：去掉复查逻辑对应测试变红）。
- 仓储（`internal/application/repository/login_verification_postgres_test.go`，需 `WEKNORA_REPOSITORY_TEST_POSTGRES_DSN`）：并发下尝试上限不被突破、验证码只能消费一次、信任幂等且按账号隔离、Retire 只烧有效挑战。已在本机 PostgreSQL 16 上实跑通过。
- 账号级预算：服务测试覆盖“4 条挑战各错 5 次后拒绝再发挑战”和“10 条挑战后拒绝第 11 条”；已信任设备在邮件关闭时仍放行；另有一条测试让时钟越过每条挑战的 10 分钟过期时间，断言清理不会把仍在一小时窗口内的比较抹掉（对旧清理逻辑做过变异验证，旧逻辑下该测试变红）。
- 迁移语义：PostgreSQL 与 SQLite 各有一条种子数据测试——先造同一 (账号, 设备) 的两条活挑战，再执行 000153/000068，断言只剩最新一条、其他账号不受影响、索引拒绝第二条。
- Handler（`internal/handler/login_device_test.go`）：关闭开关行为不变且不下发设备 cookie；开启且新设备返回挑战、不写会话 cookie，且吊销此前 mint 的令牌对；不可用时 503 且同样吊销；验证成功签发会话；错误码与缺设备 cookie/缺 `device_token`/畸形 cookie 均 400 且不消耗挑战次数、不签发会话；cookie 传输忽略 body 里的 `device_token`；bearer 传输在 body 收到 `device_token`、验证通过后令牌留在 body 且不种任何 cookie；验证后的邮箱未验证门禁 403 `email_not_verified` 并吊销令牌对，已验证则放行；会话接管在门禁通过后才重签。
- 服务（`user_login_verified_test.go`）：`LoginVerified` 正常签发并落库两条 token、禁用账号与未知用户拒绝、takeover 时代次 +1 且先做全量吊销。
- 邮件：`MailService.Configured` 覆盖启用、缺字段、未知 transport、非法端口、WeCom 缺凭据、密文无法解密；`verification_code` 邮件模板补齐六语种（zh-CN/zh-TW/en-US/ja-JP/ko-KR/ru-RU），渲染测试通过。
- 迁移：SQLite 版本号 66→68（000067/000068），`internal/database` 版本化 schema 测试通过；versioned 迁移 000152/000153 有 PG 种子测试（`WEKNORA_REPOSITORY_TEST_POSTGRES_DSN`，`TestLoginVerificationIndexMigrationRetiresDuplicateLiveRows`）覆盖 000153 去重与部分唯一索引，SQLite 侧 `internal/database` 的 `TestSQLiteLoginDeviceIndexMigrationRetiresDuplicates` 随常规测试执行。
- 前端：`vue-tsc` 通过；`localeKeyAudit`（六语言）与 `systemSettingsSections`（新键归组唯一）通过；`deviceVerification.test.ts` 覆盖 429 文案按 `Retry-After` 选择；`authRefresh.test.ts` 覆盖设备挑战不写会话替换标记；`Login.mobile.test.mjs` 覆盖验证码输入框 `type=tel` 且无 `inputmode`、安全区回退声明；登录页验证码流程按组件交互走查。
- Swagger：重新生成 `docs/swagger.json` / `docs/swagger.yaml`（`/auth/login` 与 `/auth/login/verify` 引用 `dto.AuthLoginResponse`，`/auth/config` 补齐 `mail_enabled`、`allowed_email_domains`，verify 增加 429/403），`go test ./docs/...` 通过。
