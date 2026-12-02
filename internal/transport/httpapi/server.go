// Package httpapi：HTTP 传输边界（ADR-0001：幂等命令上行 + SSE 游标订阅下行）。
// 对外只出现 EventView（无 seq/tenant，RFC-0001 P0）；错误以稳定 code 映射状态码。
package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/attach"
	"github.com/sisibeloved/Mosaic/internal/backup"
	"github.com/sisibeloved/Mosaic/internal/bundle"
	"github.com/sisibeloved/Mosaic/internal/checkpoint"
	"github.com/sisibeloved/Mosaic/internal/contextx"
	"github.com/sisibeloved/Mosaic/internal/dispatch"
	"github.com/sisibeloved/Mosaic/internal/doc"
	"github.com/sisibeloved/Mosaic/internal/execctx"
	"github.com/sisibeloved/Mosaic/internal/extdocs"
	goruntime "runtime"

	"github.com/sisibeloved/Mosaic/internal/delivery"
	"github.com/sisibeloved/Mosaic/internal/harness"
	"github.com/sisibeloved/Mosaic/internal/memory"
	"github.com/sisibeloved/Mosaic/internal/mission"
	"github.com/sisibeloved/Mosaic/internal/missionreturn"
	"github.com/sisibeloved/Mosaic/internal/monitor"
	"github.com/sisibeloved/Mosaic/internal/outbox"
	"github.com/sisibeloved/Mosaic/internal/personalagent"
	"github.com/sisibeloved/Mosaic/internal/protocol"
	"github.com/sisibeloved/Mosaic/internal/reopen"
	"github.com/sisibeloved/Mosaic/internal/review"
	"github.com/sisibeloved/Mosaic/internal/room"
	missionrun "github.com/sisibeloved/Mosaic/internal/run"
	mosaicruntime "github.com/sisibeloved/Mosaic/internal/runtime"
	"github.com/sisibeloved/Mosaic/internal/settings"
	"github.com/sisibeloved/Mosaic/internal/slot"
	"github.com/sisibeloved/Mosaic/internal/transport/httpapi/apigen"
	"github.com/sisibeloved/Mosaic/internal/transport/sse"
)

// ReturnNotices 回房通知读端口（0.6.10 / ADR-0033）：执行结果回房的持久通知
// 台账——sqlite.ReturnStore 实现（app 装配注入）。
type ReturnNotices interface {
	ListReturnNotices(ctx context.Context, missionID string) ([]missionreturn.Notice, error)
}

// Deps 传输层依赖。
// MissionControl 任务控制编排端口（0.6.6 / ADR-0029）：暂停/恢复/取消
// （两段）——实现组合 mission 域 CAS 与 run 域停止面（internal/missioncontrol）。
type MissionControl interface {
	// PauseMission ready|running → paused（阻止新调度 + 在途 Run 停止信号）。
	PauseMission(ctx context.Context, missionID string, expectedVersion int, reason string) (mission.Mission, error)
	// ResumeMission paused → ready（调度器自动拾取）。
	ResumeMission(ctx context.Context, missionID string, expectedVersion int) (mission.Mission, error)
	// CancelMission 非终态 → canceling → （在途停止后）canceled；超时返回
	// canceling（待停止——可续驱）。
	CancelMission(ctx context.Context, missionID string, expectedVersion int, reason string) (mission.Mission, error)
}

type Deps struct {
	SVC    *room.Service
	Reader room.EventReader
	Hub    *sse.Hub
	Actor  room.Actor // 个人版：本地 owner（ADR-0009）
	// Harness 宿主层可执行程序注册表（nil 时相关端点返回 503）。
	Harness *harness.Registry
	// AccountLogin zcode 账号登录任务面（独立登录档的设置页入口；app 装配接入。
	// nil = 未接入——状态端点回 supported=false，发起端点 503）。
	AccountLogin AccountLoginBackend
	ProbeRunner  harness.Runner // 手动登记时的探测执行面（nil 时禁止手动登记）
	// Identity 独立 Agent 身份域（RFC-0018 / ADR-0017，0.5.0；nil 时身份端点 503）。
	Identity *personalagent.Service
	// Slots 职责模板域（RFC-0018 §5 / ADR-0019，0.5.2；nil 时职责端点 503）。
	Slots *slot.Service
	// SlotHandover 换 Agent 交接编排（RFC-0018 §8.1 / ADR-0046，0.7.9；nil 时
	// 交接端点 503）。
	SlotHandover *slot.HandoverService
	// Missions Mission 契约域（RFC-0018 §6.1 / ADR-0023，0.6.0；nil 时端点 503）。
	Missions *mission.Service
	// Dispatch 网关首切片域（RFC-0018 §11.2/§11.2.1 / ADR-0024，0.6.1；nil 时端点 503）。
	Dispatch *dispatch.Service
	// Execctx 执行上下文清单域（RFC-0018 §7.3 / ADR-0025，0.6.2；nil 时端点 503）。
	Execctx *execctx.Service
	// Runtimes 本地 Environment / Runtime 域（RFC-0018 §3/§6 / ADR-0026，0.6.3；nil 时端点 503）。
	Runtimes *mosaicruntime.Service
	// MissionRuns Mission 执行域（RFC-0018 §10.2 / ADR-0028，0.6.5；nil 时端点 503）。
	MissionRuns *missionrun.Service
	// Review 验收域（RFC-0018 §10.2 / ADR-0032，0.6.9；nil 时端点 503）：
	// request_review（必需项检查 → reviewing）与 review_mission（accepted |
	// returned）。
	Review *review.Service
	// Delivery 交付域（RFC-0018 §10.2 / ADR-0031，0.6.8；nil 时端点 503）：
	// submit_result 不自动送验——提交对 Mission 零副作用。
	Delivery *delivery.Service
	// MissionControl 任务控制编排（RFC-0018 §3.2/§11.2 / ADR-0029，0.6.6）：
	// mission 状态机 CAS + run 停止面组合（app 注入 missioncontrol 服务；
	// nil 时 pause/resume/cancel 端点 503）。
	MissionControl MissionControl
	// ReturnNotices 回房通知读面（RFC-0018 §10.2 / ADR-0033，0.6.10；nil 时
	// return-notices 端点 503）：执行结果回房的持久通知台账。
	ReturnNotices ReturnNotices
	// Reopen 决策重开域（RFC-0018 §11.2 reopen_request / ADR-0034，0.6.11；
	// nil 时 reopen 端点 503）。
	Reopen *reopen.Service
	Logger *slog.Logger
	// 开发者模式（M1 v1.8）：Dev 开启才注册 /v1/debug 只读端点与 UI 调试面板。
	Dev    bool
	Budget contextx.Limits         // 预算上限（状态端点的水位/梯度计算基准）
	Seats  func() []room.AgentSeat // 引擎座位快照（引擎未就绪时返回空）
	Outbox outbox.Store            // outbox 积压检视（nil 时状态端点该节为 0）
	// Authority 配置的服务监听地址（host:port；四轮复审 #15）：跨源写门据此判定
	// Origin——不信请求自带的 Host（DNS rebinding 后 Origin 与 Host 会同时指向
	// 攻击者域名而相等）。空 = 测试装配退回"请求 Host + 回环 host"判定（host 仍须回环）。
	Authority string // ExtraOriginHosts 壳集成信任源（M2 桌面壳）：精确主机名匹配（如 wails.localhost）。
	// 浏览器对 Origin 头不可伪造，且 .localhost 顶级域不落到远端——该 Origin 只能
	// 来自本应用自带 WebView 中的页面；命中即放行（豁免回环/端口判定）。
	ExtraOriginHosts []string
	// OwnerToken 写端点认证（M2，四轮复审 #15 残留收口）：非空时全部写端点要求
	// X-Owner-Token 匹配（401）。空 = 未启用（测试装配；生产由 internal/app 恒置——
	// 装配层生成并持久化，第一方客户端经 /v1/owner/bootstrap（受跨源门保护）获取）。
	OwnerToken string
	// UI 前端产物根（index.html 位于根；M2 SPA 经 apps/web 构建）。nil = 退回
	// M1 内嵌最小 webui（测试装配 / 未装配 SPA 的兜底形态）。
	UI fs.FS
	// Searcher 按需检索端口（M3-3）：nil = 回退线性基准（读全量事件 +
	// room.SearchMessages 纯函数——语义一致）；SQLite 装配注入 FTS5 实现。
	Searcher room.MessageSearcher
	// ReceiptLister 回执流水（v1.70 展示对齐）：nil = 回执端点 404（测试装配）。
	ReceiptLister room.ReceiptLister
	// Backups 备份面（M4-0）：nil = 备份/恢复端点 404（测试装配）。
	Backups *backup.Manager
	// Attachments 附件面（RFC-0013，M4-0）：nil = 上传/下载端点 404。
	Attachments *attach.Store
	// Settings 设置族（OQ-B 首员，M4-1 切片 B）：nil = 设置端点 404（测试装配）。
	Settings *settings.Store
	// Monitors 监控面（M4-5）：nil = 监控端点 404（测试装配）。
	Monitors *monitor.Manager
	// DocSVC 文档域服务（RFC-0014 / ADR-0014）：nil = 文档端点 404（测试装配）。
	DocSVC *doc.Service
	// DocReader 文档事件读路径（doc:{id} 频道 SSE 追平）：nil = doc SSE 404。
	DocReader doc.DocEventReader
	// ExtDocs 外部云文档集成面（RFC-0016 多 provider：腾讯/飞书）：nil = extdocs
	// 端点 404（测试装配）。
	ExtDocs *extdocs.Service
	// SheetTransfers 表格手动交换服务（RFC-0017 M2）：nil = 交换端点 404。
	// 与 ExtDocs 双依赖（provider 注册表来自后者）。
	SheetTransfers *extdocs.SheetTransferService
	// Diagnostics 自诊断 bundle 构造器（M4-0）：nil = 诊断端点 404。
	// 内容纪律：不含凭据/环境变量（OQ-20）——版本/运行时/数据面统计/注册表状态/日志尾。
	Diagnostics func() (map[string]any, error)
	// CheckpointSVC Run 检查点服务（0.7.3 / ADR-0040）：nil = 检查点端点 503（测试装配）。
	CheckpointSVC *checkpoint.Service
	// MemorySVC 分域记忆服务（0.7.0 / ADR-0037）：nil = 记忆端点 503（测试装配）。
	MemorySVC *memory.Service
	// MemoryForget 记忆 Forget 编排闭包（0.7.8 / ADR-0045）：墓碑化 + 托管
	// 包扫描 → 影响报告；nil = forget 端点 503（测试装配）。
	MemoryForget func(ctx context.Context, memoryID, note string) (memory.DeletionReport, error)
	// BundleSVC Portable Agent Bundle 导出服务（0.7.5 / ADR-0042）：nil =
	// bundle 端点 503（测试装配）。
	BundleSVC *bundle.Service
	// BundleImportSVC Bundle 导入预检服务（0.7.6 / ADR-0043）：nil = 导入
	// 端点 503（测试装配）。
	BundleImportSVC *bundle.ImportService
	// BundleActivationSVC Bundle 激活服务（0.7.7 / ADR-0044）：nil = 激活
	// 端点 503（测试装配）。
	BundleActivationSVC *bundle.ActivationService
	// ShellOpenURL 桌面壳系统浏览器打开面（手工注册路由 POST /v1/shell/open-external，
	// 非 apigen 契约）：nil = 端点不注册（服务端形态）。WebView 不处理 window.open，
	// SPA 的外链兜底经此请壳调系统浏览器；回调纪律见 shell.go。
	ShellOpenURL func(url string) error
}

// New 构造路由。对外契约面（ADR-0007）由 apigen 生成的 ServerInterface +
// 路由模式接线：操作集与 spec 一致是编译期保证（漏实现即编译失败）；
// 内嵌 UI 与 -dev 调试端点不在对外契约内，保持手工注册。
func New(deps Deps) http.Handler {
	s := &server{deps: deps}
	mux := http.NewServeMux()
	// GET 兜底走 UI（SPA 静态产物 + 前端路由回退）；/v1/* 未匹配路径显式 404，
	// 不被 SPA 回退吞掉（非 dev 的 debug 端点 404 语义由此保持）。
	mux.HandleFunc("GET /", s.handleUI)
	if deps.Dev {
		// 开发者模式（M1 v1.8）：只读调试面——非 dev 不注册（404 而非 403，不暴露面）
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/state", s.handleDebugState)
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/events", s.handleDebugEvents)
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/waves", s.handleDebugWaves)
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/claims", s.handleDebugClaims)
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/memory", s.handleDebugMemory)
		mux.HandleFunc("GET /v1/debug/rooms/{room_id}/export", s.handleDebugExport)
		mux.HandleFunc("GET /v1/debug/docs/{doc_id}/export", s.handleDebugDocExport)
	}
	// 桌面壳集成面（非对外契约，同 /v1/debug 类别）：仅壳装配注册。
	if deps.ShellOpenURL != nil {
		mux.HandleFunc("POST /v1/shell/open-external", s.handleShellOpenExternal)
	}
	return apigen.HandlerWithOptions(s, apigen.StdHTTPServerOptions{BaseRouter: mux})
}

type server struct {
	deps Deps
}

// commandRequest 对外命令 DTO（command.schema.json 契约）。
type commandRequest struct {
	CommandKind         string          `json:"command_kind"`
	ExpectedRoomVersion int64           `json:"expected_room_version"`
	IdempotencyKey      string          `json:"idempotency_key"`
	IssuedAt            string          `json:"issued_at"`
	Payload             json.RawMessage `json:"payload"`
}

type errorResponse struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// GetHealthz 存活探针（apigen.ServerInterface；对外契约操作）。
func (s *server) GetHealthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
}

// CreateRoom / SubmitRoomCommand：命令上行（请求解码留在本包手工实现——
// DisallowUnknownFields 严格拒收是 M1 以来的契约纪律，strict-server 包装会
// 接管解码并静默放行未知字段，故边界模型只采用接口与路由层）。
func (s *server) CreateRoom(w http.ResponseWriter, r *http.Request) {
	s.execute(w, r, "")
}

func (s *server) SubmitRoomCommand(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID) {
	s.execute(w, r, roomID)
}

func (s *server) execute(w http.ResponseWriter, r *http.Request, roomID string) {
	if !s.guardWrite(w, r, true) {
		return
	}
	traceID := ensureTraceID(w, r)                 // 命令→事件→outbox→适配器链路的排障口子
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 二轮审校 #20：命令体 1MiB 上限
	var req commandRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "命令体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "命令体 JSON 不合法："+err.Error())
		return
	}
	s.debugf("httpapi: command received", "trace_id", traceID, "kind", req.CommandKind, "room", roomID)
	res, err := s.deps.SVC.ExecuteCommand(r.Context(), s.deps.Actor, room.Command{
		RoomID:              roomID,
		CommandKind:         req.CommandKind,
		ExpectedRoomVersion: req.ExpectedRoomVersion,
		IdempotencyKey:      req.IdempotencyKey,
		IssuedAt:            req.IssuedAt,
		Payload:             req.Payload,
	})
	if err != nil {
		s.debugf("httpapi: command rejected", "trace_id", traceID, "kind", req.CommandKind, "err", err)
		s.writeDomainError(w, err)
		return
	}
	s.debugf("httpapi: command committed", "trace_id", traceID,
		"event_id", res.EventID, "room_version", res.RoomVersion, "replayed", res.Replayed)
	writeJSON(w, http.StatusOK, apigen.CommandResponse{
		RoomId:      res.RoomID,
		EventId:     res.EventID,
		RoomVersion: res.RoomVersion,
		Replayed:    res.Replayed,
	})
}

func (s *server) writeDomainError(w http.ResponseWriter, err error) {
	code, status := "internal", http.StatusInternalServerError
	switch {
	case errors.Is(err, room.ErrInvalidCommand):
		code, status = "invalid_command", http.StatusBadRequest
	case errors.Is(err, room.ErrVersionConflict):
		code, status = "version_conflict", http.StatusConflict
	case errors.Is(err, room.ErrIdempotencyConflict):
		code, status = "idempotency_conflict", http.StatusConflict
	case errors.Is(err, room.ErrRoomNotFound):
		code, status = "room_not_found", http.StatusNotFound
	}
	if status == http.StatusInternalServerError && s.deps.Logger != nil {
		s.deps.Logger.Error("httpapi: command failed", "err", err)
	}
	writeError(w, status, code, err.Error())
}

// SubscribeRoomEvents：SSE 订阅（apigen.ServerInterface）。cursor 空串 = 从头；
// 断线自动重连（EventSource）携带 Last-Event-ID 头时以其续传（二轮审校 #14：忽略
// 该头会整段重放，UI 时间线重复）；先订阅后追平（间隙事件由 position 去重）；
// 慢消费者断流发 resync_required。
func (s *server) SubscribeRoomEvents(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID, params apigen.SubscribeRoomEventsParams) {
	cursor := ""
	if params.Cursor != nil {
		cursor = *params.Cursor
	}
	if cursor == "" {
		cursor = r.Header.Get("Last-Event-ID") // 浏览器自动重连的标准续传位
	}
	if _, err := protocol.DecodeCursor(cursor); err != nil {
		writeError(w, http.StatusBadRequest, "bad_cursor", err.Error())
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "no_streaming", "响应不支持流式")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	lastPos, _ := protocol.DecodeCursor(cursor)
	writeStored := func(ev room.StoredEvent) {
		pos, err := protocol.DecodeCursor(ev.Cursor)
		if err != nil || pos <= lastPos {
			return
		}
		lastPos = pos
		writeSSE(w, ev.Envelope.Type, ev.Cursor, mustMarshalView(ev))
	}

	// 订阅先于追平：追平查询与订阅之间的事件会在两个通道各出现一次，position 去重兜底
	sub := s.deps.Hub.Subscribe(roomID, 256)
	defer sub.Close()

	writeResync := func(reason string) {
		fmt.Fprintf(w, "event: resync_required\ndata: %s\n\n", mustMarshalJSON(map[string]any{"reason": reason}))
		flusher.Flush()
	}

	// 追平分页：积压超一批（1000）也必须补齐——next 游标循环续读直至追平
	cur := cursor
	for {
		events, next, err := s.deps.Reader.EventsAfter(r.Context(), roomID, cur, 1000)
		if err != nil {
			writeResync("catch_up_failed") // RFC-0001 §订阅：缺口/失败 → 具名信号，客户端走快照恢复
			return
		}
		for _, ev := range events {
			writeStored(ev)
		}
		if next == "" || len(events) == 0 {
			break
		}
		cur = next
	}
	fmt.Fprint(w, ": stream: open\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-sub.C:
			if !ok {
				writeResync("slow_consumer") // 断流必须可见：客户端携最后 id 重连或走快照
				fmt.Fprint(w, ": server: slow-consumer\n\n")
				flusher.Flush()
				return
			}
			if ev.Cursor == "" {
				// 瞬态帧（draft.update）：无 id、不入去重序——断线不补发，正式内容以事件流为准
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, ev.Data)
				flusher.Flush()
				continue
			}
			pos, err := protocol.DecodeCursor(ev.Cursor)
			if err != nil || pos <= lastPos {
				continue
			}
			lastPos = pos
			fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", ev.Cursor, ev.Type, ev.Data)
			flusher.Flush()
		}
	}
}

