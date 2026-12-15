package router

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/handler"
)

// RegisterChunkerDebugRoutes wires the read-only chunker preview endpoint
// used by the KB editor's debug panel. Stateless — uses no service deps.
//
// Viewer+ floor: the endpoint surfaces inside the tenant UI, so any
// authenticated tenant member can call it; revoked accounts whose JWT
// has not yet expired are kept out by the role check, matching the
// rest of the RBAC matrix in this file.
func RegisterChunkerDebugRoutes(r *gin.RouterGroup, g *rbacGuards) {
	g.apiKeyRoute(r, http.MethodPost, "/chunker/preview", apiKeyRetrieve(apiKeyIngest(apiKeyFullAccess())), g.Viewer(), handler.PreviewChunking)
}

// RegisterChunkRoutes 注册分块相关的路由
//
// Mutating routes addressed via :knowledge_id inherit per-KB ownership
// from the owning knowledge entry's KB (PR 5, #1303); the chain hop is
// shared with RegisterKnowledgeRoutes via OwnedChunkKBOrAdmin so the
// same "creator-of-the-KB OR Admin+" rule applies to chunk edits.
func RegisterChunkRoutes(r *gin.RouterGroup, handler *handler.ChunkHandler, g *rbacGuards) {
	// 分块路由组。Scoped API key 需要 ingest 能力写内容，retrieve 能力读内容；
	// 两者仍受 KB 白名单约束。
	chunks := g.apiKeyGroup(r.Group("/chunks"), apiKeyIngest(apiKeyFullAccess()))
	chunkRead := chunks.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		// 获取分块列表 — Viewer+ 且对父 KB 有 read 权限（own / shared / via shared agent）
		chunkRead.GET("/:knowledge_id",
			g.KBAccessReadFromKnowledgeIDParam("knowledge_id"), g.Viewer(), handler.ListKnowledgeChunks)
		// 通过chunk_id获取单个chunk（不需要knowledge_id） — Viewer+ 且对父 KB 有 read 权限
		chunkRead.GET("/by-id/:id", g.KBAccessReadFromChunkIDParam("id"), g.Viewer(), handler.GetChunkByIDOnly)
		chunkRead.GET("/:knowledge_id/:id/revisions",
			g.KBAccessReadFromKnowledgeIDParam("knowledge_id"), g.Viewer(), handler.ListChunkRevisions)
		// 删除分块 — KB owner OR Admin+，且对父 KB 有 write 权限
		chunks.DELETE("/:knowledge_id/:id",
			g.KBAccessWriteFromKnowledgeIDParam("knowledge_id"), g.OwnedChunkKBOrAdmin(), handler.DeleteChunk)
		// 删除知识下的所有分块 — KB owner OR Admin+，且对父 KB 有 write 权限
		chunks.DELETE("/:knowledge_id",
			g.KBAccessWriteFromKnowledgeIDParam("knowledge_id"), g.OwnedChunkKBOrAdmin(),
			handler.DeleteChunksByKnowledgeID)
		// 更新分块信息 — KB owner OR Admin+，且对父 KB 有 write 权限
		chunks.PUT("/:knowledge_id/:id",
			g.KBAccessWriteFromKnowledgeIDParam("knowledge_id"), g.OwnedChunkKBOrAdmin(), handler.UpdateChunk)
		chunks.POST("/:knowledge_id/:id/revert",
			g.KBAccessWriteFromKnowledgeIDParam("knowledge_id"), g.OwnedChunkKBOrAdmin(), handler.RevertChunk)
		// 删除单个生成的问题（通过分块 id） — 与其它 chunk mutation 一致：
		// KB owner OR Admin+。早期这里因为链路 (chunk_id -> knowledge_id ->
		// kb -> creator_id) 还没接通，被临时降级成 Contributor，导致一个
		// 「能编辑所有 chunk 的同样规则在这条路由上反而更宽松」的不一致。
		// 现在通过 KBCreatorLookupFromChunkIDParam 把那一跳补上，统一矩阵。
		chunks.DELETE("/by-id/:id/questions",
			g.KBAccessWriteFromChunkIDParam("id"), g.OwnedChunkKBOrAdminFromChunkID(), handler.DeleteGeneratedQuestion)
		chunks.PUT("/by-id/:id/questions",
			g.KBAccessWriteFromChunkIDParam("id"), g.OwnedChunkKBOrAdminFromChunkID(), handler.UpsertGeneratedQuestion)
		chunks.POST("/by-id/:id/questions/regenerate",
			g.KBAccessWriteFromChunkIDParam("id"), g.OwnedChunkKBOrAdminFromChunkID(),
			handler.RegenerateGeneratedQuestions)
	}
}

