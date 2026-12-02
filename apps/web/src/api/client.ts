// HTTP 契约客户端：类型消费 api/http-api/openapi.yaml 的生成产物（ADR-0007）。
// 错误约定：非 2xx 抛 ApiError（稳定 code + message）；X-Trace-Id 始终记录最近值。
import type { components } from "./schema.gen";

export type Schemas = components["schemas"];
export type EventView = Schemas["EventView"];
export type Snapshot = Schemas["Snapshot"];
export type Executable = Schemas["Executable"];
export type CommandResponse = Schemas["CommandResponse"];
export type RoomSummary = Schemas["RoomSummary"];
export type ParticipantView = Schemas["ParticipantView"];
export type ManualExecutableRequest = Schemas["ManualExecutableRequest"];

/** 0.5.1 身份生命周期（ADR-0018，契约 api/http-api/openapi.yaml）。 */
export type IdentityAgent = Schemas["IdentityAgent"];
export type AgentLifecycleResult = Schemas["LifecycleResult"];
export type AgentEvent = Schemas["AgentEvent"];
export type AgentLifecycleAction = "suspend" | "resume" | "retire";

/** 0.5.2 职责模板（ADR-0019，契约 api/http-api/openapi.yaml）。 */
export type SlotSpecContent = Schemas["SlotSpecContent"];
export type SlotSpecCreate = Schemas["SlotSpecCreate"];
export type SlotSpecView = Schemas["SlotSpecView"];
export type SlotSpecSummary = Schemas["SlotSpecSummary"];
export type SlotInstanceCreate = Schemas["SlotInstanceCreate"];
export type SlotInstanceView = Schemas["SlotInstanceView"];
export type BindingView = Schemas["BindingView"];
export type BindingReleaseResult = Schemas["BindingReleaseResult"];
export type BindingEventView = Schemas["BindingEvent"];
/** 0.7.9 Slot 换 Agent 交接（ADR-0046）。 */
export type SlotHandoverReceipt = Schemas["SlotHandoverReceipt"];
export type SlotHandoverTransferredMission = Schemas["SlotHandoverTransferredMission"];
export type SlotHandoverNotTransferredMission = Schemas["SlotHandoverNotTransferredMission"];
/** 0.6.0 Mission 契约（ADR-0023，契约 api/http-api/openapi.yaml）。 */
export type MissionSummary = Schemas["MissionSummary"];
export type MissionView = Schemas["MissionView"];
export type MissionEvent = Schemas["MissionEvent"];
export type MissionCreateRequest = Schemas["MissionCreate"];
export type MissionReviseRequest = Schemas["MissionRevise"];
/** 0.6.2 执行上下文清单（ADR-0025）。 */
export type ContextManifestSummary = Schemas["ContextManifestSummary"];
export type ContextManifestView = Schemas["ContextManifestView"];
export type ContextLayerEntryView = Schemas["ContextLayerEntry"];
export type ContextReceiptView = Schemas["ContextReceiptView"];
export type ContextManifestBuildResult = Schemas["ContextManifestBuildResult"];
/** 0.6.3 本地 Environment / Runtime（ADR-0026）。 */
export type EnvironmentView = Schemas["EnvironmentView"];
export type EnvironmentCreate = Schemas["EnvironmentCreate"];
export type RuntimeView = Schemas["RuntimeView"];
export type RuntimeEvent = Schemas["RuntimeEvent"];
export type RuntimeSyncResult = Schemas["RuntimeSyncResult"];
/** 0.6.4 RuntimeLease（ADR-0027）。 */
export type RuntimeLeaseView = Schemas["RuntimeLeaseView"];
export type FenceCheckResult = Schemas["FenceCheckResult"];
/** 0.6.5 Mission 执行（ADR-0028）。 */
export type MissionRunView = Schemas["MissionRunView"];
export type MissionRunEvent = Schemas["MissionRunEvent"];
export type SchedulerStatus = Schemas["SchedulerStatus"];
/** 0.6.8 交付包（ADR-0031）：submit_result 不自动送验。 */
export type DeliveryPackageView = Schemas["DeliveryPackageView"];
export type ReturnNoticeView = Schemas["ReturnNoticeView"];
export type ReopenRequestView = Schemas["ReopenRequestView"];
export type ReopenSubmit = Schemas["ReopenSubmit"];
/** 0.6.12 责任交接（ADR-0035）：offer → accept | decline | revoke；承接回执随事件留痕。 */
export type HandoverSubmit = Schemas["HandoverSubmit"];
export type HandoverAccept = Schemas["HandoverAccept"];
export type HandoverResolve = Schemas["HandoverResolve"];
export type HandoverEventView = Schemas["HandoverEventView"];
export type DeliveryPackageSubmit = Schemas["DeliveryPackageSubmit"];
export type AcceptanceMappingEntry = Schemas["AcceptanceMappingEntry"];
/** 0.5.5 职责准入（ADR-0022）：授权档案与 readiness report。 */
export type AgentGrantView = Schemas["AgentGrantView"];
export type AgentGrantPut = Schemas["AgentGrantPut"];
export type ReadinessReportView = Schemas["ReadinessReportView"];
export type TaskItem = Schemas["TaskItem"];
export type SearchHit = Schemas["SearchHit"];
export type RuntimeOptions = Schemas["RuntimeOptions"];
export type HarnessUpdateCheck = Schemas["HarnessUpdateCheck"];
export type HarnessUpdateRun = Schemas["HarnessUpdateRun"];
/** zcode 账号登录（独立登录档——OAuth 账号 provider）。 */
export type HarnessAccountLoginStatus = Schemas["HarnessAccountLoginStatus"];
export type HarnessAccountLoginFamily = NonNullable<Schemas["HarnessAccountLoginRequest"]["family"]>;
export type HarnessAccountLoginEvent = {
  kind: "url" | "line" | "done" | "failed" | "idle";
  line?: string;
  url?: string;
  account?: string;
  model?: string;
  error?: string;
};
export type MemoryCapsule = NonNullable<NonNullable<components["schemas"]["MemoryView"]>["capsules"]>[number];
export type CuratedEntry = NonNullable<NonNullable<components["schemas"]["MemoryView"]>["curated"]>[number];
export type CuratedBudget = NonNullable<NonNullable<components["schemas"]["MemoryView"]>["curated_budget"]>;
export type ContextPanorama = Schemas["ContextPanorama"];
export type ReceiptItem = NonNullable<NonNullable<Schemas["ReceiptListView"]>["receipts"]>[number];

/** RFC-0014 文档面类型（契约 api/http-api/openapi.yaml）。 */
export type DocSummary = Schemas["DocSummary"];
export type DocState = Schemas["DocState"];
export type DocBlock = Schemas["DocBlock"];
export type DocRef = Schemas["DocRef"];
export type DocSearchHit = Schemas["DocSearchHit"];
export type DocCommandResponse = Schemas["DocCommandResponse"];
export type AttachedDoc = Schemas["AttachedDoc"];

/** RFC-0016 外部云文档面类型（契约 api/http-api/openapi.yaml）。 */
export type ExternalRef = Schemas["ExternalRef"];
export type ExtDocProviderView = Schemas["ExtDocProviderView"];
export type ExtDocSettingsDoc = Schemas["ExtDocSettingsDoc"];
export type ExtDocShare = Schemas["ExtDocShare"];
export type ExtDocLinkInfo = Schemas["ExtDocLinkInfo"];
export type ExtDocVerifyResult = Schemas["ExtDocVerifyResult"];
export type FeishuAuthorizeInfo = Schemas["FeishuAuthorizeInfo"];
/** provider 稳定标识。 */
export type ExtDocProviderID = "tencent_docs" | "feishu_docs";

