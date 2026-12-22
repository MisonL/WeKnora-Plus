# 会话凭据迁至 HttpOnly cookie 与 SPA CSP（script-src）

- 状态：implemented（随 r42 发布）
- 日期：2026-12-17
- 关联：待办 #4；CHANGELOG [Unreleased] Known Issues（localStorage token / 无 script-src）

## 背景

access / refresh token 存 localStorage（`weknora_token` / `weknora_refresh_token`），
任何 DOM XSS 都能直接读走 24h / 7d 的长期凭据；SPA 的 CSP 只有
`frame-ancestors 'self'; object-src 'none'; base-uri 'self'`，没有 `script-src`。

## 目标

- 浏览器主站会话的 access / refresh token 只存在于 `HttpOnly; Secure; SameSite=Lax`
  cookie，页面脚本（含 XSS）读不到 `document.cookie` / `localStorage` 里的凭据。
- CLI / SDK / API key 的 Bearer 流程保持不变。
- 桌面 Lite（Wails 自定义协议不支持 cookie）与 embed 各自走自己的凭据通道，回归通过。
- SPA CSP 增加 `script-src 'self'`，前端功能（SSE、上传、PDF/预览、MCP 页）无回归。

## 客户端矩阵

| 客户端 | 凭据载体 | 说明 |
| --- | --- | --- |
| 主站 SPA（含 nginx 同源 /api） | HttpOnly cookie | 不再读写 localStorage token |
| Embed 页 | `Authorization: Embed <publish token>` | 与用户会话无关，不受影响；回归确认 |
| 桌面 Lite（Wails） | 内存 Bearer + 每次启动 auto-setup | `wails://`（macOS/Linux）自定义协议不支持 cookie；Windows `http://wails.localhost` 有 cookie 但统一按内存 Bearer 走。令牌只放 JS 内存，不落 localStorage |
| CLI / SDK / 脚本 | `Authorization: Bearer` | 登录 / 刷新响应仍返回 token 字段（不带 cookie 传输标记时） |

## 后端设计

- cookie：
  - `weknora_access_token`：`Path=/`，`HttpOnly`，`SameSite=Lax`，`Secure` 由
    `secutils.TrustedProxyHTTPS` 决定（HTTPS 或受信代理的 `X-Forwarded-Proto: https`），
    host-only（不设 Domain），`Max-Age=86400`（与 JWT 一致）。
  - `weknora_refresh_token`：`Path=/api/v1/auth`，其余同上，`Max-Age=604800`。
- 请求头 `X-WeKnora-Session-Transport`（第 9 轮起两端都带）：主站前端统一发
  `cookie`，桌面 shell 发 `bearer`，嵌入渠道不发。服务端在签发令牌的接口上按
  `sessioncookie.ShouldWithholdTokens` 裁剪响应 body 里的 `token` /
  `refresh_token`：
  - 声明 `cookie` → 一律裁剪，只写 cookie；
  - 声明 `bearer` → 不裁剪，且**不写 cookie、不读 cookie**（`sessioncookie.Set`
    跳过，`cookieValue` 对该请求一律返回空）。Windows 桌面 WebView 跑在
    `http://wails.localhost`——一个带真实 cookie jar 的 HTTP origin，若登录响应
    写了 cookie，下一次 refresh 会带着 cookie 来、又被 cookie 存在性裁剪规则剥掉
    body 令牌，桌面就持有死掉的 refresh 对。声明 bearer 之所以安全：该请求在任何
    位置都不再用 cookie 认证（中间件、refresh/switch-tenant/validate/session 探测
    的 cookie 回退全部失效），响应也不种 cookie，页面脚本伪造它得不到原本拿不到的
    东西（密码登录仍需密码，refresh 仍需 body refresh token）。
  - **URL 可见凭据例外**：OIDC handoff（`#oidc_result` 片段）、CAS ticket
    （`#cas_jwt` 片段）、邀请 token（分享链接 query）都是页面脚本能读到的值，对这些
    签发端点伪造 bearer 声明就等于绕过 HttpOnly。因此 `/auth/oidc/exchange`、
    `/auth/cas/exchange`、`/auth/register-by-invite` 的 body 令牌交付需独立证明：
    `X-WeKnora-Desktop-Token` 与桌面宿主注入的 `liteSetupToken` 常数时间相等
    （web 部署该值为空，永远无法通过；桌面前端经 `GetAutoSetupToken()` 附加该头）。
    浏览器来源（带 Origin/Referer）未持证明时一律降级为 cookie 交付
    （`sessioncookie.SetForced` 无视 bearer 声明强制种 HttpOnly cookie，body 裁剪）；
    无 Origin/Referer 的非浏览器客户端保持 body 契约。这些端点的同源门禁同样要认得
    桌面页面源：macOS/Linux 的 WebView 发 `Origin: wails://wails.localhost`，代理保留
    `Host: wails.localhost`，只按 http/https 规范化会在交付令牌之前直接 403。
  - 无声明但携带会话 cookie → 仍裁剪（省略头的「伪桌面」伪装无效）；
  - 无声明无 cookie（CLI / SDK）→ 保持 body 原样，cookie 照写（历史行为）。
