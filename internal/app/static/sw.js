"use strict";
// Keeps the home page and its minute working without a connection. Pages opened
// from a text, signup and results are never stored: they are private or live.
const CACHE = "goodnight-__V__";
const AUDIO = ["/audio/__CLIP__.mp3", "/audio/__LONG__.mp3"];
const FILES = ["/", "/static/style.css?v=__V__", "/static/app.js?v=__V__", "/static/sleep.js?v=__V__",
  "/static/literata.woff2", "/static/atkinson-400.woff2", "/static/atkinson-700.woff2", "/static/icon.svg", ...AUDIO];

self.addEventListener("install", (e) => {
  e.waitUntil(caches.open(CACHE)
    .then((c) => c.addAll(FILES.map((f) => new Request(f, { cache: "reload" }))))
    .then(() => self.skipWaiting()));
});

self.addEventListener("activate", (e) => {
  e.waitUntil(caches.keys()
    .then((ks) => Promise.all(ks.filter((k) => k !== CACHE).map((k) => caches.delete(k))))
    .then(() => self.clients.claim()));
});

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== location.origin) return;
  if (url.pathname === "/") {
    // The live page when there is a connection, the stored one when there isn't.
    e.respondWith(fetch(e.request).catch(() => caches.match("/")));
  } else if (AUDIO.includes(url.pathname)) {
    e.respondWith(fetch(e.request).catch(() => storedAudio(e.request, url.pathname)));
  } else if (url.pathname.startsWith("/static/")) {
    e.respondWith(caches.open(CACHE).then((c) => c.match(e.request)).then((hit) => hit || fetch(e.request)));
  }
});

// iPhones ask for audio in pieces and refuse a whole file in reply.
async function storedAudio(request, path) {
  const hit = await caches.match(path);
  if (!hit) return Response.error();
  const range = /^bytes=(\d+)-(\d*)$/.exec(request.headers.get("range") || "");
  if (!range) return hit;
  const all = await hit.arrayBuffer();
  const from = Number(range[1]);
  const to = Math.min(range[2] ? Number(range[2]) : all.byteLength - 1, all.byteLength - 1);
  if (from > to) return new Response(null, { status: 416, headers: { "Content-Range": `bytes */${all.byteLength}` } });
  return new Response(all.slice(from, to + 1), { status: 206, headers: {
    "Content-Type": "audio/mpeg", "Accept-Ranges": "bytes",
    "Content-Range": `bytes ${from}-${to}/${all.byteLength}`, "Content-Length": String(to - from + 1) } });
}