// HubConsumer 把 outbox 条目转成外部视图投递给 Hub（main 接线用）。
// 永不返回错误：SSE 是 best-effort 通道（毒条目跳过即可，不能阻塞引擎侧的持久投递）。
func HubConsumer(hub *sse.Hub) outbox.Consumer {
	return outbox.ConsumerFunc(func(_ context.Context, entry outbox.Entry) error {
		var env protocol.Envelope
		if err := json.Unmarshal(entry.Envelope, &env); err != nil {
			return nil
		}
		cursor := protocol.EncodeCursor(entry.GlobalPos)
		view := protocol.ToEventView(env, cursor)
		data, err := json.Marshal(view)
		if err != nil {
			return nil
		}
		hub.Publish(entry.RoomID, sse.ViewEvent{Cursor: cursor, Type: env.Type, Data: data})
		return nil
	})
}

func writeSSE(w http.ResponseWriter, event, id string, data []byte) {
	fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, event, data)
}

// guardWrite 变更端点的写防护（复审 #18；四轮复审 #15 收紧；M2 owner token 收口）。三层：
//  1. Origin 头存在时必须通过 originAllowed——host 必须是回环（localhost/127.x/::1；
//     DNS rebinding 把域名解析到 127.0.0.1 时 Origin host 是攻击者域名，非回环即拒），
//     端口必须与配置 Authority（真实监听地址）一致；Authority 未配置（测试装配）时
//     与请求 Host 的端口比对（host 回环判定已先行，rebinding 不受影响）。
//     非浏览器客户端无 Origin，放行。
//  2. 带 body 的端点要求 Content-Type: application/json（跨站自定义头触发预检，
//     本服务无 CORS 应答 → 预检即拒；同时挡掉跨站表单的默认类型）。
//  3. OwnerToken 配置时要求 X-Owner-Token 匹配（401）——Origin 门的纵深防线：
//     即便跨源判定存在绕过面，无凭据写仍被拒（token 的读取口 bootstrap 自身过
//     跨源门，rebinding 页面同源化后也读不到）。
func (s *server) guardWrite(w http.ResponseWriter, r *http.Request, requireJSON bool) bool {
	if !s.guardOriginCT(w, r, requireJSON) {
		return false
	}
	if s.deps.OwnerToken != "" && r.Header.Get("X-Owner-Token") != s.deps.OwnerToken {
		writeError(w, http.StatusUnauthorized, "owner_token_required", "写端点需要 X-Owner-Token（经 /v1/owner/bootstrap 获取）")
		return false
	}
	return true
}

// guardOriginCT 前两层（跨源门 + Content-Type 门）——bootstrap 取凭据口自身
// 用这层（token 层对它是鸡蛋问题：取凭据前无凭据）。
func (s *server) guardOriginCT(w http.ResponseWriter, r *http.Request, requireJSON bool) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		if u, err := url.Parse(origin); err != nil || !s.originAllowed(u, r.Host) {
			writeError(w, http.StatusForbidden, "origin_rejected", "跨源写被拒绝（本地 owner API）")
			return false
		}
	}
	if requireJSON && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type 须为 application/json")
		return false
	}
	return true
}

// GetOwnerBootstrap 第一方客户端引导（apigen.ServerInterface）：返回 owner token。
// 读取口本身过跨源门——DNS rebinding 页面把请求同源化后 Origin 仍是攻击者域名，
// 403 拒读；无 Origin 的本机客户端可达（同用户本机进程本就等效 owner——数据目录
// 与 token 文件同为 0600 owner-only）。未启用 token 的装配返回 404（路由由 apigen
// 按 spec 恒注册，语义在 handler 内收敛）。
func (s *server) GetOwnerBootstrap(w http.ResponseWriter, r *http.Request) {
	if s.deps.OwnerToken == "" {
		writeError(w, http.StatusNotFound, "owner_token_disabled", "本装配未启用 owner token")
		return
	}
	if !s.guardOriginCT(w, r, false) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": s.deps.OwnerToken})
}

// originAllowed 跨源判定：壳集成信任源（ExtraOriginHosts，M2 桌面壳）精确放行；
// 其余 host 侧恒要求回环（配置 authority 的 host 或通用回环名），端口侧与配置
// Authority 对齐（rebinding 后请求 Host 会随攻击者域名走，不可作准）。
func (s *server) originAllowed(u *url.URL, requestHost string) bool {
	host := u.Hostname()
	for _, trusted := range s.deps.ExtraOriginHosts {
		if host == trusted {
			return true
		}
	}
	ip := net.ParseIP(host)
	hostLoop := host == "localhost" || (ip != nil && ip.IsLoopback())
	if !hostLoop {
		return false
	}
	port := u.Port()
	if s.deps.Authority != "" {
		_, authPort, _ := net.SplitHostPort(s.deps.Authority)
		return port == authPort
	}
	// 测试装配（无 Authority）：与请求 Host 的端口比对——host 回环判定已排除 rebinding
	_, reqPort, _ := net.SplitHostPort(requestHost)
	return port == reqPort
}

func mustMarshalJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return []byte(`{}`)
	}
	return raw
}

func mustMarshalView(ev room.StoredEvent) []byte {
	view := protocol.ToEventView(ev.Envelope, ev.Cursor)
	raw, err := json.Marshal(view)
	if err != nil {
		return []byte(`{}`)
	}
	return raw
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	var body errorResponse
	body.Error.Code = code
	body.Error.Message = message
	writeJSON(w, status, body)
}

// ---- 宿主层可执行程序端点（RFC-0002 双层管理的宿主面；apigen.ServerInterface）----

// ListAgents 当前在席座位 + 已发现未启用项（apigen.ServerInterface）——
// 建房选择页候选集与"还有谁未启用"的如实展示（v1.24 dogfood #1）。
// 引擎未就绪（宿主扫描期）返回空列表而非阻塞。
func (s *server) ListAgents(w http.ResponseWriter, _ *http.Request) {
	agents := []map[string]any{}
	if s.deps.Seats != nil {
		for _, seat := range s.deps.Seats() {
			agents = append(agents, map[string]any{
				"participant_id": seat.ParticipantID,
				"adapter":        seat.Profile.Adapter,
				"display_name":   seat.Profile.DisplayName,
			})
		}
	}
	disabled := []map[string]any{}
	if s.deps.Harness != nil {
		for _, exe := range s.deps.Harness.List() {
			if exe.Enabled {
				continue
			}
			channel := exe.Channel
			if channel == "" {
				channel = harness.ChannelCLI // 注册表口径：空值按 cli 处理（与座位面一致）
			}
			disabled = append(disabled, map[string]any{
				"adapter": exe.Adapter,
				"channel": channel,
				"version": exe.Version,
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents, "disabled": disabled})
}

// ListIdentityAgents 独立 Agent 身份列表（0.5.0 / ADR-0017；apigen.ServerInterface）。
// 只读观察面：读取前经服务内幂等同步（注册表 → 身份表）最终一致。
func (s *server) ListIdentityAgents(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil {
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "身份注册表未配置")
		return
	}
	agents, err := s.deps.Identity.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "identity_read_failed", err.Error())
		return
	}
	if agents == nil {
		agents = []personalagent.AgentView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": agents})
}

// GetIdentityAgent 单个 Agent 身份详情（0.5.0 / ADR-0017）。
func (s *server) GetIdentityAgent(w http.ResponseWriter, r *http.Request, agentID string) {
	if s.deps.Identity == nil {
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "身份注册表未配置")
		return
	}
	view, ok, err := s.deps.Identity.Get(r.Context(), agentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "identity_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "identity_not_found", "Agent 身份不存在")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// CreateIdentityAgent 手动建身份（0.5.1 / ADR-0018；apigen.ServerInterface）。
// source=manual、active 出生；为 0.5.2+ Slot 任职 / Worker 晋升预留主体。
func (s *server) CreateIdentityAgent(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil {
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "身份注册表未配置")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.ManualAgentRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	adapter := ""
	if req.Adapter != nil {
		adapter = *req.Adapter
	}
	view, err := s.deps.Identity.CreateManual(r.Context(), req.DisplayName, adapter)
	if err != nil {
		if errors.Is(err, personalagent.ErrInvalidAgent) {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

// TransitionAgentLifecycle 生命周期转移（0.5.1 / ADR-0018）：
// suspend / resume / retire；非法转移 409（不静默幂等），未知身份 404。
func (s *server) TransitionAgentLifecycle(w http.ResponseWriter, r *http.Request, agentID string) {
	if s.deps.Identity == nil {
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "身份注册表未配置")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.LifecycleTransitionRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	reason := ""
	if req.Reason != nil {
		reason = *req.Reason
	}
	ctx := r.Context()
	var res personalagent.LifecycleResult
	var err error
	switch req.Action {
	case apigen.Suspend:
		res, err = s.deps.Identity.Suspend(ctx, agentID, reason)
	case apigen.Resume:
		res, err = s.deps.Identity.Resume(ctx, agentID, reason)
	case apigen.Retire:
		res, err = s.deps.Identity.Retire(ctx, agentID, reason)
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "action 须为 suspend | resume | retire")
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, personalagent.ErrAgentNotFound):
			writeError(w, http.StatusNotFound, "identity_not_found", "Agent 身份不存在")
		case errors.Is(err, personalagent.ErrInvalidTransition):
			writeError(w, http.StatusConflict, "invalid_transition", err.Error())
		default:
			s.writeDomainError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// ListIdentityAgentEvents 事件流只读审计面（0.5.1 / ADR-0018）。
func (s *server) ListIdentityAgentEvents(w http.ResponseWriter, r *http.Request, agentID string) {
	if s.deps.Identity == nil {
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", "身份注册表未配置")
		return
	}
	evs, ok, err := s.deps.Identity.Events(r.Context(), agentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "identity_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "identity_not_found", "Agent 身份不存在")
		return
	}
	out := make([]apigen.AgentEvent, 0, len(evs))
	for _, ev := range evs {
		view, err := agentEventView(ev)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "identity_read_failed", err.Error())
			return
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// agentEventView personalagent.AgentEvent → apigen.AgentEvent（payload 展开为
// 对象、occurred_at 解析为时间戳——schema 形态）。
func agentEventView(ev personalagent.AgentEvent) (apigen.AgentEvent, error) {
	ts, err := time.Parse(time.RFC3339, ev.OccurredAt)
	if err != nil {
		return apigen.AgentEvent{}, fmt.Errorf("事件时间 %q: %w", ev.OccurredAt, err)
	}
	var payload map[string]interface{}
	if len(ev.Payload) > 0 {
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return apigen.AgentEvent{}, fmt.Errorf("事件 payload: %w", err)
		}
	}
	return apigen.AgentEvent{
		Seq:        ev.Seq,
		AgentId:    ev.AgentID,
		EventType:  apigen.AgentEventEventType(ev.EventType),
		OccurredAt: ts,
		Payload:    payload,
	}, nil
}

func (s *server) ListHarnessExecutables(w http.ResponseWriter, r *http.Request) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	// 读前身份同步（审校 P2#2）：设置页登记/启停后只刷新本列表，不先调身份
	// API——同步必须发生在该用户流程内，agent_id 徽标才会即时出现。幂等，失败
	// 降级（身份读面另有惰性兜底）。
	if s.deps.Identity != nil {
		_, _ = s.deps.Identity.SyncFromHarness(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{"executables": s.deps.Harness.List()})
}

type manualExecutableRequest struct {
	Adapter string `json:"adapter"`
	Runtime string `json:"runtime"`
	Distro  string `json:"distro"`
	Path    string `json:"path"`
	Version string `json:"version"`
	Channel string `json:"channel"` // 可选渠道覆盖（ADR-0012）：cli 或 app:<小写>
	// Bundle 可选内嵌 bundle 路径覆盖（zcode 桌面形态非约定布局时的逃生口；
	// 空值按 exe 同级约定布局推断——AddManual 侧）。
	Bundle string `json:"bundle"`
}

func (s *server) AddHarnessExecutable(w http.ResponseWriter, r *http.Request) {
	if s.deps.Harness == nil || s.deps.ProbeRunner == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表/探测面未配置")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 二轮审校 #20：登记体 1MiB 上限
	var req manualExecutableRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) { // 复审 #21：超限是 413，不是 400
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "登记体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "登记体不合法："+err.Error())
		return
	}
	if err := s.deps.Harness.AddManual(r.Context(), s.deps.ProbeRunner, harness.Executable{
		Adapter: req.Adapter, Runtime: req.Runtime, Distro: req.Distro,
		Path: req.Path, Version: req.Version, Channel: req.Channel, Bundle: req.Bundle,
	}); err != nil {
		if errors.Is(err, harness.ErrInvalidEntry) {
			writeError(w, http.StatusBadRequest, "invalid_entry", err.Error())
			return
		}
		s.writeDomainError(w, err)
		return
	}
	// 手动登记后即同步运行时（ADR-0026：免重启重发现；失败不夺登记结果）
	if s.deps.Runtimes != nil {
		if _, _, serr := s.deps.Runtimes.SyncFromSource(r.Context()); serr != nil {
			s.debugf("httpapi: runtime sync after manual register failed", "err", serr)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"status": "registered"})
}

func (s *server) EnableHarnessExecutable(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	s.setEnabled(w, r, id, true)
}

func (s *server) DisableHarnessExecutable(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	s.setEnabled(w, r, id, false)
}

// runtimeUpdateRequest 运行参数更新体：主字段全量替换；评估字段省略保留、
// 显式空串清除，避免旧客户端更新主字段时误删评估覆盖。
type runtimeUpdateRequest struct {
	Model               string  `json:"model"`
	ReasoningEffort     string  `json:"reasoning_effort"`
	EvalModel           *string `json:"eval_model"`
	EvalReasoningEffort *string `json:"eval_reasoning_effort"`
}

// UpdateHarnessExecutable PUT /v1/harness/executables/{id}：更新运行参数。
// 座位在下次 resync（≤10s）拿到新参数——设置页保存后无须重启。
func (s *server) UpdateHarnessExecutable(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req runtimeUpdateRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	updated, err := s.deps.Harness.UpdateRuntime(id, harness.RuntimePatch{
		Model: req.Model, ReasoningEffort: req.ReasoningEffort,
		EvalModel: req.EvalModel, EvalReasoningEffort: req.EvalReasoningEffort,
	})
	if err != nil {
		if errors.Is(err, harness.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		if errors.Is(err, harness.ErrInvalidEntry) {
			writeError(w, http.StatusBadRequest, "invalid_entry", err.Error())
			return
		}
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok", "model": updated.Model, "reasoning_effort": updated.ReasoningEffort,
		"eval_model": updated.EvalModel, "eval_reasoning_effort": updated.EvalReasoningEffort,
	})
}

// GetHarnessExecutableModels GET /v1/harness/executables/{id}/models：模型候选
// 与统一强度能力面。Codex/Claude 固定候选；MiniMax 动态档位自由输入；
// Kimi/ZCode 明确不支持。
func (s *server) GetHarnessExecutableModels(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	opts, err := s.deps.Harness.RuntimeOptionsOf(r.Context(), id, s.deps.ProbeRunner)
	if err != nil {
		if errors.Is(err, harness.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, opts)
}

// GetHarnessExecutableUpdateCheck GET /v1/harness/executables/{id}/update-check：
// Agent CLI 版本检测（0.4.1）——注册表探测版本对照上游最新版（npm view 经登录
// shell 实查，缓存 30 分钟）。检测失败返回 200 + note（环境态不 5xx）。
func (s *server) GetHarnessExecutableUpdateCheck(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	check, err := s.deps.Harness.CheckUpdate(r.Context(), id, s.deps.ProbeRunner)
	if err != nil {
		if errors.Is(err, harness.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", err.Error())
			return
		}
		s.writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, check)
}

// RunHarnessExecutableUpdate POST /v1/harness/executables/{id}/update：启动
// 更新任务（0.4.1 过程可视化）：异步执行，202 受理即返（started=本次启动 /
// running=同实例任务在途幂等），过程日志经 GET .../update/stream SSE 逐行转发。
// kimi/zcode 无自动通道 → 409 no_update_channel（note 携指引）。
func (s *server) RunHarnessExecutableUpdate(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门（enable/disable 同口径）
		return
	}
	if s.deps.ProbeRunner == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "无探测执行面（ProbeRunner 未配置）")
		return
	}
	started, err := s.deps.Harness.StartUpdate(r.Context(), id, s.deps.ProbeRunner)
	if err != nil {
		switch {
		case errors.Is(err, harness.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", err.Error())
		case errors.Is(err, harness.ErrNoUpdateChannel):
			writeError(w, http.StatusConflict, "no_update_channel", err.Error())
		default:
			s.writeDomainError(w, err)
		}
		return
	}
	status := "running"
	if started {
		status = "started"
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": status})
}

// GetHarnessExecutableUpdateStream GET /v1/harness/executables/{id}/update/stream：
// 更新任务过程日志 SSE（0.4.1 可视化）——连接即重放已积累行，随后实时逐行转发
// （子进程 stdout/stderr 管道转发），终态（done/failed）后关流。只读观察面：
// 无写门（与房间 SSE 读面同口径；启动更新仍走 owner 门控的 POST）。无任务时
// 发 idle 事件即关。15s 注释心跳防中间层缓冲。
func (s *server) GetHarnessExecutableUpdateStream(w http.ResponseWriter, r *http.Request, id apigen.ExecutableID) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "no_streaming", "响应不支持流式")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(ev harness.UpdateEvent) {
		fmt.Fprintf(w, "data: %s\n\n", mustMarshalJSON(ev))
		flusher.Flush()
	}
	events, cancel, ok := s.deps.Harness.SubscribeUpdateEvents(id)
	if !ok {
		send(harness.UpdateEvent{Kind: "idle"})
		return
	}
	defer cancel()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev, open := <-events:
			if !open {
				return
			}
			send(ev)
			if ev.Kind == "done" || ev.Kind == "failed" {
				return
			}
		}
	}
}

