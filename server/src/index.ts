// The dotfiles server: hands bundles (tools, shell config, macOS settings) to machines that sign
// their requests with an allowed SSH key. Bundles are published by `dotfiles publish`; the
// client is internal/app/server.go, which signs what src/auth.ts checks.
//
//   GET    /                           public  page with the install commands
//   GET    /install                    public  installer (sh, or PowerShell when it asks)
//   POST   /enroll                     any key {name, os}: ask to be let in, get a code
//   GET    /me                         any key what this key may do
//   GET    /bundles                    device  bundles it can read, with their sha256
//   GET    /bundles/<scope>/<platform> device  download (If-None-Match "<sha256>": 304)
//   PUT    /bundles/<scope>/<platform> admin   publish a .tar.gz
//   POST   /approve                    admin   {code, scopes, name?}: let a waiting key in
//   GET    /devices                    admin   allowed and waiting devices
//   POST   /devices                    admin   {name, publicKey, scopes}: allow a key directly
//   PATCH  /devices/<name>             admin   {scopes}
//   DELETE /devices/<name>             admin   revoke

import { type Authed, authenticate, callerName, canRead, error, json, readJsonBody } from "./auth";
import { install } from "./install";
import { page } from "./page";
import { parseScopes } from "./scopes";
import { parsePublicKey, type SshKey } from "./sshsig";
import * as store from "./store";

type Route = (a: Authed, ctx: ExecutionContext, ...params: string[]) => Promise<Response>;

const BAD_NAME = "name: letters, digits, '.', '_' or '-' (up to 64)";

const enroll: Route = async (a) => {
  const { caller } = a;
  if (caller.kind === "admin") return error(400, "admin keys don't need to enroll");
  if (caller.kind === "device") return approved(caller.device, caller.key);
  const body = (await readJsonBody<{ name?: string; os?: string }>(a)) ?? {};
  const name = body.name ?? "";
  if (!store.NAME_PATTERN.test(name)) return error(400, BAD_NAME);
  const os = typeof body.os === "string" ? body.os.slice(0, 32) : undefined;
  const p = await store.createPending(a.bucket, caller.key, name, os);
  return json({ status: "pending", code: p.code, fingerprint: p.fingerprint, expiresAt: p.expiresAt }, 202);
};

const approved = ({ name, scopes }: store.Device, key: SshKey) =>
  json({ status: "approved", name, scopes, fingerprint: key.fingerprint });

const me: Route = async (a, ctx) => {
  const { caller } = a;
  const { fingerprint } = caller.key;
  if (caller.kind === "admin") return json({ status: "admin", name: caller.name, fingerprint });
  if (caller.kind === "device") {
    ctx.waitUntil(store.touchDevice(a.bucket, caller.device));
    return approved(caller.device, caller.key);
  }
  const p = (await store.listPending(a.bucket)).find((x) => x.fingerprint === fingerprint);
  return p
    ? json({ status: "pending", code: p.code, fingerprint, expiresAt: p.expiresAt }, 403)
    : json({ status: "unknown", fingerprint }, 403);
};

const listBundles: Route = async (a, ctx) => {
  const { caller } = a;
  if (caller.kind === "unknown") return error(403, "this key isn't approved; enroll first");
  if (caller.kind === "device") ctx.waitUntil(store.touchDevice(a.bucket, caller.device));
  const bundles = (await store.listBundles(a.bucket)).filter((b) => canRead(caller, b.scope));
  return json({ bundles });
};

const getBundle: Route = async (a, ctx, scope, platform) => {
  if (!canRead(a.caller, scope)) return error(403, `this key can't read ${scope}`);
  if (a.caller.kind === "device") ctx.waitUntil(store.touchDevice(a.bucket, a.caller.device));
  const bundle = await store.getBundle(a.bucket, scope, platform);
  if (!bundle) return error(404, `nothing published for ${scope} on ${platform} yet`);
  const etag = `"${bundle.info.sha256}"`;
  const headers = { ETag: etag, "Cache-Control": "private, no-store" };
  if (a.ifNoneMatch === etag) {
    await bundle.body.cancel();
    return new Response(null, { status: 304, headers });
  }
  return new Response(bundle.body, { headers: { ...headers, "Content-Type": "application/gzip" } });
};

const putBundle: Route = async (a, _ctx, scope, platform) => {
  if (!store.SCOPE_PATTERN.test(scope)) return error(400, "scope: lowercase letters, digits and '-'");
  if (!store.PLATFORMS.includes(platform)) return error(400, `platform: one of ${store.PLATFORMS.join(", ")}`);
  if (a.body.byteLength === 0) return error(400, "empty bundle");
  return json(await store.putBundle(a.bucket, scope, platform, a.body, a.sha256, callerName(a.caller)), 201);
};

