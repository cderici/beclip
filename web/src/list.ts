// The list state of the page: items in list order (pinned first, then
// newest first), kept in step with live events. Pure: no DOM, no network.

export interface Item {
  id: string;
  kind: string;
  mime: string;
  size: number;
  created_at: string;
  pinned: boolean;
  sensitive: boolean;
  expires_at: string | null;
  text?: string;
  preview?: string;
  /** File name of an image or file. */
  name?: string;
  /** The user's note; absent when there is none. */
  note?: string;
}

export type ItemEvent =
  | { type: "item.created" | "item.updated"; item: Item }
  | { type: "item.deleted"; ids: string[] };

/**
 * The list order, as the server pages it: pinned items first, then newest
 * first. IDs are ULIDs, so string order is time order.
 */
export function cmp(a: Item, b: Item): number {
  if (a.pinned !== b.pinned) return a.pinned ? -1 : 1;
  return a.id < b.id ? 1 : a.id > b.id ? -1 : 0;
}

/**
 * ListState holds the loaded items in list order. Events are full rows or
 * deletions, so applying one again after a fetch that already reflects it
 * changes nothing; that is what makes the buffering below correct.
 */
export class ListState {
  /** In list order (see cmp). */
  items: Item[] = [];
  /** Cursor for the next page, or null when everything is loaded. */
  next: string | null = null;
  /**
   * The last item of the newest fetched page: the server's next page
   * starts after it. Items that sort after it are left to that page.
   */
  private boundary: Item | null = null;
  /**
   * In search mode, live creations and updates of items not loaded are
   * ignored until the next search.
   */
  searching = false;
  /**
   * False until the first page arrives (and again after clear), so the
   * page can tell "still loading" from "empty".
   */
  loaded = false;

  private resetting = false;
  private held: ItemEvent[] = [];
  private paging = false;
  private seenDuringPage: ItemEvent[] = [];

  /**
   * Starts a reload: events are held until finishReset or cancelReset.
   * Starting again while a reload runs keeps the events already held.
   * A page fetch in flight is abandoned.
   */
  beginReset(): void {
    if (!this.resetting) this.held = [];
    this.resetting = true;
    this.paging = false;
    this.seenDuringPage = [];
  }

  /**
   * Replaces the whole list with a fresh first page, drops later pages, and
   * then applies the held events in order.
   */
  finishReset(page: Item[], next: string | null): void {
    this.items = [...page].sort(cmp);
    this.next = next;
    this.boundary = page[page.length - 1] ?? null;
    this.loaded = true;
    this.releaseHeld();
  }

  /** True while a reload runs (between beginReset and its finish or cancel). */
  get reloading(): boolean {
    return this.resetting;
  }

  /** Empties the list and forgets every held or remembered event. */
  clear(): void {
    this.items = [];
    this.next = null;
    this.boundary = null;
    this.loaded = false;
    this.resetting = false;
    this.held = [];
    this.paging = false;
    this.seenDuringPage = [];
  }

  /** Abandons a reload (for example when the request failed). */
  cancelReset(): void {
    this.releaseHeld();
  }

  private releaseHeld(): void {
    this.resetting = false;
    const held = this.held;
    this.held = [];
    for (const ev of held) this.apply(ev);
  }

  /**
   * Starts fetching the next page. Events keep applying at once and are
   * also remembered, so finishPage can apply them again on top of the page.
   */
  beginPage(): void {
    this.paging = true;
    this.seenDuringPage = [];
  }

  /**
   * Adds the next page below the loaded items, then applies again the
   * events seen during the fetch, so a row the page brought back stale
   * (deleted or changed meanwhile) is corrected.
   */
  finishPage(page: Item[], next: string | null): void {
    const byId = new Map(this.items.map((it) => [it.id, it]));
    for (const it of page) if (!byId.has(it.id)) byId.set(it.id, it);
    this.items = [...byId.values()].sort(cmp);
    this.next = next;
    this.boundary = page[page.length - 1] ?? this.boundary;
    this.paging = false;
    const seen = this.seenDuringPage;
    this.seenDuringPage = [];
    for (const ev of seen) this.apply(ev);
  }

  /** Abandons a page fetch. */
  cancelPage(): void {
    this.paging = false;
    this.seenDuringPage = [];
  }

  /** Applies one live event. */
  apply(ev: ItemEvent): void {
    if (this.resetting) {
      this.held.push(ev);
      return;
    }
    if (this.paging) this.seenDuringPage.push(ev);
    switch (ev.type) {
      case "item.deleted": {
        const gone = new Set(ev.ids);
        this.items = this.items.filter((it) => !gone.has(it.id));
        return;
      }
      case "item.created":
      case "item.updated": {
        const present = this.items.some((it) => it.id === ev.item.id);
        // In search mode the list holds only matches: a new item, or one
        // not loaded, may not match the query.
        if (this.searching && (ev.type === "item.created" || !present)) return;
        this.upsert(ev.item);
        return;
      }
    }
  }

  /**
   * Puts item at its place in the list order, replacing an older row of
   * it. An item that sorts after the boundary belongs to a page not loaded
   * yet; infinite scroll brings it in.
   */
  private upsert(item: Item): void {
    const rest = this.items.filter((it) => it.id !== item.id);
    if (this.next !== null && this.boundary !== null && cmp(item, this.boundary) > 0) {
      this.items = rest;
      return;
    }
    this.items = insertOrdered(rest, item);
  }
}

/** Inserts one item into a list in list order, in O(n). */
function insertOrdered(items: Item[], item: Item): Item[] {
  const i = items.findIndex((it) => cmp(item, it) < 0);
  return i < 0 ? [...items, item] : [...items.slice(0, i), item, ...items.slice(i)];
}
