// Package agent 定义 Harness 端口与适配器契约（RFC-0002 v0.5，Approved）。
// 端口层为域所有：任务、结果、取消、epoch、usage；适配器细节不出本包。
package agent

import (
	"context"
	"errors"
	"time"
)

// ErrStale 表示结果因 grant epoch / fencing 失配被丢弃：
// 不发布任何正文类事件，但允许提交状态事件（RFC-0002 §3.1.6）。
var ErrStale = errors.New("agent: stale grant")

// TaskKind 任务类型（RFC-0002 §3.1.2）。
type TaskKind string

const (
	KindObserve         TaskKind = "observe"
	KindEvaluateIntent  TaskKind = "evaluate_intent"
	KindGenerate        TaskKind = "generate"
	KindSummarize       TaskKind = "summarize"
	KindEvaluateClosure TaskKind = "evaluate_closure"
	// KindReplyOrPass 单次 reply-or-pass（M4-3 限定路径）：一次调用产出"公开回应
	// 或沉默"的结构化决定，替代该座位的评估+生成两阶段（仅资格命中且能力支持）。
	KindReplyOrPass TaskKind = "reply_or_pass"
	// KindReviewMemory 每波记忆评审（v1.70，Hermes 后台评审同构）：波结束后
	// 评审座位回看本波转录 + 当前记忆清单，自助产出策展操作（add/replace/
	// remove 或"无可沉淀"）。免审批（负责人裁定 2026-09-08）；安全/查重/容量
	// 门在引擎侧逐 op 校验，拒绝留痕。
	KindReviewMemory TaskKind = "memory_review"
)

// Grant 发言许可绑定（RFC-0003 floor.granted 的任务侧投影）。
type Grant struct {
	GrantID        string `json:"grant_id"`
	Rank           int    `json:"rank"`
	RevealStrategy string `json:"reveal_strategy"`
	ViewCursor     string `json:"view_cursor"` // opaque 视图游标（RFC-0001 v0.4：全局 seq 仅内部）
	Epoch          int64  `json:"epoch"`
	// ResponseCap 宣告的单发言 token 上限（floor.granted 同名字段投影）。
	// 适配器必须以其约束发布正文（复审 #9：此前宣告值从未传入适配器，
	// 发布门只认适配器自身上限，宣告与执行脱节）。
	ResponseCap int64 `json:"response_cap,omitempty"`
}

// Context 统一讨论输入（RFC-0007 组装产物；M0 为最小占位结构）。
type Context struct {
	Inline     map[string]any `json:"inline"`
	ReceiptRef string         `json:"receipt_ref"`
	ViewCursor string         `json:"view_cursor"`
}

// Task 端口任务（域 → 适配器）。
type Task struct {
	TaskID        string      `json:"task_id"`
	Kind          TaskKind    `json:"kind"`
	ParticipantID string      `json:"participant_id"`
	RoomID        string      `json:"room_id"`
	ThreadID      string      `json:"thread_id"`
	Epoch         string      `json:"epoch"`
	Grant         *Grant      `json:"grant,omitempty"`
	Purpose       TaskPurpose `json:"purpose,omitempty"`
	AttemptID     string      `json:"attempt_id,omitempty"`
	Deadline      time.Time   `json:"deadline"`
	BudgetSource  string      `json:"budget_source,omitempty"`
	Context       Context     `json:"context"`
	// PreRun 交付前复核钩子（0.6.13 八审 #2）：会话 Boot 完成后、任务送入
	// Session.Run **之前**调用——非 nil 错误即阻止交付（任务不下发）。用于
	// 授权快照等"实际交付时点"的复核。
	PreRun func() error `json:"-"`
}

// DraftUpdate 草稿流安全子集（RFC-0002 v0.5：广播前需过可见性与 DLP/secret scan）。
type DraftUpdate struct {
	Kind  string `json:"kind"`            // text_delta | stage
	Text  string `json:"text,omitempty"`  // text_delta 内容
	Stage string `json:"stage,omitempty"` // queued | evaluating | generating | validating
}

// Usage 自报用量；缺失（nil）记 unknown，不虚构（RFC-0002 §3.4.2）。
type Usage struct {
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
	Model        string `json:"model"`
}

// Result 端口结果（适配器 → 域）：结构化块为端口级规范。
type Result struct {
	Block      string         `json:"block"` // turn_intent | attention_assessment | public_draft | grounded_summary | closure_intent
	Data       map[string]any `json:"data"`
	Usage      *Usage         `json:"usage,omitempty"`
	StopReason string         `json:"stop_reason"`
}

// Handle 单任务句柄：Updates 为草稿流（可提前关闭），Result 阻塞至完成或 ErrStale。
type Handle interface {
	Updates() <-chan DraftUpdate
	Result() (Result, error)
	Cancel()
}

// Session 逻辑会话：与进程寿命解耦（RFC-0002 v0.5），由 supervisor 管理所有权。
type Session interface {
	Run(ctx context.Context, task Task) (Handle, error)
	Cancel(taskID string)
	Close()
}

// Capabilities 适配器能力声明（RFC-0002 §3.1.2）。
type Capabilities struct {
	Streaming      bool   `json:"streaming"`
	CancelMode     string `json:"cancel_mode"`     // notify | interrupt | none
	HistoryChannel string `json:"history_channel"` // mcp | structured_request（生产适配器禁止 none）
	Continuity     bool   `json:"continuity"`
	UsageReporting bool   `json:"usage_reporting"`
	Observe        bool   `json:"observe"`
	// TaskRuns 独立任务执行通道（M4-1，RFC-0002 执行生命周期补编）：Mosaic
	// 托管专用 exec 进程执行长任务、结果回传房间。echo 等测试桩为 false——
	// 能力如实声明，不支持者命令面拒绝（不静默假装在跑）。
	TaskRuns bool `json:"task_runs"`
	// ReplyOrPass 单次 reply-or-pass 能力（M4-3）：结构化一次调用出 speak|pass。
	// echo/slowrun 桩为 false——能力如实，不支持者回退两阶段流程。
	ReplyOrPass bool `json:"reply_or_pass"`
	// MemoryCuration 每波记忆评审能力（v1.70，Hermes 同构）：波结束后回看转录、
	// 自助策展房间共享记忆。echo/slowrun 桩为 false——能力如实，不支持者引擎
	// 跳过其评审资格（不静默假装有记忆维护）。
	MemoryCuration bool `json:"memory_curation"`
}

// Adapter 适配器接口（M0 最小面；进程管理细节由各适配器自持）。
type Adapter interface {
	Name() string
	Capabilities() Capabilities
	Boot(ctx context.Context, profile Profile) (Session, error)
}

// Profile Agent Profile 最小内嵌形态（v0.5 双层管理的宿主层落 ADR-0010 后扩展）。
type Profile struct {
	ProfileID     string `json:"profile_id"`
	Version       int64  `json:"version"`
	Adapter       string `json:"adapter"`
	ExecutableRef string `json:"executable_ref"`
	DisplayName   string `json:"display_name"`
	// Channel harness 渠道标签（cli/app:codex-desktop 等；内置适配器为空——
	// 快照参与者视图对空值省略）。
	Channel string `json:"channel,omitempty"`
}
