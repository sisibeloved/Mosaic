// 模型与思考强度的候选面（v1.48）：设置页下拉的数据源。
// 实证（2026-09-03，负责人本机）：
//   - kimi 0.39.1：`kimi provider list --json` 输出全量模型别名/DisplayName/
//     capabilities（含 thinking 能力标记）——唯一支持 CLI 实查的一家（动态）；
//   - codex：-m 任意模型名 + -c model_reasoning_effort 五档，但无列表子命令
//     （顶层仅 agents/exec/review/login/mcp/plugin/mcp-server/app-server）；
//   - mcode 0.2.7：exec --model provider/model，无列表子命令（provider list
//     只列凭据源）。
//
// 静态候选不瞎编（过时/错名比空列表更误导）——codex/mcode 返回空候选+自由输入；
// 官方列表命令出现后接动态查询（登记 M4 backlog）。
//
// v1.49 确定量默认值：不覆盖时的 CLI 默认模型/思考强度必须是确定量——优先读
// CLI 配置文件，缺失回退官方文档/出厂默认（负责人裁定）。
package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ModelOption 模型候选项。
type ModelOption struct {
	ID          string `json:"id"` // 传给 CLI 的模型名（kimi 为 alias，如 kimi-code/k3-256k）
	DisplayName string `json:"display_name,omitempty"`
}

// RuntimeOptions 某实例的运行参数候选面。
type RuntimeOptions struct {
	Models []ModelOption `json:"models"`
	// Dynamic 候选是否 CLI 实查（kimi）：false = 无官方列表命令（空候选+自由输入）。
	Dynamic bool `json:"dynamic"`
	// EffortLevels 固定强度候选；MiniMax 为模型动态档位时为空。
	EffortLevels []string `json:"effort_levels"`
	// EffortConfigurable 是否支持强度覆盖。true + 空 levels = 自由输入并由 CLI 校验。
	EffortConfigurable bool `json:"effort_configurable"`
	// DefaultModel/DefaultEffort 不覆盖时的 CLI 默认（v1.49 确定量）：配置文件值
	// 优先（source=config），缺失回退官方文档/出厂默认（source=builtin）。两者
	// 皆空 = 无任何确定量（codex 未配置时模型为 CLI 内置预设，官方未公布常量）。
	DefaultModel  string `json:"default_model,omitempty"`
	DefaultEffort string `json:"default_effort,omitempty"`
	DefaultSource string `json:"default_source,omitempty"` // config | builtin | ""
}

// effortCapability 统一驱动写入校验和设置页能力面。levels 为空而 configurable
// 为 true 表示模型动态档位（MiniMax），由 CLI 按所选模型校验，不虚构静态候选。
type effortCapability struct {
	configurable bool
	levels       []string
}

var adapterEffortCapabilities = map[string]effortCapability{
	"codex":   {configurable: true, levels: []string{"minimal", "low", "medium", "high", "xhigh"}},
	"minimax": {configurable: true},
	"claude":  {configurable: true, levels: []string{"low", "medium", "high", "xhigh", "max"}},
}

func validateReasoningEffort(adapter, effort string) error {
	if effort == "" {
		return nil
	}
	capability := adapterEffortCapabilities[adapter]
	if !capability.configurable {
		return fmt.Errorf("%w: %s 不支持推理强度配置", ErrInvalidEntry, adapter)
	}
	if len(effort) > 32 || !effortToken(effort) {
		return fmt.Errorf("%w: reasoning_effort 须为不超过 32 字的小写字母/数字/连字符", ErrInvalidEntry)
	}
	if len(capability.levels) > 0 {
		for _, level := range capability.levels {
			if effort == level {
				return nil
			}
		}
		return fmt.Errorf("%w: %s reasoning_effort 取值 %q，可选 %v", ErrInvalidEntry, adapter, effort, capability.levels)
	}
	return nil
}

func effortToken(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-_", r) {
			continue
		}
		return false
	}
	return true
}

