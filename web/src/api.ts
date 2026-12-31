// HTTP calls to the BeClip server. Cookies carry the session; the browser
// adds the Origin header that the server checks on changing requests.

import type { Item } from "./list";
import { assertionJSON, attestationJSON, creationOptions, requestOptions } from "./webauthn";

export class HTTPError extends Error {
  constructor(
    readonly status: number,
    message: string,
  ) {
    super(message);
  }
}

/** Called when the server answers 401: the session is gone. */
let onUnauthorized: () => void = () => {};

export function setUnauthorizedHandler(f: () => void): void {
  onUnauthorized = f;
}

async function call(method: string, path: string, body?: BodyInit, contentType?: string, more?: Record<string, string>): Promise<Response> {
  const headers: Record<string, string> = { ...more };
  if (contentType) headers["Content-Type"] = contentType;
  const res = await fetch(path, { method, body, headers, credentials: "same-origin" });
  if (res.ok) return res;
  let message = `request failed (${res.status})`;
  try {
    const j = (await res.json()) as { error?: string };
    if (j.error) message = j.error;
  } catch {
    // keep the generic message
  }
  if (res.status === 401 && !path.startsWith("/auth/")) onUnauthorized();
  throw new HTTPError(res.status, message);
}

export interface Page {
  items: Item[];
  next: string | null;
}

export async function listItems(before?: string | null, q?: string): Promise<Page> {
  const p = new URLSearchParams();
  if (before) p.set("before", before);
  if (q) p.set("q", q);
  const qs = p.toString();
  return (await call("GET", "/api/items" + (qs ? "?" + qs : ""))).json();
}

/** The header with a new item's note, as base64 of its UTF-8 text; none for a blank note. */
function noteHeader(note: string): Record<string, string> {
  if (note.trim() === "") return {};
  return { "X-Note": btoa(String.fromCharCode(...new TextEncoder().encode(note))) };
}

/** Adds a text, with a note unless that is blank. */
export async function createItem(text: string, note = ""): Promise<Item> {
  return (await call("POST", "/api/items", text, "text/plain; charset=utf-8", noteHeader(note))).json();
}

/** Uploads an image or file like createItem; the browser sets the multipart boundary. */
export async function createFile(file: File, note = ""): Promise<Item> {
  const form = new FormData();
  form.append("file", file, file.name);
  return (await call("POST", "/api/items", form, undefined, noteHeader(note))).json();
}

/** Changes flags or the note; an empty note removes it. */
export async function patchItem(id: string, patch: { pinned?: boolean; sensitive?: boolean; note?: string }): Promise<Item> {
  return (await call("PATCH", `/api/items/${encodeURIComponent(id)}`, JSON.stringify(patch), "application/json")).json();
}

export async function deleteItem(id: string): Promise<void> {
  await call("DELETE", `/api/items/${encodeURIComponent(id)}`);
}

export async function clearItems(): Promise<number> {
  return ((await (await call("DELETE", "/api/items")).json()) as { deleted: number }).deleted;
}

export async function createEnrollment(): Promise<{ link: string; expires_at: string }> {
  return (await call("POST", "/api/enrollments")).json();
}

export async function logout(): Promise<void> {
  await call("POST", "/auth/logout");
}

/** Signs in with a passkey. */
export async function login(): Promise<void> {
  const opts = await (await call("POST", "/auth/webauthn/login/begin")).json();
  const cred = (await navigator.credentials.get(requestOptions(opts))) as PublicKeyCredential | null;
  if (!cred) throw new Error("no passkey was chosen");
  await call("POST", "/auth/webauthn/login/finish", JSON.stringify(assertionJSON(cred)), "application/json");
}

/** Registers a passkey with an enrollment token, which also signs in. */
export async function register(token: string, label: string): Promise<void> {
  const opts = await (
    await call("POST", "/auth/webauthn/register/begin", JSON.stringify({ token, label }), "application/json")
  ).json();
  const cred = (await navigator.credentials.create(creationOptions(opts))) as PublicKeyCredential | null;
  if (!cred) throw new Error("no passkey was created");
  await call("POST", "/auth/webauthn/register/finish", JSON.stringify(attestationJSON(cred)), "application/json");
}
