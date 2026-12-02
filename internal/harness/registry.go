// Package harness：宿主层可执行程序管理（RFC-0002 双层 Profile 管理的宿主面）。
// 发现（自动扫描 native + WSL）→ 登录态探测 → 摘要登记 → 手动配置共存 → 启用门控。
// 登录态是硬门：未登录的可执行程序不得启用为 agent 座位。
package harness

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Runtime 可执行程序的运行面。
type Runtime string

const (
	RuntimeNative Runtime = "native" // 宿主直接执行
	RuntimeWSL    Runtime = "wsl"    // Windows 宿主经 wsl.exe 在发行版内执行
)

// 登录态。
const (
	LoginLoggedIn  = "logged_in"
	LoginLoggedOut = "logged_out"
	LoginUnknown   = "unknown"
)

// 登记来源。
const (
	SourceAuto   = "auto_scan"
	SourceManual = "manual"
)

// Executable 宿主登记的一个可执行程序（tenant 侧 Profile 从中选取实例化）。
// 同一家族可多实例共存（多安装位置 / 桌面应用 bundled 面），实例间配置与会话独立，
// 以 Channel 区分渠道、Priority 表达家族裁定优先级（负责人 2026-08-31）。
type Executable struct {
	ID      string `json:"id"`
	Adapter string `json:"adapter"` // codex | kimi | zcode
	Runtime string `json:"runtime"` // native | wsl
	Distro  string `json:"distro,omitempty"`
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"` // 二进制摘要（RFC-0002 宿主层登记）
	Login   string `json:"login_state"`      // logged_in | logged_out | unknown
	Source  string `json:"source"`           // auto_scan | manual
	Channel string `json:"channel"`          // cli | app:codex-desktop | app:kimi-work（空值按 cli 处理）
	// Bundle 桌面渠道实例的内嵌 agent bundle 脚本绝对路径（原始路径，非 Mosaic 托管
	// 缓存副本；空 = 纯 CLI 实例）。实证 2026-09-23：ZCode 桌面版经
	// ELECTRON_RUN_AS_NODE=1 ZCode.exe <bundle> 无头驱动。ID 仍按 Path 派生
	// （exeID 不动），旧注册表缺字段 = 空，JSON 兼容。
	Bundle string `json:"bundle,omitempty"`
	// BotID 稳定身份（ADR-0013，M4-4）：首次发现时赋值 = ID（路径派生，祖父化零迁移），
	// 此后 durable——路径变化经消失重绑迁移本字段，座位/会话/事件归属不随路径消亡。
	BotID string `json:"bot_id,omitempty"`
	// AgentID 独立 Agent 身份引用（RFC-0018 / ADR-0017，0.5.0）：身份权威在
	// personalagent 域（SQLite agents/agent_aliases），本字段仅为发现表对身份的
	// 引用，由身份同步幂等回写；旧字段（id/bot_id/…）不变——旧 API 输出保持旧 ID。
	AgentID      string `json:"agent_id,omitempty"`
	Priority     int    `json:"priority"`
	DiscoveredAt string `json:"discovered_at"`
	Enabled      bool   `json:"enabled"`
	// EvalModel 评估任务专用模型（手编维护，跨扫描保留；空 = 与生成同模型）。
	// dogfood 性能治理：评估输出仅几十 token，降档直接降单座评估延迟。
	EvalModel string `json:"eval_model,omitempty"`
	// Model 模型覆盖（手编维护，跨扫描保留；空 = CLI 自身配置默认——尊重用户
	// 在 CLI 侧的既有选择，Mosaic 只在显式覆盖时传参）。v1.48 实证：codex/kimi
	// 为 -m、mcode 为 --model provider/model。
	Model string `json:"model,omitempty"`
	// ReasoningEffort 主思考强度（跨扫描保留；空 = CLI 默认）。Codex/MiniMax/
	// Claude 映射到各自原生参数；Kimi/ZCode 无通用档位，写入时显式拒绝。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// EvalReasoningEffort 内部评估任务专用强度（空 = 沿用 ReasoningEffort）。
	EvalReasoningEffort string `json:"eval_reasoning_effort,omitempty"`
}

// BotIDOf 稳定身份读取（防御面：旧文件未及祖父化时回退 ID 派生）。
func (e Executable) BotIDOf() string {
	if e.BotID != "" {
		return e.BotID
	}
	return e.ID
}

// Registry 域错误。
var (
	// ErrLoginRequired 启用被登录门控拒绝。
	ErrLoginRequired = fmt.Errorf("harness: 未登录，不可启用（先完成 CLI 登录）")
	// ErrNotFound 登记 ID 不存在。
	ErrNotFound = fmt.Errorf("harness: 可执行程序不存在")
	// ErrInvalidEntry 手动登记项校验失败。
	ErrInvalidEntry = fmt.Errorf("harness: 登记项不合法")
)

