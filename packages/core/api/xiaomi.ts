import { z } from "zod";

export const XiaomiChannelSchema = z.object({
  enabled: z.boolean().catch(false),
  device: z.string(),
  alias: z.string(),
  prompt: z.string().default(""),
  revision: z.string(),
  verified: z.boolean().catch(false),
});

export const XiaomiChannelsSchema = z.object({
  devices: z.array(
    z.object({
      id: z.string(),
      name: z.string(),
      listening: z.boolean().catch(false),
    }),
  ),
  channels: z.record(z.string(), XiaomiChannelSchema),
});

export type XiaomiChannels = z.infer<typeof XiaomiChannelsSchema>;
