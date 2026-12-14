// The vault: the recovery phrases, encrypted with the password.
//
// AES-256-GCM (WebCrypto) under a key from the password by scrypt
// (N=2^17, r=8, p=1). The key, once derived, is what unlocking keeps in
// chrome.storage.session, so Chrome stopping the service worker doesn't ask
// for the password again; the password itself is never stored.
import { scryptAsync } from "@noble/hashes/scrypt.js";
import { randomBytes } from "@noble/hashes/utils.js";
import { base64 } from "@scure/base";

export interface VaultAccount {
  name: string;
  /** The 24-word recovery phrase: the same words open the account in the desktop app. */
  mnemonic: string;
}

export interface VaultData {
  accounts: VaultAccount[];
}

export interface KdfParams {
  n: number;
  r: number;
  p: number;
}

export const DEFAULT_KDF: KdfParams = { n: 1 << 17, r: 8, p: 1 };

/** What chrome.storage.local holds: nothing in it reveals a phrase without the password. */
export interface Sealed {
  v: 1;
  kdf: "scrypt";
  n: number;
  r: number;
  p: number;
  salt: string;
  iv: string;
  ct: string;
}

export const MIN_PASSWORD = 8;

export class WrongPassword extends Error {
  constructor() {
    super("wrong password");
  }
}

export async function deriveKey(password: string, salt: Uint8Array, kdf: KdfParams): Promise<Uint8Array> {
  return scryptAsync(new TextEncoder().encode(password), salt, { N: kdf.n, r: kdf.r, p: kdf.p, dkLen: 32 });
}

async function aesKey(raw: Uint8Array): Promise<CryptoKey> {
  return crypto.subtle.importKey("raw", raw as Uint8Array<ArrayBuffer>, "AES-GCM", false, ["encrypt", "decrypt"]);
}

/** Seals data under key (from deriveKey with this salt and kdf). A fresh IV every time. */
export async function seal(data: VaultData, key: Uint8Array, salt: Uint8Array, kdf: KdfParams): Promise<Sealed> {
  const iv = randomBytes(12);
  const pt = new TextEncoder().encode(JSON.stringify(data));
  const ct = new Uint8Array(await crypto.subtle.encrypt({ name: "AES-GCM", iv: iv as Uint8Array<ArrayBuffer> }, await aesKey(key), pt));
  return { v: 1, kdf: "scrypt", n: kdf.n, r: kdf.r, p: kdf.p, salt: base64.encode(salt), iv: base64.encode(iv), ct: base64.encode(ct) };
}

/** A new vault under password. Returns the sealed vault and its key. */
export async function create(data: VaultData, password: string, kdf: KdfParams = DEFAULT_KDF): Promise<{ sealed: Sealed; key: Uint8Array }> {
  if (password.length < MIN_PASSWORD) throw new Error(`the password needs at least ${MIN_PASSWORD} characters`);
  const salt = randomBytes(16);
  const key = await deriveKey(password, salt, kdf);
  return { sealed: await seal(data, key, salt, kdf), key };
}

/** Opens the vault with its key (from unlock, or kept in session storage). */
export async function openWithKey(sealed: Sealed, key: Uint8Array): Promise<VaultData> {
  try {
    const pt = await crypto.subtle.decrypt({ name: "AES-GCM", iv: base64.decode(sealed.iv) as Uint8Array<ArrayBuffer> }, await aesKey(key), base64.decode(sealed.ct) as Uint8Array<ArrayBuffer>);
    return JSON.parse(new TextDecoder().decode(pt)) as VaultData;
  } catch {
    throw new WrongPassword();
  }
}

/** Opens the vault with the password. Returns its data and key. */
export async function unlock(sealed: Sealed, password: string): Promise<{ data: VaultData; key: Uint8Array }> {
  const key = await deriveKey(password, base64.decode(sealed.salt), sealed);
  return { data: await openWithKey(sealed, key), key };
}

/** Re-seals the vault's data under the same key and salt (after adding an account). */
export async function reseal(sealed: Sealed, data: VaultData, key: Uint8Array): Promise<Sealed> {
  return seal(data, key, base64.decode(sealed.salt), sealed);
}

/** The vault under a new password: a new salt and key. */
export async function changePassword(sealed: Sealed, oldPassword: string, newPassword: string): Promise<{ sealed: Sealed; key: Uint8Array }> {
  const { data } = await unlock(sealed, oldPassword);
  return create(data, newPassword, sealed);
}
