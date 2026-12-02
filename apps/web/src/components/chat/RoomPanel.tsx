// 房间右面板（v1.71 重构：功能与交互逻辑先行——按信息性质分段，竖排图标导航
// 替代 7-Tab 横排拥挤）：
//   成员（身份 + 最近一轮反应 + 座位失败，就近融合——原"活动"Tab 退役）
//   任务（工作面：清单 + 执行通道 + 执行记录）
//   记忆（知识 / 上下文 / 回执三个子视图——v1.70 展示对齐面）
//   讨论（发言评估 + 话题线 + 观点关系；收束操作上移段头）
//   调试（开发者模式追加）
// 房内检索上移顶栏（检索是房间级功能，不隶属记忆）。数据源为房间快照投影
// （随 SSE 事件由 room.ts 防抖重取）；请优先发言沿用 endorse_intent 命令链。
// 内部枚举一律经 lib/copy 映射层转为用户语言，不裸显。
import { useEffect, useState } from "react";
import { api, type AgentSeatInfo, type AttachedDoc, type ParticipantView } from "../../api/client";
import type {
  ClosureSummary,
  GraphEdge,
  RunItem,
  ScorecardItem,
  SeatFailure,
  TaskItem,
  ThreadItem,
} from "../../api/room";
import { copyText } from "../../lib/clipboard";
import { useDevMode } from "../../state/dev";
import { DevPanel } from "../DevPanel";
import { useContextMenu, type ContextMenuItem } from "../ContextMenu";
import {
  adapterLabel,
  channelLabel,
  intentActionLabel,
  intentTypeLabel,
  kindLabel,
  relationKindLabel,
  scoreBandLabel,
  seatStatusLabel,
  threadStateLabel,
} from "../../lib/copy";
import { displayNameOf, relativeTime, shortId, truncate } from "../../lib/ui";
import { Avatar } from "./Avatar";
import { DocsTab } from "./DocsTab";
import { MemoryTab } from "./MemoryTab";
import { TasksTab } from "./TasksTab";

type Segment = "members" | "tasks" | "memory" | "docs" | "discuss" | "debug";

const SEGMENTS: { id: Segment; label: string }[] = [
  { id: "members", label: "成员" },
  { id: "tasks", label: "任务" },
  { id: "memory", label: "记忆" },
  { id: "docs", label: "文档" },
  { id: "discuss", label: "讨论" },
];

const DEBUG_SEGMENT: { id: Segment; label: string } = { id: "debug", label: "调试" };

/** 分段选择本地持久化（重启回到上次查看的面——分段是浏览位置语义）。 */
const TAB_STORAGE_KEY = "mosaic.panel.segment";

function loadSegment(devMode: boolean): Segment {
  try {
    const v = window.localStorage.getItem(TAB_STORAGE_KEY);
    if (v === "members" || v === "tasks" || v === "memory" || v === "docs" || v === "discuss" || (v === "debug" && devMode)) {
      return v;
    }
  } catch {
    // localStorage 不可用（隐私模式等）：回退默认
  }
  return "members";
}