// Runner 探测命令的执行面（native 直执行；wsl 经 wsl.exe 包装）。UT 用 fake。
type Runner interface {
	LookPath(ctx context.Context, runtime Runtime, distro, binary string) (string, bool)
	Run(ctx context.Context, runtime Runtime, distro string, args []string) (stdout string, exitCode int, err error)
	Home(ctx context.Context, runtime Runtime, distro string) string
	Exists(ctx context.Context, runtime Runtime, distro, path string) bool
	Digest(ctx context.Context, runtime Runtime, distro, path string) (string, error)
	WSLDistros(ctx context.Context) []string
	// Glob 按通配模式展开绝对路径（native 用 filepath.Glob；wsl 用 shell glob）。
	// 版本管理器（nvm/fnm/volta）把 CLI 装在版本化目录——登录 shell 之外唯一可靠的发现方式。
	Glob(ctx context.Context, runtime Runtime, distro, pattern string) []string
	// RunWithDir 在把 binDir 前置到 PATH 后执行（nvm 布局：CLI 是 #!/usr/bin/env node
	// 脚本，其 node 运行时在同目录——探测必须带上）。
	RunWithDir(ctx context.Context, runtime Runtime, distro, binDir string, args []string) (stdout string, exitCode int, err error)
	// RunWithEnv 追加环境变量后执行（env 为 K=V 项）：native 注入 cmd.Env；
	// wsl 前包 env 命令。桌面渠道版本探测用（ZCode.exe 需 ELECTRON_RUN_AS_NODE=1
	// 才以 node 语义执行 bundle 脚本——实证 2026-09-23）。
	RunWithEnv(ctx context.Context, runtime Runtime, distro string, env []string, args []string) (stdout string, exitCode int, err error)
	// RunStream 流式执行（0.4.1 更新过程可视化）：stdout/stderr 逐行经 onLine
	// 管道转发（npm 下载进度、自更新输出实时可见），同时累计合并返回（与 Run
	// 同口径）。onLine 会被两个读取协程调用，实现方自行串行化。
	RunStream(ctx context.Context, runtime Runtime, distro string, args []string, onLine func(line string)) (stdout string, exitCode int, err error)
	// ReadFile 读目标运行面的小文本文件（v1.49：CLI 配置的确定量默认值——模型/
	// 思考强度；native 直读、wsl 经 cat）。ok=false = 不存在/不可读。只用于提取
	// 目标键值，调用方不得回传或记录文件其余内容（配置文件可能含密钥）。
	ReadFile(ctx context.Context, runtime Runtime, distro, path string) (content string, ok bool)
}

// ProbeSpec 单个 adapter 的探测规格（来源：Harness 调研 2026-08-25 实证）。
type ProbeSpec struct {
	Adapter        string
	Binary         string
	VersionArgs    []string
	LoginCmd       []string // 命令式登录探测（codex）
	LoginOKPattern string   // 输出含此串且 exit 0 → logged_in
	CredFile       string   // 凭证文件式探测（kimi）：相对家目录，存在即 logged_in
	// CredFiles 多凭证面探测（zcode：OAuth credentials.json 或 API-key
	// provider_config.json 任一存在即 logged_in——与 CredFile 并列生效，老字段不动）。
	CredFiles []string
	// KnownDirGlobs：常见安装位置（相对家目录的 glob 模式，展开后拼 /binary）。
	// 文件系统事实驱动，不依赖 shell 初始化——nvm/fnm/volta 等版本管理器的唯一可靠发现面。
	KnownDirGlobs []string
	// AppGlobs：桌面应用内 bundled CLI 的发现位置（绝对 glob，仅 native 面展开）。
	// 命中实例带渠道标签，参与家族优先级（PriorityFor）。
	AppGlobs []AppGlob
}

// ScanOptions 扫描选项。
type ScanOptions struct {
	IncludeWSL   bool          // 扫描 WSL 发行版（Windows 宿主自动开启；他处默认关）
	ProbeTimeout time.Duration // 单探测命令超时（默认 5s）
}

// probeTimeout 归一化超时。
func (o ScanOptions) probeTimeout() time.Duration {
	if o.ProbeTimeout <= 0 {
		return 5 * time.Second
	}
	return o.ProbeTimeout
}

// exeID 稳定 ID：adapter@runtime[:distro]:path（同程序重复扫描幂等 upsert）。
func exeID(e Executable) string {
	host := e.Runtime
	if e.Distro != "" {
		host += ":" + e.Distro
	}
	return fmt.Sprintf("%s@%s:%s", e.Adapter, host, e.Path)
}

