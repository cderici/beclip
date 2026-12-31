// Shares from other apps (the Web Share Target). The service worker reads
// a share and keeps it in Cache Storage; the page uploads it part by part
// with the user's session. This module is used by both, so it touches only
// what a worker and a page both have: FormData, Blob, Response and Cache.

export interface SharedFile {
  name: string;
  type: string;
  body: Blob;
}

export interface Share {
  title: string;
  text: string;
  url: string;
  files: SharedFile[];
}

/** Reads a share form. An empty file part (no name) is not a file. */
export function readShare(form: FormData): Share {
  const str = (key: string) => {
    const v = form.get(key);
    return typeof v === "string" ? v : "";
  };
  const files: SharedFile[] = [];
  for (const v of form.getAll("file")) {
    if (typeof v === "string" || v.name === "") continue;
    files.push({ name: v.name, type: v.type, body: v });
  }
  return { title: str("title"), text: str("text"), url: str("url"), files };
}

/**
 * The text item of a share: title, text and URL in that order, leaving out
 * empty parts and a part already contained in an earlier one (Android puts
 * links into the text, so the URL often repeats it). Parts stay unchanged.
 */
export function shareText(title: string, text: string, url: string): string {
  const kept: string[] = [];
  for (const part of [title, text, url]) {
    if (part.trim() === "" || kept.some((k) => k.includes(part))) continue;
    kept.push(part);
  }
  return kept.join("\n");
}

/** The part of the Cache interface used here. */
export interface CacheLike {
  match(key: string): Promise<Response | undefined>;
  put(key: string, res: Response): Promise<void>;
  delete(key: string): Promise<boolean>;
  keys(): Promise<ReadonlyArray<{ url: string }>>;
}

/** The Cache Storage that the worker and the page share. */
export const shareCacheName = "beclip-share";

const prefix = "/share/";

/** A store older than this without its meta entry was killed midway. */
const orphanAge = 5 * 60 * 1000;

interface Meta {
  id: string;
  text: boolean;
  files: number[];
}

/** One part still to upload: the text, or one file. */
export type PendingPart =
  | { kind: "text"; key: string; text: string }
  | { kind: "file"; key: string; name: string; type: string; body: Blob };

export interface Pending {
  /** When the share arrived, in milliseconds since the epoch (from its id). */
  at: number;
  parts: PendingPart[];
  /** The user's note for the items of this share, "" for none. */
  note: string;
  /**
   * Sets the note and keeps it with the share, so it is still there when
   * the upload is interrupted and the rest is asked about again.
   */
  keepNote(note: string): Promise<void>;
  /** Forgets a part after its upload; the share ends with its last part. */
  done(part: PendingPart): Promise<void>;
}

function pathOf(url: string): string {
  return new URL(url, "http://cache.invalid").pathname;
}

/** The share entries by share id. */
async function sharesInCache(cache: CacheLike): Promise<Map<string, string[]>> {
  const byId = new Map<string, string[]>();
  for (const r of await cache.keys()) {
    const p = pathOf(r.url);
    if (!p.startsWith(prefix)) continue;
    const id = p.slice(prefix.length).split("/")[0] ?? "";
    const keys = byId.get(id);
    if (keys) keys.push(p);
    else byId.set(id, [p]);
  }
  return byId;
}

/** A share id that sorts by time: milliseconds in base 36, then random characters. */
export function shareID(now: number): string {
  return now.toString(36).padStart(10, "0") + "-" + Math.random().toString(36).slice(2, 10);
}

function timeOf(id: string): number {
  return parseInt(id.split("-")[0] ?? "", 36);
}

/**
 * Keeps a share next to any others still waiting. Its parts are written
 * first and its meta entry last, so a share without meta is either still
 * being written or was cut off; the cut-off ones (older than a few
 * minutes) are removed here.
 */
