# Codex 超时归因与通用评估推理覆盖 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修正 Codex 将超时误报为空输出的问题，并用同一任务分类、配置语义和完整设置链路支持五家适配器的评估模型/推理强度覆盖。

**Architecture:** `agent` 端口层统一判断内部评估任务并解析 `EvalModel > Model`、`EvalReasoningEffort > ReasoningEffort`。Codex、MiniMax、Claude 翻译到各自原生强度参数；Kimi、ZCode 明确声明不支持。注册表以 patch 区分“字段省略”和“显式清空”，OpenAPI/UI 提供生成与评估两组设置，MiniMax 的强度由模型目录和 CLI 原生校验而不写死候选。

**Tech Stack:** Go、TypeScript/React、OpenAPI/oapi-codegen、openapi-typescript、Wails。

---

### Task 1: Codex 超时、取消和退出码分类

**Files:**
- Modify: `internal/agent/adapter/codex/codex.go`
- Test: `internal/agent/adapter/codex/codex_test.go`

- [ ] **Step 1: 写超时和退出码回归测试**

新增一个执行器，等待 `ctx.Done()` 后返回 `("", -1, nil)`，模拟生产 `processExecer` 将被杀进程表示为普通退出码的行为。用 20ms 配置运行评估任务，断言错误包含 `任务超时` 且不包含 `无 agent_message`。另覆盖：父取消仍为 `ErrStale`；非零退出且流内 `turn.failed` 保留富错误；非零退出且无富错误包含退出码；正常退出空输出保留原错误。

- [ ] **Step 2: 验证测试按预期失败**

Run: `go test ./internal/agent/adapter/codex -run 'TestTaskDeadline|TestNonzeroExit' -count=1`
Expected: 新超时用例得到 `codex: 无 agent_message 输出`，非零退出用例没有退出码诊断。

- [ ] **Step 3: 实现统一错误分类**

`Run` 改为 `go s.execute(ctx, taskCtx, task, h)`。执行后保留 `code`，先解析部分流，再分类：任务期限耗尽且父存活 → 明确超时；父取消/主动取消 → stale；执行错误 → exec；流错误 → turn failed；非零退出码 → exit code；只有正常退出且无消息 → 无 agent_message。超时不自动重试。

```go
stdout, code, execErr := s.execer().Exec(taskCtx, argv, s.envFor(), prompt)
parsed, parseErr := ParseStream([]byte(stdout))
if taskCtx.Err() != nil {
    if ctx.Err() == nil && errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
        h.err = fmt.Errorf("codex: 任务超时（%s）：未在时限内收到 agent_message", s.adapter.cfg.Timeout)
    } else {
        h.mu.Lock()
        h.stale = true
        h.mu.Unlock()
    }
    return
}
if execErr != nil { h.err = fmt.Errorf("codex: exec: %w", execErr); return }
if parseErr != nil { h.err = fmt.Errorf("codex: parse: %w", parseErr); return }
if parsed.Err != "" { h.err = fmt.Errorf("codex: turn failed: %s", parsed.Err); return }
if code != 0 { h.err = fmt.Errorf("codex: 退出码 %d", code); return }
```

- [ ] **Step 4: 验证包测试**

Run: `go test ./internal/agent/adapter/codex -count=1`
Expected: PASS。

### Task 2: 端口层统一评估覆盖及五家适配器接线

**Files:**
- Create: `internal/agent/runtime_overrides.go`
- Create: `internal/agent/runtime_overrides_test.go`
- Modify: `internal/agent/adapter/{codex,kimi,minimax,zcode,claude}/*.go`
- Test: `internal/agent/adapter/{codex,kimi,minimax,zcode,claude}/runtime_args_test.go`

- [ ] **Step 1: 写统一任务分类和优先级测试**

覆盖所有 `TaskKind`：`observe/evaluate_intent/evaluate_closure/memory_review` 使用评估覆盖；`generate/summarize/reply_or_pass` 保持主模型和主强度，因为后两者直接面向用户产出。空评估覆盖回退主覆盖。

