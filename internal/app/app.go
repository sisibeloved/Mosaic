// Package app：Mosaic 服务装配（cmd/mosaic-server 与桌面壳共用的进程内形态）。
// 产品形态是"本地单进程桌面应用"（D-2/D-3）——TCP 服务（mosaic-server）与
// Wails 壳（assets Handler 直连 mux）经同一装配获得引擎/分发/宿主层。
// 装配纪律沿用各复审裁定：数据面 owner-only、agent 工作根出数据目录、
// 座位 fail closed、 Authority 注入真实绑定地址。
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sisibeloved/Mosaic/apps/web"
	"github.com/sisibeloved/Mosaic/internal/agent"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/claude"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/codex"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/kimi"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/minimax"
	"github.com/sisibeloved/Mosaic/internal/agent/adapter/zcode"
	"github.com/sisibeloved/Mosaic/internal/agent/echo"
	"github.com/sisibeloved/Mosaic/internal/agent/slowrun"
	"github.com/sisibeloved/Mosaic/internal/attach"
	"github.com/sisibeloved/Mosaic/internal/backup"
	"github.com/sisibeloved/Mosaic/internal/bundle"
	"github.com/sisibeloved/Mosaic/internal/checkpoint"
	"github.com/sisibeloved/Mosaic/internal/contextx"
	"github.com/sisibeloved/Mosaic/internal/delivery"
	"github.com/sisibeloved/Mosaic/internal/dispatch"
	"github.com/sisibeloved/Mosaic/internal/doc"
	"github.com/sisibeloved/Mosaic/internal/execctx"
	"github.com/sisibeloved/Mosaic/internal/extdocs"
	"github.com/sisibeloved/Mosaic/internal/harness"
	"github.com/sisibeloved/Mosaic/internal/memory"
	"github.com/sisibeloved/Mosaic/internal/mission"
	"github.com/sisibeloved/Mosaic/internal/missioncontrol"
	"github.com/sisibeloved/Mosaic/internal/missionreturn"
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
	"github.com/sisibeloved/Mosaic/internal/storage/sqlite"
	"github.com/sisibeloved/Mosaic/internal/transport/httpapi"
	"github.com/sisibeloved/Mosaic/internal/transport/sse"
)

// Options 装配选项（零值字段走默认）。
type Options struct {
	// Addr TCP 监听地址；空串 = 无监听的进程内形态（桌面壳经 Handler() 直连）。
	Addr string
	// DataDir 数据目录（SQLite/注册表；权限 owner-only fail closed）。
	DataDir string
	// AgentWork agent 工作根（空 = 用户缓存目录；保持在数据目录之外——四轮复审 #2）。
	AgentWork string
	// Logger 日志器（空 = stdout JSON，级别由 Dev 决定）。
	Logger *slog.Logger
	// Dev 开发者模式（M1 v1.8）：debug 级别 + /v1/debug 端点 + UI 面板注入。
	Dev bool
	// ExtraOriginHosts 跨源写门的壳集成信任源（如 wails.localhost——浏览器对
	// Origin 不可伪造，该主机名只能来自本应用自带的 WebView 页面）。
	ExtraOriginHosts []string
	// ShellOpenURL 桌面壳系统浏览器打开回调（透传 httpapi.Deps.ShellOpenURL）：
	// WebView 不处理 window.open，SPA 的外链兜底经此走壳。nil = 端点不注册
	//（服务端形态）。
	ShellOpenURL func(url string) error
	// UI 前端产物根（空 = apps/web 构建产物）。
	UI fs.FS
}

// Server 装配产物。
type Server struct {
	addr       string // 实际绑定地址（进程内形态为空）
	handler    http.Handler
	shutdown   func()
	storeClose func()
}

// Addr 实际绑定地址（进程内形态为空串）。
func (s *Server) Addr() string { return s.addr }

// Handler 进程内直连形态：Wails 资产服务器以此服务 API 与 SPA（同源调用）。
func (s *Server) Handler() http.Handler { return s.handler }

// Shutdown 排空并释放（引擎先于 supervisor：在途轮取消 → 子进程组击杀）。
func (s *Server) Shutdown(ctx context.Context) {
	if s.shutdown != nil {
		s.shutdown()
	}
	_ = ctx
	if s.storeClose != nil {
		s.storeClose()
	}
}

