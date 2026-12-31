// Page wiring: views, rendering, and DOM events. The logic lives in the
// other modules; this file connects them to the document.

import * as api from "./api";
import { Controller } from "./controller";
import { browserClipboardEnv, copyItem, rawURL } from "./copy";
import { openStream } from "./events";
import type { Item } from "./list";
import { linkify } from "./links";
import { type Pending, hasPendingShare, pendingShares, shareCacheName } from "./share";
import { type Decision, askTitle, fileLabel, reviewShares, sharedWhen } from "./shareupload";
import { ShareSlot, browserShareEnv, filesShareable, shareItem } from "./shareout";
import { moves } from "./reconcile";
import { expiresIn, formatSize, relativeTime } from "./time";

const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;

const views = {
  login: $("view-login"),
  enroll: $("view-enroll"),
  main: $("view-main"),
};

function show(view: keyof typeof views): void {
  for (const [name, el] of Object.entries(views)) el.hidden = name !== view;
  $("signed-in").hidden = view !== "main";
  closeMenu(false);
  if (view === "login") void showShareWaiting();
}

// ---- Shares from other apps ------------------------------------------

/** The share cache, or null where Cache Storage is missing or refused. */
async function shareCache(): Promise<Cache | null> {
  try {
    return "caches" in window ? await caches.open(shareCacheName) : null;
  } catch {
    return null;
  }
}

async function showShareWaiting(): Promise<void> {
  const cache = await shareCache();
  $("share-waiting").hidden = !(cache !== null && (await hasPendingShare(cache).catch(() => false)));
}

/**
 * Shows a share in the question panel and waits for Add or Discard. The
 * panel shows only this share's parts, as plain text, and a field for the
 * user's note. A question takes the place of the one before it, so for its
 * first half second the buttons and the field are disabled and the panel
 * keeps at least its old height; an answer disables them again. So the
 * second tap of a double tap answers nothing, and the page beneath doesn't
 * move under it. The panel stays until the review ends.
 */
function askAboutShare(share: Pending): Promise<Decision> {
  const panel = $("share-ask");
  panel.style.minHeight = panel.hidden ? "" : `${panel.offsetHeight}px`;
  const title = askTitle(share.parts.length);
  $("share-ask-title").textContent = title;
  $("share-ask-when").dataset.at = String(share.at);
  $("share-ask-when").textContent = sharedWhen(share.at, Date.now());
  const text = share.parts.flatMap((p) => (p.kind === "text" ? [p.text] : []))[0];
  $("share-ask-text").textContent = text ?? "";
  $("share-ask-text").hidden = text === undefined;
  $("share-ask-files").replaceChildren(
    ...share.parts.flatMap((p) => {
      if (p.kind !== "file") return [];
      const li = document.createElement("li");
      li.textContent = fileLabel(p);
      return [li];
    }),
  );
  const add = $<HTMLButtonElement>("share-add");
  const discard = $<HTMLButtonElement>("share-discard");
  const note = $<HTMLInputElement>("share-ask-note");
  note.value = share.note;
  add.disabled = discard.disabled = note.disabled = true;
  window.setTimeout(() => {
    add.disabled = discard.disabled = note.disabled = false;
    panel.style.minHeight = "";
  }, 500);
  panel.hidden = false;
  announce(title);
  return new Promise((resolve) => {
    const answer = (d: Decision) => {
      panel.removeEventListener("submit", onAdd);
      discard.removeEventListener("click", onDiscard);
      add.disabled = discard.disabled = note.disabled = true;
      resolve(d);
    };
    // Enter in the note field submits too, but not while Add is disabled.
    const onAdd = (e: Event) => {
      e.preventDefault();
      answer({ add: true, note: note.value });
    };
    const onDiscard = () => answer({ add: false });
    panel.addEventListener("submit", onAdd);
    discard.addEventListener("click", onDiscard);
  });
}

let sharing = false;

/**
 * Asks about each share the service worker kept, oldest first, and uploads
 * a share only after Add. One review runs at a time: a sign-out hides a
 * waiting question with the main view, and after sign-in the same question
 * shows again while the new call returns at once.
 */
