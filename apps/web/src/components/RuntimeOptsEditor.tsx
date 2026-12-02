// Agent 实例运行参数编辑器：生成与内部评估两组模型/思考强度。
// 模型候选：kimi 为 CLI 实查；其余自由输入（zcode 由适配器 provider overlay 生效）。
// Codex/Claude 强度为固定候选；MiniMax 为模型动态档位，自由输入并由 CLI 校验；
// Kimi/ZCode 无通用强度面。主字段空串清除；评估字段空串清除并回退主配置。
// 保存后座位 ≤10s resync 生效。
import { useEffect, useState } from "react";
import { api, type Executable, type RuntimeOptions } from "../api/client";

function EffortField({ label, value, onChange, opts, emptyHint }: {
  label: string;
  value: string;
  onChange: (value: string) => void;
  opts: RuntimeOptions | null;
  emptyHint: string;
}) {
  if (!opts) return null;
  if (opts.effort_levels.length > 0) {
    return (
      <label className="flex flex-col gap-1 text-[11px] text-faint">
        {label}
        <select
          value={value}
          onChange={(e) => onChange(e.target.value)}
          className="rounded-lg border border-border bg-surface px-2 py-1.5 text-xs text-text outline-none focus:border-accent"
        >
          <option value="">{emptyHint}</option>
          {opts.effort_levels.map((lv) => <option key={lv} value={lv}>{lv}</option>)}
        </select>
      </label>
    );
  }
  if (opts.effort_configurable) {
    return (
      <label className="flex flex-col gap-1 text-[11px] text-faint">
        {label}（由 CLI 按模型校验）
        <input
          value={value}
          onChange={(e) => onChange(e.target.value)}
          placeholder={emptyHint}
          maxLength={32}
          className="rounded-lg border border-border bg-surface px-2 py-1.5 font-mono text-xs text-text outline-none focus:border-accent"
        />
      </label>
    );
  }
  return <p className="text-[11px] text-faint">该 CLI 无通用思考强度档位</p>;
}

