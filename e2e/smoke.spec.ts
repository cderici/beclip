import { type BrowserContext, type Page, expect, test } from "@playwright/test";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";

// The enrollment link comes from "beclip admin enroll", run before the test.
const enrollLink = process.env.ENROLL_LINK ?? "";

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

async function clipboardText(page: Page): Promise<string> {
  return page.evaluate(() => navigator.clipboard.readText());
}

test("enroll, paste, live update, copy, show more, pin, unpin, sensitive, delete, sign in again, images, files, links, shares and sharing out", async ({ browser }) => {
  expect(enrollLink, "ENROLL_LINK must be set").toContain("/enroll#t=");
  const context = await browser.newContext();
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const first = await context.newPage();
  await addAuthenticator(context, first);

  // Enroll a passkey with the one-time link; this also signs in.
  await first.goto(enrollLink);
  await first.getByLabel("Device name").fill("e2e");
  await first.getByRole("button", { name: "Register" }).click();
  await expect(first.locator("#view-main")).toBeVisible();
  await expect(first).toHaveURL(/\/$/);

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
  await item.getByRole("button", { name: "Copy" }).click();
  await expect(item.locator(".actions .primary")).toHaveText("Copied ✓");
  await expect.poll(() => clipboardText(second)).toBe("pasted from e2e\nsecond line");
  await expect(item.locator(".actions .primary")).toHaveText("Copy");
  // A short item has no "Show more".
  await expect(item.getByRole("button", { name: "Show more" })).toBeHidden();

  // An item over 64 KiB is copied through ClipboardItem with a fetch.
  const big = "x".repeat(64 * 1024) + "end";
  await first.getByLabel("New item").fill(big);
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
  await expect(imageCard.locator(".actions .primary")).toHaveText("Copied ✓");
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
  await other.getByLabel("Search").fill("notes");
  await expect(other.locator("#items .item")).toHaveCount(1);
  await expect(other.locator("#items .item .file .name")).toHaveText('notes "v2".txt');
  await other.getByLabel("Search").fill("");
  await expect(other.locator("#items .item")).toHaveCount(3);

  // Links in text open in a new tab; trailing punctuation stays outside.
  await first.getByLabel("New item").fill("docs at https://example.com/beclip. done");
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
  await expect(jpegCard.locator(".actions .primary")).toHaveText("Copied ✓");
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
  // service worker keeps for the page to upload.
  await expect
    .poll(() => first.evaluate(async () => (await navigator.serviceWorker.getRegistration("/share"))?.active?.state))
    .toBe("activated");
  await share(first, { title: "Shared title", text: "see https://example.org/a" }, [
    { name: "Grüße.txt", type: "text/plain", body: "grüße" },
    { name: "two.txt", type: "text/plain", body: "two" },
  ]);
  await expect(first.locator("#toast")).toHaveText("Added from share");
  expect(new URL(first.url()).search).toBe("");
  await expect(other.locator("#items .item .text", { hasText: "Shared title" })).toHaveText("Shared title\nsee https://example.org/a");
  const shared = await other.locator("#items .file .name").allTextContents();
  expect(shared.indexOf("two.txt")).toBeGreaterThanOrEqual(0);
  expect(shared.indexOf("two.txt")).toBeLessThan(shared.indexOf("Grüße.txt"));

  // Any website can send a share too: a form on another site (127.0.0.1 is
  // not localhost) that posts to /share is added like a share from an app.
  // docs/threat-model.md lists this.
  const shareURL = new URL("/share", first.url()).href;
  const site = createServer((_req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end(`<form method="POST" enctype="multipart/form-data" action="${shareURL}">
      <input name="text" value="from another site"></form><script>document.forms[0].submit()</script>`);
  });
  await new Promise<void>((resolve) => site.listen(0, "127.0.0.1", resolve));
  const visitor = await context.newPage();
  await visitor.goto(`http://127.0.0.1:${(site.address() as AddressInfo).port}/`);
  await expect(visitor.locator("#toast")).toHaveText("Added from share");
  await expect(visitor.locator("#items .item .text", { hasText: "from another site" })).toHaveText("from another site");
  await visitor.close();
  site.close();

  // A share made while signed out waits and is added after sign-in.
  await first.getByRole("button", { name: "Menu" }).click();
  await first.getByRole("button", { name: "Log out" }).click();
  await expect(first.locator("#view-login")).toBeVisible();
  await share(first, { text: "shared while signed out" }, []);
  await expect(first.locator("#share-waiting")).toBeVisible();
  await expect(first.locator("#toast")).toBeHidden(); // the earlier toast is gone
  await first.getByRole("button", { name: "Sign in with passkey" }).click();
  await expect(first.locator("#toast")).toBeVisible();
  await expect(first.locator("#toast")).toHaveText("Added from share");
  await expect(first.locator("#items .item .text", { hasText: "shared while signed out" })).toBeVisible();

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
});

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
