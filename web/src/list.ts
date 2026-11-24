// The list state of the page: items ordered newest first, kept in step
// with live events. Pure: no DOM, no network.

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
}

export type ItemEvent =
  | { type: "item.created" | "item.updated"; item: Item }
  | { type: "item.deleted"; ids: string[] };

/**
 * ListState holds the loaded items. IDs are ULIDs, so string order is time
 * order. Events are full rows or deletions, so applying one again after a
 * fetch that already reflects it changes nothing; that is what makes the
 * buffering below correct.
 */
export class ListState {
  /** Newest first. */
  items: Item[] = [];
  /** Cursor for the next (older) page, or null when everything is loaded. */
  next: string | null = null;
  /** In search mode, live creations are ignored until the next search. */
  searching = false;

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
   * Replaces the whole list with a fresh first page, drops older pages, and
   * then applies the held events in order.
   */
  finishReset(page: Item[], next: string | null): void {
    this.items = sortNewestFirst(page);
    this.next = next;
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
   * Starts fetching an older page. Events keep applying at once and are
   * also remembered, so finishPage can apply them again on top of the page.
   */
  beginPage(): void {
    this.paging = true;
    this.seenDuringPage = [];
  }

  /**
   * Adds an older page below the loaded items, then applies again the
   * events seen during the fetch, so a row the page brought back stale
   * (deleted or changed meanwhile) is corrected.
   */
  finishPage(page: Item[], next: string | null): void {
    const byId = new Map(this.items.map((it) => [it.id, it]));
    for (const it of page) if (!byId.has(it.id)) byId.set(it.id, it);
    this.items = sortNewestFirst([...byId.values()]);
    this.next = next;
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
      case "item.updated": {
        this.items = this.items.map((it) => (it.id === ev.item.id ? ev.item : it));
        return;
      }
      case "item.created": {
        if (this.searching) return;
        if (this.items.some((it) => it.id === ev.item.id)) {
          this.items = this.items.map((it) => (it.id === ev.item.id ? ev.item : it));
          return;
        }
        // An item older than the last loaded one belongs to a page not
        // loaded yet; infinite scroll brings it in.
        const last = this.items[this.items.length - 1];
        if (this.next !== null && last !== undefined && ev.item.id < last.id) return;
        this.items = insertNewestFirst(this.items, ev.item);
        return;
      }
    }
  }
}

function sortNewestFirst(items: Item[]): Item[] {
  return [...items].sort((a, b) => (a.id < b.id ? 1 : a.id > b.id ? -1 : 0));
}

/** Inserts one item into a newest-first list in O(n). */
function insertNewestFirst(items: Item[], item: Item): Item[] {
  const i = items.findIndex((it) => it.id < item.id);
  return i < 0 ? [...items, item] : [...items.slice(0, i), item, ...items.slice(i)];
}