// RegisterKnowledgeRoutes 注册知识相关的路由
//
// Per-KB ownership applies on the per-:id mutating routes (PR 5,
// #1303): the URL :id is a knowledge id, OwnedKnowledgeKBOrAdmin
// walks it back to KB.CreatorID so a Contributor who owns the KB can
// edit/delete any of its documents while a non-owner Contributor gets
// 403. KB-scoped upload routes (`/knowledge-bases/:id/knowledge/...`)
// reuse OwnedKBOrAdmin because the URL :id is the KB id directly.
// Body-scoped batch operations have a Contributor route gate and resolve
// their KB ownership plus Editor operation grant inside the handler.
func RegisterKnowledgeRoutes(r *gin.RouterGroup, handler *handler.KnowledgeHandler, g *rbacGuards) {
	// 知识库下的知识路由组（URL :id is the KB id）。Scoped API key 需要
	// ingest 能力才能写内容，且仍受 KB 范围限制；清空 KB 只允许 full-access key。
	kb := g.apiKeyGroup(r.Group("/knowledge-bases/:id/knowledge"), apiKeyIngest(apiKeyFullAccess()))
	kbRead := kb.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		kb.POST("/file", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.CreateKnowledgeFromFile)
		kb.POST("/url", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.CreateKnowledgeFromURL)
		kb.POST("/manual", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.CreateManualKnowledge)
		// KB-scoped aliases use :id for the KB and :knowledge_id for the document.
		// The handlers also verify that all requested documents belong to this KB.
		kb.POST("/:knowledge_id/reparse", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.ReparseKnowledge)
		kb.POST("/batch-reparse", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.BatchReparseKnowledge)
		kbRead.GET("", g.KBAccessRead("id"), g.Viewer(), handler.ListKnowledge)
		// 原始文件下载沿用单文件下载的 Contributor + Editor 权限边界。
		kbRead.POST("/batch-download", g.KBAccessWrite("id"), g.Contributor(), handler.BatchDownloadKnowledge)
		kbRead.GET("/folders", g.KBAccessRead("id"), g.Viewer(), handler.ListKnowledgeFolders)
		kb.PUT("/folders", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.RenameKnowledgeFolder)
		// Clearing all contents under a KB is a destructive op; gate
		// behind Admin instead of Contributor.
		kb.With(apiKeyFullAccess()).DELETE("", g.KBAccessWrite("id"), g.Admin(), handler.ClearKnowledgeBaseContents)
	}

	// Image gallery: list every image asset of a KB (read-only, Viewer+).
	// Lives directly under /knowledge-bases/:id so it parallels /knowledge,
	// /faq and /tags rather than nesting under /knowledge (documents).
	kbImages := g.apiKeyGroup(r.Group("/knowledge-bases/:id"), apiKeyRetrieve(apiKeyFullAccess()))
	kbImagesRead := kbImages.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		kbImagesRead.GET("/images", g.KBAccessRead("id"), g.Viewer(), handler.ListImages)
		// Same listing with the filter as a JSON body: knowledge_ids escapes
		// the URL-length cap, so the source picker's select-all can name
		// every document of a large KB.
		kbImagesRead.POST("/images", g.KBAccessRead("id"), g.Viewer(), handler.ListImagesPost)
		// Self-describing gallery contract: live attribute sources, the
		// resolved attribute list (definitions + merged usage) and the
		// caller's search activation state. Per-KB because KB-defined
		// attribute sources resolve against :id.
		kbImagesRead.GET("/gallery-config", g.KBAccessRead("id"), g.Viewer(), handler.GetGalleryConfig)
	}

	// Whole-KB index rebuild after an indexing-strategy change (called by the
	// KB settings modal via POST /api/v1/knowledge-bases/:id/rebuild-index).
	// Content write like /knowledge/batch-reparse: ingest-capable API keys
	// may call it; JWT callers need Contributor+ with KB write access, and
	// the handler re-validates ownership before enqueueing.
	kbRebuild := g.apiKeyGroup(r.Group("/knowledge-bases/:id"), apiKeyIngest(apiKeyFullAccess()))
	kbRebuild.POST("/rebuild-index", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.RebuildKnowledgeBaseIndex)

	// 知识路由组（URL :id is a knowledge id; the guard walks it to the parent KB）
	kgrp := r.Group("/knowledge")
	k := g.apiKeyGroup(kgrp, apiKeyIngest(apiKeyFullAccess()))
	kRead := k.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		// Cross-knowledge endpoints (no :id) can't be gated on a single
		// KB via the URL — they accept a kb_id (or source/target KB) in the
		// body and the handler fans out the access check itself. /batch and
		// /search are read routes (retrieve). /move, /batch-delete,
		// /batch-reparse and /tags are content writes that each bound
		// themselves to a single (or source+target) KB and enforce the API
		// key's KB allow-list downstream — MoveKnowledge via
		// requireTenantAPIKeyKnowledgeBases(source,target); the batch ops via
		// validateKnowledgeBaseAccessWithKBID (requireTenantAPIKeyKnowledgeBase)
		// plus a per-item "belongs to the authorized KB" check in the handler
		// and service. They are therefore declared for API keys under the
		// ingest capability, matching their single-document siblings
		// (k.DELETE("/:id"), k.POST("/:id/reparse"), k.PUT("/:id")).
		kRead.GET("/batch", g.Viewer(), handler.GetKnowledgeBatch)
		kRead.GET("/:id", g.KBAccessReadFromKnowledgeIDParam("id"), g.Viewer(), handler.GetKnowledge)
		kRead.GET("/:id/stages", g.KBAccessReadFromKnowledgeIDParam("id"), g.Viewer(), handler.GetKnowledgeSpans)
		kRead.GET("/:id/spans", g.KBAccessReadFromKnowledgeIDParam("id"), g.Viewer(), handler.GetKnowledgeSpans)
		k.DELETE("/:id",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.DeleteKnowledge)
		k.PUT("/:id", g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.UpdateKnowledge)
		k.POST("/:id/regenerate-summary",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.RegenerateKnowledgeSummary)
		k.PUT("/manual/:id",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.UpdateManualKnowledge)
		k.POST("/:id/reparse",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.ReparseKnowledge)
		k.POST("/:id/cancel-parse",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.CancelKnowledgeParse)
		// Downloading exposes the original source file, so it has a stricter
		// boundary than viewing parsed content or previewing it: tenant Viewers
		// cannot download from their own workspace, and org-shared Viewer access
		// cannot download from the source workspace. API keys still follow the
		// retrieve capability declared by kRead; role guards intentionally defer
		// machine-principal authorization to the API-key gate.
		kRead.GET("/:id/download",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.Contributor(), handler.DownloadKnowledgeFile)
		kRead.GET("/:id/preview", g.KBAccessReadFromKnowledgeIDParam("id"), g.Viewer(), handler.PreviewKnowledgeFile)
		k.PUT("/image/:id/:chunk_id",
			g.KBAccessWriteFromKnowledgeIDParam("id"), g.OwnedKnowledgeKBOrAdmin(), handler.UpdateImageInfo)
		kRead.GET("/search", g.Viewer(), handler.SearchKnowledge)
		kRead.GET("/move/progress/:task_id", g.Viewer(), handler.GetKnowledgeMoveProgress)
		// Batch / cross-KB content writes: JWT Contributor+, or an API key
		// with the ingest capability (or full access). Each handler binds the
		// operation to a single (move: source+target) KB and rejects any KB
		// or knowledge id outside the key's allow-list, so a scoped ingest key
		// can only touch KBs it is already permitted to write.
		k.PUT("/tags", g.Contributor(), handler.UpdateKnowledgeTagBatch)
		k.POST("/batch-reparse", g.Contributor(), handler.BatchReparseKnowledge)
		k.POST("/batch-delete", g.Contributor(), handler.BatchDeleteKnowledge)
		k.POST("/folder", g.Contributor(), handler.MoveKnowledgeToFolder)
		k.POST("/move", g.Contributor(), handler.MoveKnowledge)
	}
}

