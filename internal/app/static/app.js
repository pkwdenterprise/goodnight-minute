"use strict";
// Pages work without this file, apart from the audio player.

// The phone knows its own time zone, so nobody is asked for it.
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "";
const tz = document.querySelector("select[data-detect]");
if (tz && [...tz.options].some((o) => o.value === zone)) tz.value = zone;

function tell(url, fields) {
  return fetch(url, {
    method: "POST", keepalive: true, headers: { "X-Quiet": "1" }, body: new URLSearchParams(fields),
  }).catch(() => {});
}

// Count each step once a day per device, without an ID. The browser keeps the
// list, so nothing we receive can be tied to anyone.
function did(step) {
  try {
    if (localStorage.getItem("mine")) return; // someone who runs the site
    const day = new Date().toLocaleDateString("en-CA", { timeZone: "America/Los_Angeles" });
    const log = JSON.parse(localStorage.getItem("did") || "{}");
    if (log[step] === day) return;
    const first = !log[step];
    log[step] = day;
    if (!log.src) log.src = new URLSearchParams(location.search).get("src") || "direct";
    localStorage.setItem("did", JSON.stringify(log));
    tell("/did", { step, src: log.src, first: first ? "1" : "", auto: navigator.webdriver ? "1" : "" });
    if (["start", "night", "join"].includes(step)) did("try");
  } catch {} // no storage, so it can't be counted fairly
}
if (document.querySelector("[data-mine]")) {
  try { localStorage.setItem("mine", "1"); } catch {}
} else {
  const seen = () => {
    if (document.visibilityState !== "visible") return;
    did("visit");
    if (matchMedia("(display-mode: standalone)").matches) did("app");
  };
  seen();
  document.addEventListener("visibilitychange", seen);
}

// Counting the visit from a script, not from the page load, keeps link
// previews and carrier scanners from looking like a person.
const open = document.querySelector("[data-open]");
if (open && document.visibilityState === "visible") tell(open.dataset.open, { action: "open", tz: zone });

// After the minute, the home page stays dark for eight hours.
const root = document.documentElement;
const theme = document.querySelector('meta[name="theme-color"]');
const daylight = theme?.content;
let alarm;

function sleep(until) {
  root.classList.add("asleep");
  if (theme) theme.content = "#000000";
  scrollTo(0, 0);
  clearTimeout(alarm);
  alarm = setTimeout(wake, until - Date.now());
}

function wake() {
  clearTimeout(alarm);
  try { localStorage.removeItem("asleep-until"); } catch {}
  root.classList.remove("asleep");
  if (theme) theme.content = daylight;
  unfull();
}

if (document.querySelector(".again")) {
  if (sleepUntil() > Date.now()) sleep(sleepUntil());
  // Timers stop while a phone is locked, so look again when it's picked up.
  document.addEventListener("visibilitychange", () => {
    if (root.classList.contains("asleep") && sleepUntil() && sleepUntil() <= Date.now()) wake();
  });
  document.querySelector(".again").addEventListener("click", () => {
    document.querySelector(".moon").open = false;
    wake();
  });
}

// A soft switch click, made on the spot so there is nothing to download.
let sound;
function click() {
  try {
    sound ||= new AudioContext();
    sound.resume();
    const n = Math.round(sound.sampleRate * 0.03);
    const buffer = sound.createBuffer(1, n, sound.sampleRate);
    const d = buffer.getChannelData(0);
    for (let i = 0; i < n; i++) d[i] = (Math.random() * 2 - 1) * Math.exp(-i / (n * 0.09));
    const source = new AudioBufferSourceNode(sound, { buffer });
    const tone = new BiquadFilterNode(sound, { type: "bandpass", frequency: 1500, Q: 0.8 });
    const gain = new GainNode(sound, { gain: 0.22 });
    source.connect(tone).connect(gain).connect(sound.destination);
    source.start();
  } catch {} // the click is a nicety
}

