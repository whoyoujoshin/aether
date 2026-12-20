// The pieces of the TypeScript client (clients/ts) the extension uses, from
// its source: ML-DSA-44 keys, transactions, fees and the x402 exact scheme,
// all tested there against the Go implementation (clients/testdata).
export { Key, addressBytes, isAddress } from "../../clients/ts/src/keys";
export { AetherClient, type SendResult } from "../../clients/ts/src/client";
export { ExactAetherScheme, x402Network, type X402PaymentRequirements } from "../../clients/ts/src/x402";
export { MAINNET } from "../../clients/ts/src/networks";
export { GasPriceAboveCeilingError, type Fee } from "../../clients/ts/src/fees";
