# WeKnora-Plus 维护规范

> 2026-11-10 确立分叉方针：从"少量向上游提 PR"转为**独立分叉开发 + 定期同步上游**。
> 2026-11-12 重构为单一工作区，并压缩自有历史、固化本节流程。
> 2026-12-03 对外 fork 名改为 **WeKnora-Plus**；Nora 只是业务/部署代号（`<deploy-root>`、`nora.example.com`、compose 项目 `nora`、`NORA_IMAGE_TAG`），不再作为 fork 名称。

## 一、仓库与分支

| 位置 | 用途 |
|---|---|
| `<workspace-root>/code/WeKnora` | **唯一工作树**，停在 `main` |
| `origin` = `github.com/MisonL/WeKnora-Plus` | 自己的 fork（public），远端只有 `main` 和发布/留档 tag（`nora/sts` 已于 2026-11-14 删除） |
| `upstream` = `github.com/Tencent/WeKnora` | 上游 |

**单一工作区**：不使用 linked worktree。需要隔离时临时开分支：

```bash
git switch -c nora/<topic>
# 开发、提交
git switch main && git merge --no-ff nora/<topic>
git branch -d nora/<topic>
```

**`main` 的职责**：上游的镜像 + 已合入的 fork 结果。`main` 上不留半成品，工作树保持干净——否则 `git merge --ff-only upstream/main` 会被未提交改动挡住。

**发布锚点是 tag，不是分支**：`weknora-plus-v<上游版本>-r<序号>`（git tag 与镜像 tag 同名），当前 `weknora-plus-v0.9.1-r40`。r34 及以前的历史格式 `v0.9.1-oss-sts-rN` 和 `nora-v0.9.0-rN` 只读保留，不再新增。tag 必须推到 `origin` 和 `gitlab`。任何时候都能用 `git diff weknora-plus-v0.9.1-r40..main` 看"当前发布包含什么、本地多出什么"。

**发布身份文件**：`VERSION` 保存上游基线（`0.9.1`），`UPSTREAM_COMMIT` 保存上游基线 commit（`2936e4404...`），`RELEASE_TAG` 保存完整发布 tag（`weknora-plus-v0.9.1-r40`）。`scripts/get_version.sh` 从这三个文件生成 `RELEASE_VERSION`（去掉 `weknora-plus-v` 前缀）、完整 40 位 `COMMIT_ID` 和 OCI/ldflags 参数；不要手工改 `VERSION` 来冒充发布版本。

**候选与提升**：staging 候选 tag 为 `weknora-plus-v0.9.1-r40-rc.1`，镜像嵌入最终身份 r40；验证通过后把同一 digest 重标记为 `weknora-plus-v0.9.1-r40`，不重建。候选失败改代码用 rc.2；整个 r40 未上生产则 r40 不复用，下一次从 r41 开始。已发布的 tag 和镜像 tag 永不重指。

不再保留 `backup/*` 分支：打 tag 即可，分支是多余额外的引用，容易和 tag 重复。

**历史留档 tag**（都指向 rebase 前的旧版本，不在 `main` 的祖先链上，属于只读存档）：

| tag | 内容 |
|---|---|
| `nora-v0.9.0-r9` | r9 镜像对应的源码（`ba7d26394`），作为旧命名下的源码锚点保留 |
| `pre-rewrite-main-20261112` | 2026-11-12 压缩历史前的 `main`（`1a498bf3c`），已推到 origin |
| `pre-squash-stash-2026*`（3 个） | 压缩前工作树里三个 WIP 快照，仅本地，排查旧思路时用 |
| `nora-{faq-csv-fix,security-aes,sts-core}-2026*` | 11-05/11-06 各特性分支删除前的备份 |
| `nora-archive-nora-sts-20261110` | 已删除的 `nora/sts` 分支头（`61cb3dce3`）。该分支 11-10 已合入 `main`，之后不再提交，`main` 是其超集；保留 tag 只为让旧历史仍可追溯 |

## 二、提交规范

