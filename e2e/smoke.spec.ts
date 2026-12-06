import { type BrowserContext, type Page, expect, test } from "@playwright/test";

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

test("enroll, paste, live update, copy, show more, pin, unpin, sensitive, delete and sign in again", async ({ browser }) => {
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
});
