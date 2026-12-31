import { type BrowserContext, type Locator, type Page, type Request, expect, test } from "@playwright/test";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";

// The enrollment link comes from "beclip admin enroll", run before the test.
const enrollLink = process.env.ENROLL_LINK ?? "";
// The link for a second device comes from "Add device" in the first test.
let deviceLink = "";
// The page of that device, signed in by the second test and used by the later ones.
let device: Page | undefined;

/** Gives the context a virtual platform passkey authenticator. */
async function addAuthenticator(context: BrowserContext, page: Page): Promise<void> {
  const cdp = await context.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
    },
  });
}

/** Registers a passkey on this page with a one-time link; this also signs in. */
async function enroll(page: Page, link: string, label: string): Promise<void> {
  await page.goto(link);
  await page.getByLabel("Device name").fill(label);
  await page.getByRole("button", { name: "Register" }).click();
  await expect(page.locator("#view-main")).toBeVisible();
  await expect(page).toHaveURL(/\/$/);
}

async function clipboardText(page: Page): Promise<string> {
  return page.evaluate(() => navigator.clipboard.readText());
}

test("enroll, paste, live update, copy, show more, pin, unpin, sensitive, delete, notes, sign in again, images, files, links, shares and sharing out", async ({ browser }) => {
  expect(enrollLink, "ENROLL_LINK must be set").toContain("/enroll#t=");
  const context = await browser.newContext();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const first = await context.newPage();
  await addAuthenticator(context, first);

  await enroll(first, enrollLink, "e2e");

  // A second tab of the same browser shares the session.
  const second = await context.newPage();
  await second.goto("/");
  await expect(second.locator("#view-main")).toBeVisible();

  // Paste anywhere on the first tab adds an item; the second tab sees it
  // live. The empty list appears only once the second tab's stream is open.
  await expect(second.locator("#empty")).toBeVisible();
  await expect(second.locator("#status")).toHaveText("Live");
  await first.evaluate(() => {
    const dt = new DataTransfer();
    dt.setData("text/plain", "pasted from e2e\nsecond line");
    document.body.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true }));
  });
  const item = second.locator("#items .item").first();
  await expect(item.locator(".text")).toHaveText("pasted from e2e\nsecond line");

  // Copy on the second tab puts the exact text on the clipboard.
  // The button shows a check mark for a moment.
  const copy = item.getByRole("button", { name: "Copy" });
  const copyIcon = await copy.innerHTML();
  await copy.click();
  await expect(copy).toHaveClass(/done/);
  expect(await copy.innerHTML()).not.toBe(copyIcon);
  await expect.poll(() => clipboardText(second)).toBe("pasted from e2e\nsecond line");
  await expect(copy).not.toHaveClass(/done/);
  expect(await copy.innerHTML()).toBe(copyIcon);
  // A click counts also when the check mark goes away during it.
  await copy.click();
  await second.evaluate(() => navigator.clipboard.writeText("something else"));
  await copy.hover();
  await second.mouse.down();
  await expect(copy).not.toHaveClass(/done/);
  await second.mouse.up();
  await expect.poll(() => clipboardText(second)).toBe("pasted from e2e\nsecond line");
  await expect(copy).not.toHaveClass(/done/);
  // A short item has no "Show more".
  await expect(item.getByRole("button", { name: "Show more" })).toBeHidden();

  // An item over 64 KiB is copied through ClipboardItem with a fetch.
  const big = "x".repeat(64 * 1024) + "end";
  await first.getByLabel("New item", { exact: true }).fill(big);
  await first.getByRole("button", { name: "Add", exact: true }).click();
  const bigItem = second.locator("#items .item").first();
  await expect(bigItem.locator(".meta")).toContainText("KiB");
  await bigItem.getByRole("button", { name: "Copy" }).click();
  // The write waits for a fetch of the full text, so poll the clipboard.
  await expect.poll(() => clipboardText(second)).toBe(big);
  // Infinite scroll keeps loading while the screen is not full: one item
  // per page on a screen taller than the list loads both items.
  const tall = await context.newPage();
  await tall.setViewportSize({ width: 1280, height: 4000 });
  await tall.route(/\/api\/items(\?|$)/, (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const url = new URL(route.request().url());
    url.searchParams.set("limit", "1");
    return route.continue({ url: url.toString() });
  });
  await tall.goto("/");
  await expect(tall.locator("#items .item")).toHaveCount(2);
  await expect(tall.locator("#sentinel")).toBeHidden();
  await expect(tall.locator("#loading")).toBeHidden();
  await tall.close();

  // Its long preview is clamped behind "Show more".
  await bigItem.getByRole("button", { name: "Show more" }).click();
  await expect(bigItem.locator(".text")).not.toHaveClass(/clamp/);
  await expect(bigItem.getByRole("button", { name: "Show less" })).toBeVisible();

  // When a web font swaps in, the cards are measured again: narrow the
  // short item's text so it wraps past 4 lines, then signal a font load.
  await second.evaluate(() => {
    document.querySelector<HTMLElement>("#items .item:last-child .text")!.style.width = "3em";
    document.fonts.dispatchEvent(new Event("loadingdone"));
  });
  await expect(second.locator("#items .item:last-child").getByRole("button", { name: "Show more" })).toBeVisible();

  // The menu closes on Escape, giving focus back to its button, and on a
  // click elsewhere.
  await first.getByRole("button", { name: "Menu" }).click();
  await expect(first.locator("#menu")).toBeVisible();
  await first.keyboard.press("Escape");
  await expect(first.locator("#menu")).toBeHidden();
  await expect(first.locator("#menu-button")).toBeFocused();
  await first.getByRole("button", { name: "Menu" }).click();
  await first.locator("#items-section .label").click();
  await expect(first.locator("#menu")).toBeHidden();

  // Pinning moves the item into the pinned section on both tabs, above the
  // newer big item; unpinning moves it back. Then delete; both tabs follow.
  await first.locator("#items .item", { hasText: "pasted from e2e" }).getByRole("button", { name: "Pin", exact: true }).click();
  await expect(second.locator("#pinned .item")).toHaveText([/pasted from e2e/]);
  await expect(second.locator("#items .item")).toHaveCount(1);
  await first.locator("#pinned .item").getByRole("button", { name: "Unpin", exact: true }).click();
  await expect(second.locator("#pinned-section")).toBeHidden();
  await expect(second.locator("#items .item")).toHaveCount(2);
  // A sensitive item is blurred on every tab until its text is clicked, or
  // focused and Enter is pressed; focus stays on it.
  const small = first.locator("#items .item", { hasText: "pasted from e2e" });
  await small.getByRole("button", { name: /^Sensitive/ }).click();
  const secret = second.locator("#items .item.sensitive .text");
  await expect(secret).toHaveAttribute("role", "button");
  await expect(secret).not.toHaveClass(/shown/);
  await secret.focus();
  await second.keyboard.press("Enter");
  await expect(secret).toHaveClass(/shown/);
  await expect(secret).toBeFocused();
  await small.getByRole("button", { name: "Delete" }).click();
  await expect(second.locator("#items .item", { hasText: "pasted from e2e" })).toHaveCount(0);
  await expect(second.locator("#items .item")).toHaveCount(1);

  // Notes: a note added on one tab shows on the other at once.
  await first.getByLabel("New item", { exact: true }).fill("https://example.com/report");
  await first.getByRole("button", { name: "Add", exact: true }).click();
  const linkFirst = first.locator(".item", { hasText: "https://example.com/report" });
  const linkSecond = second.locator(".item", { hasText: "https://example.com/report" });
  await expect(linkSecond).toHaveCount(1);
  await linkFirst.getByRole("button", { name: "Add note" }).click();
  await expect(linkFirst.getByLabel("Note", { exact: true })).toBeFocused();
  await first.keyboard.type("for the March invoice");
  await first.keyboard.press("Enter");
  await expect(linkFirst.locator(".note-edit")).toHaveCount(0);
  await expect(linkFirst.locator(".item-note")).toHaveText("for the March invoice");
  await expect(linkSecond.locator(".item-note")).toHaveText("for the March invoice");

  // Search finds the item by its note.
  await second.getByRole("button", { name: "Search" }).click();
  await second.getByRole("searchbox").fill("march");
  await expect(second.locator(".item")).toHaveCount(1);
  await expect(second.locator(".item .item-note")).toHaveText("for the March invoice");
  await second.getByRole("button", { name: "Search" }).click();
  await expect(second.locator(".item")).toHaveCount(2);

  // An open editor keeps its text, focus and caret while the card is built
  // again and moves: here the other tab pins the item.
  await linkSecond.getByRole("button", { name: "Edit note" }).click();
  const secondInput = second.getByLabel("Note", { exact: true });
  await expect(secondInput).toBeFocused();
  await expect(secondInput).toHaveValue("for the March invoice");
  await second.keyboard.type(" (paid)");
  await second.keyboard.press("Home");
  await linkFirst.getByRole("button", { name: "Pin", exact: true }).click();
  await expect(second.locator("#pinned .item")).toHaveCount(1);
  await expect(second.locator("#pinned").getByLabel("Note", { exact: true })).toBeFocused();
  await expect(secondInput).toHaveValue("for the March invoice (paid)");
  expect(await secondInput.evaluate((el: HTMLInputElement) => [el.selectionStart, el.selectionEnd])).toEqual([0, 0]);

  // A paste into the note goes into the note; it adds no item.
  await second.evaluate(() => navigator.clipboard.writeText("Q1 "));
  await second.keyboard.press("ControlOrMeta+V");
  await expect(secondInput).toHaveValue("Q1 for the March invoice (paid)");
  await second.evaluate(() => {
    const dt = new DataTransfer();
    dt.setData("text/plain", "pasted after the note");
    document.body.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true }));
  });
  await expect(second.locator(".item", { hasText: "pasted after the note" })).toHaveCount(1);
  await expect(second.locator(".item", { hasText: "Q1" })).toHaveCount(0);
  await second.locator(".item", { hasText: "pasted after the note" }).getByRole("button", { name: "Delete" }).click();
  await expect(second.locator(".item")).toHaveCount(2);

  // Escape cancels: the note stays as it was, and focus goes to the Note button.
  await secondInput.press("Escape");
  await expect(linkSecond.locator(".note-edit")).toHaveCount(0);
  await expect(linkSecond.locator(".item-note")).toHaveText("for the March invoice");
  await expect(linkSecond.getByRole("button", { name: "Edit note" })).toBeFocused();

  // A sensitive item's note stays readable while its text is blurred.
  await linkFirst.getByRole("button", { name: /^Sensitive/ }).click();
  await expect(linkSecond).toHaveClass(/sensitive/);
  await expect(linkSecond.locator(".text")).toHaveClass(/reveal/);
  expect(await linkSecond.locator(".item-note").evaluate((el) => getComputedStyle(el).filter)).toBe("none");
  await expect(linkSecond.locator(".item-note")).toHaveText("for the March invoice");
  // The card was built again; its Note button kept the focus from Escape.
  await expect(linkSecond.getByRole("button", { name: "Edit note" })).toBeFocused();

  // Saving an empty note removes it on both tabs.
  await linkFirst.getByRole("button", { name: "Edit note" }).click();
  await linkFirst.getByLabel("Note", { exact: true }).fill("");
  await linkFirst.getByRole("button", { name: "Save" }).click();
  await expect(linkSecond.locator(".item-note")).toHaveCount(0);
  await expect(linkFirst.locator(".item-note")).toHaveCount(0);
  await expect(linkFirst.getByRole("button", { name: "Add note" })).toBeVisible();

  // The Enter that ends an input method's composition doesn't save. While
  // a save runs, Cancel and Escape do nothing. A failed save keeps the
  // editor and its text; the input gets the focus back only when the user
  // hasn't moved it elsewhere.
  const patchRoute = /\/api\/items\/[^/]+$/;
  let patches = 0;
  let failNow = () => {};
  await first.route(patchRoute, async (route) => {
    if (route.request().method() !== "PATCH") return route.continue();
    patches++;
    await new Promise<void>((resolve) => (failNow = resolve));
    await route.fulfill({ status: 500, contentType: "application/json", body: '{"error":"boom"}' });
  });
  await linkFirst.getByRole("button", { name: "Add note" }).click();
  const firstInput = linkFirst.getByLabel("Note", { exact: true });
  await firstInput.fill("will fail");
  const savedOnComposingEnter = await firstInput.evaluate((el: HTMLInputElement) => {
    el.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true, cancelable: true }));
    return el.readOnly;
  });
  expect(savedOnComposingEnter).toBe(false);
  await firstInput.press("Enter");
  await expect.poll(() => patches).toBe(1);
  await expect(linkFirst.getByRole("button", { name: "Cancel" })).toBeDisabled();
  await firstInput.press("Escape");
  await expect(linkFirst.locator(".note-edit")).toHaveCount(1);
  await first.getByLabel("New item", { exact: true }).click();
  failNow();
  await expect(first.locator("#toast")).toHaveText("boom");
  await expect(linkFirst.getByRole("button", { name: "Save" })).toBeEnabled();
  await expect(linkFirst.getByRole("button", { name: "Cancel" })).toBeEnabled();
  await expect(first.getByLabel("New item", { exact: true })).toBeFocused();
  await linkFirst.getByRole("button", { name: "Save" }).click();
  await expect.poll(() => patches).toBe(2);
  failNow();
  await expect(linkFirst.getByRole("button", { name: "Save" })).toBeEnabled();
  await expect(firstInput).toHaveValue("will fail");
  await expect(firstInput).toBeFocused();
  await first.unroute(patchRoute);

  // With the menu open, Escape closes only the menu. Cancel closes the
  // editor and leaves the note as it was.
  await first.getByRole("button", { name: "Menu" }).click();
  await firstInput.focus();
  await expect(first.locator("#menu")).toBeVisible();
  await first.keyboard.press("Escape");
  await expect(first.locator("#menu")).toBeHidden();
  await expect(firstInput).toHaveValue("will fail");
  await linkFirst.getByRole("button", { name: "Cancel" }).click();
  await expect(linkFirst.locator(".note-edit")).toHaveCount(0);
  await expect(linkFirst.locator(".item-note")).toHaveCount(0);
  await expect(linkFirst.getByRole("button", { name: "Add note" })).toBeFocused();

  // A reload of the list, which every stream reconnect does, keeps an open
  // editor and its focus, also on a card beyond the first page: here a
  // page holds one item, and the older item is on the second page.
  const paged = await context.newPage();
  await paged.setViewportSize({ width: 1280, height: 4000 });
  await paged.addInitScript(() => {
    const Native = window.EventSource;
    const w = window as unknown as { streams: EventSource[] };
    w.streams = [];
    window.EventSource = class extends Native {
      constructor(url: string | URL, init?: EventSourceInit) {
        super(url, init);
        w.streams.push(this);
      }
    };
  });
  let lists = 0;
  await paged.route(/\/api\/items(\?|$)/, (route) => {
    if (route.request().method() !== "GET") return route.continue();
    lists++;
    const url = new URL(route.request().url());
    url.searchParams.set("limit", "1");
    return route.continue({ url: url.toString() });
  });
  await paged.goto("/");
  await expect(paged.locator("#status")).toHaveText("Live");
  await expect(paged.locator(".item")).toHaveCount(2);
  const older = paged.locator("#items .item");
  await older.getByRole("button", { name: "Add note" }).click();
  await paged.keyboard.type("draft on page 2");
  const listsBefore = lists;
  await paged.evaluate(() => {
    const w = window as unknown as { streams: EventSource[] };
    w.streams[w.streams.length - 1].onopen?.(new Event("open"));
  });
  // The reload fetches the first page, then the second one comes back.
  await expect.poll(() => lists).toBeGreaterThanOrEqual(listsBefore + 2);
  await expect(paged.locator(".item")).toHaveCount(2);
  await expect(older.getByLabel("Note", { exact: true })).toHaveValue("draft on page 2");
  await expect(older.getByLabel("Note", { exact: true })).toBeFocused();
  await paged.close();

  // When the live update arrives before the save's response, the editor
  // still closes once the response arrives. Meanwhile the user types
  // elsewhere, and the end of the save leaves that focus alone.
  let release = () => {};
  const released = new Promise<void>((resolve) => (release = resolve));
  await first.route(patchRoute, async (route) => {
    if (route.request().method() !== "PATCH") return route.continue();
    const response = await route.fetch();
    await released;
    await route.fulfill({ response });
  });
  await linkFirst.getByRole("button", { name: "Add note" }).click();
  await linkFirst.getByLabel("Note", { exact: true }).fill("held save");
  await linkFirst.getByRole("button", { name: "Save" }).click();
  await expect(linkFirst.getByRole("button", { name: "Edit note" })).toBeVisible();
  await expect(linkFirst.locator(".note-edit")).toHaveCount(1);
  await expect(linkFirst.getByRole("button", { name: "Save" })).toBeDisabled();
  const newItem = first.getByLabel("New item", { exact: true });
  await newItem.click();
  await first.keyboard.type("abc");
  release();
  await expect(linkFirst.locator(".note-edit")).toHaveCount(0);
  await expect(linkFirst.locator(".item-note")).toHaveText("held save");
  await first.keyboard.type("def");
  await expect(newItem).toHaveValue("abcdef");
  await expect(newItem).toBeFocused();
  await newItem.fill("");
  await first.unroute(patchRoute);

  // A save that ends while its card's Note button has the focus leaves the
  // focus on that button.
  let releaseAgain = () => {};
  const releasedAgain = new Promise<void>((resolve) => (releaseAgain = resolve));
  await first.route(patchRoute, async (route) => {
    if (route.request().method() !== "PATCH") return route.continue();
    const response = await route.fetch();
    await releasedAgain;
    await route.fulfill({ response });
  });
  await linkFirst.getByRole("button", { name: "Edit note" }).click();
  await linkFirst.getByLabel("Note", { exact: true }).fill("held again");
  await linkFirst.getByLabel("Note", { exact: true }).press("Enter");
  await linkFirst.getByRole("button", { name: "Edit note" }).focus();
  releaseAgain();
  await expect(linkFirst.locator(".item-note")).toHaveText("held again");
  await expect(linkFirst.locator(".note-edit")).toHaveCount(0);
  await expect(linkFirst.getByRole("button", { name: "Edit note" })).toBeFocused();
  await first.unroute(patchRoute);
  await linkFirst.getByRole("button", { name: "Delete" }).click();
  await expect(linkSecond).toHaveCount(0);

  // After a sign-out while a Note button has focus, the next sign-in doesn't
  // give that card the focus back. Here the session ends on the server, the
  // page finds it gone, and the sign-in doesn't move the focus (as in
  // browsers where a click doesn't focus a button).
  const bigNote = first.locator("#items .item").getByRole("button", { name: "Add note" });
  await bigNote.focus();
  await first.evaluate(() => fetch("/auth/logout", { method: "POST" }));
  await expect(first.locator("#view-login")).toBeVisible();
  await first.evaluate(() => document.getElementById("login-button")!.click());
  await expect(first.locator("#items .item")).toHaveCount(1);
  await expect(bigNote).not.toBeFocused();

  // Log out, then sign in with the passkey from a fresh page load.
  await first.getByRole("button", { name: "Menu" }).click();
  await first.getByRole("button", { name: "Log out" }).click();
  await expect(first.locator("#view-login")).toBeVisible();
  await first.reload();
  await first.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(first.locator("#view-main")).toBeVisible();
  await expect(first.locator("#items .item")).toHaveCount(1);
  await expect(first.locator("#items .item .meta")).toContainText("KiB");

  // Images, files and links, watched live from another tab.
  const other = await context.newPage();
  await other.goto("/");
  await expect(other.locator("#items .item")).toHaveCount(1);

  // A pasted screenshot shows on both tabs and copies as an image.
  await first.evaluate(async () => {
    const canvas = new OffscreenCanvas(3, 2);
    const ctx = canvas.getContext("2d")!;
    ctx.fillStyle = "#ff7a33";
    ctx.fillRect(0, 0, 3, 2);
    const blob = await canvas.convertToBlob({ type: "image/png" });
    const dt = new DataTransfer();
    dt.items.add(new File([blob], "shot.png", { type: "image/png" }));
    document.body.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true }));
  });
  const imageCard = other.locator("#items .item:has(.media)");
  await expect(imageCard.locator("img")).toHaveAttribute("alt", "shot.png");
  await expect.poll(() => imageCard.locator("img").evaluate((img: HTMLImageElement) => img.naturalWidth)).toBe(3);
  await imageCard.getByRole("button", { name: "Copy" }).click();
  await expect(imageCard.getByRole("button", { name: "Copy" })).toHaveClass(/done/);
  await expect.poll(() => other.evaluate(async () => (await navigator.clipboard.read())[0]?.types.join(","))).toBe("image/png");

  // A dropped file shows as a download under its own name.
  await first.evaluate(() => {
    const dt = new DataTransfer();
    dt.items.add(new File(["hello file\n"], 'notes "v2".txt', { type: "text/plain" }));
    for (const type of ["dragenter", "dragover", "drop"]) {
      document.body.dispatchEvent(new DragEvent(type, { dataTransfer: dt, bubbles: true, cancelable: true }));
    }
  });
  await expect(first.locator("#drop")).toBeHidden();
  const fileCard = other.locator("#items .item:has(.file)");
  await expect(fileCard.locator(".name")).toHaveText('notes "v2".txt');
  const download = fileCard.getByRole("link", { name: "Download" });
  await expect(download).toHaveAttribute("download", 'notes "v2".txt');
  const fetched = await other.evaluate(async (href) => {
    const res = await fetch(href!);
    return [res.headers.get("content-disposition"), await res.text()];
  }, await download.getAttribute("href"));
  expect(fetched).toEqual(['attachment; filename="notes \\"v2\\".txt"', "hello file\n"]);

  // Search finds the file by its name.
  await other.getByRole("button", { name: "Search" }).click();
  await other.getByRole("searchbox").fill("notes");
  await expect(other.locator("#items .item")).toHaveCount(1);
  await expect(other.locator("#items .item .file .name")).toHaveText('notes "v2".txt');
  await other.getByRole("searchbox").press("Escape");
  await expect(other.locator("#items .item")).toHaveCount(3);

  // Links in text open in a new tab; trailing punctuation stays outside.
  await first.getByLabel("New item", { exact: true }).fill("docs at https://example.com/beclip. done");
  await first.getByRole("button", { name: "Add", exact: true }).click();
  const link = other.locator("#items .item .text a");
  await expect(link).toHaveAttribute("href", "https://example.com/beclip");
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveText("https://example.com/beclip");

  // In a sensitive item the link can't be used until the item is revealed.
  await first.locator("#items .item", { hasText: "docs at" }).getByRole("button", { name: /^Sensitive/ }).click();
  const secretLink = other.locator("#items .item.sensitive .text a");
  await expect(secretLink).toHaveAttribute("tabindex", "-1");
  let opened = 0;
  context.on("page", () => opened++);
  // The link takes no pointer events while blurred; a click at its spot
  // lands on the blurred text, as a real tap would.
  await secretLink.click({ force: true });
  await expect(other.locator("#items .item.sensitive .text")).toHaveClass(/shown/);
  await expect(secretLink).not.toHaveAttribute("tabindex", /.*/);
  expect(opened, "the first click reveals instead of opening the link").toBe(0);

  // A JPEG is copied as a PNG of the same size.
  await first.evaluate(async () => {
    const canvas = new OffscreenCanvas(4, 3);
    canvas.getContext("2d")!.fillRect(0, 0, 4, 3);
    const blob = await canvas.convertToBlob({ type: "image/jpeg" });
    const dt = new DataTransfer();
    dt.items.add(new File([blob], "photo.jpg", { type: "image/jpeg" }));
    document.body.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true }));
  });
  const jpegCard = other.locator("#items .item:has(img[alt='photo.jpg'])");
  await jpegCard.getByRole("button", { name: "Copy" }).click();
  await expect(jpegCard.getByRole("button", { name: "Copy" })).toHaveClass(/done/);
  const copied = await other.evaluate(async () => {
    const [entry] = await navigator.clipboard.read();
    const bitmap = await createImageBitmap(await entry!.getType("image/png"));
    return [entry!.types.join(","), bitmap.width, bitmap.height];
  });
  expect(copied).toEqual(["image/png", 4, 3]);

  // On a phone the text box is the only place to paste: a file pasted there
  // is uploaded and the box stays empty.
  const kept = await first.evaluate(() => {
    const box = document.getElementById("add-text") as HTMLTextAreaElement;
    const dt = new DataTransfer();
    dt.items.add(new File(["from the phone"], "phone.txt", { type: "text/plain" }));
    const notCancelled = box.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    return [notCancelled, box.value];
  });
  expect(kept).toEqual([false, ""]);
  await expect(other.locator("#items .item .file .name", { hasText: "phone.txt" })).toBeVisible();

  // The drop overlay shows while a file is dragged over the page, also
  // across child elements, and a refused upload says why.
  const dragOverlay = (types: string[]) =>
    first.evaluate((types) => {
      const dt = new DataTransfer();
      dt.items.add(new File([""], "empty.txt", { type: "text/plain" }));
      for (const type of types) {
        document.body.dispatchEvent(new DragEvent(type, { dataTransfer: dt, bubbles: true, cancelable: true }));
      }
    }, types);
  await dragOverlay(["dragenter", "dragenter"]);
  await expect(first.locator("#drop")).toBeVisible();
  await dragOverlay(["dragleave"]);
  await expect(first.locator("#drop")).toBeVisible();
  await dragOverlay(["dragleave"]);
  await expect(first.locator("#drop")).toBeHidden();
  await dragOverlay(["dragenter", "drop"]);
  await expect(first.locator("#toast")).toHaveText("the item is empty");

  // At phone width a file with a long name and type fits on screen.
  await other.setViewportSize({ width: 360, height: 740 });
  await first.evaluate(() => {
    const dt = new DataTransfer();
    const type = "application/vnd.openxmlformats-officedocument.wordprocessingml.document";
    dt.items.add(new File(["docx"], "a-really-long-file-name-for-the-quarterly-report-final-v2.docx", { type }));
    document.body.dispatchEvent(new DragEvent("drop", { dataTransfer: dt, bubbles: true, cancelable: true }));
  });
  const docx = other.locator("#items .item:has(.file .name:text-matches('quarterly'))");
  await expect(docx).toBeVisible();
  expect(await other.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
  const box = await docx.getByRole("link", { name: "Download" }).boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(360);

  // Several dropped files upload one after another, so the newest-first
  // list follows the drop order: the second file lands above the first,
  // even when the first is much bigger.
  await first.evaluate(() => {
    const dt = new DataTransfer();
    dt.items.add(new File(["a".repeat(2 << 20)], "first-big.bin", { type: "application/octet-stream" }));
    dt.items.add(new File(["b"], "second-small.txt", { type: "text/plain" }));
    document.body.dispatchEvent(new DragEvent("drop", { dataTransfer: dt, bubbles: true, cancelable: true }));
  });
  await expect(other.locator("#items .file .name", { hasText: "first-big.bin" })).toBeVisible();
  await expect(other.locator("#items .file .name", { hasText: "second-small.txt" })).toBeVisible();
  const order = await other.locator("#items .file .name").allTextContents();
  expect(order.indexOf("second-small.txt")).toBeLessThan(order.indexOf("first-big.bin"));

  // Shares from other apps arrive as a multipart POST to /share, which the
  // service worker keeps. The page asks before it uploads anything.
  await expect
    .poll(() => first.evaluate(async () => (await navigator.serviceWorker.getRegistration("/share"))?.active?.state))
    .toBe("activated");
  await share(first, { title: "Shared title", text: "see https://example.org/a" }, [
    { name: "Grüße.txt", type: "text/plain", body: "grüße" },
    { name: "two.txt", type: "text/plain", body: "two" },
  ]);
  const ask = first.locator("#share-ask");
  await expect(ask.locator("h2")).toHaveText("Add these 3 shared items?");
  await expect(ask.locator(".when")).toHaveText("Shared just now");
  await expect(ask.locator("pre")).toHaveText("Shared title\nsee https://example.org/a");
  await expect(ask.locator("li")).toHaveText(["Grüße.txt (7 B)", "two.txt (3 B)"]);
  expect(await serverItems(first, "Shared title")).toEqual([]);
  await ask.getByRole("button", { name: "Add", exact: true }).click();
  await expect(ask).toBeHidden();
  await expect(first.locator("#toast")).toHaveText("Added from share");
  expect(await serverItems(first, "Shared title")).toEqual(["Shared title\nsee https://example.org/a"]);
  expect(new URL(first.url()).search).toBe("");
  await expect(other.locator("#items .item .text", { hasText: "Shared title" })).toHaveText("Shared title\nsee https://example.org/a");
  const shared = await other.locator("#items .file .name").allTextContents();
  expect(shared.indexOf("two.txt")).toBeGreaterThanOrEqual(0);
  expect(shared.indexOf("two.txt")).toBeLessThan(shared.indexOf("Grüße.txt"));

  // Any website can send a share too: a form on another site (127.0.0.1 is
  // not localhost) that posts to /share is asked about like a share from an
  // app, and Discard keeps it off the server. docs/threat-model.md lists this.
  const shareURL = new URL("/share", first.url()).href;
  const site = createServer((_req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end(`<form method="POST" enctype="multipart/form-data" action="${shareURL}">
      <input name="text" value="from another site"></form><script>document.forms[0].submit()</script>`);
  });
  await new Promise<void>((resolve) => site.listen(0, "127.0.0.1", resolve));
  const visitor = await context.newPage();
  await visitor.goto(`http://127.0.0.1:${(site.address() as AddressInfo).port}/`);
  await expect(visitor.locator("#share-ask h2")).toHaveText("Add this shared item?");
  await expect(visitor.locator("#share-ask pre")).toHaveText("from another site");
  await visitor.getByRole("button", { name: "Discard" }).click();
  await expect(visitor.locator("#share-ask")).toBeHidden();
  await expect(visitor.locator("#toast")).toHaveText("Share discarded");
  expect(await serverItems(visitor, "from another site")).toEqual([]);
  await visitor.close();
  site.close();

  // Shares made while signed out wait, and after sign-in each is asked
  // about in turn, with only its own parts.
  await first.getByRole("button", { name: "Menu" }).click();
  await first.getByRole("button", { name: "Log out" }).click();
  await expect(first.locator("#view-login")).toBeVisible();
  const long = "w".repeat(300); // no other item holds a run of w
  await share(first, { text: long }, [{ name: "early.txt", type: "text/plain", body: "early" }]);
  await share(first, {}, [{ name: "late.txt", type: "text/plain", body: "late" }]);
  await expect(first.locator("#share-waiting")).toBeVisible();
  await expect(first.locator("#toast")).toBeHidden(); // the earlier toast is gone
  await first.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(ask.locator("h2")).toHaveText("Add these 2 shared items?");
  await expect(ask.locator("pre")).toHaveText(long);
  await expect(ask.locator("li")).toHaveText(["early.txt (5 B)"]);
  // Signing out and in again while the question waits shows it again, and
  // no second review starts: the two answers below upload one item.
  let itemPosts = 0;
  const countItemPosts = (r: Request) => {
    if (r.method() === "POST" && new URL(r.url()).pathname === "/api/items") itemPosts++;
  };
  first.on("request", countItemPosts);
  await first.getByRole("button", { name: "Menu" }).click();
  await first.getByRole("button", { name: "Log out" }).click();
  await expect(first.locator("#share-waiting")).toBeVisible();
  await first.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(ask.locator("h2")).toHaveText("Add these 2 shared items?");
  await expect(ask.locator("li")).toHaveText(["early.txt (5 B)"]);
  // At phone width a long unbroken text fits on screen.
  await first.setViewportSize({ width: 360, height: 740 });
  expect(await first.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
  await first.setViewportSize({ width: 1280, height: 720 });
  await ask.getByRole("button", { name: "Discard" }).click();
  await expect(first.locator("#toast")).toHaveText("Share discarded");
  await expect(ask.locator("h2")).toHaveText("Add this shared item?");
  await expect(ask.locator("pre")).toBeHidden();
  await expect(ask.locator("li")).toHaveText(["late.txt (4 B)"]);
  await ask.getByRole("button", { name: "Add", exact: true }).click();
  await expect(ask).toBeHidden();
  await expect(first.locator("#toast")).toHaveText("Added from share");
  await expect(first.locator("#items .file .name", { hasText: "late.txt" })).toBeVisible();
  first.off("request", countItemPosts);
  expect(itemPosts).toBe(1);
  expect(await serverItems(first, long)).toEqual([]);
  expect(await serverItems(first, "early.txt")).toEqual([]);

  // A double tap answers one question and touches nothing beneath it. The
  // next question takes the place of the one before it, keeps at least its
  // height, and has its buttons disabled for half a second; the last one
  // stays in place for half a second after its answer. "tap one" is the
  // taller question, so its Add spot is below the end of "tap two".
  await share(first, { text: "tap one" }, [
    { name: "tall-1.txt", type: "text/plain", body: "tall 1" },
    { name: "tall-2.txt", type: "text/plain", body: "tall 2" },
    { name: "tall-3.txt", type: "text/plain", body: "tall 3" },
  ]);
  await share(first, { text: "tap two" }, []);
  await expect(ask.locator("pre")).toHaveText("tap one");
  const addButton = ask.getByRole("button", { name: "Add", exact: true });
  await expect(addButton).toBeEnabled();
  const centre = async () => {
    const b = (await addButton.boundingBox())!;
    return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
  };
  const spotOne = await centre();
  let itemChanges = 0;
  const countItemChanges = (r: Request) => {
    if (r.method() !== "GET" && new URL(r.url()).pathname.startsWith("/api/items")) itemChanges++;
  };
  first.on("request", countItemChanges);
  await first.mouse.click(spotOne.x, spotOne.y);
  // The second tap comes once the next question shows, while its buttons
  // are still disabled.
  await expect
    .poll(
      () =>
        first.evaluate(() =>
          document.querySelector<HTMLButtonElement>("#share-add")!.disabled ? document.querySelector("#share-ask-text")!.textContent : "",
        ),
      { intervals: [20] },
    )
    .toBe("tap two");
  expect(await first.evaluate(({ x, y }) => document.elementFromPoint(x, y)?.closest("#share-ask") !== null, spotOne)).toBe(true);
  await first.mouse.click(spotOne.x, spotOne.y);
  await expect(addButton).toBeEnabled();
  await expect(ask.locator("pre")).toHaveText("tap two");
  expect(await serverItems(first, "tap two")).toEqual([]);
  // A double tap on the last question: the second tap lands on its
  // disabled button, not on the cards that move up when it hides.
  const spotTwo = await centre();
  expect(spotTwo.y).toBeLessThan(spotOne.y);
  await first.mouse.dblclick(spotTwo.x, spotTwo.y);
  await expect(ask).toBeVisible();
  await expect(addButton).toBeDisabled();
  await expect(ask).toBeHidden();
  first.off("request", countItemChanges);
  expect(itemChanges).toBe(5); // "tap one" with its three files, and "tap two"
  expect(await serverItems(first, "tap one")).toEqual(["tap one"]);
  expect(await serverItems(first, "tap two")).toEqual(["tap two"]);

  // With no service worker, the server answers and the page says so.
  await first.evaluate(async () => (await navigator.serviceWorker.getRegistration("/share"))?.unregister());
  await share(first, { text: "lost" }, []);
  await expect(first.locator("#toast")).toHaveText("The share didn't arrive. Try sharing again.");

  // Sharing to other apps. Headless Chromium on Linux has no Web Share, so
  // the normal pages show no Share button.
  expect(await first.evaluate(() => typeof navigator.share)).toBe("undefined");
  await expect(first.getByRole("button", { name: "Share", exact: true })).toHaveCount(0);
  // A page with a share function that behaves like Chrome's: it needs a
  // click no older than 5 s, and it records what it gets. The 5 s rule is
  // modelled from the last click, so the test doesn't depend on how long
  // the browser under test keeps a click active.
  const sharer = await context.newPage();
  await sharer.addInitScript(() => {
    const w = window as unknown as { shared: string[] };
    w.shared = [];
    let lastClick = -Infinity;
    addEventListener("pointerup", () => (lastClick = performance.now()), true);
    Object.defineProperty(navigator, "userActivation", {
      value: { get isActive() { return performance.now() - lastClick < 5000; }, hasBeenActive: true },
    });
    Object.defineProperty(navigator, "canShare", { value: (d: ShareData) => (d.files?.length ?? 0) > 0 });
    Object.defineProperty(navigator, "share", {
      value: async (d: ShareData) => {
        if (!navigator.userActivation.isActive) throw new DOMException("no activation", "NotAllowedError");
        lastClick = -Infinity; // like Chrome, a share uses up the click
        if (d.text !== undefined) w.shared.push("text:" + d.text);
        for (const f of d.files ?? []) w.shared.push(`file:${f.name}|${f.type}|${f.size}`);
      },
    });
  });
  await sharer.goto("/");
  const sharedSoFar = () => sharer.evaluate(() => (window as unknown as { shared: string[] }).shared);
  const card = (text: string) => sharer.locator("#items .item", { hasText: text });
  // Each file share completes when its download does, so wait after each.
  await card("docs at").getByRole("button", { name: "Share", exact: true }).click();
  await expect.poll(sharedSoFar).toHaveLength(1);
  await card('notes "v2".txt').getByRole("button", { name: "Share", exact: true }).click();
  await expect.poll(sharedSoFar).toHaveLength(2);
  const shotSize = await sharer.evaluate(async () => {
    const id = document.querySelector<HTMLElement>("#items .item:has(img[alt='shot.png'])")!.dataset.id;
    return (await (await fetch(`/api/items/${id}/raw`)).blob()).size;
  });
  await sharer.locator("#items .item:has(img[alt='shot.png'])").getByRole("button", { name: "Share", exact: true }).click();
  await expect.poll(sharedSoFar).toEqual([
    "text:docs at https://example.com/beclip. done",
    'file:notes "v2".txt|text/plain|11',
    `file:shot.png|image/png|${shotSize}`,
  ]);
  // A type the browser won't share is turned down before any download.
  await card("first-big.bin").getByRole("button", { name: "Share", exact: true }).click();
  await expect(sharer.locator("#toast")).toHaveText("Share failed: This browser can't share .bin files; use Download");
  expect(await sharedSoFar()).toHaveLength(3);
  // When the download outlasts the click, a second tap shares without
  // downloading again.
  let rawFetches = 0;
  await sharer.route(/\/api\/items\/[^/]+\/raw$/, async (route) => {
    if (route.request().resourceType() === "fetch") {
      rawFetches++;
      await new Promise((r) => setTimeout(r, 6000));
    }
    await route.continue();
  });
  const two = card("two.txt").getByRole("button", { name: "Share", exact: true });
  await two.click();
  await expect(sharer.locator("#toast")).toHaveText("Tap Share again", { timeout: 15000 });
  await two.click();
  await expect.poll(sharedSoFar).toHaveLength(4);
  expect((await sharedSoFar())[3]).toBe("file:two.txt|text/plain|3");
  expect(rawFetches).toBe(1);
  await sharer.unroute(/\/api\/items\/[^/]+\/raw$/);
  // At phone width the Share buttons fit.
  await sharer.setViewportSize({ width: 360, height: 740 });
  expect(await sharer.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

  // The menu makes a sign-in link for another device.
  await first.getByRole("button", { name: "Menu" }).click();
  await first.getByRole("button", { name: "Add device" }).click();
  await expect(first.locator("#device-link")).toContainText("/enroll#t=");
  deviceLink = (await first.locator("#device-link").textContent())!;

  // While a question waits, its arrival line follows the clock. This step
  // comes last: the fake clock covers every page of the context.
  const later = await context.newPage();
  await later.clock.install();
  await later.goto("/");
  await expect(later.locator("#view-main")).toBeVisible();
  await expect
    .poll(() => later.evaluate(async () => (await navigator.serviceWorker.getRegistration("/share"))?.active?.state))
    .toBe("activated");
  await share(later, { text: "asked a while ago" }, []);
  await expect(later.locator("#share-ask .when")).toHaveText("Shared just now");
  await later.clock.fastForward("02:00:00");
  await expect(later.locator("#share-ask .when")).toHaveText("Shared 2 h ago");
  await later.getByRole("button", { name: "Discard" }).click();
  await expect(later.locator("#toast")).toHaveText("Share discarded");
});

test("a second device adds with notes: typed, pasted, dropped and shared", async ({ browser }) => {
  expect(deviceLink, "the first test must make a link").toContain("/enroll#t=");
  const context = await browser.newContext();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const page = await context.newPage();
  await addAuthenticator(context, page);
  await enroll(page, deviceLink, "e2e second device");
  device = page;
  await page.evaluate(() => fetch("/api/items", { method: "DELETE" }));
  await expect(page.locator(".item")).toHaveCount(0);
  await expect(page.locator("#empty")).toBeVisible();

  const text = page.getByLabel("New item", { exact: true });
  const note = page.getByLabel("Note for the new item");
  const addButton = page.locator("#add-form").getByRole("button", { name: "Add", exact: true });
  const card = (name: string) => page.locator("#items .item", { hasText: name });
  const noteOf = (name: string) => card(name).locator(".item-note");

  // Enter in the note field adds the text with its note, in one request.
  const requests: string[] = [];
  const record = (r: Request) => {
    if (r.method() !== "GET") requests.push(`${r.method()} ${new URL(r.url()).pathname}`);
  };
  page.on("request", record);
  await text.fill("typed text");
  await note.fill(" für März ");
  await note.press("Enter");
  await expect(noteOf("typed text")).toHaveText("für März");
  await expect(text).toHaveValue("");
  await expect(note).toHaveValue("");
  expect(requests).toEqual(["POST /api/items"]);

  // With no text, Add adds nothing and keeps the note.
  await note.fill("for a picture");
  await addButton.click();
  await expect(text).toBeFocused();
  await expect(note).toHaveValue("for a picture");
  expect(requests).toEqual(["POST /api/items"]);
  page.off("request", record);

  // Files pasted into the note field are uploaded with the note (a phone has
  // no other place to paste); text goes into the field.
  await pasteInto(page, "#add-note", { files: [["picture.txt", "p"]] });
  await expect(noteOf("picture.txt")).toHaveText("for a picture");
  await expect(note).toHaveValue("");
  await page.evaluate(() => navigator.clipboard.writeText("from the clipboard"));
  await note.focus();
  await page.keyboard.press("ControlOrMeta+V");
  await expect(note).toHaveValue("from the clipboard");

  // The note goes with a text pasted anywhere, and with every dropped file.
  await pasteInto(page, "body", { text: "pasted text" });
  await expect(noteOf("pasted text")).toHaveText("from the clipboard");
  await expect(note).toHaveValue("");
  await note.fill("both files");
  await drop(page, [["one.txt", "1"], ["two.txt", "2"]]);
  await expect(noteOf("one.txt")).toHaveText("both files");
  await expect(noteOf("two.txt")).toHaveText("both files");
  await expect(note).toHaveValue("");

  // While the box holds a text, the note stays with that text.
  await text.fill("text in the box");
  await note.fill("for the box");
  await drop(page, [["dropped.txt", "3"]]);
  await pasteInto(page, "body", { text: "pasted beside it" });
  await expect(card("dropped.txt")).toHaveCount(1);
  await expect(card("pasted beside it")).toHaveCount(1);
  await expect(noteOf("dropped.txt")).toHaveCount(0);
  await expect(noteOf("pasted beside it")).toHaveCount(0);
  await expect(note).toHaveValue("for the box");
  await addButton.click();
  await expect(noteOf("text in the box")).toHaveText("for the box");

  // A failed add puts text and note back, but only into an empty box.
  const itemsRoute = /\/api\/items$/;
  let fail = () => {};
  await page.route(itemsRoute, async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    await new Promise<void>((resolve) => (fail = resolve));
    await route.fulfill({ status: 500, contentType: "application/json", body: '{"error":"boom"}' });
  });
  const posted = () => page.waitForRequest((r) => r.method() === "POST" && itemsRoute.test(r.url()));
  const failNow = async () => {
    const answered = page.waitForResponse((r) => itemsRoute.test(r.url()) && r.status() === 500);
    fail();
    await answered;
    await expect(page.locator("#toast")).toHaveText("boom");
  };
  await text.fill("fails first");
  await note.fill("its note");
  let request = posted();
  await addButton.click();
  await request;
  await expect(text).toHaveValue("");
  await failNow();
  await expect(text).toHaveValue("fails first");
  await expect(note).toHaveValue("its note");
  request = posted();
  await addButton.click();
  await request;
  await text.fill("newer text");
  await failNow();
  await expect(text).toHaveValue("newer text");
  await expect(note).toHaveValue("");
  // The same when only a note was typed meanwhile.
  await note.fill("newer text's note");
  request = posted();
  await addButton.click();
  await request;
  await note.fill("next note");
  await failNow();
  await expect(text).toHaveValue("");
  await expect(note).toHaveValue("next note");
  // For a paste, only its note goes back.
  await note.fill("paste note");
  request = posted();
  await pasteInto(page, "body", { text: "fails too" });
  await request;
  await expect(note).toHaveValue("");
  await failNow();
  await expect(note).toHaveValue("paste note");
  await expect(text).toHaveValue("");
  await page.unroute(itemsRoute);
  // The note of dropped files goes back only when none was added; the
  // server refuses an empty file.
  await drop(page, [["empty.txt", ""]]);
  await expect(page.locator("#toast")).toHaveText("the item is empty");
  await expect(note).toHaveValue("paste note");
  await drop(page, [["full.txt", "4"], ["empty.txt", ""]]);
  await expect(page.locator("#toast")).toHaveText("the item is empty");
  await expect(noteOf("full.txt")).toHaveText("paste note");
  await expect(note).toHaveValue("");

  // The question about a share has its own note, for all its parts. A
  // website that posts a note can't fill it in.
  await expect
    .poll(() => page.evaluate(async () => (await navigator.serviceWorker.getRegistration("/share"))?.active?.state))
    .toBe("activated");
  const ask = page.locator("#share-ask");
  const shareNote = page.getByLabel("Note for the shared item");
  await share(page, { text: "shared text", note: "posted note" }, [{ name: "shared.txt", type: "text/plain", body: "5" }]);
  await expect(ask.locator("pre")).toHaveText("shared text");
  await expect(shareNote).toHaveValue("");
  await expect(shareNote).not.toBeFocused();
  await expect(shareNote).toBeEnabled();
  await shareNote.fill("for the trip");
  await shareNote.press("Enter");
  await expect(shareNote).toBeDisabled();
  await expect(page.locator("#toast")).toHaveText("Added from share");
  await expect(noteOf("shared text")).toHaveText("for the trip");
  await expect(noteOf("shared.txt")).toHaveText("for the trip");
  await expect(ask).toBeHidden();

  // An upload that is interrupted after the text asks again about the file,
  // with the note. The next share's question starts without one.
  await page.route(itemsRoute, (route) => {
    const headers = route.request().headers();
    if (route.request().method() !== "POST" || headers["content-type"]!.startsWith("text/plain")) return route.continue();
    return route.fulfill({ status: 503, contentType: "application/json", body: '{"error":"try later"}' });
  });
  await share(page, { text: "first half" }, [{ name: "second-half.txt", type: "text/plain", body: "6" }]);
  await expect(shareNote).toBeEnabled();
  await shareNote.fill("keep this note");
  await ask.getByRole("button", { name: "Add", exact: true }).click();
  await expect(page.locator("#toast")).toHaveText("try later");
  await expect(noteOf("first half")).toHaveText("keep this note");
  await page.unroute(itemsRoute);
  await share(page, { text: "another share" }, []);
  await expect(ask.locator("li")).toHaveText(["second-half.txt (1 B)"]);
  await expect(shareNote).toHaveValue("keep this note");
  await ask.getByRole("button", { name: "Add", exact: true }).click();
  await expect(noteOf("second-half.txt")).toHaveText("keep this note");
  await expect(ask.locator("pre")).toHaveText("another share");
  await expect(shareNote).toHaveValue("");
  await ask.getByRole("button", { name: "Discard" }).click();
  await expect(page.locator("#toast")).toHaveText("Share discarded");
});

