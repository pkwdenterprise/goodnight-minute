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

// How each night went, kept only on this phone.
const KEPT = ["note:", "slept:", "used:", "asked:"];
const read = (key) => { try { return JSON.parse(localStorage.getItem(key)); } catch { return null; } };
const keep = (key, value) => { try { localStorage.setItem(key, JSON.stringify(value)); } catch {} };
const kept = (prefix) => {
  try {
    return Object.fromEntries(Object.keys(localStorage).filter((k) => k.startsWith(prefix))
      .map((k) => [k.slice(prefix.length), read(k)]).filter(([, v]) => v));
  } catch { return {}; }
};

// Once the lamp is off, ask whether to do it again tomorrow. Dim, for two
// minutes at most, and never more than three nights to someone who says nothing.
const ASKED = "again";
function askAgain() {
  const box = document.querySelector(".after");
  const was = read(ASKED) || { n: 0 };
  if (!box || was.over || was.n >= 3) return;
  keep(ASKED, { n: was.n + 1 });
  did("asked");
  box.hidden = false;
  const timer = setTimeout(() => { box.hidden = true; }, 2 * 60 * 1000);
  box.querySelector("button").onclick = () => { clearTimeout(timer); keep(ASKED, { over: true }); box.hidden = true; };
  box.querySelector("a").onclick = () => did("yes");
}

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
    const night = "used:" + nightOf(Date.now());
    keep(night, [...new Set([...(read(night) || []), box.dataset.clip])]);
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
    askAgain();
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

// ---- how the night went, and what might help ----

const slept = document.querySelector(".slept");
if (slept) {
  const hour = new Date().getHours();
  const date = slept.dataset.date || nightOf(Date.now());
  const saved = read("slept:" + date) || {};
  // The home page only asks in the morning, and only after a night that began here.
  if (slept.dataset.date || (hour >= 5 && hour < 12 && read("used:" + date) && !saved.slept)) slept.hidden = false;
  const why = slept.querySelector(".why");
  const pick = (name) => slept.querySelector(`input[name="${name}"]:checked`)?.value || "";
  for (const [k, v] of Object.entries(saved)) {
    const box = slept.querySelector(`input[name="${k}"][value="${v}"]`);
    if (box) box.checked = true;
  }
  why.hidden = pick("slept") !== "badly";
  slept.addEventListener("change", () => {
    const bad = pick("slept") === "badly";
    why.hidden = !bad;
    keep("slept:" + date, { slept: pick("slept"), why: bad ? pick("why") : "" });
    slept.querySelector("[role=status]").textContent = "Kept, only on this phone. We never see it.";
  });
}