async function reviewPendingShares(): Promise<void> {
  if (sharing) return;
  sharing = true;
  try {
    const cache = await shareCache();
    if (cache === null) return;
    const pendings = await pendingShares(cache);
    if (pendings.length === 0) return;
    await reviewShares(pendings, {
      ask: askAboutShare,
      createItem: (text, note) => api.createItem(text, note),
      createFile: (part, note) => {
        if (part.body.size > 1024 * 1024) toast(`Uploading ${part.name}…`);
        return api.createFile(new File([part.body], part.name, { type: part.type }), note);
      },
      report: toast,
      statusOf: (e) => (e instanceof api.HTTPError ? e.status : undefined),
    });
  } catch {
    // Cache Storage failed; the share stays for the next start.
  } finally {
    sharing = false;
    // The cards move up when the panel hides, so it hides half a second
    // after the last answer at the earliest, unless a new review has begun.
    window.setTimeout(() => {
      if (!sharing) $("share-ask").hidden = true;
    }, 500);
  }
}

let toastTimer = 0;
function toast(message: string): void {
  const el = $("toast");
  el.textContent = message;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (el.hidden = true), 2500);
}

/** Tells screen readers about a result shown only on a button. */
function announce(message: string): void {
  $("announce").textContent = "";
  $("announce").textContent = message;
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

// Constant icon markup; item data never goes through innerHTML.
const icons = {
  pin: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true"><path d="M9 3h6l-1 6 4 4H6l4-4z"/><path d="M12 13v8"/></svg>',
  // A bomb with clock hands on it and a burning fuse.
  bomb: '<svg viewBox="1 -0.2 23.5 23.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="9.5" cy="15" r="7.2" fill="currentColor"/><path fill="currentColor" stroke-width="1" d="m12.4 7.2 1.8-1.8 5 5-1.8 1.8z"/><path stroke-width="1.5" d="M16.8 7.8c.2-2 .9-3 2.2-3.4"/><path fill="currentColor" stroke="none" d="m21.2 0 .7 2 2.1.4-1.7 1.3.3 2.2-1.7-1.2-2 .9.7-2.1-1.4-1.6 2.1-.1z"/><path class="hands" d="M9.5 11.2V15l2.3 1.6"/></svg>',
  copy: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="11" height="11" rx="2"/><path d="M5.5 15H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h8a2 2 0 0 1 2 2v.5"/></svg>',
  check: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m5 12.5 4.5 4.5L19 7.5"/></svg>',
  download: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 4v11M7.5 10.8 12 15.3l4.5-4.5M5 20h14"/></svg>',
  share: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="18" cy="5" r="2.5"/><circle cx="6" cy="12" r="2.5"/><circle cx="18" cy="19" r="2.5"/><path d="m8.2 10.8 7.6-4.4M8.2 13.2l7.6 4.4"/></svg>',
  file: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true"><path d="M6 2h8l4 4v16H6z"/><path d="M14 2v4h4"/></svg>',
  trash: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>',
  note: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16z"/><path d="m13.5 6.5 4 4"/></svg>',
};

// ---- Main view -------------------------------------------------------

const controller = new Controller({
  listItems: (before, q) => api.listItems(before, q),
  openStream,
  setTimeout: (f, ms) => void window.setTimeout(f, ms),
  changed: render,
  error: toast,
  isUnauthorized: (e) => e instanceof api.HTTPError && e.status === 401,
});

const statusWords = { connecting: "Connecting", live: "Live", reconnecting: "Reconnecting" };

/** Rows by item ID, reused while their item is unchanged. */
const rows = new Map<string, { item: Item; li: HTMLLIElement }>();

/**
 * Updates the two lists in place: pinned items in #pinned, the rest in
 * #items. Unchanged rows stay in the document, so a text selection or
 * focus inside them survives live updates.
 */
function render(): void {
  $("status-text").textContent = statusWords[controller.status];
  $("status").classList.toggle("down", controller.status !== "live");
  $("search-button").classList.toggle("on", controller.state.searching);

  // A note input or Note button loses its focus when its card is replaced
  // or moved below; the focus (and the input's selection) comes back at
  // the end, or later when the card comes back (see lostFocus).
  const focused = focusedNote() ?? (document.activeElement === document.body ? lostFocus : null);
  lostFocus = null;

  const items = controller.state.items;
  const wanted = new Set(items.map((it) => it.id));
  shareSlot.clearUnless(wanted);
  for (const [id, row] of rows) {
    if (!wanted.has(id)) {
      row.li.remove();
      rows.delete(id);
    }
  }
  for (const item of items) {
    const row = rows.get(item.id);
    if (row && row.item !== item) {
      const li = renderItem(item);
      row.li.replaceWith(li);
      rows.set(item.id, { item, li });
    } else if (!row) {
      rows.set(item.id, { item, li: renderItem(item) });
    }
  }
  const pinned = items.filter((it) => it.pinned);
  const rest = items.filter((it) => !it.pinned);
  const loaded = controller.state.loaded;
  $("pinned-section").hidden = pinned.length === 0;
  $("items-section").hidden = rest.length === 0;
  place($("pinned"), pinned);
  place($("items"), rest);
  if (focused) {
    const li = rows.get(focused.id)?.li;
    const el = li?.querySelector<HTMLInputElement | HTMLButtonElement>(focused.input ? ".note-input" : ".note-button");
    if (!li) lostFocus = focused;
    else if (el && document.activeElement !== el) {
      el.focus();
      if (el instanceof HTMLInputElement) el.setSelectionRange(focused.start, focused.end);
    }
  }
  // Until the first page arrives the list is unknown, not empty.
  $("loading").hidden = loaded;
  $("empty").hidden = !loaded || items.length > 0;
  // The sentinel appears only when a next page exists, so its appearance
  // always wakes the IntersectionObserver.
  $("sentinel").hidden = controller.state.next === null;
  updateMore();
}

/**
 * Orders list's rows as items. A row that is in the other list is moved
 * here by insertBefore; a row that left this list is moved by the other
 * list's call.
 */
function place(list: HTMLElement, items: Item[]): void {
  const current = [...list.children].map((li) => (li as HTMLElement).dataset.id ?? "");
  for (const m of moves(current, items.map((it) => it.id))) {
    list.insertBefore(rows.get(m.key)!.li, m.before === null ? null : rows.get(m.before)!.li);
  }
}

/**
 * Shows "Show more" on the rows whose clamped text overflows. All rows are
 * measured first and changed after, so the browser lays out once.
 */
function updateMore(): void {
  const all: { text: HTMLElement; more: HTMLButtonElement }[] = [];
  for (const { li } of rows.values()) {
    const text = li.querySelector<HTMLElement>(".text");
    const more = li.querySelector<HTMLButtonElement>(".more");
    if (text && more) all.push({ text, more });
  }
  const overflows = all.map(({ text }) => text.classList.contains("clamp") && text.scrollHeight > text.clientHeight + 1);
  all.forEach(({ text, more }, i) => {
    more.hidden = !overflows[i] && text.classList.contains("clamp");
  });
}

function button(cls: string, label: string, html: string, onClick: () => void, pressed?: boolean): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.className = cls;
  b.setAttribute("aria-label", label);
  b.title = label;
  b.innerHTML = html;
  if (pressed !== undefined) b.setAttribute("aria-pressed", String(pressed));
  b.addEventListener("click", onClick);
  return b;
}