/** RFC-0017 M2 表格交换类型（契约 api/http-api/openapi.yaml）。 */
export type SheetTransferPreview = Schemas["SheetTransferPreview"];
export type SheetTransferPreviewSheet = Schemas["SheetTransferPreviewSheet"];
export type SheetTransferIssue = Schemas["SheetTransferIssue"];
export type SheetTransferRecord = Schemas["SheetTransferRecord"];
export type SheetTransferUpdateDiffSheet = Schemas["SheetTransferUpdateDiffSheet"];
export type SheetTransferUpdatePreview = Schemas["SheetTransferUpdatePreview"];
export type SheetTransferBlockedPayload = { report?: SheetTransferIssue[] };

/** 文档命令种类（DocCommand.command_kind 封闭枚举）。 */
export type DocCommandKind =
  | "create_doc"
  | "rename_doc"
  | "commit_doc_revision"
  | "commit_sheet_revision"
  | "archive_doc"
  | "restore_doc"
  | "delete_doc"
  | "duplicate_doc";

/** RFC-0017 表格面类型（契约 api/http-api/openapi.yaml）。 */
export type SheetMetaView = Schemas["SheetMeta"];
export type SheetRangeView = Schemas["SheetRangeView"];
export type SheetCellView = Schemas["SheetCellView"];
export type SheetOp = Schemas["SheetOp"];
export type SheetCellWrite = Schemas["SheetCellWrite"];
export type SheetRangeBox = Schemas["SheetRange"];

/**
 * 修订批单条块操作（commit_doc_revision 载荷；契约
 * api/room-protocol/events/doc.revision_committed.schema.json）：
 * insert_after（block_id 锚点，null=文首；携带 block）/ append（block_id 恒
 * null，携带 block）/ replace（block_id + text）/ delete（block_id）。
 * 插入块的非空 block_id 服务端原样保留（空才分配）——编辑器自造稳定 ID。
 */
export interface DocOp {
  op: "insert_after" | "append" | "replace" | "delete";
  block_id: string | null;
  block?: DocBlock;
  text?: string;
}

/** 记忆查看面（GET /v1/rooms/{id}/memory）。 */
export interface MemoryView {
  room_id: string;
  capsules: MemoryCapsule[];
  capsule_budget: { budget_runes: number; injected_runes: number; injected_count: number; dropped_count: number };
  curated: CuratedEntry[];
  curated_budget: CuratedBudget;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  /** 409 文档命令冲突响应携带的当前态（RFC-0014 §2.3：version_conflict 时
   *  响应体另含 current_version + state——编辑器在新态上重放未提交 ops）。 */
  readonly docConflict?: { docID?: string; currentVersion?: number; state?: DocState };
  /** 错误响应的原始体（结构化附加面按 code 取用——如 sheet_transfer_blocked
   *  的 report 转换报告项）。 */
  readonly payload?: unknown;
  constructor(status: number, code: string, message: string, docConflict?: ApiError["docConflict"], payload?: unknown) {
    super(message);
    this.status = status;
    this.payload = payload;
    this.code = code;
    this.docConflict = docConflict;
  }
}

/** 最近一次命令响应的 trace id（开发者模式面板显示）。 */
export let lastTrace = "";

// Owner token（M2 写端点凭据）：同源 bootstrap 惰性获取、401 触发重试一次。
// 旧装配（无 token）bootstrap 404 → 保持 null，请求行为不变。
let ownerToken: string | null = null;
let bootstrapped = false;

