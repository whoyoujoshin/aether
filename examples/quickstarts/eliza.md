# ElizaOS

```bash
npm install elizaos-plugin-aether
```

```ts
export const character = {
  name: "Ada",
  plugins: ["elizaos-plugin-aether"],
  settings: { secrets: { AETHER_MNEMONIC: process.env.AETHER_MNEMONIC } },
};
```

The plugin's `AETHER_CALL_PAID_API` pays a listed 402 within
`AETHER_MAX_PER_PAYMENT` and `AETHER_DAILY_BUDGET`.