- 会话代围栏（第 7 轮起）：
  - JWT 增加 `generation` 声明（铸造时的 `users.sessions_generation`），
    access 与 refresh 都带。
  - `/auth/logout` 的服务端吊销按所呈令牌的代围栏：用
    `RevokeTokensByUserIDIfGeneration(presented.Generation)`——仅当账号仍处于
    该代时才推进代并吊销全部会话。晚到的旧登出（其代已被接管登录推进）
    变成 no-op，不再撤销新会话。服务层 `Logout` 返回 `(revoked bool, err)`：
    handler 只在实际吊销发生时停止候选循环——围栏 no-op 不算实吊销，继续尝试下
    一个候选（如仍存活的 refresh cookie），避免「第一张 cookie 是旧代、第二张
    还活着」的登出被静默跳过。无法解析的垃圾令牌视为「无可吊销」，不算失败。
    没有 `generation` 声明的旧令牌（迁移 000144 之前铸造）按**其持久化令牌行的**
    generation 围栏（`tokenRepo.GetTokenByValue` 复读），不按 0——按 0 会让
    已经推进过代的账号的合法旧令牌变成静默 no-op、登出报成功却什么也没吊销；
    行不存在的旧令牌按无效令牌处理（与校验拒绝一致）。
  - 铸造收口复读（fail-closed）：所有铸造路径（密码登录、OIDC、CAS、邀请注册、
    SwitchTenant、auto-setup、refresh 轮换）都经过 `generateTokensForTenant`，
    插入两行后在**那里**统一复读 `GetUserByID` 比对 `SessionsGeneration` 与铸造
    时的值——变化或读取失败则撤销刚铸的令牌对并让铸造失败。此前只有 Login 有
    这一步，其他路径会在并发批量吊销（改密/禁用/登出）抢先提交时返回一个校验
    即拒的死令牌对。RefreshToken 自己的复用标记与代检查保持不变。
  - 接管登录（前端在登录开始时观察到过期 `ending:`，即崩溃恢复路径）携带请求头
    `X-WeKnora-Session-Takeover: takeover`（`/auth/login`、`/auth/register-by-invite`、
    `/auth/cas/exchange`、`/auth/oidc/exchange`）。服务端在铸造前先推进会话代
    （吊销旧家族），新令牌对携带推进后的代；任何旧代令牌（含仍可能在途的旧登出）
    从此都被校验拒绝。旧登出的围栏吊销与这次推进是同一段逻辑的两面：要么推进
    已发生（旧登出 no-op），要么旧登出先到（新登录尚未开始）。铸造失败的 bump
    会让登录整体失败（fail-closed），不会铸出可被旧登出撤销的令牌对。
- `Auth` 中间件：Bearer 优先；无效/缺失时尝试 access cookie；再退 X-API-Key。
  cookie 认证成功的请求在上下文标记 `types.AuthTransportFromContext == "cookie"`。
  cookie 认证的非安全方法（非 GET/HEAD/OPTIONS）调用 `sessioncookie.SameOriginRequest`
  校验同源：`Origin`（缺失时 `Referer`）与请求方案+主机一致，按 URL 规范化（大小写、
  尾点、默认端口 80/443），缺失两种头时拒绝；不匹配返回 403（SameSite=Lax 之外的第二道
  CSRF 防线）。桌面 Lite（macOS/Linux）的页面源是自定义协议 `wails://wails.localhost`，
  桌面 API 代理在其余路由保留 `Host: wails.localhost`；仅当请求 Host 为 `wails.localhost`
  且 Origin/Referer 恰为 `wails://wails.localhost`（无端口）时放行，其他 scheme、其他
  host 或带端口一律拒绝。`/auth/logout`、`/auth/refresh` 在 handler 中对
  cookie 分支做同样校验；`/auth/oidc/exchange` 用 `SameOriginOrNonBrowser`：带
  Origin/Referer 的浏览器来源必须同源（跨源 403），两种头都没有的非浏览器客户端放行
  （它与 body 令牌契约一致）。