test("search opens from the header and closes to the whole list", async () => {
  const page = device!;
  expect(page, "the second test must sign in").toBeDefined();
  await page.evaluate(async () => {
    await fetch("/api/items", { method: "DELETE" });
    for (const body of ["alpha one", "beta two"]) {
      await fetch("/api/items", { method: "POST", headers: { "Content-Type": "text/plain" }, body });
    }
  });
  await expect(page.locator(".item .text")).toHaveText(["beta two", "alpha one"]);
  const button = page.getByRole("button", { name: "Search" });
  const field = page.locator("#search");
  let lists = 0;
  const countLists = (r: Request) => {
    if (r.method() === "GET" && new URL(r.url()).pathname === "/api/items") lists++;
  };
  page.on("request", countLists);

  // The page has only the add box until the button opens the field. Closing
  // it without a search asks the server for nothing: neither unused, nor
  // with a text typed right before (the search starts after 250 ms).
  await expect(field).toBeHidden();
  await button.click();
  await expect(field).toBeFocused();
  await expect(button).toHaveAttribute("aria-expanded", "true");
  await button.click();
  await expect(field).toBeHidden();
  await expect(button).toBeFocused();
  await expect(button).toHaveAttribute("aria-expanded", "false");
  await button.click();
  await field.evaluate((el: HTMLInputElement) => {
    el.value = "alp";
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  });
  await expect(field).toBeHidden();
  await expect(button).toBeFocused();
  await page.waitForTimeout(400);
  expect(lists).toBe(0);

  // Escape with the menu open closes only the menu; the search stays. The
  // menu opens above the field.
  await button.click();
  await expect(field).toHaveValue("");
  await page.keyboard.type("alp");
  await expect(page.locator(".item .text")).toHaveText(["alpha one"]);
  await page.getByRole("button", { name: "Menu" }).click();
  await field.focus();
  await page.keyboard.press("Escape");
  await expect(page.locator("#menu")).toBeHidden();
  await page.waitForTimeout(400);
  await expect(field).toHaveValue("alp");
  await expect(page.locator(".item .text")).toHaveText(["alpha one"]);
  expect(lists).toBe(1);
  await page.getByRole("button", { name: "Menu" }).click();
  await page.getByRole("button", { name: "Add device" }).click();
  await expect(page.locator("#device-link")).toContainText("/enroll#t=");
  await page.getByRole("button", { name: "Close" }).click();

  // The field is gone while signed out; after sign-in the search is back.
  await page.getByRole("button", { name: "Menu" }).click();
  await page.getByRole("button", { name: "Log out" }).click();
  await expect(page.locator("#view-login")).toBeVisible();
  await expect(field).toBeHidden();
  await page.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(field).toHaveValue("alp");
  await expect(field).toBeVisible();
  await expect(page.locator(".item .text")).toHaveText(["alpha one"]);
  // When the whole list can't be loaded, the matches stay and the button
  // stays orange; closing the field again asks again.
  const isList = (url: URL) => url.pathname === "/api/items";
  await page.route(isList, (route) => route.fulfill({ status: 502, contentType: "application/json", body: '{"error":"try later"}' }), { times: 1 });
  await field.press("Escape");
  await expect(field).toBeHidden();
  await expect(page.locator("#toast")).toHaveText("try later");
  await expect(page.locator(".item .text")).toHaveText(["alpha one"]);
  await expect(button).toHaveClass("icon on");
  await button.click();
  await field.press("Escape");
  await expect(page.locator(".item .text")).toHaveText(["beta two", "alpha one"]);
  await expect(button).toHaveClass("icon");
  page.off("request", countLists);

  // A search from further down the page starts at its first match, and
  // closing it starts at the top of the whole list.
  await page.evaluate(async () => {
    for (let i = 10; i < 30; i++) {
      await fetch("/api/items", { method: "POST", headers: { "Content-Type": "text/plain" }, body: `row ${i}` });
    }
  });
  await expect(page.locator(".item")).toHaveCount(22);
  const scrollY = () => page.evaluate(() => Math.round(window.scrollY));
  const scrollDown = async () => {
    await page.evaluate(() => window.scrollTo(0, 900));
    await expect.poll(scrollY).toBe(900);
  };
  await scrollDown();
  await button.click();
  // Opening the field stays at this part of the list. Chrome scrolls on by
  // the field's height to keep the cards in place, unless new cards are
  // still animated.
  const opened = await scrollY();
  expect(opened).toBeGreaterThanOrEqual(900);
  expect(opened).toBeLessThan(1000);
  await field.fill("row");
  await expect(page.locator(".item")).toHaveCount(20);
  expect(await scrollY()).toBe(0);
  await scrollDown();
  await field.press("Escape");
  await expect(page.locator(".item")).toHaveCount(22);
  expect(await scrollY()).toBe(0);

  // On a phone the header stays one row, also with the longest status.
  await page.setViewportSize({ width: 360, height: 740 });
  await page.route("**/api/events", (route) => route.abort());
  await page.reload();
  await expect(page.locator("#status")).toHaveText("Reconnecting");
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
  const top = async (selector: string) => {
    const b = (await page.locator(selector).boundingBox())!;
    return b.y + b.height / 2;
  };
  expect(Math.abs((await top("#menu-button")) - (await top(".brand")))).toBeLessThan(2);
  await page.unroute("**/api/events");
  await page.setViewportSize({ width: 1280, height: 720 });
  await page.reload();
  await expect(page.locator("#status")).toHaveText("Live");
});

