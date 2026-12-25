// Verifies OpenSSH signatures (`ssh-keygen -Y sign`, the SSHSIG format in OpenSSH's
// PROTOCOL.sshsig) with WebCrypto, so a device proves itself with the SSH key it already
// has. Only ssh-ed25519 keys are accepted: every device the dotfiles tool sets up has one.

const MAGIC = new TextEncoder().encode("SSHSIG");
// Backed by a plain ArrayBuffer, which is what WebCrypto accepts.
type Bytes = Uint8Array<ArrayBuffer>;

const HASHES: Record<string, string> = { sha256: "SHA-256", sha512: "SHA-512" };

export interface SshKey {
  /** The wire-format public key blob (string "ssh-ed25519", string key). */
  blob: Bytes;
  /** The raw 32-byte Ed25519 key. */
  raw: Bytes;
  /** `SHA256:...`, the same fingerprint `ssh-keygen -lf` prints. */
  fingerprint: string;
  /** `ssh-ed25519 AAAA...`, without a comment. */
  line: string;
}

class Reader {
  private pos = 0;
  constructor(private buf: Bytes) {}

  bytes(n: number): Bytes {
    if (this.pos + n > this.buf.length) throw new Error("truncated");
    const out = this.buf.subarray(this.pos, this.pos + n);
    this.pos += n;
    return out;
  }
  uint32(): number {
    const b = this.bytes(4);
    return ((b[0] << 24) | (b[1] << 16) | (b[2] << 8) | b[3]) >>> 0;
  }
  string(): Bytes {
    return this.bytes(this.uint32());
  }
  text(): string {
    return new TextDecoder().decode(this.string());
  }
  done(): boolean {
    return this.pos === this.buf.length;
  }
}

function sshString(data: Bytes): Bytes {
  const out = new Uint8Array(4 + data.length);
  new DataView(out.buffer).setUint32(0, data.length);
  out.set(data, 4);
  return out;
}

function concat(...parts: Bytes[]): Bytes {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let at = 0;
  for (const p of parts) {
    out.set(p, at);
    at += p.length;
  }
  return out;
}

function equal(a: Bytes, b: Bytes): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}

export function base64Decode(s: string): Bytes {
  const bin = atob(s.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

function base64Encode(b: Bytes): string {
  return btoa(String.fromCharCode(...b));
}

async function keyFromBlob(blob: Bytes): Promise<SshKey> {
  const r = new Reader(blob);
  const type = r.text();
  if (type !== "ssh-ed25519") throw new Error(`unsupported key type ${type} (ssh-ed25519 only)`);
  const raw = r.string();
  if (raw.length !== 32 || !r.done()) throw new Error("malformed ssh-ed25519 key");
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", blob));
  return {
    blob,
    raw,
    fingerprint: "SHA256:" + base64Encode(digest).replace(/=+$/, ""),
    line: "ssh-ed25519 " + base64Encode(blob),
  };
}

/** Parses an authorized_keys-style line: `ssh-ed25519 AAAA... [comment]`. */
export async function parsePublicKey(line: string): Promise<SshKey & { comment: string }> {
  const [type, b64, ...comment] = line.trim().split(/\s+/);
  if (type !== "ssh-ed25519" || !b64) throw new Error("expected an `ssh-ed25519 AAAA...` public key");
  const key = await keyFromBlob(base64Decode(b64));
  return { ...key, comment: comment.join(" ") };
}

/**
 * Verifies a binary SSHSIG blob (the base64 between the armor lines of `ssh-keygen -Y sign`
 * output) over `message` in `namespace`, and returns the key that signed it.
 * Throws if the signature is malformed, in another namespace, or doesn't verify.
 */
export async function verifySshSig(
  sigBlob: Bytes,
  namespace: string,
  message: Bytes,
): Promise<SshKey> {
  const r = new Reader(sigBlob);
  if (!equal(r.bytes(6), MAGIC)) throw new Error("not an SSHSIG signature");
  if (r.uint32() !== 1) throw new Error("unsupported SSHSIG version");
  const key = await keyFromBlob(r.string());
  const ns = r.string();
  const reserved = r.string();
  const hashName = r.text();
  const sig = new Reader(r.string());
  if (!r.done()) throw new Error("trailing data after signature");

  if (new TextDecoder().decode(ns) !== namespace) throw new Error("signature is for another namespace");
  const hash = HASHES[hashName];
  if (!hash) throw new Error(`unsupported hash ${hashName}`);
  if (sig.text() !== "ssh-ed25519") throw new Error("signature type doesn't match the key");
  const rawSig = sig.string();
  if (rawSig.length !== 64 || !sig.done()) throw new Error("malformed ed25519 signature");

  // What the key actually signed: the preamble, namespace, reserved and hash name, then
  // the hash of the message (not the message itself).
  const digest = new Uint8Array(await crypto.subtle.digest(hash, message));
  const signed = concat(
    MAGIC,
    sshString(ns),
    sshString(reserved),
    sshString(new TextEncoder().encode(hashName)),
    sshString(digest),
  );
  const pub = await crypto.subtle.importKey("raw", key.raw, { name: "Ed25519" }, false, ["verify"]);
  if (!(await crypto.subtle.verify({ name: "Ed25519" }, pub, rawSig, signed))) {
    throw new Error("bad signature");
  }
  return key;
}