- `/auth/refresh`：body 带 `refreshToken` → 旧 Bearer 流程（返回 token 字段，供 CLI/桌面）；
  body 不带时读 refresh cookie → 轮换并重写 cookie，响应**不含** token 字段。
  cookie 路径同样校验同源（跨源 POST 403）。失败时**不**清 cookie：两个标签页并发
  携同一 refresh cookie 时，失败方（令牌已被轮换判为重放）的过期 Set-Cookie 会删掉
  成功方刚写入的新 cookie；失效 cookie 由前端失败路径调用 `/auth/logout` 清理。
- `/auth/login`、`/auth/register-by-invite`、`/auth/auto-setup`、`/auth/switch-tenant`：
  成功时都写 cookie；带 cookie 传输标记时裁剪 body token。
  `switch-tenant` 另外：cookie 传输时未传 `refresh_token` 则用 refresh cookie 吊销旧会话。
- `/auth/oidc/callback`：回调在 IdP 导航里执行，不参与 SPA 的跨标签页会话锁，因此不在回调
  里直接写会话 cookie。它把令牌对暂存在一次性 handoff 存储（2 分钟 TTL；有共享
  Redis 时用 `SET` + `GETDEL`，多副本部署可跨实例兑换；无 Redis 时退回进程内 map），
  `#oidc_result` payload 只带 `handoff` id + user/tenant/memberships/is_new_user（不含 token）。
  内存 store 的 `put`/`peek`/`take` 均返回独立副本：takeover 分支会改写兑换到的
  response 里的令牌对，共享指针会让并发 peek 观察到写入（数据竞争）。
  前端在会话锁内调用 `POST /auth/oidc/exchange`（no-auth，单次、校验同源）兑换并写 cookie，
  重复兑换返回 401。兑换交付前校验暂存令牌对仍然有效（`ValidateToken`）——回调与
  兑换之间提交的批量吊销（登出/改密/禁用）会令暂存对失效：确定性拒绝
  （`service.ErrSessionRejected`：吊销/代落后/禁用/畸形/行不存在/用户不存在）消费
  handoff 并返回 401 让用户重走登录；消耗 handoff 时发生存储错误返回 503（不把
  「没有消费成功」报成「handoff 无效」）；基础设施失败（库读不可用）返回 503 且
  **保留** handoff（先 `peek` 后校验、通过后才 `take`）以便 TTL 内重试。带 takeover
  头的兑换先消费 handoff 再 bump+重铸（避免并发兑换二次 bump）；用户不存在（确定性）
  清 cookie 并返回 401；账号已禁用时在 bump 前返回 401，不铸造。
  `ValidateToken` 对令牌行不存在返回 `rejectedSession(fmt.Errorf("look up token: %w", err))`、
  对用户不存在返回 `rejectedSession(err)`：`errors.Is` 同时命中 `ErrSessionRejected` 与
  原始 sentinel（`apprepo.ErrTokenNotFound` / `ErrUserNotFound`），原错误文案保留，
  基础设施错误不带拒绝分类。
  `generateTokensForTenant` 对所有路径统一拒绝禁用账号（禁用会在同一事务
  推进代，若仍为禁用账号铸造，令牌会带着推进后的代在账号重新启用后重新生效）。
  body 令牌按传输声明与原生证明交付：桌面 shell（bearer + 有效
  `X-WeKnora-Desktop-Token`）在 body 交付；其余请求（含伪造 bearer 的浏览器来源）
  强制写 HttpOnly cookie 并裁剪 body——handoff id 在 URL 片段里，页面脚本读得到。
- `/auth/cas/exchange`、`/auth/register-by-invite`：同上，浏览器来源只写 cookie；
  body 令牌仅桌面证明或非浏览器客户端可见（CAS ticket / 邀请 token 都是 URL 可见凭据）。