// Start 装配并启动。返回即已完成 Listen（TCP 形态）——ST 依赖 listening 日志后
// 立即投递信号，故信号 ctx 由调用方先行注册。
func Start(ctx context.Context, opts Options) (*Server, error) {
	logger := opts.Logger
	if logger == nil {
		level := new(slog.LevelVar)
		if opts.Dev {
			level.Set(slog.LevelDebug)
		}
		logger = NewLogger(os.Stdout, level) // v1.49：人类可读时间（TextHandler）
	}

	// 二轮审校 #19：数据目录 owner-only；四轮复审 #6：收紧失败 fail closed。
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("app: mkdir data: %w", err)
	}
	if err := os.Chmod(opts.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("app: chmod data (fail closed): %w", err)
	}
	// M4-0 恢复启动段：pending 标记在开库之前换库（活动句柄不可替换——Windows
	// 下结构性约束）。失败不阻断启动：以当前数据继续（标记已转 .failed 留痕）。
	if applied, err := backup.ApplyPendingRestore(opts.DataDir); err != nil {
		logger.Error("待恢复备份应用失败（以当前数据继续启动）", "err", err)
	} else if applied != nil {
		logger.Info("备份恢复已应用（原库移入安全副本目录，可回滚）",
			"backup_id", applied.BackupID, "safety_dir", applied.SafetyDir)
	}
	store, err := sqlite.Open(filepath.Join(opts.DataDir, "mosaic.db"))
	if err != nil {
		return nil, fmt.Errorf("app: open store: %w", err)
	}

	// Owner token（M2，四轮复审 #15 残留收口）：首启生成、0600 持久化，重启不变
	//（会话连续性）。写端点凭据；第一方客户端经 /v1/owner/bootstrap（跨源门保护）获取。
	ownerToken, err := loadOrCreateOwnerToken(filepath.Join(opts.DataDir, "owner-token"))
	if err != nil {
		_ = store.Close()
		return nil, fmt.Errorf("app: owner token: %w", err)
	}

	// OQ-B 设置族（M4-1 切片 B 首员）：run_timeout 持久化 + 引擎活读——设置页
	// 变更无须重启（下次 run 拉起即生效）。文件损坏 fail safe 回缺省（错误可见，
	// 不阻断启动；首次保存会以合法文档覆写）。
	settingsStore, err := settings.Open(filepath.Join(opts.DataDir, "settings.json"))
	if err != nil {
		logger.Error("设置文件读取失败（回缺省继续）", "err", err)
		settingsStore = settings.Default()
	}

	// ID：时间有序前缀 + 随机后缀（uuidv7 语义）。
	newID := func(prefix string) string {
		var b [8]byte
		_, _ = rand.Read(b[:])
		return prefix + "_" + strconv.FormatInt(time.Now().UnixMilli(), 36) + hex.EncodeToString(b[:])
	}
	clock := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	// RFC-0013 附件面（M4-0 文件上传）：数据目录内存储；上传令牌定稿与
	// 删除级联走服务端口，语境摘录注入走 contextx 渲染器。
	attachStore := &attach.Store{Root: opts.DataDir}
	attachExcerpt := func(info contextx.AttachmentInfo) string {
		head := make([]byte, 64<<10) // 摘录上限 8k runes——64KiB 头部足够多字节场景
		if f, err := os.Open(filepath.Join(opts.DataDir, filepath.FromSlash(info.StoragePath))); err == nil {
			n, _ := f.Read(head)
			head = head[:n]
			f.Close()
		}
		return attach.RenderForContext(attach.Descriptor{
			AttachmentID: info.AttachmentID, Name: info.Name, MIME: info.MIME,
			SizeBytes: info.SizeBytes, StoragePath: info.StoragePath, SHA256: info.SHA256,
		}, agent.RedactSecrets, head) +
			// OQ-1 裁定（2026-09-07）：路径注入——agent 用自身文件工具按路径读
			// 全文/原图（图像可读性取决于各 CLI 工具能力，如实标注）。
			"\n" + attachmentPathHint(opts.DataDir, info.StoragePath)
	}

	// 引擎指针先于服务构造声明：create_room 缺省选人要读当时在席座位做名单
	// 快照（v1.24：引擎在扫描完成后创建——首开窗口内为 nil，物化为空名单，
	// 与"扫描完成前无席"的实态一致）。
	var enginePtr atomic.Pointer[room.Engine]

	svc := room.NewService(room.Config{
		Store:  store,
		Lister: store, // GET /v1/rooms 房间列表读路径
		Clock:  clock,
		NewID:  newID,
		Tenant: "ten_local", // 个人版单租户常量（ADR-0008 机制映射）
		Seats: func() []room.AgentSeat {
			if engine := enginePtr.Load(); engine != nil {
				return engine.Seats()
			}
			return nil
		},
		Attachments: attachStore, // 令牌定稿（描述子入事件载荷）+ 删除级联
		Docs:        store,       // RFC-0014 §2.4：message.posted refs 与 attach_doc_to_room 的文档存在性校验
		// M4-1 能力门：assignee 的适配器须声明 TaskRuns（echo 等测试桩拒绝）。
		RunCapable: func(assignee string) bool {
			if engine := enginePtr.Load(); engine != nil {
				return engine.CanRun(assignee)
			}
			return false
		},
	})

	supervisor := agent.NewSupervisor()
	if err := supervisor.Register(echo.Adapter{}); err != nil {
		store.Close()
		return nil, fmt.Errorf("app: register echo: %w", err)
	}

	// RFC-0014 文档面：per-doc 事件流与房间日志并列（同一 SQLite 库、不同表）。
	// doc_id 服务端分配（doc_<12hex> 形态 Schema 锁定——6 随机字节 hex，
	// 与 newID 的时间有序形态不同源）。
	docSvc := doc.NewService(doc.Config{
		Store:    store,
		Reader:   store,
		Searcher: store,
		Lister:   store,
		Clock:    clock,
		NewID:    newID,
		NewDocID: func() string {
			var b [6]byte
			_, _ = rand.Read(b[:])
			return "doc_" + hex.EncodeToString(b[:])
		},
		Tenant: "ten_local",
	})
	// 受控执行桩（-dev 门）：M4-1 ST 与本地验证的 TaskRuns 能力面；生产装配
	//（无 -dev）不注册、不入席——能力面如实。
	if opts.Dev {
		if err := supervisor.Register(slowrun.Adapter{}); err != nil {
			store.Close()
			return nil, fmt.Errorf("app: register slowrun: %w", err)
		}
	}

	// M4-5 监控面：数据目录内 monitors.json；调度刻 10s（随主 ctx 终止）。
	monitorMgr, err := startMonitor(ctx, opts.DataDir, svc, store, logger, newID)
	if err != nil {
		logger.Error("监控面装配失败（监控端点 404 继续）", "err", err)
		monitorMgr = nil
	}

	// RFC-0016 外部云文档面（多 provider：腾讯/飞书）：per-provider 凭据目录
	// （含 RFC-0015 txdocs-token 单文件迁移）+ provider 注册表。
	// 装配失败不阻断启动（extdocs 端点 404 继续——monitor 先例）。
	extMgr, err := extdocs.LoadManager(filepath.Join(opts.DataDir, "extdocs"))
	if err != nil {
		logger.Error("外部文档面装配失败（extdocs 端点 404 继续）", "err", err)
		extMgr = nil
	}
	var extSvc *extdocs.Service
	if extMgr != nil {
		extSvc = extdocs.NewService(store)
		extSvc.Logger = logger
		tencent := extdocs.NewTencentProvider(extMgr, "")
		tencent.Logger = logger
		feishu := extdocs.NewFeishuProvider(extMgr, "")
		feishu.Logger = logger
		extSvc.Register(tencent)
		extSvc.Register(feishu)
	}

	// RFC-0017 M2 表格手动交换：provider 注册表 + doc 落库端口 + 交换记录表。
	// 启动收敛崩溃残留的 running 记录（M2 同步执行——running 只属中断窗口）。
	var sheetTransfers *extdocs.SheetTransferService
	if extSvc != nil {
		sheetTransfers = extdocs.NewSheetTransferService(extSvc, docSvc, store, newID)
		sheetTransfers.Logger = logger
		if n, err := store.MarkStaleRunningTransfers(ctx, time.Now().Format(time.RFC3339)); err != nil {
			logger.Error("表格交换残留收敛失败", "err", err.Error())
		} else if n > 0 {
			logger.Warn("表格交换存在中断残留，已标记 unknown（历史可查）", "count", n)
		}
	}

	hub := sse.NewHub()

	// 宿主层：启动自动扫描（探测失败不阻塞启动，注册表持久化合并）。
	harnessRegistry, err := harness.LoadOrCreate(filepath.Join(opts.DataDir, "harness-registry.json"))
	if err != nil {
		store.Close()
		return nil, fmt.Errorf("app: harness registry: %w", err)
	}
	// 独立 Agent 身份域（RFC-0018 / ADR-0017，0.5.0）：SQLite 权威（v7 表）+
	// 注册表单向同步。装载后先迁移磁盘存量（先于扫描），扫描完成后增量同步；
	// 身份 API 读前另有惰性幂等同步兜底（手动登记/删除最终一致）。
	// 0.6.12 / ADR-0035：承诺门实装——退役前 owned 非终态 Mission 须逐一交接
	// （承接回执）或取消；Store 直查避免与 mission 服务的构造环。
	identitySvc := personalagent.New(store, personalagent.NewRegistryAdapter(harnessRegistry),
		personalagent.WithNewAgentID(func() string { return newID("ag") }), personalagent.WithNow(clock),
		personalagent.WithCommitments(missionCommitments{missions: store}))
	if rep, err := identitySvc.SyncFromHarness(ctx); err != nil {
		logger.Warn("agent 身份迁移失败（读面前惰性重试）", "err", err)
	} else {
		logger.Info("agent 身份迁移完成", "created", rep.Created, "aliases", rep.AliasesAdded)
		for _, c := range rep.Conflicts {
			logger.Warn("agent 身份别名冲突（不合并，待人工处置）", "detail", c)
		}
	}
	// 职责域（RFC-0018 §5 / ADR-0019–0022，0.5.2–0.5.5）：模板/实例/任职/准入。
	// AgentLookup 适配身份服务（任职需要 Agent 存在且 active）；准入门实装
	// GrantReadinessChecker（0.5.5：授权档案 × 模板要求 → blocked/降级）。
	// 依赖方向：app 装配注入，slot 不 import personalagent。
	slotSvc := slot.New(store, slot.WithNow(clock),
		slot.WithAgentLookup(identityAgentLookup{identitySvc}),
		slot.WithReadiness(slot.NewGrantReadinessChecker(store)))
	// Mission 契约域（RFC-0018 §6.1 / ADR-0023，0.6.0）：独立事实源 + CAS 修订。
	// owner 存在性经 AgentLookup 端口（AgentByID——任意生命周期可指派）。
	roomTasks := roomTaskLookup{reader: store}
	missionSvc := mission.New(store, mission.WithNow(clock),
		mission.WithAgentLookup(missionAgentLookup{identitySvc}),
		mission.WithSourceLookup(roomTasks))
	// 网关首切片（ADR-0024 / 0.6.1）：确定性解析 → 复核投递 → 回执；
	// caller/scope 服务端推导（owner/workspace），幂等键库级唯一。
	// 0.6.13 审校 #3：续接原子面（认领+复核+修订+回执同一写事务）由 sqlite
	// 实装直供——mission.Service 不识网关回执，经适配组合注入。
	dispatchSvc := dispatch.New(store, dispatchMissionsAdapter{Service: missionSvc, atomic: store}, dispatch.Lookups{
		Agents:  missionAgentLookup{identitySvc},
		Sources: roomTasks,
		Mapped:  missionSvc.SourceMapped,
		// 0.6.13 / ADR-0036 §2：职责寻址（store 直查）
		Slots: dispatchSlotLookups{store: store},
	}, dispatch.WithNow(clock))
	// 分域记忆基石（RFC-0018 §7.1/§7.2 / ADR-0037，0.7.0）：MemoryItem 归属
	// 恰一命名空间并锚定归属对象——锚存在性经 Anchors 闭包组合各域查询
	//（memory 不 import 各域，依赖方向同 dispatchSlotLookups 模式）。
	memorySvc := memory.NewService(store, memory.Anchors{
		AgentExists: func(ctx context.Context, id string) (bool, error) {
			_, ok, err := identitySvc.AgentByID(ctx, id)
			return ok, err
		},
		RoomExists: func(ctx context.Context, id string) (bool, error) {
			return store.RoomExists(ctx, id)
		},
		MissionExists: func(ctx context.Context, id string) (bool, error) {
			_, ok, err := store.MissionByID(ctx, id)
			return ok, err
		},
		SlotInstanceExists: func(ctx context.Context, id string) (bool, error) {
			_, ok, err := store.InstanceByID(ctx, id)
			return ok, err
		},
	}, clock)
	// Slot 换 Agent 交接（RFC-0018 §8.1 / ADR-0046，0.7.9）：装配后置到
	// runSvc 之后（在途 Run 停止信号面经端口注入——见 handoverPorts）。
	// Run 检查点（0.7.3 / ADR-0040，RFC-0018 §7.3）：可恢复业务状态——双锚
	//（Run 在册 + mission 归属一致）经 RunMission 闭包（checkpoint 不 import
	// run 域——依赖方向同 memory.Anchors 模式）。
	checkpointSvc := checkpoint.NewService(store, checkpoint.Anchors{
		RunMission: func(ctx context.Context, runID string) (string, bool, error) {
			r, ok, err := store.RunByID(ctx, runID)
			if err != nil || !ok {
				return "", ok, err
			}
			return r.MissionID, true, nil
		},
	}, clock)

	// 0.7.4 续办装配（ADR-0041）：清单 checkpoint 层闭包（任务级最新）+
	// Run 终态自动落盘适配（现行契约版本单读——best-effort）。
	ckptFacts := func(ctx context.Context, missionID string) (*execctx.CheckpointFacts, bool, error) {
		cp, err := checkpointSvc.LatestForResume(ctx, missionID)
		if err != nil {
			if err == checkpoint.ErrNotFound {
				return nil, false, nil
			}
			return nil, false, err
		}
		// 0.7.7 复审 #3：导入检查点的源侧契约漂移经水位传导进续办上下文
		//（bundle.origin_versions="checkpoint=v1:contract=v2"——目标版本
		// 空间重映射后版本差不可表达，源证据不因导入丢失）。
		originVersions := cp.SourceWatermarks["bundle.origin_versions"]
		return &execctx.CheckpointFacts{
			CheckpointID: cp.CheckpointID, RunID: cp.RunID, Source: cp.Source,
			CheckpointVersion: cp.CheckpointVersion, MissionVersion: cp.MissionVersion,
			OriginDrift:    originDriftOf(originVersions),
			OriginVersions: originVersions,
			CompletedSteps: cp.CompletedSteps, PendingSteps: cp.PendingSteps,
			ArtifactRefs: cp.ArtifactRefs, ActionReceipts: cp.ActionReceipts,
			UncertainActions: cp.UncertainActions, WaitingConditions: cp.WaitingConditions,
			ProgressSummary: cp.ProgressSummary,
		}, true, nil
	}
	runCkptSaver := runCheckpointSaver{svc: checkpointSvc, missions: missionSvc}
	// 0.7.5 Portable Agent Bundle 导出（ADR-0042）：只读快照打 zip——端口
	// 闭包组合各域投影（bundlewiring.go；bundle 不 import 各域）；产物落数据
	// 目录 bundles/（库外文件系统——零 migration，backup 同例）。
	bundleSvc := bundle.New(bundlePorts(identitySvc, slotSvc, missionSvc, checkpointSvc, memorySvc),
		opts.DataDir, buildVersion(), bundle.WithNow(clock))
	// 0.7.6 Bundle 导入预检（ADR-0043）：上传 → 安全校验 → 兼容性报告 →
	// inactive 登记（对照端口 = 本实例事实投影；产物落数据目录
	// bundle-imports/——同零 migration）。
	bundleImportSvc := bundle.NewImporter(bundleImportPorts(identitySvc, missionSvc, memorySvc),
		opts.DataDir, buildVersion(), bundle.WithImporterNow(clock))
	// 0.7.7 Bundle 激活与执行权接管（ADR-0044）：inactive 副本 → 域写入
	// （takeover 确认门/copy 新身份；origin 标记幂等——attempt.json 留痕）。
	bundleActivationSvc := bundle.NewActivation(bundleImportSvc,
		bundleActivationPorts(identitySvc, missionSvc, checkpointSvc, memorySvc))
	// 0.7.8 记忆 Forget 编排（ADR-0045 §2）：墓碑化（memory 域）+ 托管
	// 包扫描（bundle 域）→ 影响报告（不宣称全域擦除——不可达面如实列出）。
	memoryForget := func(ctx context.Context, memoryID, note string) (memory.DeletionReport, error) {
		gone, err := memorySvc.Forget(ctx, memoryID, note)
		if err != nil {
			return memory.DeletionReport{}, err
		}
		// 复审 #3：多键扫描——本地墓碑 ID + 来源标记尾段（源 zip 内存
		// 源实例 ID，只按本地新 ID 扫描会漏报已激活 zip）。
		keys := append([]string{gone.MemoryID}, bundleOriginTails(gone.SourceRefs)...)
		contained, err := bundleSvc.ExportsContaining(ctx, keys)
		if err != nil {
			return memory.DeletionReport{}, err
		}
		// 审校 #4：本机导入 zip 同为受管理副本——漏列会把本机残留误报为
		// 仅有外部副本。
		imports, err := bundleImportSvc.ImportsContaining(ctx, keys)
		if err != nil {
			return memory.DeletionReport{}, err
		}
		return memory.DeletionReportOf(gone, contained, imports), nil
	}
	// 执行上下文清单域（RFC-0018 §7.3 / ADR-0025，0.6.2）：确定性装配存档
	// （digest 即身份——重建重放，状态变化追加）；任职事实（binding → 实例
	// → 钉版本模板行）与房间事件经端口适配注入。readiness 经 ADR-0022
	// 交集单源纯函数（EvaluateReadiness）与工具清单/域授权共用同一授权
	// 快照（审校 P4——单次装配只读一份授权）。授权过滤先于排序计数在
	// execctx 域内执行并测试钉住。
	execCtxSvc := execctx.New(store, execctx.Ports{
		Missions: missionSvc,
		Bindings: bindingFactsAdapter{slots: slotSvc},
		Grants:   store,
		Rooms:    execRoomEvents{reader: store},

		Checkpoints: ckptFacts,
	}, execctx.WithNow(clock))
	// 本地 Environment / Runtime 域（RFC-0018 §3/§6 / ADR-0026，0.6.3）：
	// 发现源与探测面复用 harness 注册表（sync 单向搬运不回写；Reprobe 只读）；
	// 默认环境启动确保（全库恰一，部分唯一索引兜底）。
	runtimeSvc := mosaicruntime.New(store,
		harnessProber{registry: harnessRegistry, runner: harness.NewHostRunner()},
		osDirFS{},
		mosaicruntime.WithNow(clock),
		mosaicruntime.WithDiscoverySource(harnessDiscoveryOf(harnessRegistry)),
		// 租约占用主体端口（0.6.4 / ADR-0027）：missionSvc 单源——存在性
		// 与 canceled 拒领，域不 import mission 包。
		mosaicruntime.WithMissions(missionStateLookup{missionSvc}))
	if _, err := runtimeSvc.EnsureDefaultEnvironment(ctx, "默认工作区", filepath.Join(opts.DataDir, "workspace")); err != nil {
		logger.Warn("默认环境确保失败（读面前惰性重试）", "err", err)
	}
	// Mission 执行域（RFC-0018 §10.2 / ADR-0028，0.6.5）：三件底座
	// （清单/运行时/租约）首次被完整消费——调度器周期扫描 ready Mission，
	// 领取租约 → 装配存档清单 → 创建 Run → supervisor 执行 → 围栏核对 →
	// 终态 + 释放（Mission 回 ready 可再执行）。
	runSvc := missionrun.New(store,
		runMissionsAdapter{missionSvc},
		runBindingsAdapter{slots: slotSvc},
		runRuntimesAdapter{runtimes: runtimeSvc},
		runLeasesAdapter{runtimes: runtimeSvc},
		runManifestsAdapter{execctx: execCtxSvc},
		supervisorExecutor{supervisor: supervisor, identity: identitySvc, harness: harnessRegistry},
		missionrun.WithNow(clock),
		missionrun.WithCheckpointSaver(runCkptSaver))
	if n, err := runSvc.RecoverUnfinished(ctx); err != nil {
		logger.Warn("Run 恢复失败", "err", err)
	} else if n > 0 {
		logger.Info("Run 恢复：未终态按停止意图分派（无意图者 unknown + Mission waiting 待核验；不自动重跑）", "count", n)
	}
	runSvc.Start(ctx)
	// Slot 换 Agent 交接（RFC-0018 §8.1 / ADR-0046，0.7.9）：换将编排——端口
	// 闭包连 mission（在办收集/单事务转移）/ run（在途停止信号——审校 #1）与
	// memory（知识清单/排除面）；提取为 handoverPorts 以供 app 级 UT 直测
	//（Run 停止信号面经最小接口注入，生产接 run.Service）。
	slotHandoverSvc := slot.NewHandoverService(slotSvc,
		handoverPorts(missionSvc, runSvc, memorySvc), slot.WithHandoverNow(clock))
	// 交付域（RFC-0018 §10.2 / ADR-0031，0.6.8）：submit_result 不自动送验——
	// 只读 mission/run 事实 + Run 流回执；对 Mission 零副作用。
	deliverySvc := delivery.New(store,
		deliveryMissionsAdapter{missionSvc}, deliveryRunsAdapter{runSvc},
		delivery.WithNow(clock))
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scanCtx, cancel := context.WithTimeout(ctx, 30*time.Second) // 随主 ctx 取消
		defer cancel()
		scanOpts := harness.ScanOptions{IncludeWSL: goruntime.GOOS == "windows"}
		if err := harnessRegistry.Scan(scanCtx, harness.NewHostRunner(), harness.BuiltinProbes, scanOpts); err != nil {
			logger.Warn("harness scan partial failure", "err", err)
		}
		for _, note := range harnessRegistry.DrainNotes() {
			logger.Info("harness 身份迁移", "note", note)
		}
		if rep, err := identitySvc.SyncFromHarness(scanCtx); err != nil {
			logger.Warn("agent 身份同步失败（读面前惰性重试）", "err", err)
		} else if rep.Created > 0 || len(rep.Conflicts) > 0 {
			logger.Info("agent 身份同步", "created", rep.Created, "conflicts", len(rep.Conflicts))
			for _, c := range rep.Conflicts {
				logger.Warn("agent 身份别名冲突（不合并，待人工处置）", "detail", c)
			}
		}
		for _, exe := range harnessRegistry.List() {
			logger.Info("harness discovered",
				"adapter", exe.Adapter, "runtime", exe.Runtime, "distro", exe.Distro,
				"path", exe.Path, "version", exe.Version, "login", exe.Login)
		}
		// 运行时发现同步（ADR-0026：扫描后自动——发现幂等，既有行只刷事实）
		if created, refreshed, err := runtimeSvc.SyncFromSource(scanCtx); err != nil {
			logger.Warn("运行时同步失败（读面前惰性重试）", "err", err)
		} else if created > 0 || refreshed > 0 {
			logger.Info("运行时同步", "created", created, "refreshed", refreshed)
		}
	}()

	// 预算上限：引擎 admission 与调试面水位共用同一份配置（口径不得分叉）。
	budgetLimits := contextx.Limits{
		MaxRounds: 500, MaxUtterances: 1500, MaxTokens: 20_000_000,
	}

	ui := opts.UI
	if ui == nil {
		ui = web.Dist()
	}

	// M4-0 备份面（数据目录内 backups/；VACUUM INTO 一致快照）与自诊断 bundle。
	backupMgr := &backup.Manager{DB: store, Dir: opts.DataDir}

	// 回房通知（RFC-0018 §10.2 / ADR-0033，0.6.10）：四类事实（reviewing /
	// accepted / returned / canceled）从 mission_events 游标投影为持久通知行，
	// 周期原子投递回来源房间（房间暂停保留待恢复、删除取消 + 来源墓碑、其余
	// 有界重试）；与 server 同生命周期，未投出的行留待下次启动重放。
	returnStore := sqlite.ReturnStore{Store: store}
	// 重开域（0.6.11 / ADR-0034）：reopen_request——事实先落 + 逐项暂停 + 交回 Room。
	reopenSvc := reopen.New(missionSvc, missioncontrol.New(missionSvc, runSvc),
		reopen.WithNow(clock), reopen.WithNewRequestID(newID))
	returnWorker := missionreturn.New(returnStore,
		missionreturn.WithNewID(newID),
		missionreturn.WithLogger(logger))
	go returnWorker.Run(ctx)

	deps := httpapi.Deps{
		SVC:                 svc,
		Reader:              store,
		Hub:                 hub,
		Actor:               room.Actor{ParticipantID: "par_owner", Kind: "human"}, // 本地 owner（ADR-0009）
		Harness:             harnessRegistry,
		ProbeRunner:         harness.NewHostRunner(),
		Identity:            identitySvc,
		Slots:               slotSvc,
		SlotHandover:        slotHandoverSvc,
		Missions:            missionSvc,
		Dispatch:            dispatchSvc,
		Execctx:             execCtxSvc,
		Runtimes:            runtimeSvc,
		MissionRuns:         runSvc,
		MissionControl:      missioncontrol.New(missionSvc, runSvc),
		Delivery:            deliverySvc,
		Review:              review.New(missionSvc, deliveryPackagesAdapter{deliverySvc}, reviewRunsAdapter{runSvc}),
		ReturnNotices:       returnStore,
		Reopen:              reopenSvc,
		Logger:              logger,
		Dev:                 opts.Dev,
		Budget:              budgetLimits,
		Outbox:              store,
		Searcher:            store, // M3-3 按需平面：FTS5 trigram（SQLite 实现端口）
		ReceiptLister:       store, // v1.70 展示对齐：回执流水正式面
		ExtraOriginHosts:    opts.ExtraOriginHosts,
		ShellOpenURL:        opts.ShellOpenURL,
		OwnerToken:          ownerToken,
		UI:                  ui,
		Backups:             backupMgr,
		Attachments:         attachStore,
		Settings:            settingsStore,
		CheckpointSVC:       checkpointSvc,
		MemorySVC:           memorySvc,
		BundleSVC:           bundleSvc,
		BundleImportSVC:     bundleImportSvc,
		BundleActivationSVC: bundleActivationSvc,
		MemoryForget:        memoryForget,
		Monitors:            monitorMgr,
		DocSVC:              docSvc,
		DocReader:           store, // doc:{id} 频道 SSE 追平读路径
		ExtDocs:             extSvc,
		SheetTransfers:      sheetTransfers,
		Diagnostics: diagnosticsBundle(opts.DataDir,
			func() (int, error) { return countRooms(store) },
			func() int {
				if engine := enginePtr.Load(); engine != nil {
					return len(engine.Seats())
				}
				return 0
			},
			func() []map[string]any {
				out := make([]map[string]any, 0, len(harnessRegistry.List()))
				for _, exe := range harnessRegistry.List() {
					out = append(out, map[string]any{
						"adapter": exe.Adapter, "runtime": exe.Runtime, "distro": exe.Distro,
						"enabled": exe.Enabled, "login": exe.Login, "version": exe.Version,
					})
				}
				return out
			},
		),
		Seats: func() []room.AgentSeat {
			if engine := enginePtr.Load(); engine != nil {
				return engine.Seats()
			}
			return nil
		},
	}

	var ln net.Listener
	if opts.Addr != "" {
		// 先 Listen 再 Serve：暴露实际绑定地址（支持 -addr 127.0.0.1:0）。
		ln, err = net.Listen("tcp", opts.Addr)
		if err != nil {
			store.Close()
			return nil, fmt.Errorf("app: listen %s: %w", opts.Addr, err)
		}
		// 四轮复审 #15：跨源写门以"配置的回环 authority"判定——真实绑定地址注入。
		deps.Authority = ln.Addr().String()
	}
	// zcode 账号登录任务面（设置页入口）：登录档/托管缓存/会话库与任务进程同一份
	// 宿主侧路径（zcodeWiring），按实例 id 现算适配器配置——不依赖座位注册时机。
	zcodeCache, zcodeSessionDBPath, zcodeStandalone := zcodeWiring(agentWorkRoot(opts))
	deps.AccountLogin = zcodeAccountLoginBackend{svc: zcode.NewAccountLoginService(func(id string) (*zcode.Adapter, bool) {
		exe, ok := harnessRegistry.Lookup(id)
		if !ok || exe.Adapter != "zcode" || harness.Runtime(exe.Runtime) != harness.RuntimeNative {
			return nil, false // 非 zcode / 非 native 运行面（WSL 面登录档未接线）
		}
		// 登录任务不限工作目录：内核 login 子命令不依赖座位工作目录。
		return zcode.New(zcodeConfigFor(exe, "", "", zcodeCache, zcodeSessionDBPath, zcodeStandalone)), true
	})}
	mux := httpapi.New(deps)

	// doc outbox 分发（RFC-0014 §2.6）：独立于房间分发器（不同表），消费者只有
	// doc:{id} SSE 频道——引擎不消费 doc 事件（人类编辑不触发反应波，§2.7 裁定）。
	// 不等宿主扫描：文档事件分发与引擎就绪无依赖。
	go func() {
		docDispatcher := outbox.NewDispatcher(sqlite.DocOutboxStore{Store: store}, []outbox.Consumer{
			httpapi.DocHubConsumer(hub),
		}, 20*time.Millisecond).WithLogger(logger)
		docDispatcher.Run(ctx)
	}()

	// 房间引擎 + 提交后分发：echo 恒在（conformance 基线）；宿主扫描完成后，
	// 已启用的真实适配器动态注册并加入座位；此后周期 resync（二轮审校 #1）。
	go func() {
		<-scanDone
		hostRunner := harness.NewHostRunner()
		// agent 工作目录隔离（二轮审校 #18 / 四轮复审 #2）：工作根在数据目录之外；
		// 复审 #1：准备失败 fail closed（不回退服务器 cwd）。
		workRoot := agentWorkRoot(opts)
		if err := os.MkdirAll(workRoot, 0o700); err != nil {
			logger.Error("agent work root 准备失败：agent 座位不注册（fail closed）", "dir", workRoot, "err", err)
			workRoot = ""
		}
		// zcode 宿主侧路径（托管缓存根 / 私有会话库 / 独立登录档，见 zcodeWiring）：
		// 与座位注册前的登录任务面同一份。
		zcodeCacheRoot, zcodeSessionDB, zcodeStandaloneDir := zcodeWiring(workRoot)
		wslHomeCache := map[string]string{}
		// resolveWorkDir 解析座位工作目录（fail closed）。WSL 面返回发行版内
		// Linux 路径与 HOME（四轮复审 #4：HOME 非空且绝对路径才可用，无效跳过不缓存）。
		resolveWorkDir := func(exe harness.Executable, profileID string) (dir, wslHome string, ok bool) {
			if harness.Runtime(exe.Runtime) == harness.RuntimeWSL {
				home, cached := wslHomeCache[exe.Distro]
				if !cached {
					home = hostRunner.Home(ctx, harness.RuntimeWSL, exe.Distro)
				}
				if home == "" || !strings.HasPrefix(home, "/") {
					logger.Error("WSL HOME 解析无效（座位不注册，fail closed）",
						"adapter", exe.Adapter, "distro", exe.Distro, "home", home)
					return "", "", false
				}
				wslHomeCache[exe.Distro] = home
				dir = path.Join(strings.TrimSuffix(home, "/"), ".mosaic", "agent-work", profileID)
				if err := hostRunner.MkdirAll(ctx, harness.RuntimeWSL, exe.Distro, dir); err != nil {
					logger.Error("WSL 工作目录准备失败：座位不注册（fail closed）", "adapter", exe.Adapter, "profile", profileID, "err", err)
					return "", "", false
				}
				return dir, home, true
			}
			if workRoot == "" {
				return "", "", false
			}
			dir = filepath.Join(workRoot, profileID)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				logger.Error("agent 工作目录准备失败：座位不注册（fail closed）", "adapter", exe.Adapter, "profile", profileID, "err", err)
				return "", "", false
			}
			return dir, "", true
		}
		// 注册签名（ADR-0013/M4-4）：resync 每 10s 重算座位，但适配器只在签名变化时
		// 重注册——RegisterFor 会驱逐该 Profile 的全部会话（实例替换语义），无条件
		// 重注册等于每 10 秒清一次会话续接句柄（kimi -S / mcode --session）。
		registered := map[string]string{}
		registerAdapter := func(profileID, signature string, mk func() error) error {
			if prev, ok := registered[profileID]; ok && prev == signature {
				return nil // 配置未变：不驱逐会话
			}
			if err := mk(); err != nil {
				return err
			}
			registered[profileID] = signature
			return nil
		}
		syncSeats := func() []room.AgentSeat {
			seats := []room.AgentSeat{{
				ParticipantID: "par_echo",
				Profile:       agent.Profile{ProfileID: "prof_echo", Adapter: "echo", DisplayName: "Echo"},
			}}
			if opts.Dev {
				seats = append(seats, room.AgentSeat{
					ParticipantID: "par_slowrun",
					Profile:       agent.Profile{ProfileID: "prof_slowrun", Adapter: "slowrun", DisplayName: "SlowRun"},
				})
			}
			for _, exe := range harnessRegistry.EnabledList() {
				// 身份从稳定 BotID 派生（ADR-0013：路径变化经重绑保持身份；四轮复审 #3
				// 的多实例不折叠语义不变）；工作目录随 BotID 稳定（重绑后目录沿用）。
				profileID := personalagent.ProfileIDOf(exe.Adapter, exe.BotIDOf())
				// 渠道标签随座位进 Profile（快照参与者视图展示用）；注册表口径：空值按 cli 处理。
				channel := exe.Channel
				if channel == "" {
					channel = harness.ChannelCLI
				}
				dir, wslHome, ok := resolveWorkDir(exe, profileID)
				if !ok {
					continue
				}
				switch exe.Adapter {
				case "codex":
					cfg := codex.Config{CodexPath: exe.Path, Timeout: 180 * time.Second, WorkDir: dir,
						EvalModel: exe.EvalModel, Model: exe.Model,
						ReasoningEffort: exe.ReasoningEffort, EvalReasoningEffort: exe.EvalReasoningEffort}
					if wslHome != "" {
						cfg.WSLDistro = exe.Distro
						cfg.WSLHome = wslHome
					}
					// 四轮复审 #9：重登/换实例驱逐旧会话——经签名门控（同配置不驱逐）。
					if err := registerAdapter(profileID,
						strings.Join([]string{exe.Path, dir, exe.Distro, wslHome, exe.Model, exe.EvalModel, exe.ReasoningEffort, exe.EvalReasoningEffort}, "\x1f"),
						func() error { return supervisor.RegisterFor(profileID, codex.New(cfg)) }); err != nil {
						logger.Warn("codex adapter register failed", "profile", profileID, "err", err)
						continue
					}
					seats = append(seats, room.AgentSeat{
						ParticipantID: personalagent.ParticipantIDOf("codex", exe.BotIDOf()),
						Profile:       agent.Profile{ProfileID: profileID, Adapter: "codex", DisplayName: "Codex", Channel: channel},
					})
				case "kimi":
					// C 轨：第二个真实适配器（kimi -p stream-json + -S 会话恢复）。
					cfg := kimi.Config{KimiPath: exe.Path, Timeout: 180 * time.Second, WorkDir: dir,
						EvalModel: exe.EvalModel, Model: exe.Model}
					if wslHome != "" {
						cfg.WSLDistro = exe.Distro
						cfg.WSLHome = wslHome
					}
					if err := registerAdapter(profileID,
						strings.Join([]string{exe.Path, dir, exe.Distro, wslHome, exe.Model, exe.EvalModel}, "\x1f"),
						func() error { return supervisor.RegisterFor(profileID, kimi.New(cfg)) }); err != nil {
						logger.Warn("kimi adapter register failed", "profile", profileID, "err", err)
						continue
					}
					seats = append(seats, room.AgentSeat{
						ParticipantID: personalagent.ParticipantIDOf("kimi", exe.BotIDOf()),
						Profile:       agent.Profile{ProfileID: profileID, Adapter: "kimi", DisplayName: "Kimi", Channel: channel},
					})
				case "minimax":
					// M3-1 观测基座：第三个真实适配器（mcode exec stream-json + --session 恢复，
					// 提示词走 stdin——无 argv 上限；三 agent 同房构成真实并行/竞争场景）。
					cfg := minimax.Config{McodePath: exe.Path, Timeout: 180 * time.Second, WorkDir: dir,
						EvalModel: exe.EvalModel, Model: exe.Model,
						ReasoningEffort: exe.ReasoningEffort, EvalReasoningEffort: exe.EvalReasoningEffort}
					if wslHome != "" {
						cfg.WSLDistro = exe.Distro
						cfg.WSLHome = wslHome
					}
					if err := registerAdapter(profileID,
						strings.Join([]string{exe.Path, dir, exe.Distro, wslHome, exe.Model, exe.EvalModel, exe.ReasoningEffort, exe.EvalReasoningEffort}, "\x1f"),
						func() error { return supervisor.RegisterFor(profileID, minimax.New(cfg)) }); err != nil {
						logger.Warn("minimax adapter register failed", "profile", profileID, "err", err)
						continue
					}
					seats = append(seats, room.AgentSeat{
						ParticipantID: personalagent.ParticipantIDOf("minimax", exe.BotIDOf()),
						Profile:       agent.Profile{ProfileID: profileID, Adapter: "minimax", DisplayName: "MiniMax", Channel: channel},
					})
				case "zcode":
					// 0.3.0 Agent 兼容性扩充首员：第四个真实适配器（zcode -p stream-json
					// --mode yolo + --resume 恢复；提示词经 sh $(cat) 走 stdin——-p 只认
					// argv 同 kimi 面；模型覆盖走 provider 配置 overlay，无 --model flag）。
					// 桌面渠道（exe.Bundle 非空）：ELECTRON_RUN_AS_NODE 驱动缓存 bundle
					// 副本（无感适配 2026-09-23，见 zcode 适配器包注释）。
					cfg := zcodeConfigFor(exe, dir, wslHome, zcodeCacheRoot, zcodeSessionDB, zcodeStandaloneDir)
					if err := registerAdapter(profileID,
						strings.Join([]string{exe.Path, exe.Bundle, dir, exe.Distro, wslHome, exe.Model, exe.EvalModel, cfg.SessionDB, cfg.StandaloneDir}, "\x1f"),
						func() error { return supervisor.RegisterFor(profileID, zcode.New(cfg)) }); err != nil {
						logger.Warn("zcode adapter register failed", "profile", profileID, "err", err)
						continue
					}
					seats = append(seats, room.AgentSeat{
						ParticipantID: personalagent.ParticipantIDOf("zcode", exe.BotIDOf()),
						Profile:       agent.Profile{ProfileID: profileID, Adapter: "zcode", DisplayName: "ZCode", Channel: channel},
					})
				case "claude":
					// 0.4.0 Agent 兼容性扩充：第五个真实适配器（claude -p stream-json
					// --verbose（实证必需）+ --resume 恢复 + --dangerously-skip-permissions
					// YOLO 等价；提示词走 stdin 一等通道——无 argv 上限；模型覆盖原生
					// --model flag；无 --cwd——工作目录经 Execer dir 传递）。
					cfg := claude.Config{ClaudePath: exe.Path, Timeout: 180 * time.Second, WorkDir: dir,
						EvalModel: exe.EvalModel, Model: exe.Model,
						ReasoningEffort: exe.ReasoningEffort, EvalReasoningEffort: exe.EvalReasoningEffort}
					if wslHome != "" {
						cfg.WSLDistro = exe.Distro
						cfg.WSLHome = wslHome
					}
					if err := registerAdapter(profileID,
						strings.Join([]string{exe.Path, dir, exe.Distro, wslHome, exe.Model, exe.EvalModel, exe.ReasoningEffort, exe.EvalReasoningEffort}, "\x1f"),
						func() error { return supervisor.RegisterFor(profileID, claude.New(cfg)) }); err != nil {
						logger.Warn("claude adapter register failed", "profile", profileID, "err", err)
						continue
					}
					seats = append(seats, room.AgentSeat{
						ParticipantID: personalagent.ParticipantIDOf("claude", exe.BotIDOf()),
						Profile:       agent.Profile{ProfileID: profileID, Adapter: "claude", DisplayName: "Claude", Channel: channel},
					})
				}
			}
			return seats
		}
		engine := room.NewEngine(room.EngineConfig{
			Store:    store,
			Reader:   store,
			Agents:   supervisor,
			Seats:    syncSeats(),
			Budget:   budgetLimits,
			Receipts: store,
			Claims:   store,
			// OQ-A 主动开口静默期：零值即禁用（scheduleProactive 直接返回）——
			// v1.36 曾漏配此处，主动波从未排上（dogfood 实证），勿再省略。
			ProactiveSilence: 5 * time.Minute,
			AttachExcerpt:    attachExcerpt,
			AgentAttachments: attachStore,
			Docs:             docSvc, // RFC-0014 §2.7：doc_ops 引擎代写面（actor 记为该 bot）
			Sheets:           docSvc, // RFC-0017 §4.3：sheet_ops 引擎代写面（同一 doc.Service）
			// §2.7 读面①：文档摘录注入（8k runes 有界 + DLP 秘密形状剔除——附件摘录同纪律）。
			DocExcerpt: func(docID string) string {
				state, err := docSvc.GetDoc(ctx, docID)
				if err != nil {
					return "（文档 " + docID + " 不存在或已删除）"
				}
				return doc.RenderExcerpt(state, doc.ExcerptRunes, agent.RedactSecrets)
			},
			// OQ-B 设置族活读面：每次 run 拉起时读当前设置（变更无须重启引擎）
			RunTimeoutFunc: settingsStore.RunTimeout,
			// 附录 K：发言资格闸活读（settings → 引擎配置映射；变更对下一波生效）
			SpeakGateFunc: func() room.SpeakGateSettings {
				doc := settingsStore.Snapshot()
				return room.SpeakGateSettings{
					Enabled:         !doc.SpeakGateOff,
					Threshold:       doc.SpeakGateThresh,
					CooldownPenalty: doc.SpeakGateCooldown,
				}
			},
			// M4-3：ROP 门（reply_or_pass_mode）+ 路径指标（A/B 测量面，JSONL 落盘）
			ReplyOrPassEnabled: settingsStore.ReplyOrPassEnabled,
			OnPathMetric:       pathMetricSink(opts.DataDir),
			OnDraft:            httpapi.DraftConsumer(hub),
			OnWaveSkip:         httpapi.WaveSkipConsumer(hub),
			OnSeatStatus:       httpapi.SeatStatusConsumer(hub),
			Logger:             logger,
			Clock:              clock,
			Now:                time.Now,
			NewID:              newID,
			Tenant:             "ten_local",
		})
		enginePtr.Store(engine)
		supervisor.SetExecutionStatusSink(executionStatusSink(opts.DataDir, httpapi.DraftConsumer(hub), httpapi.SeatStatusConsumer(hub)))
		engine.RecoverClaims() // 崩溃窗口重驱动（二轮审校 #9）
		engine.RecoverRuns()   // M4-1：running 态无活进程 → run.unknown（结果未知，不自动重跑）
		go func() {
			ticker := time.NewTicker(10 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					engine.SetSeats(syncSeats())
				}
			}
		}()
		dispatcher := outbox.NewDispatcher(store, []outbox.Consumer{
			httpapi.HubConsumer(hub),
			engine,
		}, 20*time.Millisecond).WithLogger(logger)
		dispatcher.Run(ctx)
	}()

	var srv *http.Server
	var serveErr = make(chan error, 1)
	if ln != nil {
		// 复审 #20：读取期限——慢速滴灌 body 不得无限占用连接；SSE 无 body GET 不受影响。
		srv = &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       65 * time.Second,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serveErr <- err
			}
		}()
	}

	srvAddr := ""
	if ln != nil {
		srvAddr = ln.Addr().String()
		logger.Info("mosaic-server listening", "addr", srvAddr)
	}
	if opts.Dev {
		logger.Info("开发者模式已启用", "debug日志", "已放开", "调试端点", "/v1/debug/rooms/{room_id}/state|events", "UI面板", "已注入")
	}

	server := &Server{
		addr:    srvAddr,
		handler: mux,
		shutdown: func() {
			if srv != nil {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = srv.Shutdown(shutdownCtx)
			}
			// 引擎先于 supervisor 关停：在途轮取消 → 适配器经 ctx 击杀子进程组（防孤儿）。
			if engine := enginePtr.Load(); engine != nil {
				engine.Close()
				time.Sleep(200 * time.Millisecond)
			}
			supervisor.Shutdown()
		},
		storeClose: func() { _ = store.Close() },
	}

	go func() {
		// TCP 形态：进程内形态由调用方显式 Shutdown。
		select {
		case <-ctx.Done():
			server.Shutdown(context.Background())
		case err := <-serveErr:
			if err != nil {
				logger.Error("server error", "err", err)
				server.Shutdown(context.Background())
			}
		}
	}()
	return server, nil
}

