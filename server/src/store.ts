// Device registry, pending enrollments and bundles, kept in the DOTFILES_BUCKET R2 bucket.
// R2 reads its own writes, and the registry is a handful of small JSON objects, so there's
// no database. Layout:
//
//   devices/<fingerprint id>.json   an approved device (Device)
//   pending/<CODE>.json             an enrollment waiting for approval (Pending)
//   bundles/<scope>/<platform>.tar.gz
//                                   what a scope serves on that OS; sha256 in custom metadata

import { env } from "cloudflare:workers";

export interface Device {
  name: string;
  fingerprint: string;
  /** `ssh-ed25519 AAAA...` */
  publicKey: string;
  scopes: string[];
  os?: string;
  addedAt: string;
  addedBy: string;
  lastSeen?: string;
}

export interface Pending {
  code: string;
  fingerprint: string;
  publicKey: string;
  name: string;
  os?: string;
  createdAt: string;
  expiresAt: string;
}

export interface BundleInfo {
  scope: string;
  platform: string;
  sha256: string;
  size: number;
  updatedAt: string;
}

export const SCOPE_PATTERN = /^[a-z0-9][a-z0-9-]{0,31}$/;
/** Go's GOOS names, which is what the dotfiles client asks for. */
export const PLATFORMS = ["darwin", "linux", "windows"];
export const NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const ENROLL_TTL_MS = 15 * 60 * 1000;
// No 0/O or 1/I/L: the code gets read off one screen and typed into another.
const CODE_ALPHABET = "ABCDEFGHJKMNPQRSTUVWXYZ23456789";

export function bucket(): R2Bucket | undefined {
  return env.DOTFILES_BUCKET;
}

/** An R2-key-safe id for a fingerprint: its base64 made URL-safe, without the SHA256: prefix. */
export function fingerprintId(fingerprint: string): string {
  return fingerprint.replace(/^SHA256:/, "").replace(/\+/g, "-").replace(/\//g, "_");
}

async function readJson<T>(b: R2Bucket, key: string): Promise<T | null> {
  const obj = await b.get(key);
  return obj ? ((await obj.json()) as T) : null;
}

async function writeJson(b: R2Bucket, key: string, value: unknown): Promise<void> {
  await b.put(key, JSON.stringify(value, null, 2), {
    httpMetadata: { contentType: "application/json" },
  });
}

async function listJson<T>(b: R2Bucket, prefix: string): Promise<T[]> {
  const out: T[] = [];
  let cursor: string | undefined;
  do {
    const page = await b.list({ prefix, cursor });
    const items = await Promise.all(page.objects.map((o) => readJson<T>(b, o.key)));
    out.push(...items.filter((x): x is Awaited<T> => x !== null));
    cursor = page.truncated ? page.cursor : undefined;
  } while (cursor);
  return out;
}

// ---------------------------------------------------------------------------- devices

export const getDevice = (b: R2Bucket, fingerprint: string) =>
  readJson<Device>(b, `devices/${fingerprintId(fingerprint)}.json`);

export const listDevices = (b: R2Bucket) => listJson<Device>(b, "devices/");

export const putDevice = (b: R2Bucket, d: Device) =>
  writeJson(b, `devices/${fingerprintId(d.fingerprint)}.json`, d);

export async function deleteDevice(b: R2Bucket, d: Device): Promise<void> {
  await b.delete(`devices/${fingerprintId(d.fingerprint)}.json`);
}

/** Records when a device last called in, at most once an hour, so stale devices stand out. */
export async function touchDevice(b: R2Bucket, d: Device): Promise<void> {
  const now = Date.now();
  if (d.lastSeen && now - Date.parse(d.lastSeen) < 60 * 60 * 1000) return;
  await putDevice(b, { ...d, lastSeen: new Date(now).toISOString() });
}

// ---------------------------------------------------------------------------- enrollment

function newCode(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  const chars = Array.from(bytes, (x) => CODE_ALPHABET[x % CODE_ALPHABET.length]);
  return chars.slice(0, 4).join("") + "-" + chars.slice(4).join("");
}

export function normalizeCode(code: string): string {
  const c = code.toUpperCase().replace(/[^A-Z0-9]/g, "");
  return c.length === 8 ? `${c.slice(0, 4)}-${c.slice(4)}` : c;
}

/** Live (unexpired) pending enrollments; expired ones are deleted on the way. */
export async function listPending(b: R2Bucket): Promise<Pending[]> {
  const all = await listJson<Pending>(b, "pending/");
  const now = Date.now();
  const expired = all.filter((p) => Date.parse(p.expiresAt) <= now);
  await Promise.all(expired.map((p) => b.delete(`pending/${p.code}.json`)));
  return all.filter((p) => Date.parse(p.expiresAt) > now);
}

export async function getPending(b: R2Bucket, code: string): Promise<Pending | null> {
  const p = await readJson<Pending>(b, `pending/${normalizeCode(code)}.json`);
  return p && Date.parse(p.expiresAt) > Date.now() ? p : null;
}

/** Starts (or, for a key that already has one, returns) an enrollment waiting for approval. */
export async function createPending(
  b: R2Bucket,
  key: { fingerprint: string; line: string },
  name: string,
  os?: string,
): Promise<Pending> {
  const existing = (await listPending(b)).find((p) => p.fingerprint === key.fingerprint);
  if (existing) return existing;
  const now = Date.now();
  const p: Pending = {
    code: newCode(),
    fingerprint: key.fingerprint,
    publicKey: key.line,
    name,
    os,
    createdAt: new Date(now).toISOString(),
    expiresAt: new Date(now + ENROLL_TTL_MS).toISOString(),
  };
  await writeJson(b, `pending/${p.code}.json`, p);
  return p;
}

export async function deletePending(b: R2Bucket, p: Pending): Promise<void> {
  await b.delete(`pending/${p.code}.json`);
}

// ---------------------------------------------------------------------------- bundles

const bundleKey = (scope: string, platform: string) => `bundles/${scope}/${platform}.tar.gz`;

function bundleInfo(obj: R2Object): BundleInfo {
  const [, scope, file] = obj.key.split("/");
  return {
    scope,
    platform: file.replace(/\.tar\.gz$/, ""),
    sha256: obj.customMetadata?.sha256 ?? "",
    size: obj.size,
    updatedAt: obj.uploaded.toISOString(),
  };
}

export async function listBundles(b: R2Bucket): Promise<BundleInfo[]> {
  const page = await b.list({ prefix: "bundles/", include: ["customMetadata"] });
  return page.objects.map(bundleInfo); // already sorted by key: scope, then platform
}

export async function getBundle(b: R2Bucket, scope: string, platform: string) {
  const obj = await b.get(bundleKey(scope, platform));
  return obj ? { info: bundleInfo(obj), body: obj.body } : null;
}

export async function putBundle(
  b: R2Bucket,
  scope: string,
  platform: string,
  body: ArrayBuffer,
  sha256: string,
  uploadedBy: string,
): Promise<BundleInfo> {
  const obj = await b.put(bundleKey(scope, platform), body, {
    httpMetadata: { contentType: "application/gzip" },
    customMetadata: { sha256, uploadedBy },
  });
  return bundleInfo(obj);
}