// adapterDefaultSpec CLI 默认值的确定量来源（实证 2026-09-01，负责人本机配置 +
// 官方文档）：
//   - codex 0.151.0：~/.codex/config.toml 顶层 model / model_reasoning_effort；
//     官方 config-reference 未给 model 文档化默认（内置预设随版本/登录方式轮换，
//     例值已到 gpt-5.5），model_reasoning_effort 内置默认 medium（官方确认）。
//   - kimi 0.39.1：~/.kimi-code/config.toml default_model（官方文档：首启自动
//     创建；-m 帮助文本"Defaults to default_model in config.toml"）；出厂值
//     取本机首启生成 default_model。无用户档位（思考内建于模型能力）。
//   - mcode 0.2.7：~/.minimax/config.yaml 顶层 defaultModel。
//   - zcode 0.16.9：无适配条目——配置文件 ~/.zcode/v2/provider_config.json 是
//     JSON 嵌套结构（schemaVersion 1），默认模型 = 首个 enabled provider 的
//     modelOrder[0]，无顶层标量键可取（本表面只支持 TOML/YAML 顶层键），出厂
//     回退模型随 provider 配置而定（不虚构常量）。zcode 走默认分支"空候选 +
//     自由输入"；模型覆盖由适配器侧 provider 配置 overlay 实现
//     （ZCODE_PERSONAL_PROVIDER_CONFIG_FILE 重定向），与本默认值面正交。
//   - claude 2.1.172（0.4.0 实证）：~/.claude/settings.json 顶层 "model"（JSON
//     标量键——本表面为此扩 jsonTopLevelString）；未配置时 CLI 内置默认模型
//     随版本轮换（别名 sonnet 指向最新 Sonnet，官方不发布稳定常量）——回退空，
//     不虚构。模型覆盖走原生 --model flag（适配器 runtimeArgs），与本面正交。
type adapterDefaultSpec struct {
	configPath     string // 家目录下配置文件相对路径
	tomlModelKey   string // TOML 顶层模型键
	tomlEffortKey  string // TOML 顶层强度键（仅 codex）
	yamlModelKey   string // YAML 顶层模型键（mcode）
	yamlEffortKey  string // YAML defaultModelThinking 的直接子键（mcode effort）
	jsonModelKey   string // JSON 顶层模型键（claude settings.json）
	fallbackModel  string // 配置缺失回退（空 = CLI 内置预设未公布，不虚构）
	fallbackEffort string
}

var adapterDefaultSpecs = map[string]adapterDefaultSpec{
	"codex":   {configPath: ".codex/config.toml", tomlModelKey: "model", tomlEffortKey: "model_reasoning_effort", fallbackEffort: "medium"},
	"kimi":    {configPath: ".kimi-code/config.toml", tomlModelKey: "default_model", fallbackModel: "kimi-code/k3-256k"},
	"minimax": {configPath: ".minimax/config.yaml", yamlModelKey: "defaultModel", yamlEffortKey: "effort", fallbackModel: "minimax/MiniMax-M3"},
	"claude":  {configPath: ".claude/settings.json", jsonModelKey: "model"},
}

// RuntimeOptionsOf 某实例的模型候选与统一强度能力面：kimi 经 Runner 实查
// `provider list --json`；Codex/Claude 返回固定候选；MiniMax 返回动态档位自由
// 输入面；Kimi/ZCode 不支持。默认值仍为配置文件优先、官方/出厂回退。
func (r *Registry) RuntimeOptionsOf(ctx context.Context, id string, runner Runner) (RuntimeOptions, error) {
	exes := r.List()
	var exe *Executable
	for i := range exes {
		if exes[i].ID == id {
			exe = &exes[i]
			break
		}
	}
	if exe == nil {
		return RuntimeOptions{}, ErrNotFound
	}
	defModel, defEffort, defSource := resolveDefaults(ctx, runner, exe)
	switch exe.Adapter {
	case "kimi":
		opts := RuntimeOptions{
			Models: []ModelOption{}, Dynamic: true, EffortLevels: []string{},
			DefaultModel: defModel, DefaultEffort: defEffort, DefaultSource: defSource,
		}
		if runner == nil {
			return opts, nil
		}
		out, code, err := runner.Run(ctx, Runtime(exe.Runtime), exe.Distro,
			[]string{exe.Path, "provider", "list", "--json"})
		if err != nil || code != 0 {
			return opts, nil // 查询失败不阻塞设置页：空候选 + 自由输入
		}
		opts.Models = parseKimiModels(out)
		return opts, nil
	default:
		capability := adapterEffortCapabilities[exe.Adapter]
		return RuntimeOptions{
			Models: []ModelOption{}, Dynamic: false,
			EffortLevels: append([]string{}, capability.levels...), EffortConfigurable: capability.configurable,
			DefaultModel: defModel, DefaultEffort: defEffort, DefaultSource: defSource,
		}, nil
	}
}