- `/auth/logout`：移入 no-auth 列表，处理器自行从 Bearer / access cookie / refresh
  cookie 取签名有效的 token 吊销该用户全部会话，并总是清除两个 cookie（access 过期时
  也能登出）。携带 cookie 时校验同源（跨源 POST 403，防止同站跨源页面强制登出）；
  Bearer 请求（CLI/桌面，无 cookie）保持原行为。全部候选的吊销都因后端故障失败时
  返回 503（cookie 仍被清除）：200 会让前端把共享标记落定为 `ended:`，而服务端
  会话实际仍有效；503 让前端保持「结局未知」的保守状态。仅含垃圾令牌（无效签名）
  的登出仍是幂等的 200。
- 新增 `GET /api/v1/auth/session`（no-auth）：返回
  `{success, authenticated, refreshable}`，用于前端启动/登录页探测而不触发 401 刷新。
- `GET /auth/validate`：无 Authorization 头时回退 access cookie / 已认证上下文。

## 前端设计

- `utils/authSession.ts`：内存令牌持有（仅桌面 shell 生效；`isDesktopShell()` 以
  Wails 绑定 `window.go.main.App.GetAutoSetupToken` 判定）。主站永不把 token 放进 JS。
  判定在模块加载时快照一次：页面里后注入的伪造 `window.go` 不能把主站翻转成「桌面
  模式」（否则裁剪 body token 的前提被绕过）；测试用 `resetDesktopShellDetectionForTests()`
  重置快照。
- `utils/request.ts`：不再读 localStorage token；内存 token 存在时加 `Authorization`；
  非嵌入请求统一加 `X-WeKnora-Session-Transport`——主站发 `cookie`，桌面 shell 发
  `bearer`（原因见后端设计）；401 刷新后 token 为空时不带 Authorization 重放。