func (s *server) setEnabled(w http.ResponseWriter, r *http.Request, id string, enabled bool) {
	if s.deps.Harness == nil {
		writeError(w, http.StatusServiceUnavailable, "harness_unavailable", "宿主注册表未配置")
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门，不校验 Content-Type
		return
	}
	if err := s.deps.Harness.SetEnabled(id, enabled); err != nil {
		switch {
		case errors.Is(err, harness.ErrLoginRequired):
			writeError(w, http.StatusConflict, "login_required", err.Error())
		case errors.Is(err, harness.ErrNotFound):
			writeError(w, http.StatusNotFound, "not_found", err.Error())
		default:
			s.writeDomainError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "enabled": enabled})
}

// GetRoomSnapshot：快照四元组（room_version + opaque watermark + 投影/算法版本 + Timeline）。
// participants 在装配层注入（本地 owner + 引擎座位；非投影产物——ADR-0011 注记）。
func (s *server) GetRoomSnapshot(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID) {
	events, err := s.readAllEvents(r, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "snapshot_failed", err.Error())
		return
	}
	if len(events) == 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "房间不存在或尚无事件")
		return
	}
	snap := room.ProjectSnapshot(roomID, events)
	snap.Participants = s.snapshotParticipants()
	writeJSON(w, http.StatusOK, snap)
}

// snapshotParticipants 快照参与者装配（UI 重设计切片 1）：本地 owner（human）+ 引擎
// 当前座位（agent，含 harness 渠道标签）。display_name 取引擎已知名字（Owner/Echo/Codex/
// Kimi），缺省回退 participant_id。本切片 seat_status 恒 seated。
func (s *server) snapshotParticipants() []room.ParticipantView {
	parts := []room.ParticipantView{{
		ParticipantID: s.deps.Actor.ParticipantID,
		Kind:          s.deps.Actor.Kind,
		DisplayName:   "Owner",
		SeatStatus:    "seated",
	}}
	if s.deps.Seats != nil {
		for _, seat := range s.deps.Seats() {
			name := seat.Profile.DisplayName
			if name == "" {
				name = seat.ParticipantID
			}
			parts = append(parts, room.ParticipantView{
				ParticipantID: seat.ParticipantID,
				Kind:          "agent",
				DisplayName:   name,
				Adapter:       seat.Profile.Adapter,
				Channel:       seat.Profile.Channel,
				SeatStatus:    "seated",
			})
		}
	}
	return parts
}

// ListRooms 房间列表（apigen.ServerInterface；UI 重设计切片 1）。只读 GET——
// 与既有读端点一致：不设 owner token 门（形态约束见 spec 顶部说明）。
func (s *server) ListRooms(w http.ResponseWriter, r *http.Request) {
	rooms, err := s.deps.SVC.ListRooms(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
}

// GetRoomMemory 记忆查看面（M3-3，apigen.ServerInterface）：编辑后胶囊 +
// edit_history + 容量水位——与语境注入同源投影（纠错生效于下次组装可证）。
// v1.70 扩展：策展条目（agent 每波评审自助沉淀）+ 合并水位。
func (s *server) GetRoomMemory(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID) {
	events, err := s.readAllEvents(r, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "memory_read_failed", err.Error())
		return
	}
	if len(events) == 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "房间不存在或尚无事件")
		return
	}
	envs := make([]protocol.Envelope, len(events))
	for i := range events {
		envs[i] = events[i].Envelope
	}
	curated := room.CuratedEntriesOf(events)
	if curated == nil {
		curated = []room.CuratedEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"room_id":        roomID,
		"capsules":       room.MemoryCapsulesOf(events),
		"capsule_budget": room.CapsuleBudgetOf(envs),
		"curated":        curated,
		"curated_budget": room.ConstantPlaneOf(envs).Stat,
	})
}

// GetRoomContext 语境平面全景（v1.70 展示对齐，apigen.ServerInterface）：
// 与引擎组装同源的纯函数快照——"模型看得到的，开发者也能看得到"。
func (s *server) GetRoomContext(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID) {
	events, err := s.readAllEvents(r, roomID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "context_read_failed", err.Error())
		return
	}
	if len(events) == 0 {
		writeError(w, http.StatusNotFound, "room_not_found", "房间不存在或尚无事件")
		return
	}
	writeJSON(w, http.StatusOK, room.ContextPanoramaOf(roomID, events))
}

// GetRoomReceipts 回执流水（v1.70 展示对齐，apigen.ServerInterface）：AR-16
// 正式面——每次运行"实际交付了什么"可查；nil Lister（测试装配）404 不暴露面。
func (s *server) GetRoomReceipts(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID, params apigen.GetRoomReceiptsParams) {
	if s.deps.ReceiptLister == nil {
		writeError(w, http.StatusNotFound, "receipts_unavailable", "回执查询面未装配")
		return
	}
	limit := 20
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > 100 {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit 须为 1..100")
			return
		}
		limit = *params.Limit
	}
	receipts, err := s.deps.ReceiptLister.ReceiptsOf(r.Context(), roomID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "receipts_read_failed", err.Error())
		return
	}
	if receipts == nil {
		receipts = []contextx.Receipt{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"room_id": roomID, "receipts": receipts})
}

// SearchRoomMessages 房内全文检索（M3-3 按需平面，apigen.ServerInterface）：
// Searcher（SQLite FTS5 trigram）优先，nil 回退线性基准（语义一致）。
func (s *server) SearchRoomMessages(w http.ResponseWriter, r *http.Request, roomID apigen.RoomID, params apigen.SearchRoomMessagesParams) {
	q := strings.TrimSpace(params.Q)
	if q == "" || len([]rune(q)) > 200 {
		writeError(w, http.StatusBadRequest, "bad_query", "q 必填 1..200 字")
		return
	}
	limit := 20
	if params.Limit != nil {
		if *params.Limit < 1 || *params.Limit > 100 {
			writeError(w, http.StatusBadRequest, "bad_limit", "limit 须为 1..100")
			return
		}
		limit = *params.Limit
	}
	actor := ""
	if params.Actor != nil {
		actor = *params.Actor
	}
	var hits []room.SearchHit
	if s.deps.Searcher != nil {
		var err error
		hits, err = s.deps.Searcher.SearchMessages(r.Context(), roomID, q, actor, "", limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "search_failed", err.Error())
			return
		}
	} else {
		events, err := s.readAllEvents(r, roomID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "search_failed", err.Error())
			return
		}
		hits = room.SearchMessages(events, q, actor, "", limit)
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

// handleUI：GET 兜底——SPA 静态产物 + 前端路由回退（M2 真实界面，v1.7 制度化）。
// /v1/* 未匹配路径显式 404：API 命名空间不被 SPA 回退吞掉（非 dev 的 debug
// 端点"未注册即 404 不暴露面"语义由此保持）。UI 未装配（测试/兜底）时回退
// M1 内嵌最小 webui。开发者模式注入沿用 M1 机制：MOSAIC_DEV=false → true。
func (s *server) handleUI(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		writeError(w, http.StatusNotFound, "not_found", "未知 API 路径")
		return
	}
	if s.deps.UI == nil {
		html := indexHTML
		if s.deps.Dev {
			html = strings.Replace(html, "const MOSAIC_DEV = false;", "const MOSAIC_DEV = true;", 1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}
	upath := strings.TrimPrefix(r.URL.Path, "/")
	if upath != "" {
		if f, err := s.deps.UI.Open(upath); err == nil {
			_ = f.Close()
			// /assets/ 下是 Vite 内容哈希资产：长缓存 + immutable；其余（如 favicon）保守 no-cache。
			if strings.HasPrefix(upath, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "no-cache")
			}
			http.FileServerFS(s.deps.UI).ServeHTTP(w, r)
			return
		}
		// 前端路由回退：非资产路径一律 index.html
	}
	s.serveSpaIndex(w)
}

// serveSpaIndex 输出（按 dev 注入后的）SPA index.html。每次读取——本地单用户
// 面板频次极低，不值得为它建缓存。
func (s *server) serveSpaIndex(w http.ResponseWriter) {
	raw, err := fs.ReadFile(s.deps.UI, "index.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ui_missing", "SPA index 缺失")
		return
	}
	if s.deps.Dev {
		raw = []byte(strings.Replace(string(raw), "const MOSAIC_DEV = false;", "const MOSAIC_DEV = true;", 1))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// no-cache：客户端每次校验——WebView2 持久缓存会跨进程存活（实证：重建产物后壳内
	// 仍显旧 UI），哈希资产走 immutable，入口页必须总是拿到最新。
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(raw)
}

// DraftConsumer 把引擎草稿流桥到 SSE（draft.update 瞬态帧：无 id、不入事件日志、
// 断线不补发——客户端以最新草稿状态渲染，正式消息以 message.posted 为准）。
func DraftConsumer(hub *sse.Hub) room.DraftSink {
	return func(roomID, participantID string, u agent.DraftUpdate) {
		data, err := json.Marshal(map[string]any{
			"room_id": roomID, "participant_id": participantID,
			"kind": u.Kind, "text": u.Text, "stage": u.Stage,
		})
		if err != nil {
			return
		}
		hub.Publish(roomID, sse.ViewEvent{Cursor: "", Type: "draft.update", Data: data})
	}
}

// WaveSkipConsumer 把引擎波跳过通知桥到 SSE（wave.skipped 瞬态帧：同 draft.update
// 的瞬态语义——门控跳过不落事件日志，开发者模式据此在房间内解释静默原因）。
func WaveSkipConsumer(hub *sse.Hub) room.WaveSkipSink {
	return func(roomID, reason string) {
		data, err := json.Marshal(map[string]any{"room_id": roomID, "reason": reason})
		if err != nil {
			return
		}
		hub.Publish(roomID, sse.ViewEvent{Cursor: "", Type: "wave.skipped", Data: data})
	}
}

// SeatStatusConsumer 把座位级状态通知桥到 SSE（seat.status 瞬态帧，M4-2 协作
// 状态）：eval_failed/generate_failed 携适配器错误串——配额耗尽/网络不可达/
// 超时的真实原因进房间可见面（v1.50/58 实证此类原因此前只进日志）。瞬态：
// 断线不补发；权威重建面是 intent.recorded/message.posted。
func SeatStatusConsumer(hub *sse.Hub) room.SeatStatusSink {
	return func(roomID, participantID, status, detail string) {
		data, err := json.Marshal(map[string]any{
			"room_id": roomID, "participant_id": participantID,
			"status": status, "detail": detail,
		})
		if err != nil {
			return
		}
		hub.Publish(roomID, sse.ViewEvent{Cursor: "", Type: "seat.status", Data: data})
	}
}

// ---- 职责模板面（RFC-0018 §5 / ADR-0019，0.5.2；apigen.ServerInterface）----

// ListSlotSpecs 谱系列表（只读）。
func (s *server) ListSlotSpecs(w http.ResponseWriter, r *http.Request) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	sums, err := s.deps.Slots.List(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if sums == nil {
		sums = []slot.SpecSummary{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"specs": sums})
}

// CreateSlotSpec 建谱系（首版 version=1）；谱系已存在 409 spec_exists。
func (s *server) CreateSlotSpec(w http.ResponseWriter, r *http.Request) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.SlotSpecCreate
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	spec, err := s.deps.Slots.Create(r.Context(), req.SlotSpecId, specContentOf(req.Name, req.Responsibility, req.Deliverables, req.Skills, req.Tools, req.Context, req.Delegation, req.Runtime, req.Handoff))
	if err != nil {
		writeSlotError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, spec)
}

// GetSlotSpecLatest 最新版本全量内容。
func (s *server) GetSlotSpecLatest(w http.ResponseWriter, r *http.Request, slotSpecID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	spec, ok, err := s.deps.Slots.Latest(r.Context(), slotSpecID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "spec_not_found", "职责模板谱系不存在")
		return
	}
	writeJSON(w, http.StatusOK, spec)
}

// ListSlotSpecVersions 全版本升序（含内容）。
func (s *server) ListSlotSpecVersions(w http.ResponseWriter, r *http.Request, slotSpecID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	versions, ok, err := s.deps.Slots.Versions(r.Context(), slotSpecID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "spec_not_found", "职责模板谱系不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

// AppendSlotSpecVersion 追加下一不可变版本（version=latest+1）。
func (s *server) AppendSlotSpecVersion(w http.ResponseWriter, r *http.Request, slotSpecID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.SlotSpecContent
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	spec, err := s.deps.Slots.AppendVersion(r.Context(), slotSpecID,
		specContentOf(req.Name, req.Responsibility, req.Deliverables, req.Skills, req.Tools, req.Context, req.Delegation, req.Runtime, req.Handoff))
	if err != nil {
		writeSlotError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, spec)
}

// writeSlotError 职责域错误映射。
func writeSlotError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, slot.ErrInvalidSpec):
		writeError(w, http.StatusBadRequest, "invalid_spec", err.Error())
	case errors.Is(err, slot.ErrSpecExists):
		writeError(w, http.StatusConflict, "spec_exists", err.Error())
	case errors.Is(err, slot.ErrNotFound):
		writeError(w, http.StatusNotFound, "spec_not_found", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "slot_write_failed", err.Error())
	}
}

// specContentOf apigen 请求体 → 域内容（字段平铺的两请求体共用）。
func specContentOf(name, responsibility string, deliverables []string,
	skills *[]apigen.SkillRef, tools, ctxList *apigen.CapabilityList,
	delegation *apigen.DelegationPolicy, runtime *apigen.RuntimeRequirements,
	handoff *apigen.HandoffRequirements) slot.SpecContent {
	c := slot.SpecContent{
		Name: name, Responsibility: responsibility, Deliverables: deliverables,
	}
	if skills != nil {
		for _, sk := range *skills {
			c.Skills = append(c.Skills, slot.SkillRef{Ref: sk.Ref, Version: sk.Version})
		}
	}
	c.Tools = capsOf(tools)
	c.Context = capsOf(ctxList)
	if delegation != nil {
		d := &slot.DelegationPolicy{MaxDepth: delegation.MaxDepth, Allowed: []string{}}
		for _, a := range delegation.Allowed {
			d.Allowed = append(d.Allowed, string(a))
		}
		c.Delegation = d
	}
	if runtime != nil {
		rt := &slot.RuntimeRequirements{WorkspaceAccess: string(runtime.WorkspaceAccess), Required: []string{}}
		for _, n := range runtime.Required {
			rt.Required = append(rt.Required, n)
		}
		c.Runtime = rt
	}
	if handoff != nil {
		h := &slot.HandoffRequirements{Required: []string{}}
		for _, n := range handoff.Required {
			h.Required = append(h.Required, n)
		}
		c.Handoff = h
	}
	return c
}

// capsOf 能力分层转换（nil 透传——缺省段不落库）。
func capsOf(cl *apigen.CapabilityList) *slot.CapabilityList {
	if cl == nil {
		return nil
	}
	out := &slot.CapabilityList{Required: []string{}, Optional: []string{}}
	out.Required = append(out.Required, cl.Required...)
	out.Optional = append(out.Optional, cl.Optional...)
	return out
}

// ---- 职责实例面（RFC-0018 §3.1/§5.2 / ADR-0020，0.5.3）----

// ListSlotInstances 实例列表（创建序，模板现势连接）。
func (s *server) ListSlotInstances(w http.ResponseWriter, r *http.Request) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	instances, err := s.deps.Slots.ListInstances(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if instances == nil {
		instances = []slot.SlotInstanceView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": instances})
}

// CreateSlotInstance 实例化职责（si_ ID + slotns_ 命名空间）；谱系未知 404。
func (s *server) CreateSlotInstance(w http.ResponseWriter, r *http.Request) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.SlotInstanceCreate
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	// 标题三态（审校 P2#3）：省略（nil）→ 缺省取模板名；显式空串/纯空白 →
	// 400（契约：minLength 1——显式提供即须有效，不与省略合流）
	title := ""
	if req.Title != nil {
		if strings.TrimSpace(*req.Title) == "" {
			writeError(w, http.StatusBadRequest, "invalid_instance", "title 显式提供时须 1–64 字（省略则取模板名）")
			return
		}
		title = *req.Title
	}
	inst, err := s.deps.Slots.CreateInstance(r.Context(), req.SlotSpecId, title)
	if err != nil {
		switch {
		case errors.Is(err, slot.ErrInvalidInstance):
			writeError(w, http.StatusBadRequest, "invalid_instance", err.Error())
		case errors.Is(err, slot.ErrNotFound):
			writeError(w, http.StatusNotFound, "spec_not_found", "职责模板谱系不存在")
		default:
			s.writeDomainError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusCreated, inst)
}

// GetSlotInstance 实例详情 / 404。
func (s *server) GetSlotInstance(w http.ResponseWriter, r *http.Request, slotInstanceID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	inst, ok, err := s.deps.Slots.GetInstance(r.Context(), slotInstanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "instance_not_found", "职责实例不存在")
		return
	}
	writeJSON(w, http.StatusOK, inst)
}