export function RuntimeOptsEditor({ exe }: { exe: Executable }) {
  const [open, setOpen] = useState(false);
  const [opts, setOpts] = useState<RuntimeOptions | null>(null);
  const [model, setModel] = useState(exe.model ?? "");
  const [effort, setEffort] = useState(exe.reasoning_effort ?? "");
  const [evalModel, setEvalModel] = useState(exe.eval_model ?? "");
  const [evalEffort, setEvalEffort] = useState(exe.eval_reasoning_effort ?? "");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // 展开时拉候选（kimi 实查秒级；其余静态空面——直接呈现）
  useEffect(() => {
    if (!open || opts !== null) return;
    api
      .executableModels(exe.id)
      .then(setOpts)
      .catch(() => setOpts({ models: [], dynamic: false, effort_levels: [], effort_configurable: false }));
  }, [open, exe.id, opts]);

  const modelPlaceholder = opts?.default_model
    ? `留空 = ${opts.default_model}`
    : exe.adapter === "codex"
      ? "如 gpt-5.6-sol（留空 = CLI 默认）"
      : exe.adapter === "minimax"
        ? "如 minimax/MiniMax-M2（留空 = CLI 默认）"
        : exe.adapter === "zcode"
          ? "如 glm-4.6（留空 = CLI 默认）"
          : exe.adapter === "claude"
            ? "如 sonnet / opus（留空 = CLI 默认）"
            : "留空 = CLI 默认";

  // v1.49 确定量默认值行："CLI 当前默认：gpt-5.6-sol · xhigh（来自配置文件）"。
  // 模型空 = CLI 内置预设（官方未公布常量——如实展示不虚构）。
  const defaultLine = (() => {
    if (!opts) return null;
    const modelPart = opts.default_model || "CLI 内置预设（未公布）";
    const effortPart = opts.default_effort ? ` · 思考 ${opts.default_effort}` : "";
    const sourcePart =
      opts.default_source === "config" ? "来自配置文件" : opts.default_source === "builtin" ? "官方默认" : "";
    if (!opts.default_model && !opts.default_effort) return null;
    return `CLI 当前默认：${modelPart}${effortPart}${sourcePart ? `（${sourcePart}）` : ""}`;
  })();

  const save = async () => {
    setBusy(true);
    setError(null);
    setSaved(false);
    try {
      await api.updateExecutable(exe.id, model.trim(), effort, evalModel.trim(), evalEffort.trim());
      setSaved(true);
      setTimeout(() => setSaved(false), 2500);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
  };

  const configured = (exe.model ?? "") !== "" || (exe.reasoning_effort ?? "") !== "" ||
    (exe.eval_model ?? "") !== "" || (exe.eval_reasoning_effort ?? "") !== "";

  return (
    <div className="w-full">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex items-center gap-1 text-[11px] text-dim transition-colors hover:text-text"
      >
        <span className={`inline-block transition-transform ${open ? "rotate-90" : ""}`}>▸</span>
        运行参数
        {configured && (
          <span className="rounded bg-accent-soft px-1.5 text-[10px] leading-4 text-accent">已覆盖</span>
        )}
      </button>
      {open && (
        <div className="mt-2 flex flex-col gap-2 rounded-lg bg-surface-2 p-2.5">
          {defaultLine && (
            <p className="rounded-lg bg-surface-3/60 px-2 py-1.5 text-[11px] text-dim">{defaultLine}</p>
          )}
          <label className="flex flex-col gap-1 text-[11px] text-faint">
            生成模型{opts?.dynamic ? "（CLI 实查候选，可直接输入）" : "（自由输入，留空 = CLI 默认）"}
            <input
              value={model}
              onChange={(e) => setModel(e.target.value)}
              placeholder={modelPlaceholder}
              list={`models-${exe.id}`}
              maxLength={120}
              className="rounded-lg border border-border bg-surface px-2 py-1.5 font-mono text-xs text-text outline-none focus:border-accent"
            />
            <datalist id={`models-${exe.id}`}>
              {(opts?.models ?? []).map((m) => (
                <option key={m.id} value={m.id}>
                  {m.display_name ?? m.id}
                </option>
              ))}
            </datalist>
            {opts?.dynamic && (opts.models?.length ?? 0) > 0 && (
              <span className="text-faint">
                候选：{opts.models.map((m) => m.display_name ? `${m.display_name}（${m.id}）` : m.id).join(" · ")}
              </span>
            )}
          </label>
          <EffortField
            label="生成思考强度"
            value={effort}
            onChange={setEffort}
            opts={opts}
            emptyHint={opts?.default_effort ? `CLI 默认（${opts.default_effort}）` : "CLI 默认"}
          />
          <div className="border-t border-border/60 pt-2 text-[11px] text-dim">内部评估（意图、收束、记忆评审；留空沿用生成配置）</div>
          <label className="flex flex-col gap-1 text-[11px] text-faint">
            评估模型
            <input
              value={evalModel}
              onChange={(e) => setEvalModel(e.target.value)}
              placeholder="留空 = 沿用生成模型"
              list={`eval-models-${exe.id}`}
              maxLength={120}
              className="rounded-lg border border-border bg-surface px-2 py-1.5 font-mono text-xs text-text outline-none focus:border-accent"
            />
            <datalist id={`eval-models-${exe.id}`}>
              {(opts?.models ?? []).map((m) => (
                <option key={m.id} value={m.id}>{m.display_name ?? m.id}</option>
              ))}
            </datalist>
          </label>
          <EffortField
            label="评估思考强度"
            value={evalEffort}
            onChange={setEvalEffort}
            opts={opts}
            emptyHint="沿用生成强度"
          />
          <div className="flex items-center gap-2">
            <button
              type="button"
              disabled={busy}
              onClick={() => void save()}
              className="rounded-lg bg-surface-3 px-2.5 py-1 text-[11px] text-text transition-opacity hover:opacity-85 disabled:opacity-40"
            >
              {busy ? "保存中…" : "保存"}
            </button>
            {saved && <span className="text-[11px] text-ok">已保存（≤10 秒生效于后续发言）</span>}
            {error && <span className="text-[11px] text-danger">{error}</span>}
          </div>
        </div>
      )}
    </div>
  );
}