export function RoomPanel({
  roomID,
  participants,
  roster,
  scorecard,
  threads,
  edges,
  closures,
  tasks,
  runs,
  seatFailures,
  endorseBusy,
  onEndorse,
  inviteBusy,
  onInvite,
  onProposeClosure,
  onAcceptClosure,
  closureBusy,
  onResolveTask,
  onRun,
  onCancelRun,
  taskBusy,
  onEditMemory,
  memoryBusy,
  attachedDocs,
  docsBusy,
  onAttachDoc,
  onDetachDoc,
  onJumpToEvent,
  onMention,
  onTabActive,
  onClose,
  describeEvent,
}: {
  /** 本房间 id（调试段的数据目标；房间局部信息的来源）。 */
  roomID: string | null;
  participants: ParticipantView[];
  /** 入房 Agent 名单（null = 全席模式，无邀请入口语义上的候选）。 */
  roster: string[] | null;
  scorecard: ScorecardItem[];
  threads: ThreadItem[];
  edges: GraphEdge[];
  /** M3-2 收束清单（快照 closures 视图）。 */
  closures: ClosureSummary[];
  /** M3-3 任务清单（快照 tasks 视图；带责任人）。 */
  tasks: TaskItem[];
  /** M4-1 任务执行通道（任务段状态 chip/执行按钮）。 */
  runs: RunItem[];
  /** M4-2 座位级失败（瞬态；成员段就近消费）。 */
  seatFailures: SeatFailure[];
  endorseBusy: string | null;
  onEndorse: (intentID: string) => void;
  inviteBusy: string | null;
  onInvite: (participantID: string) => void;
  /** M3-2 收束：提议（threadID 空 = 根线程）/ 接受待决。 */
  onProposeClosure: (threadID: string | null) => void;
  onAcceptClosure: (closureID: string) => void;
  closureBusy: boolean;
  /** M3-3 任务裁定与记忆编辑（版本校准+409 重试在 room.ts 命令链内）。 */
  onResolveTask: (taskID: string, resolution: "delivered" | "dismissed") => void;
  /** M4-1：任务段"执行"按钮。 */
  onRun: (taskID: string, assignee: string, instruction: string) => void;
  /** M4-1 切片 B：取消在途执行（理由留痕）。 */
  onCancelRun: (runID: string, reason: string) => void;
  taskBusy: string | null;
  onEditMemory: (
    memoryID: string,
    edits: { conclusions?: string[]; assumptions?: string[]; curatedContent?: string },
    note: string,
  ) => void;
  memoryBusy: string | null;
  /** RFC-0014 §2.4 房间附着文档段（快照 docs 投影）与附着/解除命令链。 */
  attachedDocs: AttachedDoc[];
  docsBusy: string | null;
  onAttachDoc: (docID: string) => void;
  onDetachDoc: (docID: string) => void;
  /** event_id → 时间线定位（任务申报消息跳转）。 */
  onJumpToEvent: (eventID: string) => void;
  /** v1.73 成员行右键 @：点名注入输入框 chips。 */
  onMention: (participantID: string) => void;
  /** 分段打开/切换时回调（触发投影刷新）。 */
  onTabActive: (tab: Segment) => void;
  onClose: () => void;
  /** event_id → "名字：摘要" 可读引用；解析不到返回 null（回退短 hash）。 */
  describeEvent: (eventID: string) => string | null;
}) {
  const [devMode] = useDevMode();
  const segments = devMode ? [...SEGMENTS, DEBUG_SEGMENT] : SEGMENTS;
  const [segment, setSegment] = useState<Segment>(() => loadSegment(devMode));

  // 开发者模式关闭时若正停在调试段，回退到成员段。
  useEffect(() => {
    if (!devMode && segment === "debug") setSegment("members");
  }, [devMode, segment]);

  const pick = (id: Segment) => {
    setSegment(id);
    try {
      window.localStorage.setItem(TAB_STORAGE_KEY, id);
    } catch {
      // 持久化失败不影响本轮使用
    }
    onTabActive(id);
  };

  // 分段徽标：任务段 = 进行中数量；讨论段 = 有待接受的收束提议。
  const pendingTasks = tasks.filter((t) => t.status === "pending").length;
  const pendingClosure = closures.find((c) => c.state === "pending" && c.ready);

  return (
    <aside className="animate-fade-in flex w-96 shrink-0 border-l border-border bg-surface">
      {/* 竖排分段导航：图标 + 徽标；宽 48px，段名走 title/aria + 底部当前段文字条 */}
      <nav className="flex w-12 shrink-0 flex-col items-center gap-1 border-r border-border py-2" aria-label="房间信息分段">
        {segments.map((s) => {
          const on = segment === s.id;
          const badge =
            s.id === "tasks" ? pendingTasks : s.id === "discuss" && pendingClosure ? -1 : 0;
          return (
            <button
              key={s.id}
              type="button"
              onClick={() => pick(s.id)}
              aria-current={on ? "true" : undefined}
              title={s.label}
              aria-label={s.label}
              className={`relative flex h-9 w-9 items-center justify-center rounded-lg transition-colors ${
                on ? "bg-surface-3 text-text" : "text-dim hover:bg-surface-2 hover:text-text"
              }`}
            >
              {s.id === "members" && <IconPeople />}
              {s.id === "tasks" && <IconTasks />}
              {s.id === "memory" && <IconMemory />}
              {s.id === "docs" && <IconDoc />}
              {s.id === "discuss" && <IconDiscuss />}
              {s.id === "debug" && <IconBug />}
              {badge > 0 && (
                <span className="absolute -right-0.5 -top-0.5 min-w-[16px] rounded-full bg-accent px-1 text-center text-[9px] font-semibold leading-4 text-accent-contrast">
                  {badge > 99 ? "99+" : badge}
                </span>
              )}
              {badge < 0 && (
                <span className="absolute right-1 top-1 h-1.5 w-1.5 rounded-full bg-accent" />
              )}
            </button>
          );
        })}
        <div className="flex-1" />
        <button
          type="button"
          onClick={onClose}
          aria-label="收起面板"
          title="收起面板"
          className="flex h-9 w-9 items-center justify-center rounded-lg text-dim transition-colors hover:bg-surface-2 hover:text-text"
        >
          <IconChevronRight />
        </button>
      </nav>

      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex items-center border-b border-border px-3 py-2">
          <h2 className="text-xs font-medium text-dim">
            {segments.find((s) => s.id === segment)?.label}
          </h2>
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto">
          {segment === "members" && (
            <MembersSegment
              participants={participants}
              roster={roster}
              scorecard={scorecard}
              failures={seatFailures}
              inviteBusy={inviteBusy}
              onInvite={onInvite}
              onMention={onMention}
            />
          )}
          {segment === "tasks" && (
            <TasksTab
              tasks={tasks}
              runs={runs}
              participants={participants}
              busyTaskID={taskBusy}
              roomID={roomID ?? ""}
              onResolve={onResolveTask}
              onRun={onRun}
              onCancelRun={onCancelRun}
              onJumpToEvent={onJumpToEvent}
            />
          )}
          {segment === "memory" && (
            <MemoryTab
              roomID={roomID}
              participants={participants}
              editBusy={memoryBusy}
              onEdit={onEditMemory}
            />
          )}
          {segment === "docs" && (
            <DocsTab
              attachedDocs={attachedDocs}
              participants={participants}
              busy={docsBusy}
              onAttach={onAttachDoc}
              onDetach={onDetachDoc}
            />
          )}
          {segment === "discuss" && (
            <DiscussSegment
              scorecard={scorecard}
              participants={participants}
              endorseBusy={endorseBusy}
              onEndorse={onEndorse}
              threads={threads}
              edges={edges}
              closures={closures}
              onProposeClosure={onProposeClosure}
              onAcceptClosure={onAcceptClosure}
              closureBusy={closureBusy}
              describeEvent={describeEvent}
            />
          )}
          {segment === "debug" && (
            <div className="px-3 py-3">
              <DevPanel
                roomID={roomID}
                nameOf={(pid) =>
                  participants.find((p) => p.participant_id === pid)?.display_name ?? pid
                }
                describeEvent={describeEvent}
              />
            </div>
          )}
        </div>
      </div>
    </aside>
  );
}

