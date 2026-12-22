# 移动端与企微 H5 体验优化（#16 阶段 1）

- 关联：待办 #16；阶段 2 覆盖平台桌面壳的窄屏导航与列表页、浮层安全区与 edge-to-edge
- 状态：阶段 1 已实现，随 r43 发布（2026-12-22）
- 日期：2026-12-21（实现与验证更新：2026-12-22）

## 目标

让登录/注册、嵌入页（H5 会话）和全局浮层在手机浏览器与企微内置 WebView 中不被系统 UI 遮挡、不因输入框聚焦被强制放大、键盘弹出时输入框仍可见。

## 审计结论（2026-12-21）

| 位置 | 问题 | 影响 |
| --- | --- | --- |
| `embed.html` | viewport 缺 `viewport-fit=cover` | H5 会话页在全面屏上无法用 `env(safe-area-inset-*)` 预留刘海与底部横条（`index.html` 本阶段不开，见「本阶段设计」） |
| 全局 | 无移动端基线样式 | 各页各写一套，输入框字号普遍 13–15px |
| 登录/注册/重置密码 | 输入框 15px（`--app-text-lg`） | iOS Safari 聚焦时强制放大页面，关闭后不回缩 |
| 嵌入页 `EmbedPage` | `height: 100vh` | 地址栏收放时底部输入区被裁掉 |
| 嵌入页输入框 | 14px（`--app-text-base`） | 同 iOS 聚焦放大 |
| `EmbedChatCore` 输入区 | 底部 padding 固定 16px | 全面屏底部横条压住发送按钮 |
| 平台壳 / 嵌入页 | 键盘弹出时布局视口不变 | 底部输入框被软键盘盖住 |
| `SettingsModalShell` / `Settings.vue` | 只按 `100vh` 限高 | 地址栏存在时弹窗超出可视区 |
| 上传任务浮层、助手悬浮面板 | 固定 bottom 未加安全区 | 全面屏底部被横条压住 |
| 登录页头部图标链接 | 触控高度约 32px | 低于 44px 触控目标 |
| 平台壳 `.main` | `min-width: 600px`、菜单无窄屏折叠 | 阶段 2 处理；本阶段不动 |

## 本阶段设计

### 全局基线（`src/assets/theme/mobile.less`）

- 主入口 `src/main.ts` 与嵌入入口 `src/embed-main.ts` 都加载这份基线样式，且排在
  `theme.css` / `tdesign-overrides.less` 之后（同特异性规则后者胜出），该顺序由基线测试锁定。
- 根元素关闭 iOS 横屏文字自动放大（`-webkit-text-size-adjust: 100%` /
  `text-size-adjust: 100%`）。
- `@media (max-width: 640px), (pointer: coarse)` 同时覆盖窄屏手机、横屏手机和触屏平板；
  媒体查询下把所有文本输入控件（input/textarea/select、TDesign 的 `.t-input__inner` /
  `.t-textarea__inner`）钉在 16px（`var(--app-text-xl)`）：iOS 在聚焦字号小于 16px 的
  控件时会强制缩放页面，这是平台阈值而不是视觉偏好，所以用 `!important` 盖过各视图自己的
  字号覆盖。基础选择器用 `:where()` 包住，保持低优先级；checkbox/radio/range/color/file
  不受影响；只读和禁用控件仍保留 16px（只读输入框同样可获得焦点并触发 iOS 缩放，禁用控件无交互影响）。
- 知识库标题编辑框是展示型大字号输入框，桌面基线是 22px；移动端统一为
  `var(--app-text-4xl)`（24px，仍高于 16px 阈值），用
  `.wiki-edit-field--title .t-input__inner` 覆盖。基础选择器带 `:where()`，例外规则胜出。

### 视口高度与安全区

- 只有 `embed.html` 增加 `viewport-fit=cover`。主入口 `index.html` 暂不开启：平台壳的
  设置弹窗、对话框、抽屉尚未逐层适配安全区，开启后它们会顶到刘海和底部横条下面；
  不开时浏览器自行把内容限制在安全区内，行为与本阶段改动前一致。主入口页面（平台壳
  `.main` 四周、`.chat_composer` 底部、上传面板与助手面板、登录页头部）新增的 `env()`
  规则在该入口下取 0，属于无副作用的前置准备，等到阶段 2 打开 cover 时直接生效；
  登录页与浮层在 cover 关闭时由浏览器负责避开刘海与横条。
- `EmbedPage`：高度按回退顺序写三条声明：`100vh` →
  `calc(100vh - var(--app-keyboard-inset, 0px))` →
  `calc(100dvh - var(--app-keyboard-inset, 0px))`；不支持 `dvh` 的旧内核仍可用
  `vh` 版本保留键盘 inset，不会退化为纯 `100vh`。安全区补齐顶部与横屏左右两侧：
  `padding-top/right/left: env(safe-area-inset-*)`。
