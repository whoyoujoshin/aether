const CHARSET = "qpzry9x8gf2tvdw0s3jn54khce6mua7l";

function polymod(values: number[]): number {
  const GEN = [0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3];
  let chk = 1;
  for (const v of values) {
    const b = chk >> 25;
    chk = ((chk & 0x1ffffff) << 5) ^ v;
    for (let i = 0; i < 5; i++) if ((b >> i) & 1) chk ^= GEN[i];
  }
  return chk;
}

function hrpExpand(hrp: string): number[] {
  const out: number[] = [];
  for (const c of hrp) out.push(c.charCodeAt(0) >> 5);
  out.push(0);
  for (const c of hrp) out.push(c.charCodeAt(0) & 31);
  return out;
}

/** Same rule as the explorer faucet: lowercase aether1, bech32, 20 or 32 bytes. */
export function isAetherAddress(addr: string): boolean {
  if (addr !== addr.toLowerCase() || !addr.startsWith("aether1")) return false;
  const data: number[] = [];
  for (const ch of addr.slice(7)) {
    const v = CHARSET.indexOf(ch);
    if (v < 0) return false;
    data.push(v);
  }
  if (polymod([...hrpExpand("aether"), ...data]) !== 1) return false;
  const bytes = Math.floor(((data.length - 6) * 5) / 8);
  return bytes === 20 || bytes === 32;
}