test("cards are low: links on one line, copy in the corner, the other buttons below", async () => {
  const page = device!;
  expect(page, "the second test must sign in").toBeDefined();
  const link = "https://example.com/" + "a-long-path/".repeat(30);
  const prose = `The notes are at ${link} and ` + "more words follow ".repeat(6);
  await page.evaluate(
    async ([link, prose]) => {
      await fetch("/api/items", { method: "DELETE" });
      const form = new FormData();
      form.append("file", new File(["1"], "a-really-long-file-name-for-the-quarterly-report-final-v2.txt", { type: "text/plain" }));
      await fetch("/api/items", { method: "POST", body: form });
      for (const body of [prose!, link!]) {
        await fetch("/api/items", { method: "POST", headers: { "Content-Type": "text/plain" }, body });
      }
    },
    [link, prose],
  );
  // With a share sheet every button shows.
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "share", { value: async () => {} });
    Object.defineProperty(navigator, "canShare", { value: () => true });
  });
  await page.reload();
  await expect(page.locator(".item")).toHaveCount(3);
  await page.evaluate(() => document.fonts.ready);
  const linkCard = page.locator(".item").nth(0);
  const proseCard = page.locator(".item").nth(1);
  const fileCard = page.locator(".item").nth(2);
  const names = (row: Locator) =>
    row.locator("button, a").evaluateAll((els) => els.map((el) => `${el.getAttribute("aria-label")}|${el.textContent}`));

  for (const width of [360, 1280]) {
    await page.setViewportSize({ width, height: 740 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);

    // The link is one line that scrolls sideways, so its card is low.
    const a = linkCard.locator(".text a");
    await expect(a).toHaveText(link);
    expect((await linkCard.boundingBox())!.height).toBeLessThanOrEqual(110);
    await expect(linkCard.getByRole("button", { name: "Show more" })).toBeHidden();
    expect(await a.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
    await a.evaluate((el) => (el.scrollLeft = 0));
    await a.focus();
    await page.keyboard.press("ArrowRight");
    await expect.poll(() => a.evaluate((el) => el.scrollLeft)).toBeGreaterThan(0);

    // Text around a link wraps, in the usual size; only the link is small.
    const sizes = await proseCard.locator(".text").evaluate((el) => {
      const size = (e: Element) => parseFloat(getComputedStyle(e).fontSize);
      const line = parseFloat(getComputedStyle(el).lineHeight);
      return { lines: Math.round(el.clientHeight / line), wide: el.scrollWidth > el.clientWidth, smaller: size(el.querySelector("a")!) < size(el) };
    });
    expect(sizes.wide).toBe(false);
    expect(sizes.smaller).toBe(true);
    expect(sizes.lines).toBeGreaterThanOrEqual(3);

    // Copy, or Download for a file, is an icon in the top right corner.
    for (const [card, name] of [[linkCard, "Copy"], [proseCard, "Copy"], [fileCard, "Download"]] as const) {
      expect(await names(card.locator(".head"))).toEqual([`${name}|`]);
      const corner = (await card.locator(".head").locator("button, a").boundingBox())!;
      const whole = (await card.boundingBox())!;
      expect(corner.y - whole.y).toBeLessThanOrEqual(10);
      expect(whole.x + whole.width - (corner.x + corner.width)).toBeLessThanOrEqual(10);
      expect(await names(card.locator(".actions"))).toEqual([
        "Pin|", "Add note|", "Delete|", "Share|", "Sensitive: expires after a short time|",
      ]);
    }
  }
});