// RegisterFAQRoutes 注册 FAQ 相关路由
//
// FAQ entries are KB content: reads are Viewer+, all mutations
// (create / update / upsert / delete / batch field+tag updates,
// import display flag) are Contributor+. Search is read-only.
func RegisterFAQRoutes(r *gin.RouterGroup, handler *handler.FAQHandler, g *rbacGuards) {
	if handler == nil {
		return
	}
	// FAQ entries 是 KB 的子资源（FAQ-type KB 的内容主体）。修改 FAQ
	// 等价于修改 KB 内容，必须遵循 KB 的"creator OR Admin+"矩阵 ——
	// 跟 chunks / wiki pages 保持一致。Viewer+ 可以读，Contributor 不能
	// 改不属于自己的 KB 的 FAQ。
	faq := g.apiKeyGroup(r.Group("/knowledge-bases/:id/faq"), apiKeyIngest(apiKeyFullAccess()))
	faqRead := faq.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		// KBAccessRead/Write resolve own/shared/agent-visible access and
		// rewrite the request's tenant context — handler no longer
		// carries an effectiveCtxForKB helper.
		faqRead.GET("/entries", g.KBAccessRead("id"), g.Viewer(), handler.ListEntries)
		faqRead.GET("/entries/export", g.KBAccessRead("id"), g.Viewer(), handler.ExportEntries)
		faqRead.GET("/entries/:entry_id", g.KBAccessRead("id"), g.Viewer(), handler.GetEntry)
		faq.POST("/entries", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.UpsertEntries)
		faq.PATCH("/entries", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.PatchEntriesBatch)
		faq.POST("/entry", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.CreateEntry)
		faq.PUT("/entries/:entry_id", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.UpdateEntry)
		faq.POST("/entries/:entry_id/similar-questions",
			g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.AddSimilarQuestions)
		// Unified batch update API - supports is_enabled, is_recommended, tag_id
		faq.PUT("/entries/fields", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.UpdateEntryFieldsBatch)
		faq.PUT("/entries/tags", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.UpdateEntryTagBatch)
		faq.DELETE("/entries", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.DeleteEntries)
		// Search is a read route: scoped API keys may call it with retrieve
		// even though POST is otherwise an unsafe method.
		faqRead.POST("/search", g.KBAccessRead("id"), g.Viewer(), handler.SearchFAQ)
		// FAQ import result display status
		faq.PUT("/import/last-result/display",
			g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.UpdateLastImportResultDisplayStatus)
	}
	// FAQ import progress route (outside of knowledge-base scope) — Viewer+.
	// Scoped API keys that can ingest (they start the import) or retrieve may
	// poll their own import/dry-run progress. The task is tenant-scoped by
	// requireTaskProgressTenant, so a key only ever sees its own tenant's
	// tasks. Declared through apiKeyRoute so the APIKeyGate doesn't fail-closed
	// and 403 the poller with "scope does not allow this operation".
	g.apiKeyRoute(r, http.MethodGet, "/faq/import/progress/:task_id",
		apiKeyRetrieve(apiKeyIngest(apiKeyFullAccess())), g.Viewer(), handler.GetImportProgress)
}

