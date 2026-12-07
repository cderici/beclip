// Sharing an item to another app with the browser's share sheet (the Web
// Share API). The browser and the network are passed in, so the sequence
// can be tested without a browser.

import { rawURL } from "./copy";
import type { Item } from "./list";

// Chrome shares only these files, by extension and by exact media type
// (chrome/browser/webshare/share_service_impl.cc and Android's
// ShareServiceImpl.java), at most 50 MiB, and text of at most 120 KiB on
// Android. canShare doesn't check any of this, so the page does.
const permittedExtensions = new Set([
  "avif", "bmp", "css", "csv", "ehtml", "flac", "gif", "htm", "html", "ico", "jfif", "jpeg", "jpg", "m4a",
  "m4v", "mp3", "mp4", "mpeg", "mpg", "oga", "ogg", "ogm", "ogv", "opus", "pdf", "pjp", "pjpeg", "png",
  "shtm", "shtml", "svg", "svgz", "text", "tif", "tiff", "txt", "wav", "weba", "webm", "webp", "xbm",
]);
const permittedTypes = new Set([
  "application/pdf", "audio/flac", "audio/mp3", "audio/mpeg", "audio/ogg", "audio/wav", "audio/webm",
  "audio/x-m4a", "image/avif", "image/bmp", "image/gif", "image/jpeg", "image/png", "image/svg+xml",
  "image/tiff", "image/webp", "image/x-icon", "image/x-ms-bmp", "image/x-xbitmap",
  "text/comma-separated-values", "text/css", "text/csv", "text/html", "text/plain", "video/mp4",
  "video/mpeg", "video/ogg", "video/webm",
]);
const maxFileBytes = 50 * 1024 * 1024;
export const maxTextLength = 120 * 1024;

/** The extension an image gets when its name has no permitted one. */
const imageExtensions: Record<string, string> = { "image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp" };

/** The extension Android sees: after the last dot that isn't the first character. */
function extensionOf(name: string): string | null {
  const dot = name.lastIndexOf(".");
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : null;
}

/** Android's rules for a shared file name, apart from the extension list. */
function safeName(name: string): boolean {
  return name !== "" && !name.includes("..") && !/[/\\]/.test(name) && name === name.trim() && !name.endsWith(".");
}

/**
 * The name and type to share an image or file under, or the reason the
 * browser won't share it. An image without a permitted extension gets the
 * one of its type; a file's name is never changed.
 */
export function shareFile(item: Item): { name: string; type: string } | string {
  let name = item.name ?? "";
  const ext = extensionOf(name);
  if (item.kind === "image" && (ext === null || !permittedExtensions.has(ext)) && imageExtensions[item.mime]) {
    name = `${name}.${imageExtensions[item.mime]}`;
  }
  const finalExt = extensionOf(name);
  if (finalExt === null) return "This browser can't share files without an extension; use Download";
  if (!safeName(name)) return "This browser can't share a file with this name; use Download";
  if (!permittedExtensions.has(finalExt)) return `This browser can't share .${finalExt} files; use Download`;
  if (!permittedTypes.has(item.mime)) return `This browser can't share ${item.mime} files; use Download`;
  if (item.size > maxFileBytes) return "This browser can't share files over 50 MiB; use Download";
  return { name, type: item.mime };
}

export interface ShareEnv {
  share(data: ShareData): Promise<void>;
  canShare(data: ShareData): boolean;
  /** Whether the click that started the share still counts (5 s in Chrome). */
  isActive(): boolean;
  fetch: typeof fetch;
  makeFile(blob: Blob, name: string, type: string): File;
}

/** The browser's share function, or null where there is none (no button then). */
export function browserShareEnv(): ShareEnv | null {
  if (typeof navigator.share !== "function") return null;
  return {
    share: (data) => navigator.share(data),
    canShare: (data) => (typeof navigator.canShare === "function" ? navigator.canShare(data) : false),
    isActive: () => navigator.userActivation?.isActive ?? true,
    fetch: (input, init) => fetch(input, init),
    makeFile: (blob, name, type) => new File([blob], name, { type }),
  };
}

/** Whether the browser shares files at all (Firefox on Android shares only text). */
export function filesShareable(env: ShareEnv): boolean {
  try {
    return env.canShare({ files: [env.makeFile(new Blob(["x"]), "a.txt", "text/plain")] });
  } catch {
    return false;
  }
}

/** One item's fetched share data, kept for a second tap; and the item being fetched. */
export class ShareSlot {
  private id: string | null = null;
  private data: ShareData | null = null;
  /** The item whose share data is being downloaded, if any. */
  loading: string | null = null;

  take(id: string): ShareData | null {
    return this.id === id ? this.data : null;
  }

  keep(id: string, data: ShareData): void {
    this.id = id;
    this.data = data;
  }

  clear(): void {
    this.id = null;
    this.data = null;
  }

  /** Forgets the kept data when its item is no longer in the list. */
  clearUnless(ids: Set<string>): void {
    if (this.id !== null && !ids.has(this.id)) this.clear();
  }
}

async function fetchBlob(env: ShareEnv, item: Item): Promise<Blob> {
  const res = await env.fetch(rawURL(item.id), { credentials: "same-origin" });
  if (!res.ok) throw new Error(`could not load the item (${res.status})`);
  return res.blob();
}

function errorName(e: unknown): string {
  return typeof e === "object" && e !== null && "name" in e ? String((e as { name: unknown }).name) : "";
}

/**
 * Shares item. Inline text goes to the share sheet at once, inside the
 * click; large text and files are fetched first. If the click no longer
 * counts after the fetch, the data is kept and the result is "again": the
 * user taps again, which shares it at once. Files the browser won't share
 * are refused before any fetch. "cancelled": the share sheet was closed.
 * "loading": a tap while this item's download still runs (no second one).
 */
export async function shareItem(item: Item, env: ShareEnv, slot: ShareSlot): Promise<"shared" | "cancelled" | "again" | "loading"> {
  let data = slot.take(item.id);
  if (data === null && slot.loading === item.id) return "loading";
  if (data === null) {
    if (item.kind === "text" && item.text !== undefined) {
      data = { text: item.text };
    } else {
      const file = item.kind === "text" ? null : shareFile(item);
      if (typeof file === "string") throw new Error(file);
      slot.loading = item.id;
      try {
        if (file === null) {
          const text = await (await fetchBlob(env, item)).text();
          data = text.length <= maxTextLength
            ? { text }
            : { files: [env.makeFile(new Blob([text]), `beclip-${item.id.slice(0, 8).toLowerCase()}.txt`, "text/plain")] };
        } else {
          data = { files: [env.makeFile(await fetchBlob(env, item), file.name, file.type)] };
        }
      } finally {
        if (slot.loading === item.id) slot.loading = null;
      }
      if (data.files && !env.canShare(data)) throw new Error("this browser can't share files");
      if (!env.isActive()) {
        slot.keep(item.id, data);
        return "again";
      }
    }
  }
  try {
    await env.share(data);
  } catch (e) {
    slot.clear();
    if (errorName(e) === "AbortError") return "cancelled";
    if (errorName(e) === "NotAllowedError") throw new Error("this browser refused to share this item");
    throw e;
  }
  slot.clear();
  return "shared";
}