**一个提交一个主题**，不按时间切、不按文件切。提交信息要说明"为什么改"和"不改会怎样"，而不只是"改了什么"。当前 `main` 有 61 个自有提交（r30；`git log --no-merges --first-parent --oneline upstream/main..main`）。下表是 r9 时首批主题的记录，之后各轮按主题记录在 `CHANGELOG.md`，对外摘要见 README 的 Fork changes 一节：

| 主题 | 覆盖范围 |
|---|---|
| security: AES 密钥 fail-closed | `internal/utils/crypto.go`、两个 `main.go`、`runtime/startup.go` |
| security: IM 凭据加密 + 日志脱敏 | `internal/im/credentials_crypto.go`、`types.go`、`types/config_redaction.go`、`middleware/logger.go` |
| security: 保留无法解密的密文 | `types/undecryptable_secrets.go`、`engine_config_crypto.go`、`mcp.go`、`datasource*` |
| storage: OSS STS + 存储闸门 | `types/oss_auth.go`、`storagebackend*.go`、`service/file/`、`go.mod` |
| retrieval: 生成问题行排除 | `types/generated_question_retrieval.go`、`retriever/postgres/` |
| llm: 重试边界 + 流式错误终态 | `models/api/*`、`chat_pipeline/chat_completion_stream.go` |
| faq: 重试游标 + 推荐标记 + 失败导出 | `knowledge_faq*.go`、`repository/chunk.go`、`client/faq.go` |
| im: 问答队列 + 上游超时 | `internal/im/qaqueue.go`、`service.go`、`cmd_search.go` |
| api: 部分更新不再清空字段 | 各 handler 的 presence 标记 + 对应 types/repository |
| db: 连接池默认上限 | `container/db_pool.go` |
| deploy: staging overlay + 增量发布 | `deploy/nora/`、`docker-compose.yml`、`.env.example` |
| docs: API 文档 + 部分更新契约 | `docs/`、`initialization_partial_test.go` |

**压缩自有历史**：把零碎的 `docs:` 和在同主题里的多个 fix 合并，减少同步上游时的重放/冲突面。压缩时用 `git reset --soft <base>` 重建，**重建后必须校验树内容未变**：

```bash
BEFORE=$(git rev-parse HEAD^{tree})
# ...重建提交...
git diff --stat $BEFORE HEAD    # 应为空
```

注意 `go.mod` 这类依赖变更要落在**引入该依赖的那个提交**里，否则中间提交无法编译。

## 三、同步上游：用 merge，不要 rebase

```bash
git fetch upstream
git switch -c nora/sync-upstream
git merge upstream/main        # 冲突一次解完
# 按第五节验证，通过后：
git switch main && git merge --ff-only nora/sync-upstream
git branch -d nora/sync-upstream
```

**为什么不用 rebase**：自有提交数量多（当前 24 个），rebase 要逐个重放，同一批文件（`internal/application`、`internal/types`）会被反复冲突。而且 rebase 的 `--ours/--theirs` 语义与 merge 相反，历史上已经踩过一次。

代价是历史里多出 merge 提交，以及 `git log upstream/main..main` 会混入上游提交——用 `git log --no-merges --first-parent` 过滤即可。

**必须开启的 git 配置**（一次性，已配置）：

```bash
git config rerere.enabled true      # 记住冲突解法，上游再改同一处时自动复用
git config rerere.autoUpdate true   # 解完即暂存
git config merge.conflictstyle zdiff3  # 冲突块带公共祖先，便于分辨谁改了什么
```

## 四、发布流程

镜像 `weknora-app:weknora-plus-v<上游版本>-r<N>`。compose 里统一写 `${NORA_IMAGE_TAG:-weknora-plus-v0.9.1-r40}`，发新版只需在部署根目录的 `.env` 设 `NORA_IMAGE_TAG`，不改 compose。`RELEASES.md` 是追加式发布台账，记录 tag、commit、镜像 digest、上游基线和数据库版本；`scripts/validate-release.sh` 在打 tag 前校验 tag 规则、rN 单调、RELEASE_TAG/VERSION 一致和迁移差异。

