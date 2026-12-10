// The signed opt-in for the explorer's globe. The bytes match locshare.Claim.SigningBytes
// (clients/testdata/location.json). Empty country and city are a single "-".

export const LOCATION_DOMAIN = "aether-explorer-location/v1";

export interface LocationClaim {
  address: string;
  action: "set" | "clear";
  precision: "country" | "city";
  /** Two-letter country override, or "" to use the connection. */
  country?: string;
  /** City override, or "" to use the connection. Ignored by the server for a country pin. */
  city?: string;
  timestamp: number;
  /** 16 to 32 bytes, lowercase hex. */
  nonce: string;
}

/** The exact bytes the account signs. */
export function locationMessage(c: LocationClaim): Uint8Array {
  const country = c.country ? c.country : "-";
  const city = c.city ? c.city : "-";
  const text = [
    LOCATION_DOMAIN,
    `address:${c.address}`,
    `action:${c.action}`,
    `precision:${c.precision}`,
    `country:${country}`,
    `city:${city}`,
    `timestamp:${c.timestamp}`,
    `nonce:${c.nonce}`,
    "",
  ].join("\n");
  return new TextEncoder().encode(text);
}