// Links opened from an app like Reddit keep that app's bright bars around the
// page, whatever color we ask for. Full screen is the only way to put them out.
// iPhones don't offer it, and on a computer it would be a surprise.
const full = () => {
  if (!droid || installed || document.fullscreenElement) return;
  root.requestFullscreen?.({ navigationUI: "hide" }).catch(() => {});
};
const unfull = () => { if (document.fullscreenElement) document.exitFullscreen().catch(() => {}); };

const pause = (ms) => new Promise((done) => setTimeout(done, ms));

for (const box of document.querySelectorAll(".player")) {
  const button = box.querySelector(".lamp-button");
  const label = box.querySelector(".lamp-label");
  const cue = box.querySelector(".cue");
  const note = box.querySelector(".player-note");
  let cues = JSON.parse(box.dataset.cues);
  const post = box.dataset.post;
  const path = document.querySelector("[data-path]")?.dataset.path;
  let audio, shade, lock, shown;

  const reset = () => {
    box.classList.remove("playing", "off");
    root.classList.remove("minute");
    box.style.removeProperty("transform");
    for (const el of quieted) el.inert = false;
    quieted = [];
    if (theme) theme.content = daylight;
    cue.classList.remove("on");
    box.style.removeProperty("--lit-o");
    const old = shade;
    shade = null;
    old.classList.remove("on");
    setTimeout(() => old.remove(), 900);
    shown = undefined;
    label.textContent = "Start";
    button.setAttribute("aria-label", "Start the minute");
    lock?.release?.().catch(() => {});
    lock = null;
  };

  // The room's color, then black.
  const room = document.body.classList.contains("dim") ? [44, 23, 39] : [74, 39, 64];
  const dark = (part) => {
    const color = `rgb(${room.map((c) => Math.round(c * (1 - part))).join(" ")})`;
    shade.style.backgroundColor = color;
    if (theme) theme.content = color;
  };

  // Put the lamp and the words in the middle of the screen, wherever the page
  // was scrolled to. offsetTop ignores the move itself.
  const place = () => {
    if (!shade) return;
    let top = -scrollY;
    for (let el = box; el; el = el.offsetParent) top += el.offsetTop;
    const h = box.offsetHeight;
    const scale = Math.min(1, innerHeight / (h + 32));
    box.style.transform = `translateY(${Math.round((innerHeight - h) / 2 - top)}px) scale(${scale.toFixed(3)})`;
  };
  addEventListener("resize", place);

  // Hidden things shouldn't be reachable by keyboard or read aloud either.
  let quieted = [];
  const quiet = () => {
    for (let el = box; el !== document.body; el = el.parentElement) {
      for (const other of el.parentElement.children) {
        if (other !== el && !other.inert && other !== shade) { other.inert = true; quieted.push(other); }
      }
    }
  };

  const frame = () => {
    if (!shade) return;
    const part = Math.min(1, audio.currentTime / (audio.duration || 60));
    box.style.setProperty("--lit-o", (1 - part * 0.92).toFixed(3));
    dark(part);
    const now = cues.findLast((c) => c.At <= audio.currentTime);
    if (now && now !== shown) {
      shown = now;
      cue.classList.remove("on");
      setTimeout(() => { cue.textContent = now.Text; cue.classList.add("on"); }, 250);
    }
  };

  const tug = () => {
    click();
    button.classList.add("tug");
    setTimeout(() => button.classList.remove("tug"), 130);
  };

  const finish = async () => {
    did("finish");
    // The lamp switches itself off: a click, then a moment of real dark.
    tug();
    box.classList.add("off");
    dark(1);
    cue.classList.remove("on");
    await pause(1400);
    if (!shade) return;
    if (post) {
      await tell(post, { action: "done" });
      location.replace(post + "?go=goodnight");
      return;
    }
    try { localStorage.setItem("asleep-until", Date.now() + 8 * 60 * 60 * 1000); } catch {}
    reset(); // also lets the screen switch itself off
    sleep(Date.now() + 8 * 60 * 60 * 1000);
  };

  // The home page offers a longer version.
  const lengths = [...document.querySelectorAll(".lengths input")];
  const choose = () => {
    const pick = lengths.find((l) => l.checked);
    if (!pick || box.dataset.clip === pick.value) return;
    box.dataset.clip = pick.value;
    box.dataset.src = `/audio/${pick.value}.mp3`;
    cues = JSON.parse(pick.dataset.cues);
    audio = null;
    note.textContent = "";
    const words = document.querySelector(".transcript");
    words.querySelectorAll("p").forEach((p) => p.remove());
    for (const c of cues) words.append(Object.assign(document.createElement("p"), { textContent: c.Text }));
  };
  for (const l of lengths) l.addEventListener("change", choose);
  choose(); // a reload can bring back an earlier choice

  // The cord can be dragged down like a real one. A tap anywhere on the lamp
  // does the same, and so does the keyboard.
  const grip = box.querySelector(".grip");
  let from = null, ignore = 0;
  grip.addEventListener("pointerdown", (e) => {
    from = e.clientY;
    grip.setPointerCapture(e.pointerId);
    button.classList.add("pulling");
  });
  grip.addEventListener("pointermove", (e) => {
    if (from !== null) button.style.setProperty("--pull", Math.max(0, Math.min(34, e.clientY - from)) + "px");
  });
  const release = (e) => {
    if (from === null) return;
    const pulled = e.clientY - from;
    from = null;
    button.classList.remove("pulling");
    button.style.removeProperty("--pull");
    if (e.type === "pointerup" && pulled > 12) {
      ignore = Date.now() + 400; // some browsers also send a click for the drag
      toggle();
    }
  };
  grip.addEventListener("pointerup", release);
  grip.addEventListener("pointercancel", release);
  button.addEventListener("click", () => { if (Date.now() > ignore) toggle(); });

  const toggle = async () => {
    if (box.classList.contains("off")) return; // already switching itself off
    tug();
    note.textContent = "";
    if (shade) { // stop
      audio.pause();
      audio.currentTime = 0;
      reset();
      unfull();
      return;
    }
    if (!audio) {
      audio = new Audio(box.dataset.src);
      audio.addEventListener("timeupdate", frame);
      audio.addEventListener("ended", finish);
    }
    shade = document.createElement("div");
    shade.className = "shade";
    document.body.append(shade);
    dark(0);
    requestAnimationFrame(() => shade?.classList.add("on"));
    box.classList.add("playing");
    root.classList.add("minute");
    quiet();
    place();
    label.textContent = "Stop";
    button.setAttribute("aria-label", "Stop");
    try {
      const playing = audio.play();
      full(); // only allowed during the tap itself
      await playing;
      did("start");
    } catch (e) {
      if (!shade) return; // stopped before it began
      reset();
      unfull();
      note.textContent = "The sound didn't load. Here are the words instead.";
      const words = document.querySelector(".transcript");
      words.closest("[hidden]")?.removeAttribute("hidden");
      words.open = true;
      return;
    }
    if (post) tell(post, { action: "start", path: path, clip: box.dataset.clip });
    // Without this the phone locks itself mid-minute and may cut the sound.
    const held = await navigator.wakeLock?.request("screen").catch(() => null);
    if (shade) lock = held;
    else held?.release().catch(() => {}); // stopped while we were asking
  };
}

