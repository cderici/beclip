// Human-readable remaining time of a sensitive item.

/** Returns e.g. "expires in 14 min", "expires in 40 s" or "expired". */
export function relativeExpiry(expiresAt: string, nowMs: number): string {
  const left = Date.parse(expiresAt) - nowMs;
  if (Number.isNaN(left)) return "";
  if (left <= 0) return "expired";
  if (left < 60_000) return `expires in ${Math.ceil(left / 1000)} s`;
  return `expires in ${Math.ceil(left / 60_000)} min`;
}