- `EmbedInputField` 的 textarea 直接用 `var(--app-text-xl)`（16px）。
- `EmbedChatCore` 输入区底部为 `max(16px, calc(env(safe-area-inset-bottom, 0px) - var(--app-keyboard-inset, 0px)))`；同样避免键盘 inset 与底部安全区被重复扣除。
  平台壳内的会话输入区 `.chat_composer` 用同一条扣减式（`.main` 高度已减去键盘 inset，
  底部安全区不能再整块加上）。上传任务浮层、助手悬浮面板的 `bottom` 用
  `max(<原值>, env(safe-area-inset-bottom))`；助手悬浮面板的高度同时扣掉底部安全区。
  上传任务面板的 ≤640px 媒体查询同样保留安全区；面板 `max-height` 同时提供
  `100vh` 与 `100dvh` 回退，避免窄屏固定值或地址栏收放导致溢出。
- 平台壳 `.main` 顶部、右侧、左侧使用安全区，底部为
  `max(0, env(safe-area-inset-bottom) - var(--app-keyboard-inset))`：键盘弹出
  时 `.main` 高度已经收缩 `inset`，底部安全区不能同时保留，否则内容区
  被双重扣除。高度仍按 `calc(100% - var(--app-keyboard-inset))` 收缩。
  桌面安全区全为 0 时行为不变。
- `SettingsModalShell` 的 `max-height` 增加 `100dvh` 版本（`100vh` 保留回退），两侧
  各留 20px 外边距写作字面量 `40px`（`calc(100vh - 40px)` → `calc(100dvh - 40px)`）。
- `WorkspaceOnboarding` 的 `min-height` 增加 `100dvh`（`100vh` 保留回退）。
- 登录页安全区用相加式 `calc(env(...) + 偏移)` 而非 `max()`，确保刘海机
  （safe-top 47px）上偏移与安全区都保留：768px 断点下 `.login-layout` 的
  `padding-top` 为 `calc(env + 64px)`、`padding-bottom` 为
  `env(safe-area-inset-bottom)`；`.header-logo` 为 `calc(env + 22px)`、
  `.header-links` 为 `calc(env + 18px)`；480px 断点下 `.header-logo` 为
  `calc(env + 18px)`、`.header-links` 为 `calc(env + 14px)`。每条 `calc(env(...))`
  之前都保留一条纯像素回退声明（`64px` / `22px` / `18px` / `14px`），不支持
  `env()` 的旧内核拿到的是原值而不是失效的整条声明。

### 键盘遮挡（`src/composables/keyboardInset.ts`）

- 纯函数 `keyboardInsetPx(viewport, innerHeight, minInset = 120, zoom = getRootZoom())`：
  - 无 `visualViewport` 或数值非有限时返回 0；
  - `scale > 1`（捏合缩放）返回 0，避免把缩放误判成键盘；
  - 只有 `innerHeight - visualViewport.height >= 120` 才计为键盘高度（地址栏收放的小幅差异）；
  - 结果四舍五入并除以根元素 zoom，把浏览器上报的视觉像素换算成写入 CSS 的像素（字号缩放偏好开启时 `<html>` 带 zoom）。
- 组合式 `useKeyboardInset()`：
  - 仅在可编辑控件（INPUT/TEXTAREA/SELECT 或 contenteditable）持有焦点时计算并返回 px 值，失焦归零；焦点状态由 `focusin`/`focusout` 事件本身记录，不依赖 focusout 时 `document.activeElement` 已更新（部分 WebView 中该事件先于 activeElement 切换触发）；
  - `focusin` 接受 shadow DOM 自定义元素宿主：`composedPath` 里命中的可编辑后代元素才是
    焦点记录与滚动的对象（`scrollIntoView` 打在真实输入元素上，不是宿主）；`isEditableTarget`
    本身仍只认原生标签与 contenteditable；
  - 挂载时沿 `activeElement.shadowRoot.activeElement` 下钻读取真实焦点元素，页面加载时已经聚焦的输入框不丢 inset；
  - 挂载时监听 `visualViewport` 的 `resize`/`scroll` 和窗口的 `focusin`/`focusout`，卸载时全部移除；
  - 兜底滚动 `scrollIntoView({ block: 'nearest' })` 用 `requestAnimationFrame`（优先取宿主
    target 上的实现，缺失时回退全局/同步），有两个各自可达的触发点：
    一是 `focusin` 当帧（仅触屏设备或键盘已撑起 inset 时；触屏判定读 `matchMedia('(pointer: coarse)')`
    的实时 `.matches`，挂载后外接键盘等指针变化能被感知），覆盖完全不缩小 visualViewport、
    之后也不会再有事件的 WebView；二是 inset 每次由 0 变为正值的跳变各触发一次，覆盖键盘比
    `focusin` 晚几帧才升起的常见情形。跳变式而非「每焦点周期一次」是有意选择：同一焦点里键盘
    收起后再弹，应当再滚一次；`focusin` 内先跑 `update()`，若那一轮已经滚过就不再补第二次；
  - `focusout` 处理带元素判定：若离开字段事件的元素已经不是当前记录的聚焦字段（部分 WebView
    会先派发新字段的 `focusin`、再补发旧字段的 `focusout`），这条过期 blur 直接忽略，避免把
    新字段的 inset 与已排队滚动一起清掉；判定不了（`focusout` 目标不是可编辑元素）时按清空处理；
  - 排队回调执行前核三件事：仍在聚焦、`focusedField` 仍是当初那个元素（一帧内换到别的输入框时
    不滚已离开的字段）、字段仍在文档里（部分 WebView 不补发 `focusout`，节点已移除就丢掉引用、
    不去滚不在页面上的节点）；
  - 不监听 `orientationchange`（旋转会触发 visualViewport resize）；
  - 支持注入 `target`/`document`/`getRootZoom` 便于测试。
