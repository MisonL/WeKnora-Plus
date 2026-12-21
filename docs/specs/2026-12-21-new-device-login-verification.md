# 新设备首次登录二次验证（#17 阶段 3，Phase 1）

- 状态：implemented（Phase 1，随下一个版本发布）
- 日期：2026-12-21
- 关联：issue #17 第 3、4 项；#14（出站邮件）

## 目标

密码校验通过后，若登录来自本账号未信任的设备，不直接建立会话，先向账号邮箱发送一次性验证码，验证通过才签发会话，并把该设备记为信任设备。已信任设备与开关关闭时行为完全不变。

## 范围（Phase 1）

- 开关：系统设置 `auth.new_device_verification`（bool，默认关，env `AUTH_NEW_DEVICE_VERIFICATION`）。开启后要求出站邮件通道（`mail.enabled`）可用；邮件不可用时 **fail-closed**：密码登录直接返回 503 语义（不签发会话、不泄露账号状态以外信息），与注册验证码同一取舍。
- 预算：单条挑战 5 次比较、10 分钟有效；账号级再加两道窗口限额（1 小时窗口）：最多发起 10 条挑战、最多消耗 20 次比较。重新登录会用新挑战替换旧的，但账号级计数不会因此清零——这是防止“持密码者反复重登重置 5 次上限”的关键。过期行的清理推迟一个窗口（`expires_at < now - 1h` 才删），否则 10 分钟后清理会把账号级计数一起抹掉。预算耗尽返回 429（`Retry-After: 3600`），与“邮件不可用”的 503 区分。
- 设备标识：服务端下发长期 cookie `weknora_login_device`（HttpOnly、SameSite=Lax、Secure 随代理、1 年），值为 32 字节随机 hex；服务端只按 `sha256(value)` 存储，不落明文。用户清 cookie 等同于新设备。
- 信任记录：`trusted_login_devices(user_id, device_hash)` 唯一；验证码通过后写入。管理员撤销设备（Phase 2 UI/API）不在本期。
- 挑战：`login_verification_challenges(user_id, device_hash)` 的“每对 (用户, 设备) 至多一条可兑换”由**部分唯一索引** `uq_login_verification_challenges_live` 保证（单独放在迁移 000153/000068，已跑过 000152/000067 的库也能补建；建索引前先把同对的多条活行 retire 去重）；`ReplaceChallenge` 在一个事务里 retire 旧行并写入新行；6 位数字、10 分钟有效、最多 5 次比较。
- 入口：只作用于密码登录（`POST /auth/login`）。OIDC/CAS/auto-setup/邀请注册登录路径不经过该检查（Phase 2 再评估），文档与开关说明中写明。
- 前端：登录页收到 `device_verification_required` 后整体切换到验证码面板（不叠在密码表单上，避免挑战期间重复提交），提交 `POST /auth/login/verify` 完成登录；可返回密码登录或切到注册页，两端都会清掉挑战状态。提示里的邮箱做星号遮蔽。
- 设置页：`auth.new_device_verification` 归入「访问与注册」分组，属高影响项；六个语言的标签与说明均已补齐。

## 接口

- `POST /auth/login`：原有字段不变。需要二次验证时返回 `200 {"success":true,"device_verification_required":true,"challenge_id":"…"}`，不写会话 cookie、不返回令牌；不需要时行为与现在一致。
- `POST /auth/login/verify`：`{"challenge_id","code"}`；成功返回与登录相同形状（cookie 传输时令牌不放 body），失败统一 400「验证码无效或已过期」，多次失败同样文案。请求缺少有效的设备 cookie 时直接 400，不消耗挑战次数；验证成功时沿用登录的会话接管（`X-WeKnora-Session-Takeover`）语义。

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
- 邀请注册的自动登录不经过本检查（只覆盖密码登录），与 OIDC/CAS 一致。
- 设备闸门返回的 `success:true` 会被前端会话协作层记为一次会话替换，因此随后的 verify 一般不再携带 takeover 标记；只有“旧 logout 的 ending 标记已超过 30 秒”才会进入该路径，协作层已判定原页面不可能仍在等待响应，风险可接受，Phase 2 再复核。

## 验证

- 服务（`internal/application/service/login_verification_test.go`）：关闭开关不产生任何副作用；已信任设备只刷新 last_seen 不发信；新设备创建挑战并发送密封验证码；邮件不可用/设置读取失败时 fail-closed；入队失败烧掉已建挑战；正确验证码消费并信任设备；错误码计数并在第 5 次后烧毁；设备不匹配、过期、未知 challenge、超长输入一律拒绝。
- 仓储（`internal/application/repository/login_verification_postgres_test.go`，需 `WEKNORA_REPOSITORY_TEST_POSTGRES_DSN`）：并发下尝试上限不被突破、验证码只能消费一次、信任幂等且按账号隔离、Retire 只烧有效挑战。已在本机 PostgreSQL 16 上实跑通过。
- 账号级预算：服务测试覆盖“4 条挑战各错 5 次后拒绝再发挑战”和“10 条挑战后拒绝第 11 条”；已信任设备在邮件关闭时仍放行；另有一条测试让时钟越过每条挑战的 10 分钟过期时间，断言清理不会把仍在一小时窗口内的比较抹掉（对旧清理逻辑做过变异验证，旧逻辑下该测试变红）。
- 迁移语义：PostgreSQL 与 SQLite 各有一条种子数据测试——先造同一 (账号, 设备) 的两条活挑战，再执行 000153/000068，断言只剩最新一条、其他账号不受影响、索引拒绝第二条。
- Handler（`internal/handler/login_device_test.go`）：关闭开关行为不变且不下发设备 cookie；开启且新设备返回挑战、不写会话 cookie，且吊销此前 mint 的令牌对；不可用时 503 且同样吊销；验证成功签发会话；错误码与缺设备 cookie 400 且不签发会话；会话接管在门禁通过后才重签。
- 迁移：SQLite 版本号 66→67，`internal/database` 版本化 schema 测试通过；versioned 迁移 000152 已在真实 PG 上建表验证。
- 前端：`vue-tsc` 通过；`localeKeyAudit`（六语言）与 `systemSettingsSections`（新键归组唯一）通过；登录页验证码流程按组件交互走查。
- Swagger：重新生成 `docs/swagger.json` / `docs/swagger.yaml`，`go test ./docs/...` 通过。