**部署重建必须显式 tag 并核对 commit。** `scripts/build_images.sh` 与 `make docker-build-*` 的镜像 tag 都可用 `IMAGE_TAG`/`DOCKER_TAG` 覆盖（默认 `latest`）。部署 overlay 钉具体 tag 且 `pull_policy: never`，重建后若只更新了 `latest`，overlay 会静默继续运行旧镜像。流程：设 `IMAGE_TAG=weknora-plus-v<上游版本>-r<N>-<短commit>` 构建 → 改 overlay/.env 指向该 tag → `up -d app frontend` → 用 `/system/info` 核对 `commit_id` 等于构建时的完整 SHA 才算生效。未打新 rN 的 commit 级镜像只用于 staging；生产发布仍走完整 tag 流程（`RELEASE_TAG` 身份与台账一致）。

**构建源直连可能被 DNS 劫持**（解析进 `198.18.0.0/15`，被 SSRF 守卫拒绝），此时构建要走本机代理（构建参数如 `HTTPS_PROXY=http://host.docker.internal:7890`）。这是构建机网络的特性，不是代码要求。

增量发布用 `deploy/nora/build-delta.sh`：只传与目标机已有镜像不同的文件，在目标机上用 `FROM` + `COPY` 组装，避免通过慢链路搬整个镜像。回滚镜像只保留当前版本与上一版本两份。

r34 起 `build-delta.sh` 的 `PATHS` 包含 `/app/LICENSE`、`/app/NOTICE`、`/app/THIRD_PARTY_NOTICES.md`、`/app/licenses`，`meta()` 同时比较 `.Config.Labels`；release-specific labels 变化时脚本拒绝增量并要求全量传输。r34 本身用全量镜像，不用 delta。

**不要连续用增量镜像发布。** delta 镜像基于上一个 r 叠加，每发一版就把整个二进制（~290MB）再加一层，连续几版后镜像可达 4GB，挤占回滚镜像的磁盘预算。正确做法是「本机 `docker build` 全量重建（必要时先 `go clean -cache`）→ 用 build-delta 把**整份二进制**覆盖到主机上的新 tag（例如 `rN-full`）→ 只保留最新一份，旧的 `rmi`」。`docker-compose.app-oss.yml` 里 app、frontend、docreader 三个镜像各自独立可覆盖：`NORA_IMAGE_TAG`、`NORA_UI_IMAGE_TAG`、`DOCREADER_IMAGE`。docreader 必须钉死——base compose 是 `:latest` 且 `pull_policy: never`，主机没有外网拉取时整个栈会渲染失败。`build-delta.sh` 会先给新旧镜像各做一份完整文件清单并比对，旧镜像里多出的文件会被 `docker cp` 到临时目录，本地磁盘需预留约 2 GB。

**预发布环境用完即拆。** 预发布排练栈不许常驻：它会和生产在同一台主机上抢内存（曾因此触发内核 OOM，杀掉 docreader 进程）。排练结束执行 `docker compose -p <project> … down -v`，容器、网络、卷和只被它引用的镜像一起清掉；演示用的 overlay 从模板 `deploy/nora/docker-compose.staging.example.yml` 复制成 `docker-compose.staging.yml`（该名字被 gitignore，不进仓库），按自己环境的端口、桶、角色、白名单填好再用。

**生产备份 dump 随发版轮转。** 每次生产部署前的 `pg_dump` 留在部署根 `backups/`（2026-12-12 起是指向数据盘 `/data/nora-backups` 的符号链接）。轮转规则：只保留最近 3 个 `predeploy-r*` dump，更早的在新版本确认稳定后删除——新版本上生产并核对 `/system/info`、健康检查、日志无错误之后，按文件名时间列出旧 dump，逐个确认后删；不要用通配符一把删，也不动同目录里的 env 备份、一次性 sql 等小文件。云盘每日快照兜底整盘，但逻辑备份仍然只以这几个 dump 为准。

## 五、验证清单

合并、rebase 或压缩历史后必跑：

```bash
go build ./...
go vet ./...
go test ./internal/handler ./internal/types ./internal/im ./docs
go test ./internal/handler -run TestUpdateKBConfigPartial -v   # 11 场景必须全绿
```