// ---- installing and reminders ----

const installed = matchMedia("(display-mode: standalone)").matches || navigator.standalone;
const apple = /iphone|ipad|ipod/i.test(navigator.userAgent) || (/mac/i.test(navigator.userAgent) && navigator.maxTouchPoints > 1);

const keyBytes = (key) => Uint8Array.from(atob(key.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

const ua = navigator.userAgent;
const droid = /android/i.test(ua);
// Which steps an Android phone needs. A browser inside another app can't install.
const droidKind = /; wv\)|FBAN|FBAV|Instagram|LinkedInApp|Snapchat|Pinterest/i.test(ua) ? "app"
  : /SamsungBrowser/i.test(ua) ? "samsung" : /Firefox/i.test(ua) ? "firefox" : "chrome";

// Android and desktop browsers can install from a button, but Chrome only allows
// it once someone has spent a little time here. Until then, and on iPhones, the
// button leads to the steps.
const setup = document.querySelector(".android");
const install = document.querySelector(".install");
if (setup || install) {
  navigator.serviceWorker?.register("/sw.js").catch(() => {});
  const buttons = [...document.querySelectorAll("[data-install]")];
  let offer;
  const byHand = () => {
    setup.querySelector(".by-hand").hidden = false;
    setup.querySelector("[data-install]").hidden = !offer;
  };
  const done = () => {
    offer = null;
    for (const el of document.querySelectorAll(".android,.elsewhere,.install>:not(.done)")) el.hidden = true;
    for (const el of document.querySelectorAll(".done")) el.hidden = false;
  };
  if (install && (apple || droid) && !installed) install.hidden = false;
  // Someone who has finished a minute knows what it's for, so ask nearer the lamp.
  const kept = document.querySelector(".kept");
  let finished = false;
  try { finished = !!localStorage.getItem("asleep-until"); } catch {}
  if (kept && finished) {
    kept.hidden = false;
    document.querySelector(".more").after(install);
  }
  if (setup && droid) {
    setup.hidden = false;
    setup.dataset.kind = droidKind;
    if (droidKind === "app") {
      setup.querySelector("[data-chrome]").href = `intent://${setup.dataset.host}/install${location.search}#Intent;scheme=https;package=com.android.chrome;end`;
    } else if (droidKind === "chrome" && location.hash !== "#steps") {
      setup.querySelector("[data-install]").hidden = false;
    } else byHand();
  }
  addEventListener("beforeinstallprompt", (e) => {
    e.preventDefault();
    offer = e;
    if (install) install.hidden = false;
    for (const b of buttons) b.hidden = false;
  });
  addEventListener("appinstalled", done);
  for (const b of buttons) b.addEventListener("click", async () => {
    if (!offer) {
      if (setup) byHand();
      else location.href = "/install#steps";
      return;
    }
    const asked = offer;
    offer = null; // each offer works once
    asked.prompt();
    if ((await asked.userChoice).outcome === "accepted") done();
    else if (setup && droid) byHand();
  });
  // Browsers sometimes replace a subscription. Opening the app keeps ours fresh.
  if (install && "member" in install.dataset && window.Notification?.permission === "granted") {
    navigator.serviceWorker?.ready.then(async (reg) => {
      const sub = await reg.pushManager.getSubscription()
        || await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(install.dataset.key) });
      let old = "";
      try { old = localStorage.getItem("endpoint") || ""; } catch {}
      const res = await tell("/device", { sub: JSON.stringify(sub), tz: zone, old });
      if (res?.ok) try { localStorage.setItem("endpoint", sub.endpoint); } catch {}
    }).catch(() => {});
  }
}