// resolveDefaults 解析某实例的 CLI 默认模型/强度（v1.49 确定量要求）：
// CLI 配置文件键 > 官方文档/出厂常量。读文件走 Runner（native/wsl 两面一致）；
// 只提取目标键值，不回传/不记录文件其余内容（配置文件可能含密钥）。
func resolveDefaults(ctx context.Context, runner Runner, exe *Executable) (model, effort, source string) {
	spec, ok := adapterDefaultSpecs[exe.Adapter]
	if !ok || runner == nil {
		if ok {
			model, effort = spec.fallbackModel, spec.fallbackEffort
			if model != "" || effort != "" {
				return model, effort, "builtin"
			}
		}
		return "", "", ""
	}
	fromConfig := false
	if home := runner.Home(ctx, Runtime(exe.Runtime), exe.Distro); home != "" {
		if content, ok := runner.ReadFile(ctx, Runtime(exe.Runtime), exe.Distro, home+"/"+spec.configPath); ok {
			switch {
			case spec.yamlModelKey != "":
				model = yamlTopLevelString(content, spec.yamlModelKey)
				effort = yamlThinkingEffort(content, spec.yamlEffortKey)
			case spec.jsonModelKey != "":
				model = jsonTopLevelString(content, spec.jsonModelKey)
			default:
				model = tomlTopLevelString(content, spec.tomlModelKey)
				effort = tomlTopLevelString(content, spec.tomlEffortKey)
			}
			fromConfig = model != "" || effort != ""
		}
	}
	if model == "" {
		model = spec.fallbackModel
	}
	if effort == "" {
		effort = spec.fallbackEffort
	}
	if model == "" && effort == "" {
		return "", "", "" // codex 未配置：模型为 CLI 内置预设（官方未公布常量，不虚构）
	}
	if fromConfig {
		return model, effort, "config"
	}
	return model, effort, "builtin"
}

// tomlTopLevelString 取 TOML 顶层键（首个 [table] 头之前的裸键）。嵌套表内
// 同名键不参与——codex [profiles.*].model 与顶层 model 语义不同、kimi
// [models.*] 段的 model 是模型目录定义而非默认值。
func tomlTopLevelString(content, key string) string {
	if key == "" {
		return ""
	}
	for _, ln := range strings.Split(content, "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[") {
			return "" // 表头：顶层区结束
		}
		if !strings.HasPrefix(ln, key) {
			continue
		}
		rest := strings.TrimSpace(ln[len(key):])
		if !strings.HasPrefix(rest, "=") {
			continue // 是更长键（如 model_reasoning_effort 之于 model）
		}
		val := strings.TrimSpace(strings.TrimPrefix(rest, "="))
		if len(val) >= 2 && val[0] == '"' {
			if end := strings.Index(val[1:], `"`); end >= 0 {
				return val[1 : 1+end]
			}
		}
		return ""
	}
	return ""
}

// yamlTopLevelString 取 YAML 顶层标量键（列 0 的 key: value——嵌套键有缩进）。
func yamlTopLevelString(content, key string) string {
	for _, ln := range strings.Split(content, "\n") {
		if strings.HasPrefix(ln, key+":") {
			val := strings.TrimSpace(strings.TrimPrefix(ln, key+":"))
			return strings.Trim(val, `"'`)
		}
	}
	return ""
}

// yamlThinkingEffort 取 defaultModelThinking 的直接子键（官方持久化形状），
// 不读取 provider/model 下各自声明的 effortOptions。
func yamlThinkingEffort(content, key string) string {
	if key == "" {
		return ""
	}
	inSection := false
	for _, ln := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(ln, " ") && !strings.HasPrefix(ln, "\t") {
			inSection = trimmed == "defaultModelThinking:"
			continue
		}
		if !inSection || !strings.HasPrefix(trimmed, key+":") {
			continue
		}
		if strings.HasPrefix(ln, "  ") && !strings.HasPrefix(ln, "   ") || strings.HasPrefix(ln, "\t") && !strings.HasPrefix(ln, "\t\t") {
			val := strings.TrimSpace(strings.TrimPrefix(trimmed, key+":"))
			return strings.Trim(val, `"'`)
		}
	}
	return ""
}

// jsonTopLevelString 取 JSON 顶层标量键（claude settings.json 的 "model"——
// 文档化顶层设置）。解析失败/类型不符返回空（损坏配置不虚构默认值）。
func jsonTopLevelString(content, key string) string {
	var doc map[string]any
	if err := json.Unmarshal([]byte(content), &doc); err != nil {
		return ""
	}
	v, _ := doc[key].(string)
	return v
}

// parseKimiModels 解析 `kimi provider list --json` 的 models 段（alias → 选项，
// 按 alias 排序——CLI 输出的 map 序不定，候选顺序必须确定性）。
func parseKimiModels(stdout string) []ModelOption {
	var doc struct {
		Models map[string]struct {
			DisplayName string `json:"displayName"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil || len(doc.Models) == 0 {
		return []ModelOption{}
	}
	out := make([]ModelOption, 0, len(doc.Models))
	for alias, m := range doc.Models {
		out = append(out, ModelOption{ID: alias, DisplayName: m.DisplayName})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