### 环境噪声的判定方法

构建/测试机的 DNS 把外部域名解析进保留段 `198.18.0.0/15`，被 SSRF 守卫拒绝，导致一批与代码无关的失败。典型基线是 **10 个包**（具体集合随机器网络而变）：

```
internal/application/service
internal/application/service/file
internal/datasource
internal/datasource/connector/notion
internal/datasource/connector/yuque
internal/handler
internal/models/embedding
internal/models/parity
internal/sandbox
internal/utils
```

判定方法：用临时 worktree 在干净 HEAD 上跑同一套测试做基线对照，失败包集合一致即环境问题。

```bash
git worktree add --detach /tmp/nora-baseline HEAD
(cd /tmp/nora-baseline && go test ./... 2>&1 | awk -F'\t' '/^FAIL\t/{print $2}' | sort -u > /tmp/baseline.norm)
go test ./... 2>&1 | awk -F'\t' '/^FAIL\t/{print $2}' | sort -u > /tmp/current.norm
comm -23 /tmp/current.norm /tmp/baseline.norm   # 新增回归，应为空
git worktree remove --force /tmp/nora-baseline
```

**坑**：`go test` 原始输出行是 `FAIL<TAB>包名<TAB>耗时`，直接和裸包名列表 `comm` 会得出满屏假阳性。必须先按第二列归一化。

## 六、有意的分叉点（合并上游时注意别被覆盖回去）