// The steps for this iPhone. Safari never tells a page that its menu is open,
// so the arrow points at the first button and the moving picture shows the rest.
const guide = document.querySelector(".iphone");
if (guide) {
  const phone = /iphone|ipod/i.test(ua);
  const other = /CriOS|FxiOS|EdgiOS|OPT\/|OPiOS|DuckDuckGo|GSA\/|Brave/i.test(ua);
  const safari = phone && !other ? Number(/Version\/(\d+)/.exec(ua)?.[1] || 0) : 0;
  guide.hidden = !apple;
  guide.dataset.safari = phone && /CriOS/i.test(ua) ? "c" : safari >= 27 ? "27" : safari === 26 ? "26" : safari ? "18" : phone && !other ? "app" : "0";
  const elsewhere = document.querySelector(".elsewhere");
  if (elsewhere) elsewhere.hidden = apple || droid;
  guide.querySelector("[data-copy]").addEventListener("click", async (e) => {
    const b = e.currentTarget;
    try {
      await navigator.clipboard.writeText(b.dataset.copy);
      b.textContent = "Copied. Now open Safari";
    } catch { b.textContent = "Couldn't copy. Type the address below"; }
  });
  // Safari tucks its buttons away on the way down, and the arrow goes with them.
  let last = scrollY;
  addEventListener("scroll", () => {
    if (Math.abs(scrollY - last) < 8) return;
    guide.classList.toggle("away", scrollY > last && scrollY > 40);
    last = scrollY;
  }, { passive: true });
}

