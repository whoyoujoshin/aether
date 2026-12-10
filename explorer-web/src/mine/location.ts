// Publish or remove this browser's miner account on the explorer globe.
// The account signs locshare's message (clients/ts/src/location.ts); the
// explorer places the connection and does not keep the IP address.

import { base64 } from "@scure/base";
import { locationMessage, type LocationClaim } from "../../../clients/ts/src/location";
import { api, type LocationSelf } from "../api";
import type { Key } from "./chain";

export async function publishLocation(
  key: Key,
  choice: { enabled: boolean; precision: "country" | "city"; country?: string; city?: string },
): Promise<LocationSelf> {
  const country = (choice.country ?? "").trim().toUpperCase();
  const city = choice.precision === "city" ? (choice.city ?? "").trim().replace(/\s+/g, " ") : "";
  const nonceBytes = new Uint8Array(16);
  crypto.getRandomValues(nonceBytes);
  const nonce = [...nonceBytes].map((b) => b.toString(16).padStart(2, "0")).join("");
  const claim: LocationClaim = {
    address: key.address,
    action: choice.enabled ? "set" : "clear",
    precision: choice.precision,
    country,
    city,
    timestamp: Math.floor(Date.now() / 1000),
    nonce,
  };
  const signature = key.sign(locationMessage(claim));
  return api.shareLocation({
    address: claim.address,
    action: claim.action,
    precision: claim.precision,
    country,
    city,
    timestamp: claim.timestamp,
    nonce,
    pubKey: base64.encode(key.publicKey),
    signature: base64.encode(signature),
  });
}
