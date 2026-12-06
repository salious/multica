"use client";

import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { Agent, AgentTask, CommentExecutionOptions } from "@multica/core/types";
import { isRuntimeUsableForUser, runtimeListOptions, runtimeModelsOptions } from "@multica/core/runtimes";
import { ChevronDown } from "@multica/ui/icons";
import { TooltipHint } from "@multica/ui/components/common/tooltip-hint";
import { useT } from "../../i18n";
import { PropertyPicker } from "./pickers";

export interface ExecutionContext {
  agents: readonly Agent[];
  tasks: readonly AgentTask[];
  workspaceId: string;
  assigneeId: string | null;
  userId: string | null;
  admin: boolean;
}

// An issue resumes the recipient's session across its comment threads. Never
// substitute another recipient's measurement or add up billable turn totals.
export function latestContextPercent(tasks: readonly AgentTask[], agent: Agent): number | null {
  let newest: AgentTask | undefined;
  for (const task of tasks) {
    if (task.agent_id !== agent.id || task.runtime_id !== agent.runtime_id || !task.started_at || task.kind === "quick_create") continue;
    if (!newest || task.started_at > newest.started_at!) newest = task;
  }
  const result = newest?.result;
  if (!result || typeof result !== "object" || !("context_window_percent" in result)) return null;
  const percent = result.context_window_percent;
  return typeof percent === "number" && Number.isInteger(percent) && percent >= 0 && percent <= 100 ? percent : null;
}

export function ComposerExecutionControls({ context, target, selection, onSelect }: {
  context: ExecutionContext;
  target: Agent;
  selection?: CommentExecutionOptions;
  onSelect: (next?: CommentExecutionOptions) => void;
}) {
  const { t } = useT("issues");
  const [open, setOpen] = useState(false);
  const canManage = context.admin || (!!context.userId && target.owner_id === context.userId);
  const runtimes = useQuery({ ...runtimeListOptions(context.workspaceId), enabled: open && canManage });
  const runtime = runtimes.data?.find(item => item.id === target.runtime_id);
  const canDiscover = open && canManage && runtime?.status === "online" && runtime.provider !== "qoder_cloud"
    && runtime.provider !== "openclaw" && isRuntimeUsableForUser(runtime, context.userId);
  const catalog = useQuery(runtimeModelsOptions(canDiscover ? runtime.id : null));
  const models = catalog.data?.supported ? catalog.data.models : [];
  const model = selection?.model ?? target.model;
  const entry = models.find(item => item.id === model);
  const level = selection?.thinking_level ?? target.thinking_level ?? "";
  const levels = entry?.thinking?.supported_levels ?? [];
  const automatic = t(($) => $.comment.execution_default);
  const modelLabel = entry?.label || model || automatic;
  const levelLabel = levels.find(item => item.value === level)?.label ?? level;
  const percent = latestContextPercent(context.tasks, target);
  const usageLabel = percent === null ? t(($) => $.comment.context_unknown) : t(($) => $.comment.context_usage, { percent });
  const choose = (id: string, thinking: string) => onSelect({
    agent_id: target.id, runtime_id: target.runtime_id, model: id, thinking_level: thinking,
  });
  const selectClass = "w-full rounded-md border bg-background px-2 py-1 text-label";
  return (
    <div className="flex min-w-0 shrink items-center gap-1 text-caption text-muted-foreground">
      <PropertyPicker open={open} onOpenChange={setOpen} side="top" align="end" width="w-64"
        triggerRender={<button type="button" aria-label={t(($) => $.comment.execution_for, { name: target.name })}
          className="flex min-w-0 items-center gap-1 rounded px-1 py-1 hover:bg-accent" />}
        trigger={<><span className="max-w-36 truncate">{modelLabel}</span>
          {levelLabel && <span className="max-w-16 truncate">{levelLabel}</span>}<ChevronDown className="size-3 shrink-0" /></>}>
        <div className="grid gap-2 p-2">
          <span className="text-caption font-medium">{t(($) => $.comment.execution_for, { name: target.name })}</span>
          <label>{t(($) => $.comment.execution_model)}
            <select className={selectClass} value={selection?.model ?? ""} disabled={!models.length}
              onChange={event => {
                const next = models.find(item => item.id === event.target.value);
                if (!next) { onSelect(undefined); return; }
                choose(next.id, runtime?.provider === "zcode" ? next.thinking?.default_level ?? "" : "");
              }}>
              <option value="">{automatic}{target.model ? ` · ${target.model}` : ""}</option>
              {models.map(item => <option key={item.id} value={item.id}>{item.label || item.id}</option>)}
            </select>
          </label>
          <label>{t(($) => $.comment.execution_thinking)}
            <select className={selectClass} value={level} disabled={!levels.length} onChange={e => choose(model, e.target.value)}>
              {(runtime?.provider !== "zcode" || !levels.length) && <option value="">{automatic}</option>}
              {level && !levels.some(item => item.value === level) && <option value={level}>{level}</option>}
              {levels.map(item => <option key={item.value} value={item.value}>{item.label || item.value}</option>)}
            </select>
          </label>
          {selection && <button type="button" className="text-start text-caption underline" onClick={() => onSelect(undefined)}>{automatic}</button>}
          {!models.length && <span className="text-caption text-muted-foreground">
            {(canManage && runtimes.isLoading) || (canDiscover && catalog.isLoading) ? "…" : t(($) => $.comment.execution_unavailable)}
          </span>}
        </div>
      </PropertyPicker>
      <TooltipHint label={usageLabel}>
        <span tabIndex={0} aria-label={usageLabel} className="flex shrink-0 items-center gap-1 tabular-nums">
          <span aria-hidden className="size-3.5 rounded-full bg-muted-foreground/25"
            style={{ backgroundImage: percent === null ? undefined : `conic-gradient(currentColor ${percent}%, transparent 0)`,
              maskImage: "radial-gradient(circle, transparent 45%, black 50%)" }} />
          {percent === null ? "—" : `${percent}%`}
        </span>
      </TooltipHint>
    </div>
  );
}
