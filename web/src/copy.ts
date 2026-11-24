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
}

export function browserClipboardEnv(): ClipboardEnv {
  return {
    clipboard: navigator.clipboard,
    ClipboardItem: typeof ClipboardItem === "undefined" ? undefined : ClipboardItem,
    fetch: (input, init) => fetch(input, init),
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

/**
 * Starts copying item and returns the promise of the write. Call it
 * directly from the click handler, with no await before it.
 */
export function copyItem(item: Item, env: ClipboardEnv): Promise<void> {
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
