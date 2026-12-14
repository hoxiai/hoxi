import { tool } from "./plugin_tool.js";

export function createAudioTool(kind, cloud) {
  const music = kind === "music";
  const args = {
    prompt: tool.schema.string().min(1).max(2000),
    providerID: tool.schema.string().optional(),
    modelID: tool.schema.string().optional(),
    outputPath: tool.schema.string().optional().describe("New workspace-relative MP3; omit for attachment only"),
    durationSeconds: tool.schema.number().min(music ? 3 : 0.5).max(music ? 600 : 30).optional(),
    ...(music ? { instrumental: tool.schema.boolean().optional(), lyrics: tool.schema.string().max(3500).optional() }
      : { loop: tool.schema.boolean().optional() }),
    ...(cloud ? { cloud: tool.schema.boolean().optional().describe("Only if requested; paid, requires desktop confirmation") } : {}),
  };
  const schema = tool.schema.strictObject(args);
  return tool({
    args,
    description: music ? "Compose original music or songs. Use lyrics or duration, not both. Requires desktop approval."
      : "Generate sound effects or ambient loops, not speech. Requires desktop approval.",
    async execute(input, context) {
      const body = schema.parse(input);
      const base = process.env.HOXI_GATEWAY_URL || process.env.HOXI_BROWSER_URL;
      if (!base || !context.sessionID || !context.directory) throw new Error("Managed audio session required");
      context.abort.throwIfAborted();
      const url = new URL(`/api/hoxi/media/${kind}`, base);
      url.searchParams.set("sessionID", context.sessionID);
      url.searchParams.set("directory", context.directory);
      // Gateway requests non-persistable desktop approval with resolved quote.
      const response = await fetch(url, {
        method: "POST", signal: context.abort, redirect: "error",
        headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
      });
      const data = await response.json();
      if (!response.ok || !data?.ok || !data.audios?.[0]?.url) throw new Error(data?.error || "No audio returned");
      return {
        title: `hoxi_${kind}: ${data.modelID}`,
        output: JSON.stringify(data.audios),
        attachments: data.audios.map(({ mime, filename, url }) => ({ type: "file", mime, filename, url })),
      };
    },
  });
}
