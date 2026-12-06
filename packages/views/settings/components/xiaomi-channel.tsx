"use client";

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import type { Agent } from "@multica/core/types";
import { chatSessionsOptions } from "@multica/core/chat/queries";
import { useWorkspacePaths } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { DialogFooter } from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { Label } from "@multica/ui/components/ui/label";
import { toast } from "sonner";
import { useT } from "../../i18n";
import { AppLink } from "../../navigation";
import { openExternal } from "../../platform";

const queryKey = (wsId: string) => ["xiaomi", wsId] as const;
export function useXiaomiChannels(wsId: string) {
  return useQuery({
    queryKey: queryKey(wsId),
    queryFn: () => api.listXiaomiChannels(wsId),
    enabled: !!wsId,
    refetchInterval: 10000,
    retry: false,
  });
}

function useConfigure(ws: string, agent: Agent) {
  const qc = useQueryClient();
  const { t } = useT("settings");
  return useMutation({
    mutationFn: (
      config: { device: string; alias: string; prompt: string } | null,
    ) => api.configureXiaomiChannel(ws, agent.id, config),
    onSuccess: () => qc.invalidateQueries({ queryKey: queryKey(ws) }),
    onError: (error) =>
      toast.error(error.message || t(($) => $.channels.connection_changed)),
  });
}

export function XiaomiChannelRow({
  agent,
  workspaceId,
  onEdit,
}: {
  agent: Agent;
  workspaceId: string;
  onEdit: () => void;
}) {
  const { t } = useT("settings");
  const { data } = useXiaomiChannels(workspaceId);
  const channel = data?.channels[agent.id];
  const chats = useQuery(chatSessionsOptions(workspaceId));
  const paths = useWorkspacePaths();
  const configure = useConfigure(workspaceId, agent);
  if (!channel) return null;
  const chat = chats.data?.find(
    (s) =>
      s.agent_id === agent.id && s.channel_source?.channel_type === "xiaomi",
  );
  return (
    <div className="mb-2 flex flex-wrap items-center gap-2 rounded-lg border p-3 text-body">
      <div className="min-w-0 flex-1">
        <div>
          {t(($) => $.xiaomi.title)} · {channel.alias}
        </div>
        <p className="text-caption text-muted-foreground">
          {!channel.enabled
            ? t(($) => $.channels.disconnected)
            : data?.devices.some((d) => d.id === channel.device && d.listening)
              ? channel.verified
                ? t(($) => $.xiaomi.verified)
                : t(($) => $.xiaomi.waiting)
              : t(($) => $.xiaomi.offline)}
        </p>
      </div>
      {chat && (
        <Button
          size="xs"
          variant="ghost"
          render={<AppLink href={paths.chatSession(chat.id)} />}
        >
          {t(($) => $.channels.open)}
        </Button>
      )}
      <Button size="xs" variant="outline" onClick={onEdit}>
        {t(($) => $.xiaomi.configure)}
      </Button>
      <Button
        size="xs"
        variant="outline"
        disabled={configure.isPending}
        onClick={() => configure.mutate(channel.enabled ? null : channel)}
      >
        {channel.enabled
          ? t(($) => $.channels.disconnect)
          : t(($) => $.channels.connect)}
      </Button>
    </div>
  );
}

export function XiaomiChannelForm({
  agent,
  workspaceId,
  onClose,
  onBusyChange,
}: {
  agent: Agent;
  workspaceId: string;
  onClose: () => void;
  onBusyChange: (busy: boolean) => void;
}) {
  const { t } = useT("settings");
  const { data } = useXiaomiChannels(workspaceId);
  const cfg = data?.channels[agent.id];
  const devices = data?.devices ?? [];
  const [selected, setSelected] = useState(cfg?.device ?? "");
  const device = selected
    ? (devices.find((entry) => entry.id === selected)?.id ?? "")
    : devices.length === 1
      ? devices[0]!.id
      : "";
  const [alias, setAlias] = useState(cfg?.alias ?? agent.name);
  const [prompt, setPrompt] = useState(
    cfg?.prompt ?? t(($) => $.xiaomi.default_prompt),
  );
  const configure = useConfigure(workspaceId, agent);
  async function save() {
    onBusyChange(true);
    try {
      await configure.mutateAsync({ device, alias, prompt });
      onClose();
    } catch {
      /* The mutation displays the server error. */
    } finally {
      onBusyChange(false);
    }
  }
  return (
    <form
      className="space-y-4"
      onSubmit={(event) => {
        event.preventDefault();
        void save();
      }}
    >
      <h3 className="text-body font-medium">{t(($) => $.xiaomi.title)}</h3>
      <Label htmlFor="xiaomi-device">{t(($) => $.xiaomi.device)}</Label>
      <select
        id="xiaomi-device"
        className="w-full rounded-md border bg-background p-2 text-body"
        value={device}
        onChange={(e) => setSelected(e.target.value)}
      >
        <option value="" disabled>
          —
        </option>
        {devices.map((d) => (
          <option key={d.id} value={d.id}>
            {d.name}
          </option>
        ))}
      </select>
      {!devices.length && (
        <p role="status" className="text-caption text-muted-foreground">
          {t(($) => $.xiaomi.start)}
        </p>
      )}
      <Label htmlFor="xiaomi-alias">{t(($) => $.xiaomi.alias)}</Label>
      <Input
        id="xiaomi-alias"
        maxLength={40}
        required
        value={alias}
        onChange={(e) => setAlias(e.target.value)}
      />
      <p className="text-caption">{t(($) => $.xiaomi.training, { alias })}</p>
      <Button
        type="button"
        size="xs"
        variant="link"
        onClick={() =>
          openExternal(
            "https://ics-resources.xiaomi.com/ics-resources/articles/60659277b4a57cb035c2967a.html",
          )
        }
      >
        {t(($) => $.channels.setup_guide)}
      </Button>
      <Label htmlFor="xiaomi-prompt">{t(($) => $.xiaomi.prompt)}</Label>
      <textarea
        id="xiaomi-prompt"
        className="w-full rounded-md border bg-background p-2 text-body"
        rows={3}
        maxLength={800}
        value={prompt}
        onChange={(e) => setPrompt(e.target.value)}
      />
      <DialogFooter>
        <Button
          type="submit"
          disabled={
            !devices.some((d) => d.id === device) ||
            !alias.trim() ||
            configure.isPending
          }
        >
          {t(($) => $.channels.connect)}
        </Button>
      </DialogFooter>
    </form>
  );
}
