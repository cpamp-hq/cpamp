/**
 * UTF-8 encoding and SHA-256 hex digest helpers backed by Web Crypto.
 */

export function encodeUtf8(text: string): Uint8Array {
  return new TextEncoder().encode(text);
}

export function utf8ByteLength(text: string): number {
  return encodeUtf8(text).byteLength;
}

export function bytesToHex(bytes: Uint8Array): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 1) {
    out += bytes[i].toString(16).padStart(2, '0');
  }
  return out;
}

function toArrayBufferSlice(input: string | Uint8Array | ArrayBuffer): ArrayBuffer {
  if (input instanceof ArrayBuffer) {
    return input;
  }
  const bytes = typeof input === 'string' ? encodeUtf8(input) : input;
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  return copy.buffer;
}

/**
 * Computes a lowercase 64-character SHA-256 hex digest via Web Crypto.
 * Throws if `crypto.subtle` is unavailable instead of silently skipping verification.
 */
export async function sha256Hex(input: string | Uint8Array | ArrayBuffer): Promise<string> {
  const subtle = globalThis.crypto?.subtle;
  if (!subtle || typeof subtle.digest !== 'function') {
    throw new Error('Web Crypto SHA-256 (crypto.subtle.digest) is unavailable');
  }
  const buffer = toArrayBufferSlice(input);
  const digest = await subtle.digest('SHA-256', buffer);
  return bytesToHex(new Uint8Array(digest));
}