/** 最近一轮：取 occurred_at 最新的记分项所属 round；每座一行——非 silent 意愿 =
 * 已发言（撤销/失败由失败区如实呈现），silent = 主动沉默 + 公开理由（语义纪律：
 * 静默 ≠ 共识；失败/超时 ≠ 同意）。 */
type RoundSeat = { pid: string; kind: "spoke" | "silent"; rationale: string; at: string };

function latestRoundBySeat(scorecard: ScorecardItem[]): RoundSeat[] {
  let latestRound = "";
  let latestAt = "";
  for (const s of scorecard) {
    if (!s.participant_id || !s.occurred_at) continue;
    if (s.occurred_at >= latestAt) {
      latestRound = s.round_id ?? "";
      latestAt = s.occurred_at;
    }
  }
  const seats: RoundSeat[] = [];
  const seen = new Set<string>();
  for (const s of scorecard) {
    if (!s.participant_id) continue;
    if ((s.round_id ?? "") !== latestRound || seen.has(s.participant_id)) continue;
    seen.add(s.participant_id);
    if (s.action === "silent") {
      seats.push({
        pid: s.participant_id,
        kind: "silent",
        rationale: s.public_rationale ?? "",
        at: s.occurred_at ?? "",
      });
    } else {
      seats.push({ pid: s.participant_id, kind: "spoke", rationale: "", at: s.occurred_at ?? "" });
    }
  }
  return seats;
}