// RegisterKnowledgeBaseRoutes 注册知识库相关的路由
func RegisterKnowledgeBaseRoutes(r *gin.RouterGroup, handler *handler.KnowledgeBaseHandler, g *rbacGuards) {
	// 知识库路由组。API-key 可达性按能力分两档，全部通过 apiKeyGroup 声明，
	// 不要再用裸 kbgrp.Handle 注册（那会绕过网关、对所有 key 静默默认拒绝）：
	//
	//   1. 读取（list/detail/search/progress/move-targets）—— retrieve OR full-access（kb）
	//   2. KB 生命周期管理（create/copy/duplicate/update/delete）
	//      —— manage_kbs OR full-access（kbManagement）
	//
	// 第 2 档整条 KB 生命周期共用同一策略：manage_kbs 是「管理知识库」capability，
	// 建/拷/改/删都是它的分内事。KB 的 allow-list 仍在下游生效——copy/duplicate/
	// update/delete 的目标 KB 会被 allow-list 兜住；create 无源可约束，限定 allow-list
	// 的 key 建出的新 KB 落在其 allow-list 之外（同租户、无越权，只是建完自己管不到），
	// 空 allow-list 的 key 则是全租户 KB 管理、新建天然在范围内。KB 内容写入（文档/
	// 分块/FAQ/Tag/Wiki）由对应子路由的 ingest 能力控制，不在本组。
	kbgrp := r.Group("/knowledge-bases")
	kb := g.apiKeyGroup(kbgrp, apiKeyRetrieve(apiKeyFullAccess()))
	kbManagement := kb.With(apiKeyManageKnowledgeBases(apiKeyFullAccess()))
	{
		// 创建知识库 — JWT Contributor+；API key 需 manage_kbs 或 full-access。
		kbManagement.POST("", g.Contributor(), handler.CreateKnowledgeBase)
		// 获取知识库列表 — Viewer+ for JWT callers; retrieve-capable API keys pass via the gate.
		kb.GET("", g.Viewer(), handler.ListKnowledgeBases)
		// 获取知识库详情 — Viewer+ 且对 KB 有 read 权限
		kb.GET("/:id", g.KBAccessRead("id"), g.Viewer(), handler.GetKnowledgeBase)
		// 更新/删除知识库 — 两层正交鉴权，缺一不可：
		//   StrictKBAdmin   管「租户内」归属：非创建者的 Contributor 改不了
		//                   同事的 KB，成员 editor 授权也不放行（授权只给内容
		//                   读写）。KBAccessWrite 先跑并把执行租户改写为 KB
		//                   所属空间，因此跨租户共享 editor 在这里同样按
		//                   「创建者 OR Admin+」判定，不会交回下游。
		//   KBAccessWrite   管「跨租户」访问级：自有 KB 或被组织共享(editor)。
		// handler 内再按 permission/所有者租户做最终判定 —— 尤其 DeleteKnowledgeBase
		// 以调用者「自身」租户(c.Keys，未被 KBAccess 改写)校验 kb.TenantID，
		// 把删除锁死为「所有者租户 + Admin」，共享 editor 无法删除源 KB。
		kbManagement.PUT("/:id", g.KBAccessWrite("id"), g.StrictKBAdmin(), handler.UpdateKnowledgeBase)
		kbManagement.PATCH("/:id", g.KBAccessWrite("id"), g.StrictKBAdmin(), handler.PatchKnowledgeBase)
		// 立即重新生成知识库 AI 描述 — 与更新知识库同档鉴权；同步执行一次小模型调用。
		kbManagement.POST("/:id/profile/generate", g.KBAccessWrite("id"), g.StrictKBAdmin(),
			handler.GenerateKnowledgeBaseProfile)
		kbManagement.DELETE("/:id", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), handler.DeleteKnowledgeBase)
		// 置顶/取消置顶知识库 — 创建者本人 OR Admin+ 且对 KB 有 write 权限
		// Pin state is now per-(user, kb) (migration 000050). Anyone with
		// at least Viewer-level read access to the KB — including users
		// who reached it via a shared agent — may pin it for themselves;
		// no edit permission is required. The OwnedKBOrAdmin guard was
		// removed accordingly. The route still requires KB read access
		// so callers can't poke at KBs they can't see.
		kb.PUT("/:id/pin", g.KBAccessRead("id"), g.Viewer(), handler.TogglePinKnowledgeBase)
		// 混合搜索 — Viewer+ 且对 KB 有 read 权限 (read-only)
		// POST is preferred; GET with JSON body is kept for backward compatibility (#1727).
		kb.POST("/:id/hybrid-search", g.KBAccessRead("id"), g.Viewer(), handler.HybridSearch)
		kb.GET("/:id/hybrid-search", g.KBAccessRead("id"), g.Viewer(), handler.HybridSearch)
		// 拷贝知识库 — 产出新 KB，与 create 同档：JWT Contributor+，API key 需 manage_kbs 或 full-access。
		// 源 KB 通过 body 里的 source_id 传入（非 :id 路径参数），无法套用基于路径参数
		// 的 KBAccessRead，故源/目标 KB 的租户归属与 allow-list 校验在 handler 内完成
		// （requireTenantAPIKeyKnowledgeBases 会把 source_id/target_id 兜进 allow-list）。
		// 副本归调用者所有，不需要原 KB 的所有权。
		kbManagement.POST("/copy", g.Contributor(), handler.CopyKnowledgeBase)
		// 创建知识库副本 — 产出新 KB，与 create 同档：JWT Contributor+，API key 需 manage_kbs 或 full-access；
		// 且对源 KB 有 read 权限（KBAccessRead 会对限定 key 兜住源 KB）。只创建新的 KB 设置记录，不复制内容/索引/分享。
		kbManagement.POST("/:id/duplicate", g.KBAccessRead("id"), g.Contributor(), handler.DuplicateKnowledgeBase)
		// 获取知识库复制进度 — Viewer+；只读。manage_kbs（发起 copy 的 key）或
		// retrieve 均可轮询；任务按租户隔离（requireTaskProgressTenant），key 只能
		// 查本租户任务。
		kb.With(apiKeyRetrieve(apiKeyManageKnowledgeBases(apiKeyFullAccess()))).
			GET("/copy/progress/:task_id", g.Viewer(), handler.GetKBCloneProgress)
		// 获取可移动目标知识库列表 — Viewer+ 且对 KB 有 read 权限
		kb.GET("/:id/move-targets", g.KBAccessRead("id"), g.Viewer(), handler.ListMoveTargets)
	}
}