1. **OSS STS 凭据链路**（`internal/types/oss_auth.go`、`internal/application/service/file/oss_sts.go`：`ram_role_arn`、`CredentialsProvider` 接缝、失败 backoff、`GET /system/admin/diagnostics/sts`）——上游没有同等实现。预签名 URL 的 TTL 另按 STS 剩余会话寿命钳制（`clampPresignToSession`），避免声明寿命超过签发凭据。
2. **存储闸门**（`types/storagebackend.go` 的 `Validate()` 拒绝非环境来源的 `ram_role_arn`；`service/storagebackend.go` 的 `ErrStorageRoleNotAllowed` fail-closed；env 后端只读、不可删）。
3. **`im_channels.credentials` 整列加密**（`internal/im/credentials_crypto.go`）——对应 [[weknora-im-credentials-encrypted]]。回滚旧镜像前必须先还原明文行。
4. **`PUT /initialization/config` 的 presence-aware 合并**——上游已原生实现，我们只保留 `initialization_partial_test.go` 的 11 场景作为契约；上游若改动这块，以测试为准。
5. **部署脚本 `deploy/nora/`**（build-delta 增量发布、staging 覆盖层模板、`nora-up.sh` 强制带 `-f` 加载 override）。模板里不含任何环境标识，环境相关值全部走 shell 变量或本机私有文件。
6. **软删除墓碑清理**（`service/knowledge_tombstone.go`，housekeeping 的 Sweep E）：上游从不物理清理 `deleted_at` 行。用 `WEKNORA_TOMBSTONE_RETENTION_DAYS` 显式开启，清理 `knowledges` 及其 chunk、chunk 版本、向量、处理 span、队列项与标签关联；`WEKNORA_TOMBSTONE_DRY_RUN` 只统计不删除。上游若自带同类实现，以行为等价为准，勿两套并行。
7. **上传准入与解析预算**（`internal/uploadgate/`、`internal/middleware/body_deadline.go`）：在途请求、在途字节与解析任务数都有上限，拒绝时 429 + `Retry-After`；文档已存但任务无法入队时 503 `resource.stored_unparsed`。另有按工作区与客户端地址的并发上限（`UPLOAD_MAX_INFLIGHT_PER_TENANT`/`UPLOAD_MAX_INFLIGHT_PER_IP`，默认跟随全局并发、不新增拒绝）与 staging 压测脚本 `scripts/soak-upload.sh`。上游若改上传入口，准入仍须经过 `uploadgate`，入队失败仍返回 2500。
8. **解析尝试栅栏与墓碑结算**（`repository/knowledge_span_repo.go` 的 `OpenAttempt`、`repository/chunk.go` 的 `DeleteChunksByKnowledgeIDIfAttemptCurrent`、`service/knowledge_delete.go` 的 `DeleteTombstoneVectors`）：attempt 号在 advisory lock 下分配，清理只作用于仍是最新的 attempt；墓碑退款先删引擎向量再结算。合并上游时不要退回 `MAX+1` 或全量删除。
9. **迁移门禁与版本号分配**（迁移失败即退出、必需列与无效索引自检；上游 IM 索引迁移用 000140 / SQLite 000056）：与上游再次撞号时，优先重排上游、分叉保留 OIDC 的 000137 / 000053。
10. **SSRF 加固**（`internal/utils/security.go` 与联网抓取的共享拨号器）：所有 DNS 结果都必须匹配白名单，端口先规范化再判断；上游新增出站请求入口时也应走同一拨号器。
11. **认证与会话加固**（`internal/handler/auth.go`、`internal/application/service/user.go`、`internal/types/user.go` 的 OIDC 绑定与刷新轮换、`internal/middleware/auth_public_ratelimit.go`）：OIDC 按 issuer+subject 绑定且只接受已验证邮箱，刷新令牌原子轮换并检测重放，登录/刷新/匿名邀请各有独立限流桶。合并上游 auth 改动时以这些行为为准，勿退回邮箱匹配或非原子轮换。
12. **邮箱验证与注册域名白名单**（`service/email_verification.go`、`handler/auth_email_verification.go`、`handler/auth_email_domain.go`，迁移 146 / SQLite 061）：`auth.require_email_verification` 仅在邮件通道可用时生效，登录未验证返回 403 `code=email_not_verified`，`/auth/verify-email` 与 `/auth/resend-verification`（枚举安全、按地址限流）；`auth.allowed_email_domains` 精确限制两条密码注册路径。前端 `/verify-email` 页与登录页重发面板。上游若自带邮箱验证，以行为等价为准，勿两套并行。
13. **上传幂等（`X-Operation-ID`）**（`service/upload_operation_id.go`、`handler/knowledge.go`，迁移 145 / SQLite 060）：`knowledges.operation_id` 上租户级部分唯一索引，重复请求回放已存行（failed 行返回 2500 stored-unparsed），CLI 对瞬时错误重试一次并复用同一 ID。上游若实现同类能力，保留请求头契约与 2500 语义。
14. **CAS JWT 换票**（`handler/auth_cas_exchange.go`、`CAS-JWT-EXCHANGE.md`）：`POST /auth/cas/exchange`，HS256/RS256、exp 必需、iss/aud 可选，复用 OIDC 的 identity-first 绑定（issuer 前缀 `cas-jwt:`）；浏览器经 `/login#cas_jwt=` 接入。上游 auth 重构时保留该端点与 `/auth/config` 之外的环境变量契约。
15. **旧版 web-search-config 加密**（`types/web_search.go` 的 `Value`/`Scan`）：APIKey 与 ProxyURL（可能内嵌凭据）AES-GCM 落库，读取兼容存量明文、密钥失效时保留密文写回。与 `StorageEngineConfig`/`ParserEngineConfig` 同款语义，上游若统一加密层，以不丢密文为准则。
16. **启动存储回填优先租户默认后端**（`internal/container/container.go` 的 `migrateLegacyStorageBackends`）：无后端绑定的 KB 回填时优先 `default_storage_backend_id`（先校验 active 且同租户，跨租户/失效回退 provider 映射），避免被字段缺失类缺陷写坏的 provider 列在重启时固化。上游改回填逻辑时保留该优先级。

## 七、合并陷阱（已踩过的坑）