function tag(cls: string, text: string): HTMLSpanElement {
  const s = document.createElement("span");
  s.className = "tag " + cls;
  s.textContent = text;
  return s;
}

function renderItem(item: Item): HTMLLIElement {
  const li = document.createElement("li");
  li.className = "panel item";
  li.dataset.id = item.id;
  if (item.pinned) li.classList.add("pinned");
  if (item.sensitive) li.classList.add("sensitive");

  // Top row: when, tags, and Copy (Download for files) in the corner.
  const head = document.createElement("div");
  head.className = "head";
  const meta = document.createElement("span");
  meta.className = "meta";
  const when = document.createElement("time");
  when.dateTime = item.created_at;
  when.title = new Date(item.created_at).toLocaleString();
  when.textContent = relativeTime(item.created_at, Date.now());
  meta.append(when);
  if (item.pinned) meta.append(tag("pin", "Pinned"));
  if (item.expires_at) {
    const exp = tag("expiry", expiresIn(item.expires_at, Date.now()));
    exp.dataset.expires = item.expires_at;
    meta.append(exp);
  }
  if (item.kind !== "text" || item.text === undefined) meta.append(tag("size", formatSize(item.size)));
  head.append(meta, item.kind === "file" ? downloadLink(item) : copyButton(item));

  // Body: the text with its links, the image, or the file's name and type.
  let body: HTMLElement;
  let more: HTMLButtonElement | null = null;
  if (item.kind === "image") {
    body = document.createElement("div");
    body.className = "media";
    const img = document.createElement("img");
    img.src = rawURL(item.id);
    img.alt = item.name ?? "";
    img.title = item.name ?? "";
    img.loading = "lazy";
    img.decoding = "async";
    body.append(img);
  } else if (item.kind === "file") {
    body = document.createElement("div");
    body.className = "file";
    body.innerHTML = icons.file;
    const name = document.createElement("span");
    name.className = "name";
    name.textContent = item.name ?? "";
    name.title = item.name ?? "";
    const type = document.createElement("span");
    type.className = "type";
    type.textContent = item.mime;
    body.append(name, type);
  } else {
    body = document.createElement("pre");
    body.className = "text clamp";
    appendLinked(body, item.text ?? item.preview ?? "");
    // The ellipsis of a cut preview is its own text, outside any link.
    if (item.text === undefined) body.append(document.createTextNode("…"));
    const text = body;
    more = document.createElement("button");
    more.type = "button";
    more.className = "more";
    more.textContent = "Show more";
    more.hidden = true;
    more.setAttribute("aria-expanded", "false");
    const toggle = more;
    more.addEventListener("click", () => {
      const clamped = text.classList.toggle("clamp");
      toggle.textContent = clamped ? "Show more" : "Show less";
      toggle.setAttribute("aria-expanded", String(!clamped));
    });
  }
  if (item.sensitive) hideUntilRevealed(body);

  // Bottom row: Pin, Note, Delete, Share and Sensitive.
  const actions = document.createElement("div");
  actions.className = "actions";
  actions.append(
    button("icon", item.pinned ? "Unpin" : "Pin", icons.pin, () => {
      api.patchItem(item.id, { pinned: !item.pinned }).catch((e) => toast(errorText(e)));
    }, item.pinned),
    noteButton(item),
    button("icon danger", "Delete", icons.trash, () => {
      api.deleteItem(item.id).catch((e) => toast(errorText(e)));
    }),
    ...shareButton(item),
    button("icon", "Sensitive: expires after a short time", icons.bomb, () => {
      api.patchItem(item.id, { sensitive: !item.sensitive }).catch((e) => toast(errorText(e)));
    }, item.sensitive),
  );

  li.append(head);
  const note = noteArea(item);
  if (note) li.append(note);
  li.append(body);
  if (more) li.append(more);
  li.append(actions);
  return li;
}