async function ensureToken(): Promise<void> {
  if (bootstrapped) return;
  bootstrapped = true;
  try {
    const resp = await fetch("/v1/owner/bootstrap");
    if (resp.ok) {
      const d = (await resp.json()) as { token?: string };
      ownerToken = d.token ?? null;
    }
  } catch {
    ownerToken = null;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const doFetch = () => {
    const headers = new Headers(init?.headers);
    if (ownerToken && init?.method) {
      headers.set("X-Owner-Token", ownerToken);
    }
    return fetch(path, { ...init, headers });
  };
  let resp = await doFetch();
  if (resp.status === 401) {
    bootstrapped = false;
    await ensureToken();
    if (ownerToken) {
      resp = await doFetch();
    }
  }
  const trace = resp.headers.get("X-Trace-Id");
  if (trace) lastTrace = trace;
  const text = await resp.text();
  let body: unknown = undefined;
  if (text) {
    try {
      body = JSON.parse(text);
    } catch {
      body = undefined;
    }
  }
  if (!resp.ok) {
    const err = (body as { error?: { code?: string; message?: string } })?.error;
    let docConflict: ApiError["docConflict"];
    if (resp.status === 409) {
      const c = body as { doc_id?: string; current_version?: number; state?: DocState } | undefined;
      if (c?.state || c?.current_version !== undefined) {
        docConflict = { docID: c.doc_id, currentVersion: c.current_version, state: c.state };
      }
    }
    throw new ApiError(resp.status, err?.code ?? "unknown", err?.message ?? `HTTP ${resp.status}`, docConflict, body);
  }
  return body as T;
}

function post<T = CommandResponse>(path: string, payload: unknown): Promise<T> {
  return request<T>(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

function put<T>(path: string, payload: unknown): Promise<T> {
  return request<T>(path, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

/** UUIDv7（服务端幂等键契约：48bit 毫秒时间戳 + 版本/变体位 + 随机尾）。 */
export function uuidv7(): string {
  const rnd = new Uint8Array(9);
  crypto.getRandomValues(rnd);
  const hex = Array.from(rnd, (b) => b.toString(16).padStart(2, "0")).join("");
  const t = Date.now().toString(16).padStart(12, "0");
  return `${t.slice(0, 8)}-${t.slice(8, 12)}-7${hex.slice(0, 3)}-9${hex.slice(3, 6)}-${hex.slice(6, 18)}`;
}

function commandBody(kind: string, expectedVersion: number, payload: unknown) {
  return {
    command_kind: kind,
    expected_room_version: expectedVersion,
    idempotency_key: uuidv7(),
    issued_at: new Date().toISOString(),
    payload,
  };
}

/** 文档命令信封（RFC-0014 / ADR-0014：镜像房间命令纪律——幂等 + 文档级乐观并发）。 */
function docCommandBody(kind: DocCommandKind, expectedVersion: number, payload: unknown) {
  return {
    command_kind: kind,
    expected_doc_version: expectedVersion,
    idempotency_key: uuidv7(),
    issued_at: new Date().toISOString(),
    payload,
  };
}

export interface AgentSeatInfo {
  participant_id: string;
  adapter: string;
  display_name: string;
}

/** 已发现但未启用的可执行项（v1.24：选人页如实展示，指路设置）。 */
export interface DisabledAgentInfo {
  adapter: string;
  channel?: string;
  version?: string;
}

/** M4-0 备份摘要（GET/POST /v1/system/backups）。 */
export interface BackupSummary {
  backup_id: string;
  created_at: string;
  size_bytes: number;
}

/** OQ-B 设置族文档（M4-1 首员 run_timeout_seconds）。 */
export type SettingsDoc = Schemas["SettingsDoc"];

/** 0.7.5 Portable Agent Bundle 导出（范围选择 + 摘要 + 脱敏报告）。 */
export type AgentBundleExportView = Schemas["AgentBundleExportView"];
export type AgentBundleSummary = Schemas["AgentBundleSummary"];
export type AgentBundleExportRequest = Schemas["AgentBundleExportRequest"];

/** 0.7.6 Bundle 导入预检（安全校验 + 兼容性报告 + inactive 登记）。 */
export type BundleImportView = Schemas["BundleImportView"];
export type BundleImportSummary = Schemas["BundleImportSummary"];

/** 0.7.7 Bundle 激活（takeover/copy + ID 映射 + 计数）。 */
export type BundleActivationView = Schemas["BundleActivationView"];
export type BundleActivationRequest = Schemas["BundleActivationRequest"];

/** 0.7.8 Forget 影响报告与包删除视图。 */
export type MemoryDeletionReport = Schemas["MemoryDeletionReport"];

/** M4-5 监控源 + 运行态视图。 */
export type MonitorView = Schemas["MonitorView"];
export type MonitorCreate = Schemas["MonitorCreate"];

export const api = {
  agents(): Promise<{ agents: AgentSeatInfo[]; disabled?: DisabledAgentInfo[] }> {
    return request<{ agents: AgentSeatInfo[]; disabled?: DisabledAgentInfo[] }>("/v1/agents");
  },
  /** 0.7.5 Portable Agent Bundle 导出（ADR-0042）：创建（范围选择）/ 列表 / 详情。 */
  createAgentBundleExport(agentID: string, req: AgentBundleExportRequest): Promise<AgentBundleExportView> {
    return post(`/v1/agents/${encodeURIComponent(agentID)}/bundle-exports`, req);
  },
  listAgentBundleExports(agentID: string): Promise<{ exports: AgentBundleSummary[] }> {
    // method 显式携带——request 只在有 method 时附 X-Owner-Token，而这两面
    // 是 token 门内的受保护 GET（一审 #1：不带则 401 且重试也不带）。
    return request(`/v1/agents/${encodeURIComponent(agentID)}/bundle-exports`, { method: "GET" });
  },
  getAgentBundleExport(bundleID: string): Promise<AgentBundleExportView> {
    return request(`/v1/bundle-exports/${encodeURIComponent(bundleID)}`, { method: "GET" });
  },
  /** 0.7.6 Bundle 导入预检（ADR-0043）：上传 multipart（安全门→报告→inactive）/ 列表 / 详情。 */
  uploadBundleImport(file: File): Promise<BundleImportView> {
    const fd = new FormData();
    fd.append("file", file);
    return request("/v1/bundle-imports", {
      method: "POST",
      body: fd, // Content-Type 由浏览器带 multipart boundary；不经 JSON 序列化
    });
  },
  listBundleImports(): Promise<{ imports: BundleImportSummary[] }> {
    return request("/v1/bundle-imports", { method: "GET" });
  },
  getBundleImport(importID: string): Promise<BundleImportView> {
    return request(`/v1/bundle-imports/${encodeURIComponent(importID)}`, { method: "GET" });
  },
  /** 0.7.7 激活（ADR-0044）：takeover 须 confirm；已激活幂等返回既有结果。 */
  activateBundleImport(importID: string, req: BundleActivationRequest): Promise<BundleActivationView> {
    return post(`/v1/bundle-imports/${encodeURIComponent(importID)}/activation`, req);
  },
  /** 0.7.8 Forget（ADR-0045）：墓碑化 + 托管包扫描 → 影响报告。 */
  forgetMemoryItem(memoryID: string, note?: string): Promise<MemoryDeletionReport> {
    return post(`/v1/memory/items/${encodeURIComponent(memoryID)}/forget`, note ? { note } : {});
  },
  /** 0.7.8 包生命周期删除（ADR-0045）。 */
  deleteBundleExport(bundleID: string): Promise<unknown> {
    return request(`/v1/bundle-exports/${encodeURIComponent(bundleID)}`, { method: "DELETE" });
  },
  deleteBundleImport(importID: string): Promise<unknown> {
    return request(`/v1/bundle-imports/${encodeURIComponent(importID)}`, { method: "DELETE" });
  },
  listBackups(): Promise<{ backups: BackupSummary[] }> {
    return request<{ backups: BackupSummary[] }>("/v1/system/backups");
  },
  createBackup(): Promise<BackupSummary> {
    return post("/v1/system/backups", {});
  },
  requestRestore(backupID: string): Promise<{ restart_required: boolean }> {
    return post(`/v1/system/restore`, { backup_id: backupID, confirm: true });
  },
  diagnostics(): Promise<Record<string, unknown>> {
    return request<Record<string, unknown>>("/v1/system/diagnostics");
  },
  /** OQ-B 设置族（M4-1 首员）：run_timeout_seconds 读写（写后对新拉起的 run 即时生效）。 */
  settings(): Promise<SettingsDoc> {
    return request<SettingsDoc>("/v1/system/settings");
  },
  updateSettings(doc: SettingsDoc): Promise<SettingsDoc> {
    return put("/v1/system/settings", doc);
  },
  /** M4-5 监控面。 */
  monitors(): Promise<{ monitors: MonitorView[] }> {
    return request<{ monitors: MonitorView[] }>("/v1/monitors");
  },
  createMonitor(src: MonitorCreate): Promise<MonitorView> {
    return post<MonitorView>("/v1/monitors", src);
  },
  deleteMonitor(id: string): Promise<void> {
    return request<void>(`/v1/monitors/${encodeURIComponent(id)}`, { method: "DELETE" });
  },
  monitorAction(id: string, action: "enable" | "disable" | "check"): Promise<void> {
    return request<void>(`/v1/monitors/${encodeURIComponent(id)}/${action}`, { method: "POST" });
  },
  listRooms(): Promise<{ rooms: RoomSummary[] }> {
    return request<{ rooms: RoomSummary[] }>("/v1/rooms");
  },
  createRoom(displayName: string, agentsSel: string[] = []): Promise<CommandResponse> {
    return post("/v1/rooms", commandBody("create_room", 0, {
      display_name: displayName,
      ...(agentsSel.length > 0 ? { agents: agentsSel } : {}),
    }));
  },
  inviteAgent(roomID: string, version: number, participantID: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("invite_agent", version, { participant_id: participantID }),
    );
  },
  renameRoom(roomID: string, version: number, displayName: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("rename_room", version, { display_name: displayName }),
    );
  },
  postMessage(
    roomID: string,
    version: number,
    body: string,
    addressedTo: string[] = [],
    replyTo: string | null = null,
    attachments: string[] = [],
    refs: DocRef[] = [],
    externalRefs: ExternalRef[] = [],
  ): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("post_message", version, {
        body,
        reply_to: replyTo,
        addressed_to: addressedTo,
        relations: [],
        ...(attachments.length > 0 ? { attachments } : {}),
        // RFC-0014 §2.4：分享文档到房间 = 消息携带 doc_ref 描述子（服务端校验存在性）
        ...(refs.length > 0 ? { refs } : {}),
        // RFC-0015 §2.3：腾讯文档链接卡片描述子（服务端校验 host 白名单）
        ...(externalRefs.length > 0 ? { external_refs: externalRefs } : {}),
      }),
    );
  },
  /** RFC-0013 第一步：multipart 上传 → 令牌（进 postMessage attachments）。 */
  uploadAttachment(roomID: string, file: File): Promise<{ token: string; name: string; size_bytes: number }> {
    const fd = new FormData();
    fd.append("file", file);
    return request(`/v1/rooms/${encodeURIComponent(roomID)}/attachments`, {
      method: "POST",
      body: fd, // Content-Type 由浏览器带 multipart boundary；不经 JSON 序列化
    });
  },
  attachmentURL(roomID: string, attachmentID: string): string {
    return `/v1/rooms/${encodeURIComponent(roomID)}/attachments/${encodeURIComponent(attachmentID)}`;
  },
  proposeClosure(roomID: string, version: number, threadID: string | null, hint?: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("propose_closure", version, { thread_id: threadID, closure_hint: hint ?? null }),
    );
  },
  acceptClosure(roomID: string, version: number, closureID: string | null): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("accept_closure", version, { closure_id: closureID }),
    );
  },
  pauseRoom(roomID: string, version: number, reason: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("pause_room", version, { reason }),
    );
  },
  resumeRoom(roomID: string, version: number): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("resume_room", version, {}),
    );
  },
  /** M4-1 任务执行通道：发起独立执行（结果回传房间；assignee 须为支持执行的 agent 座位）。 */
  runTask(roomID: string, version: number, assignee: string, instruction: string, taskID?: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("run_task", version, { assignee, instruction, ...(taskID ? { task_id: taskID } : {}) }),
    );
  },
  cancelRun(roomID: string, version: number, runID: string, reason: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("cancel_run", version, { run_id: runID, reason }),
    );
  },
  deleteRoom(roomID: string, version: number, reason: string): Promise<CommandResponse> {
    // M3-6：reason 必填 1..280 字（删除不可逆、级联清库，理由留痕）。
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("delete_room", version, { reason }),
    );
  },
  endorseIntent(roomID: string, version: number, intentID: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("endorse_intent", version, { intent_id: intentID, effect: "grant" }),
    );
  },
  resolveTask(roomID: string, version: number, taskID: string, resolution: "delivered" | "dismissed", note?: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("resolve_task", version, { task_id: taskID, resolution, note: note ?? null }),
    );
  },
  editMemory(roomID: string, version: number, memoryID: string, edits: { conclusions?: string[]; assumptions?: string[]; curatedContent?: string }, note: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("edit_memory", version, {
        memory_id: memoryID,
        conclusions: edits.conclusions ?? null,
        assumptions: edits.assumptions ?? null,
        curated_content: edits.curatedContent ?? null,
        note,
      }),
    );
  },
  editCuratedMemory(roomID: string, version: number, entryID: string, content: string, note: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("edit_memory", version, {
        memory_id: entryID,
        conclusions: null,
        assumptions: null,
        curated_content: content,
        note,
      }),
    );
  },
  roomMemory(roomID: string): Promise<MemoryView> {
    return request<MemoryView>(`/v1/rooms/${encodeURIComponent(roomID)}/memory`);
  },
  roomContext(roomID: string): Promise<ContextPanorama> {
    return request<ContextPanorama>(`/v1/rooms/${encodeURIComponent(roomID)}/context`);
  },
  roomReceipts(roomID: string, limit = 20): Promise<{ room_id: string; receipts: ReceiptItem[] }> {
    return request(`/v1/rooms/${encodeURIComponent(roomID)}/receipts?limit=${limit}`);
  },
  searchMessages(roomID: string, q: string, actor?: string, limit = 20): Promise<{ hits: SearchHit[] }> {
    const params = new URLSearchParams({ q, limit: String(limit) });
    if (actor) params.set("actor", actor);
    return request(`/v1/rooms/${encodeURIComponent(roomID)}/search?${params.toString()}`);
  },
  snapshot(roomID: string): Promise<Snapshot> {
    return request<Snapshot>(`/v1/rooms/${encodeURIComponent(roomID)}/snapshot`);
  },
  executables(): Promise<{ executables: Executable[] }> {
    return request<{ executables: Executable[] }>("/v1/harness/executables");
  },
  /** 0.5.0 身份注册表（ADR-0017）：读取触发注册表→身份表惰性同步。 */
  identityAgents(): Promise<{ agents: IdentityAgent[] }> {
    return request<{ agents: IdentityAgent[] }>("/v1/identity/agents");
  },
  /** 0.5.1 生命周期事件流（ADR-0018）：升序审计面。 */
  identityAgentEvents(agentID: string): Promise<{ events: AgentEvent[] }> {
    return request<{ events: AgentEvent[] }>(`/v1/identity/agents/${encodeURIComponent(agentID)}/events`);
  },
  /** 0.5.2 职责模板谱系列表（ADR-0019）。 */
  listSlotSpecs(): Promise<{ specs: SlotSpecSummary[] }> {
    return request<{ specs: SlotSpecSummary[] }>("/v1/slots/specs");
  },
  /** 0.5.2 建职责模板谱系（首版 version=1）。 */
  createSlotSpec(req: SlotSpecCreate): Promise<SlotSpecView> {
    return post<SlotSpecView>("/v1/slots/specs", req);
  },
  /** 0.5.2 职责模板最新版本。 */
  getSlotSpec(slotSpecID: string): Promise<SlotSpecView> {
    return request(`/v1/slots/specs/${encodeURIComponent(slotSpecID)}`);
  },
  /** 0.5.2 职责模板全版本（升序，含内容）。 */
  listSlotSpecVersions(slotSpecID: string): Promise<{ versions: SlotSpecView[] }> {
    return request<{ versions: SlotSpecView[] }>(`/v1/slots/specs/${encodeURIComponent(slotSpecID)}/versions`);
  },
  /** 0.5.2 追加下一不可变版本。 */
  appendSlotSpecVersion(slotSpecID: string, req: SlotSpecContent): Promise<SlotSpecView> {
    return post<SlotSpecView>(`/v1/slots/specs/${encodeURIComponent(slotSpecID)}/versions`, req);
  },
  /** 0.5.3 职责实例列表（模板现势连接）。 */
  listSlotInstances(): Promise<{ instances: SlotInstanceView[] }> {
    return request<{ instances: SlotInstanceView[] }>("/v1/slots/instances");
  },
  /** 0.5.3 实例化职责（si_ ID + slotns_ 知识命名空间）。 */
  createSlotInstance(req: SlotInstanceCreate): Promise<SlotInstanceView> {
    return post<SlotInstanceView>("/v1/slots/instances", req);
  },
  getSlotInstance(slotInstanceID: string): Promise<SlotInstanceView> {
    return request(`/v1/slots/instances/${encodeURIComponent(slotInstanceID)}`);
  },
  /** 0.5.4 任职记录列表（可按实例过滤）。 */
  listSlotBindings(slotInstanceID?: string): Promise<{ bindings: BindingView[] }> {
    const q = slotInstanceID ? `?slot_instance_id=${encodeURIComponent(slotInstanceID)}` : "";
    return request(`/v1/slots/bindings${q}`);
  },
  /** 0.5.4 建任职（preparing → readiness 门 → ready；Agent 须 active）。 */
  prepareSlotBinding(req: { slot_instance_id: string; agent_id: string; slot_spec_version?: number }): Promise<BindingView> {
    return post("/v1/slots/bindings", req);
  },
  activateSlotBinding(bindingID: string): Promise<BindingView> {
    return post(`/v1/slots/bindings/${encodeURIComponent(bindingID)}/activate`, {});
  },
  /** 0.7.9 换 Agent 交接（ADR-0046：职责知识确认清单/在办转移 paused/私有记忆不复制；幂等重放返回当前态）。 */
  handoverSlotInstance(slotInstanceID: string, req: { new_agent_id: string; notes?: string }): Promise<SlotHandoverReceipt> {
    return post(`/v1/slots/instances/${encodeURIComponent(slotInstanceID)}/handover`, req);
  },
  releaseSlotBinding(bindingID: string, handoffNote?: string): Promise<BindingReleaseResult> {
    return post(`/v1/slots/bindings/${encodeURIComponent(bindingID)}/release`, handoffNote ? { handoff_note: handoffNote } : {});
  },
  /** 0.5.5 重试任职准备（blocked → preparing → 门 → ready/blocked）。 */
  retrySlotBinding(bindingID: string): Promise<BindingView> {
    return post(`/v1/slots/bindings/${encodeURIComponent(bindingID)}/retry`, {});
  },
  /** 0.5.5 任职事件流（blocked 缺失/降级清单读取）。 */
  listSlotBindingEvents(bindingID: string): Promise<{ events: BindingEventView[] }> {
    return request(`/v1/slots/bindings/${encodeURIComponent(bindingID)}/events`);
  },
  /** 0.5.5 授权档案读取（404 grant_not_found = 未设置，空授权安全缺省）。 */
  getSlotGrant(agentID: string): Promise<AgentGrantView> {
    return request(`/v1/slots/grants/${encodeURIComponent(agentID)}`);
  },
  /** 0.5.5 授权档案全量替换（显式空数组 = 清空）。 */
  putSlotGrant(agentID: string, req: AgentGrantPut): Promise<AgentGrantView> {
    return request(`/v1/slots/grants/${encodeURIComponent(agentID)}`, { method: "PUT", body: JSON.stringify(req) });
  },
  /** 0.6.1 网关解析（只预检不创建；blocked 也是 200 决策）。 */
  resolveDispatch(req: {
    kind: "create_mission";
    room_source: { room_id: string; task_id: string };
    owner_agent_id?: string;
    objective: string;
    scope: string;
    acceptance_criteria: string[];
    deliverable_specs: string[];
    source_refs: string[];
  }): Promise<import("./schema.gen").components["schemas"]["RouteDecisionView"]> {
    return post("/v1/dispatch/resolve", req);
  },
  /** 0.6.1 网关投递（复核 + 幂等 + 建契约 + 回执）。 */
  dispatchRequest(routeID: string, idempotencyKey: string, requestID?: string): Promise<import("./schema.gen").components["schemas"]["DispatchReceiptView"]> {
    return post("/v1/dispatch/dispatch", { route_id: routeID, idempotency_key: idempotencyKey, ...(requestID ? { request_id: requestID } : {}) });
  },
  /** 0.6.1 按幂等键查投递回执。 */
  getDispatchReceipt(idempotencyKey: string): Promise<import("./schema.gen").components["schemas"]["DispatchReceiptView"]> {
    return request(`/v1/dispatch/receipts?idempotency_key=${encodeURIComponent(idempotencyKey)}`);
  },
  /** 0.6.13 网关续接（RFC §10.3 mission_update / ADR-0036）：已交办任务卡追加
   * 要求——全量替换契约（owner 不变，换人走交接）；幂等键同键同载荷重放原回执。 */
  updateDispatch(req: {
    mission_id: string;
    expected_version: number;
    idempotency_key: string;
    request_id?: string;
    reason?: string;
    objective: string;
    scope: string;
    acceptance_criteria: string[];
    deliverable_specs: string[];
    source_refs: string[];
    return_targets?: string[];
    constraints?: string[];
    delegation?: { allowed: string[]; max_depth: number };
    reviewer?: string;
    budget?: { concurrency: number; max_runs: number; max_wall_clock_seconds: number; max_retries: number; max_delegation_depth: number };
  }): Promise<import("./schema.gen").components["schemas"]["DispatchReceiptView"]> {
    return post("/v1/dispatch/update", req);
  },
  /** 0.6.0 Mission 契约列表（创建序摘要）。 */
  listMissions(): Promise<{ missions: MissionSummary[] }> {
    return request("/v1/missions");
  },
  /** 0.7.0 分域记忆列表（namespace 必填隔离；创建序降序 + 游标）。 */
  listMemoryItems(params: {
    namespace: "agent" | "room" | "workspace" | "mission" | "slot";
    scope_id?: string;
    kind?: "semantic" | "episodic" | "procedural";
    status?: "active" | "proposed" | "superseded";
    limit?: number;
    before?: string;
    include_expired?: boolean;
    q?: string;
  }): Promise<import("./schema.gen").components["schemas"]["MemoryItemListView"]> {
    const qs = new URLSearchParams({ namespace: params.namespace });
    if (params.scope_id) qs.set("scope_id", params.scope_id);
    if (params.kind) qs.set("kind", params.kind);
    if (params.status) qs.set("status", params.status);
    if (params.limit) qs.set("limit", String(params.limit));
    if (params.before) qs.set("before", params.before);
    if (params.include_expired) qs.set("include_expired", "true");
    if (params.q?.trim()) qs.set("q", params.q.trim());
    return request(`/v1/memory/items?${qs.toString()}`);
  },
  /** 0.7.0 写入分域记忆项（显式写入面——人工记忆操作或系统事实记录）。 */
  createMemoryItem(req: import("./schema.gen").components["schemas"]["MemoryItemCreateRequest"]): Promise<import("./schema.gen").components["schemas"]["MemoryItemView"]> {
    return post("/v1/memory/items", req);
  },
  /** 0.7.0 记忆项单查。 */
  getMemoryItem(memoryID: string): Promise<import("./schema.gen").components["schemas"]["MemoryItemView"]> {
    return request(`/v1/memory/items/${encodeURIComponent(memoryID)}`);
  },
  /** 0.7.1 策展接受（proposed → active；已 active 幂等）。 */
  acceptMemoryItem(memoryID: string): Promise<import("./schema.gen").components["schemas"]["MemoryItemView"]> {
    return post(`/v1/memory/items/${encodeURIComponent(memoryID)}/accept`, {});
  },
  /** 0.7.1 候选否决 / active 撤回（→ superseded 终结）。 */
  rejectMemoryItem(memoryID: string, note?: string): Promise<import("./schema.gen").components["schemas"]["MemoryItemView"]> {
    return post(`/v1/memory/items/${encodeURIComponent(memoryID)}/reject`, note ? { note } : {});
  },
  /** 0.7.1 原位修订（CAS + 版本递增 + edit_history）。 */
  reviseMemoryItem(memoryID: string, req: Partial<{ title: string; content: string; source_refs: string[]; observed_at: string; valid_from: string; valid_to: string; sensitivity: "normal" | "sensitive"; confidence: number; note: string }> & { expected_version: number }): Promise<import("./schema.gen").components["schemas"]["MemoryItemView"]> {
    return post(`/v1/memory/items/${encodeURIComponent(memoryID)}/revise`, req);
  },
  /** 0.7.1 显式替代（单事务双动作：旧终结 + 新条目 supersedes 链）。 */
  supersedeMemoryItem(memoryID: string, req: { expected_version: number; note?: string; replacement: import("./schema.gen").components["schemas"]["MemoryItemCreateRequest"] }): Promise<import("./schema.gen").components["schemas"]["MemoryItemSupersedeResult"]> {
    return post(`/v1/memory/items/${encodeURIComponent(memoryID)}/supersede`, req);
  },
  /** 0.6.0 创建契约（完备 → ready；缺失 → draft）。 */
  createMission(req: MissionCreateRequest): Promise<MissionView> {
    return post("/v1/missions", req);
  },
  getMission(missionID: string): Promise<MissionView> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}`);
  },
  /** 0.6.0 修订契约（全量替换 + 版本追加；expected_version CAS）。 */
  reviseMission(missionID: string, req: MissionReviseRequest): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/revise`, req);
  },
  /** 0.6.6 取消（两段）：响应可为 canceled（已停止/无在途）或 canceling（停止进行中——轮询/续驱）。 */
  cancelMission(missionID: string, expectedVersion: number, reason?: string): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/cancel`, {
      expected_version: expectedVersion,
      ...(reason ? { reason } : {}),
    });
  },
  /** 0.6.7 核验处置 unknown Run（ADR-0030）：状态保持 unknown，处置事实落 resolution；Mission waiting → ready|draft。 */
  resolveMissionRun(runID: string, outcome: "verified_completed" | "verified_failed" | "discarded", note?: string): Promise<MissionRunView> {
    return post(`/v1/mission-runs/${encodeURIComponent(runID)}/resolve`, {
      outcome,
      ...(note ? { note } : {}),
    });
  },
  /** 0.6.6 暂停：ready|running|waiting → paused（阻止新调度 + 在途 Run 安全边界停止）。 */
  pauseMission(missionID: string, expectedVersion: number, reason?: string): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/pause`, {
      expected_version: expectedVersion,
      ...(reason ? { reason } : {}),
    });
  },
  /** 0.6.9 提请验收（request_review：必需项检查 → reviewing + review_package_id；缺项 409 携清单）。 */
  requestMissionReview(missionID: string, expectedVersion: number, packageID: string): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/request-review`, {
      expected_version: expectedVersion,
      package_id: packageID,
    });
  },
  /** 0.6.9 验收裁定（review_mission：accepted 终态 | returned 回 ready）。 */
  reviewMission(
    missionID: string,
    expectedVersion: number,
    req: { decision: "accepted" | "returned"; reviewRound: number; reviewer?: string; reason?: string; item_notes?: { criterion: string; note: string }[] },
  ): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/review`, {
      expected_version: expectedVersion,
      review_round: req.reviewRound,
      decision: req.decision,
      ...(req.reviewer ? { reviewer: req.reviewer } : {}),
      ...(req.reason ? { reason: req.reason } : {}),
      ...(req.item_notes ? { item_notes: req.item_notes } : {}),
    });
  },
  /** 0.6.6 恢复：paused → ready（调度器自动拾取）。 */
  resumeMission(missionID: string, expectedVersion: number): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/resume`, {
      expected_version: expectedVersion,
    });
  },
  listMissionVersions(missionID: string): Promise<{ versions: MissionView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/versions`);
  },
  listMissionEvents(missionID: string): Promise<{ events: MissionEvent[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/events`);
  },
  /** 0.6.5 手动调度一次执行（同步面——返回时 Run 已终态）。 */
  createMissionRun(missionID: string): Promise<MissionRunView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/runs`, {});
  },
  listMissionRuns(missionID: string): Promise<{ runs: MissionRunView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/runs`);
  },
  getMissionRun(runID: string): Promise<MissionRunView> {
    return request(`/v1/mission-runs/${encodeURIComponent(runID)}`);
  },
  getMissionRunEvents(runID: string): Promise<{ events: MissionRunEvent[] }> {
    return request(`/v1/mission-runs/${encodeURIComponent(runID)}/events`);
  },
  getSchedulerStatus(): Promise<SchedulerStatus> {
    return request("/v1/scheduler/status");
  },
  /** 0.6.8 提交交付包（submit_result——对 Mission 零副作用，不自动送验）。 */
  submitDeliveryPackage(missionID: string, req: DeliveryPackageSubmit): Promise<DeliveryPackageView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/delivery-packages`, req);
  },
  listDeliveryPackages(missionID: string): Promise<{ packages: DeliveryPackageView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/delivery-packages`);
  },
  getDeliveryPackage(packageID: string): Promise<DeliveryPackageView> {
    return request(`/v1/delivery-packages/${encodeURIComponent(packageID)}`);
  },
  /** 0.6.10 回房通知台账（ADR-0033）——每条来源事件恰一行（持久、去重、可审计）。 */
  listMissionReturnNotices(missionID: string): Promise<{ notices: ReturnNoticeView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/return-notices`);
  },
  /** 0.6.11 决策重开请求（ADR-0034）：记录 + 暂停受影响 + 交回 Room。 */
  submitReopenRequest(missionID: string, req: ReopenSubmit): Promise<ReopenRequestView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/reopen-request`, req);
  },
  listReopenRequests(missionID: string): Promise<{ requests: ReopenRequestView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/reopen-requests`);
  },
  /** 0.6.12 责任交接（ADR-0035）：发起（pending 置位、owner 不变）→ 承接（owner 翻转 + 回执）| 婉拒 | 撤回。 */
  offerMissionHandover(missionID: string, req: HandoverSubmit): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/handover`, req);
  },
  /** offer_id 锚（0.6.12 审校 #1）：绑定所见发起——撤回改派后旧请求 409。 */
  /** offer_id 锚（0.6.12 审校 #1）：绑定所见发起——撤回改派后旧请求 409。 */
  /** offer_id 锚（0.6.12 审校 #1）：绑定所见发起——撤回改派后旧请求 409。 */
  acceptMissionHandover(missionID: string, req: HandoverAccept): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/handover/accept`, req);
  },
  declineMissionHandover(missionID: string, req: HandoverResolve): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/handover/decline`, req);
  },
  revokeMissionHandover(missionID: string, req: HandoverResolve): Promise<MissionView> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/handover/revoke`, req);
  },
  listMissionHandovers(missionID: string): Promise<{ events: HandoverEventView[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/handovers`);
  },
  /** 0.6.2 执行上下文清单历史（摘要，创建序倒序——各时点"会交付什么"）。 */
  listContextManifests(missionID: string): Promise<{ manifests: ContextManifestSummary[] }> {
    return request(`/v1/missions/${encodeURIComponent(missionID)}/context-manifests`);
  },
  /** 0.6.2 装配并存档（blocked 恒 200 携 reason_code；同状态重建 replayed=true）。 */
  buildContextManifest(missionID: string, bindingID: string): Promise<ContextManifestBuildResult> {
    return post(`/v1/missions/${encodeURIComponent(missionID)}/context-manifests`, { binding_id: bindingID });
  },
  getContextManifest(manifestID: string): Promise<ContextManifestView> {
    return request(`/v1/context-manifests/${encodeURIComponent(manifestID)}`);
  },
  /** 0.6.3 本地 Environment / Runtime（ADR-0026）：发现同步（幂等——既有行只刷事实）。 */
  syncRuntimes(): Promise<RuntimeSyncResult> {
    return post("/v1/runtimes/sync", {});
  },
  listRuntimes(): Promise<{ runtimes: RuntimeView[] }> {
    return request("/v1/runtimes");
  },
  getRuntime(runtimeID: string): Promise<RuntimeView> {
    return request(`/v1/runtimes/${encodeURIComponent(runtimeID)}`);
  },
  getRuntimeEvents(runtimeID: string): Promise<{ events: RuntimeEvent[] }> {
    return request(`/v1/runtimes/${encodeURIComponent(runtimeID)}/events`);
  },
  /** 实时探测（unhealthy 恒 200——结果是数据不是错误）。 */
  healthCheckRuntime(runtimeID: string): Promise<RuntimeView> {
    return post(`/v1/runtimes/${encodeURIComponent(runtimeID)}/health-check`, {});
  },
  /** 准备（environment_id 缺省默认环境；ready/unhealthy 恒 200）。 */
  prepareRuntime(runtimeID: string, environmentID?: string): Promise<RuntimeView> {
    return post(`/v1/runtimes/${encodeURIComponent(runtimeID)}/prepare`, environmentID ? { environment_id: environmentID } : {});
  },
  listEnvironments(): Promise<{ environments: EnvironmentView[] }> {
    return request("/v1/environments");
  },
  createEnvironment(req: EnvironmentCreate): Promise<EnvironmentView> {
    return post("/v1/environments", req);
  },
  getEnvironment(environmentID: string): Promise<EnvironmentView> {
    return request(`/v1/environments/${encodeURIComponent(environmentID)}`);
  },
  /** 0.6.4 RuntimeLease（ADR-0027）：领取（互斥 409 可见——容量/工作区独占）。 */
  acquireRuntimeLease(req: { runtime_id: string; mission_id: string; ttl_seconds?: number }): Promise<RuntimeLeaseView> {
    return post("/v1/runtime-leases", req);
  },
  listRuntimeLeases(state?: string, runtimeID?: string): Promise<{ leases: RuntimeLeaseView[] }> {
    const q = new URLSearchParams();
    if (state) q.set("state", state);
    if (runtimeID) q.set("runtime_id", runtimeID);
    const qs = q.toString();
    return request(`/v1/runtime-leases${qs ? "?" + qs : ""}`);
  },
  getRuntimeLease(leaseID: string): Promise<RuntimeLeaseView> {
    return request(`/v1/runtime-leases/${encodeURIComponent(leaseID)}`);
  },
  /** 续租（心跳——从现在起延长；缺省 3600s）。 */
  renewRuntimeLease(leaseID: string, ttlSeconds?: number): Promise<RuntimeLeaseView> {
    return post(`/v1/runtime-leases/${encodeURIComponent(leaseID)}/renew`, ttlSeconds ? { ttl_seconds: ttlSeconds } : {});
  },
  /** 释放（终态——代次自此失效，围栏令牌不可再用）。 */
  releaseRuntimeLease(leaseID: string): Promise<RuntimeLeaseView> {
    return post(`/v1/runtime-leases/${encodeURIComponent(leaseID)}/release`, {});
  },
  /** 围栏校验（恒 200 携 valid/reason——0.6.5 结果提交消费）。 */
  checkRuntimeLeaseFence(leaseID: string, fenceToken: string): Promise<FenceCheckResult> {
    return post(`/v1/runtime-leases/${encodeURIComponent(leaseID)}/check-fence`, { fence_token: fenceToken });
  },
  /** 0.5.5 准入试算（只读无副作用；未就绪也是 200——报告不是错误）。 */
  getSlotReadiness(instanceID: string, agentID: string, version?: number): Promise<ReadinessReportView> {
    const q = new URLSearchParams({ agent_id: agentID });
    if (version !== undefined) q.set("slot_spec_version", String(version));
    return request(`/v1/slots/instances/${encodeURIComponent(instanceID)}/readiness?${q.toString()}`);
  },
  /** 0.5.1 生命周期转移（ADR-0018）：suspend/resume/retire（retire 经承诺门）。 */
  transitionAgent(agentID: string, action: AgentLifecycleAction, reason?: string): Promise<AgentLifecycleResult> {
    return post<AgentLifecycleResult>(`/v1/identity/agents/${encodeURIComponent(agentID)}/lifecycle`, {
      action,
      ...(reason ? { reason } : {}),
    });
  },
  registerExecutable(req: ManualExecutableRequest): Promise<{ status: string }> {
    return post<{ status: string }>(`/v1/harness/executables`, req);
  },
  setEnabled(id: string, enabled: boolean): Promise<{ status: string; enabled: boolean }> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}/${enabled ? "enable" : "disable"}`, {
      method: "POST",
    });
  },
  /** 生成与内部评估运行参数：主字段全量替换；评估字段空串清除。 */
  updateExecutable(id: string, model: string, reasoningEffort: string, evalModel: string, evalReasoningEffort: string): Promise<{ status: string }> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        model,
        reasoning_effort: reasoningEffort,
        eval_model: evalModel,
        eval_reasoning_effort: evalReasoningEffort,
      }),
    });
  },
  /** 模型候选与强度能力面（固定下拉或模型动态自由输入）。 */
  executableModels(id: string): Promise<RuntimeOptions> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}/models`);
  },
  /** 0.4.1 版本检测：对照上游最新版（npm 分发面经登录 shell 实查，缓存 30 分钟）。 */
  executableUpdateCheck(id: string): Promise<HarnessUpdateCheck> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}/update-check`);
  },
  /** 0.4.1 启动 CLI 更新任务（202 异步受理；过程经 .../update/stream SSE 可视化）。 */
  executableUpdate(id: string): Promise<{ status: string }> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}/update`, {
      method: "POST",
    });
  },
  /** zcode 账号登录状态（独立登录档；非 zcode 实例 supported=false——界面不呈现登录块）。 */
  executableAccountLogin(id: string): Promise<HarnessAccountLoginStatus> {
    return request(`/v1/harness/executables/${encodeURIComponent(id)}/account-login`);
  },
  /** 启动 zcode 账号登录任务（202 异步受理；授权链接与结果经 .../account-login/stream SSE 可视化）。 */
  executableAccountLoginStart(id: string, family: HarnessAccountLoginFamily): Promise<{ status: string }> {
    return post<{ status: string }>(`/v1/harness/executables/${encodeURIComponent(id)}/account-login`, { family });
  },
  debugState(roomID: string): Promise<unknown> {
    return request(`/v1/debug/rooms/${encodeURIComponent(roomID)}/state`);
  },
  debugEvents(roomID: string): Promise<unknown> {
    return request(`/v1/debug/rooms/${encodeURIComponent(roomID)}/events`);
  },
  debugWaves(roomID: string, cursor?: string): Promise<unknown> {
    const q = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
    return request(`/v1/debug/rooms/${encodeURIComponent(roomID)}/waves${q}`);
  },
  // ---- RFC-0014 文档面 ----
  /** 文档列表（§2.8 主页：updated_at 倒序；created_by/status 服务端筛选）。 */
  listDocs(filter: { createdBy?: string; status?: "active" | "archived" } = {}): Promise<{ docs: DocSummary[] }> {
    const params = new URLSearchParams();
    if (filter.createdBy) params.set("created_by", filter.createdBy);
    if (filter.status) params.set("status", filter.status);
    const q = params.toString();
    return request<{ docs: DocSummary[] }>(`/v1/docs${q ? `?${q}` : ""}`);
  },
  /** 文档快照（当前态：标题/版本/状态/块清单）。 */
  getDoc(docID: string): Promise<DocState> {
    return request<DocState>(`/v1/docs/${encodeURIComponent(docID)}`);
  },
  /** 创建文档（create_doc 命令便捷包装；doc_id 服务端分配；format=spreadsheet
   *  建表格资产——内容经 commit_sheet_revision）。 */
  createDoc(title: string, initialBlocks?: DocBlock[], format: "markdown" | "spreadsheet" = "markdown"): Promise<DocCommandResponse> {
    return post<DocCommandResponse>(
      "/v1/docs",
      docCommandBody("create_doc", 0, {
        title,
        format,
        ...(format === "markdown" && initialBlocks && initialBlocks.length > 0 ? { initial_blocks: initialBlocks } : {}),
      }),
    );
  },
  /** 文档命令统一入口（rename/archive/restore/delete/duplicate 等；409 经 ApiError.docConflict 携带当前态）。 */
  docCommand(docID: string, kind: DocCommandKind, expectedVersion: number, payload: unknown): Promise<DocCommandResponse> {
    return post<DocCommandResponse>(
      `/v1/docs/${encodeURIComponent(docID)}/commands`,
      docCommandBody(kind, expectedVersion, payload),
    );
  },
  /** 修订批（§2.3：base_version CAS；ops 为一批块操作——编辑器防抖聚合产物）。 */
  commitDocRevision(docID: string, baseVersion: number, ops: DocOp[], note?: string): Promise<DocCommandResponse> {
    return post<DocCommandResponse>(
      `/v1/docs/${encodeURIComponent(docID)}/commands`,
      docCommandBody("commit_doc_revision", baseVersion, {
        base_version: baseVersion,
        ops,
        ...(note ? { note } : {}),
      }),
    );
  },
  // ---- RFC-0017 表格面 ----
  /** 表格修订批（归一化在服务端：结构插删连带公式改写；409 同 docConflict）。 */
  commitSheetRevision(docID: string, baseVersion: number, ops: SheetOp[], note?: string): Promise<DocCommandResponse> {
    return post<DocCommandResponse>(
      `/v1/docs/${encodeURIComponent(docID)}/commands`,
      docCommandBody("commit_sheet_revision", baseVersion, {
        base_version: baseVersion,
        ops,
        ...(note ? { note } : {}),
      }),
    );
  },
  /** 工作表元信息清单。 */
  listDocSheets(docID: string): Promise<{ doc_id: string; version: number; sheets: SheetMetaView[] }> {
    return request(`/v1/docs/${encodeURIComponent(docID)}/sheets`);
  },
  /** 有界区域读取（range 缺省 = used range ≤10000 格；公式格携服务端派生值）。 */
  getDocSheetRange(docID: string, sheetID: string, range?: string): Promise<SheetRangeView> {
    const q = range ? `?range=${encodeURIComponent(range)}` : "";
    return request<SheetRangeView>(`/v1/docs/${encodeURIComponent(docID)}/sheets/${encodeURIComponent(sheetID)}/range${q}`);
  },
  /** 文档全文检索（FTS5 trigram；CJK ≥3 字子串语义）。 */
  searchDocs(q: string, limit = 20): Promise<{ hits: DocSearchHit[] }> {
    const params = new URLSearchParams({ q, limit: String(limit) });
    return request<{ hits: DocSearchHit[] }>(`/v1/docs/search?${params.toString()}`);
  },
  /** 导出下载地址（markdown → .md；spreadsheet → 指定工作表 .csv，缺省首表）。 */
  exportDocUrl(docID: string, sheetID?: string): string {
    const q = sheetID ? `?sheet_id=${encodeURIComponent(sheetID)}` : "";
    return `/v1/docs/${encodeURIComponent(docID)}/export${q}`;
  },
  /** §2.4 房间文档附着/解除（房间命令；附着不复制不锁定，重复/未附着 = 幂等空操作）。 */
  attachDoc(roomID: string, version: number, docID: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("attach_doc_to_room", version, { doc_id: docID }),
    );
  },
  detachDoc(roomID: string, version: number, docID: string): Promise<CommandResponse> {
    return post(
      `/v1/rooms/${encodeURIComponent(roomID)}/commands`,
      commandBody("detach_doc_from_room", version, { doc_id: docID }),
    );
  },
  // ---- RFC-0016 外部云文档面（多 provider：腾讯/飞书） ----
  /** provider 清单与凭据状态（设置页数据源；404 = 未装配）。 */
  listExtDocProviders(): Promise<{ providers: ExtDocProviderView[] }> {
    return request<{ providers: ExtDocProviderView[] }>("/v1/extdocs/providers");
  },
  /** 凭据状态（不含任何凭据值）。 */
  getExtDocSettings(provider: ExtDocProviderID): Promise<ExtDocSettingsDoc> {
    return request<ExtDocSettingsDoc>(`/v1/extdocs/${provider}/settings`);
  },
  /** 写入/清除凭据（tencent: token；feishu: app_id+app_secret；空 = 清除）。 */
  updateExtDocSettings(provider: ExtDocProviderID, creds: { token?: string; app_id?: string; app_secret?: string }): Promise<ExtDocSettingsDoc> {
    return put<ExtDocSettingsDoc>(`/v1/extdocs/${provider}/settings`, creds);
  },
  /** 验证凭据（业务失败也 200——ok=false 携带上游码）。 */
  verifyExtDoc(provider: ExtDocProviderID): Promise<ExtDocVerifyResult> {
    return post<ExtDocVerifyResult>(`/v1/extdocs/${provider}/verify`, {});
  },
  /** 共享映射列表（双过滤可选；供 per-provider 徽标态）。 */
  listExtDocShares(filter: { docID?: string; provider?: ExtDocProviderID } = {}): Promise<{ shares: ExtDocShare[] }> {
    const params = new URLSearchParams();
    if (filter.docID) params.set("doc_id", filter.docID);
    if (filter.provider) params.set("provider", filter.provider);
    const q = params.toString();
    return request<{ shares: ExtDocShare[] }>(`/v1/extdocs/shares${q ? `?${q}` : ""}`);
  },
  /** 共享文档（快照；409 extdocs_already_shared 携带现有映射）。 */
  shareDocToExt(docID: string, provider: ExtDocProviderID, force = false): Promise<ExtDocShare> {
    return post<ExtDocShare>("/v1/extdocs/shares", { doc_id: docID, provider, force });
  },
  /** 解除共享映射（仅本地记忆；远端文档保留）。 */
  deleteExtDocShare(docID: string, provider: ExtDocProviderID): Promise<{ deleted: boolean }> {
    return request<{ deleted: boolean }>(`/v1/extdocs/shares/${encodeURIComponent(docID)}?provider=${provider}`, { method: "DELETE" });
  },
  /** 解析外部文档链接（host 分派 provider；非白名单 400）。 */
  resolveExtDocLink(url: string): Promise<ExtDocLinkInfo> {
    return post<ExtDocLinkInfo>("/v1/extdocs/resolve", { url });
  },
  /** 飞书授权页 URL（须先保存 app_id/app_secret）。 */
  feishuAuthorizeURL(): Promise<FeishuAuthorizeInfo> {
    return request<FeishuAuthorizeInfo>("/v1/extdocs/feishu/authorize");
  },
  /** 桌面壳系统浏览器打开外链（WebView 不处理 window.open 的兜底；服务端形态
   *  无此端点，404 抛 ApiError）。 */
  shellOpenExternal(url: string): Promise<{ opened: boolean }> {
    return post<{ opened: boolean }>("/v1/shell/open-external", { url });
  },
  /** 飞书授权码换取 token（粘 code 路径）。 */
  feishuOAuthCallback(code: string): Promise<ExtDocSettingsDoc> {
    return post<ExtDocSettingsDoc>("/v1/extdocs/feishu/callback", { code });
  },

  // ---- RFC-0017 M2 表格手动交换（副本语义） ----
  /** 交换预览：导入给 url（provider 可缺省按 host 分派）；导出给 doc_id+provider。
   *  返回每表摘要 + 全部转换损失项 + 防偷换锚点（snapshot_hash / source_version）。 */
  previewSheetTransfer(req: {
    direction: "import" | "export";
    provider?: ExtDocProviderID;
    url?: string;
    doc_id?: string;
    sheet_names?: string[];
  }): Promise<SheetTransferPreview> {
    return post<SheetTransferPreview>("/v1/extdocs/sheet-transfers/preview", req);
  },
  /** 执行交换（同步有界）：导入建本地新表格 / 导出建云端新副本。幂等键同值重放
   *  返回既有记录。409 sheet_transfer_stale_preview = 源已变化须重新预览。 */
  executeSheetTransfer(req: {
    direction: "import" | "export";
    provider?: ExtDocProviderID;
    url?: string;
    doc_id?: string;
    sheet_names?: string[];
    snapshot_hash?: string;
    source_version?: number;
    idempotency_key: string;
  }): Promise<SheetTransferRecord> {
    return post<SheetTransferRecord>("/v1/extdocs/sheet-transfers", req);
  },
  // ---- RFC-0017 M3 回写（更新已有远端目标） ----
  /** 回写预览：目标 vs 本地差异摘要 + target_hash 锚点。409 blocked 携报告项。 */
  previewSheetTransferUpdate(req: {
    doc_id: string;
    provider: ExtDocProviderID;
    external_url: string;
    sheet_names?: string[];
  }): Promise<SheetTransferUpdatePreview> {
    return post<SheetTransferUpdatePreview>("/v1/extdocs/sheet-transfers/update/preview", req);
  },
  /** 执行回写（异步分块；202 受理）。轮询单条记录取进度；取消/续跑见下。 */
  executeSheetTransferUpdate(req: {
    doc_id: string;
    provider: ExtDocProviderID;
    external_url: string;
    sheet_names?: string[];
    target_hash?: string;
    source_version?: number;
    idempotency_key: string;
  }): Promise<SheetTransferRecord> {
    return post<SheetTransferRecord>("/v1/extdocs/sheet-transfers/update", req);
  },
  /** 单条记录（update 进度轮询）。 */
  getSheetTransfer(transferID: string): Promise<SheetTransferRecord> {
    return request<SheetTransferRecord>(`/v1/extdocs/sheet-transfers/by-id/${encodeURIComponent(transferID)}`);
  },
  /** 取消执行中的回写（块间生效；已写保留 → partial；终态幂等返回）。 */
  cancelSheetTransfer(transferID: string): Promise<SheetTransferRecord> {
    return post<SheetTransferRecord>(`/v1/extdocs/sheet-transfers/by-id/${encodeURIComponent(transferID)}/cancel`, {});
  },
  /** 续跑 partial/canceled/unknown（校验未写区域前态；被改 → 409 重新预览）。 */
  resumeSheetTransfer(transferID: string): Promise<SheetTransferRecord> {
    return post<SheetTransferRecord>(`/v1/extdocs/sheet-transfers/by-id/${encodeURIComponent(transferID)}/resume`, {});
  },
  /** 交换历史（副本操作记录；doc_id/direction 过滤可选）。 */
  listSheetTransfers(filter: { doc_id?: string; direction?: "import" | "export"; limit?: number } = {}): Promise<{ transfers: SheetTransferRecord[] }> {
    const params = new URLSearchParams();
    if (filter.doc_id) params.set("doc_id", filter.doc_id);
    if (filter.direction) params.set("direction", filter.direction);
    if (filter.limit) params.set("limit", String(filter.limit));
    const q = params.toString();
    return request<{ transfers: SheetTransferRecord[] }>(`/v1/extdocs/sheet-transfers${q ? `?${q}` : ""}`);
  },
};