// RegisterImageAttrRoutes wires the global, read-only image-attribute registry
// that drives the KB editor's attribute panel.
//
// The registry is a single source of truth, so adding an attribute is a
// backend-only change (one registry row) and the UI follows automatically. It
// carries no KB id and needs only the Viewer role, so — like the other
// read-only KB-editor helpers GET /chunker/preview and GET
// /system/parser-engines — it is mounted at the top level rather than under
// the /knowledge-bases collection.
func RegisterImageAttrRoutes(r *gin.RouterGroup, handler *handler.KnowledgeBaseHandler, g *rbacGuards) {
	g.apiKeyRoute(r, http.MethodGet, "/image-attrs/schema",
		apiKeyRetrieve(apiKeyFullAccess()), g.Viewer(), handler.GetImageAttrsSchema)
	// Same shape and the same audience as the schema above: a read-only list of
	// what the settings panel can offer, with no KB id, so the Viewer role is
	// enough. Mounted here rather than under /knowledge-bases because neither
	// the list nor a pipeline id is knowledge-base-specific.
	g.apiKeyRoute(r, http.MethodGet, "/image-pipelines",
		apiKeyRetrieve(apiKeyFullAccess()), g.Viewer(), handler.GetImagePipelines)
	// The settings panel asks this while the user edits, so that a combination
	// the pipeline cannot run is pointed out before the save rather than
	// rejected by it. Read-only, global, and answered from the pipeline's own
	// rules, so only the Viewer role is required.
	g.apiKeyRoute(r, http.MethodPost, "/image-pipelines/validate",
		apiKeyRetrieve(apiKeyFullAccess()), g.Viewer(), handler.ValidateImagePipelines)
}