// ---- Notes -----------------------------------------------------------

/**
 * An open note editor: the text typed so far, and whether a save runs.
 * While it runs, the editor can't change, be cancelled or save again.
 */
interface Draft {
  text: string;
  saving: boolean;
}

/**
 * The open note editors by item ID. A card that is built again (a live
 * update, a reload) shows its editor from here, so typing survives. A
 * draft stays while its card is out of the list (a reload brings back only
 * the first page; a search shows only matches) and goes on Save, Cancel
 * and logout. IDs never come back, so a deleted item's draft never shows.
 */
const drafts = new Map<string, Draft>();

/** Where a note input or Note button had focus, and the input's selection. */
interface FocusedNote {
  id: string;
  input: boolean;
  start: number;
  end: number;
}

/**
 * A focused note input or Note button whose card left the list. Its focus
 * comes back when the card does, unless something else took the focus.
 */
let lostFocus: FocusedNote | null = null;

/** The note part of a card: the editor while one is open, else the note, else nothing. */
function noteArea(item: Item): HTMLElement | null {
  const draft = drafts.get(item.id);
  if (draft) return noteEditor(item.id, draft);
  if (!item.note) return null;
  const line = document.createElement("p");
  line.className = "item-note";
  line.innerHTML = icons.note;
  const text = document.createElement("span");
  text.textContent = item.note;
  line.append(text);
  return line;
}

function noteButton(item: Item): HTMLButtonElement {
  return button("icon note-button", item.note ? "Edit note" : "Add note", icons.note, () => openNote(item.id), drafts.has(item.id));
}