// HandoverSlotInstance 换 Agent 交接（0.7.9 / ADR-0046）：七步幂等编排——
// 职责知识确认清单 + 在办转移（paused + 承接回执）+ 私有记忆显式排除。
func (s *server) HandoverSlotInstance(w http.ResponseWriter, r *http.Request, slotInstanceID string) {
	if s.deps.Slots == nil || s.deps.SlotHandover == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.SlotHandoverRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	notes := ""
	if req.Notes != nil {
		notes = *req.Notes
	}
	rep, err := s.deps.SlotHandover.Handover(r.Context(), slotInstanceID, req.NewAgentId, notes)
	if err != nil {
		switch {
		case errors.Is(err, slot.ErrInstanceNotFound):
			writeError(w, http.StatusNotFound, "instance_not_found", "职责实例不存在")
		case errors.Is(err, slot.ErrAgentNotFound):
			writeError(w, http.StatusNotFound, "agent_not_found", "新任 Agent 不存在")
		case errors.Is(err, slot.ErrHandoverConflict):
			writeError(w, http.StatusConflict, "handover_conflict", err.Error())
		case errors.Is(err, slot.ErrAgentNotActive):
			writeError(w, http.StatusConflict, "agent_not_active", err.Error())
		case errors.Is(err, slot.ErrReadinessNotMet):
			writeError(w, http.StatusConflict, "readiness_not_met", err.Error())
		case errors.Is(err, slot.ErrInvalidBinding):
			writeError(w, http.StatusUnprocessableEntity, "invalid_binding", err.Error())
		case errors.Is(err, slot.ErrActiveBindingExists), errors.Is(err, slot.ErrInvalidTransition):
			writeError(w, http.StatusConflict, "invalid_transition", err.Error())
		default:
			s.writeDomainError(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// ---- 任职面（RFC-0018 §3.2/§5.2 / ADR-0021，0.5.4）----

// ListSlotBindings 任职列表（创建序；可按实例过滤）。
func (s *server) ListSlotBindings(w http.ResponseWriter, r *http.Request, params apigen.ListSlotBindingsParams) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	instanceID := ""
	if params.SlotInstanceId != nil {
		instanceID = *params.SlotInstanceId
	}
	bindings, err := s.deps.Slots.ListBindings(r.Context(), instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if bindings == nil {
		bindings = []slot.Binding{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bindings": bindings})
}

// PrepareSlotBinding 建任职（preparing → readiness 门 → ready）。
func (s *server) PrepareSlotBinding(w http.ResponseWriter, r *http.Request) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.BindingPrepare
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	// 版本三态（审校 P2#5）：省略（nil）→ 钉谱系最新；显式 <1 → 400（不静默
	// 换成最新版——可能绑定用户未指定的模板）
	version := 0
	if req.SlotSpecVersion != nil {
		if *req.SlotSpecVersion < 1 {
			writeError(w, http.StatusBadRequest, "invalid_binding", "slot_spec_version 显式提供时须 ≥1（省略则钉最新）")
			return
		}
		version = int(*req.SlotSpecVersion)
	}
	b, err := s.deps.Slots.PrepareBinding(r.Context(), req.SlotInstanceId, req.AgentId, version)
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, b)
}

// ActivateSlotBinding 激活任职（ready → active；单 active）。
func (s *server) ActivateSlotBinding(w http.ResponseWriter, r *http.Request, bindingID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	b, err := s.deps.Slots.ActivateBinding(r.Context(), bindingID)
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// ReleaseSlotBinding 释放任职（排空门 + 交接备注）。
func (s *server) ReleaseSlotBinding(w http.ResponseWriter, r *http.Request, bindingID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.BindingRelease
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	note := ""
	if req.HandoffNote != nil {
		note = *req.HandoffNote
	}
	res, err := s.deps.Slots.ReleaseBinding(r.Context(), bindingID, note)
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GetSlotBinding 任职详情 / 404。
func (s *server) GetSlotBinding(w http.ResponseWriter, r *http.Request, bindingID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	b, ok, err := s.deps.Slots.GetBinding(r.Context(), bindingID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "binding_not_found", "任职记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// ListSlotBindingEvents 任职事件流（只读审计面）。
func (s *server) ListSlotBindingEvents(w http.ResponseWriter, r *http.Request, bindingID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	evs, ok, err := s.deps.Slots.BindingEvents(r.Context(), bindingID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "binding_not_found", "任职记录不存在")
		return
	}
	out := make([]apigen.BindingEvent, 0, len(evs))
	for _, ev := range evs {
		view, err := bindingEventView(ev)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
			return
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// GetSlotInstanceReadiness 准入试算（只读无副作用；未就绪也是 200——报告
// 不是错误）。版本三态与 prepare 同规则：省略钉最新、显式 <1 → 400、越界
// 409。
func (s *server) GetSlotInstanceReadiness(w http.ResponseWriter, r *http.Request, slotInstanceID string, params apigen.GetSlotInstanceReadinessParams) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if params.AgentId == "" {
		writeError(w, http.StatusBadRequest, "invalid_binding", "agent_id 查询参数必填")
		return
	}
	version := 0
	if params.SlotSpecVersion != nil {
		if *params.SlotSpecVersion < 1 {
			writeError(w, http.StatusBadRequest, "invalid_binding", "slot_spec_version 显式提供时须 ≥1（省略则钉最新）")
			return
		}
		version = int(*params.SlotSpecVersion)
	}
	res, err := s.deps.Slots.Readiness(r.Context(), slotInstanceID, params.AgentId, version)
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, readinessView(res))
}

// GetSlotGrant 授权档案读取；未设置 404 grant_not_found（空授权安全缺省，
// UI 可编辑空表单——非错误态）。
func (s *server) GetSlotGrant(w http.ResponseWriter, r *http.Request, agentID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	g, ok, err := s.deps.Slots.Grant(r.Context(), agentID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "slot_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "grant_not_found", "授权档案未设置（空授权安全缺省）")
		return
	}
	writeJSON(w, http.StatusOK, grantView(g))
}

// PutSlotGrant 全量替换授权档案（写门；显式空数组 = 清空，无三态歧义）。
func (s *server) PutSlotGrant(w http.ResponseWriter, r *http.Request, agentID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	// 必填字段存在性（审校 P2#6）：缺键或 null 一律 400——半体 PUT 不得静默
	// 清空既有授权（显式空数组才是清空语义）；校验失败原档案不动
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体读取失败："+err.Error())
		return
	}
	var presence map[string]json.RawMessage
	if err := json.Unmarshal(body, &presence); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	for _, k := range []string{"skills", "tools", "context", "runtime"} {
		raw, ok := presence[k]
		if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			writeError(w, http.StatusBadRequest, "bad_request", "必填字段缺失或为 null："+k+"（清空请显式传空数组）")
			return
		}
	}
	var runtimeKeys map[string]json.RawMessage
	if err := json.Unmarshal(presence["runtime"], &runtimeKeys); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "runtime 须为对象："+err.Error())
		return
	}
	for _, k := range []string{"capabilities", "workspace_access"} {
		raw, ok := runtimeKeys[k]
		if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			writeError(w, http.StatusBadRequest, "bad_request", "必填字段缺失或为 null：runtime."+k)
			return
		}
	}
	var req apigen.AgentGrantPut
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	g, err := s.deps.Slots.PutGrant(r.Context(), agentID, slot.AgentGrant{
		Skills:  slotSkillRefsOf(req.Skills),
		Tools:   req.Tools,
		Context: req.Context,
		Runtime: slot.AgentGrantRuntime{
			Capabilities:    req.Runtime.Capabilities,
			WorkspaceAccess: string(req.Runtime.WorkspaceAccess),
		},
	})
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, grantView(g))
}

// RetrySlotBinding 重试任职准备（blocked → preparing → 门 → ready/blocked；
// 单事务——ADR-0021 v0.2 #3 路径暴露）。
func (s *server) RetrySlotBinding(w http.ResponseWriter, r *http.Request, bindingID string) {
	if s.deps.Slots == nil {
		writeError(w, http.StatusServiceUnavailable, "slot_unavailable", "职责域未装配")
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	b, err := s.deps.Slots.RetryPrepare(r.Context(), bindingID)
	if err != nil {
		writeBindingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// grantView slot.AgentGrant → apigen.AgentGrantView。
func grantView(g slot.AgentGrant) apigen.AgentGrantView {
	ts, _ := time.Parse(time.RFC3339, g.UpdatedAt)
	return apigen.AgentGrantView{
		AgentId:   g.AgentID,
		Skills:    skillRefsOf(g.Skills),
		Tools:     g.Tools,
		Context:   g.Context,
		Runtime:   apigen.GrantRuntime{Capabilities: g.Runtime.Capabilities, WorkspaceAccess: apigen.GrantRuntimeWorkspaceAccess(g.Runtime.WorkspaceAccess)},
		UpdatedAt: ts,
	}
}

// skillRefsOf []slot.SkillRef → []apigen.SkillRef。
func skillRefsOf(src []slot.SkillRef) []apigen.SkillRef {
	out := make([]apigen.SkillRef, 0, len(src))
	for _, sk := range src {
		out = append(out, apigen.SkillRef{Ref: sk.Ref, Version: sk.Version})
	}
	return out
}

// slotSkillRefsOf []apigen.SkillRef → []slot.SkillRef（请求方向）。
func slotSkillRefsOf(src []apigen.SkillRef) []slot.SkillRef {
	out := make([]slot.SkillRef, 0, len(src))
	for _, sk := range src {
		out = append(out, slot.SkillRef{Ref: sk.Ref, Version: sk.Version})
	}
	return out
}

// readinessView slot.ReadinessResult → apigen.ReadinessReportView。
func readinessView(res slot.ReadinessResult) apigen.ReadinessReportView {
	rep := res.Report
	satisfied := rep.Satisfied
	if satisfied == nil {
		satisfied = []string{}
	}
	missing := rep.Missing
	if missing == nil {
		missing = []string{}
	}
	degraded := rep.Degraded
	if degraded == nil {
		degraded = []string{}
	}
	return apigen.ReadinessReportView{
		SlotInstanceId:           res.SlotInstanceID,
		AgentId:                  res.AgentID,
		SlotSpecId:               res.SlotSpecID,
		SlotSpecVersion:          res.SlotSpecVersion,
		Ready:                    rep.Ready,
		Satisfied:                satisfied,
		Missing:                  missing,
		Degraded:                 degraded,
		EffectiveWorkspaceAccess: apigen.ReadinessReportViewEffectiveWorkspaceAccess(rep.EffectiveWorkspaceAccess),
	}
}

// missionIDPattern 任务 ID 形制（续接入口校验——审校 #17）。
var missionIDPattern = regexp.MustCompile(`^mi_[0-9A-Za-z_-]+$`)

// ---- Mission 契约面（RFC-0018 §6.1 / ADR-0023，0.6.0；apigen.ServerInterface）----

func (s *server) missionUnavailable(w http.ResponseWriter) bool {
	if s.deps.Missions == nil {
		writeError(w, http.StatusServiceUnavailable, "mission_unavailable", "Mission 域未装配")
		return true
	}
	return false
}

// ListMissions 契约摘要列表（创建序）。
func (s *server) ListMissions(w http.ResponseWriter, r *http.Request) {
	if s.missionUnavailable(w) {
		return
	}
	sums, err := s.deps.Missions.ListMissions(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
		return
	}
	out := make([]apigen.MissionSummary, 0, len(sums))
	for _, sum := range sums {
		ts, _ := time.Parse(time.RFC3339, sum.CreatedAt)
		us, _ := time.Parse(time.RFC3339, sum.UpdatedAt)
		mv := apigen.MissionSummary{
			MissionId: sum.MissionID, ContractVersion: sum.ContractVersion,
			Status: apigen.MissionSummaryStatus(sum.Status), OwnerAgentId: sum.OwnerAgentID,
			Objective: sum.Objective, CreatedAt: ts, UpdatedAt: us,
		}
		// 0.6.13 审校 #6 + 复审 #13：任务卡续接识别 + 摘要与详情同一墓碑事实。
		if sum.RoomSource != nil {
			mv.RoomSource = &apigen.RoomSource{RoomId: sum.RoomSource.RoomID, TaskId: sum.RoomSource.TaskID}
			if sum.RoomSource.DeletedAt != "" {
				if ts, terr := time.Parse(time.RFC3339Nano, sum.RoomSource.DeletedAt); terr == nil {
					mv.RoomSource.DeletedAt = &ts
				}
			}
		}
		out = append(out, mv)
	}
	writeJSON(w, http.StatusOK, map[string]any{"missions": out})
}

// CreateMission 建契约（完备 → ready；缺失 → draft）。
func (s *server) CreateMission(w http.ResponseWriter, r *http.Request) {
	if s.missionUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	body, presence, ok := s.readMissionBody(w, r)
	if !ok {
		return
	}
	var req apigen.MissionCreate
	if !decodeMissionStrict(w, body, presence, &req) {
		return
	}
	if !missionBudgetPresentStrict(w, presence, req.Budget) {
		return
	}
	m, err := s.deps.Missions.Create(r.Context(), derefStr(req.OwnerAgentId), missionContentOf(req.Budget, req.Constraints, req.Delegation, req.Objective, req.Scope, req.Reviewer, req.AcceptanceCriteria, req.DeliverableSpecs, req.SourceRefs, req.ReturnTargets), roomSourceOf(req.RoomSource))
	if err != nil {
		writeMissionError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, missionView(m))
}

// GetMission 契约详情。
func (s *server) GetMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	m, ok, err := s.deps.Missions.Get(r.Context(), missionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// ReviseMission 修订契约（全量替换 + 版本追加；CAS）。
func (s *server) ReviseMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	body, presence, ok := s.readMissionBody(w, r)
	if !ok {
		return
	}
	var req apigen.MissionRevise
	if !decodeMissionStrict(w, body, presence, &req) {
		return
	}
	if !missionBudgetPresentStrict(w, presence, req.Budget) {
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "expected_version 须 ≥1")
		return
	}
	// 复审 #5：必填键在场检查——Go 零值 "" 与显式空串（预期 unassigned）不可分，
	// 缺席 400 bad_request（presence 记原始键集；budget 在场校验同例）。
	// 三审 P3：null 同拒——JSON null 解码亦得零值 ""，显式 "" 才表达预期
	// unassigned（TrimSpace 判 null 同 missionBudgetPresentStrict）。
	if raw, present := presence["expected_owner_agent_id"]; !present || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		writeError(w, http.StatusBadRequest, "bad_request", "expected_owner_agent_id 必填（空串 = 预期 unassigned——归属锚，0.6.12；null 不接受）")
		return
	}
	m, err := s.deps.Missions.Revise(r.Context(), missionID, int(req.ExpectedVersion), req.ExpectedOwnerAgentId, derefStr(req.OwnerAgentId),
		missionContentOf(req.Budget, req.Constraints, req.Delegation, req.Objective, req.Scope, req.Reviewer, req.AcceptanceCriteria, req.DeliverableSpecs, req.SourceRefs, req.ReturnTargets))
	if err != nil {
		writeMissionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// CancelMission 取消（两段：canceling → 在途停止 → canceled；0.6.6 /
// ADR-0029 经控制编排——超时返回 canceling 待续驱）。
func (s *server) CancelMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.controlUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.MissionCancel
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "expected_version 须 ≥1")
		return
	}
	if n := utf8.RuneCountInString(derefStr(req.Reason)); n > 200 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "reason ≤200 字")
		return
	}
	m, err := s.deps.MissionControl.CancelMission(r.Context(), missionID, int(req.ExpectedVersion), derefStr(req.Reason))
	if err != nil {
		writeMissionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// PauseMission 暂停（0.6.6 / ADR-0029：ready|running → paused——阻止新
// 调度 + 在途 Run 停止信号，响应不等停止完成）。
func (s *server) PauseMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.controlUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.MissionPause
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "expected_version 须 ≥1")
		return
	}
	if n := utf8.RuneCountInString(derefStr(req.Reason)); n > 200 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "reason ≤200 字")
		return
	}
	m, err := s.deps.MissionControl.PauseMission(r.Context(), missionID, int(req.ExpectedVersion), derefStr(req.Reason))
	if err != nil {
		writeMissionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// ResumeMission 恢复（0.6.6 / ADR-0029：paused → ready——调度器自动拾取）。
func (s *server) ResumeMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.controlUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.MissionResume
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_mission", "expected_version 须 ≥1")
		return
	}
	m, err := s.deps.MissionControl.ResumeMission(r.Context(), missionID, int(req.ExpectedVersion))
	if err != nil {
		writeMissionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// controlUnavailable 控制编排未装配门（503）。
func (s *server) controlUnavailable(w http.ResponseWriter) bool {
	if s.deps.MissionControl == nil {
		writeError(w, http.StatusServiceUnavailable, "mission_unavailable", "任务控制面未装配")
		return true
	}
	return false
}

// ListMissionVersions 不可变版本列表（升序）。
func (s *server) ListMissionVersions(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	vs, ok, err := s.deps.Missions.MissionVersions(r.Context(), missionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	out := make([]apigen.MissionView, 0, len(vs))
	for _, v := range vs {
		out = append(out, missionView(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": out})
}

// ListMissionEvents 事件流（seq 升序）。
func (s *server) ListMissionEvents(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	evs, ok, err := s.deps.Missions.MissionEvents(r.Context(), missionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	out := make([]apigen.MissionEvent, 0, len(evs))
	for _, ev := range evs {
		ts, err := time.Parse(time.RFC3339, ev.OccurredAt)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "mission_read_failed", fmt.Sprintf("事件时间 %q: %v", ev.OccurredAt, err))
			return
		}
		var payload map[string]interface{}
		if len(ev.Payload) > 0 {
			if err := json.Unmarshal(ev.Payload, &payload); err != nil {
				writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
				return
			}
		}
		out = append(out, apigen.MissionEvent{
			Seq: ev.Seq, MissionId: ev.MissionID,
			EventType: apigen.MissionEventEventType(ev.EventType),
			Payload:   payload, OccurredAt: ts,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// readMissionBody 契约请求体读取（审校 P2#3）：必填五键（objective/scope/
// acceptance_criteria/deliverable_specs/source_refs）缺失或 null → 400
// bad_request——半体请求不得静默清空既有内容（显式空数组才是清空语义）。
func (s *server) readMissionBody(w http.ResponseWriter, r *http.Request) ([]byte, map[string]json.RawMessage, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return nil, nil, false
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体读取失败："+err.Error())
		return nil, nil, false
	}
	var presence map[string]json.RawMessage
	if err := json.Unmarshal(body, &presence); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return nil, nil, false
	}
	for _, k := range []string{"objective", "scope", "acceptance_criteria", "deliverable_specs", "source_refs"} {
		raw, ok := presence[k]
		if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			writeError(w, http.StatusBadRequest, "bad_request", "必填字段缺失或为 null："+k+"（清空请显式传空数组）")
			return nil, nil, false
		}
	}
	return body, presence, true
}

// decodeMissionStrict 严格解码（DisallowUnknownFields；预算检查须在解码后
// 单独做——实参求值序会先于解码读取指针）。
func decodeMissionStrict(w http.ResponseWriter, body []byte, presence map[string]json.RawMessage, dst any) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return false
	}
	return true
}

// missionBudgetPresentStrict budget 键在场时按界限校验（审校 P2#3：显式
// 全零等无效预算 400 invalid_mission，不得当省略套默认——缺省只在键缺席
// 时成立）。
func missionBudgetPresentStrict(w http.ResponseWriter, presence map[string]json.RawMessage, budget *apigen.MissionBudget) bool {
	if raw, present := presence["budget"]; present && budget != nil && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if err := mission.ValidateBudget(mission.Budget{
			Concurrency: budget.Concurrency, MaxRuns: budget.MaxRuns,
			MaxWallClockSeconds: budget.MaxWallClockSeconds,
			MaxRetries:          budget.MaxRetries, MaxDelegationDepth: budget.MaxDelegationDepth,
		}); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_mission", err.Error())
			return false
		}
	}
	return true
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func derefStrSlice(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

// missionContentOf 请求 → 契约内容（缺省归一在域内单源）。
func missionContentOf(budget *apigen.MissionBudget, constraints *[]string, delegation *apigen.DelegationPolicy, objective, scope string, reviewer *string, acceptance, deliverables, sources []string, returns *[]string) mission.Content {
	c := mission.Content{
		Objective:          objective,
		Scope:              scope,
		Constraints:        derefStrSlice(constraints),
		AcceptanceCriteria: acceptance,
		DeliverableSpecs:   deliverables,
		SourceRefs:         sources,
		ReturnTargets:      derefStrSlice(returns),
	}
	if reviewer != nil {
		c.Reviewer = *reviewer
	}
	if budget != nil {
		c.Budget = mission.Budget{
			Concurrency: budget.Concurrency, MaxRuns: budget.MaxRuns,
			MaxWallClockSeconds: budget.MaxWallClockSeconds,
			MaxRetries:          budget.MaxRetries, MaxDelegationDepth: budget.MaxDelegationDepth,
		}
	}
	if delegation != nil {
		allowed := make([]string, 0, len(delegation.Allowed))
		for _, a := range delegation.Allowed {
			allowed = append(allowed, string(a))
		}
		c.Delegation = mission.DelegationPolicy{Allowed: allowed, MaxDepth: delegation.MaxDepth}
	}
	return c
}

// missionView mission.Mission → apigen.MissionView（内容平铺）。
// reviewRoundView 轮次投影（复审 R12）：非 reviewing/accepted → 0。
func reviewRoundView(m mission.Mission) int {
	if m.Status != mission.StatusReviewing && m.Status != mission.StatusAccepted {
		return 0
	}
	return m.ReviewRound
}

func missionView(m mission.Mission) apigen.MissionView {
	ts, _ := time.Parse(time.RFC3339, m.CreatedAt)
	us, _ := time.Parse(time.RFC3339, m.UpdatedAt)
	constraints := m.Constraints
	if constraints == nil {
		constraints = []string{}
	}
	acceptance := m.AcceptanceCriteria
	if acceptance == nil {
		acceptance = []string{}
	}
	deliverables := m.DeliverableSpecs
	if deliverables == nil {
		deliverables = []string{}
	}
	sources := m.SourceRefs
	if sources == nil {
		sources = []string{}
	}
	returns := m.ReturnTargets
	if returns == nil {
		returns = []string{}
	}
	allowed := make([]apigen.DelegationPolicyAllowed, 0, len(m.Delegation.Allowed))
	for _, a := range m.Delegation.Allowed {
		allowed = append(allowed, apigen.DelegationPolicyAllowed(a))
	}
	var roomSource *apigen.RoomSource
	if m.RoomSource != nil {
		roomSource = &apigen.RoomSource{RoomId: m.RoomSource.RoomID, TaskId: m.RoomSource.TaskID}
		if m.RoomSource.DeletedAt != "" {
			// 来源墓碑（ADR-0033 / 0.6.10）：房间删除时刻——返回目标失效，结果保留
			if ts, err := time.Parse(time.RFC3339, m.RoomSource.DeletedAt); err == nil {
				roomSource.DeletedAt = &ts
			}
		}
	}
	return apigen.MissionView{
		MissionId: m.MissionID, ContractVersion: m.ContractVersion,
		Status: apigen.MissionViewStatus(m.Status), WaitingReason: m.WaitingReason, ReviewPackageId: m.ReviewPackageID,
		// 复审 R12：轮次仅 reviewing/accepted 公开（OpenAPI 约定其余状态为 0）；
		// 库内计数单调递增不受影响
		ReviewRound: reviewRoundView(m), OwnerAgentId: m.OwnerAgentID,
		// 0.6.12 / ADR-0035：在途交接承接人与发起标识（空 = 无在途交接；offer_id
		// 是承接/婉拒/撤回请求的锚——审校 #1）
		PendingOwnerAgentId: m.PendingOwnerAgentID,
		PendingOfferId:      m.PendingOfferID,
		Requester:           m.Requester, Reviewer: m.Reviewer, RoomSource: roomSource,
		Objective: m.Objective, Scope: m.Scope,
		Constraints: constraints, AcceptanceCriteria: acceptance,
		DeliverableSpecs: deliverables, SourceRefs: sources, ReturnTargets: returns,
		Budget: apigen.MissionBudget{
			Concurrency: m.Budget.Concurrency, MaxRuns: m.Budget.MaxRuns,
			MaxWallClockSeconds: m.Budget.MaxWallClockSeconds,
			MaxRetries:          m.Budget.MaxRetries, MaxDelegationDepth: m.Budget.MaxDelegationDepth,
		},
		Delegation: apigen.DelegationPolicy{Allowed: allowed, MaxDepth: m.Delegation.MaxDepth},
		CreatedAt:  ts, UpdatedAt: us,
	}
}

// ---- 网关首切片面（RFC-0018 §11.2/§11.2.1 / ADR-0024，0.6.1；apigen.ServerInterface）----

func (s *server) dispatchUnavailable(w http.ResponseWriter) bool {
	if s.deps.Dispatch == nil {
		writeError(w, http.StatusServiceUnavailable, "dispatch_unavailable", "网关域未装配")
		return true
	}
	return false
}

// roomSourceOf apigen → mission（nil 直传）。
func roomSourceOf(src *apigen.RoomSource) *mission.RoomSource {
	if src == nil {
		return nil
	}
	return &mission.RoomSource{RoomID: src.RoomId, TaskID: src.TaskId}
}

// ResolveDispatch 解析与预检（不创建任务；blocked 也是 200 决策）。
func (s *server) ResolveDispatch(w http.ResponseWriter, r *http.Request) {
	if s.dispatchUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	// 契约字段校验与直接创建同源（审校 P2#5：两条入口一致——必填五键
	// 存在性 + 显式预算严格界限；缺失/全零 400，不得经网关以空列表或
	// 默认预算入库）
	body, presence, ok := s.readMissionBody(w, r)
	if !ok {
		return
	}
	var req apigen.DispatchResolveRequest
	if !decodeMissionStrict(w, body, presence, &req) {
		return
	}
	if !missionBudgetPresentStrict(w, presence, req.Budget) {
		return
	}
	if req.RoomSource.RoomId == "" || req.RoomSource.TaskId == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "room_source 必填（0.6.1 仅房间交办路径）")
		return
	}
	d, err := s.deps.Dispatch.Resolve(r.Context(), dispatch.ResolveRequest{
		Kind:         string(req.Kind),
		RoomSource:   mission.RoomSource{RoomID: req.RoomSource.RoomId, TaskID: req.RoomSource.TaskId},
		OwnerAgentID: derefStr(req.OwnerAgentId),
		// 0.6.13 / ADR-0036 §2：职责引用（与 owner 互斥——域内校验）
		SlotInstanceID: derefStr(req.SlotInstanceId),
		SlotSpecID:     derefStr(req.SlotSpecId),
		Contract:       missionContentOf(req.Budget, req.Constraints, req.Delegation, req.Objective, req.Scope, req.Reviewer, req.AcceptanceCriteria, req.DeliverableSpecs, req.SourceRefs, req.ReturnTargets),
	})
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, decisionView(d))
}