// probeLogin 探测登录态：命令式优先，其次凭证文件（单面/多面），皆无则 unknown。
func probeLogin(ctx context.Context, r Runner, spec ProbeSpec, runtime Runtime, distro, binDir, path string) string {
	if len(spec.LoginCmd) > 0 && spec.LoginOKPattern != "" {
		ctx, cancel := context.WithTimeout(ctx, ScanOptions{}.probeTimeout())
		defer cancel()
		args := append([]string{path}, spec.LoginCmd...)
		out, code, err := r.RunWithDir(ctx, runtime, distro, binDir, args)
		if err == nil && code == 0 && containsFold(out, spec.LoginOKPattern) {
			return LoginLoggedIn
		}
		if err == nil {
			return LoginLoggedOut
		}
		return LoginUnknown
	}
	if spec.CredFile != "" {
		home := r.Home(ctx, runtime, distro)
		if home != "" && r.Exists(ctx, runtime, distro, home+"/"+spec.CredFile) {
			return LoginLoggedIn
		}
		return LoginLoggedOut
	}
	if len(spec.CredFiles) > 0 {
		home := r.Home(ctx, runtime, distro)
		if home != "" {
			for _, f := range spec.CredFiles {
				if r.Exists(ctx, runtime, distro, home+"/"+f) {
					return LoginLoggedIn
				}
			}
		}
		return LoginLoggedOut
	}
	return LoginUnknown
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || indexOfFold(s, sub) >= 0)
}

func indexOfFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if equalFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// probeExecutable 对已知路径的可执行程序做完整探测（版本/登录/摘要）。
// 探测命令在可执行文件所在目录前置 PATH 的环境下运行（版本管理器布局的 node/CLI 同目录）。
// bundle 非空（桌面渠道内嵌 bundle 实例）时版本探测改为 [path, bundle, VersionArgs...]
// 并注入 ELECTRON_RUN_AS_NODE=1（实证 2026-09-23：Electron 以此以 node 语义执行脚本，
// 输出与 CLI 一致）；登录态探测不受影响（zcode 为家目录凭证文件面）。
func probeExecutable(ctx context.Context, r Runner, spec ProbeSpec, runtime Runtime, distro, path, bundle string) Executable {
	binDir := parentDir(path)
	exe := Executable{
		Adapter:      spec.Adapter,
		Runtime:      string(runtime),
		Distro:       distro,
		Path:         path,
		Bundle:       bundle,
		Login:        probeLogin(ctx, r, spec, runtime, distro, binDir, path),
		DiscoveredAt: time.Now().UTC().Format(time.RFC3339),
	}
	if len(spec.VersionArgs) > 0 {
		vctx, cancel := context.WithTimeout(ctx, ScanOptions{}.probeTimeout())
		defer cancel()
		// 版本事实只认执行成功（exit 0）——非零退出的错误文本（常含数字）
		// 不是版本，两个分支同口径（0.6.3 审校 P2#3：经健康适配器影响 ready）
		if bundle != "" {
// darwin：主二进制探测也会注册主 bundle（Dock 弹第二个 ZCode）——
			// 经内嵌 Helper 二进制探测（desktopbin_darwin.go，2026-10-07 实证）。
			args := append([]string{DesktopHelperInterpreter(path, bundle), bundle}, spec.VersionArgs...)
			if out, code, err := r.RunWithEnv(vctx, runtime, distro, []string{"ELECTRON_RUN_AS_NODE=1"}, args); err == nil && code == 0 {
				exe.Version = sanitizeVersion(firstLine(out))
			}
		} else {
			args := append([]string{path}, spec.VersionArgs...)
			if out, code, err := r.RunWithDir(vctx, runtime, distro, binDir, args); err == nil && code == 0 {
				exe.Version = sanitizeVersion(firstLine(out))
			}
		}
	}
	if d, err := r.Digest(ctx, runtime, distro, path); err == nil {
		exe.Digest = d
	}
	exe.ID = exeID(exe)
	return exe
}

func parentDir(path string) string {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			if i == 0 {
				return "/"
			}
			return path[:i]
		}
	}
	return ""
}

func firstLine(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return trimSpace(s[:i])
		}
	}
	return trimSpace(s)
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\r') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\r' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}

// Registry 持久化登记表（JSON 文件）。
type Registry struct {
	mu    sync.Mutex
	path  string
	exes  []Executable
	notes []string // 最近一次扫描的重绑/清理注记（DrainNotes 消费——装配层日志用）
	// latestCache npm 最新版查询缓存（0.4.1 版本检测；懒初始化，见 update.go）。
	latestCache map[string]cachedLatest
	// updateJobs 更新任务表（0.4.1 过程可视化；键 = 实例 ID，懒初始化）。
	updateJobs map[string]*updateJob
}