function noteEditor(id: string, draft: Draft): HTMLDivElement {
  const box = document.createElement("div");
  box.className = "note-edit";
  const input = document.createElement("input");
  input.type = "text";
  input.className = "note-input";
  input.maxLength = 1000;
  input.placeholder = "What is this for?";
  input.autocomplete = "off";
  input.setAttribute("aria-label", "Note");
  input.value = draft.text;
  input.readOnly = draft.saving;
  input.addEventListener("input", () => (draft.text = input.value));
  const cancel = document.createElement("button");
  cancel.type = "button";
  cancel.textContent = "Cancel";
  cancel.disabled = draft.saving;
  cancel.addEventListener("click", () => closeNote(id));
  const save = document.createElement("button");
  save.type = "button";
  save.className = "primary";
  save.textContent = "Save";
  save.disabled = draft.saving;
  const onSave = () => {
    if (draft.saving) return;
    save.disabled = cancel.disabled = input.readOnly = true;
    void saveNote(id, draft);
  };
  save.addEventListener("click", onSave);
  input.addEventListener("keydown", (e) => {
    // The Enter that ends an input method's composition doesn't save.
    if (e.key === "Enter" && !e.isComposing) {
      e.preventDefault();
      onSave();
    } else if (e.key === "Escape" && $("menu").hidden && !draft.saving) {
      // With the menu open, Escape closes the menu only.
      e.preventDefault();
      closeNote(id);
    }
  });
  box.append(input, cancel, save);
  return box;
}

function noteInput(id: string): HTMLInputElement | null {
  return rows.get(id)?.li.querySelector<HTMLInputElement>(".note-input") ?? null;
}

/** The focused note input or Note button, if one has focus. */
function focusedNote(): FocusedNote | null {
  const el = document.activeElement;
  if (!(el instanceof HTMLElement) || !el.matches(".note-input, .note-button")) return null;
  const id = el.closest<HTMLElement>(".item")?.dataset.id;
  if (id === undefined) return null;
  if (el instanceof HTMLInputElement) return { id, input: true, start: el.selectionStart ?? 0, end: el.selectionEnd ?? 0 };
  return { id, input: false, start: 0, end: 0 };
}

/** Opens the editor of an item's note, or focuses it when it is open. */
function openNote(id: string): void {
  const row = rows.get(id);
  if (!row) return;
  if (!drafts.has(id)) {
    drafts.set(id, { text: row.item.note ?? "", saving: false });
    refreshNote(id);
  }
  const input = noteInput(id);
  if (input) {
    input.focus();
    input.setSelectionRange(input.value.length, input.value.length);
  }
}

/**
 * True when the focus is in the item's note editor, on its Note button, or
 * on no element (the body): then closing or reopening the editor may move
 * it.
 */
function focusInNote(id: string): boolean {
  const el = document.activeElement;
  if (el === null || el === document.body) return true;
  const li = rows.get(id)?.li;
  return (noteInput(id)?.parentElement?.contains(el) ?? false) || (el.matches(".note-button") && li?.contains(el) === true);
}

/**
 * Closes an item's note editor. The focus goes to its Note button, unless
 * the user has moved it elsewhere (a save ends while they type elsewhere).
 */
function closeNote(id: string): void {
  const moveFocus = focusInNote(id);
  drafts.delete(id);
  refreshNote(id);
  if (moveFocus) rows.get(id)?.li.querySelector<HTMLButtonElement>(".note-button")?.focus();
}

/**
 * Saves a note. The card shows the new note when its item.updated event
 * arrives; the response isn't applied, because it may arrive after a newer
 * event from another device. A failed save keeps the editor and its text.
 */
async function saveNote(id: string, draft: Draft): Promise<void> {
  draft.saving = true;
  try {
    await api.patchItem(id, { note: draft.text });
  } catch (e) {
    draft.saving = false;
    toast(errorText(e));
    // The editor opens up again in place, so the input keeps its selection;
    // it gets the focus unless the user has moved it elsewhere.
    const input = drafts.get(id) === draft ? noteInput(id) : null;
    if (input) {
      input.readOnly = false;
      for (const b of input.parentElement?.querySelectorAll("button") ?? []) b.disabled = false;
      if (focusInNote(id)) input.focus();
    }
    return;
  }
  // The card may be gone, or built again with a new editor, meanwhile.
  if (drafts.get(id) === draft) closeNote(id);
}

/**
 * Puts a card's note part and Note button in step with its item and its
 * draft, in place: the rest of the card (an expanded text, a revealed
 * sensitive item) stays as it is.
 */
function refreshNote(id: string): void {
  const row = rows.get(id);
  if (!row) return;
  row.li.querySelector(".item-note, .note-edit")?.remove();
  const area = noteArea(row.item);
  if (area) row.li.querySelector(".head")?.after(area);
  row.li.querySelector(".note-button")?.replaceWith(noteButton(row.item));
}

// ---- Sharing to other apps -------------------------------------------

/** The browser's share sheet, or null where there is none (no Share buttons then). */
const shareEnv = browserShareEnv();
const canShareFiles = shareEnv !== null && filesShareable(shareEnv);
/** A fetched item kept for a second tap, when the first one took too long. */
const shareSlot = new ShareSlot();

