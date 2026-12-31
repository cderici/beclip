// Shares that the service worker kept: the page asks about each one,
// oldest first, and uploads it part by part only after the user taps Add,
// keeping whatever could not be uploaded yet.

import type { Pending, PendingPart } from "./share";
import { formatSize, relativeTime } from "./time";

export interface UploadDeps {
  createItem(text: string, note: string): Promise<unknown>;
  createFile(part: Extract<PendingPart, { kind: "file" }>, note: string): Promise<unknown>;
  /** Shows a message to the user. */
  report(message: string): void;
  /** The HTTP status of a failed request, or undefined for other errors. */
  statusOf(e: unknown): number | undefined;
}

/** Statuses that refuse this one item for good: retrying can't help. */
const refusals = new Set([400, 413, 415]);

/** What a run did: parts added, parts refused ("name: reason"), and whether it stopped early. */
export interface UploadResult {
  added: number;
  refused: string[];
  stopped: boolean;
}

/**
 * Uploads the parts in order, each with its share's note. A part the
 * server refuses (400, 413, 415) is dropped and listed in refused, named,
 * for one message at the end; any other failure is reported at once, with
 * the refusals so far, and stops the run, keeping that part and all later
 * ones for the next start. A 401 itself is not reported: the API layer
 * then shows the sign-in view, and signing in starts a new run.
 */
export async function uploadShares(pendings: Pending[], deps: UploadDeps): Promise<UploadResult> {
  const result: UploadResult = { added: 0, refused: [], stopped: false };
  for (const share of pendings) {
    for (const part of share.parts) {
      try {
        if (part.kind === "text") await deps.createItem(part.text, share.note);
        else await deps.createFile(part, share.note);
        result.added++;
        await share.done(part);
      } catch (e) {
        const message = e instanceof Error ? e.message : String(e);
        const status = deps.statusOf(e);
        if (status !== undefined && refusals.has(status)) {
          result.refused.push(`${part.kind === "text" ? "the text" : part.name}: ${message}`);
          await share.done(part);
          continue;
        }
        // The stop message also names parts refused earlier in this run.
        const messages = status === 401 ? [] : [message];
        if (result.refused.length > 0) messages.push(`${messages.length === 0 ? "Not" : "not"} added: ${result.refused.join("; ")}`);
        if (messages.length > 0) deps.report(messages.join("; "));
        result.stopped = true;
        return result;
      }
    }
  }
  return result;
}

/** The message after a run that did not stop, or null when there is nothing to say. */
export function summary(r: UploadResult): string | null {
  if (r.stopped || (r.added === 0 && r.refused.length === 0)) return null;
  if (r.refused.length === 0) return "Added from share";
  if (r.added === 0) return `Not added: ${r.refused.join("; ")}`;
  return `Added from share, except ${r.refused.join("; ")}`;
}

/** The answer to a question: Add with a note ("" for none), or Discard. */
export type Decision = { add: true; note: string } | { add: false };

export interface ReviewDeps extends UploadDeps {
  /** Shows one share and waits for the user's choice. */
  ask(share: Pending): Promise<Decision>;
}

/**
 * Asks about each share, oldest first. Add keeps the note with the share,
 * uploads it with uploadShares and reports the summary; Discard forgets
 * every part, so nothing of it is uploaded, and reports "Share discarded".
 * Any website can send a share, so nothing is uploaded unasked. Stops at
 * the first upload that stops, leaving that share's remaining parts and
 * all later shares for the next start.
 */
export async function reviewShares(pendings: Pending[], deps: ReviewDeps): Promise<void> {
  for (const share of pendings) {
    const decision = await deps.ask(share);
    if (!decision.add) {
      for (const part of share.parts) await share.done(part);
      deps.report("Share discarded");
      continue;
    }
    await share.keepNote(decision.note);
    const result = await uploadShares([share], deps);
    if (result.stopped) return;
    const message = summary(result);
    if (message !== null) deps.report(message);
  }
}

/** The question for a share of the given number of parts. */
export function askTitle(parts: number): string {
  return parts === 1 ? "Add this shared item?" : `Add these ${parts} shared items?`;
}

/** A file part as "name (size)". */
export function fileLabel(part: Extract<PendingPart, { kind: "file" }>): string {
  return `${part.name} (${formatSize(part.body.size)})`;
}

/** When a share arrived, as "Shared just now" or "Shared 2 h ago"; "" for a time a Date can't hold. */
export function sharedWhen(at: number, now: number): string {
  const d = new Date(at);
  return Number.isNaN(d.getTime()) ? "" : `Shared ${relativeTime(d.toISOString(), now)}`;
}