// loadOrCreateOwnerToken 读写端凭据：存在即复用（重启不变，会话连续），否则生成
// 32 字节随机 hex 并以 0600 落盘（数据目录已 owner-only；同用户本机进程等效 owner，
// token 的对手面是跨源/rebinding 页面，不是本机进程）。
func loadOrCreateOwnerToken(path string) (string, error) {
	if raw, err := os.ReadFile(path); err == nil {
		if tok := strings.TrimSpace(string(raw)); tok != "" {
			return tok, nil
		}
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate: %w", err)
	}
	tok := hex.EncodeToString(b[:])
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("persist: %w", err)
	}
	return tok, nil
}

// countRooms 房间数（诊断面数据统计；ListRooms 是既有读路径）。
func countRooms(store *sqlite.Store) (int, error) {
	rooms, err := store.ListRooms(context.Background())
	if err != nil {
		return 0, err
	}
	return len(rooms), nil
}

// roomTaskLookup mission.SourceLookup 的房间域适配（ADR-0024 / 0.6.1）：
// EventReader 分页读全量事件 → room.TasksOf 纯函数重建任务清单 → 存在性。
type roomTaskLookup struct{ reader room.EventReader }

func (l roomTaskLookup) RoomTaskExists(ctx context.Context, roomID, taskID string) (bool, error) {
	// 跨页累积全量有序历史后统一重建（审校 P2#3）：TasksOf 是因果序单遍
	// 重建——参与者索引（@指派解析）与既有申报状态都可能在前页，逐页
	// 重建会把真实任务判不存在/派生错 ID。
	var all []room.StoredEvent
	cursor := ""
	for {
		events, next, err := l.reader.EventsAfter(ctx, roomID, cursor, 500)
		if err != nil {
			return false, err
		}
		all = append(all, events...)
		if next == "" {
			break
		}
		cursor = next
	}
	for _, t := range room.TasksOf(all) {
		if t.TaskID == taskID {
			return true, nil
		}
	}
	return false, nil
}