/** Files for a paste or a drop, as [name, content]. */
type TestFiles = [name: string, content: string][];

/** Pastes a text or files into the element that matches selector. */
async function pasteInto(page: Page, selector: string, data: { text?: string; files?: TestFiles }): Promise<void> {
  await page.evaluate(
    ({ selector, data }) => {
      const dt = new DataTransfer();
      if (data.text !== undefined) dt.setData("text/plain", data.text);
      for (const [name, content] of data.files ?? []) dt.items.add(new File([content], name, { type: "text/plain" }));
      document.querySelector(selector)!.dispatchEvent(new ClipboardEvent("paste", { clipboardData: dt, bubbles: true, cancelable: true }));
    },
    { selector, data },
  );
}

/** Drops files on the page. */
async function drop(page: Page, files: TestFiles): Promise<void> {
  await page.evaluate((files) => {
    const dt = new DataTransfer();
    for (const [name, content] of files) dt.items.add(new File([content], name, { type: "text/plain" }));
    document.body.dispatchEvent(new DragEvent("drop", { dataTransfer: dt, bubbles: true, cancelable: true }));
  }, files);
}

/**
 * Asks the server for the items that match q, as the page's own fetch
 * would, and returns their texts (or previews) and names. Fails on any
 * status but 200.
 */