- 平台壳 `.main` 与嵌入页 `.embed-page` 把该值写入 `--app-keyboard-inset`，高度按
  `calc(100%|100dvh - var(--app-keyboard-inset))` 收缩，底部固定/绝对定位的输入框随之上移。
- 浏览器不提供 `visualViewport` 或 Android WebView 由布局视口自身收缩时，计算值为 0，行为不变。

### 触控目标

- 登录页 `@media (max-width: 480px)` 的头部图标链接改为最小 44×44。
- 新设备验证码面板新增「首次使用？创建账户」入口（仅注册开启时显示），与「返回密码登录」同为 44px 最小高度。验证码输入框用 `type="tel" autocomplete="one-time-code"`（TDesign 不向内部 `<input>` 透传 `inputmode`）。

### 测试基线附带修复

- `frontend/src/i18n/locales/domains.ts` 登记 `storageCredentials` 命名空间，修复仓库中已有
  的 locale domain-split 测试失败（与移动端基线无关，仅恢复全量测试基线）。
- `Login.vue` 的设备验证图标从 CSS `font-size: 22px` 改为 `<t-icon size="22px" />`，
  行为等价，同时消除 styleGuard 的字号字面量超额。

## 非范围与已知边界

- 平台壳的移动端导航（菜单折叠/抽屉、`.main` 的 `min-width`、表格横向滚动）在阶段 2 单独做。
- 平台壳入口（`index.html`）的 `viewport-fit=cover` 与全屏/贴边浮层（`SettingsModalShell`、
  TDesign 对话框与抽屉）的安全区兜底一并在阶段 2 做：浮层目前都没按 `env(safe-area-inset-*)`
  预留，先开 cover 会让内容顶到刘海与底部横条下面。本阶段壳内新增的 `env()` 规则在该入口
  取 0，待阶段 2 打开 cover 时生效。
- 助手悬浮面板（`AssistantPanel.vue` floating 布局）用 `Teleport` 挂到 `body`，不继承
  `.main` 上的 `--app-keyboard-inset`，本阶段只补底部安全区；键盘弹出时的避让留给后续。
- 嵌入页被 iframe 嵌套时，`visualViewport` 反映的是顶层窗口还是 iframe 视口各端实现不一
  （iOS WKWebView 与各 Android 内核行为不同），键盘识别结果在该类内核上不确定。
- 键盘 inset 只在有可编辑字段持焦时计算。反序的 `focusout` 会被忽略，但若某内核连 `focusout`
  的目标都不是可编辑元素，就只能按「确实失焦」处理，此后 inset 要等下一次 `focusin` 才恢复。
  反序派发已按上述方式处理；只有「`focusout` 目标不是可编辑元素」的内核会退化为清空状态，需等下一次 `focusin` 恢复。
- 完全不报告视口变化的 WebView（既不缩 `visualViewport` 也不缩布局视口）只能靠 `focusin`
  当帧那一次兜底，而它发生在键盘升起之前，因此对这类内核是尽力而为。
- 不改任何后端接口与鉴权行为。

## 验证

