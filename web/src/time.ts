// Human-readable times and sizes for the item cards.

/**
 * Returns how long ago iso was, rounded down: "just now", "N min ago",
 * "N h ago" within a day, then by local calendar date "yesterday" or the
 * date ("Dec 4", or "Dec 4, 2025" in an earlier year). A time in the future
 * (clock skew) is "just now"; an unparseable one gives "".
 */
export function relativeTime(iso: string, nowMs: number): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return "";
  const ago = nowMs - t;
  if (ago < 60_000) return "just now";
  if (ago < 3_600_000) return `${Math.floor(ago / 60_000)} min ago`;
  const d = new Date(t);
  const now = new Date(nowMs);
  const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1);
  // A day can last 25 hours (DST), so 24 h ago may still be today.
  if (ago < 86_400_000 || sameDate(d, now)) return `${Math.floor(ago / 3_600_000)} h ago`;
  if (sameDate(d, yesterday)) return "yesterday";
  const sameYear = d.getFullYear() === now.getFullYear();
  return d.toLocaleDateString(undefined, sameYear ? { month: "short", day: "numeric" } : { month: "short", day: "numeric", year: "numeric" });
}

function sameDate(a: Date, b: Date): boolean {
  return a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
}

/** Returns the remaining time of a sensitive item: "N min left", "N s left" or "expired". */
export function expiresIn(expiresAt: string, nowMs: number): string {
  const left = Date.parse(expiresAt) - nowMs;
  if (Number.isNaN(left)) return "";
  if (left <= 0) return "expired";
  if (left < 60_000) return `${Math.ceil(left / 1000)} s left`;
  return `${Math.ceil(left / 60_000)} min left`;
}

/** Returns a size for a card: "512 B", "12 KiB" or "3.4 MiB". */
export function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${Math.ceil(bytes / 1024)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}