- `utils/authSessionCoordination.ts`：所有会写/清会话 cookie 的操作（登录、注册、
  CAS 兑换、OIDC handoff 兑换、refresh、logout）共用一把跨标签页 Web Lock
  （`navigator.locks`，锁覆盖“请求发送→Set-Cookie 已应用”整段；持锁时整个
  读-判定-提交序列对其他标签页原子）。非敏感共享标记
  `weknora_auth_session_marker`（不含 token）携带相位与会话代：
  `active:<代>:<随机>`（会话已在第 <代> 建立）、`ending:<时间戳>:<代>:<操作id>`
  （登出请求已发出、结果未知；无代时写旧式二段 `ending:<时间戳>:<操作id>`）、
  `ended:<代>:<随机>`（第 <代> 会话的登出已落定）。解析端接受三种 `ending:`
  形状：二段 legacy；三段且时间戳与 `代` 都是安全整数、操作 id 非空；以及
  pre-v3 bundle 在无代时写出的三段空代形态 `ending:<时间戳>::<操作id>`（按无代
  legacy 处理，混合版本窗口里旧页面写的标记仍然可见：新鲜时阻挡登录、过期时
  携带 takeover）。其余（四段、非数字代、空操作 id、空时间戳）一律视为「未知」：
  不授权接管、不落定、不阻塞登录；扫描外来 claim 时未知值的 claim 会被顺带清除
  （不会因此产生接管或拒绝）。
  - 会话代让结束事件可归属：`ended:1` 对持有代 2 会话的标签页是「别人的旧会话
    结束了」，不得把它签退；`active:2` 对持有代 1 的标签页触发 replaced 通知
    （见下）。代只在建立会话时推进（replace 写入或 `activateSession` 采纳），
    其他标签页建立新会话时本页不采纳其代——本页迟到的本地收尾因此能确定性地
    认出「更新的会话不是我的」。
  - `ending:` 相位让「登出在途、结果未知」可被跨标签页观测：排队中的旧 refresh
    看到它就放弃发送，登录请求若与它重叠则保守拒绝（见下）。写 `ending:` 的
    标签页若崩溃，该相位在超过 `LOGOUT_SETTLE_TIMEOUT_MS`（30 秒，与 axios
    请求超时一致）后视为已落定——但该判定只在登录**开始时**评估一次并保存，
    完成时绝不重算，时钟跳变无法把开始时新鲜的 `ending:` 伪造成已落定。
  - 登录/注册/兑换（replace 类）与登出并发时采取保守拒绝，不向服务端发探测
    请求（探测在登出请求落地前就会被应答，判断不出先后顺序）：replace 在请求
    开始时记录共享标记并计算 `settledAtStart`；若开始时标记就是**新鲜**的
    `ending:`（年龄 < 30 秒），在发送任何请求**之前**就抛 `AuthSessionChangedError`
    ——不向服务端送出一个注定作废的签发请求。其余情况响应成功后要求「标记与
    开始时完全一致且开始时已落定」才放行（故意的重新登录），否则——观察到任意
    `ending:`、或标记与开始时不同——抛 `AuthSessionChangedError` 并保留结束
    相位，重试发生在登出落定之后、天然排在其后。localStorage 没有原子
    compare-and-swap：无 Web Locks 的环境下，读取与提交之间另一标签页写入的
    结束相位会以 `storage` 事件形式补达（`foreignEndSignal`），提交前一并
    检查；服务端 Login 的会话代 fail-closed 重读是最终防线。
  - 接管过期 `ending:` 的登录（崩溃恢复）在 `withSessionMutation('replace')` 的
    send 回调里带上 `takeover: true` 事实，API 层据此加
    `X-WeKnora-Session-Takeover: takeover` 头，请服务端在铸造前推进会话代
    （见后端设计）。`ended:`（已落定）的重新登录不带该头——旧登出已完成，
    无需围栏。
  - 登出的落定按操作归属：`withSessionMutation('logout')` 生成操作 token，
    成功后仅当标记仍是**自己的** `ending:` 才写 `ended:`——落定前另一标签页
    已登录新会话时，旧登出的收尾不得覆盖它。登出请求失败（网络错误/超时）
    时结果未知，**不落定**：`ending:` 保持未落定 30 秒后才允许新登录接管，
    期间本页与全部标签页停止刷新、不 hydrate。
  - `settleLocalLogout()`（store 登出收尾、refresh 失败清理共用）：仅当标记
    是本页可主张的会话（代 ≤ 本页所建，或无代的旧格式）才写 `ended:`；标记
    已是别的标签页建立的更新会话时只做本页清理。双登出并发时，先完成者的
    落定不会覆盖仍在途的另一登出的 `ending:`。
  - `onSessionEnded()`：本标签页监听共享标记的结束（本页 `markSessionEnding()`
    /落定，或别的标签页写入结束相位触发的 `storage` 事件）。`storage` 事件
    只有当前值仍等于事件值时才处理，且带代的 `ended:` 若代序严格小于本页会话
    代则忽略——陈旧事件不能把本页（或更新的会话）签退掉。
  - `onSessionReplaced()`：另一标签页建立**更新会话**（`active:` 且代更大）时
    通知。store 的订阅者清空本地 user/tenant 快照并置 loggedOut——共享
    cookie jar 已归新会话所有，本页要么重登、要么退到登录页，不静默切换身份；
    `applyAuthMeResponse()` 在落库前同样检查「更新的会话已存在」，拒绝把迟到
    的 /auth/me 写回。
  - `utils/authRefresh.ts`：会话代际 + 内存
    令牌（桌面）或 cookie（主站）；刷新请求无内存 refresh token 时发空 body；刷新成功
    无 token 时返回空串；失败（429 除外）清本地凭据并跳登录。新增
    `migrateLegacySession()`：发现旧 `weknora_refresh_token` 时在跨标签页刷新锁内调用一次
    `/auth/refresh`（带 cookie 传输标记），把旧 localStorage 会话平滑升级成 cookie 会话。
    旧 key 在锁内读取：两个标签页都看到旧 key 时，后一个必须发现它已被前一个轮换掉，
    否则同一个旧 refresh token 会被提交两次、被服务端判成重放并撤销该用户全部会话。
    成功或确定性 4xx（429 除外）时在释放锁前清掉旧 key。网络错误 / 5xx 同样清掉：
    轮换可能已在服务端完成而响应丢失，下一次加载重放旧 token 会命中重放检测、
    撤销该用户全部会话——丢失一次响应只代价一次登录，重放代价全部会话。只有 429
    （服务端在处理前就拒绝）与「根本没发出请求」（无 Web Locks、锁内异常）保留旧 key。
- `stores/auth.ts`：`token` / `refreshToken` 只存内存；新增 `sessionActive` 标记，
  `isLoggedIn = !!user && (sessionActive || !!token)`；`logout()` 清理 legacy localStorage token 与内存
  令牌并设置本地 `loggedOut` 标记（该标记存在时守卫不再 hydrate，避免登出后又被 cookie
  送回来）；所有登出入口先调用 `/auth/logout` 再本地清理。
  跨标签页登出：订阅共享标记的结束通知，别的标签页登出后本标签页同步清空登录态
  （否则路由守卫会放行一条服务端已撤销的会话）；`applyAuthMeResponse` 在写入用户信息前
  先看共享标记，已经 `ended:` 就不建立登录态——登出前发出、登出后才返回的 `/auth/me`
  不能把 user/tenant 写回来。