- **swagger 不要手工解冲突**：`docs/` 三个文件是生成物，冲突时直接取上游基线，再用仓库固定的 `swag v1.16.6`（`go install github.com/swaggo/swag/cmd/swag@v1.16.6`）按 `make docs` 的参数重新生成，最后跑 `go test ./docs` 让契约测试兜底。2026-11-10 曾因取错 side 一次删掉上游 5000+ 行文档。
- **rebase 的 `--ours/--theirs` 与 merge 相反**：rebase 中 `--ours` 是新基底（上游），`--theirs` 是正在重放的提交（我们的）。这也是改用 merge 的原因之一。
- **上游测试能暴露分叉自带的缺陷**：2026-11-10 `internal/im` 的 9 个用例失败，根因是我们 `newOSSClientWithConfig` 把 endpoint 的 `http://` 剥掉，SDK 缺省升级为 https——明文 HTTP endpoint（本地 MinIO、httptest）全挂。已修。
- **部分更新类接口的零值陷阱**：`KnowledgeBaseConfig` 等结构体按值存字段，"未提供"和"零值"无法区分，任何 PATCH 都可能清空未提及的配置。修法是请求类型在 `UnmarshalJSON` 里记录 presence，再在 handler 里用存量值回填。
- **日志脱敏要覆盖 IM 的密钥名**：IM 渠道凭证不走 `api_key`/`secret` 命名，`middleware/logger.go` 需要额外识别 `bot_secret`、`app_secret` 等。

## 八、历史沿革