const remind = document.querySelector(".remind");
if (remind) {
  did("remind");
  const show = (state) => {
    for (const el of document.querySelectorAll("[data-state]")) el.hidden = el.dataset.state !== state;
  };
  const button = remind.querySelector(".button");
  const error = remind.querySelector(".error");
  const say = (text) => {
    error.textContent = text;
    error.hidden = !text;
    button.disabled = false;
    button.textContent = "Turn on reminders";
    if (text) error.scrollIntoView({ block: "center" });
  };
  let reg;
  if (navigator.serviceWorker && window.PushManager && window.Notification) {
    button.disabled = true;
    navigator.serviceWorker.register("/sw.js")
      .then(() => navigator.serviceWorker.ready)
      .then((r) => { reg = r; button.disabled = false; })
      .catch(() => show("unsupported"));
  } else {
    show(apple && !installed ? "install" : "unsupported");
  }
  remind.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!reg) return;
    let sub;
    try {
      // First thing in the tap: phones only allow the question right then.
      const asked = reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(remind.dataset.key) });
      button.disabled = true;
      button.textContent = "One moment";
      sub = await asked;
    } catch (err) {
      if (Notification.permission === "denied") {
        say(apple ? "Notifications are off for this app. Turn them on in Settings, under Notifications, Goodnight, then try again."
          : "Notifications are blocked for this site. Allow them in your browser's site settings, then try again.");
      } else if (err.name === "InvalidStateError") {
        await reg.pushManager.getSubscription().then((old) => old?.unsubscribe()).catch(() => {});
        say("That needs one more try. Tap the button again.");
      } else {
        say("Your phone didn't turn notifications on. Tap the button again, and choose Allow when it asks.");
      }
      return;
    }
    try {
      const fields = new URLSearchParams(new FormData(remind));
      fields.set("sub", JSON.stringify(sub));
      fields.set("tz", zone);
      const res = await fetch("/remind", { method: "POST", body: fields });
      const reply = await res.json();
      if (reply.next) {
        did("join");
        try { localStorage.setItem("endpoint", sub.endpoint); } catch {}
        location.assign(reply.next);
      } else say(reply.error);
    } catch {
      say("That didn't save. Check your connection and try again.");
    }
  });
}

// ---- a number of nights ----

const nights = document.querySelector(".nights");
if (nights) {
  const slider = nights.querySelector("input");
  const save = nights.querySelector("button");
  save.disabled = true; // the starting position isn't an answer
  const read = () => {
    const n = Number(slider.value);
    nights.querySelector("output").textContent = n === 1 ? "1 night" : `${n} nights`;
    slider.setAttribute("aria-valuetext", n === 1 ? "1 night" : `${n} nights`);
    save.disabled = false;
  };
  for (const e of ["input", "pointerup", "keyup"]) slider.addEventListener(e, (ev) => { if (ev.key !== "Tab") read(); });
}

// ---- awake in the night ----