const offer = document.querySelector(".suggestion");
if (offer) {
  const now = new Date();
  const tonight = nightOf(now);
  const picks = Object.fromEntries(JSON.parse(offer.dataset.picks).map((c) => [c.ID, c]));
  const home = document.querySelector(".lengths input")?.value;
  const evening = now.getHours() >= 17 || now.getHours() < 5;
  const passed = read("asked:tonight") === tonight;
  const idea = evening && !passed ? suggest({ tonight, nights: kept("slept:"), used: kept("used:"), asked: kept("asked:"), home }) : null;
  const words = offer.querySelector("p");
  const [yes, no] = offer.querySelectorAll("button");
  const member = "member" in offer.dataset;
  const title = `\u201c${picks[idea?.clip]?.Title}\u201d`;
  const say = {
    doctor: ["You\u2019ve had a lot of rough nights lately. If it keeps up, it\u2019s worth telling a doctor. There are treatments that help.", ""],
    woke: ["Two rough nights, and you woke in one of them. If it happens tonight, there\u2019s something quiet ready for you.", "Show me"],
    late: member ? ["Two rough nights, and you were up late. Want your reminder 30 minutes earlier?", "Yes, earlier"]
      : ["Two rough nights, and you were up late. Want a reminder to put the phone down?", "Set a reminder"],
    try: [{ mind: "Two rough nights, and a busy mind.", body: "Two rough nights, and a tense body." }[idea?.why] || "Two rough nights.", "Yes, that one"],
    same: [`${title} seems to suit you. Same again?`, "Yes, that one"],
  }[idea?.kind];
  // A reminder may already have opened the very one we'd suggest.
  const playing = offer.dataset.tok && document.querySelector(".player")?.dataset.clip;
  if (say && !(playing && playing === idea.clip)) {
    words.textContent = idea.kind === "try" ? `${say[0]} Try ${title} tonight?` : say[0];
    yes.textContent = say[1];
    yes.hidden = !say[1];
    if (!say[1]) no.textContent = "Okay";
    offer.hidden = false;
  }
  const close = () => {
    keep("asked:tonight", tonight);
    if (["doctor", "late"].includes(idea.kind)) keep("asked:" + idea.kind, tonight);
  };
  no.addEventListener("click", () => { close(); offer.hidden = true; });
  yes.addEventListener("click", async () => {
    if (idea.kind === "woke") {
      close();
      location.href = "/awake";
    } else if (idea.kind === "late" && !member) {
      close();
      location.href = "/remind";
    } else if (idea.kind === "late") {
      yes.disabled = true;
      let reply = {};
      try { reply = await (await fetch("/earlier", { method: "POST" })).json(); } catch {}
      if (reply.at || reply.error) close();
      words.textContent = reply.at ? `Done. Your reminder comes at ${reply.at} from now on.`
        : reply.error || "That didn\u2019t save. Check your connection and try again.";
      yes.disabled = false;
      yes.hidden = no.hidden = !!(reply.at || reply.error);
    } else if (offer.dataset.tok) {
      close();
      location.href = `${offer.dataset.tok}?go=guide&clip=${idea.clip}`;
    } else {
      // Joins the lengths under the lamp, already chosen. Start is still theirs.
      const chip = [...document.querySelectorAll(".lengths input")].find((l) => l.value === idea.clip)
        || document.querySelector(".picked input");
      if (chip.closest(".picked")) {
        chip.value = idea.clip;
        chip.dataset.cues = JSON.stringify(picks[idea.clip].Cues);
        chip.nextElementSibling.textContent = picks[idea.clip].Title;
        chip.closest(".picked").hidden = false;
      }
      chip.checked = true;
      chip.dispatchEvent(new Event("change"));
      close();
      offer.hidden = true;
      document.querySelector(".lamp-button").focus({ preventScroll: true });
    }
  });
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

// ---- the same again tomorrow ----

const again = document.querySelector(".tomorrow select");
if (again) {
  // The time it is now is the best guess at a good time.
  const now = new Date();
  const q = Math.round((now.getHours() * 60 + now.getMinutes()) / 15) * 15 % 1440;
  const near = [Math.floor(q / 60), q % 60].map((n) => String(n).padStart(2, "0")).join(":");
  if ([...again.options].some((o) => o.value === near)) again.value = near;

  const cal = document.querySelector("[data-calendar]");
  const push = document.querySelector(".by-push");
  const needsApp = apple && !installed;
  push.classList.toggle("app", needsApp);
  push.hidden = !needsApp && !("PushManager" in window);
  // First is what works with nothing to install. Android can notify from the browser.
  if (!document.querySelector(".how .first")) {
    if (needsApp || push.hidden) cal.classList.add("first");
    else {
      push.parentElement.prepend(push);
      push.firstElementChild.classList.add("first");
    }
  }
  const src = (() => { try { return JSON.parse(localStorage.getItem("did") || "{}").src; } catch {} })() || "direct";
  const aim = () => {
    const at = again.value;
    for (const a of document.querySelectorAll("[data-go]")) a.href = `${a.dataset.go}?${new URLSearchParams({ at, src })}`;
    // Tonight if that is still ahead and they haven't had their minute, else tomorrow.
    const night = nightOf(Date.now());
    const day = new Date(night + "T12:00");
    const on = () => {
      const d = new Date(day);
      if (at < "12:00") d.setDate(d.getDate() + 1);
      const [h, m] = at.split(":");
      d.setHours(h, m, 0, 0);
      return d;
    };
    if (read("used:" + night) || on() < Date.now() + 10 * 60 * 1000) day.setDate(day.getDate() + 1);
    const d = on();
    const pad = (n) => String(n).padStart(2, "0");
    const date = [d.getFullYear(), pad(d.getMonth() + 1), pad(d.getDate())];
    if (droid) {
      const stamp = (x) => x.join("") + "T" + at.replace(":", "") + "00";
      const end = new Date(document.querySelector(".tomorrow").dataset.end + "T12:00");
      end.setDate(end.getDate() + 1); // noon after the last night, which is past it in every US zone
      const last = [end.getFullYear(), pad(end.getMonth() + 1), pad(end.getDate())].join("");
      cal.href = "https://calendar.google.com/calendar/render?" + new URLSearchParams({
        action: "TEMPLATE", text: "Your goodnight minute", dates: stamp(date) + "/" + stamp(date), recur: `RRULE:FREQ=DAILY;UNTIL=${last}T150000Z`,
        details: `Pull the cord and unwind: ${location.origin}/?src=calendar`, ctz: Intl.DateTimeFormat().resolvedOptions().timeZone,
      });
      cal.target = "_blank";
      cal.rel = "noopener";
    } else cal.href = "/minute.ics?" + new URLSearchParams({ at, on: date.join("-") });
  };
  aim();
  again.addEventListener("change", aim);
  cal.addEventListener("click", () => {
    did("calendar");
    keep(ASKED, { over: true });
    document.querySelector(".google").hidden = !droid;
    document.querySelector(".after-calendar").hidden = false;
  });
}

// ---- a confirmed number: an optional profile, or reminders by text ----

const profile = document.querySelector(".profile");
if (profile) {
  const { name, phone, code } = Object.fromEntries(["name", "phone", "code"].map((id) => [id, profile.querySelector("#" + id)]));
  const texting = profile.classList.contains("texting");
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
    if (reply.proof && texting) {
      reply = await ask("/text", { ...Object.fromEntries(new FormData(profile)), proof: reply.proof, tz: Intl.DateTimeFormat().resolvedOptions().timeZone });
      if (reply.next) {
        did("join");
        keep(ASKED, { over: true });
      }
    } else if (reply.proof) reply = await ask("/profile", { name: name?.value || "", phone: phone.value, proof: reply.proof });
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
  const notes = {};
  try { for (const k of Object.keys(localStorage)) if (k.startsWith(NOTE)) notes[k.slice(NOTE.length)] = localStorage.getItem(k); } catch {}
  const nights = kept("slept:");
  const HOW = { well: "Slept well", okay: "Slept okay", badly: "Slept badly" };
  const WHY = { mind: "busy mind", body: "tense body", woke: "woke in the night", late: "up too late" };
  const days = [...new Set([...Object.keys(notes), ...Object.keys(nights)])].sort().reverse();
  for (const d of days) {
    const li = document.createElement("li");
    const add = (tag, text) => { if (text) li.append(Object.assign(document.createElement(tag), { textContent: text })); };
    add("b", new Date(d + "T12:00").toLocaleDateString("en-US", { weekday: "long", month: "long", day: "numeric" }));
    add("small", [HOW[nights[d]?.slept], WHY[nights[d]?.why]].filter(Boolean).join(", "));
    add("span", notes[d]);
    jots.append(li);
  }
  const erase = document.querySelector(".clear");
  document.querySelector(".none").hidden = days.length > 0;
  erase.hidden = !days.length;
  erase.addEventListener("submit", (e) => {
    e.preventDefault();
    if (!confirm("Erase your notes and how you slept? This can't be undone.")) return;
    forget();
    location.reload();
  });
}
function forget() {
  try { for (const k of Object.keys(localStorage)) if (KEPT.some((p) => k.startsWith(p))) localStorage.removeItem(k); } catch {}
}
// Deleting everything includes what is only here.
for (const b of document.querySelectorAll('button[name="action"][value="delete"]')) {
  b.form.addEventListener("submit", forget);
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