```go
func IsEvaluationTask(kind TaskKind) bool {
    switch kind {
    case KindObserve, KindEvaluateIntent, KindEvaluateClosure, KindReviewMemory:
        return true
    default:
        return false
    }
}
func ModelForTask(kind TaskKind, model, evalModel string) string {
    if IsEvaluationTask(kind) && evalModel != "" { return evalModel }
    return model
}
func ReasoningEffortForTask(kind TaskKind, effort, evalEffort string) string {
    if IsEvaluationTask(kind) && evalEffort != "" { return evalEffort }
    return effort
}
```

- [ ] **Step 2: 验证端口测试先红**

Run: `go test ./internal/agent -run 'TestEvaluationOverrides' -count=1`
Expected: 新文件中的函数尚不存在，构建失败。

- [ ] **Step 3: 实现端口解析并修改五家调用点**

五家统一使用 `agent.ModelForTask`，消除各自 `KindEvaluateIntent` 特判。Codex 增加 `EvalReasoningEffort`，以 `agent.ReasoningEffortForTask` 生成 `-c model_reasoning_effort=<value>`；MiniMax 增加 `ReasoningEffort/EvalReasoningEffort`，生成 `--effort <value>`；Claude 增加同两字段并生成 `--effort <value>`。Kimi/ZCode 不接收强度字段，但模型选择也调用共同helper。

- [ ] **Step 4: 写适配器 argv/overlay 回归并验证**

每家覆盖评估、生成、resume/第二次任务和空覆盖。Codex/MiniMax/Claude 断言评估强度优先、主强度不覆盖它、生成用主强度、无覆盖零对应参数；Kimi/ZCode 断言评估模型在所有内部评估任务生效且公开产出任务用主模型。

Run: `go test ./internal/agent/... -count=1`
Expected: PASS。

### Task 3: 注册表通用配置、能力声明和兼容 patch

**Files:**
- Modify: `internal/harness/registry.go`
- Modify: `internal/harness/models.go`
- Test: `internal/harness/models_test.go`

- [ ] **Step 1: 写配置校验与省略保留测试**

覆盖 Codex/Claude 固定档位、MiniMax 原生动态档位、Kimi/ZCode 非空强度拒绝；评估模型和评估强度省略时保留、显式空串清除；扫描和身份重绑后两项新字段保留；MiniMax `defaultModelThinking.effort` 默认值解析。

```go
type RuntimePatch struct {
    Model              string
    ReasoningEffort    string
    EvalModel          *string
    EvalReasoningEffort *string
}
func (r *Registry) UpdateRuntime(id string, patch RuntimePatch) (Executable, error)
```

`Executable` 增加 `EvalReasoningEffort string json:"eval_reasoning_effort,omitempty"`。Codex 档位为 `minimal/low/medium/high/xhigh`，Claude 为 `low/medium/high/xhigh/max`；MiniMax 只做长度/字符校验，具体支持交 CLI；Kimi/ZCode 非空强度返回 `ErrInvalidEntry`。

- [ ] **Step 2: 验证注册表测试先红**

Run: `go test ./internal/harness -run 'TestUpdateRuntime|TestRuntimeOptions' -count=1`
Expected: 新类型、字段和能力声明尚不存在，构建失败。

- [ ] **Step 3: 实现统一能力表和 patch 更新**

用一张 adapter 能力表驱动 `UpdateRuntime` 与 `RuntimeOptionsOf`，避免 UI 候选和写入校验漂移。`RuntimeOptions` 增加 `EffortConfigurable bool json:"effort_configurable"`：Codex/Claude 返回固定 `EffortLevels`；MiniMax 返回 `EffortConfigurable=true` 和空列表，表示自由输入；Kimi/ZCode 返回 false。`upsertLocked` 与身份重绑保留新字段。

- [ ] **Step 4: 验证注册表测试**

Run: `go test ./internal/harness -count=1`
Expected: PASS。

### Task 4: OpenAPI、服务端和设置页完整链路