// UpdateDispatch 网关续接（0.6.13 / ADR-0036 §1，RFC-0018 §10.3 mission_update）：
// 幂等键先行 → 服务端复核（owner active）→ revise（归属锚服务端读值，owner 不变）
// → 回执。领域拒绝透传（version_conflict / owner_mismatch / invalid_transition /
// invalid_mission / mission_not_found / agent_not_active）。
func (s *server) UpdateDispatch(w http.ResponseWriter, r *http.Request) {
	if s.dispatchUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	body, presence, ok := s.readMissionBody(w, r)
	if !ok {
		return
	}
	var req apigen.DispatchUpdateRequest
	if !decodeMissionStrict(w, body, presence, &req) {
		return
	}
	if !missionBudgetPresentStrict(w, presence, req.Budget) {
		return
	}
	// 0.6.13 审校 #17：字段约束校验（先于幂等认领——无效请求 400，修正后
	// 重试不得被认领键绑死；与 DispatchUpdateRequest schema 同口径）。
	if !missionIDPattern.MatchString(req.MissionId) {
		writeError(w, http.StatusBadRequest, "invalid_request", "mission_id 须形如 mi_*")
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_request", "expected_version ≥1（缺省解码为 0 视为缺失）")
		return
	}
	if req.RequestId != nil && utf8.RuneCountInString(*req.RequestId) > 128 {
		writeError(w, http.StatusBadRequest, "invalid_request", "request_id ≤128 字")
		return
	}
	if req.Reason != nil && utf8.RuneCountInString(*req.Reason) > 280 {
		writeError(w, http.StatusBadRequest, "invalid_request", "reason ≤280 字")
		return
	}
	receipt, replayed, err := s.deps.Dispatch.Update(r.Context(), dispatch.UpdateCmd{
		MissionID:       req.MissionId,
		ExpectedVersion: int(req.ExpectedVersion),
		IdempotencyKey:  req.IdempotencyKey,
		RequestID:       derefStr(req.RequestId),
		Reason:          derefStr(req.Reason),
		Contract: missionContentOf(req.Budget, req.Constraints, req.Delegation, req.Objective, req.Scope,
			req.Reviewer, req.AcceptanceCriteria, req.DeliverableSpecs, req.SourceRefs, req.ReturnTargets),
	})
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receiptView(receipt, replayed))
}

// DispatchRequest 复核投递（幂等 + 建契约 + 回执；replayed 标注重放）。
func (s *server) DispatchRequest(w http.ResponseWriter, r *http.Request) {
	if s.dispatchUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.DispatchRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "请求体不合法："+err.Error())
		return
	}
	receipt, replayed, err := s.deps.Dispatch.Dispatch(r.Context(), dispatch.DispatchCmd{
		RouteID: req.RouteId, IdempotencyKey: req.IdempotencyKey, RequestID: derefStr(req.RequestId),
	})
	if err != nil {
		writeDispatchError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, receiptView(receipt, replayed))
}

// GetDispatchReceipt 按幂等键查回执。
func (s *server) GetDispatchReceipt(w http.ResponseWriter, r *http.Request, params apigen.GetDispatchReceiptParams) {
	if s.dispatchUnavailable(w) {
		return
	}
	receipt, found, err := s.deps.Dispatch.ReceiptByKey(r.Context(), params.IdempotencyKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dispatch_read_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "receipt_not_found", "回执不存在（不等于领域动作一定未发生）")
		return
	}
	writeJSON(w, http.StatusOK, receiptView(receipt, true))
}

// ReleaseDispatchClaim 遗留认领处置（三审 #6 + 四审 #4/#8）：单一写事务判定
// + 删除——仅 update 类 pending（route 空）同摘要认领可释放；零行按事务内
// 真值分辨（claim_finalized / claim_not_found / digest_mismatch /
// claim_not_releasable——create 在途认领公开处置不可及，防同键建两单）。
func (s *server) ReleaseDispatchClaim(w http.ResponseWriter, r *http.Request, idempotencyKey string) {
	if s.dispatchUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.DispatchClaimReleaseRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "请求体不合法："+err.Error())
		return
	}
	outcome, err := s.deps.Dispatch.ReleaseClaim(r.Context(), idempotencyKey, req.RequestDigest)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dispatch_write_failed", err.Error())
		return
	}
	switch outcome {
	case "released":
		writeJSON(w, http.StatusOK, apigen.DispatchClaimReleaseResult{Released: true, IdempotencyKey: idempotencyKey})
	case "finalized":
		writeError(w, http.StatusConflict, "claim_finalized", "回执已完结——不可释放（按幂等键重放即可）")
	case "digest_mismatch":
		writeError(w, http.StatusConflict, "digest_mismatch", "request_digest 与认领行不一致")
	case "not_releasable":
		writeError(w, http.StatusConflict, "claim_not_releasable", "建单认领在途——公开处置不可及（等待其完结或重放）")
	default:
		writeError(w, http.StatusNotFound, "claim_not_found", "认领不存在（无 pending 行）")
	}
}

// GetDispatchClaim 认领查询（四审 #7：遗留待核验认领的 owner 可读面——
// 提供 release 所需完整摘要与状态；create 类认领标注不可释放）。
func (s *server) GetDispatchClaim(w http.ResponseWriter, r *http.Request, idempotencyKey string) {
	if s.dispatchUnavailable(w) {
		return
	}
	// 五审 #6：认领读面执行所声明的 owner token 校验（完整摘要是处置凭据——
	// 与 release 同源保护；guardWrite(w, r, false) = 跨源门 + token 门）。
	if !s.guardWrite(w, r, false) {
		return
	}
	claim, found, err := s.deps.Dispatch.PendingClaim(r.Context(), idempotencyKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "dispatch_read_failed", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "claim_not_found", "认领不存在")
		return
	}
	state := "pending"
	if claim.DomainCommandID != "" {
		state = "finalized"
	}
	writeJSON(w, http.StatusOK, apigen.DispatchClaimView{
		ReceiptId: claim.ReceiptID, IdempotencyKey: claim.IdempotencyKey,
		RequestDigest: claim.RequestDigest, RequestId: claim.RequestID,
		RouteId: claim.RouteID, DomainCommandId: claim.DomainCommandID,
		State: apigen.DispatchClaimViewState(state),
		// 仅 update 类（route 空）pending 可经 release 处置
		Releasable: state == "pending" && claim.RouteID == "",
	})
}

// decisionView dispatch.Decision → apigen.RouteDecisionView。
func decisionView(d dispatch.Decision) apigen.RouteDecisionView {
	exp, _ := time.Parse(time.RFC3339Nano, d.ExpiresAt)
	targets := d.TargetRefs
	if targets == nil {
		targets = []string{}
	}
	dv := apigen.RouteDecisionView{
		RouteId: d.RouteID, DecisionVersion: d.DecisionVersion, RequestDigest: d.RequestDigest,
		Status: apigen.RouteDecisionViewStatus(d.Status), SelectionSource: apigen.RouteDecisionViewSelectionSource(d.SelectionSource),
		ReasonCode: d.ReasonCode, ReasonSummary: d.ReasonSummary,
		TargetRefs: targets, ExpiresAt: exp,
	}
	// 0.6.13 审校 #9：解析事实引用（slot 寻址的实例/任职者——模板解析结果含实例）。
	if d.ResolvedAgentID != "" {
		ag := d.ResolvedAgentID
		dv.ResolvedAgentId = &ag
	}
	if d.ResolvedInstanceID != "" {
		inst := d.ResolvedInstanceID
		dv.ResolvedSlotInstanceId = &inst
	}
	return dv
}

// receiptView dispatch.Receipt → apigen.DispatchReceiptView。
func receiptView(r dispatch.Receipt, replayed bool) apigen.DispatchReceiptView {
	ts, _ := time.Parse(time.RFC3339Nano, r.CommittedAt)
	targets := r.TargetRefs
	if targets == nil {
		targets = []string{}
	}
	returns := r.ReturnRefs
	if returns == nil {
		returns = []string{}
	}
	rv := apigen.DispatchReceiptView{
		ReceiptId: r.ReceiptID, CallerRef: r.CallerRef, Scope: r.Scope,
		IdempotencyKey: r.IdempotencyKey, RequestId: r.RequestID, RequestDigest: r.RequestDigest,
		RouteId: r.RouteID, DecisionVersion: r.DecisionVersion, DomainCommandId: r.DomainCommandID,
		TargetRefs: targets, ReturnRefs: returns, CommittedAt: ts, Replayed: replayed,
	}
	// 0.6.13 审校 #16：续接说明随回执读回（create 路径空串省略）。
	if r.Reason != "" {
		rs := r.Reason
		rv.Reason = &rs
	}
	return rv
}

// writeDispatchError 网关域错误映射。
// ---- 本地运行时域（RFC-0018 §3/§6 / ADR-0026，0.6.3）----

func (s *server) runtimesUnavailable(w http.ResponseWriter) bool {
	if s.deps.Runtimes == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime_unavailable", "运行时域未装配")
		return true
	}
	return false
}