/** The Share button of a card, where this browser can share the item. */
function shareButton(item: Item): HTMLButtonElement[] {
  const env = shareEnv;
  if (env === null || (item.kind !== "text" && !canShareFiles)) return [];
  return [
    button("icon", "Share", icons.share, () => {
      shareItem(item, env, shareSlot).then(
        (r) => {
          if (r === "shared") announce("Shared");
          else if (r === "again") toast("Tap Share again");
          else if (r === "loading") toast("Still loading; tap Share again in a moment");
        },
        (e) => toast("Share failed: " + errorText(e)),
      );
    }),
  ];
}

/** Fills el with text, making its http(s) links clickable (no innerHTML). */
function appendLinked(el: HTMLElement, text: string): void {
  for (const seg of linkify(text)) {
    if (seg.href === undefined) {
      el.append(document.createTextNode(seg.text));
      continue;
    }
    const a = document.createElement("a");
    a.href = seg.href;
    a.target = "_blank";
    a.rel = "noopener noreferrer";
    a.textContent = seg.text;
    el.append(a);
  }
}

/**
 * Blurs a sensitive item's body until it is clicked, or focused and
 * Enter or Space is pressed. Its links can't be used until then.
 * Afterwards it is plain content for screen readers.
 */
function hideUntilRevealed(body: HTMLElement): void {
  body.classList.add("reveal");
  body.setAttribute("role", "button");
  body.tabIndex = 0;
  body.setAttribute("aria-label", "Show sensitive item");
  const links = [...body.querySelectorAll("a")];
  for (const a of links) a.tabIndex = -1;
  const reveal = () => {
    if (body.classList.contains("shown")) return;
    body.classList.add("shown");
    body.removeAttribute("role");
    body.removeAttribute("aria-label");
    // Focus stays on the body (-1 keeps it focusable by script only).
    body.tabIndex = -1;
    for (const a of links) a.removeAttribute("tabindex");
    updateMore();
  };
  body.addEventListener("click", reveal);
  body.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      reveal();
    }
  });
}

/** The Copy button; it shows a check mark for a moment after a copy. */
function copyButton(item: Item): HTMLButtonElement {
  let copiedTimer = 0;
  const copy = button("icon", "Copy", icons.copy, () => {
    // copyItem starts the clipboard write inside the click, as iOS requires.
    copyItem(item, browserClipboardEnv()).then(
      () => {
        announce("Copied");
        copy.innerHTML = icons.check;
        copy.classList.add("done");
        clearTimeout(copiedTimer);
        copiedTimer = window.setTimeout(() => {
          copy.innerHTML = icons.copy;
          copy.classList.remove("done");
        }, 1400);
      },
      (e) => toast("Copy failed: " + errorText(e)),
    );
  });
  return copy;
}

function downloadLink(item: Item): HTMLAnchorElement {
  const a = document.createElement("a");
  a.className = "icon";
  a.href = rawURL(item.id);
  a.download = item.name ?? "";
  a.setAttribute("aria-label", "Download");
  a.title = "Download";
  a.innerHTML = icons.download;
  return a;
}

/** True while the sentinel is visible on screen: the list wants more. */
function sentinelOnScreen(): boolean {
  const sentinel = $("sentinel");
  return !sentinel.hidden && sentinel.getBoundingClientRect().top < window.innerHeight;
}

// ---- Adding ----------------------------------------------------------

/** The add box: the text, and the note for it. */
const addBox = { text: $<HTMLTextAreaElement>("add-text"), note: $<HTMLInputElement>("add-note") };

/**
 * Empties the note field for an item that is pasted or dropped, and
 * returns the note. While the box holds a text, the note belongs to that
 * text: it stays, and the item gets none.
 */
function takeNote(): string {
  if (addBox.text.value !== "") return "";
  const note = addBox.note.value;
  addBox.note.value = "";
  return note;
}

/**
 * Puts the text and the note of a failed add back into the box, if the box
 * is still empty: a note must not end up next to another text.
 */
function putBack(text: string, note: string): void {
  if (addBox.text.value !== "" || addBox.note.value !== "") return;
  addBox.text.value = text;
  addBox.note.value = note;
}

/** Runs one add; a failure shows a message and returns false. */
async function added(request: Promise<Item>): Promise<boolean> {
  try {
    await request;
    return true;
  } catch (e) {
    toast(errorText(e));
    return false;
  }
}