const rest = document.querySelector(".rest");
if (rest) {
  const face = rest.querySelector(".face");
  const cue = rest.querySelector(".cue");
  const note = rest.querySelector(".note");
  const choices = [...rest.querySelectorAll(".quiets button")];
  let audio, lock;
  const still = () => {
    audio?.pause();
    rest.classList.remove("playing");
    cue.classList.remove("on");
    cue.textContent = "";
    face.setAttribute("aria-label", "Start the slow body scan");
    lock?.release().catch(() => {});
    lock = null;
  };
  const start = async (choice) => {
    note.textContent = "";
    still();
    const cues = JSON.parse(choice.dataset.cues);
    // Picking the same one again carries on from where it stopped.
    const mine = choice.audio && !choice.audio.ended && !choice.audio.error ? choice.audio : new Audio(choice.dataset.src);
    if (mine !== choice.audio) {
      let shown;
      mine.addEventListener("timeupdate", () => {
        const now = cues.findLast((c) => c.At <= mine.currentTime);
        if (!now || now === shown || audio !== mine || !rest.classList.contains("playing")) return;
        shown = now;
        cue.classList.remove("on");
        setTimeout(() => { if (audio === mine) { cue.textContent = now.Text; cue.classList.add("on"); } }, 700);
      });
      // No click at the end, and the screen may switch itself off.
      mine.addEventListener("ended", () => { still(); rest.classList.add("over"); });
    }
    audio = choice.audio = mine;
    rest.classList.remove("over");
    rest.classList.add("playing");
    face.setAttribute("aria-label", "Stop");
    face.focus({ preventScroll: true });
    scrollTo(0, 0);
    try {
      const playing = mine.play();
      full();
      await playing;
    } catch {
      if (audio !== mine || !rest.classList.contains("playing")) return; // stopped before it began
      still();
      unfull();
      choice.audio = null;
      note.textContent = "The sound didn't load. Check your connection and try again.";
      return;
    }
    tell("/awake", {});
    did("night");
    const held = await navigator.wakeLock?.request("screen").catch(() => null);
    if (rest.classList.contains("playing")) lock = held;
    else held?.release().catch(() => {});
  };
  face.addEventListener("click", () => {
    if (!rest.classList.contains("playing")) return start(choices[0]);
    still();
    unfull();
  });
  for (const c of choices) c.addEventListener("click", () => start(c));
}

// ---- the bell ----

const badge = document.querySelector(".bell .badge");
const notices = document.querySelector(".notices");
async function ring() {
  if (notices) return location.reload(); // the list itself is open
  if (!badge) return;
  try {
    const n = Number((await (await fetch("/bell/count")).json()).unread);
    badge.textContent = n > 9 ? "9+" : n;
    badge.hidden = !n;
    badge.parentElement.setAttribute("aria-label", n ? `Notifications, ${n} new` : "Notifications");
  } catch {} // offline: leave it as it was
}
navigator.serviceWorker?.addEventListener("message", (e) => { if (e.data === "bell") ring(); });
if (badge) {
  // Going back to a page, or picking the phone up again, shows it as it was.
  document.addEventListener("visibilitychange", () => { if (document.visibilityState === "visible") ring(); });
  addEventListener("pageshow", (e) => { if (e.persisted) ring(); });
}

// ---- an optional profile ----

const profile = document.querySelector(".profile");
if (profile) {
  const { name, phone, code } = Object.fromEntries(["name", "phone", "code"].map((id) => [id, profile.querySelector("#" + id)]));
  const send = profile.querySelector("[data-send]");
  const told = profile.querySelector(".told");
  const box = profile.querySelector(".code");
  const error = profile.querySelector(".error");
  const say = (text) => {
    error.textContent = text;
    error.hidden = !text;
    if (text) error.scrollIntoView({ block: "center" });
  };
  const ask = async (path, fields) => {
    say("");
    try {
      const res = await fetch(path, { method: "POST", body: new URLSearchParams(fields) });
      return await res.json();
    } catch {
      return { error: "That didn't go through. Check your connection and try again." };
    }
  };
  profile.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (send.disabled || document.activeElement === code) return;
    send.disabled = true;
    const reply = await ask("/code", { phone: phone.value });
    if (reply.error) {
      send.disabled = false;
      say(reply.error);
      return;
    }
    box.hidden = false;
    code.value = "";
    code.focus();
    told.textContent = `We texted a code to ${reply.sent}.`;
    setTimeout(() => { send.textContent = "Text me a new code"; send.disabled = false; }, 20000);
  });
  let checking = false;
  code.addEventListener("input", async () => {
    code.value = code.value.replace(/\D/g, "").slice(0, 6);
    if (code.value.length < 6 || checking) return;
    checking = true;
    let reply = await ask("/code/check", { phone: phone.value, code: code.value });
    if (reply.proof) reply = await ask("/profile", { name: name?.value || "", phone: phone.value, proof: reply.proof });
    if (reply.next) return location.assign(reply.next);
    checking = false;
    code.select();
    say(reply.error);
  });
}

