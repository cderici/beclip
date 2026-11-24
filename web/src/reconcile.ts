// Keyed list updates: which rows to move so the document order matches the
// wanted order, without touching rows that are already in place.

export interface Move {
  key: string;
  /** Insert before this key, or at the end when null. */
  before: string | null;
}

/**
 * Returns the insertions that turn current (after dropping keys not in
 * wanted) into wanted. Keys in wanted but not in current are new rows.
 * Rows already in the right relative place are not moved.
 */
export function moves(current: readonly string[], wanted: readonly string[]): Move[] {
  const keep = new Set(wanted);
  const order = current.filter((k) => keep.has(k));
  const out: Move[] = [];
  let i = 0;
  for (const key of wanted) {
    if (order[i] === key) {
      i++;
      continue;
    }
    out.push({ key, before: order[i] ?? null });
    const j = order.indexOf(key, i);
    if (j >= 0) order.splice(j, 1);
    order.splice(i, 0, key);
    i++;
  }
  return out;
}