// runMissionsAdapter missionrun.Missions 的 Mission 域适配（ADR-0028）。
// runCheckpointSaver Run 终态自动落盘适配（0.7.4 / ADR-0041 §3——现行
// 契约版本单读；best-effort 由 run 域保证）。
type runCheckpointSaver struct {
	svc      *checkpoint.Service
	missions *mission.Service
}

func (a runCheckpointSaver) SaveTerminal(ctx context.Context, runID, missionID, summary string) error {
	version := 1
	if m, ok, err := a.missions.Get(ctx, missionID); err == nil && ok {
		version = m.ContractVersion
	}
	_, err := a.svc.Create(ctx, checkpoint.CreateCmd{
		RunID: runID, MissionID: missionID, MissionVersion: version,
		ProgressSummary: summary,
		Source:          "system",
	})
	return err
}

type runMissionsAdapter struct{ svc *mission.Service }

func (a runMissionsAdapter) ListReady(ctx context.Context) ([]missionrun.MissionRef, error) {
	list, err := a.svc.ListMissions(ctx)
	if err != nil {
		return nil, err
	}
	var out []missionrun.MissionRef
	for _, m := range list {
		if m.Status != mission.StatusReady {
			continue
		}
		// 0.6.13 审校 #8：预算/owner/slot 意图不在枚举快照里传——启动前经
		// RefOf 权威复核（枚举到启动之间修订收紧/放宽不再被旧值覆盖）。
		out = append(out, missionrun.MissionRef{MissionID: m.MissionID, OwnerAgentID: m.OwnerAgentID})
	}
	return out, nil
}

