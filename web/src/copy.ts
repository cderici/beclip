// Copying an item to the device clipboard. iOS Safari allows clipboard
// writes only during the click, so the write must start synchronously in
// the click handler: text that the list carries inline is written at once,
// and larger text is handed over as a promise inside a ClipboardItem.

import type { Item } from "./list";

export interface ClipboardEnv {
  clipboard: Pick<Clipboard, "writeText" | "write">;
  /** ClipboardItem, or undefined where the browser lacks it. */
  ClipboardItem: typeof ClipboardItem | undefined;
  fetch: typeof fetch;
  /** Converts an image to PNG, the one image type clipboards take reliably. */
  toPNG(image: Blob): Promise<Blob>;
}

export function browserClipboardEnv(): ClipboardEnv {
  return {
    clipboard: navigator.clipboard,
    ClipboardItem: typeof ClipboardItem === "undefined" ? undefined : ClipboardItem,
    fetch: (input, init) => fetch(input, init),
    toPNG: async (image) => {
      const bitmap = await createImageBitmap(image);
      const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
      canvas.getContext("2d")!.drawImage(bitmap, 0, 0);
      bitmap.close();
      return canvas.convertToBlob({ type: "image/png" });
    },
  };
}

export function rawURL(id: string): string {
  return `/api/items/${encodeURIComponent(id)}/raw`;
}

async function fetchText(env: ClipboardEnv, id: string): Promise<Blob> {
  const res = await env.fetch(rawURL(id), { credentials: "same-origin" });
  if (!res.ok) throw new Error(`could not load the item (${res.status})`);
  // Re-wrap so the blob's type is exactly the ClipboardItem key.
  return new Blob([await res.blob()], { type: "text/plain" });
}

async function fetchPNG(env: ClipboardEnv, item: Item): Promise<Blob> {
  const res = await env.fetch(rawURL(item.id), { credentials: "same-origin" });
  if (!res.ok) throw new Error(`could not load the image (${res.status})`);
  const blob = await res.blob();
  return item.mime === "image/png" ? new Blob([blob], { type: "image/png" }) : env.toPNG(blob);
}

/**
 * Starts copying item and returns the promise of the write. Call it
 * directly from the click handler, with no await before it. Images are
 * written as PNG; files are downloaded, not copied.
 */
export function copyItem(item: Item, env: ClipboardEnv): Promise<void> {
  if (item.kind === "image") {
    if (env.ClipboardItem === undefined) return Promise.reject(new Error("this browser can't copy images"));
    return env.clipboard.write([new env.ClipboardItem({ "image/png": fetchPNG(env, item) })]);
  }
  if (item.kind !== "text") return Promise.reject(new Error("files are downloaded, not copied"));
  if (item.text !== undefined) {
    return env.clipboard.writeText(item.text);
  }
  if (env.ClipboardItem !== undefined) {
    return env.clipboard.write([new env.ClipboardItem({ "text/plain": fetchText(env, item.id) })]);
  }
  return fetchText(env, item.id)
    .then((blob) => blob.text())
    .then((text) => env.clipboard.writeText(text));
}