// ListRuntimes 运行时列表。
func (s *server) ListRuntimes(w http.ResponseWriter, r *http.Request) {
	if s.runtimesUnavailable(w) {
		return
	}
	list, err := s.deps.Runtimes.ListRuntimes(r.Context())
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	out := make([]apigen.RuntimeView, 0, len(list))
	for _, rt := range list {
		out = append(out, runtimeView(rt))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runtimes": out})
}

// SyncRuntimes 手动重同步发现：先做有超时的宿主扫描再镜像同步（审校
// P1——启动后才安装的 CLI 不应因只读缓存而不可发现；扫描部分失败不夺
// 同步——注册表已含成功面）。启动/手动登记后的自动同步走扫描后状态，
// 不经此处重扫。
func (s *server) SyncRuntimes(w http.ResponseWriter, r *http.Request) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门
		return
	}
	if s.deps.Harness != nil && s.deps.ProbeRunner != nil {
		scanCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		if err := s.deps.Harness.Scan(scanCtx, s.deps.ProbeRunner, harness.BuiltinProbes,
			harness.ScanOptions{IncludeWSL: goruntime.GOOS == "windows"}); err != nil {
			s.debugf("httpapi: sync 前宿主扫描部分失败", "err", err)
		}
		cancel()
	}
	created, refreshed, err := s.deps.Runtimes.SyncFromSource(r.Context())
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apigen.RuntimeSyncResult{Created: created, Refreshed: refreshed})
}

// GetRuntime 运行时详情。
func (s *server) GetRuntime(w http.ResponseWriter, r *http.Request, runtimeID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	rt, ok, err := s.deps.Runtimes.GetRuntime(r.Context(), runtimeID)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "runtime_not_found", "运行时不存在")
		return
	}
	writeJSON(w, http.StatusOK, runtimeView(rt))
}

// GetRuntimeEvents 运行时事件流（健康与状态历史）。
func (s *server) GetRuntimeEvents(w http.ResponseWriter, r *http.Request, runtimeID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	events, ok, err := s.deps.Runtimes.RuntimeEventsByRuntime(r.Context(), runtimeID)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "runtime_not_found", "运行时不存在")
		return
	}
	out := make([]apigen.RuntimeEvent, 0, len(events))
	for _, e := range events {
		out = append(out, runtimeEventView(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// HealthCheckRuntime 实时探测（unhealthy 恒 200——结果是数据不是错误）。
func (s *server) HealthCheckRuntime(w http.ResponseWriter, r *http.Request, runtimeID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门
		return
	}
	rt, err := s.deps.Runtimes.HealthCheck(r.Context(), runtimeID)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runtimeView(rt))
}

// PrepareRuntime 准备（绑环境 + 确保目录 + 探测 → ready/unhealthy 恒 200）。
func (s *server) PrepareRuntime(w http.ResponseWriter, r *http.Request, runtimeID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // body 可空：只做跨源门；有体再严格解码
		return
	}
	var req apigen.RuntimePrepareRequest
	if r.Body != nil {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields() // 拼错字段拒收（审校 P2#7——不静默走默认环境）
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "准备请求 JSON 不合法："+err.Error())
			return
		}
	}
	rt, err := s.deps.Runtimes.Prepare(r.Context(), runtimeID, derefStr(req.EnvironmentId))
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, runtimeView(rt))
}

// ListEnvironments 环境列表。
func (s *server) ListEnvironments(w http.ResponseWriter, r *http.Request) {
	if s.runtimesUnavailable(w) {
		return
	}
	list, err := s.deps.Runtimes.ListEnvironments(r.Context())
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	out := make([]apigen.EnvironmentView, 0, len(list))
	for _, e := range list {
		out = append(out, environmentView(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"environments": out})
}

// CreateEnvironment 建环境（创建时验证/创建目录）。
func (s *server) CreateEnvironment(w http.ResponseWriter, r *http.Request) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.EnvironmentCreate
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "建环境请求超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "建环境请求不合法："+err.Error())
		return
	}
	env, err := s.deps.Runtimes.CreateEnvironment(r.Context(), req.Name, req.WorkspaceDir)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, environmentView(env))
}

// GetEnvironment 环境详情。
func (s *server) GetEnvironment(w http.ResponseWriter, r *http.Request, environmentID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	env, ok, err := s.deps.Runtimes.GetEnvironment(r.Context(), environmentID)
	if err != nil {
		writeRuntimeError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "environment_not_found", "环境不存在")
		return
	}
	writeJSON(w, http.StatusOK, environmentView(env))
}

// writeRuntimeError 本地运行时域错误映射。
func writeRuntimeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mosaicruntime.ErrInvalidEnvironment):
		writeError(w, http.StatusBadRequest, "invalid_environment", err.Error())
	case errors.Is(err, mosaicruntime.ErrEnvironmentDirTaken):
		writeError(w, http.StatusConflict, "workspace_dir_taken", err.Error())
	case errors.Is(err, mosaicruntime.ErrEnvironmentNotFound):
		writeError(w, http.StatusNotFound, "environment_not_found", err.Error())
	case errors.Is(err, mosaicruntime.ErrRuntimeNotFound):
		writeError(w, http.StatusNotFound, "runtime_not_found", err.Error())
	case errors.Is(err, mosaicruntime.ErrWorkspaceUnavailable):
		writeError(w, http.StatusConflict, "workspace_unavailable", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "runtime_failed", err.Error())
	}
}

// strPtr 可选字符串字段取址（derefStr 的对偶）。
func strPtr(s string) *string { return &s }

func runtimeView(rt mosaicruntime.Runtime) apigen.RuntimeView {
	disc, _ := time.Parse(time.RFC3339, rt.DiscoveredAt)
	upd, _ := time.Parse(time.RFC3339, rt.UpdatedAt)
	login := apigen.RuntimeViewLogin(rt.Login)
	return apigen.RuntimeView{
		RuntimeId: rt.RuntimeID, Adapter: rt.Adapter,
		Host: apigen.RuntimeViewHost(rt.Host), Distro: rt.Distro, Path: rt.Path,
		Channel:        strPtr(rt.Channel),
		Version:        strPtr(rt.Version),
		Login:          &login,
		State:          apigen.RuntimeViewState(rt.State),
		EnvironmentId:  strPtr(rt.EnvironmentID),
		LastHealthAt:   strPtr(rt.LastHealthAt),
		LastHealthNote: strPtr(rt.LastHealthNote),
		DiscoveredAt:   disc,
		UpdatedAt:      upd,
	}
}

func runtimeEventView(e mosaicruntime.Event) apigen.RuntimeEvent {
	at, _ := time.Parse(time.RFC3339, e.OccurredAt)
	payload := e.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	return apigen.RuntimeEvent{
		Seq: e.Seq, RuntimeId: e.RuntimeID,
		EventType: apigen.RuntimeEventEventType(e.EventType),
		Payload:   payload, OccurredAt: at,
	}
}

func environmentView(e mosaicruntime.Environment) apigen.EnvironmentView {
	created, _ := time.Parse(time.RFC3339, e.CreatedAt)
	updated, _ := time.Parse(time.RFC3339, e.UpdatedAt)
	return apigen.EnvironmentView{
		EnvironmentId: e.EnvironmentID, Name: e.Name, WorkspaceDir: e.WorkspaceDir,
		IsDefault: e.IsDefault, CreatedAt: created, UpdatedAt: updated,
	}
}

// ---- 租约面（RFC-0018 §5.2/§10.3.1 / ADR-0027，0.6.4）----

// AcquireRuntimeLease 领取租约（201；互斥冲突 409 可见）。
func (s *server) AcquireRuntimeLease(w http.ResponseWriter, r *http.Request) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.RuntimeLeaseAcquire
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "领取请求超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "领取请求不合法："+err.Error())
		return
	}
	var ttl int
	if req.TtlSeconds != nil {
		// 字段存在即校验界限（审校 P2#4）：显式 0/越界 400——省略才缺省
		if *req.TtlSeconds < mosaicruntime.MinLeaseTTLSeconds || *req.TtlSeconds > mosaicruntime.MaxLeaseTTLSeconds {
			writeError(w, http.StatusBadRequest, "invalid_lease", fmt.Sprintf(
				"ttl_seconds 须 [%d, %d]（%d）", mosaicruntime.MinLeaseTTLSeconds, mosaicruntime.MaxLeaseTTLSeconds, *req.TtlSeconds))
			return
		}
		ttl = *req.TtlSeconds
	}
	var limits map[string]int
	if req.ResourceLimits != nil {
		limits = *req.ResourceLimits
	}
	l, err := s.deps.Runtimes.Acquire(r.Context(), req.RuntimeId, req.MissionId, ttl, limits)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, leaseView(l))
}

// ListRuntimeLeases 租约历史（诊断视图）。
func (s *server) ListRuntimeLeases(w http.ResponseWriter, r *http.Request, params apigen.ListRuntimeLeasesParams) {
	if s.runtimesUnavailable(w) {
		return
	}
	state := ""
	if params.State != nil {
		state = string(*params.State)
	}
	runtimeID := ""
	if params.RuntimeId != nil {
		runtimeID = *params.RuntimeId
	}
	list, err := s.deps.Runtimes.ListLeases(r.Context(), state, runtimeID)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	out := make([]apigen.RuntimeLeaseView, 0, len(list))
	for _, l := range list {
		out = append(out, leaseView(l))
	}
	writeJSON(w, http.StatusOK, map[string]any{"leases": out})
}

// GetRuntimeLease 租约详情。
func (s *server) GetRuntimeLease(w http.ResponseWriter, r *http.Request, leaseID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	l, ok, err := s.deps.Runtimes.GetLease(r.Context(), leaseID)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "lease_not_found", "租约不存在")
		return
	}
	writeJSON(w, http.StatusOK, leaseView(l))
}

// RenewRuntimeLease 续租（心跳——从现在起延长）。
func (s *server) RenewRuntimeLease(w http.ResponseWriter, r *http.Request, leaseID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // body 可空：只做跨源门；有体再严格解码
		return
	}
	var req apigen.RuntimeLeaseRenew
	if r.Body != nil {
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "续租请求不合法："+err.Error())
			return
		}
	}
	var ttl int
	if req.TtlSeconds != nil {
		if *req.TtlSeconds < mosaicruntime.MinLeaseTTLSeconds || *req.TtlSeconds > mosaicruntime.MaxLeaseTTLSeconds {
			writeError(w, http.StatusBadRequest, "invalid_lease", fmt.Sprintf(
				"ttl_seconds 须 [%d, %d]（%d）", mosaicruntime.MinLeaseTTLSeconds, mosaicruntime.MaxLeaseTTLSeconds, *req.TtlSeconds))
			return
		}
		ttl = *req.TtlSeconds
	}
	l, err := s.deps.Runtimes.Renew(r.Context(), leaseID, ttl)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseView(l))
}

// ReleaseRuntimeLease 释放（终态；代次自此失效）。
func (s *server) ReleaseRuntimeLease(w http.ResponseWriter, r *http.Request, leaseID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门
		return
	}
	l, err := s.deps.Runtimes.Release(r.Context(), leaseID)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, leaseView(l))
}

// CheckRuntimeLeaseFence 围栏校验（probe 纪律恒 200 携 valid/reason）。
func (s *server) CheckRuntimeLeaseFence(w http.ResponseWriter, r *http.Request, leaseID string) {
	if s.runtimesUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.FenceCheckRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "围栏校验请求超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "围栏校验请求不合法："+err.Error())
		return
	}
	valid, reason, err := s.deps.Runtimes.CheckFence(r.Context(), leaseID, req.FenceToken)
	if err != nil {
		writeLeaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apigen.FenceCheckResult{Valid: valid, Reason: reason})
}

// writeLeaseError 租约面错误映射。
func writeLeaseError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mosaicruntime.ErrInvalidLease):
		writeError(w, http.StatusBadRequest, "invalid_lease", err.Error())
	case errors.Is(err, mosaicruntime.ErrRuntimeNotFound):
		writeError(w, http.StatusNotFound, "runtime_not_found", err.Error())
	case errors.Is(err, mosaicruntime.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, mosaicruntime.ErrMissionCanceled):
		writeError(w, http.StatusConflict, "mission_canceled", err.Error())
	case errors.Is(err, mosaicruntime.ErrMissionAccepted):
		writeError(w, http.StatusConflict, "mission_accepted", err.Error())
	case errors.Is(err, mosaicruntime.ErrRuntimeNotReady):
		writeError(w, http.StatusConflict, "runtime_not_ready", err.Error())
	case errors.Is(err, mosaicruntime.ErrLeaseConflictRuntime):
		writeError(w, http.StatusConflict, "lease_conflict_runtime", err.Error())
	case errors.Is(err, mosaicruntime.ErrLeaseConflictWorkspace):
		writeError(w, http.StatusConflict, "lease_conflict_workspace", err.Error())
	case errors.Is(err, mosaicruntime.ErrLeaseNotFound):
		writeError(w, http.StatusNotFound, "lease_not_found", err.Error())
	case errors.Is(err, mosaicruntime.ErrLeaseInactive):
		writeError(w, http.StatusConflict, "lease_inactive", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "lease_failed", err.Error())
	}
}

func leaseView(l mosaicruntime.Lease) apigen.RuntimeLeaseView {
	acq, _ := time.Parse(time.RFC3339, l.AcquiredAt)
	exp, _ := time.Parse(time.RFC3339, l.ExpiresAt)
	upd, _ := time.Parse(time.RFC3339, l.UpdatedAt)
	limits := l.ResourceLimits
	if limits == nil {
		limits = map[string]int{}
	}
	return apigen.RuntimeLeaseView{
		LeaseId: l.LeaseID, RuntimeId: l.RuntimeID, EnvironmentId: l.EnvironmentID,
		WorkspaceRef: l.WorkspaceRef, MissionId: l.MissionID, Generation: l.Generation,
		FenceToken:     l.FenceToken,
		State:          apigen.RuntimeLeaseViewState(l.State),
		ResourceLimits: limits,
		AcquiredAt:     acq, ExpiresAt: exp, ReleasedAt: l.ReleasedAt, UpdatedAt: upd,
	}
}

// ---- Mission 执行域（RFC-0018 §10.2 / ADR-0028，0.6.5）----

func (s *server) missionRunsUnavailable(w http.ResponseWriter) bool {
	if s.deps.MissionRuns == nil {
		writeError(w, http.StatusServiceUnavailable, "run_unavailable", "执行域未装配")
		return true
	}
	return false
}

// CreateMissionRun 手动调度一次执行（同步面——返回时 Run 已终态）。
func (s *server) CreateMissionRun(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionRunsUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, false) { // 空 body：只做跨源门
		return
	}
	// Mission 存在性与 ready 先核（调用方可理解的错误分类）
	m, ok, err := s.deps.Missions.Get(r.Context(), missionID)
	if err != nil {
		writeRunError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	if m.Status != mission.StatusReady {
		writeError(w, http.StatusConflict, "mission_not_ready",
			"Mission 非 ready（当前 "+m.Status+"）——仅 ready 可调度执行")
		return
	}
	out, err := s.deps.MissionRuns.ExecuteMission(r.Context(), missionrun.MissionRef{
		MissionID: missionID, OwnerAgentID: m.OwnerAgentID})
	if err != nil {
		writeRunError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, missionRunView(out))
}