// RegisterKnowledgeBaseActivityRoutes exposes the read-only per-KB activity
// feed. It intentionally stays JWT-only: audit history is a sensitive owner
// surface and no existing workspace API-key capability grants audit access.
func RegisterKnowledgeBaseActivityRoutes(r *gin.RouterGroup, auditHandler *handler.AuditLogHandler, g *rbacGuards) {
	if auditHandler == nil {
		return
	}
	r.GET("/knowledge-bases/:id/activity",
		g.KBAccessRead("id"), g.OwnedKBOrAdmin(), auditHandler.ListKnowledgeBaseActivity)
}

// RegisterKnowledgeTagRoutes 注册知识库标签相关路由。
//
// Tags are KB metadata: Viewer reads, Contributor writes. Per-KB
// ownership granularity for tags is out of scope for PR 2; this is
// purely role-based.
func RegisterKnowledgeTagRoutes(r *gin.RouterGroup, tagHandler *handler.TagHandler, g *rbacGuards) {
	if tagHandler == nil {
		return
	}
	// Tags 是 KB 的子资源 — 创建/编辑/删除标签会改变 KB 内容的检索分类
	// 行为，应该与 KB 主体的"creator OR Admin+"矩阵一致，避免一个无
	// 关 Contributor 在他人 KB 里乱建/删标签影响 KB owner 的内容组织。
	kbTags := g.apiKeyGroup(r.Group("/knowledge-bases/:id/tags"), apiKeyIngest(apiKeyFullAccess()))
	kbTagsRead := kbTags.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		// KBAccessRead/Write resolve own/shared/agent-visible access and
		// rewrite the request's tenant context to the effective tenant
		// for the duration of the handler — so the handler no longer
		// needs its own effectiveCtxForKB helper.
		kbTagsRead.GET("", g.KBAccessRead("id"), g.Viewer(), tagHandler.ListTags)
		kbTags.POST("", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), tagHandler.CreateTag)
		kbTags.PUT("/:tag_id", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), tagHandler.UpdateTag)
		kbTags.DELETE("/:tag_id", g.KBAccessWrite("id"), g.OwnedKBOrAdmin(), tagHandler.DeleteTag)
	}
}

