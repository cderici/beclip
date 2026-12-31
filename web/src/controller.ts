// The list's data flow: reloads, later pages, live events and stream
// reconnection. The network, the stream and timers are passed in, so the
// sequencing can be tested without a browser.

import { type Item, ListState } from "./list";
import type { StreamHandlers } from "./events";

export interface Page {
  items: Item[];
  next: string | null;
}

export interface ControllerDeps {
  listItems(before: string | null, q: string): Promise<Page>;
  openStream(h: StreamHandlers): { close(): void };
  setTimeout(f: () => void, ms: number): void;
  /** The list changed: render it. */
  changed(): void;
  /** Shows an error to the user. */
  error(message: string): void;
  /** True for the error of a request the server answered with 401. */
  isUnauthorized(e: unknown): boolean;
}

/** Reconnect delays after a closed stream: 1 s doubling up to 30 s. */
export function reconnectDelay(failures: number): number {
  return Math.min(30_000, 1000 * 2 ** Math.min(failures, 5));
}

/**
 * Why loadMore stopped: it added a page, there is no next page, it could
 * not run now (a reload or another page fetch is running, or a reload
 * dropped this fetch), or the request failed (already reported).
 */
export type LoadResult = "added" | "end" | "busy" | "failed";

/** The live stream as the header shows it. */
export type StreamStatus = "connecting" | "live" | "reconnecting";

export class Controller {
  readonly state = new ListState();
  /** "connecting" until the first open, "reconnecting" while it is down. */
  status: StreamStatus = "connecting";
  /** The search asked for last ("" is the whole list). */
  private query = "";
  /**
   * The search the loaded list answers. It can differ from query while a
   * reload runs and after a reload failed.
   */
  private shown = "";
  /** Increases with every reload; results of older ones are dropped. */
  private generation = 0;
  private loadingMore = false;
  /** The latest fill's condition; each finished reload fills again with it. */
  private wanted: (() => boolean) | null = null;
  /** A fill that waits for the running page fetch to end. */
  private pendingFill: (() => boolean) | null = null;
  private stream: { close(): void } | null = null;
  private running = false;
  private failures = 0;

  constructor(private readonly deps: ControllerDeps) {}

  /** Opens the live stream; each (re)connect reloads the list. */
  start(): void {
    this.running = true;
    this.failures = 0;
    this.status = "connecting";
    this.connect();
  }

  /** Closes the stream and forgets the list. */
  stop(): void {
    this.running = false;
    this.stream?.close();
    this.stream = null;
    this.generation++;
    this.wanted = null;
    this.pendingFill = null;
    this.state.clear();
    this.status = "connecting";
    this.deps.changed();
  }

  private connect(): void {
    if (!this.running) return;
    this.stream?.close();
    this.stream = this.deps.openStream({
      onOpen: () => {
        this.failures = 0;
        this.setStatus("live");
        void this.reload();
      },
      onEvent: (ev) => {
        this.state.apply(ev);
        this.deps.changed();
      },
      onReconnecting: () => this.setStatus("reconnecting"),
      onClosed: () => {
        this.stream = null;
        this.setStatus("reconnecting");
        // A 401 means the session is gone: the API layer then switches to
        // the sign-in view and stop() ends this. Any other outcome, even
        // another failure (for example a 502 while the server restarts),
        // is retried.
        this.deps.listItems(null, "").then(
          () => this.retry(),
          (e) => {
            if (!this.deps.isUnauthorized(e)) this.retry();
          },
        );
      },
    });
  }

  private setStatus(s: StreamStatus): void {
    if (this.status === s) return;
    this.status = s;
    this.deps.changed();
  }

  private retry(): void {
    if (!this.running) return;
    this.deps.setTimeout(() => this.connect(), reconnectDelay(this.failures++));
  }

  /**
   * Searches for q ("" lists everything). Sends nothing and returns false
   * when q is already the search asked for, and the list answers it or a
   * running reload will.
   */
  setQuery(q: string): boolean {
    if (q === this.query && (q === this.shown || this.state.reloading)) return false;
    this.query = q;
    void this.reload();
    return true;
  }

  /** Reloads the first page. Only the latest of overlapping reloads applies. */
  async reload(): Promise<void> {
    const gen = ++this.generation;
    this.state.beginReset();
    try {
      const page = await this.deps.listItems(null, this.query);
      if (gen !== this.generation) return;
      this.shown = this.query;
      this.state.searching = this.shown !== "";
      this.state.finishReset(page.items, page.next);
    } catch (e) {
      if (gen !== this.generation) return;
      this.state.cancelReset();
      if (!this.deps.isUnauthorized(e)) this.deps.error(e instanceof Error ? e.message : String(e));
    }
    this.deps.changed();
    // A reload replaces the list, whatever stopped the last fill (a
    // dropped or failed page fetch): fill the screen again.
    if (this.wanted !== null) void this.fill(this.wanted);
  }

  /**
   * Loads the next page, if any. While a reload runs it does nothing: the
   * cursor still belongs to the old list.
   */
  async loadMore(): Promise<LoadResult> {
    if (this.loadingMore || this.state.reloading) return "busy";
    if (this.state.next === null) return "end";
    this.loadingMore = true;
    const gen = this.generation;
    this.state.beginPage();
    try {
      const page = await this.deps.listItems(this.state.next, this.shown);
      if (gen !== this.generation) return "busy";
      this.state.finishPage(page.items, page.next);
      this.deps.changed();
      return "added";
    } catch (e) {
      if (gen !== this.generation) return "busy";
      this.state.cancelPage();
      if (!this.deps.isUnauthorized(e)) this.deps.error(e instanceof Error ? e.message : String(e));
      return "failed";
    } finally {
      this.loadingMore = false;
      this.resumeFill();
    }
  }

  /**
   * Loads pages while needsMore() says the screen wants more. If a reload
   * or another page fetch is running, the fill waits and runs again when
   * that ends; it stops at the last page or at a failed request. Every
   * finished reload fills again with the latest needsMore.
   */
  async fill(needsMore: () => boolean): Promise<void> {
    this.wanted = needsMore;
    while (needsMore()) {
      const r = await this.loadMore();
      if (r === "added") continue;
      // Behind a running page fetch, wait for it; behind a reload, the
      // reload's own refill takes over.
      if (r === "busy" && this.loadingMore) this.pendingFill = needsMore;
      return;
    }
  }

  /** Runs the fill that waited for a page fetch, once. */
  private resumeFill(): void {
    const f = this.pendingFill;
    if (f === null || this.state.reloading || this.loadingMore) return;
    this.pendingFill = null;
    void this.fill(f);
  }
}