// DrainNotes 取走并清空最近一次扫描的身份迁移注记。
func (r *Registry) DrainNotes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.notes
	r.notes = nil
	return out
}

func (r *Registry) noteLocked(format string, args ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, args...))
}

// LoadOrCreate 从 path 装载（不存在则建空表）。装载即祖父化：缺 BotID 的存量
// 条目补 `BotID = ID`（ADR-0013 零迁移——PID 派生式与旧路径派生逐字相等）。
func LoadOrCreate(path string) (*Registry, error) {
	reg := &Registry{path: path}
	raw, err := osReadFile(path)
	if err != nil {
		if osIsNotExist(err) {
			return reg, nil
		}
		return nil, fmt.Errorf("harness: read registry: %w", err)
	}
	var doc struct {
		Executables []Executable `json:"executables"`
	}
	if err := jsonUnmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("harness: parse registry: %w", err)
	}
	reg.exes = doc.Executables
	changed := false
	for i := range reg.exes {
		if reg.exes[i].BotID == "" {
			reg.exes[i].BotID = reg.exes[i].ID
			changed = true
		}
	}
	if changed {
		if err := reg.saveLocked(); err != nil {
			return nil, fmt.Errorf("harness: grandfather bot ids: %w", err)
		}
	}
	return reg, nil
}

// saveLocked 原子落盘（tmp + rename）：半截写的注册表会让下次启动直接失败——
// 崩溃窗口内要么旧表要么新表，绝不留截断 JSON。
func (r *Registry) saveLocked() error {
	raw, err := jsonMarshalIndent(struct {
		Executables []Executable `json:"executables"`
	}{r.exes})
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := osWriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return osRename(tmp, r.path)
}

// sortByPriority 规范排序：(adapter, priority, path)——设置页展示顺序与座位顺序
// 共用同一事实源；家族优先级高者在前，同优先级按路径定序（确定性）。
func sortByPriority(exes []Executable) {
	sort.SliceStable(exes, func(i, j int) bool {
		if exes[i].Adapter != exes[j].Adapter {
			return exes[i].Adapter < exes[j].Adapter
		}
		if exes[i].Priority != exes[j].Priority {
			return exes[i].Priority < exes[j].Priority
		}
		return exes[i].Path < exes[j].Path
	})
}

// List 返回登记快照（副本，按 adapter/优先级/路径排序）。
func (r *Registry) List() []Executable {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Executable, len(r.exes))
	copy(out, r.exes)
	sortByPriority(out)
	return out
}

