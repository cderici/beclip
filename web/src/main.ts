// Page wiring: views, rendering, and DOM events. The logic lives in the
// other modules; this file connects them to the document.

import * as api from "./api";
import { Controller } from "./controller";
import { browserClipboardEnv, copyItem } from "./copy";
import { openStream } from "./events";
import type { Item } from "./list";
import { moves } from "./reconcile";
import { relativeExpiry } from "./time";

const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;

const views = {
  login: $("view-login"),
  enroll: $("view-enroll"),
  main: $("view-main"),
};

function show(view: keyof typeof views): void {
  for (const [name, el] of Object.entries(views)) el.hidden = name !== view;
}

let toastTimer = 0;
function toast(message: string): void {
  const el = $("toast");
  el.textContent = message;
  el.hidden = false;
  clearTimeout(toastTimer);
  toastTimer = window.setTimeout(() => (el.hidden = true), 2500);
}

function errorText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

// ---- Main view -------------------------------------------------------

const controller = new Controller({
  listItems: (before, q) => api.listItems(before, q),
  openStream,
  setTimeout: (f, ms) => void window.setTimeout(f, ms),
  changed: render,
  error: toast,
  isUnauthorized: (e) => e instanceof api.HTTPError && e.status === 401,
});

/** Rows by item ID, reused while their item is unchanged. */
const rows = new Map<string, { item: Item; li: HTMLLIElement }>();

/**
 * Updates the two lists in place: pinned items in #pinned, the rest in
 * #items. Unchanged rows stay in the document, so a text selection or
 * focus inside them survives live updates.
 */
function render(): void {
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
  $("pinned-section").hidden = pinned.length === 0;
  place($("pinned"), pinned);
  place($("items"), items.filter((it) => !it.pinned));
  $("empty").hidden = items.length > 0;
  $("sentinel").hidden = controller.state.next === null;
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

function button(label: string, title: string, onClick: () => void, pressed?: boolean): HTMLButtonElement {
  const b = document.createElement("button");
  b.type = "button";
  b.textContent = label;
  b.title = title;
  if (pressed !== undefined) b.setAttribute("aria-pressed", String(pressed));
  b.addEventListener("click", onClick);
  return b;
}

function renderItem(item: Item): HTMLLIElement {
  const li = document.createElement("li");
  li.className = "item";
  li.dataset.id = item.id;
  if (item.pinned) li.classList.add("pinned");
  if (item.sensitive) li.classList.add("sensitive");

  const text = document.createElement("pre");
  text.className = "text";
  text.textContent = item.text ?? (item.preview ?? "") + "…";
  li.append(text);

  const meta = document.createElement("div");
  meta.className = "meta";
  const when = document.createElement("time");
  when.dateTime = item.created_at;
  when.textContent = new Date(item.created_at).toLocaleString();
  meta.append(when);
  if (item.text === undefined) meta.append(` · ${Math.ceil(item.size / 1024)} KiB`);
  if (item.expires_at) {
    const exp = document.createElement("span");
    exp.className = "expiry";
    exp.dataset.expires = item.expires_at;
    exp.textContent = relativeExpiry(item.expires_at, Date.now());
    meta.append(" · ", exp);
  }
  li.append(meta);

  const actions = document.createElement("div");
  actions.className = "actions";
  actions.append(
    // copyItem starts the clipboard write inside the click, as iOS requires.
    button("Copy", "Copy to this device's clipboard", () => {
      copyItem(item, browserClipboardEnv()).then(
        () => toast("Copied"),
        (e) => toast("Copy failed: " + errorText(e)),
      );
    }),
    button(item.pinned ? "Unpin" : "Pin", "Pinned items are kept", () => {
      api.patchItem(item.id, { pinned: !item.pinned }).catch((e) => toast(errorText(e)));
    }, item.pinned),
    button(item.sensitive ? "Not sensitive" : "Sensitive", "Sensitive items expire after a short time", () => {
      api.patchItem(item.id, { sensitive: !item.sensitive }).catch((e) => toast(errorText(e)));
    }, item.sensitive),
    button("Delete", "Delete this item", () => {
      api.deleteItem(item.id).catch((e) => toast(errorText(e)));
    }),
  );
  li.append(actions);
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

  $("add-device").addEventListener("click", () => {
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
    if (!confirm("Delete all unpinned items?")) return;
    api.clearItems().catch((e) => toast(errorText(e)));
  });

  // Whatever the server answers, this device is logged out afterwards.
  $("logout").addEventListener("click", () => {
    api.logout().catch(() => {}).finally(stopMain);
  });

  new IntersectionObserver((entries) => {
    if (entries.some((en) => en.isIntersecting)) void fillScreen();
  }).observe($("sentinel"));

  // Remaining time of sensitive items.
  window.setInterval(() => {
    for (const el of document.querySelectorAll<HTMLElement>(".expiry")) {
      el.textContent = relativeExpiry(el.dataset.expires ?? "", Date.now());
    }
  }, 15000);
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