// RefOf 单任务权威快照（0.6.13 审校 #8）：owner / slot 派发意图 / 预算自
// 现行契约全文取（摘要不含 budget/意图）——手动与自动入口同一权威面。
func (a runMissionsAdapter) RefOf(ctx context.Context, missionID string) (missionrun.MissionRef, bool, error) {
	full, ok, err := a.svc.Get(ctx, missionID)
	if err != nil || !ok {
		return missionrun.MissionRef{}, ok, err
	}
	return missionrun.MissionRef{
		MissionID:        full.MissionID,
		OwnerAgentID:     full.OwnerAgentID,
		SlotInstanceID:   full.SlotInstanceID,
		WallClockSeconds: full.Budget.MaxWallClockSeconds,
		MaxRuns:          full.Budget.MaxRuns,
	}, true, nil
}

func (a runMissionsAdapter) SetRunning(ctx context.Context, missionID string) (bool, error) {
	return a.svc.MarkRunning(ctx, missionID)
}

func (a runMissionsAdapter) SetReadyFromRunning(ctx context.Context, missionID, reason string) error {
	return a.svc.MarkReadyFromRunning(ctx, missionID, reason)
}

// StatusOf 恢复分派用（0.6.6 / ADR-0029 决策 4）：按停止意图定 Run 处置。
func (a runMissionsAdapter) StatusOf(ctx context.Context, missionID string) (string, bool, error) {
	m, ok, err := a.svc.Get(ctx, missionID)
	if err != nil || !ok {
		return "", ok, err
	}
	return m.Status, true, nil
}

// FinishCanceling 重启时停止意图兑现收尾（canceling → canceled；幂等）。
func (a runMissionsAdapter) FinishCanceling(ctx context.Context, missionID, reason string) error {
	_, err := a.svc.FinishCancel(ctx, missionID, reason)
	return err
}

// SetWaiting running → waiting(reason)（0.6.7 / ADR-0030：恢复分派结果不可判定
// ——出调度列直至处置）。
func (a runMissionsAdapter) SetWaiting(ctx context.Context, missionID, reason string) error {
	_, err := a.svc.MarkWaiting(ctx, missionID, reason)
	return err
}

// ClearWaiting waiting → ready|draft（处置后回调度列，完备性重判）。
func (a runMissionsAdapter) ClearWaiting(ctx context.Context, missionID string) error {
	_, err := a.svc.ClearWaiting(ctx, missionID)
	return err
}

// ListCanceling 枚举滞留 canceling 的 Mission（0.6.6 审校 P2：恢复面收尾
// 兜底——"Run 已终态、控制面收尾未兑现"不经未终态 Run 扫描可见）。
func (a runMissionsAdapter) ListCanceling(ctx context.Context) ([]missionrun.MissionRef, error) {
	list, err := a.svc.ListByStatus(ctx, mission.StatusCanceling)
	if err != nil {
		return nil, err
	}
	out := make([]missionrun.MissionRef, 0, len(list))
	for _, m := range list {
		out = append(out, missionrun.MissionRef{MissionID: m.MissionID, OwnerAgentID: m.OwnerAgentID})
	}
	return out, nil
}

// runBindingsAdapter missionrun.Bindings 的职责域适配：owner 的 active
// Binding 解析（slot.Service 单源）。
type runBindingsAdapter struct{ slots *slot.Service }

