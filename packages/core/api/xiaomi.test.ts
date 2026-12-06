// @vitest-environment node
import { expect, it } from "vitest";
import { parseWithFallback } from "./schema";
import { XiaomiChannelsSchema } from "./xiaomi";

it("drops malformed speaker lists and defaults missing confirmation to pending", () => {
  const fallback = { devices: [], channels: {} };
  expect(
    parseWithFallback({ devices: null }, XiaomiChannelsSchema, fallback, {
      endpoint: "/api/xiaomi/channels",
    }),
  ).toBe(fallback);
  const channel = XiaomiChannelsSchema.parse({
    devices: [],
    channels: {
      agent: { device: "speaker", alias: "小禾", revision: "revision" },
    },
  }).channels.agent;
  expect(channel).toMatchObject({
    enabled: false,
    verified: false,
    prompt: "",
  });
});