- 定向测试（最终树，2026-12-22 评审修复后）：`npx tsx --test` 跑四个移动端测试文件，57 tests / 57 pass，退出码 0。
  - `keyboardInset.test.ts` 31 项（评审修复新增：卸载后丢弃已排队的 rAF 滚动且复位焦点状态；纯函数边界、zoom 换算、焦点门控与 focusout 归零、失焦后 resize 不复现、控件间切焦点、挂载时已聚焦与 shadowRoot 下钻、shadow DOM composedPath 取真实元素、指针类型挂载后变化、键盘已开时聚焦当帧滚、键盘晚于 focusin 时再滚一次、键盘收起后再弹仍会滚一次、完全不报视口变化的触屏仍能滚、失焦后作废已排队滚动、一帧内切走的字段不滚、调度后被移除的字段不滚、反序 blur 不清掉新字段、监听注册与清理、宿主/全局/同步三条 rAF 路径、桌面不滚动）。
  - `mobileBaseline.test.mjs` 11 项（embed 入口开 cover 而主入口不开、基线样式低优先级选择器与 wiki 例外的 `!important`、16px 阈值的 token 实值、两个入口的 import 顺序、平台壳安全区与键盘 inset 不重复扣除、会话输入区扣减式、浮层 vh→dvh 回退、助手面板底部安全区与高度扣减、上传面板窄屏安全区与 dvh 高度）。
  - `embedMobile.test.mjs` 5 项（dvh 回退顺序、嵌入入口基线、输入区安全区、16px 输入框、横屏左右安全区）。
  - `Login.mobile.test.mjs` 10 项（断点样式、calc 安全区与其纯像素回退、底部安全区、44px 触控目标、验证码输入 `type=tel` 且不带 `inputmode`、验证码面板注册入口与设备凭据回传、429 文案按 Retry-After 选择）。
- 先红后绿与故障注入（都是实测，不是推断）：
  - 「键盘晚于 focusin 时仍要再滚一次」「一帧内切走的字段不能被滚」两条用例在改实现前先跑为红
    （27 项中恰好这 2 条 fail、其余 25 绿），把单一闩拆成两个触发点并加元素身份检查后转绿；
    过程中发现假 `flushRaf` 原先只保留最后一个回调会掩盖第二类问题，改成按序执行全部回调后
    该用例才真正变红。
  - 把 `isConnected` 回调守卫从源码删掉重跑，恰好对应的 2 项变红（29 项中 2 fail），其余仍绿；
    还原后 `cmp` 确认与注入前逐字节一致，重跑全绿（两次注入都做了这一步）。
  - 「反序 `focusout` 不能清掉新字段的状态」这条也是先跑为红（30 项中 1 fail），
    在 `focusOut` 里加上离开元素判定后转绿。
  - 变异测试：把 `focusOut` 的元素身份比较换成 `tagName` 比较后重跑，恰好该条变红（30 项中 1 fail），
    证明用例钉的是「身份」而不是「同类型」；用例里两个字段因此刻意同为 `INPUT`。
- `npm run type-check`（最终树）：退出码 0。
- `npm run check-i18n`（最终树）：17 tests / 17 pass，退出码 0。
- `npm test` 全量（最终树，2026-12-22）：3372 tests / 3371 pass / 1 skipped / 0 fail，退出码 0。
  说明：本机负载高时 `mcpProxy.test.ts` 的两条 vite 用例曾多次失败（`Vite dev` 超出自带的 20s
  上限、`Vite preview` 返回 500），同一时刻把未含本批改动的 HEAD 前端树导出到 `/tmp` 单跑，
  失败签名相同；同一条文件单独跑又 2/2 通过（dev 11.8s、preview 0.5s），且该用例用自建临时
  目录与 `main SPA` 假页面、不读取本批改动的 `index.html`。负载回落后全量转绿，因此判定为
  环境性的时序失败、非本批改动引入；在 CI 上应再取一次绿色全量。
- 构建产物：本批改动后标准 `npm run build` 两次失败于 `[vite:css] [less] timed-out`（分别在
  `chat/index.vue` 与本次未改动的 `DataSourceSettings.vue`），属同一负载问题。改用与仓库配置一致、
  仅把 less 设为线程内编译（`preprocessorMaxWorkers: 0`，绕开 5s 看门狗）的临时配置，输出到仓库外的
  临时目录，退出码 0、`built in 17m 25s`。逐项核对产物：`index.html` 的 viewport meta 不含
  `viewport-fit=cover`、`embed.html` 含；共享 CSS 含 `:where(textarea),:where(select)` 低优先级
  16px 规则、`.wiki-edit-field--title .t-input__inner{font-size:var(--app-text-4xl)!important}`、
  平台壳 `padding-bottom:max(0px,calc(env(safe-area-inset-bottom,0px) - var(--app-keyboard-inset, 0px)))`、
  会话输入区 `padding:16px 0 max(8px,calc(env(safe-area-inset-bottom,0px) - var(--app-keyboard-inset, 0px)))`、
  embed 输入区 `padding:8px 16px max(16px,calc(env(safe-area-inset-bottom,0px) - var(--app-keyboard-inset, 0px)))`、
  上传面板 `max-height:calc(100dvh - var(--app-space-10) * 2)`。仓库配置与 `frontend/dist` 未被这次验证构建改动。