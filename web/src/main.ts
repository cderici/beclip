// Page wiring: views, rendering, and DOM events. The logic lives in the
// other modules; this file connects them to the document.

import * as api from "./api";
import { Controller } from "./controller";
import { browserClipboardEnv, copyItem } from "./copy";
import { openStream } from "./events";
import type { Item } from "./list";
import { moves } from "./reconcile";
import { expiresIn, relativeTime } from "./time";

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
  clock: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" aria-hidden="true"><circle cx="12" cy="13" r="8"/><path d="M12 9v4l2.5 2.5M9 2h6"/></svg>',
  trash: '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>',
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

  const items = controller.state.items;
  const wanted = new Set(items.map((it) => it.id));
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
  const all = [...rows.values()].map(({ li }) => ({
    text: li.querySelector<HTMLElement>(".text")!,
    more: li.querySelector<HTMLButtonElement>(".more")!,
  }));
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

  // Top row: when, tags, and the Sensitive toggle on the right.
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
  if (item.text === undefined) meta.append(tag("size", `${Math.ceil(item.size / 1024)} KiB`));
  const sensitive = button("icon labeled", "Sensitive: expires after a short time", icons.clock + "<span>Sensitive</span>", () => {
    api.patchItem(item.id, { sensitive: !item.sensitive }).catch((e) => toast(errorText(e)));
  }, item.sensitive);
  head.append(meta, sensitive);

  const text = document.createElement("pre");
  text.className = "text clamp";
  text.textContent = item.text ?? (item.preview ?? "") + "…";
  if (item.sensitive) {
    // Blurred until revealed; afterwards it is plain text for screen readers.
    text.setAttribute("role", "button");
    text.tabIndex = 0;
    text.setAttribute("aria-label", "Show sensitive text");
    const reveal = () => {
      if (text.classList.contains("shown")) return;
      text.classList.add("shown");
      text.removeAttribute("role");
      text.removeAttribute("aria-label");
      // Focus stays on the text (-1 keeps it focusable by script only).
      text.tabIndex = -1;
      updateMore();
    };
    text.addEventListener("click", reveal);
    text.addEventListener("keydown", (e) => {
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        reveal();
      }
    });
  }

  const more = document.createElement("button");
  more.type = "button";
  more.className = "more";
  more.textContent = "Show more";
  more.hidden = true;
  more.setAttribute("aria-expanded", "false");
  more.addEventListener("click", () => {
    const clamped = text.classList.toggle("clamp");
    more.textContent = clamped ? "Show more" : "Show less";
    more.setAttribute("aria-expanded", String(!clamped));
  });

  // Bottom row: Pin and Delete on the left, Copy on the right.
  const actions = document.createElement("div");
  actions.className = "actions";
  const copy = document.createElement("button");
  copy.type = "button";
  copy.className = "primary";
  copy.textContent = "Copy";
  copy.title = "Copy to this device's clipboard";
  let copiedTimer = 0;
  copy.addEventListener("click", () => {
    // copyItem starts the clipboard write inside the click, as iOS requires.
    copyItem(item, browserClipboardEnv()).then(
      () => {
        announce("Copied");
        copy.textContent = "Copied ✓";
        copy.classList.add("done");
        clearTimeout(copiedTimer);
        copiedTimer = window.setTimeout(() => {
          copy.textContent = "Copy";
          copy.classList.remove("done");
        }, 1400);
      },
      (e) => toast("Copy failed: " + errorText(e)),
    );
  });
  const spacer = document.createElement("span");
  spacer.className = "spacer";
  actions.append(
    button("icon", item.pinned ? "Unpin" : "Pin", icons.pin, () => {
      api.patchItem(item.id, { pinned: !item.pinned }).catch((e) => toast(errorText(e)));
    }, item.pinned),
    button("icon danger", "Delete", icons.trash, () => {
      api.deleteItem(item.id).catch((e) => toast(errorText(e)));
    }),
    spacer,
    copy,
  );

  li.append(head, text, more, actions);
  return li;
}

/** Loads later pages while the sentinel is on screen. */
async function fillScreen(): Promise<void> {
  const sentinel = $("sentinel");
  while (!sentinel.hidden && sentinel.getBoundingClientRect().top < window.innerHeight) {
    if (!(await controller.loadMore())) return;
  }
}

async function add(text: string): Promise<void> {
  if (text === "") return;
  try {
    await api.createItem(text);
  } catch (e) {
    toast(errorText(e));
  }
}

function startMain(): void {
  show("main");
  controller.start();
}

function stopMain(): void {
  controller.stop();
  show("login");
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
    const box = $<HTMLTextAreaElement>("add-text");
    const text = box.value;
    box.value = "";
    void add(text);
  });

  let searchTimer = 0;
  $<HTMLInputElement>("search").addEventListener("input", (e) => {
    clearTimeout(searchTimer);
    searchTimer = window.setTimeout(() => {
      void controller.setQuery((e.target as HTMLInputElement).value);
    }, 250);
  });

  // A paste anywhere adds an item, except inside the text fields.
  document.addEventListener("paste", (e) => {
    if (views.main.hidden) return;
    const target = e.target as HTMLElement | null;
    if (target && (target.id === "search" || target.id === "add-text" || target.id === "enroll-label")) return;
    const text = e.clipboardData?.getData("text/plain") ?? "";
    if (text !== "") {
      e.preventDefault();
      void add(text);
    } else if ((e.clipboardData?.files.length ?? 0) > 0) {
      toast("Images and files arrive in a later version");
    }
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
    if (entries.some((en) => en.isIntersecting)) void fillScreen();
  }).observe($("sentinel"));

  // Relative times and the remaining time of sensitive items.
  window.setInterval(() => {
    const now = Date.now();
    for (const el of document.querySelectorAll<HTMLTimeElement>(".item time")) {
      el.textContent = relativeTime(el.dateTime, now);
    }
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
  if (enrollToken()) {
    show("enroll");
    return;
  }
  checkSession();
}

start();
