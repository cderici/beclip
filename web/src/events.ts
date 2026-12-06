// The live event stream. EventSource reconnects by itself after a dropped
// connection (onReconnecting reports that), but gives up for good on any
// non-200 answer (a 401 after logout, or a 502 while the server restarts).
// onClosed reports that, and the controller decides whether to reconnect.

import type { ItemEvent } from "./list";

export interface StreamHandlers {
  /** The stream is (re)connected: reload the list. */
  onOpen(): void;
  onEvent(ev: ItemEvent): void;
  /** The connection dropped; EventSource is retrying by itself. */
  onReconnecting(): void;
  /** The server refused the stream. */
  onClosed(): void;
}

export function parseEvent(type: string, data: string): ItemEvent | null {
  try {
    const d = JSON.parse(data);
    switch (type) {
      case "item.created":
      case "item.updated":
        return { type, item: d };
      case "item.deleted":
        return Array.isArray(d.ids) ? { type, ids: d.ids } : null;
    }
  } catch {
    // ignore malformed data
  }
  return null;
}

export function openStream(h: StreamHandlers): EventSource {
  const es = new EventSource("/api/events");
  es.onopen = () => h.onOpen();
  for (const type of ["item.created", "item.updated", "item.deleted"]) {
    es.addEventListener(type, (e) => {
      const ev = parseEvent(type, (e as MessageEvent<string>).data);
      if (ev) h.onEvent(ev);
    });
  }
  es.onerror = () => {
    if (es.readyState === EventSource.CLOSED) h.onClosed();
    else if (es.readyState === EventSource.CONNECTING) h.onReconnecting();
  };
  return es;
}