// ApplyAgentIDs 批量回写 exeID → AgentID（身份域同步的落盘面，ADR-0017：
// 发现表只引用身份权威，不改 bot_id 等旧字段）。返回是否有变更；仅变更时落盘。
// 落盘失败时内存已更新（读面即时正确），磁盘滞后由下次进程重启后的幂等同步追平。
func (r *Registry) ApplyAgentIDs(ids map[string]string) (bool, error) {
	if len(ids) == 0 {
		return false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for i := range r.exes {
		want, ok := ids[r.exes[i].ID]
		if !ok || r.exes[i].AgentID == want {
			continue
		}
		r.exes[i].AgentID = want
		changed = true
	}
	if !changed {
		return false, nil
	}
	if err := r.saveLocked(); err != nil {
		return true, fmt.Errorf("harness: apply agent ids: %w", err)
	}
	return true, nil
}

// upsertLocked 按 ID 合并：auto 刷新探测字段；manual 保留来源与渠道覆盖，但刷新
// 登录/版本/摘要。优先级每次入库重算（PriorityFor），家族裁定调整即刻生效。
func (r *Registry) upsertLocked(exe Executable) {
	if exe.Channel == "" {
		exe.Channel = ChannelCLI
	}
	for i := range r.exes {
		if r.exes[i].ID == exe.ID {
			prev := r.exes[i]
			exe.Enabled = prev.Enabled     // 启用状态跨扫描保留（登录门控在 SetEnabled 把关）
			exe.BotID = prev.BotIDOf()     // 稳定身份跨扫描保留（ADR-0013）
			exe.EvalModel = prev.EvalModel // 手编的评估降档跨扫描保留（扫描不产生该字段）
			exe.Model = prev.Model         // 手编的模型覆盖跨扫描保留（同上）
			exe.ReasoningEffort = prev.ReasoningEffort
			exe.EvalReasoningEffort = prev.EvalReasoningEffort
			if prev.Source == SourceManual {
				exe.Source = SourceManual
				if prev.Channel != "" {
					exe.Channel = prev.Channel // 手动项的渠道覆盖不被扫描冲掉
				}
			}
			exe.Priority = PriorityFor(exe.Adapter, exe.Channel)
			r.exes[i] = exe
			return
		}
	}
	if exe.BotID == "" {
		exe.BotID = exe.ID // 首次发现：身份 = 路径派生 ID（此后 durable）
	}
	exe.Priority = PriorityFor(exe.Adapter, exe.Channel)
	r.exes = append(r.exes, exe)
}

// Scan 自动扫描：native 全部探测规格 + （开启时）各 WSL 发行版。
// 发现顺序：PATH 解析 → 已知安装位置 glob → 桌面应用 bundled 位置（native 面）；
// 同规格枚举全部实例（多实例并存，配置/会话独立——负责人裁定 2026-08-31）。
// 扫描失败的单项跳过（探测命令超时/缺失不是致命错误）。扫描后执行消失重绑
// （ADR-0013：确认消亡的 auto 项在单候选时把稳定身份迁给同族新发现项）。
func (r *Registry) Scan(ctx context.Context, runner Runner, probes []ProbeSpec, opts ScanOptions) error {
	discovered := map[string]bool{}
	scanRuntime := func(runtime Runtime, distro string) {
		home := runner.Home(ctx, runtime, distro)
		for _, spec := range probes {
			for _, exe := range discoverExecutables(ctx, runner, spec, runtime, distro, home) {
				exe.Source = SourceAuto
				r.mu.Lock()
				r.upsertLocked(exe)
				r.mu.Unlock()
				discovered[exe.ID] = true
			}
		}
	}

	scanRuntime(RuntimeNative, "")
	if opts.IncludeWSL {
		for _, distro := range runner.WSLDistros(ctx) {
			scanRuntime(RuntimeWSL, distro)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.rebindVanishedLocked(ctx, runner, discovered)
	r.dedupScopeLocked() // 重绑承接之后：等价重复安装才清理，不与身份迁移抢序
	return r.saveLocked()
}

// dedupScopeLocked 等价重复安装去重（0.4.1 验收反馈："有多个 claude"——WSL 实录
// claude@.local/bin 与 claude@nvm 同版本并存：同 HOME 即同配置同凭证，是同一个
// CLI 的双安装噪声，非独立实例）。去重面刻意收窄（v1.9"多实例不折叠"与 C 轨
// 2026-08-31 裁定的语义保留——见 m44_rebind/registry_multiinstance 测试）：
// 仅当 (adapter, runtime, distro, 渠道类) 相同且**版本相同**且**均未启用**才去重
// （保登记序首个——发现序 = PATH 命中 > KnownDirGlob 序）。版本不同的并存
// （升级过渡/多版本管理）、跨渠道（codex App vs CLI、zcode 桌面 vs CLI）、跨
// 运行面（native vs WSL）、手动登记、已启用项一律不受影响。被去重项删除留注记
// （DrainNotes 消费——装配层日志可见）。
func (r *Registry) dedupScopeLocked() {
	classOf := func(ch string) string {
		if i := strings.IndexByte(ch, ':'); i > 0 {
			return ch[:i]
		}
		return ch
	}
	type key struct{ adapter, runtime, distro, class string }
	// 已见 (scope, 渠道类, 版本) → 首个路径。已启用项计入已见集（启用者在席时，
	// 等价的未启用副本同样是冗余），但自身永不移除。
	firstOf := map[key]map[string]string{}
	for _, e := range r.exes {
		if e.Source != SourceAuto {
			continue
		}
		k := key{e.Adapter, e.Runtime, e.Distro, classOf(e.Channel)}
		vers := firstOf[k]
		if vers == nil {
			vers = map[string]string{}
			firstOf[k] = vers
		}
		if _, dup := vers[e.Version]; !dup {
			vers[e.Version] = e.Path
		}
	}
	keep := r.exes[:0]
	for _, e := range r.exes {
		if e.Source != SourceAuto || e.Enabled {
			keep = append(keep, e) // 手动登记/已启用项永不并入（活座位不静默撤）
			continue
		}
		k := key{e.Adapter, e.Runtime, e.Distro, classOf(e.Channel)}
		first := firstOf[k][e.Version]
		if first == e.Path {
			keep = append(keep, e)
			continue
		}
		r.notes = append(r.notes, fmt.Sprintf(
			"等价重复安装去重：%s 保留 %s，移除 %s（同渠道同版本双安装；版本不同的并存/手动登记不受影响）",
			e.Adapter, first, e.Path))
	}
	r.exes = keep
}

// sanitizeVersion 版本探测输出清洗（0.4.1 验收反馈：Windows 侧 claude.cmd 的
// --version 输出是当前目录路径——损坏的 shim 探测面）。形状不像版本的输出置空：
// 含路径分隔符 / 超长 / 无数字。真版本串（"0.7.0" / "2.1.172 (Claude Code)" /
// "codex-cli 0.153.4"）必含数字且短。
func sanitizeVersion(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 || strings.ContainsAny(s, `/\`) {
		return ""
	}
	for _, r := range s {
		if r >= '0' && r <= '9' {
			return s
		}
	}
	return ""
}

// rebindVanishedLocked 消失重绑（ADR-0013）：本次未发现的 auto 项，
// (1) 先确认消亡——路径不存在且（WSL 项的发行版当前可达；发行版整体下线 =
//
//	"暂时查不到"，保守不判死）；(2) 确认消亡的项被移除（路径回来时按确定性
//	BotID=ID 自然复活同身份）；(3) 移除前若同 adapter 恰有一个本次新发现的
//	auto 候选，迁移稳定身份与用户覆盖（Enabled 仅在新项已登录时迁移——登录
//	硬门不因重绑破例）；多候选歧义不绑，由用户手动选择。手动登记项不参与。
func (r *Registry) rebindVanishedLocked(ctx context.Context, runner Runner, discovered map[string]bool) {
	type goneEntry struct {
		idx int
		exe Executable
	}
	var gone []goneEntry
	for i := range r.exes {
		e := r.exes[i]
		if discovered[e.ID] || e.Source != SourceAuto {
			continue
		}
		if !r.pathGoneLocked(ctx, runner, e) {
			continue
		}
		gone = append(gone, goneEntry{idx: i, exe: e})
	}
	if len(gone) == 0 {
		return
	}
	adopted := map[int]bool{}
	for _, g := range gone {
		cand := -1
		for j := range r.exes {
			if !discovered[r.exes[j].ID] || r.exes[j].Source != SourceAuto || adopted[j] {
				continue
			}
			if r.exes[j].Adapter == g.exe.Adapter {
				if cand >= 0 { // 多候选：歧义，不自动绑
					cand = -1
					break
				}
				cand = j
			}
		}
		if cand >= 0 {
			n := &r.exes[cand]
			n.BotID = g.exe.BotIDOf()
			// 身份引用随 BotID 一并延续（ADR-0017：同一 Agent 的部署位置变化）
			n.AgentID = g.exe.AgentID
			n.Model, n.EvalModel, n.ReasoningEffort = g.exe.Model, g.exe.EvalModel, g.exe.ReasoningEffort
			n.EvalReasoningEffort = g.exe.EvalReasoningEffort
			if g.exe.Enabled && n.Login == LoginLoggedIn {
				n.Enabled = true
			}
			adopted[cand] = true
			r.noteLocked("身份重绑 %s：%s → %s（BotID %s 延续）", g.exe.Adapter, g.exe.Path, n.Path, n.BotID)
		} else {
			r.noteLocked("消亡项移除 %s：%s（无歧义候选或歧义不绑；路径回归时按原身份复活）", g.exe.Adapter, g.exe.Path)
		}
	}
	// 倒序移除消亡项（含已承接身份的旧壳）
	removed := map[int]bool{}
	for _, g := range gone {
		removed[g.idx] = true
	}
	out := r.exes[:0]
	for i, e := range r.exes {
		if !removed[i] {
			out = append(out, e)
		}
	}
	r.exes = out
}

// pathGoneLocked 消亡确认：路径确实不存在。WSL 项在发行版整体不可达时返回
// false（"暂时查不到"≠"确实没了"——重连不误判）。
func (r *Registry) pathGoneLocked(ctx context.Context, runner Runner, e Executable) bool {
	rt := Runtime(e.Runtime)
	if rt == RuntimeWSL {
		reachable := false
		for _, d := range runner.WSLDistros(ctx) {
			if d == e.Distro {
				reachable = true
				break
			}
		}
		if !reachable {
			return false
		}
	}
	return !runner.Exists(ctx, rt, e.Distro, e.Path)
}

// discoverExecutables 单规格枚举全部实例：PATH + 已知目录 glob +（native 面）App 位置；
// 按路径去重，命中即完整探测。渠道：PATH/目录发现为 cli，App 位置带各自渠道标签。
// AppGlob.BundleRel 非空时命中目录须同存 bundle 文件，命中实例记 Executable.Bundle。
func discoverExecutables(ctx context.Context, runner Runner, spec ProbeSpec, runtime Runtime, distro, home string) []Executable {
	var out []Executable
	seen := map[string]bool{}
	add := func(path, channel, bundle string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		exe := probeExecutable(ctx, runner, spec, runtime, distro, path, bundle)
		exe.Channel = channel
		out = append(out, exe)
	}

	if path, ok := runner.LookPath(ctx, runtime, distro, spec.Binary); ok {
		add(path, ChannelCLI, "")
	}
	if home != "" {
		for _, pattern := range spec.KnownDirGlobs {
			for _, dir := range runner.Glob(ctx, runtime, distro, home+"/"+pattern) {
				if candidate, ok := firstExistingBinary(ctx, runner, runtime, distro, dir, spec.Binary); ok {
					add(candidate, ChannelCLI, "")
				}
			}
		}
	}
	if runtime == RuntimeNative {
		// 桌面应用 bundled 面只在宿主原生运行面存在（WSL 发行版内无 Windows 应用）
		for _, ag := range spec.AppGlobs {
			for _, pattern := range ag.Patterns {
				for _, dir := range runner.Glob(ctx, runtime, distro, expandAppPattern(pattern, home)) {
					bundle := ""
					if ag.BundleRel != "" {
						bundle = dir + "/" + ag.BundleRel
						if !runner.Exists(ctx, runtime, distro, bundle) {
							continue // 缺内嵌 bundle 的裸壳目录不算可驱动实例（版本探测必败）
						}
					}
					if candidate, ok := firstExistingBinary(ctx, runner, runtime, distro, dir, spec.Binary); ok {
						add(candidate, ag.Channel, bundle)
					}
				}
			}
		}
	}
	return out
}

// firstExistingBinary 目录内二进制存在性探测：裸名优先，其次 .exe（Windows 应用/安装
// 形态的真实可执行文件；npm 目录的扩展名 shim 维持既有 LookPath 行为不改）。
func firstExistingBinary(ctx context.Context, runner Runner, runtime Runtime, distro, dir, binary string) (string, bool) {
	for _, name := range []string{binary, binary + ".exe"} {
		candidate := dir + "/" + name
		if runner.Exists(ctx, runtime, distro, candidate) {
			return candidate, true
		}
	}
	return "", false
}

// expandAppPattern 展开 App 位置占位：{LOCALAPPDATA} 按宿主家目录推导，{PROGRAMFILES}
// 取 Windows 约定常量（被企业策略改写的情形归手动登记——探测失败不致命）。
func expandAppPattern(pattern, home string) string {
	if strings.Contains(pattern, "{LOCALAPPDATA}") {
		pattern = strings.ReplaceAll(pattern, "{LOCALAPPDATA}", strings.TrimSuffix(home, "/")+"/AppData/Local")
	}
	if strings.Contains(pattern, "{PROGRAMFILES}") {
		pattern = strings.ReplaceAll(pattern, "{PROGRAMFILES}", "C:/Program Files")
	}
	return pattern
}

// AddManual 手动登记（负责人要求 2）：校验必填与已知家族，随后做完整探测。
// entry.Channel 可显式指定实例渠道（App 形态在自动扫描位置未实证前的进入路径），
// 空值按 cli；非法渠道串拒绝。
// Reprobe 按登记 ID 重跑完整探测（版本/登录/摘要），只读不回写注册表
// （0.6.3 / ADR-0026：runtime 域健康检查的探测面——发现权威仍是本注册表）。
// 探测成功判定由调用方做（文件存在且版本非空）；未知 ID ok=false。
func (r *Registry) Reprobe(ctx context.Context, runner Runner, id string) (Executable, bool, error) {
	var entry Executable
	found := false
	for _, e := range r.List() {
		if e.ID == id {
			entry, found = e, true
			break
		}
	}
	if !found {
		return Executable{}, false, nil
	}
	var spec *ProbeSpec
	for i := range BuiltinProbes {
		if BuiltinProbes[i].Adapter == entry.Adapter {
			spec = &BuiltinProbes[i]
		}
	}
	if spec == nil {
		return Executable{}, false, fmt.Errorf("harness: 未知 adapter %q", entry.Adapter)
	}
	if !runner.Exists(ctx, Runtime(entry.Runtime), entry.Distro, entry.Path) {
		return Executable{}, false, nil // 可执行文件已消失（探测无意义）
	}
	fresh := probeExecutable(ctx, runner, *spec, Runtime(entry.Runtime), entry.Distro, entry.Path, entry.Bundle)
	return fresh, true, nil
}

func (r *Registry) AddManual(ctx context.Context, runner Runner, entry Executable) error {
	if entry.Adapter == "" || entry.Runtime == "" || entry.Path == "" {
		return fmt.Errorf("%w: adapter/runtime/path 必填", ErrInvalidEntry)
	}
	if entry.Runtime != string(RuntimeNative) && entry.Runtime != string(RuntimeWSL) {
		return fmt.Errorf("%w: runtime 必须为 native|wsl", ErrInvalidEntry)
	}
	channel := entry.Channel
	if channel == "" {
		channel = ChannelCLI
	}
	if !validChannel(channel) {
		return fmt.Errorf("%w: channel 必须为 cli 或 app:<name>，got %q", ErrInvalidEntry, entry.Channel)
	}
	var spec *ProbeSpec
	for i := range BuiltinProbes {
		if BuiltinProbes[i].Adapter == entry.Adapter {
			spec = &BuiltinProbes[i]
		}
	}
	if spec == nil {
		return fmt.Errorf("%w: 未知 adapter %q", ErrInvalidEntry, entry.Adapter)
	}
	bundle := entry.Bundle
	if bundle == "" && entry.Adapter == "zcode" {
		// ZCode 桌面版手工登记（非标准安装位——自动扫描只覆盖 NSIS 默认位）：
		// 路径指向 .exe 或同目录存在内嵌 bundle 时按约定布局自动填 Bundle
		// （ELECTRON_RUN_AS_NODE 无头驱动实证 2026-09-23）。
		sibling := parentDir(entry.Path) + "/" + zcodeDesktopBundleRel
		if strings.HasSuffix(strings.ToLower(entry.Path), ".exe") ||
			runner.Exists(ctx, Runtime(entry.Runtime), entry.Distro, sibling) {
			bundle = sibling
		}
	}
	exe := probeExecutable(ctx, runner, *spec, Runtime(entry.Runtime), entry.Distro, entry.Path, bundle)
	exe.Source = SourceManual
	exe.Channel = channel
	if entry.Version != "" {
		exe.Version = entry.Version // 手动项允许显式版本覆盖（探测失败时）
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upsertLocked(exe)
	return r.saveLocked()
}

// validChannel 渠道串形态：cli 或 app:<小写字母/数字/连字符>。
func validChannel(c string) bool {
	if c == ChannelCLI {
		return true
	}
	rest, ok := strings.CutPrefix(c, "app:")
	if !ok || rest == "" {
		return false
	}
	for _, r := range rest {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// SetEnabled 启用门控（负责人要求 3）：仅 logged_in 可启用；禁用不设限。
func (r *Registry) SetEnabled(id string, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.exes {
		if r.exes[i].ID == id {
			if enabled && r.exes[i].Login != LoginLoggedIn {
				return fmt.Errorf("%w: %s（%s）", ErrLoginRequired, r.exes[i].Adapter, r.exes[i].Path)
			}
			r.exes[i].Enabled = enabled
			return r.saveLocked()
		}
	}
	return ErrNotFound
}

// EnabledList 已启用的可执行程序（agent 座位候选；排序口径同 List——
// 优先级高者优先入座，同分平局的确定性由路径序保证）。
func (r *Registry) EnabledList() []Executable {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Executable
	for _, e := range r.exes {
		if e.Enabled {
			out = append(out, e)
		}
	}
	sortByPriority(out)
	return out
}

// RuntimePatch 运行参数更新。主模型/主强度保持全量替换；评估字段用指针区分
// 旧客户端省略（保留原值）与显式空串（清除覆盖）。
type RuntimePatch struct {
	Model               string
	ReasoningEffort     string
	EvalModel           *string
	EvalReasoningEffort *string
}

// UpdateRuntime 更新运行参数并返回更新后的快照。座位在下次 resync（≤10s）生效。
func (r *Registry) UpdateRuntime(id string, patch RuntimePatch) (Executable, error) {
	if len(patch.Model) > 120 || patch.EvalModel != nil && len(*patch.EvalModel) > 120 {
		return Executable{}, fmt.Errorf("%w: model/eval_model 超 120 字", ErrInvalidEntry)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.exes {
		if r.exes[i].ID != id {
			continue
		}
		adapter := r.exes[i].Adapter
		if err := validateReasoningEffort(adapter, patch.ReasoningEffort); err != nil {
			return Executable{}, err
		}
		if patch.EvalReasoningEffort != nil {
			if err := validateReasoningEffort(adapter, *patch.EvalReasoningEffort); err != nil {
				return Executable{}, err
			}
		}
		updated := r.exes[i]
		updated.Model = patch.Model
		updated.ReasoningEffort = patch.ReasoningEffort
		if patch.EvalModel != nil {
			updated.EvalModel = *patch.EvalModel
		}
		if patch.EvalReasoningEffort != nil {
			updated.EvalReasoningEffort = *patch.EvalReasoningEffort
		}
		r.exes[i] = updated
		if err := r.saveLocked(); err != nil {
			return Executable{}, err
		}
		return updated, nil
	}
	return Executable{}, ErrNotFound
}
