// Uploading shares that the service worker kept: part by part, oldest
// share first, keeping whatever could not be uploaded yet.

import type { Pending, PendingPart } from "./share";

export interface UploadDeps {
  createItem(text: string): Promise<unknown>;
  createFile(part: Extract<PendingPart, { kind: "file" }>): Promise<unknown>;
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
 * Uploads the parts in order. A part the server refuses (400, 413, 415) is
 * dropped and listed in refused, named, for one message at the end; any
 * other failure is reported at once, with the refusals so far, and stops
 * the run, keeping that part and all later ones for the next start. A 401
 * itself is not reported: the API layer then shows the sign-in view, and
 * signing in starts a new run.
 */
export async function uploadShares(pendings: Pending[], deps: UploadDeps): Promise<UploadResult> {
  const result: UploadResult = { added: 0, refused: [], stopped: false };
  for (const share of pendings) {
    for (const part of share.parts) {
      try {
        if (part.kind === "text") await deps.createItem(part.text);
        else await deps.createFile(part);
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