// RegisterWikiPageRoutes registers wiki page related routes.
//
// Wiki pages are KB content (wiki mode): reads are Viewer+ and gated by
// KBAccessRead (own / org-shared / via shared agent), matching FAQ /
// chunk / tag read routes. Content mutations (create/update/delete) and
// maintenance actions (rebuild-links, auto-fix, change issue status)
// honour per-KB ownership via OwnedWikiKBOrAdmin (PR 5, #1303): the URL
// :kb_id resolves directly to the owning KB so a Contributor who owns
// the KB can manage its wiki, while a non-owner Contributor gets 403.
func RegisterWikiPageRoutes(r *gin.RouterGroup, wikiHandler *handler.WikiPageHandler, g *rbacGuards) {
	wiki := g.apiKeyGroup(r.Group("/knowledgebase/:kb_id/wiki"), apiKeyIngest(apiKeyFullAccess()))
	wikiRead := wiki.With(apiKeyRetrieve(apiKeyFullAccess()))
	{
		// Page CRUD
		wikiRead.GET("/pages", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.ListPages)
		wiki.POST("/pages", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.CreatePage)
		wiki.PUT("/move-page", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.MovePage)
		wikiRead.GET("/pages/*slug", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.GetPage)
		wiki.PUT("/pages/*slug", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.UpdatePage)
		wiki.DELETE("/pages/*slug", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.DeletePage)

		// Revision history (slug is a catch-all like /pages; revert carries
		// the slug in the body for the same reason move-page does)
		wikiRead.GET("/revisions/*slug", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.ListRevisions)
		wiki.POST("/revert", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.RevertPage)

		// Folder tree (directory nodes)
		wikiRead.GET("/folders", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.ListFolders)
		wiki.POST("/folders", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.CreateFolder)
		wiki.PUT("/folders/:folder_id", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.UpdateFolder)
		wiki.DELETE("/folders/:folder_id", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.DeleteFolder)

		// Special pages
		wikiRead.GET("/index", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.GetIndex)

		// Graph and stats
		wikiRead.GET("/graph", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.GetGraph)
		wikiRead.GET("/stats", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.GetStats)

		// Search and maintenance
		wikiRead.GET("/search", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.SearchPages)
		wiki.POST("/rebuild-links", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.RebuildLinks)
		wikiRead.GET("/lint", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.Lint)
		wiki.POST("/auto-fix", g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.AutoFix)

		// Issues
		wikiRead.GET("/issues", g.KBAccessRead("kb_id"), g.Viewer(), wikiHandler.ListIssues)
		wiki.PUT("/issues/:issue_id/status",
			g.KBAccessWrite("kb_id"), g.OwnedWikiKBOrAdmin(), wikiHandler.UpdateIssueStatus)
	}

	wikiSearch := g.apiKeyGroup(r.Group("/wiki-search", g.Viewer()), apiKeyRetrieve(apiKeyFullAccess()))
	{
		wikiSearch.POST("", wikiHandler.SearchPagesAcross)
	}
}

// RegisterKnowledgeGrantRoutes wires per-KB member access management.
// Management is Admin+ only: a Contributor who owns a KB can edit its content
// but cannot change who else may read it. The routes live under the same
// manage_kbs API-key policy as the rest of the KB management group.
func RegisterKnowledgeGrantRoutes(r *gin.RouterGroup, h *handler.KBGrantHandler, g *rbacGuards) {
	if h == nil {
		return
	}
	kbgrp := r.Group("/knowledge-bases")
	kb := g.apiKeyGroup(kbgrp, apiKeyManageKnowledgeBases(apiKeyFullAccess()))
	{
		kb.GET("/:id/access", g.KBAccessRead("id"), g.Admin(), h.GetAccess)
		kb.PUT("/:id/grants/:user_id", g.KBAccessWrite("id"), g.Admin(), h.UpsertGrant)
		kb.DELETE("/:id/grants/:user_id", g.KBAccessWrite("id"), g.Admin(), h.DeleteGrant)
		kb.PATCH("/:id/access-mode", g.KBAccessWrite("id"), g.Admin(), h.SetAccessMode)
	}
}
