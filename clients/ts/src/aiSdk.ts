// Aether for the Vercel AI SDK: the toolkit's tools as a tool set.
//
//   import { generateText, stepCountIs } from "ai";
//   import { aetherTools } from "aether-chain-client/ai-sdk";
//   const { text } = await generateText({ model, tools: aetherTools(kit), stopWhen: stepCountIs(8), prompt });
//
// A tool is { description, inputSchema, execute }, which is what the AI
// SDK's tool() helper returns unchanged, so this file doesn't import "ai":
// it needs only zod. `parameters` is the same schema under the name AI SDK 4
// reads (tested with ai 4.3, 5.0, 6.0 and 7.1). Tools pay from the Aether key in the toolkit, within its limits.

import type { z } from "zod";
import type { AetherToolkit, ToolResult } from "./agentTools.js";
import { zodTools } from "./zodTools.js";

export interface AetherAiSdkTool {
  description: string;
  inputSchema: z.ZodObject<z.ZodRawShape>;
  parameters: z.ZodObject<z.ZodRawShape>;
  execute: (args: Record<string, unknown>) => Promise<ToolResult>;
}

export interface AetherToolsOptions {
  /** Only these tools, by name: a model chooses better among few. An unknown name throws. */
  only?: string[];
}

export function aetherTools(kit: AetherToolkit, opts: AetherToolsOptions = {}): Record<string, AetherAiSdkTool> {
  const all = zodTools(kit);
  if (opts.only) {
    const names = new Set(all.map((t) => t.name));
    const unknown = opts.only.filter((n) => !names.has(n));
    if (unknown.length > 0) throw new Error(`aetherTools: no tool named ${unknown.join(", ")}`);
  }
  const only = opts.only ? new Set(opts.only) : undefined;
  const out: Record<string, AetherAiSdkTool> = {};
  for (const t of all) {
    if (only && !only.has(t.name)) continue;
    out[t.name] = { description: t.description, inputSchema: t.schema, parameters: t.schema, execute: (args) => t.run(args) };
  }
  return out;
}