- 2026-11-10：确立独立分叉；`nora/sts` rebase 到 `upstream/main`（`cbdcebabf`），以 `--no-ff` 合入 `main`（merge commit `63b97d65c`）。
- 2026-11-12：移除 linked worktree `WeKnora-sts`（它与 `main` 同点，无独有工作）；删除 `backup/main-20261110`（已被 `main` 完全包含）和 `backup/nora-sts-20261110`（与 tag `nora-v0.9.0-r9` 同一提交）；自有历史由 26 个提交压缩为 12 个，改动规模 138 个文件、+7531/−650（相对 `upstream/main`）。
- 2026-12-01：发布 r30（`v0.9.1-oss-sts-r30`），汇总 r25–r29 四轮审查修复、上传准入与解析预算、迁移门禁、解析尝试栅栏与墓碑退款重试。
- 2026-12-02：发布 r31（`v0.9.1-oss-sts-r31`），修复 r30 评审的 4 项 P1 与 1 项 P2：墓碑退款重试补齐租户上下文、重解析快照与向量删除失败改为重试而不误删、日志脱敏覆盖 JSON 转义后的预签名链接、FAQ 编辑器切库串任务；同时带上企微同 Bot 重连适配。生产恢复墓碑保留 7 天。
- 2026-12-02：发布 r32（`v0.9.1-oss-sts-r32`），修复 r31 上线后复查发现的问题：COS 预签名 URL 的 `q-ak`/`q-signature` 未脱敏且分号参数会跳过整条 URL、知识库已删的墓碑向量未清理即结算、上一版 embedding 模型无法解析时 purge 旧 chunk 导致旧维度向量孤立。
- 2026-12-03：发布 r33（`v0.9.1-oss-sts-r33`），修复上游同步审查发现的 embed 访客身份伪造：渠道新增服务端 `visitor_binding_secret`（迁移 000142 / SQLite 000057），`/exchange` 在带 `visitor_id` 时强制 `X-Embed-Visitor-Signature` HMAC 校验，旧渠道需轮换密钥后才能启用访客绑定；管理端与安全模式示例同步更新。
- 2026-12-03：同步上游 `main` 到 `2936e4404`（21 个提交），merge commit `5261a10e6`。冲突处置：保留 fork 的 embed 路径绑定与会话 id 校验、SystemAdmin 拒绝日志与 FAQ 清理任务类型；`docreader/reconnect` 只保留路由层一处注册；上游新增迁移 `000138_agent_prompts_principal_width` 顺延为 `000141`；`knowledge_reembed.go` 改调 fork 的包级 `buildFAQIndexInfoList`；新上游测试的 FAQ task_id 改为带租户段。上游新增的 host-bound 访客隔离改为必须携带 `X-Embed-Visitor-Signature`（渠道服务端 `visitor_binding_secret` 的 HMAC-SHA256，迁移 000142），publish token 泄露也不再能伪造访客身份。
- 2026-12-04：发布 r34（`weknora-plus-v0.9.1-r34`），对外更名 WeKnora-Plus。新增 `RELEASE_TAG`/`UPSTREAM_COMMIT`/`NOTICE` 与 `RELEASES.md`/`UPGRADE.md`，版本注入改为完整 tag + 40 位 commit，三个镜像补 OCI labels 与许可证 bundle；CI tag 触发、Helm fork values overlay、桌面更新器 fork releases 与 rN 比较、云镜像/Formula/MCP/dsh 链接同步。r34 不含数据库迁移，r33→r34 回滚只需旧镜像与 `.env` tag。
- 2026-12-07：发布 r35（`weknora-plus-v0.9.1-r35`），落地 r34 后八轮评审的全部修复：IM 并发在途状态、生成问题 metadata CAS（409）、创建失败补偿、asynq 探针错误传播、桌面更新器资产/校验和验证、安装器 `--upgrade` 版本检测与 skills 刷新、release-lite 按发布 tag 串行、docker-image 缺凭据时保留 validate 并跳过发布、promote/rollback 门禁加固、release 模式路由计数、SPA 最小 CSP、migrate/rustc/PyYAML 固定版本。r35 无数据库迁移（142 不变），r34→r35 回滚只需旧镜像与 `.env` tag。
- 2026-12-08：发布 r36（`weknora-plus-v0.9.1-r36`），r35 之后第十轮评审的 29 个修复：X-Forwarded-Proto 信任收口（后端全部消费点 + nginx fc00::/7）、citation web URL 仅 http(s)（渲染期与三处点击路径复检）、附件失败文本转义、Windows 桌面数据迁至 LOCALAPPDATA、迁移原子化（.partial）、mac 更新器 staging/状态感知 swap（中断可续跑，P0 父目录误删修复）、更新器路径 shell 引用、单实例锁、EMBED_BASE_URL 运行时注入、Lite 静态安全头、发布流水线加固（GOMODCACHE、NSIS 许可页、darwin universal 单 job、补传只补缺失）。无数据库迁移（142 不变），r35→r36 回滚只需旧镜像与 `.env` tag。
- 2026-12-10：发布 r37（`weknora-plus-v0.9.1-r37`），落地 backlog #14 自助密码重置：SMTP 邮件设置与加密存储、密封队列载荷（收件人与模板绑进 AES-GCM 信封）、忘记/重置密码页（六语种，token 剥离地址栏、no-referrer、72 字节 bcrypt 上限前置校验）、`/auth/config` 暴露 mail_enabled、防枚举恒 200。安全侧引入用户级会话代际：重置/禁用/登出在同一事务内 bump 代际并撤销全部 token，验证拒绝旧代际；重放判定改为代际条件撤销（CAS 零行即 no-op），登录与轮换路径 fail-closed。迁移 000143（password_reset_tokens）与 000144（session_generation）均为增量，r36 代码可在 144 schema 上运行，r37→r36 回滚仍为 image-only。另含死信写入有界化、队列/邮件管线第 4–7 轮评审修复与 DocReader 内存回归测试的分配器噪声加固（测试-only）。
- 2026-12-11：发布 r38（`weknora-plus-v0.9.1-r38`），新增企业微信应用邮箱发信通道：`mail.transport` 可选 `smtp`/`wecom`，`wecom` 走 `gettoken` + `compose_send`（发件人即应用邮箱账号，只需 CorpID 与应用 Secret；secret 走 SYSTEM_AES_KEY 加密）；access token 进程内缓存并绑定 corp+secret 指纹、失效 errcode 重试一次，错误文本全量脱敏；测试模板按当前通道显示。忘记密码页在邮件未配置时加载即提示。永久性投递失败（SMTP 5xx、企微 HTTP 4xx 除 408/429）标记 Permanent 并跳过队列重试预算（asynq.SkipRetry，死信保留报文可手动重发），脱敏重建保留该标记。无数据库迁移（144 不变），r37→r38 回滚只需旧镜像与 `.env` tag；生产已用真实企微凭据完成端到端送达验证。

相关：[[nora-r9-pr5223-released]]、[[weknora-partial-update-field-wipe]]、[[nora-fork-independent-development]]、[[nora-worktree-and-recovery]]
