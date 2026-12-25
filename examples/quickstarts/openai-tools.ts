import { AetherClient, AetherToolkit, Key } from "aether-chain-client";

const kit = new AetherToolkit(new AetherClient({ network: "mainnet" }),
  Key.fromMnemonic(process.env.AETHER_MNEMONIC!), { maxPerPayment: "0.1 AETH", dailyBudget: "1 AETH" });
const tools = kit.toolSpecs(); // OpenAI-style function tools; kit.call(name, args) answers a tool call
console.log(tools.map((t) => t.name).join(", "));
