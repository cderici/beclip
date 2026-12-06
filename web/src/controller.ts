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

/** The live stream as the header shows it. */
export type StreamStatus = "connecting" | "live" | "reconnecting";

export class Controller {
  readonly state = new ListState();
  /** "connecting" until the first open, "reconnecting" while it is down. */
  status: StreamStatus = "connecting";
  private query = "";
  /** Increases with every reload; results of older ones are dropped. */
  private generation = 0;
  private loadingMore = false;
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

  /** Searches for q ("" lists everything). */
  setQuery(q: string): Promise<void> {
    this.query = q;
    return this.reload();
  }

  /** Reloads the first page. Only the latest of overlapping reloads applies. */
  async reload(): Promise<void> {
    const gen = ++this.generation;
    this.state.beginReset();
    this.state.searching = this.query !== "";
    try {
      const page = await this.deps.listItems(null, this.query);
      if (gen !== this.generation) return;
      this.state.finishReset(page.items, page.next);
    } catch (e) {
      if (gen !== this.generation) return;
      this.state.cancelReset();
      if (!this.deps.isUnauthorized(e)) this.deps.error(e instanceof Error ? e.message : String(e));
    }
    this.deps.changed();
  }

  /**
   * Loads the next page, if any. Returns whether it added one. While
   * a reload runs it does nothing: the cursor still belongs to the old list.
   */
  async loadMore(): Promise<boolean> {
    if (this.loadingMore || this.state.reloading || this.state.next === null) return false;
    this.loadingMore = true;
    const gen = this.generation;
    this.state.beginPage();
    try {
      const page = await this.deps.listItems(this.state.next, this.query);
      if (gen !== this.generation) return false;
      this.state.finishPage(page.items, page.next);
      this.deps.changed();
      return true;
    } catch (e) {
      if (gen === this.generation) {
        this.state.cancelPage();
        if (!this.deps.isUnauthorized(e)) this.deps.error(e instanceof Error ? e.message : String(e));
      }
      return false;
    } finally {
      this.loadingMore = false;
    }
  }
}