/** Adds what the box holds. */
async function addTyped(): Promise<void> {
  const text = addBox.text.value;
  if (text === "") {
    addBox.text.focus();
    return;
  }
  const note = addBox.note.value;
  addBox.text.value = addBox.note.value = "";
  if (!(await added(api.createItem(text, note)))) putBack(text, note);
}

async function addPasted(text: string): Promise<void> {
  const note = takeNote();
  if (!(await added(api.createItem(text, note)))) putBack("", note);
}

/**
 * Uploads files one at a time, in order: their cards keep the order they
 * were dropped in, and one file at a time is in memory on the server. Each
 * gets the note; it comes back only when no file was added.
 */
async function uploadAll(files: File[]): Promise<void> {
  const note = takeNote();
  let any = false;
  for (const file of files) {
    if (file.size > 1024 * 1024) toast(`Uploading ${file.name}…`);
    if (await added(api.createFile(file, note))) any = true;
  }
  if (!any) putBack("", note);
}

function startMain(): void {
  show("main");
  controller.start();
  void reviewPendingShares();
}

function stopMain(): void {
  controller.stop();
  // After stop's render, which may remember a focused note in lostFocus.
  drafts.clear();
  lostFocus = null;
  shareSlot.clear();
  show("login");
}

// ---- Search ----------------------------------------------------------

const searchBox = $<HTMLInputElement>("search");
let searchTimer = 0;

/** Filters the list by the text in the search field. */
function search(): void {
  // The field opens at any scroll position, and the first match is on top.
  if (controller.setQuery(searchBox.value)) window.scrollTo(0, 0);
}

function openSearch(): void {
  $("search-row").hidden = false;
  $("search-button").setAttribute("aria-expanded", "true");
  searchBox.focus();
}

/** Closes the search field and shows the whole list again. */
function closeSearch(): void {
  searchBox.value = "";
  search();
  $("search-row").hidden = true;
  $("search-button").setAttribute("aria-expanded", "false");
  $("search-button").focus();
}

// ---- Menu ------------------------------------------------------------

function openMenu(): void {
  $("menu").hidden = false;
  $("menu-button").setAttribute("aria-expanded", "true");
}

function closeMenu(refocus: boolean): void {
  if ($("menu").hidden) return;
  $("menu").hidden = true;
  $("menu-button").setAttribute("aria-expanded", "false");
  if (refocus) $("menu-button").focus();
}

// ---- Enroll view -----------------------------------------------------

function enrollToken(): string | null {
  if (location.pathname !== "/enroll") return null;
  return new URLSearchParams(location.hash.slice(1)).get("t");
}

// ---- Wiring ------------------------------------------------------------