func (a runBindingsAdapter) ActiveOf(ctx context.Context, agentID string) (missionrun.BindingFacts, bool, error) {
	instances, err := a.slots.ListInstances(ctx)
	if err != nil {
		return missionrun.BindingFacts{}, false, err
	}
	for _, inst := range instances {
		bindings, err := a.slots.ListBindings(ctx, inst.SlotInstanceID)
		if err != nil {
			continue
		}
		for _, b := range bindings {
			if b.AgentID == agentID && b.Status == slot.BindingActive {
				return missionrun.BindingFacts{
					BindingID:  b.BindingID,
					AgentID:    b.AgentID,
					RuntimeID:  "", // 0.6.5：Runtime 候选由 Runtimes 端口解析（单 Agent 首个 ready）
					SlotSpecID: inst.SlotSpecID,
				}, true, nil
			}
		}
	}
	return missionrun.BindingFacts{}, false, nil
}

// ActiveOfInstance 按职责实例解析 active 任职（0.6.13 审校 #1：slot 意图
// 任务的执行装配固定决策时的实例/任职——同人双任职不串用）。
func (a runBindingsAdapter) ActiveOfInstance(ctx context.Context, instanceID string) (missionrun.BindingFacts, bool, error) {
	bindings, err := a.slots.ListBindings(ctx, instanceID)
	if err != nil {
		return missionrun.BindingFacts{}, false, err
	}
	for _, b := range bindings {
		if b.Status != slot.BindingActive {
			continue
		}
		specID := ""
		if inst, ok, ierr := a.slots.GetInstance(ctx, instanceID); ierr == nil && ok {
			specID = inst.SlotSpecID
		}
		return missionrun.BindingFacts{
			BindingID: b.BindingID, AgentID: b.AgentID,
			RuntimeID: "", SlotSpecID: specID,
		}, true, nil
	}
	return missionrun.BindingFacts{}, false, nil
}

// runRuntimesAdapter missionrun.Runtimes 适配：ready 首个且无活跃租约。
type runRuntimesAdapter struct{ runtimes *mosaicruntime.Service }

func (a runRuntimesAdapter) FirstReady(ctx context.Context) (missionrun.RuntimeRef, bool, error) {
	list, err := a.runtimes.ListRuntimes(ctx)
	if err != nil {
		return missionrun.RuntimeRef{}, false, err
	}
	leases, err := a.runtimes.ListLeases(ctx, mosaicruntime.LeaseStateActive, "")
	if err != nil {
		return missionrun.RuntimeRef{}, false, err
	}
	busyRuntime := map[string]bool{}
	busyWorkspace := map[string]bool{} // 规范工作区身份（#8——冲突候选不挡后续）
	envs, _ := a.runtimes.ListEnvironments(ctx)
	envKey := map[string]string{}
	for _, e := range envs {
		envKey[e.EnvironmentID] = e.WorkspaceKey
	}
	for _, l := range leases {
		busyRuntime[l.RuntimeID] = true
		if key := envKey[l.EnvironmentID]; key != "" {
			busyWorkspace[key] = true
		}
	}
	for _, rt := range list {
		if rt.State != mosaicruntime.StateReady || busyRuntime[rt.RuntimeID] {
			continue
		}
		// #8：工作区被活跃租约占用（跨运行时）的候选也排除——后续候选可用
		if key := envKey[rt.EnvironmentID]; key != "" && busyWorkspace[key] {
			continue
		}
		return missionrun.RuntimeRef{RuntimeID: rt.RuntimeID, EnvironmentID: rt.EnvironmentID}, true, nil
	}
	return missionrun.RuntimeRef{}, false, nil
}

// runLeasesAdapter missionrun.Leases 适配（ADR-0027 服务同源——域间经
// 小端口转发，不直接依赖 runtime 包）。
type runLeasesAdapter struct{ runtimes *mosaicruntime.Service }

func (a runLeasesAdapter) Acquire(ctx context.Context, runtimeID, missionID string, ttl int, limits map[string]int) (missionrun.Lease, error) {
	l, err := a.runtimes.Acquire(ctx, runtimeID, missionID, ttl, limits)
	if err != nil {
		return missionrun.Lease{}, err
	}
	return missionrun.Lease{LeaseID: l.LeaseID, FenceToken: l.FenceToken, Generation: l.Generation, EnvironmentID: l.EnvironmentID}, nil
}

func (a runLeasesAdapter) Release(ctx context.Context, leaseID string) error {
	_, err := a.runtimes.Release(ctx, leaseID)
	return err
}

func (a runLeasesAdapter) CheckFence(ctx context.Context, leaseID, token string) (bool, string, error) {
	return a.runtimes.CheckFence(ctx, leaseID, token)
}

// runManifestsAdapter missionrun.Manifests 适配（ADR-0025 Build 同源）。
type runManifestsAdapter struct{ execctx *execctx.Service }

func (a runManifestsAdapter) Build(ctx context.Context, missionID, bindingID string) (missionrun.Manifest, error) {
	res, err := a.execctx.Build(ctx, missionID, bindingID)
	if err != nil {
		return missionrun.Manifest{}, err
	}
	// #1：层内容块传透（执行输入取存档内容——契约/验收/近期消息/工具清单）
	layers := make([]missionrun.ManifestLayer, 0, len(res.Manifest.Layers))
	for _, l := range res.Manifest.Layers {
		if l.State != execctx.LayerIncluded {
			continue
		}
		content, _ := l.Content.(map[string]any)
		if content == nil {
			// typed struct → map 往返（同 execctx 视图序列化面）
			if b, err := json.Marshal(l.Content); err == nil {
				_ = json.Unmarshal(b, &content)
			}
		}
		layers = append(layers, missionrun.ManifestLayer{Name: l.Name, Content: content})
	}
	return missionrun.Manifest{
		ManifestID: res.Manifest.ManifestID, State: res.Manifest.State,
		ReasonCode: res.Manifest.ReasonCode, Layers: layers,
		// 复审 #10：清单钉住的契约版本随清单传递（建行事务内核对漂移）。
		ContractVersion: res.Manifest.ContractVersion,
		// 四审 #3：装配时授权快照指纹随清单传递（建行事务内与当前授权比对）。
		GrantFingerprint: res.Manifest.GrantFingerprint,
	}, nil
}

// supervisorExecutor missionrun.Executor 适配（v0.2 #2）：按 Agent 身份
// 解析真实 adapter（Profile.Adapter 来自身份域/harness 注册表——不硬编
// echo）；存档清单内容入 Inline（#1）。工作目录由 Runtime 绑定环境决定
// （0.6.3 已绑定）。阻塞至 Result 终值。
type supervisorExecutor struct {
	supervisor *agent.Supervisor
	identity   *personalagent.Service
	harness    *harness.Registry
}

func (e supervisorExecutor) Submit(ctx context.Context, in missionrun.ExecutionInput) (string, error) {
	// #2：解析 Agent 身份 → adapter 名 + executable ref（真实 CLI 面）
	adapterName := "echo"
	if e.identity != nil {
		if ag, ok, _ := e.identity.AgentByID(ctx, in.AgentID); ok && ag.Adapter != "" {
			adapterName = ag.Adapter
		}
	}
	// harness 注册表有该 adapter 家族的可执行程序 → 用真名（echo 兜底——
	// 测试装配无 harness 时仍可执行）
	if e.harness != nil {
		for _, exe := range e.harness.EnabledList() {
			if exe.Adapter == adapterName && exe.AgentID != "" {
				// 真实 adapter：按 executable ref 寻址
				adapterName = exe.Adapter
				break
			}
		}
	}
	// instruction（0.6.6）：目标即执行指令——执行面（如 slowrun 受控桩按
	// "SLEEP <秒>" 标记控制时长）与真实 CLI 均可消费；契约正文已在 Inline。
	if obj, _ := in.Inline["objective"].(string); obj != "" {
		in.Inline["instruction"] = obj
	}
	profile := agent.Profile{
		ProfileID: in.AgentID, Adapter: adapterName, DisplayName: in.AgentID,
	}
	h, err := e.supervisor.Submit(ctx, profile, agent.Task{
		TaskID: "mrun:" + in.RunID, Kind: agent.KindGenerate,
		ParticipantID: in.AgentID, RoomID: "mrun:" + in.RunID, // 七审既有 P1：会话按 Run 隔离（撤权重装配后不复用旧线程——旧线程携带已撤销上下文；任务连续性由 Inline 每次全量重递）
		Purpose: agent.PurposeMission, AttemptID: in.AttemptID,
		Deadline: in.HardDeadline, BudgetSource: in.BudgetSource,
		Context: agent.Context{Inline: in.Inline},
		// 八审 #2：交付时点复核经 supervisor——**Boot 完成后**、任务送入
		// Session.Run 之前（Boot 期间撤权的窗口在此收口；失败即阻止交付）。
		PreRun: in.PreDeliver,
	})
	if err != nil {
		return "", err
	}
	res, err := h.Result()
	if errors.Is(err, agent.ErrExecutionLate) || errors.Is(err, agent.ErrCancelUnconfirmed) {
		if confirmed, ok := h.(agent.ExecutionConfirmationHandle); ok {
			res, err = confirmed.ConfirmedResult()
			if errors.Is(err, agent.ErrCancelUnconfirmed) {
				return "", missionrun.ErrExecutionUnconfirmed
			}
			body, _ := res.Data["body"].(string)
			if err == nil {
				return body, missionrun.ErrExecutionStopped
			}
			return "", fmt.Errorf("%w: %v", missionrun.ErrExecutionStopped, err)
		}
		return "", missionrun.ErrExecutionUnconfirmed
	}
	if err != nil {
		return "", err
	}
	body, _ := res.Data["body"].(string)
	return body, nil
}

// deliveryMissionsAdapter delivery.Missions 只读适配（ADR-0031）。
type deliveryMissionsAdapter struct{ svc *mission.Service }

func (a deliveryMissionsAdapter) MissionFacts(ctx context.Context, missionID string) (delivery.MissionFacts, bool, error) {
	m, ok, err := a.svc.Get(ctx, missionID)
	if err != nil || !ok {
		return delivery.MissionFacts{}, ok, err
	}
	return delivery.MissionFacts{MissionID: m.MissionID, ContractVersion: m.ContractVersion, Status: m.Status}, true, nil
}

// reviewRunsAdapter review.Runs 适配（送验前置未决复核——0.6.9 审校 #2）。
type reviewRunsAdapter struct{ svc *missionrun.Service }

func (a reviewRunsAdapter) Unsettled(ctx context.Context, missionID string) (int, int, error) {
	return a.svc.Unsettled(ctx, missionID)
}

// deliveryPackagesAdapter review.Packages 适配（真 delivery 服务只读——送验
// 必需项检查的包事实源）。
type deliveryPackagesAdapter struct{ svc *delivery.Service }

func (a deliveryPackagesAdapter) PackageFacts(ctx context.Context, id string) (review.PackageFacts, bool, error) {
	p, ok, err := a.svc.Get(ctx, id)
	if err != nil || !ok {
		return review.PackageFacts{}, ok, err
	}
	mapping := make([]review.MappingEntry, 0, len(p.AcceptanceMapping))
	for _, e := range p.AcceptanceMapping {
		mapping = append(mapping, review.MappingEntry{Criterion: e.Criterion, Evidence: e.Evidence})
	}
	return review.PackageFacts{PackageID: p.PackageID, MissionID: p.MissionID, ContractVersion: p.ContractVersion,
		ArtifactRefs: p.ArtifactRefs, AcceptanceMapping: mapping}, true, nil
}

// deliveryRunsAdapter delivery.Runs 只读适配（回执由 SQLite 存储随包同事务落
// Run 流——0.6.8 审校 #2）。
type deliveryRunsAdapter struct{ svc *missionrun.Service }