**Files:**
- Modify: `api/http-api/openapi.yaml`
- Modify: `internal/transport/httpapi/server.go`
- Test: `internal/transport/httpapi/runtime_opts_test.go`
- Modify: `apps/web/src/api/client.ts`
- Modify: `apps/web/src/components/RuntimeOptsEditor.tsx`
- Generated: `internal/transport/httpapi/apigen/api.gen.go`, `apps/web/src/api/schema.gen.ts`

- [ ] **Step 1: 写端点兼容与完整更新测试**

旧请求只含 `model/reasoning_effort` 时保留评估字段；四字段请求更新全部值；不支持 adapter 的非空强度返回 400；响应回读更新后的完整 `Executable` 快照而不是请求回显。

服务端请求使用指针表达可选评估字段：

```go
type runtimeUpdateRequest struct {
    Model               string  `json:"model"`
    ReasoningEffort     string  `json:"reasoning_effort"`
    EvalModel           *string `json:"eval_model"`
    EvalReasoningEffort *string `json:"eval_reasoning_effort"`
}
```

- [ ] **Step 2: 验证端点测试先红**

Run: `go test ./internal/transport/httpapi -run 'TestRuntimeUpdateEndpoint' -count=1`
Expected: 新字段未接线，断言失败。

- [ ] **Step 3: 更新契约并重新生成**

`RuntimeUpdateRequest` 的评估字段设为 optional，省略=保留、空串=清除；强度改为有长度限制的字符串，adapter 域负责实际档位校验。`Executable` 和响应增加 `eval_reasoning_effort`；`RuntimeOptions` 增加 `effort_configurable`。

Run: `./tools/scripts/gen-api.sh && ./tools/scripts/gen-ts.sh`
Expected: 生成物无手工漂移。

- [ ] **Step 4: 实现设置页生成/评估两组参数**

`updateExecutable` 发送四个字段。编辑器初始化 `eval_model/eval_reasoning_effort`，主模型/强度与评估模型/强度使用同一能力面；`effort_levels` 非空用下拉，`effort_configurable=true` 且列表为空用自由输入并提示“由 CLI 按模型校验”，false 显示明确不支持。`configured` 同时检查四个字段。

- [ ] **Step 5: 验证端点、生成链和前端构建**

Run: `go test ./internal/transport/httpapi -count=1 && cd apps/web && npm ci && npm run build`
Expected: Go PASS；TypeScript 和 Vite 构建成功。

### Task 5: 生产装配、文档和端到端验证

**Files:**
- Modify: `internal/app/app.go`
- Modify: `CHANGELOG.md`
- Modify: 受影响的适配器包注释与 `RuntimeOptsEditor.tsx` 顶部说明

- [ ] **Step 1: 接线新配置并更新旧注释**

Codex/MiniMax/Claude 配置接收两个强度字段，注册签名包含所有模型和强度字段，确保后续 resync 驱逐旧会话。Kimi/ZCode 继续只接模型。更新“仅 Codex 有强度”“mcode 无强度”等过时注释和 changelog；不修改无关 RFC。

- [ ] **Step 2: 格式化与静态检查**

Run: `gofmt -w internal/agent internal/harness internal/app internal/transport/httpapi && go vet -tags 'it st' ./...`
Expected: 无输出、退出 0。

- [ ] **Step 3: 全量测试与竞态检查**

Run: `go test ./... && go test -race ./internal/agent/... ./internal/harness ./internal/transport/httpapi ./internal/app`
Expected: 全部 PASS。

- [ ] **Step 4: 真实 CLI 验证**

用现有 `it` 测试验证 Codex/MiniMax 真实评估和生成；Claude 未登录则如实记录跳过。另用短期桩进程复现“无输出后被期限杀死”，验证用户可见错误为超时。构建桌面产物并检查新二进制加载。

Run: `go test -tags it ./internal/agent/adapter/codex ./internal/agent/adapter/minimax -run 'Real(EvaluateIntent|Generate)' -count=1 -v`
Expected: 已登录适配器真实调用 PASS；未登录能力不得伪称验证。