async function serverItems(page: Page, q: string): Promise<string[]> {
  const { status, items } = await page.evaluate(async (q) => {
    const res = await fetch("/api/items?q=" + encodeURIComponent(q));
    const body = res.ok ? ((await res.json()) as { items: { text?: string; preview?: string; name?: string }[] }) : { items: [] };
    return { status: res.status, items: body.items.map((it) => it.text ?? it.preview ?? it.name ?? "") };
  }, q);
  expect(status).toBe(200);
  return items;
}

/** Submits a share form to /share, as Android's share sheet does. */
async function share(page: Page, fields: Record<string, string>, files: { name: string; type: string; body: string }[]): Promise<void> {
  await page.evaluate(
    ({ fields, files }) => {
      const form = document.createElement("form");
      form.method = "POST";
      form.action = "/share";
      form.enctype = "multipart/form-data";
      for (const [name, value] of Object.entries(fields)) {
        const input = document.createElement("input");
        input.name = name;
        input.value = value;
        form.append(input);
      }
      const input = document.createElement("input");
      input.type = "file";
      input.name = "file";
      input.multiple = true;
      const dt = new DataTransfer();
      for (const f of files) dt.items.add(new File([f.body], f.name, { type: f.type }));
      input.files = dt.files;
      form.append(input);
      document.body.append(form);
      form.submit();
    },
    { fields, files },
  );
  // The share lands on /?share=…, which the page then rewrites to "/".
  await page.waitForURL((url) => url.searchParams.has("share"), { waitUntil: "commit" });
  await page.waitForURL((url) => url.pathname === "/" && url.search === "");
}