func (a deliveryRunsAdapter) RunFacts(ctx context.Context, runID string) (delivery.RunFacts, bool, error) {
	r, ok, err := a.svc.GetRun(ctx, runID)
	if err != nil || !ok {
		return delivery.RunFacts{}, ok, err
	}
	return delivery.RunFacts{RunID: r.RunID, MissionID: r.MissionID, Attempt: r.Attempt, Generation: r.Generation,
		State: r.State, Resolution: r.Resolution}, true, nil
}

// missionStateLookup runtime.Missions 的 Mission 域适配（ADR-0027）。
type missionStateLookup struct{ svc *mission.Service }

func (l missionStateLookup) MissionState(ctx context.Context, missionID string) (string, bool, error) {
	m, ok, err := l.svc.Get(ctx, missionID)
	if err != nil || !ok {
		return "", ok, err
	}
	return m.Status, true, nil
}

// harnessDiscoveryOf runtime.DiscoverySource 的 harness 适配（ADR-0026 /
// 0.6.3）：注册表全量镜像（Enabled 是座位面关注，运行时记录全部发现）。
func harnessDiscoveryOf(registry *harness.Registry) mosaicruntime.DiscoverySource {
	return func(_ context.Context) ([]mosaicruntime.DiscoveredEntry, error) {
		exes := registry.List()
		out := make([]mosaicruntime.DiscoveredEntry, 0, len(exes))
		for _, e := range exes {
			out = append(out, mosaicruntime.DiscoveredEntry{
				Adapter: e.Adapter, Host: string(e.Runtime), Distro: e.Distro,
				Path: e.Path, Channel: e.Channel, Version: e.Version, Login: e.Login,
			})
		}
		return out, nil
	}
}

// harnessProber runtime.Prober 的 harness 适配：按 (adapter,host,distro,path)
// 定位登记行 → Reprobe（只读不回写）。成功 = 登记行在且版本探测非空；文件
// 消失 Reprobe 返回 ok=false → executable_gone。
type harnessProber struct {
	registry *harness.Registry
	runner   harness.Runner
}

func (a harnessProber) Probe(ctx context.Context, target mosaicruntime.ProbeTarget) (mosaicruntime.ProbeResult, error) {
	for _, e := range a.registry.List() {
		if e.Adapter != target.Adapter || string(e.Runtime) != target.Host ||
			e.Distro != target.Distro || e.Path != target.Path {
			continue
		}
		fresh, ok, err := a.registry.Reprobe(ctx, a.runner, e.ID)
		if err != nil {
			return mosaicruntime.ProbeResult{}, err
		}
		if !ok {
			return mosaicruntime.ProbeResult{OK: false, Login: "unknown", Note: "executable_gone"}, nil
		}
		if fresh.Version == "" {
			return mosaicruntime.ProbeResult{OK: false, Login: fresh.Login, Note: "version_probe_failed"}, nil
		}
		return mosaicruntime.ProbeResult{OK: true, Version: fresh.Version, Login: fresh.Login}, nil
	}
	return mosaicruntime.ProbeResult{OK: false, Login: "unknown", Note: "registry_entry_missing"}, nil
}

// osDirFS runtime.FS 的 os 适配（工作区目录确保）。
type osDirFS struct{}

func (osDirFS) EnsureDir(dir string) error { return os.MkdirAll(dir, 0o755) }

// bindingFactsAdapter execctx.Bindings 的职责域适配（ADR-0025 / 0.6.2）：
// 任职 → 实例（模板谱系）→ 钉住版本（SlotSpecVersion）的模板版本行——
// 职责层内容以任职钉版为准，不随模板最新版漂移。
type bindingFactsAdapter struct{ slots *slot.Service }

func (a bindingFactsAdapter) Facts(ctx context.Context, bindingID string) (execctx.BindingFacts, bool, error) {
	b, ok, err := a.slots.GetBinding(ctx, bindingID)
	if err != nil || !ok {
		return execctx.BindingFacts{}, false, err
	}
	inst, ok, err := a.slots.GetInstance(ctx, b.SlotInstanceID)
	if err != nil || !ok {
		return execctx.BindingFacts{}, false, err
	}
	versions, ok, err := a.slots.Versions(ctx, inst.SlotInstance.SlotSpecID)
	if err != nil || !ok {
		return execctx.BindingFacts{}, false, err
	}
	for _, spec := range versions {
		if spec.Version == b.SlotSpecVersion {
			return execctx.BindingFacts{Binding: b, Spec: spec}, true, nil
		}
	}
	return execctx.BindingFacts{}, false, nil
}

// execRoomEvents execctx.RoomReader 的房间域适配（ADR-0025 / 0.6.2）：
// EventReader 跨页累积全量有序事件（ADR-0024 P2#3 同型）→ 信封映射
// RoomEvent。可见性原样透传——授权过滤先于排序计数是 execctx 域内
// 不变量（域 UT 钉住），适配器预滤会让不变量失去测试钉子。
type execRoomEvents struct{ reader room.EventReader }

func (a execRoomEvents) RoomEvents(ctx context.Context, roomID string) ([]execctx.RoomEvent, error) {
	var all []room.StoredEvent
	cursor := ""
	for {
		events, next, err := a.reader.EventsAfter(ctx, roomID, cursor, 500)
		if err != nil {
			return nil, err
		}
		all = append(all, events...)
		if next == "" {
			break
		}
		cursor = next
	}
	out := make([]execctx.RoomEvent, 0, len(all))
	for _, e := range all {
		evt := execctx.RoomEvent{
			Seq: e.Envelope.Seq, EventID: e.Envelope.EventID, OccurredAt: e.Envelope.OccurredAt,
			Type: e.Envelope.Type, Visibility: e.Envelope.Visibility.Kind,
			ParticipantID: e.Envelope.Actor.ParticipantID, ActorKind: e.Envelope.Actor.Kind,
		}
		if e.Envelope.Type == protocol.EventMessagePosted {
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.Unmarshal(e.Envelope.Payload, &payload)
			evt.Body = payload.Body
		}
		out = append(out, evt)
	}
	return out, nil
}

// missionAgentLookup mission.AgentLookup 的身份域适配（owner 存在性 + 生命周期
// 状态——0.6.12 交接承接人须 active）。
type missionAgentLookup struct{ svc *personalagent.Service }

func (l missionAgentLookup) AgentExists(ctx context.Context, agentID string) (bool, error) {
	_, ok, err := l.svc.AgentByID(ctx, agentID)
	if err != nil {
		return false, err
	}
	return ok, nil
}

// AgentStatus 身份生命周期状态（ADR-0035：offer / accept 两点复核承接人 active）。
func (l missionAgentLookup) AgentStatus(ctx context.Context, agentID string) (string, bool, error) {
	a, ok, err := l.svc.AgentByID(ctx, agentID)
	if err != nil || !ok {
		return "", ok, err
	}
	return a.Status, true, nil
}

// missionLister 承诺门所需的最小 mission 读面（Store 直查——装配期无服务环依赖：
// 身份服务先于 mission 服务构造，承诺门不能反向持 mission.Service）。
type missionLister interface {
	ListMissions(ctx context.Context) ([]mission.Summary, error)
}

// dispatchSlotLookups dispatch.SlotLookups 的职责域适配（0.6.13 / ADR-0036 §2，
// RFC-0018 §4.5：scope → SlotInstance → active Binding → AgentID）。store 直查
// （实例/任职为存储事实；dispatch 不 import slot——依赖方向同 Agents/Sources）。
type dispatchSlotLookups struct{ store slotReader }

type slotReader interface {
	InstanceByID(ctx context.Context, instanceID string) (slot.SlotInstance, bool, error)
	ListInstances(ctx context.Context) ([]slot.SlotInstance, error)
	ListBindings(ctx context.Context, instanceID string) ([]slot.Binding, error)
	SpecByVersion(ctx context.Context, slotSpecID string, version int) (slot.SlotSpec, bool, error)
	GrantByAgent(ctx context.Context, agentID string) (slot.AgentGrant, bool, error)
}

func (l dispatchSlotLookups) SlotInstanceExists(ctx context.Context, instanceID string) (bool, error) {
	_, ok, err := l.store.InstanceByID(ctx, instanceID)
	return ok, err
}

func (l dispatchSlotLookups) SlotInstancesOfSpec(ctx context.Context, specID string) ([]string, error) {
	instances, err := l.store.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, i := range instances {
		if i.SlotSpecID == specID {
			out = append(out, i.SlotInstanceID)
		}
	}
	return out, nil
}

func (l dispatchSlotLookups) ActiveBindingAgent(ctx context.Context, instanceID string) (string, bool, error) {
	bindings, err := l.store.ListBindings(ctx, instanceID)
	if err != nil {
		return "", false, err
	}
	for _, b := range bindings {
		if b.Status == slot.BindingActive {
			return b.AgentID, true, nil
		}
	}
	return "", false, nil // 无 active 任职——不自动激活 ready Binding（§4.5）
}

// GrantAdmission 授权准入（0.6.13 审校 #7）：active 任职钉版职责要求 vs
// 授权档案——slot 准入门单源（EvaluateReadiness 同源纯函数）；任职换人/无
// 任职按准入不满足处理（调用方先经 ActiveBindingAgent 寻址）。查询失败
// 向上传播（预检 blocked / 投递 route_stale，不吞）。
func (l dispatchSlotLookups) GrantAdmission(ctx context.Context, instanceID, agentID string) (bool, []string, error) {
	bindings, err := l.store.ListBindings(ctx, instanceID)
	if err != nil {
		return false, nil, err
	}
	var active *slot.Binding
	for i, b := range bindings {
		if b.Status == slot.BindingActive {
			active = &bindings[i]
			break
		}
	}
	if active == nil || active.AgentID != agentID {
		return false, []string{"active_binding"}, nil
	}
	inst, ok, err := l.store.InstanceByID(ctx, instanceID)
	if err != nil {
		return false, nil, err
	}
	if !ok {
		return false, []string{"slot_instance"}, nil
	}
	spec, ok, err := l.store.SpecByVersion(ctx, inst.SlotSpecID, active.SlotSpecVersion)
	if err != nil {
		return false, nil, err
	}
	if !ok {
		return false, []string{"slot_spec_version"}, nil
	}
	grant, _, err := l.store.GrantByAgent(ctx, agentID)
	if err != nil {
		return false, nil, err
	}
	rep := slot.EvaluateReadiness(spec.SpecContent, grant)
	return rep.Ready, rep.Missing, nil
}

// dispatchMissionsAdapter dispatch.Missions 的生产装配（0.6.13 审校 #3）：
// mission.Service 全量行为 + sqlite 原子续接面（UpdateMissionAtomic——认领/
// 复核/修订/回执同一写事务；mission.Service 不识网关回执，经组合注入）。
type dispatchMissionsAdapter struct {
	*mission.Service
	atomic *sqlite.Store
}

func (a dispatchMissionsAdapter) UpdateMissionAtomic(ctx context.Context, cmd dispatch.UpdateCmd, dg, now, newReceiptID string) (dispatch.Receipt, bool, error) {
	return a.atomic.UpdateMissionAtomic(ctx, cmd, dg, now, newReceiptID)
}