export async function storeShare(cache: CacheLike, share: Share, now: number = Date.now()): Promise<void> {
  for (const [id, keys] of await sharesInCache(cache)) {
    const hasMeta = keys.some((k) => k.endsWith("/meta"));
    // abs: a clock set back after the store must not keep its leftovers.
    if (!hasMeta && !(Math.abs(now - timeOf(id)) < orphanAge)) for (const k of keys) await cache.delete(k);
  }
  const id = shareID(now);
  const base = `${prefix}${id}/`;
  const written: string[] = [];
  const put = async (key: string, res: Response) => {
    written.push(key);
    await cache.put(key, res);
  };
  try {
    const text = shareText(share.title, share.text, share.url);
    if (text !== "") {
      await put(base + "text", new Response(text, { headers: { "Content-Type": "text/plain; charset=utf-8" } }));
    }
    for (const [i, f] of share.files.entries()) {
      const headers = { "Content-Type": f.type || "application/octet-stream", "X-Name": encodeURIComponent(f.name), "X-Type": f.type };
      await put(`${base}file/${i}`, new Response(f.body, { headers }));
    }
    const meta: Meta = { id, text: text !== "", files: share.files.map((_, i) => i) };
    await put(base + "meta", new Response(JSON.stringify(meta), { headers: { "Content-Type": "application/json" } }));
  } catch (e) {
    // A failed store (e.g. the storage is full) removes what it wrote.
    for (const k of written) await cache.delete(k).catch(() => false);
    throw e;
  }
}

/** Tells whether a complete share is waiting, without reading it. */
export async function hasPendingShare(cache: CacheLike): Promise<boolean> {
  for (const keys of (await sharesInCache(cache)).values()) if (keys.some((k) => k.endsWith("/meta"))) return true;
  return false;
}

/**
 * Returns every complete share still waiting, oldest first, each with the
 * parts still to upload (text first, then the files). Entries of a share
 * without meta are left alone: it may still be being written.
 */
export async function pendingShares(cache: CacheLike): Promise<Pending[]> {
  const out: Pending[] = [];
  const shares = [...(await sharesInCache(cache)).entries()].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  for (const [id, keys] of shares) {
    const base = `${prefix}${id}/`;
    const metaKey = base + "meta";
    const noteKey = base + "note";
    if (!keys.includes(metaKey)) continue;
    let meta: Meta;
    try {
      meta = JSON.parse(await (await cache.match(metaKey))!.text()) as Meta;
      if (meta.id !== id || !Array.isArray(meta.files)) throw new Error("bad meta");
    } catch {
      // Meta is written last and whole, so this is damage: drop the share.
      for (const k of keys) await cache.delete(k);
      continue;
    }
    const parts: PendingPart[] = [];
    if (meta.text) {
      const res = await cache.match(base + "text");
      if (res) parts.push({ kind: "text", key: base + "text", text: await res.text() });
    }
    for (const i of meta.files) {
      const key = `${base}file/${i}`;
      const res = await cache.match(key);
      if (!res) continue; // uploaded before the app was closed
      const name = decodeURIComponent(res.headers.get("X-Name") ?? "");
      parts.push({ kind: "file", key, name, type: res.headers.get("X-Type") ?? "", body: await res.blob() });
    }
    // Meta goes last: a share with meta is found again and cleaned up here.
    const forget = async () => {
      await cache.delete(noteKey);
      await cache.delete(metaKey);
    };
    if (parts.length === 0) {
      await forget();
      continue;
    }
    let left = parts.length;
    out.push({
      at: timeOf(id),
      parts,
      note: (await (await cache.match(noteKey))?.text()) ?? "",
      async keepNote(note) {
        this.note = note;
        try {
          if (note === "") await cache.delete(noteKey);
          else await cache.put(noteKey, new Response(note, { headers: { "Content-Type": "text/plain; charset=utf-8" } }));
        } catch {
          // The storage is full: the note goes with this upload only, and
          // an older one must not come back.
          await cache.delete(noteKey).catch(() => false);
        }
      },
      done: async (part) => {
        await cache.delete(part.key);
        if (--left === 0) await forget();
      },
    });
  }
  return out;
}