// ListMissionRuns Run 历史（attempt 降序）。
func (s *server) ListMissionRuns(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionRunsUnavailable(w) {
		return
	}
	if _, ok, err := s.deps.Missions.Get(r.Context(), missionID); err != nil {
		writeRunError(w, err)
		return
	} else if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	list, err := s.deps.MissionRuns.ListRuns(r.Context(), missionID)
	if err != nil {
		writeRunError(w, err)
		return
	}
	out := make([]apigen.MissionRunView, 0, len(list))
	for _, run := range list {
		out = append(out, missionRunView(run))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// GetRun Run 详情。
func (s *server) GetRun(w http.ResponseWriter, r *http.Request, runID string) {
	if s.missionRunsUnavailable(w) {
		return
	}
	run, ok, err := s.deps.MissionRuns.GetRun(r.Context(), runID)
	if err != nil {
		writeRunError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "run_not_found", "Run 不存在")
		return
	}
	writeJSON(w, http.StatusOK, missionRunView(run))
}

// ResolveMissionRun 核验处置 unknown Run（0.6.7 / ADR-0030——禁止盲目重跑的
// 兑现）：状态保持 unknown，处置事实落 resolution + resolved 事件；Mission
// waiting → ready|draft。幂等同结论 200；异结论 409 run_already_resolved；非
// unknown 409 run_not_unknown。
func (s *server) ResolveMissionRun(w http.ResponseWriter, r *http.Request, runID string) {
	if s.missionRunsUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.RunResolve
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.Outcome == "" {
		writeError(w, http.StatusBadRequest, "invalid_resolution", "outcome 必填（verified_completed | verified_failed | discarded）")
		return
	}
	if n := utf8.RuneCountInString(derefStr(req.Note)); n > 500 {
		writeError(w, http.StatusBadRequest, "invalid_resolution", "note ≤500 字")
		return
	}
	out, err := s.deps.MissionRuns.ResolveRun(r.Context(), runID, string(req.Outcome), derefStr(req.Note))
	if err != nil {
		writeRunError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionRunView(out))
}

// ---- 验收域端点（0.6.9 / ADR-0032）----

func (s *server) reviewUnavailable(w http.ResponseWriter) bool {
	if s.deps.Review == nil {
		writeError(w, http.StatusServiceUnavailable, "review_unavailable", "验收域未装配")
		return true
	}
	return false
}

// RequestMissionReview request_review：必需交付项检查（缺项 409 携清单）→
// ready → reviewing + review_package_id。
func (s *server) RequestMissionReview(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.reviewUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.MissionReviewRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_review", "expected_version 须 ≥1")
		return
	}
	if req.PackageId == "" {
		writeError(w, http.StatusBadRequest, "invalid_review", "package_id 必填")
		return
	}
	m, err := s.deps.Review.RequestReview(r.Context(), missionID, int(req.ExpectedVersion), req.PackageId)
	if err != nil {
		writeReviewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// ReviewMission review_mission：accepted（终态）| returned（回 ready）。
func (s *server) ReviewMission(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.reviewUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.MissionReviewDecision
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	if req.ExpectedVersion < 1 {
		writeError(w, http.StatusBadRequest, "invalid_review", "expected_version 须 ≥1")
		return
	}
	if req.ReviewRound < 1 {
		writeError(w, http.StatusBadRequest, "invalid_review", "review_round 必填（裁定所见的送验轮次）")
		return
	}
	d := mission.ReviewDecision{
		Decision: string(req.Decision), Reviewer: derefStr(req.Reviewer),
		Reason: derefStr(req.Reason),
	}
	if req.ItemNotes != nil {
		d.ItemNotes = make([]mission.ReviewItemNote, 0, len(*req.ItemNotes))
		for _, n := range *req.ItemNotes {
			d.ItemNotes = append(d.ItemNotes, mission.ReviewItemNote{Criterion: n.Criterion, Note: n.Note})
		}
	}
	m, err := s.deps.Review.Review(r.Context(), missionID, int(req.ExpectedVersion), int(req.ReviewRound), d)
	if err != nil {
		writeReviewError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// writeReviewError 验收域错误映射。
func writeReviewError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mission.ErrInvalidReview):
		writeError(w, http.StatusBadRequest, "invalid_review", err.Error())
	case errors.Is(err, mission.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, review.ErrPackageNotFound):
		writeError(w, http.StatusNotFound, "package_not_found", err.Error())
	case errors.Is(err, review.ErrPackageMismatch):
		writeError(w, http.StatusConflict, "package_mission_mismatch", err.Error())
	case errors.Is(err, review.ErrStalePackage):
		writeError(w, http.StatusConflict, "stale_package", err.Error())
	case errors.Is(err, review.ErrMissingRequiredItems):
		writeError(w, http.StatusConflict, "missing_required_items", err.Error())
	case errors.Is(err, review.ErrRunsUnsettled), errors.Is(err, mission.ErrUnsettledRuns):
		writeError(w, http.StatusConflict, "runs_unsettled", err.Error())
	case errors.Is(err, mission.ErrReviewNotAuthorized):
		writeError(w, http.StatusForbidden, "review_not_authorized", err.Error())
	case errors.Is(err, mission.ErrVersionConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, mission.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_transition", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "review_failed", err.Error())
	}
}

// ---- 交付域端点（0.6.8 / ADR-0031）----

func (s *server) deliveryUnavailable(w http.ResponseWriter) bool {
	if s.deps.Delivery == nil {
		writeError(w, http.StatusServiceUnavailable, "delivery_unavailable", "交付域未装配")
		return true
	}
	return false
}

// SubmitDeliveryPackage submit_result——不自动送验（Mission 状态/版本不变）。
func (s *server) SubmitDeliveryPackage(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.deliveryUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.DeliveryPackageSubmit
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "请求体不合法："+err.Error())
		return
	}
	sub := delivery.Submission{
		RunID: req.RunId, Generation: req.Generation, ExpectedVersion: req.ExpectedVersion,
		ArtifactRefs:         req.ArtifactRefs,
		AcceptanceMapping:    mappingOf(req.AcceptanceMapping),
		VerificationEvidence: derefStr(req.VerificationEvidence),
		OpenItems:            derefStrs(req.OpenItems),
		Risks:                derefStrs(req.Risks),
		ActionReceipts:       derefStrs(req.ActionReceipts),
		SuggestedMemory:      derefStrs(req.SuggestedMemory),
		Notes:                derefStr(req.Notes),
	}
	out, err := s.deps.Delivery.Submit(r.Context(), missionID, sub)
	if err != nil {
		writeDeliveryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, deliveryPackageView(out))
}

