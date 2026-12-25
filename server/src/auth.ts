// Request authentication for the dotfiles server: every request is signed with the caller's SSH key.
//
// The client signs this message with `ssh-keygen -Y sign -n dotfiles`
// (lines joined by "\n", no trailing newline):
//
//   dotfiles-v1
//   <METHOD>
//   <full URL, e.g. https://dotfiles.example.com/me>
//   <unix time in seconds>
//   <sha256 of the request body, lowercase hex; the empty-body hash when there's none>
//
// and sends it in two headers:
//
//   X-Dotfiles-Time:      the same unix time
//   X-Dotfiles-Signature: the base64 between the armor lines of the .sig file, newlines removed
//
// Signing the whole URL keeps a signature made for one server from working on another.
//
// The signature carries the public key, so the key is the identity: an admin key (the
// DOTFILES_ADMIN_KEYS secret), an approved device, or an unknown key (only allowed to enroll).
// A signature is good for 5 minutes either side of its time. There's no nonce store: a
// request replayed inside that window repeats an idempotent operation on the same body.

import { env } from "cloudflare:workers";
import { base64Decode, parsePublicKey, type SshKey, verifySshSig } from "./sshsig";
import { bucket, type Device, getDevice } from "./store";

const NAMESPACE = "dotfiles";
const SKEW_SECONDS = 300;
const MAX_BODY_BYTES = 64 * 1024 * 1024;

export type Caller =
  | { kind: "admin"; key: SshKey; name: string }
  | { kind: "device"; key: SshKey; device: Device }
  | { kind: "unknown"; key: SshKey };

export interface Authed {
  caller: Caller;
  bucket: R2Bucket;
  body: ArrayBuffer;
  sha256: string;
  ifNoneMatch: string | null;
}

export const json = (body: unknown, status = 200, headers: HeadersInit = {}) =>
  new Response(JSON.stringify(body, null, 2), {
    status,
    headers: { "Content-Type": "application/json", "Cache-Control": "private, no-store", ...headers },
  });

export const error = (status: number, message: string) => json({ error: message }, status);

async function sha256Hex(data: ArrayBuffer): Promise<string> {
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", data));
  return Array.from(digest, (b) => b.toString(16).padStart(2, "0")).join("");
}

/** The keys allowed to approve devices and publish bundles, from the DOTFILES_ADMIN_KEYS secret. */
async function adminKeys(): Promise<Map<string, string>> {
  const out = new Map<string, string>();
  for (const line of (env.DOTFILES_ADMIN_KEYS ?? "").split("\n")) {
    if (!line.trim() || line.trim().startsWith("#")) continue;
    try {
      const k = await parsePublicKey(line);
      out.set(k.fingerprint, k.comment || "admin");
    } catch {
      // A malformed line is skipped rather than locking every admin out.
    }
  }
  return out;
}

/** Verifies the request's signature and works out who sent it, or returns the error response. */
export async function authenticate(request: Request): Promise<Authed | Response> {
  const b = bucket();
  if (!b) return error(503, "dotfiles storage isn't configured (DOTFILES_BUCKET)");

  const time = request.headers.get("X-Dotfiles-Time") ?? "";
  const sig = request.headers.get("X-Dotfiles-Signature") ?? "";
  if (!/^\d+$/.test(time) || !sig) return error(401, "missing X-Dotfiles-Time / X-Dotfiles-Signature");
  if (Math.abs(Date.now() / 1000 - Number(time)) > SKEW_SECONDS) {
    return error(401, "signature time is more than 5 minutes off; check this machine's clock");
  }

  const length = Number(request.headers.get("Content-Length") ?? 0);
  if (length > MAX_BODY_BYTES) return error(413, "body too large");
  const body = await request.arrayBuffer();
  if (body.byteLength > MAX_BODY_BYTES) return error(413, "body too large");
  const sha256 = await sha256Hex(body);

  const message = ["dotfiles-v1", request.method, request.url, time, sha256].join("\n");
  let key: SshKey;
  try {
    key = await verifySshSig(base64Decode(sig), NAMESPACE, new TextEncoder().encode(message));
  } catch (e) {
    return error(401, `signature: ${(e as Error).message}`);
  }

  const rest = { bucket: b, body, sha256, ifNoneMatch: request.headers.get("If-None-Match") };
  const admin = (await adminKeys()).get(key.fingerprint);
  if (admin) return { caller: { kind: "admin", key, name: admin }, ...rest };
  const device = await getDevice(b, key.fingerprint);
  if (device) return { caller: { kind: "device", key, device }, ...rest };
  return { caller: { kind: "unknown", key }, ...rest };
}

export function callerName(c: Caller): string {
  return c.kind === "admin" ? c.name : c.kind === "device" ? c.device.name : c.key.fingerprint;
}

export function canRead(c: Caller, scope: string): boolean {
  return c.kind === "admin" || (c.kind === "device" && c.device.scopes.includes(scope));
}

export async function readJsonBody<T>(a: Authed): Promise<T | null> {
  try {
    return JSON.parse(new TextDecoder().decode(a.body)) as T;
  } catch {
    return null;
  }
}