- `router/index.ts`：守卫的 `hydrateSessionFromToken` 改为：迁移旧会话 → `/auth/session`
  探测 → 已认证则 `/auth/me`；未认证但 `refreshable` 则走一次 cookie 刷新再 `/auth/me`。
  登录页在无 pending OIDC/CAS hash、无 invite token 时同样尝试 hydrate 并跳转。
- `App.vue` OIDC 持久化、`Login.vue` 登录/CAS 持久化：不再要求响应带 token；有 token
  （桌面）才写内存。`refreshFromAuthMe()` 返回 false（会话未建立）时两条路径都视为
  登录失败并抛错提示重新登录，不再静默继续；App.vue 的 OIDC 收尾按「会话已结束/
  被替换」与「档案拉取瞬时失败」区分：前者才做本地登出，瞬时失败保留服务端会话
  供用户重试。这两条收尾错误与 OIDC 失败兜底提示都走 i18n（`error.oidcSessionEnded`
  / `error.oidcUserInfoFailed` / `error.oidcLoginFailed`，六语言齐全），不再硬编码英文。Login.vue 的 CAS 分支对 `exchangeCASJWT` 与 `persistLoginResponse`
  都做 catch：应用会话失败时提示错误并继续加载认证配置/邀请流程，不再留下
  unhandled rejection 并静默跳过后半段 onMounted。
- `api/chat/streame.ts`、`protectedFileAccess.ts`、`useConfigSkillInstallProgress.ts`、
  `SkillInstallTimeline.vue`、`api/initialization/index.ts`：去掉 localStorage token，
  改为内存 token 可选附加；cookie 模式下同源 fetch 自动带 cookie。
- `main.ts`：移除启动时用 localStorage token 判定登录的引导块，会话恢复统一由路由守卫
  `hydrateSession` 完成。

## CSP

- `frontend/index.html` 的内联 `<script>` 全部外置到 `public/theme-init.js`、
  `public/lite-path-restore.js`、`public/theme-app-bg.js`，保留执行顺序；
  `frontend/embed.html` 的主题脚本外置为 `public/embed-theme-init.js`。
- nginx `/`、`/reset-password`、`/verify-email` 与后端 `static.go` 的 SPA CSP 统一为：
  `script-src 'self' 'wasm-unsafe-eval'; frame-ancestors 'self'; object-src 'none'; base-uri 'self'`。
  `'wasm-unsafe-eval'` 仅允许 WebAssembly 编译（pdf.js 的 jbig2/openjpeg/qcms），
  不允许 inline/eval 脚本。
- embed 页 CSP：保留 per-channel `frame-ancestors` 允许列表，并叠加同一份
  `script-src 'self' 'wasm-unsafe-eval'; object-src 'none'; base-uri 'self'`；
  `embed.html` 的主题内联脚本外置为 `public/embed-theme-init.js`。
- Mermaid 渲染框（`components/mermaid-file`）：srcdoc iframe 继承父页面 CSP，
  内联 nonce 脚本被父级 `script-src 'self'` 拦截（真实浏览器实测）。`frameDocument.ts`
  改为用同源 `<script src>` 引入打包产物（`mermaid.min.js?url&no-inline` 与
  `render.js?url&no-inline`），脚本标签各带一次性随机 nonce，框内 meta CSP 为
  `default-src 'none'; script-src 'nonce-<随机>'; style-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'`
  （父级 `script-src 'self'` 与框内 nonce 双策略交集放行这两条同源脚本）；
  图文本仍只经 MessagePort 传入，frame 保持 `sandbox="allow-scripts"` 不透明源。
  真实浏览器在 SPA CSP 头下验证外部 nonce 脚本执行并产出 SVG。
- `api/auth/index.ts`：OIDC 兑换、CAS 兑换、邀请注册请求在桌面 shell 附加
  `X-WeKnora-Desktop-Token`（`GetAutoSetupToken()`），主站不带。

## 验收