// ---- picked up again in the night ----

// The goodnight page counts as going to sleep too, once a night.
if (document.querySelector(".sleeping.awake, .end") && sleepUntil() < Date.now()) {
  try { localStorage.setItem("asleep-until", Date.now() + 8 * 60 * 60 * 1000); } catch {}
}

let away = 0;
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "hidden") {
    away = Date.now();
    return;
  }
  const hour = new Date().getHours();
  const resting = document.querySelector(".landing, .sleeping, .end");
  const late = wokeEarly() || (sleepUntil() <= Date.now() && hour >= 1 && hour < 5);
  if (away && resting && late && Date.now() - away > 45 * 60 * 1000 && navigator.onLine) location.replace("/awake");
});

// ---- notes about the night, kept on this phone ----

const NOTE = "note:";
const jot = document.querySelector(".jot");
if (jot) {
  const box = jot.querySelector("textarea");
  const key = NOTE + jot.dataset.date;
  try {
    box.value = localStorage.getItem(key) || "";
    jot.hidden = false; // only where it can be kept
  } catch {}
  box.addEventListener("input", () => {
    try {
      if (box.value.trim()) localStorage.setItem(key, box.value);
      else localStorage.removeItem(key);
      jot.querySelector("[role=status]").textContent = "Saved.";
    } catch {
      jot.querySelector("[role=status]").textContent = "This phone is out of room, so the note wasn't saved.";
    }
  });
}
const jots = document.querySelector(".jots");
if (jots) {
  let keys = [];
  try { keys = Object.keys(localStorage).filter((k) => k.startsWith(NOTE)).sort().reverse(); } catch {}
  for (const k of keys) {
    const li = document.createElement("li");
    const day = document.createElement("b");
    day.textContent = new Date(k.slice(NOTE.length) + "T12:00").toLocaleDateString("en-US", { weekday: "long", month: "long", day: "numeric" });
    const text = document.createElement("span");
    text.textContent = localStorage.getItem(k);
    li.append(day, text);
    jots.append(li);
  }
  const erase = document.querySelector(".clear");
  document.querySelector(".none").hidden = keys.length > 0;
  erase.hidden = !keys.length;
  erase.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!confirm("Erase all your notes? This can't be undone.")) return;
    for (const k of keys) localStorage.removeItem(k);
    location.reload();
  });
}
// Deleting everything includes what is only here.
for (const b of document.querySelectorAll('button[name="action"][value="delete"]')) {
  b.form.addEventListener("submit", () => {
    try { for (const k of Object.keys(localStorage)) if (k.startsWith(NOTE)) localStorage.removeItem(k); } catch {}
  });
}

// ---- the introduction ----

const intro = document.querySelector(".intro");
if (intro) {
  const page = document.querySelector(".landing");
  const link = page.querySelector(".how-link");
  const done = intro.querySelector("button");
  link.hidden = false;
  const open = () => {
    root.classList.add("first");
    intro.classList.remove("known");
    page.inert = true;
    intro.scrollTop = 0;
    intro.querySelector("h1").focus({ preventScroll: true });
  };
  const close = () => {
    if (!page.inert) return;
    try { localStorage.setItem("met", "1"); } catch {}
    did("look");
    root.classList.remove("first");
    page.inert = false;
    scrollTo(0, 0);
    document.querySelector(".player button")?.focus({ preventScroll: true });
  };
  if (root.classList.contains("first") && !intro.classList.contains("known")) open();
  link.addEventListener("click", () => { done.textContent = "Back to the lamp"; open(); });
  done.addEventListener("click", close);
  intro.querySelector(".later a")?.addEventListener("click", () => { try { localStorage.setItem("met", "1"); } catch {} });
  addEventListener("keydown", (e) => { if (e.key === "Escape") close(); });
}
