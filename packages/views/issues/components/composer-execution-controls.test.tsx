// @vitest-environment jsdom
import { useState } from "react";
import { afterEach, expect, it } from "vitest";
import { cleanup, fireEvent, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { Agent, AgentRuntime, AgentTask, CommentExecutionOptions } from "@multica/core/types";
import { runtimeListOptions, runtimeModelsOptions } from "@multica/core/runtimes";
import { renderWithI18n } from "../../test/i18n";
import { ComposerExecutionControls, latestContextPercent } from "./composer-execution-controls";

afterEach(cleanup);
const agent = { id: "agent", runtime_id: "runtime", name: "MacBook", owner_id: "me", model: "base" } as Agent;
const task = { agent_id: "agent", runtime_id: "runtime", started_at: "2026-10-01", result: { context_window_percent: 42 } } as AgentTask;

it("selects a runtime model and its supported effort for the same recipient", async () => {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  qc.setQueryData(runtimeListOptions("workspace").queryKey, [{ id: "runtime", owner_id: "me", provider: "codex", status: "online" } as AgentRuntime]);
  qc.setQueryData(runtimeModelsOptions("runtime").queryKey, { supported: true, models: [
    { id: "custom", label: "Custom", thinking: { supported_levels: [{ value: "high", label: "High" }] } },
  ] });
  function Harness() {
    const [selection, setSelection] = useState<CommentExecutionOptions>();
    return <><ComposerExecutionControls context={{ agents: [agent], tasks: [task], workspaceId: "workspace", userId: "me", assigneeId: "agent", admin: false }}
      target={agent} selection={selection} onSelect={setSelection} /><output>{JSON.stringify(selection)}</output></>;
  }
  renderWithI18n(<QueryClientProvider client={qc}><Harness /></QueryClientProvider>);
  expect(screen.getByText("42%")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /MacBook/ }));
  const model = await screen.findByRole("combobox", { name: /^Model/ });
  fireEvent.change(model, { target: { value: "custom" } });
  fireEvent.change(screen.getByRole("combobox", { name: /^Thinking level/ }), { target: { value: "high" } });
  expect(JSON.parse(screen.getByRole("status").textContent!)).toEqual({
    agent_id: "agent", runtime_id: "runtime", model: "custom", thinking_level: "high",
  });
});

it("never borrows another agent's context or stale data from a previous turn", () => {
  expect(latestContextPercent([{ ...task, agent_id: "other" }], agent)).toBeNull();
  expect(latestContextPercent([task, { ...task, started_at: "2026-10-02", result: null }], agent)).toBeNull();
  expect(latestContextPercent([{ ...task, result: { context_window_percent: 0 } }], agent)).toBe(0);
});