- 模拟 XSS：`document.cookie` 与 `localStorage` 均读不到任何 access/refresh token。
- 主站登录 / 刷新（含 401 自动刷新）/ 登出、OIDC、CAS 回归通过。
- 桌面 Lite 冷启动 auto-setup、刷新页面、401 刷新、登出回归通过；localStorage 无 token。
- embed 聊天与文件代理回归通过。
- CSP 生效后控制台无 CSP violation；SSE、上传、PDF/文档预览、MCP 页正常。

## 已知边界

- 桌面 Lite 的 access token 在 JS 内存中（Bearer 协议所限），但每次页面加载都可用
  原生能力重新换取，不落盘；XSS 仍可读到并复制该 Bearer 令牌，在过期或被吊销前
  用于重放请求，内存存储只避免令牌落盘。
- 旧 localStorage 会话迁移依赖旧 refresh token 仍有效；已过期/已吊销的旧会话直接
  失效并要求重新登录。
- 登录与登出并发时保守拒绝登录（不做服务端探测）：用户可能看到一次“登录后立即回到
  登录页”，重试即可——重试发生在登出落定之后，是故意的重新登录。这是正确性优先的
  取舍：误放行一次与登出重叠的登录，会让服务端在登出落地后撤销刚铸出的全部会话。
- 登出请求网络失败/超时时结果未知，`ending:` 30 秒内不落定：这期间重新登录会被
  拒绝（提示会话已变更），30 秒后按崩溃恢复路径放行。若旧登出实际已被服务端处理，
  这 30 秒内的会话本来就应被撤销；若未被处理，30 秒后的重登是正常登录。
- 有 Web Locks 时登录与登出在锁上串行：与登出重叠的登录会排队等锁，登出落定后作为
  故意的重新登录放行（服务端顺序也是登出→登录，铸出的会话有效）。无 Web Locks 时
  localStorage 没有原子 compare-and-swap：提交瞬间另一标签页写入的 `ending:` 可能
  被本次 `active:` 覆盖且其 storage 事件晚到。每次标记写入同时把**本次写入的那份值**
  镜像到本标签页专属的 claim 键（只由该页写、不会被别页覆盖；不做回读，回读共享
  标记可能把别页的值误记成自己的）；登录提交后扫描其他页的 claim，若发现本次登录
  窗口内写下的 `ending:`，恢复被覆盖的结束相位并保守拒绝。陈旧判定只用开始时保存的
  同一把 `since` 时钟（`since - stamp >= 30s`），不再二次读 `Date.now()`。服务端
  会话代 fail-closed 是最终防线。
- 崩溃恢复（接管过期 `ending:`）从 `ending:` 携带的会话代继续递增，不会把代重置回 1：
  持有高代的旧页能照常收到 replaced 事件，`settleLocalLogout` 也不会误写它的 `ended:`。
  旧格式二段式 `ending:<ts>:<token>`（无代）仍可被接管，代从 1 重新开始。
- App.vue 的 OIDC 回调身份同步走 store 受控路径（refreshFromAuthMe），与登录页
  相同，多一次 /auth/me 往返换取落库前的会话校验；OIDC 失败收尾只在「会话仍是本次
  建立的」时调用服务端登出——共享 cookie 已被另一标签页的新会话或结束相位接管时
  只做本地清理，避免按当前 cookie 撤销他人全部会话。
- OIDC handoff 兑换存储：有共享 Redis 时用 `SET` + `GETDEL`，多副本部署可跨实例
  兑换；无 Redis 的部署退回进程内 map，多副本间 handoff 不可兑换——这是部署边界
  （与 CAS replay 守卫一致），多副本部署必须配置共享 Redis。
- `ended:`（已落定）后的重新登录不做接管围栏：旧登出已完成，再推进会话代只会
  无谓地吊销并发会话；围栏只针对结果未知的 `ending:`。`/auth/oidc/exchange` 的
  兑换在 bump 后重新铸造令牌对（而非复用回调暂存的令牌），确保新 cookie 的代
  一定是 bump 后的代——暂存对铸造于 bump 前，复用会让围栏对它失效。
- Web Locks 只在安全上下文存在（HTTPS 或 localhost）：纯 HTTP 部署（例如默认
  `APP_SCHEME=http` 的内网 compose）可以正常登录，但 access cookie 过期（24h）
  或请求 401 后不会自动续期，浏览器会回到登录页；r41 及更早在该部署下用
  localStorage refresh token 续期。需要跨天保持登录的部署应提供 HTTPS 入口。