// ListDeliveryPackages Mission 交付包列表（倒序）。
func (s *server) ListDeliveryPackages(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.deliveryUnavailable(w) {
		return
	}
	list, ok, err := s.deps.Delivery.List(r.Context(), missionID)
	if err != nil {
		writeDeliveryError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	out := make([]apigen.DeliveryPackageView, 0, len(list))
	for _, p := range list {
		out = append(out, deliveryPackageView(p))
	}
	writeJSON(w, http.StatusOK, map[string]any{"packages": out})
}

// ListMissionReturnNotices 回房通知台账（ADR-0033 / 0.6.10）：每条来源事件恰一
// 行——持久、去重、Room 删除后的保留对用户可审计（status/attempts/room_event_id）。
func (s *server) ListMissionReturnNotices(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.deps.ReturnNotices == nil {
		writeError(w, http.StatusServiceUnavailable, "return_notices_unavailable", "回房通知面未装配")
		return
	}
	if s.deps.Missions == nil {
		writeError(w, http.StatusServiceUnavailable, "missions_unavailable", "任务域未装配")
		return
	}
	if _, ok, err := s.deps.Missions.Get(r.Context(), missionID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	} else if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	list, err := s.deps.ReturnNotices.ListReturnNotices(r.Context(), missionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]apigen.ReturnNoticeView, 0, len(list))
	for _, n := range list {
		out = append(out, returnNoticeView(n))
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": out})
}

// SubmitReopenRequest 决策重开请求（ADR-0034 / 0.6.11）：CAS 落 reopen_requested
// 事件（不翻转状态）→ 逐项暂停受影响工作项 → 交回 Room 走回房通知（kind=reopen）。
func (s *server) SubmitReopenRequest(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.deps.Reopen == nil {
		writeError(w, http.StatusServiceUnavailable, "reopen_unavailable", "重开域未装配")
		return
	}
	// 审校 P1：写门三件套（Origin / Content-Type 含 boundary / X-Owner-Token）+
	// 请求大小限制——重开可暂停任意任务，不可绕过生产写门。
	if !s.guardWrite(w, r, true) {
		return
	}
	// 二审 #5：请求大小限制 + 严格解码（拼错字段 400 而非静默跳过）
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MiB
	var body struct {
		ExpectedVersion    int      `json:"expected_version"`
		DecisionRef        string   `json:"decision_ref"`
		EvidenceRefs       []string `json:"evidence_refs"`
		AffectedMissionIds []string `json:"affected_mission_ids"`
		Reason             *string  `json:"reason"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		// 0.6.12 审校 #7 同款：超限 413（协议约定），形状问题仍 400。
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1 MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_reopen", "请求体解析（未知字段或超限）："+err.Error())
		return
	}
	out, err := s.deps.Reopen.Submit(r.Context(), missionID, reopen.SubmitRequest{
		ExpectedVersion:    body.ExpectedVersion,
		DecisionRef:        body.DecisionRef,
		EvidenceRefs:       body.EvidenceRefs,
		AffectedMissionIDs: body.AffectedMissionIds,
		Reason:             derefStr(body.Reason),
	})
	if err != nil {
		writeReopenError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, reopenView(out))
}

// ListReopenRequests 重开请求列表（事件流组装——任务中心待决可见性）。
func (s *server) ListReopenRequests(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.deps.Reopen == nil {
		writeError(w, http.StatusServiceUnavailable, "reopen_unavailable", "重开域未装配")
		return
	}
	list, err := s.deps.Reopen.List(r.Context(), missionID)
	if err != nil {
		writeReopenError(w, err)
		return
	}
	out := make([]apigen.ReopenRequestView, 0, len(list))
	for _, v := range list {
		out = append(out, reopenView(v))
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": out})
}

func writeReopenError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, reopen.ErrInvalidReopen):
		writeError(w, http.StatusBadRequest, "invalid_reopen", err.Error())
	case errors.Is(err, mission.ErrVersionConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, mission.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func reopenView(v reopen.RequestView) apigen.ReopenRequestView {
	evidence := v.EvidenceRefs
	if evidence == nil {
		evidence = []string{}
	}
	affectedIDs := v.AffectedMissionIDs
	if affectedIDs == nil {
		affectedIDs = []string{}
	}
	out := apigen.ReopenRequestView{
		RequestId: v.RequestID, MissionId: v.MissionID,
		DecisionRef: v.DecisionRef, EvidenceRefs: evidence,
		AffectedMissionIds: affectedIDs,
		ContractVersion:    v.ContractVersion,
	}
	if v.Reason != "" {
		out.Reason = &v.Reason
	}
	if ts, err := time.Parse(time.RFC3339, v.OccurredAt); err == nil {
		out.OccurredAt = ts
	}
	if len(v.Affected) > 0 {
		affected := make([]apigen.ReopenAffectedResult, 0, len(v.Affected))
		for _, a := range v.Affected {
			aa := apigen.ReopenAffectedResult{MissionId: a.MissionID, Result: apigen.ReopenAffectedResultResult(a.Result)}
			if a.Detail != "" {
				aa.Detail = &a.Detail
			}
			affected = append(affected, aa)
		}
		out.Affected = &affected
	}
	return out
}

// ---- 责任交接（0.6.12 / ADR-0035）：五端点——写四端点过 guardWrite 三件套 +
// MaxBytesReader + DisallowUnknownFields（0.6.11 二审 #5 同例）；错误经
// writeHandoverError 映射（400 invalid_handover / 404 / 409 / 503）。

// decodeHandoverBody 交接请求体严格解码（1 MiB + 未知字段 400）。审校 #7：
// 超限是 MaxBytesError → 413 body_too_large（协议约定；形状问题仍 400）。
func decodeHandoverBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体超过 1 MiB 上限")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_handover", "请求体解析（未知字段或超限）："+err.Error())
		return false
	}
	return true
}

// writeHandoverError 交接错误映射：形状不合法 400 invalid_handover；身份状态端口
// 未装配 503；其余沿 writeMissionError（404 mission/agent / 409 version_conflict /
// invalid_transition）。
func writeHandoverError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mission.ErrInvalidMission):
		writeError(w, http.StatusBadRequest, "invalid_handover", err.Error())
	case errors.Is(err, mission.ErrAgentStatusUnavailable):
		writeError(w, http.StatusServiceUnavailable, "identity_unavailable", err.Error())
	default:
		writeMissionError(w, err)
	}
}

// OfferMissionHandover 发起交接（交接第一段）：pending 置位、owner 不变。
func (s *server) OfferMissionHandover(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) || !s.guardWrite(w, r, true) {
		return
	}
	var body struct {
		ExpectedVersion int     `json:"expected_version"`
		NewOwnerAgentId string  `json:"new_owner_agent_id"`
		Notes           *string `json:"notes"`
	}
	if !decodeHandoverBody(w, r, &body) {
		return
	}
	m, err := s.deps.Missions.HandoverOffer(r.Context(), missionID, body.ExpectedVersion, body.NewOwnerAgentId, derefStr(body.Notes))
	if err != nil {
		writeHandoverError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, missionView(m))
}

// AcceptMissionHandover 承接（交接第二段——承接回执）：owner 翻转、pending 清空。
func (s *server) AcceptMissionHandover(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) || !s.guardWrite(w, r, true) {
		return
	}
	var body struct {
		ExpectedVersion int     `json:"expected_version"`
		OfferId         string  `json:"offer_id"`
		Note            *string `json:"note"`
	}
	if !decodeHandoverBody(w, r, &body) {
		return
	}
	m, err := s.deps.Missions.HandoverAccept(r.Context(), missionID, body.ExpectedVersion, body.OfferId, derefStr(body.Note))
	if err != nil {
		writeHandoverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// DeclineMissionHandover 婉拒（承接人显式不接——留痕）。
func (s *server) DeclineMissionHandover(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	s.resolveHandover(w, r, missionID, s.deps.Missions.HandoverDecline)
}

// RevokeMissionHandover 撤回（发起人了结在途交接）。
func (s *server) RevokeMissionHandover(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	s.resolveHandover(w, r, missionID, s.deps.Missions.HandoverRevoke)
}

func (s *server) resolveHandover(w http.ResponseWriter, r *http.Request, missionID string,
	fn func(ctx context.Context, missionID string, expectedVersion int, offerID, reason string) (mission.Mission, error)) {
	if !s.guardWrite(w, r, true) {
		return
	}
	var body struct {
		ExpectedVersion int     `json:"expected_version"`
		OfferId         string  `json:"offer_id"`
		Reason          *string `json:"reason"`
	}
	if !decodeHandoverBody(w, r, &body) {
		return
	}
	m, err := fn(r.Context(), missionID, body.ExpectedVersion, body.OfferId, derefStr(body.Reason))
	if err != nil {
		writeHandoverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, missionView(m))
}

// ListMissionHandovers 交接史（事件流组装，seq 升序——含承接回执）。
func (s *server) ListMissionHandovers(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.missionUnavailable(w) {
		return
	}
	facts, ok, err := s.deps.Missions.HandoverHistory(r.Context(), missionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "mission_read_failed", err.Error())
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "mission_not_found", "Mission 不存在")
		return
	}
	out := make([]apigen.HandoverEventView, 0, len(facts))
	for _, f := range facts {
		v := apigen.HandoverEventView{
			Kind: apigen.HandoverEventViewKind(f.Kind), OfferId: f.OfferID,
			FromOwnerAgentId: f.FromOwnerAgentID,
			ToOwnerAgentId:   f.ToOwnerAgentID, ContractVersion: f.ContractVersion,
		}
		if f.Notes != "" {
			v.Notes = &f.Notes
		}
		if f.Note != "" {
			v.Note = &f.Note
		}
		if f.Reason != "" {
			v.Reason = &f.Reason
		}
		if f.StatusAtAccept != "" {
			v.StatusAtAccept = &f.StatusAtAccept
		}
		if ts, err := time.Parse(time.RFC3339, f.OccurredAt); err == nil {
			v.OccurredAt = ts
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, apigen.HandoverEventList{Events: out})
}

func returnNoticeView(n missionreturn.Notice) apigen.ReturnNoticeView {
	v := apigen.ReturnNoticeView{
		NoticeId: n.NoticeID, MissionId: n.MissionID, RoomId: n.RoomID, TaskId: n.TaskID,
		Kind: apigen.ReturnNoticeViewKind(n.Kind), SourceSeq: int(n.SourceSeq),
		ContractVersion: n.ContractVersion, ReviewRound: n.ReviewRound,
		Status: apigen.ReturnNoticeViewStatus(n.Status), Attempts: n.Attempts,
	}
	if n.PackageID != "" {
		v.PackageId = &n.PackageID
	}
	if n.RoomEventID != "" {
		v.RoomEventId = &n.RoomEventID
	}
	if n.LastError != "" {
		v.LastError = &n.LastError
	}
	if ts, err := time.Parse(time.RFC3339, n.NextAttemptAt); err == nil && n.NextAttemptAt != "" {
		v.NextAttemptAt = &ts
	}
	if ts, err := time.Parse(time.RFC3339, n.CreatedAt); err == nil {
		v.CreatedAt = ts
	}
	if ts, err := time.Parse(time.RFC3339, n.UpdatedAt); err == nil {
		v.UpdatedAt = ts
	}
	return v
}

// GetDeliveryPackage 单包。
func (s *server) GetDeliveryPackage(w http.ResponseWriter, r *http.Request, packageID string) {
	if s.deliveryUnavailable(w) {
		return
	}
	p, ok, err := s.deps.Delivery.Get(r.Context(), packageID)
	if err != nil {
		writeDeliveryError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "package_not_found", "交付包不存在")
		return
	}
	writeJSON(w, http.StatusOK, deliveryPackageView(p))
}

func mappingOf(in []apigen.AcceptanceMappingEntry) []delivery.MappingEntry {
	out := make([]delivery.MappingEntry, 0, len(in))
	for _, e := range in {
		out = append(out, delivery.MappingEntry{Criterion: e.Criterion, Evidence: e.Evidence})
	}
	return out
}

func derefStrs(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func deliveryPackageView(p delivery.Package) apigen.DeliveryPackageView {
	at, _ := time.Parse(time.RFC3339, p.SubmittedAt)
	mapping := make([]apigen.AcceptanceMappingEntry, 0, len(p.AcceptanceMapping))
	for _, e := range p.AcceptanceMapping {
		mapping = append(mapping, apigen.AcceptanceMappingEntry{Criterion: e.Criterion, Evidence: e.Evidence})
	}
	return apigen.DeliveryPackageView{
		PackageId: p.PackageID, MissionId: p.MissionID, RunId: p.RunID,
		Attempt: p.Attempt, Generation: p.Generation, ContractVersion: p.ContractVersion,
		ArtifactRefs: p.ArtifactRefs, AcceptanceMapping: mapping,
		VerificationEvidence: p.VerificationEvidence,
		OpenItems:            p.OpenItems, Risks: p.Risks, ActionReceipts: p.ActionReceipts,
		SuggestedMemory: p.SuggestedMemory, Notes: p.Notes, SubmittedAt: at,
	}
}

// writeDeliveryError 交付域错误映射。
func writeDeliveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, delivery.ErrInvalidDelivery):
		writeError(w, http.StatusBadRequest, "invalid_delivery", err.Error())
	case errors.Is(err, delivery.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, delivery.ErrRunNotFound):
		writeError(w, http.StatusNotFound, "run_not_found", err.Error())
	case errors.Is(err, delivery.ErrPackageNotFound):
		writeError(w, http.StatusNotFound, "package_not_found", err.Error())
	case errors.Is(err, delivery.ErrVersionConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, delivery.ErrStaleGeneration):
		writeError(w, http.StatusConflict, "stale_generation", err.Error())
	case errors.Is(err, delivery.ErrRunMismatch):
		writeError(w, http.StatusConflict, "run_mission_mismatch", err.Error())
	case errors.Is(err, delivery.ErrRunNotDeliverable):
		writeError(w, http.StatusConflict, "run_not_deliverable", err.Error())
	case errors.Is(err, delivery.ErrMissionCanceled):
		writeError(w, http.StatusConflict, "mission_canceled", err.Error())
	case errors.Is(err, delivery.ErrMissionReviewing):
		writeError(w, http.StatusConflict, "mission_reviewing", err.Error())
	case errors.Is(err, delivery.ErrMissionAccepted):
		writeError(w, http.StatusConflict, "mission_accepted", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "delivery_failed", err.Error())
	}
}

// GetMissionRunEvents Run 事件流（含围栏拒绝审计）。
func (s *server) GetMissionRunEvents(w http.ResponseWriter, r *http.Request, runID string) {
	if s.missionRunsUnavailable(w) {
		return
	}
	events, ok, err := s.deps.MissionRuns.RunEventsByRun(r.Context(), runID)
	if err != nil {
		writeRunError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "run_not_found", "Run 不存在")
		return
	}
	out := make([]apigen.MissionRunEvent, 0, len(events))
	for _, e := range events {
		out = append(out, missionRunEventView(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out})
}

// GetSchedulerStatus 调度器诊断面。
func (s *server) GetSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	if s.missionRunsUnavailable(w) {
		return
	}
	st, err := s.deps.MissionRuns.Status(r.Context())
	if err != nil {
		writeRunError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apigen.SchedulerStatus{
		Enabled:             st["enabled"].(bool),
		ScanIntervalSeconds: st["scan_interval_seconds"].(int),
		Scans:               st["scans"].(int64),
		LaunchedRuns:        st["launched_runs"].(int64),
		ActiveRuns:          st["active_runs"].(int),
		LastScanAt:          st["last_scan_at"].(string),
		LastError:           st["last_error"].(string),
		// 0.6.7 / RFC §11.5：未处置 unknown 计数；0.6.13：max_runs 命中计数
		UnresolvedUnknownRuns: st["unresolved_unknown_runs"].(int),
		BudgetExhaustedHits:   st["budget_exhausted_hits"].(int64),
	})
}

// writeRunError 执行域错误映射。
func writeRunError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, missionrun.ErrRunNotFound):
		writeError(w, http.StatusNotFound, "run_not_found", err.Error())
	case errors.Is(err, missionrun.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, missionrun.ErrMissionNotReady):
		writeError(w, http.StatusConflict, "mission_not_ready", err.Error())
	case errors.Is(err, missionrun.ErrNoExecutor):
		writeError(w, http.StatusConflict, "no_executor", err.Error())
	case errors.Is(err, missionrun.ErrSchedulerBusy):
		writeError(w, http.StatusConflict, "scheduler_busy", err.Error())
	case errors.Is(err, missionrun.ErrManifestBlocked):
		writeError(w, http.StatusConflict, "manifest_blocked", err.Error())
	case errors.Is(err, missionrun.ErrRunExists):
		writeError(w, http.StatusConflict, "run_exists", err.Error())
	case errors.Is(err, missionrun.ErrResidueUnresolved):
		writeError(w, http.StatusConflict, "residue_unresolved", err.Error())
	case errors.Is(err, missionrun.ErrInvalidResolution):
		writeError(w, http.StatusBadRequest, "invalid_resolution", err.Error())
	case errors.Is(err, missionrun.ErrRunNotUnknown):
		writeError(w, http.StatusConflict, "run_not_unknown", err.Error())
	case errors.Is(err, missionrun.ErrRunAlreadyResolved):
		writeError(w, http.StatusConflict, "run_already_resolved", err.Error())
	case errors.Is(err, missionrun.ErrMissionTerminal):
		writeError(w, http.StatusConflict, "mission_terminal", err.Error())
	case errors.Is(err, missionrun.ErrBudgetExhausted):
		// 0.6.13 审校 #5：手动达限映射可识别 409（权威上限在 CreateRun 事务内）
		writeError(w, http.StatusConflict, "budget_exhausted", err.Error())
	case errors.Is(err, missionrun.ErrOwnerNotActive):
		// 复审 #4：领取 Run 的建行事务内身份门——暂停/退役/任职失效不启动
		writeError(w, http.StatusConflict, "owner_not_active", err.Error())
	case errors.Is(err, missionrun.ErrContractDrift):
		// 复审 #10：装配后契约被修订——释放租约重新装配（重试即新版本）
		writeError(w, http.StatusConflict, "contract_drift", err.Error())
	case errors.Is(err, missionrun.ErrGrantDrift):
		// 五审 #7：授权快照漂移——与其他冲突一致的 409（重新装配后可执行）
		writeError(w, http.StatusConflict, "grant_drift", err.Error())
	case errors.Is(err, mosaicruntime.ErrLeaseConflictRuntime), errors.Is(err, mosaicruntime.ErrLeaseConflictWorkspace):
		writeError(w, http.StatusConflict, "scheduler_busy", "资源被占（"+err.Error()+"）——下轮再试")
	default:
		writeError(w, http.StatusInternalServerError, "run_failed", err.Error())
	}
}

func missionRunView(run missionrun.Run) apigen.MissionRunView {
	req, _ := time.Parse(time.RFC3339, run.RequestedAt)
	upd, _ := time.Parse(time.RFC3339, run.UpdatedAt)
	// #10：补齐 started_at / finished_at（可空——未开始/未终态为 nil）
	v := apigen.MissionRunView{
		RunId: run.RunID, MissionId: run.MissionID, Attempt: run.Attempt,
		LeaseId: run.LeaseID, ManifestId: run.ManifestID, RuntimeId: run.RuntimeID,
		BindingId: run.BindingID, AgentId: run.AgentID,
		State:       apigen.MissionRunViewState(run.State),
		ErrorText:   run.ErrorText,
		ResultBlock: run.ResultBlock,
		FenceToken:  run.FenceToken,
		Generation:  &run.Generation,
		RequestedAt: req, UpdatedAt: upd,
		// 0.6.7 / ADR-0030：处置三列（非 unknown 恒空——resolution 必返回）
		Resolution: apigen.MissionRunViewResolution(run.Resolution),
	}
	if run.StartedAt != "" {
		v.StartedAt = &run.StartedAt
	}
	if run.FinishedAt != "" {
		v.FinishedAt = &run.FinishedAt
	}
	if run.ResolutionNote != "" {
		v.ResolutionNote = &run.ResolutionNote
	}
	if run.ResolvedAt != "" {
		v.ResolvedAt = &run.ResolvedAt
	}
	return v
}

func missionRunEventView(e missionrun.Event) apigen.MissionRunEvent {
	at, _ := time.Parse(time.RFC3339, e.OccurredAt)
	payload := e.Payload
	if payload == nil {
		payload = map[string]any{}
	}
	return apigen.MissionRunEvent{
		Seq: e.Seq, RunId: e.RunID,
		EventType: apigen.MissionRunEventEventType(e.EventType),
		Payload:   payload, OccurredAt: at,
	}
}

// ---- 执行上下文清单域（RFC-0018 §7.3 / ADR-0025，0.6.2）----

func (s *server) execctxUnavailable(w http.ResponseWriter) bool {
	if s.deps.Execctx == nil {
		writeError(w, http.StatusServiceUnavailable, "execctx_unavailable", "执行上下文域未装配")
		return true
	}
	return false
}

// BuildContextManifest 装配并存档（apigen.ServerInterface）。blocked 恒
// 200 携 reason_code——blocked 是数据不是错误（probe 纪律，ADR-0025 决策 4）。
func (s *server) BuildContextManifest(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.execctxUnavailable(w) {
		return
	}
	if !s.guardWrite(w, r, true) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req apigen.ContextManifestBuildRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "装配请求超过 1MiB 上限")
			return
		}
		writeError(w, http.StatusBadRequest, "bad_request", "装配请求 JSON 不合法："+err.Error())
		return
	}
	if req.BindingId == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "binding_id 必填（bd_ 前缀任职）")
		return
	}
	res, err := s.deps.Execctx.Build(r.Context(), missionID, req.BindingId)
	if err != nil {
		writeExecctxError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apigen.ContextManifestBuildResult{
		Manifest: execctxManifestView(res.Manifest, res.Receipt),
		Replayed: res.Replayed,
	})
}

// ListContextManifests 装配历史（摘要；创建序倒序）。
func (s *server) ListContextManifests(w http.ResponseWriter, r *http.Request, missionID string) {
	if s.execctxUnavailable(w) {
		return
	}
	list, err := s.deps.Execctx.ListByMission(r.Context(), missionID)
	if err != nil {
		writeExecctxError(w, err)
		return
	}
	out := make([]apigen.ContextManifestSummary, 0, len(list))
	for _, m := range list {
		out = append(out, execctxSummaryView(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"manifests": out})
}

// GetContextManifest 清单详情（含层内容块与 Receipt）。
func (s *server) GetContextManifest(w http.ResponseWriter, r *http.Request, manifestID string) {
	if s.execctxUnavailable(w) {
		return
	}
	m, rec, ok, err := s.deps.Execctx.Get(r.Context(), manifestID)
	if err != nil {
		writeExecctxError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "manifest_not_found", "执行上下文清单不存在")
		return
	}
	writeJSON(w, http.StatusOK, execctxManifestView(m, rec))
}

// writeExecctxError 执行上下文域错误映射。
func writeExecctxError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, execctx.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	case errors.Is(err, execctx.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, execctx.ErrBindingNotFound):
		writeError(w, http.StatusNotFound, "binding_not_found", err.Error())
	case errors.Is(err, execctx.ErrMissionCanceled):
		writeError(w, http.StatusConflict, "mission_canceled", err.Error())
	case errors.Is(err, execctx.ErrMissionAccepted):
		writeError(w, http.StatusConflict, "mission_accepted", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "execctx_failed", err.Error())
	}
}

func execctxSummaryView(m execctx.Manifest) apigen.ContextManifestSummary {
	ts, _ := time.Parse(time.RFC3339, m.CreatedAt)
	return apigen.ContextManifestSummary{
		ManifestId: m.ManifestID, MissionId: m.MissionID, ContractVersion: m.ContractVersion,
		BindingId: m.BindingID, AgentId: m.AgentID,
		State:      apigen.ContextManifestSummaryState(m.State),
		ReasonCode: m.ReasonCode, Digest: m.Digest, TotalBytes: m.TotalBytes, CreatedAt: ts,
	}
}

func execctxManifestView(m execctx.Manifest, rec execctx.Receipt) apigen.ContextManifestView {
	ts, _ := time.Parse(time.RFC3339, m.CreatedAt)
	layers := make([]apigen.ContextLayerEntry, 0, len(m.Layers))
	for _, l := range m.Layers {
		entry := apigen.ContextLayerEntry{
			Name:  apigen.ContextLayerEntryName(l.Name),
			Role:  apigen.ContextLayerEntryRole(l.Role),
			State: apigen.ContextLayerEntryState(l.State),
			Bytes: l.Bytes,
		}
		if l.ReasonCode != "" {
			reason := l.ReasonCode
			entry.ReasonCode = &reason
		}
		if l.Dropped != 0 {
			dropped := l.Dropped
			entry.Dropped = &dropped
		}
		if l.TruncatedMessages != 0 {
			trunc := l.TruncatedMessages
			entry.TruncatedMessages = &trunc
		}
		entry.Content = execctxContentMap(l.Content)
		layers = append(layers, entry)
	}
	wms := make([]apigen.ContextWatermark, 0, len(m.Watermarks))
	for _, wm := range m.Watermarks {
		wms = append(wms, apigen.ContextWatermark{Stream: wm.Stream, Position: wm.Position})
	}
	return apigen.ContextManifestView{
		ManifestId: m.ManifestID, MissionId: m.MissionID, ContractVersion: m.ContractVersion,
		BindingId: m.BindingID, AgentId: m.AgentID,
		State:      apigen.ContextManifestViewState(m.State),
		ReasonCode: m.ReasonCode, Digest: m.Digest, PolicyVersion: m.PolicyVersion,
		Layers: layers, Watermarks: wms, TotalBytes: m.TotalBytes, CreatedAt: ts,
		Receipt: execctxReceiptView(rec),
	}
}

func execctxReceiptView(rec execctx.Receipt) apigen.ContextReceiptView {
	ts, _ := time.Parse(time.RFC3339, rec.CreatedAt)
	accounting := make([]apigen.ContextLayerAccountingEntry, 0, len(rec.Accounting))
	for _, a := range rec.Accounting {
		entry := apigen.ContextLayerAccountingEntry{
			Name:  a.Name,
			State: apigen.ContextLayerAccountingEntryState(a.State),
			Bytes: a.Bytes,
		}
		if a.ReasonCode != "" {
			reason := a.ReasonCode
			entry.ReasonCode = &reason
		}
		if a.Dropped != 0 {
			dropped := a.Dropped
			entry.Dropped = &dropped
		}
		if a.TruncatedMessages != 0 {
			trunc := a.TruncatedMessages
			entry.TruncatedMessages = &trunc
		}
		accounting = append(accounting, entry)
	}
	return apigen.ContextReceiptView{
		ReceiptId: rec.ReceiptID, ManifestId: rec.ManifestID, Digest: rec.Digest,
		PolicyVersion: rec.PolicyVersion, Accounting: accounting,
		TotalBytes: rec.TotalBytes, CreatedAt: ts,
	}
}

// execctxContentMap 层内容块 → 视图 map（typed 内容 JSON 往返——digest
// 仍以域内 typed 序列化为准，视图仅展示）。
func execctxContentMap(c any) *map[string]interface{} {
	if c == nil {
		return nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil
	}
	var m map[string]interface{}
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return &m
}

func writeDispatchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, dispatch.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, dispatch.ErrRouteNotFound):
		writeError(w, http.StatusNotFound, "route_not_found", err.Error())
	case errors.Is(err, dispatch.ErrTargetNotActive):
		// 0.6.13 / ADR-0036 §1：续接目标非 active——续接不发往已停身份
		writeError(w, http.StatusConflict, "agent_not_active", err.Error())
	case errors.Is(err, dispatch.ErrRouteStale):
		writeError(w, http.StatusConflict, "route_stale", err.Error())
	case errors.Is(err, dispatch.ErrIdempotencyConflict):
		writeError(w, http.StatusConflict, "idempotency_conflict", err.Error())
	case errors.Is(err, dispatch.ErrLegacyPendingUnresolved):
		// 三审 #2/#6：旧版遗留认领待核验——不冒领；携当前版本重试或 release 处置
		writeError(w, http.StatusConflict, "legacy_pending_unresolved", err.Error())
	case errors.Is(err, dispatch.ErrReceiptNotFound):
		writeError(w, http.StatusNotFound, "receipt_not_found", err.Error())
	case errors.Is(err, mission.ErrSourceAlreadyMapped):
		writeError(w, http.StatusConflict, "source_already_mapped", err.Error())
	default:
		writeMissionError(w, err) // mission 域错误（agent_not_found/invalid_mission/...）沿用
	}
}

// writeMissionError 契约域错误映射。
func writeMissionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mission.ErrMissionNotFound):
		writeError(w, http.StatusNotFound, "mission_not_found", err.Error())
	case errors.Is(err, mission.ErrAgentNotFound):
		writeError(w, http.StatusNotFound, "agent_not_found", err.Error())
	case errors.Is(err, mission.ErrInvalidMission):
		writeError(w, http.StatusBadRequest, "invalid_mission", err.Error())
	case errors.Is(err, mission.ErrVersionConflict):
		writeError(w, http.StatusConflict, "version_conflict", err.Error())
	case errors.Is(err, mission.ErrOwnerMismatch):
		// 0.6.12 审校 #2：归属锚不符——承接翻转 owner 后携旧 owner 的修订被拒
		writeError(w, http.StatusConflict, "owner_mismatch", err.Error())
	case errors.Is(err, mission.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_transition", err.Error())
	case errors.Is(err, mission.ErrSourceAlreadyMapped):
		writeError(w, http.StatusConflict, "source_already_mapped", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "mission_write_failed", err.Error())
	}
}

// writeBindingError 任职域错误映射。
func writeBindingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, slot.ErrBindingNotFound):
		writeError(w, http.StatusNotFound, "binding_not_found", err.Error())
	case errors.Is(err, slot.ErrInstanceNotFound):
		writeError(w, http.StatusNotFound, "instance_not_found", err.Error())
	case errors.Is(err, slot.ErrAgentNotFound):
		writeError(w, http.StatusNotFound, "agent_not_found", err.Error())
	case errors.Is(err, slot.ErrNotFound):
		writeError(w, http.StatusNotFound, "spec_not_found", err.Error())
	case errors.Is(err, slot.ErrAgentNotActive):
		writeError(w, http.StatusConflict, "agent_not_active", err.Error())
	case errors.Is(err, slot.ErrInvalidSpecVersion):
		writeError(w, http.StatusConflict, "invalid_spec_version", err.Error())
	case errors.Is(err, slot.ErrActiveBindingExists):
		writeError(w, http.StatusConflict, "active_binding_exists", err.Error())
	case errors.Is(err, slot.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_transition", err.Error())
	case errors.Is(err, slot.ErrReadinessNotMet):
		writeError(w, http.StatusConflict, "readiness_not_met", err.Error())
	case errors.Is(err, slot.ErrInvalidBinding):
		writeError(w, http.StatusBadRequest, "invalid_binding", err.Error())
	case errors.Is(err, slot.ErrInvalidGrant):
		writeError(w, http.StatusBadRequest, "invalid_grant", err.Error())
	case errors.Is(err, slot.ErrGrantNotFound):
		writeError(w, http.StatusNotFound, "grant_not_found", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "slot_write_failed", err.Error())
	}
}

// bindingEventView slot.BindingEvent → apigen.BindingEvent（审校 P2#6：主体
// 字段为 binding_id——任职事件不得借 AgentEvent 的 agent_id 承载）。
func bindingEventView(ev slot.BindingEvent) (apigen.BindingEvent, error) {
	ts, err := time.Parse(time.RFC3339, ev.OccurredAt)
	if err != nil {
		return apigen.BindingEvent{}, fmt.Errorf("事件时间 %q: %w", ev.OccurredAt, err)
	}
	var payload map[string]interface{}
	if len(ev.Payload) > 0 {
		if err := json.Unmarshal(ev.Payload, &payload); err != nil {
			return apigen.BindingEvent{}, fmt.Errorf("事件 payload: %w", err)
		}
	}
	return apigen.BindingEvent{
		Seq:        ev.Seq,
		BindingId:  ev.BindingID,
		EventType:  apigen.BindingEventEventType(ev.EventType),
		OccurredAt: ts,
		Payload:    payload,
	}, nil
}
