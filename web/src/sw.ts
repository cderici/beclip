// The service worker. Its scope is /share, so it sees nothing but shares
// from other apps: it keeps the share in Cache Storage and sends the app to
// its page, which uploads the share with the user's session.

import { readShare, shareCacheName, storeShare } from "./share";

declare const self: ServiceWorkerGlobalScope;

async function receive(request: Request): Promise<Response> {
  try {
    await storeShare(await caches.open(shareCacheName), readShare(await request.formData()), Date.now());
    return Response.redirect("/?share=pending", 303);
  } catch {
    return Response.redirect("/?share=failed", 303);
  }
}

self.addEventListener("fetch", (event) => {
  const url = new URL(event.request.url);
  if (event.request.method === "POST" && url.pathname === "/share") event.respondWith(receive(event.request));
});