// missionCommitments personalagent.CommitmentChecker 的 Mission 域实装（0.6.12 /
// ADR-0035 §4，AT-03）：非终态 owned Mission = 未处置承诺——draft / ready / running /
// waiting / paused / reviewing / canceling 全计入；accepted / canceled 不计（责任已随
// 裁定/取消了结）；**在途交接仍计入**（owner 未翻转、承接回执未落——§3.3 不变量）。
// unassigned 任务不入任何人清单。0.5.1 预留端口至此首次接生产装配：retire 停留
// retiring 直至清单清空（逐一交接承接或取消）。
type missionCommitments struct{ missions missionLister }

func (c missionCommitments) Outstanding(ctx context.Context, agentID string) ([]string, error) {
	list, err := c.missions.ListMissions(ctx)
	if err != nil {
		return nil, fmt.Errorf("承诺门读取任务: %w", err)
	}
	out := []string{}
	for _, m := range list {
		if m.OwnerAgentID != agentID || m.Status == mission.StatusAccepted || m.Status == mission.StatusCanceled {
			continue
		}
		obj := m.Objective
		if r := []rune(obj); len(r) > 40 {
			obj = string(r[:40]) + "…"
		}
		out = append(out, fmt.Sprintf("%s（%s）%s", m.MissionID, m.Status, obj))
	}
	return out, nil
}

// identityAgentLookup slot.AgentLookup 的身份域适配（任职前置校验：
// Agent 须存在且 active；ADR-0021）。
type identityAgentLookup struct {
	svc *personalagent.Service
}

func (l identityAgentLookup) AgentStatus(ctx context.Context, agentID string) (string, bool, error) {
	a, ok, err := l.svc.AgentByID(ctx, agentID)
	if err != nil || !ok {
		return "", ok, err
	}
	return a.Status, true, nil
}

// bundleOriginTails 来源标记（bundle:<bdl>:<mem>）的尾段记忆 ID 集。
func bundleOriginTails(refs []string) []string {
	var out []string
	for _, r := range refs {
		if strings.HasPrefix(r, "bundle:") {
			if i := strings.LastIndex(r, ":"); i > 0 && i < len(r)-1 {
				out = append(out, r[i+1:])
			}
		}
	}
	return out
}

// handoverRunStopper 换将在途 Run 停止面（0.7.9 审校 #1 / P1）：任务转移只翻
// owner/暂停不停已启动执行——旧执行器仍 running。最小接口（生产接 run.Service；
// app 级 UT 用 fake 注入）。
type handoverRunStopper interface {
	HasUnfinished(ctx context.Context, missionID string) (bool, error)
	SignalStopByMission(ctx context.Context, missionID, cause string) (int, error)
}

// handoverPorts 换将编排端口装配（app 单源——生产装配与 app 级 UT 共用）。
// ReassignMission 闭包**信号先行**（审校 #1）：转移前核未终态 Run 并发停止
// 信号（ADR-0029 PauseMission 同款面）——先信号后翻转的次序保证重跑无空洞：
// 未遂者重复发信号、已遂者首轮已收到，不存在"翻转成功而停止信号永不发出"。
func handoverPorts(missions *mission.Service, runs handoverRunStopper, memSvc *memory.Service) slot.HandoverPorts {
	return slot.HandoverPorts{
		MissionsOfSlot: func(ctx context.Context, si string) ([]slot.HandoverMission, error) {
			ms, err := missions.ListOfSlot(ctx, si)
			if err != nil {
				return nil, err
			}
			out := make([]slot.HandoverMission, 0, len(ms))
			for _, m := range ms {
				out = append(out, handoverMissionOf(m))
			}
			return out, nil
		},
		ReassignMission: func(ctx context.Context, missionID, fromOwner, toOwner string) (string, bool, error) {
			has, err := runs.HasUnfinished(ctx, missionID)
			if err != nil {
				return "", false, fmt.Errorf("app: 换将在途 Run 核验失败: %w", err)
			}
			if has {
				if _, err := runs.SignalStopByMission(ctx, missionID, mission.SlotHandoverCause); err != nil {
					return "", false, fmt.Errorf("app: 换将在途 Run 停止信号失败: %w", err)
				}
			}
			out, ok, err := missions.ReassignForSlot(ctx, missionID, fromOwner, toOwner)
			if err != nil || !ok {
				return "", false, err
			}
			return out.Status, true, nil
		},
		MissionStatusOf: func(ctx context.Context, missionID string) (slot.HandoverMission, bool, error) {
			m, ok, err := missions.Get(ctx, missionID)
			if err != nil || !ok {
				return slot.HandoverMission{}, false, err
			}
			return handoverMissionOf(m), true, nil
		},
		SlotKnowledgeCounts: func(ctx context.Context, scopeID string) (map[string]int, error) {
			return memoryStatusCounts(ctx, memSvc, memory.NSSlot, scopeID)
		},
		AgentPrivateMemoryCount: func(ctx context.Context, agentID string) (int, error) {
			counts, err := memoryStatusCounts(ctx, memSvc, memory.NSAgent, agentID)
			if err != nil {
				return 0, err
			}
			total := 0
			for _, n := range counts {
				total += n
			}
			return total, nil
		},
		// HandoverTransferFactsOfSlot 换将转移事实枚举（持久事件源——逐次
		// 发生逐条含**当时转出人**；四审 P2：跨任期补偿按原始转出人归档；
		// 不依赖任务当前状态/归属）。
		HandoverTransferFactsOfSlot: func(ctx context.Context, slotInstanceID, ownerAgentID string) ([]slot.HandoverTransferFact, error) {
			facts, err := missions.SlotHandoverTransfersOf(ctx, slotInstanceID, ownerAgentID)
			if err != nil {
				return nil, err
			}
			out := make([]slot.HandoverTransferFact, 0, len(facts))
			for _, f := range facts {
				out = append(out, slot.HandoverTransferFact{MissionID: f.MissionID, FromOwner: f.FromOwner})
			}
			return out, nil
		},
	}
}

// handoverMissionOf mission 行 → 换将在办投影（Transferable 按 mission 域
// 单源 HandoverOfferable 标注——slot 域不镜像状态族规则）。
func handoverMissionOf(m mission.Mission) slot.HandoverMission {
	return slot.HandoverMission{
		MissionID: m.MissionID, Objective: m.Objective, OwnerAgentID: m.OwnerAgentID,
		Status: m.Status, PendingOwnerAgentID: m.PendingOwnerAgentID, SlotInstanceID: m.SlotInstanceID,
		Transferable: mission.HandoverOfferable(m.Status),
	}
}

// memoryStatusCounts 命名空间 × scope 的记忆按 status 计数（换将知识清单/
// 排除面单源——List 默认口径只看 active，计数须四态显式聚合；IncludeExpired
// 含过期：知识清单如实反映在位事实）。
func memoryStatusCounts(ctx context.Context, memSvc *memory.Service, ns memory.Namespace, scopeID string) (map[string]int, error) {
	out := map[string]int{}
	for _, st := range []memory.Status{memory.StatusActive, memory.StatusProposed, memory.StatusSuperseded, memory.StatusDeleted} {
		res, err := memSvc.List(ctx, memory.ListFilter{
			Namespace: ns, ScopeID: scopeID, Status: st, Limit: 1, IncludeExpired: true,
		})
		if err != nil {
			return nil, err
		}
		out[string(st)] = res.TotalHits
	}
	return out, nil
}

// agentWorkRoot 解析 agent 工作根（数据目录之外；Options.AgentWork 显式优先，否则
// 用户缓存位 mosaic/agent-work，再退临时目录）。
func agentWorkRoot(opts Options) string {
	if opts.AgentWork != "" {
		return opts.AgentWork
	}
	if cache, err := os.UserCacheDir(); err == nil {
		return filepath.Join(cache, "mosaic", "agent-work")
	}
	return filepath.Join(os.TempDir(), "mosaic-agent-work")
}

// zcodeWiring zcode 适配器的宿主侧路径（任务进程与账号登录任务同一份）：
//   - 托管缓存根（bundle+provider 副本，见 zcode 适配器 ensureDesktopCache）与私有
//     会话库（桌面 PiP 隔离，ZCODE_SESSION_DB_PATH）——与 agent 工作根同级，同在
//     mosaic 缓存位之下，随其清理；
//   - 独立登录档（OAuth 账号 provider 的承载面）——$HOME/.mosaic/zcode-standalone：
//     Mosaic 主目录命名空间，非数据目录，不入备份面。
func zcodeWiring(workRoot string) (cacheRoot, sessionDB, standaloneDir string) {
	base := filepath.Dir(workRoot)
	cacheRoot = filepath.Join(base, "zcode-desktop")
	sessionDB = filepath.Join(base, "zcode-session", "db.sqlite")
	if home, err := os.UserHomeDir(); err == nil {
		standaloneDir = filepath.Join(home, ".mosaic", "zcode-standalone")
	}
	return cacheRoot, sessionDB, standaloneDir
}

// zcodeConfigFor zcode 适配器配置（任务进程与账号登录任务同一份装配）：workDir 为空
// = 不限工作目录（登录任务——内核 login 子命令不依赖座位工作目录）。WSL 面：私有
// 会话库在发行版内（原生面路径是宿主形态，不适用），登录档不接线；native 面配独立
// 登录档（档内无登录态即不生效）。
func zcodeConfigFor(exe harness.Executable, workDir, wslHome, cacheRoot, sessionDB, standaloneDir string) zcode.Config {
	cfg := zcode.Config{ZcodePath: exe.Path, Timeout: 180 * time.Second, WorkDir: workDir,
		EvalModel: exe.EvalModel, Model: exe.Model,
		Bundle: exe.Bundle, CacheRoot: cacheRoot, SessionDB: sessionDB}
	if wslHome != "" {
		cfg.WSLDistro = exe.Distro
		cfg.WSLHome = wslHome
		cfg.SessionDB = path.Join(strings.TrimSuffix(wslHome, "/"), ".mosaic", "zcode-session", "db.sqlite")
		return cfg
	}
	cfg.StandaloneDir = standaloneDir
	return cfg
}

// zcodeAccountLoginBackend zcode 登录任务面到 httpapi 边界的适配（类型转换——
// httpapi 不依赖适配器包）。
type zcodeAccountLoginBackend struct{ svc *zcode.AccountLoginService }

func (b zcodeAccountLoginBackend) AccountLoginStatus(id string) (httpapi.AccountLoginStatus, bool) {
	st, ok := b.svc.Status(id)
	if !ok {
		return httpapi.AccountLoginStatus{}, false
	}
	return httpapi.AccountLoginStatus{Supported: st.Supported, LoggedIn: st.LoggedIn,
		Account: st.Account, Model: st.Model, Providers: st.Providers}, true
}

func (b zcodeAccountLoginBackend) StartAccountLogin(ctx context.Context, id, family string) (bool, error) {
	started, err := b.svc.Start(ctx, id, family)
	if errors.Is(err, zcode.ErrAccountLoginUnsupported) {
		return false, fmt.Errorf("%w：%v", httpapi.ErrAccountLoginUnsupported, err)
	}
	return started, err
}

func (b zcodeAccountLoginBackend) SubscribeAccountLogin(id string) (<-chan httpapi.AccountLoginEvent, func(), bool) {
	events, cancel, ok := b.svc.Subscribe(id)
	if !ok {
		return nil, nil, false
	}
	out := make(chan httpapi.AccountLoginEvent, cap(events))
	go func() {
		defer close(out)
		for ev := range events {
			out <- httpapi.AccountLoginEvent{Kind: ev.Kind, Line: ev.Line, URL: ev.URL,
				Account: ev.Account, Model: ev.Model, Error: ev.Error}
		}
	}()
	return out, cancel, true
}