const FAILURE_TEXT: Record<SeatFailure["status"], string> = {
  eval_failed: "评估失败",
  generate_failed: "生成失败",
  cancel_unconfirmed: "取消未确认",
  late_result: "晚结果仅审计，未发布",
};

function MembersSegment({
  participants,
  roster,
  scorecard,
  failures,
  inviteBusy,
  onInvite,
  onMention,
}: {
  participants: ParticipantView[];
  roster: string[] | null;
  scorecard: ScorecardItem[];
  failures: SeatFailure[];
  inviteBusy: string | null;
  onInvite: (participantID: string) => void;
  onMention: (participantID: string) => void;
}) {
  const [inviting, setInviting] = useState(false);
  const menu = useContextMenu();
  // 快照 participants 是全局座位视图（含未入房 Agent）；房间成员 = 人类 + roster
  // 名单内的 Agent（roster null = 全席模式，所有在席 Agent 均在房内）。
  const members = participants.filter(
    (p) => p.kind !== "agent" || roster === null || roster.includes(p.participant_id),
  );
  const seats = latestRoundBySeat(scorecard);
  const byPid = new Map(seats.map((s) => [s.pid, s]));
  const failed = new Map<string, SeatFailure>();
  for (const f of failures) if (!failed.has(f.participantID)) failed.set(f.participantID, f);

  // 右键菜单（v1.73）：agent 成员行——@ 点名 / 复制参与者 ID（人类行无菜单语义，
  // 保留原生）。名字即点名目标提示。
  const openMemberMenu = (e: React.MouseEvent, p: ParticipantView) => {
    if (p.kind !== "agent") return;
    const items: ContextMenuItem[] = [
      { label: `@ ${p.display_name}（点名）`, onSelect: () => onMention(p.participant_id) },
      { kind: "separator", label: "" },
      { label: "复制参与者 ID", hint: p.participant_id.slice(-8), onSelect: () => void copyText(p.participant_id) },
    ];
    menu.open(e, items);
  };

  return (
    <div className="py-1">
      <div className="flex items-center justify-between px-3 pb-1 pt-1">
        <h3 className="text-xs font-medium text-dim">成员（{members.length}）</h3>
        <button
          type="button"
          onClick={() => setInviting((v) => !v)}
          aria-expanded={inviting}
          className="rounded-lg px-2 py-0.5 text-[11px] text-dim transition-colors hover:bg-surface-2 hover:text-text"
        >
          + 邀请
        </button>
      </div>
      <p className="px-3 pb-1.5 text-[11px] leading-4 text-faint">
        成员行内就近显示最近一轮反应（发言 / 主动沉默及理由 / 未参与）与瞬态失败。
      </p>
      {inviting && <InviteList roster={roster} busy={inviteBusy} onInvite={onInvite} />}
      {members.length === 0 ? (
        <p className="px-3 py-3 text-xs text-faint">暂无参与者信息。</p>
      ) : (
        <ul className="py-1">
          {members.map((p) => {
            const seat = byPid.get(p.participant_id);
            const fail = failed.get(p.participant_id);
            return (
              <li
                key={p.participant_id}
                className="flex items-start gap-2.5 px-3 py-2"
                onContextMenu={(ev) => openMemberMenu(ev, p)}
              >
                <Avatar participantID={p.participant_id} displayName={p.display_name} size={28} />
                <div className="min-w-0 flex-1">
                  <div className="flex flex-wrap items-center gap-1.5 text-sm">
                    <span className="truncate">{p.display_name}</span>
                    {p.kind === "human" && (
                      <span className="rounded bg-accent-soft px-1.5 text-[10px] leading-4 text-accent">我</span>
                    )}
                    <Badge tone={p.seat_status === "seated" ? "ok" : "dim"}>
                      {seatStatusLabel(p.seat_status)}
                    </Badge>
                  </div>
                  <div className="mt-0.5 flex flex-wrap gap-1">
                    {p.kind !== "human" && <Badge>{kindLabel(p.kind)}</Badge>}
                    {p.adapter && <Badge>{adapterLabel(p.adapter)}</Badge>}
                    {p.channel && <Badge>{channelLabel(p.channel)}</Badge>}
                  </div>
                  {p.kind === "agent" && (
                    <div className="mt-1 text-[11px] leading-4">
                      {fail ? (
                        <span className="text-danger" title={fail.detail}>
                          {FAILURE_TEXT[fail.status]}：{truncate(fail.detail, 60)}
                          <span className="ml-1 text-faint">（{relativeTime(fail.at)}）</span>
                        </span>
                      ) : seat ? (
                        seat.kind === "spoke" ? (
                          <span className="text-ok">
                            最近一轮已发言
                            {seat.at && <span className="ml-1 text-faint">（{relativeTime(seat.at)}）</span>}
                          </span>
                        ) : (
                        <span className="text-dim" title={seat.rationale}>
                          最近一轮主动沉默
                          {seat.rationale && <span className="text-faint">——{truncate(seat.rationale, 48)}</span>}
                        </span>
                        )
                      ) : (
                        <span className="text-faint">最近一轮未参与（无评估记录）</span>
                      )}
                    </div>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
      {menu.element}
    </div>
  );
}

/** 邀请候选：在席（GET /v1/agents）且不在 roster 内（roster 即房间成员名单）。 */
function InviteList({
  roster,
  busy,
  onInvite,
}: {
  roster: string[] | null;
  busy: string | null;
  onInvite: (participantID: string) => void;
}) {
  const [agents, setAgents] = useState<AgentSeatInfo[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let alive = true;
    api
      .agents()
      .then(({ agents: seats }) => alive && setAgents(seats))
      .catch((e) => alive && setError(e instanceof Error ? e.message : String(e)));
    return () => {
      alive = false;
    };
  }, []);

  if (roster === null) {
    return (
      <p className="mx-2 mb-2 rounded-lg border border-border bg-surface-2 px-2.5 py-2 text-[11px] text-faint">
        本房间创建于旧版本且尚无 Agent 参与记录，暂按全部在席处理；发起一轮讨论后名单即按参与历史固化，此后新启用的 Agent 走邀请。
      </p>
    );
  }
  if (error) return <p className="mx-2 mb-2 px-1 text-[11px] text-danger">{error}</p>;
  if (agents === null) return <p className="mx-2 mb-2 px-1 text-[11px] text-faint">座位加载中…</p>;

  const candidates = agents.filter((a) => !roster.includes(a.participant_id));
  if (candidates.length === 0) {
    return <p className="mx-2 mb-2 px-1 text-[11px] text-faint">没有可邀请的在席 Agent。</p>;
  }
  return (
    <ul className="mx-2 mb-2 rounded-lg border border-border bg-surface-2 py-1">
      {candidates.map((a) => (
        <li key={a.participant_id} className="flex items-center gap-2 px-2.5 py-1.5 text-xs">
          <Avatar participantID={a.participant_id} displayName={a.display_name} size={20} />
          <span className="min-w-0 flex-1 truncate">{a.display_name}</span>
          <span className="shrink-0 text-[10px] text-faint">{adapterLabel(a.adapter)}</span>
          <button
            type="button"
            disabled={busy === a.participant_id}
            onClick={() => onInvite(a.participant_id)}
            className="shrink-0 rounded-lg bg-surface-3 px-2 py-0.5 text-[11px] text-text transition-opacity hover:opacity-85 disabled:opacity-40"
          >
            {busy === a.participant_id ? "邀请中…" : "邀请"}
          </button>
        </li>
      ))}
    </ul>
  );
}

/** 讨论段：发言评估（意向透明度）+ 话题线/观点关系（讨论结构）+ 收束操作（段头）。 */
function DiscussSegment({
  scorecard,
  participants,
  endorseBusy,
  onEndorse,
  threads,
  edges,
  closures,
  onProposeClosure,
  onAcceptClosure,
  closureBusy,
  describeEvent,
}: {
  scorecard: ScorecardItem[];
  participants: ParticipantView[];
  endorseBusy: string | null;
  onEndorse: (intentID: string) => void;
  threads: ThreadItem[];
  edges: GraphEdge[];
  closures: ClosureSummary[];
  onProposeClosure: (threadID: string | null) => void;
  onAcceptClosure: (closureID: string) => void;
  closureBusy: boolean;
  describeEvent: (eventID: string) => string | null;
}) {
  const items = [...scorecard].reverse(); // 最新在前
  const pending = closures.find((c) => c.state === "pending");
  const rootThread = threads.find((th) => !th.parent);

  return (
    <div className="py-1">
      {/* 收束操作面（v1.71 上移段头——线程级终态是讨论段的主操作） */}
      <div className="mx-3 mb-2 flex flex-col gap-1.5 rounded-lg bg-surface-2 p-2.5 text-xs">
        {pending ? (
          pending.ready ? (
            <button
              type="button"
              disabled={closureBusy}
              onClick={() => onAcceptClosure(pending.closure_id)}
              className="rounded-lg bg-accent-soft px-2.5 py-1.5 text-xs text-accent transition-opacity hover:opacity-85 disabled:opacity-40"
            >
              接受收束（{pending.evaluated} 表态 · {pending.objected} 异议）
            </button>
          ) : (
            <p className="text-faint">收束评估中…（{pending.evaluated} 已表态）</p>
          )
        ) : (
          <button
            type="button"
            disabled={closureBusy}
            onClick={() => onProposeClosure(rootThread?.thread_id ?? null)}
            className="rounded-lg bg-surface-3 px-2.5 py-1.5 text-xs text-text transition-opacity hover:opacity-85 disabled:opacity-40"
          >
            提议收束{rootThread ? "（主话题）" : ""}
          </button>
        )}
        {closures.length > 0 && (
          <ul className="text-faint">
            {closures.slice(-3).reverse().map((c) => (
              <li key={c.closure_id}>
                收束 {shortId(c.closure_id)}：
                {c.state === "accepted"
                  ? `已接受（${c.closure_type ?? "?"}）`
                  : c.state === "rejected"
                    ? `被合格异议中止（${c.reason ?? "?"}）`
                    : c.ready
                      ? "待接受"
                      : "评估中"}
              </li>
            ))}
          </ul>
        )}
      </div>

      <h3 className="px-3 pb-1 pt-2 text-xs font-medium text-dim">发言评估（{scorecard.length}）</h3>
      {items.length === 0 ? (
        <p className="px-3 py-2 text-xs text-faint">
          每轮讨论中，各智能体的发言意向与遴选结果会记录在这里。评估只公开档位，不公开精确分数。
        </p>
      ) : (
        <ul className="divide-y divide-border">
          {items.map((it) => {
            const canEndorse = !it.selected && !it.endorsed && it.action !== "silent";
            return (
              <li key={it.intent_id} className="px-3 py-2 text-xs">
                <div className="flex items-center gap-2">
                  <span className="font-medium text-text">
                    {displayNameOf(participants, it.participant_id)}
                  </span>
                  <Badge tone={it.selected ? "ok" : it.score_band === "unranked" ? "warn" : "dim"}>
                    评估：{scoreBandLabel(it.score_band)}
                  </Badge>
                  <span className="ml-auto text-dim">
                    {it.selected ? "✓ 已发言" : it.endorsed ? "点名优先" : "未发言"}
                  </span>
                </div>
                <div className="mt-0.5 text-dim">
                  意向：{it.action === "silent" ? "本轮不发言" : it.type ? intentTypeLabel(it.type) : it.action ? intentActionLabel(it.action) : "—"}
                </div>
                {it.unselected_reason && (
                  <div className="text-faint">
                    未获发言权：
                    {it.unselected_reason === "below_threshold"
                      ? "分数未过发言闸（可保送）"
                      : it.unselected_reason === "recent_speaker"
                        ? "刚说过话，冷却中被闸（可保送）"
                        : it.unselected_reason}
                  </div>
                )}
                {it.public_rationale && (
                  <div className="truncate text-faint" title={it.public_rationale}>
                    {truncate(it.public_rationale, 60)}
                  </div>
                )}
                {canEndorse && (
                  <button
                    type="button"
                    disabled={endorseBusy === it.intent_id}
                    onClick={() => onEndorse(it.intent_id)}
                    className="mt-1 rounded-lg bg-surface-3 px-2.5 py-1 text-[11px] text-text transition-opacity hover:opacity-85 disabled:opacity-40"
                  >
                    {endorseBusy === it.intent_id ? "处理中…" : "请 TA 优先发言"}
                  </button>
                )}
              </li>
            );
          })}
        </ul>
      )}

      <h3 className="px-3 pb-1 pt-3 text-xs font-medium text-dim">话题线（{threads.length}）</h3>
      {threads.length === 0 ? (
        <p className="px-3 py-1 text-xs text-faint">暂无话题线。</p>
      ) : (
        <ul className="divide-y divide-border">
          {threads.map((th) => (
            <li key={th.thread_id} className="px-3 py-2 text-xs">
              <div className="flex items-center gap-2">
                <span className="font-mono text-text" title={th.thread_id}>
                  {shortId(th.thread_id)}
                </span>
                <Badge tone={th.state === "active" ? "ok" : th.state === "merged" ? "warn" : "dim"}>
                  {threadStateLabel(th.state)}
                </Badge>
                <span className="ml-auto text-faint">{th.message_count ?? 0} 条</span>
              </div>
              <div className="mt-0.5 text-faint">
                {th.parent ? `分支自 ${shortId(th.parent)}` : "主话题"}
                {th.goal ? ` · ${truncate(th.goal, 40)}` : ""}
                {th.merged_into ? ` · 合并入 ${shortId(th.merged_into)}` : ""}
              </div>
            </li>
          ))}
        </ul>
      )}

      <h3 className="px-3 pb-1 pt-3 text-xs font-medium text-dim">观点关系（{edges.length}）</h3>
      {edges.length === 0 ? (
        <p className="px-3 py-1 text-xs text-faint">
          暂无——发言时声明观点关系（支持/质疑/…）或从消息分出话题线后此处可查。
        </p>
      ) : (
        <ul className="px-3">
          {edges.map((e, i) => (
            <li key={i} className="py-1 text-xs">
              <Badge>{relationKindLabel(e.kind)}</Badge>{" "}
              <span className="text-dim">
                <EventRef eventID={e.from} describeEvent={describeEvent} />
                {" → "}
                <EventRef eventID={e.to} describeEvent={describeEvent} />
              </span>
              {e.inferred && <span className="text-faint">（系统推断）</span>}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

/** 边的端点：能解析为消息就显示"名字：摘要"，否则回退短 hash（mono）。 */
function EventRef({
  eventID,
  describeEvent,
}: {
  eventID: string;
  describeEvent: (eventID: string) => string | null;
}) {
  const text = describeEvent(eventID);
  if (text) return <>{text}</>;
  return <span className="font-mono">{shortId(eventID)}</span>;
}

function Badge({
  children,
  tone = "dim",
}: {
  children: React.ReactNode;
  tone?: "ok" | "warn" | "dim";
}) {
  const cls =
    tone === "ok"
      ? "bg-accent-soft text-accent"
      : tone === "warn"
        ? "bg-[color-mix(in_srgb,var(--warn)_14%,transparent)] text-warn"
        : "bg-surface-3 text-dim";
  return <span className={`rounded px-1.5 py-px text-[10px] leading-4 ${cls}`}>{children}</span>;
}

// ---- 分段图标（16px stroke，与全局图标风格一致） ----

function IconPeople() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2" />
      <circle cx="9" cy="7" r="4" />
      <path d="M23 21v-2a4 4 0 0 0-3-3.87M16 3.13a4 4 0 0 1 0 7.75" />
    </svg>
  );
}

function IconTasks() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M9 11l3 3L22 4" />
      <path d="M21 12v7a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11" />
    </svg>
  );
}

function IconMemory() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M12 2a7 7 0 0 1 7 7c0 2.38-1.19 4.47-3 5.74V17a1 1 0 0 1-1 1H9a1 1 0 0 1-1-1v-2.26C6.19 13.47 5 11.38 5 9a7 7 0 0 1 7-7z" />
      <path d="M9 21h6" />
    </svg>
  );
}

function IconDoc() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
      <path d="M14 2v6h6M16 13H8M16 17H8M10 9H8" />
    </svg>
  );
}

function IconDiscuss() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" />
    </svg>
  );
}

function IconBug() {
  return (
    <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <rect x="8" y="6" width="8" height="14" rx="4" />
      <path d="M19 7l-3 2M5 7l3 2M19 19l-3-2M5 19l3-2M9 4l1.5 2M15 4l-1.5 2" />
    </svg>
  );
}

function IconChevronRight() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
      <path d="M9 18l6-6-6-6" />
    </svg>
  );
}
