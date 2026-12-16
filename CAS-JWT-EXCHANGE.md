# CAS JWT 换票接入

外部单点登录（CAS 5.3+ 签发的 JWT 票据，或任何兼容签发的系统）先完成用户认证，再把短期签名票据交给 WeKnora-Plus，换取本系统会话。接口：

```
POST /api/v1/auth/cas/exchange
Content-Type: application/json

{"jwt": "<票据>"}
```

票据只放请求体，**不要放进 URL、Referer 或日志**；服务端也不会把票据写入日志。唯一的 URL 例外是浏览器接入时放在 fragment（`#` 之后）：fragment 不会随请求发送到服务端，登录页读取后会立即从地址栏移除。

## 浏览器接入（推荐）

对接门户把用户重定向到：

```
https://<weknora>/login#cas_jwt=<票据>
```

登录页在渲染其他自动流程之前读取该 fragment、立刻用 `history.replaceState` 从地址栏移除，再调用换票接口；成功后按正常登录跳转（有空间进知识库，无空间进引导页），失败则提示并停留在登录页。票据越短效越好（建议 ≤5 分钟），且一张票据只应使用一次。

**票据在登录前即被消费**：验签通过后服务端先把票据标记为已使用（配置了 Redis 时跨副本共享，缓存故障时拒绝换票而不是放行；未配置 Redis 的 Lite 使用单进程标记），再执行账号绑定与登录。若这次请求因服务端故障返回 500，同一张票据不能重试，需回门户重新获取一张新票据；这是单次使用的代价，也是防重放的前提。

## 配置

全部通过环境变量，读写后无需迁移；未配置任一凭据时接口返回 403。

| 变量 | 说明 |
| --- | --- |
| `CAS_JWT_SECRET` | HS256 共享密钥（如 CAS 侧用 JWT ticket 的共享密钥签名） |
| `CAS_JWT_PUBLIC_KEY` | RS256 公钥，PEM 文本或其 base64；与 `CAS_JWT_SECRET` 至少配置一个，可同时配置（按票据头部算法各自放行） |
| `CAS_JWT_ISSUER` | 可选。设置后要求票据 `iss` 完全一致 |
| `CAS_JWT_AUDIENCE` | 可选。设置后要求 `aud` 包含该值 |
| `CAS_JWT_LEEWAY_SECONDS` | 可选时钟偏移容忍，默认 60 秒 |

配置修改后重启进程生效（环境变量在启动时注入）。

## 票据要求

| Claim | 必需 | 说明 |
| --- | --- | --- |
| `sub` | 是 | 外部稳定用户标识，与 `iss` 一起构成账号绑定键 |
| `email` | 是 | 账号查找与自动开通使用；持票即视为邮箱已验证 |
| `exp` | 是 | 过期时间；过期票据一律 401 |
| `iss` | 建议 | 配置 `CAS_JWT_ISSUER` 时必填且一致 |
| `aud` | 可选 | 配置 `CAS_JWT_AUDIENCE` 时必含 |
| `preferred_username` / `name` | 可选 | 自动开通时作为用户名候选，缺省取邮箱 @ 前缀 |

签名算法仅允许 HS256 / RS256，与所配置凭据一致；其他算法直接拒绝。

## 账号行为

复用 OIDC 的 identity-first 绑定策略：

1. 已有账号绑定同一 (`cas-jwt:` + `iss`, `sub`) → 直接登录；
2. 未绑定：若邮箱对应一个从未绑定外部身份的本地账号，则绑定并登录；
3. 邮箱已绑定其他外部身份 → 403，绝不改绑；
4. 都没有 → 按 `auth.default_tenant_mode` 自动开通（`create_personal` 或 `tenantless`）。

票据视为邮箱已验证：不受 `auth.require_email_verification` 拦截；注册模式（`auth.registration_mode`）与邮箱域名白名单只约束密码注册，不影响本接口。

## 响应与错误

成功后返回与登录一致的响应：`token`、`refresh_token`、`user`、`tenant`、`memberships`、`is_new_user`。

| 状态码 | 含义 |
| --- | --- |
| 400 | 请求体缺 `jwt` 或不是合法 JSON |
| 401 | 票据签名/过期/声明校验失败（不区分具体原因），或票据已被使用过（防重放） |
| 403 | 接口未启用、账号已绑定其他外部身份、账号被禁用 |
| 429 | 与密码登录共用每 IP 限流桶，触发后按 `Retry-After` 重试 |
| 500 | 配置损坏（如公钥不可解析）或服务端故障 |

## 联调示例

```bash
# 用 HS256 共享密钥签一张 5 分钟票据（CAS 侧应使用同样的声明）
JWT=$(python3 - <<'PY'
import base64, hashlib, hmac, json, time
def b64(b): return base64.urlsafe_b64encode(b).rstrip(b"=").decode()
header = b64(json.dumps({"alg": "HS256", "typ": "JWT"}).encode())
now = int(time.time())
payload = b64(json.dumps({
    "sub": "u-1001", "email": "alice@corp.example", "name": "Alice",
    "iss": "https://cas.corp.example", "aud": "weknora",
    "iat": now, "exp": now + 300,
}).encode())
signing = f"{header}.{payload}".encode()
sig = b64(hmac.new(b"<shared-secret>", signing, hashlib.sha256).digest())
print(f"{header}.{payload}.{sig}")
PY
)

curl -sS -X POST "https://<weknora>/api/v1/auth/cas/exchange" \
  -H 'Content-Type: application/json' \
  --data "$(python3 -c 'import json,sys; print(json.dumps({"jwt": sys.argv[1]}))' "$JWT")"
```

## 运维注意

- 共享密钥/私钥只放部署侧秘密管理（如容器 secret 文件或 root-only `.env`），不要提交仓库、不要进工单。
- 轮换：先让 CAS 与 WeKnora 同时接受新旧凭据（HS256 暂不可双密钥时缩短旧票据 `exp`），再下线旧值。
- 本接口回答 401 时不区分签名错、过期或缺少声明，便于联调时缩小范围可临时查看服务端 `[cas-jwt] ticket rejected` 日志（日志不含票据本身）。