function wire(): void {
  api.setUnauthorizedHandler(stopMain);

  $("login-button").addEventListener("click", () => {
    api.login().then(startMain, (e) => toast("Sign-in failed: " + errorText(e)));
  });

  $<HTMLFormElement>("enroll-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const token = enrollToken();
    const label = $<HTMLInputElement>("enroll-label").value;
    if (!token) return;
    api.register(token, label).then(
      () => {
        history.replaceState(null, "", "/");
        startMain();
      },
      (err) => toast("Registration failed: " + errorText(err)),
    );
  });

  $<HTMLFormElement>("add-form").addEventListener("submit", (e) => {
    e.preventDefault();
    void addTyped();
  });

  $("search-button").addEventListener("click", () => {
    if ($("search-row").hidden) openSearch();
    else closeSearch();
  });
  searchBox.addEventListener("input", () => {
    clearTimeout(searchTimer);
    searchTimer = window.setTimeout(search, 250);
  });
  searchBox.addEventListener("keydown", (e) => {
    if (e.key !== "Escape" || e.isComposing) return;
    // The browser would empty the field, also when Escape is for the menu.
    e.preventDefault();
    if ($("menu").hidden) closeSearch();
  });

  // A paste anywhere adds an item, except inside the text fields. Text
  // wins when the clipboard has both (office apps put a picture of the
  // cells next to their text); otherwise its files are uploaded.
  document.addEventListener("paste", (e) => {
    if (views.main.hidden) return;
    const target = e.target instanceof Element ? e.target : null;
    const text = e.clipboardData?.getData("text/plain") ?? "";
    const files = [...(e.clipboardData?.files ?? [])];
    if (target === addBox.text || target === addBox.note) {
      // On a phone the add box is the only place to paste: files with no
      // text are uploaded, text goes into the field as usual.
      if (text === "" && files.length > 0) {
        e.preventDefault();
        void uploadAll(files);
      }
      return;
    }
    // Every other text field (search, device name, a card's or share's
    // note) takes its own pastes.
    if (target?.closest("input, textarea")) return;
    if (text !== "") {
      e.preventDefault();
      void addPasted(text);
    } else if (files.length > 0) {
      e.preventDefault();
      void uploadAll(files);
    }
  });

  // Dropping files anywhere uploads them. The depth counter keeps the
  // overlay steady while the pointer crosses child elements.
  let dragDepth = 0;
  const carriesFiles = (e: DragEvent) => !views.main.hidden && (e.dataTransfer?.types.includes("Files") ?? false);
  document.addEventListener("dragenter", (e) => {
    if (!carriesFiles(e)) return;
    dragDepth++;
    $("drop").hidden = false;
  });
  document.addEventListener("dragleave", (e) => {
    if (!carriesFiles(e)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) $("drop").hidden = true;
  });
  document.addEventListener("dragover", (e) => {
    if (carriesFiles(e)) e.preventDefault();
  });
  document.addEventListener("drop", (e) => {
    if (!carriesFiles(e)) return;
    e.preventDefault();
    dragDepth = 0;
    $("drop").hidden = true;
    void uploadAll([...e.dataTransfer!.files]);
  });

  $("menu-button").addEventListener("click", (e) => {
    e.stopPropagation();
    if ($("menu").hidden) openMenu();
    else closeMenu(false);
  });
  document.addEventListener("click", (e) => {
    if (!$("menu").contains(e.target as Node)) closeMenu(false);
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape") closeMenu(true);
  });

  $("add-device").addEventListener("click", () => {
    closeMenu(false);
    api.createEnrollment().then(
      ({ link, expires_at }) => {
        $("device-link").textContent = link;
        $("device-expiry").textContent = new Date(expires_at).toLocaleTimeString();
        $("device-panel").hidden = false;
      },
      (e) => toast(errorText(e)),
    );
  });
  $("device-close").addEventListener("click", () => ($("device-panel").hidden = true));

  $("clear").addEventListener("click", () => {
    closeMenu(false);
    if (!confirm("Delete all unpinned items?")) return;
    api.clearItems().catch((e) => toast(errorText(e)));
  });

  // Whatever the server answers, this device is logged out afterwards.
  $("logout").addEventListener("click", () => {
    closeMenu(false);
    api.logout().catch(() => {}).finally(stopMain);
  });

  new IntersectionObserver((entries) => {
    if (entries.some((en) => en.isIntersecting)) void controller.fill(sentinelOnScreen);
  }).observe($("sentinel"));

  // Relative times, the remaining time of sensitive items, and the
  // arrival time of the share being asked about.
  window.setInterval(() => {
    const now = Date.now();
    for (const el of document.querySelectorAll<HTMLTimeElement>(".item time")) {
      el.textContent = relativeTime(el.dateTime, now);
    }
    const when = $("share-ask-when");
    if (when.dataset.at !== undefined) when.textContent = sharedWhen(Number(when.dataset.at), now);
    for (const el of document.querySelectorAll<HTMLElement>(".tag.expiry")) {
      el.textContent = expiresIn(el.dataset.expires ?? "", now);
    }
  }, 15000);

  let resizeTimer = 0;
  window.addEventListener("resize", () => {
    clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(updateMore, 150);
  });
  // A web font that swaps in wraps the text differently.
  document.fonts.addEventListener("loadingdone", updateMore);
}

/** Finds out whether a session exists: the list answers 401 if not. */
function checkSession(): void {
  api.listItems(null, "").then(startMain, (e) => {
    if (e instanceof api.HTTPError && e.status === 401) {
      show("login");
      return;
    }
    toast("Cannot reach BeClip: " + errorText(e));
    window.setTimeout(checkSession, 5000);
  });
}

function start(): void {
  wire();
  // The worker sees only /share: it keeps shares from other apps for this page.
  navigator.serviceWorker?.register("/sw.js", { scope: "/share" }).catch(() => {});
  const share = new URLSearchParams(location.search).get("share");
  if (share !== null) {
    history.replaceState(null, "", "/");
    if (share === "failed") toast("The share didn't arrive. Try sharing again.");
  }
  if (enrollToken()) {
    show("enroll");
    return;
  }
  checkSession();
}

start();