/** Saves a device, unless its name is already another key's. */
async function allow(a: Authed, d: Omit<store.Device, "addedAt" | "addedBy">): Promise<Response> {
  if (!store.NAME_PATTERN.test(d.name)) return error(400, BAD_NAME);
  const clash = (await store.listDevices(a.bucket)).some((x) => x.name === d.name && x.fingerprint !== d.fingerprint);
  if (clash) return error(409, `a device named ${d.name} already exists; use another name or revoke it first`);
  const old = await store.getDevice(a.bucket, d.fingerprint);
  const device = { addedAt: new Date().toISOString(), addedBy: callerName(a.caller), ...old, ...d };
  await store.putDevice(a.bucket, device);
  return json(device, old ? 200 : 201);
}

const approve: Route = async (a) => {
  const body = (await readJsonBody<{ code?: string; name?: string; scopes?: unknown }>(a)) ?? {};
  const p = body.code ? await store.getPending(a.bucket, body.code) : null;
  if (!p) return error(404, "no pending enrollment with that code (they expire after 15 minutes)");
  const scopes = parseScopes(body.scopes);
  if (typeof scopes === "string") return error(400, scopes);
  const res = await allow(a, {
    name: body.name ?? p.name,
    fingerprint: p.fingerprint,
    publicKey: p.publicKey,
    scopes,
    os: p.os,
  });
  if (res.ok) await store.deletePending(a.bucket, p);
  return res;
};

const listDevices: Route = async (a) => {
  const [devices, pending] = await Promise.all([store.listDevices(a.bucket), store.listPending(a.bucket)]);
  devices.sort((x, y) => x.name.localeCompare(y.name));
  return json({ devices, pending });
};

const addDevice: Route = async (a) => {
  const body = (await readJsonBody<{ name?: string; publicKey?: string; scopes?: unknown }>(a)) ?? {};
  const scopes = parseScopes(body.scopes);
  if (typeof scopes === "string") return error(400, scopes);
  let key;
  try {
    key = await parsePublicKey(body.publicKey ?? "");
  } catch (e) {
    return error(400, `publicKey: ${(e as Error).message}`);
  }
  return allow(a, { name: body.name ?? key.comment, fingerprint: key.fingerprint, publicKey: key.line, scopes });
};

const patchDevice: Route = async (a, _ctx, name) => {
  const device = (await store.listDevices(a.bucket)).find((d) => d.name === name);
  if (!device) return error(404, `no device named ${name}`);
  const scopes = parseScopes((await readJsonBody<{ scopes?: unknown }>(a))?.scopes);
  if (typeof scopes === "string") return error(400, scopes);
  await store.putDevice(a.bucket, { ...device, scopes });
  return json({ ...device, scopes });
};

const revokeDevice: Route = async (a, _ctx, name) => {
  const device = (await store.listDevices(a.bucket)).find((d) => d.name === name);
  if (!device) return error(404, `no device named ${name}`);
  await store.deleteDevice(a.bucket, device);
  return json({ revoked: device.name, fingerprint: device.fingerprint });
};

// Who may call each route: "key" is any valid signature (the handler narrows it further).
const routes: [method: string, path: RegExp, who: "key" | "admin", run: Route][] = [
  ["POST", /^\/enroll$/, "key", enroll],
  ["GET", /^\/me$/, "key", me],
  ["GET", /^\/bundles$/, "key", listBundles],
  ["GET", /^\/bundles\/([^/]+)\/([^/]+)$/, "key", getBundle],
  ["PUT", /^\/bundles\/([^/]+)\/([^/]+)$/, "admin", putBundle],
  ["POST", /^\/approve$/, "admin", approve],
  ["GET", /^\/devices$/, "admin", listDevices],
  ["POST", /^\/devices$/, "admin", addDevice],
  ["PATCH", /^\/devices\/([^/]+)$/, "admin", patchDevice],
  ["DELETE", /^\/devices\/([^/]+)$/, "admin", revokeDevice],
];

/** This server's address for the install commands: always https, except when run locally. */
function serverUrl(url: URL): string {
  return /(^|\.)localhost$/.test(url.hostname) ? url.origin : `https://${url.host}`;
}

export default {
  async fetch(request, _env, ctx) {
    const url = new URL(request.url);
    if (request.method === "GET" || request.method === "HEAD") {
      if (url.pathname === "/") return page(serverUrl(url));
      if (url.pathname === "/install") return install(request, serverUrl(url));
    }
    for (const [method, path, who, run] of routes) {
      const m = request.method === method && path.exec(url.pathname);
      if (!m) continue;
      const a = await authenticate(request);
      if (a instanceof Response) return a;
      if (who === "admin" && a.caller.kind !== "admin") return error(403, "admin only");
      return run(a, ctx, ...m.slice(1));
    }
    return error(404, "not found");
  },
} satisfies ExportedHandler<Cloudflare.Env>;
