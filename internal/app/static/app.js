"use strict";
// Pages work without this file, apart from the audio player.

// Preselect the phone's own time zone on the signup form.
const tz = document.querySelector("select[data-detect]");
if (tz) {
  const here = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const same = { "America/Detroit": "America/New_York", "America/Boise": "America/Denver" };
  const want = same[here] || here;
  if ([...tz.options].some((o) => o.value === want)) tz.value = want;
}

function tell(url, fields) {
  return fetch(url, {
    method: "POST", keepalive: true, headers: { "X-Quiet": "1" }, body: new URLSearchParams(fields),
  }).catch(() => {});
}

// Counting the visit from a script, not from the page load, keeps link
// previews and carrier scanners from looking like a person.
const open = document.querySelector("[data-open]");
if (open && document.visibilityState === "visible") tell(open.dataset.open, { action: "open" });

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
}

if (document.querySelector(".sleeping")) {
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
      await audio.play();
    } catch (e) {
      if (!shade) return; // stopped before it began
      reset();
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

// Installing. Android and desktop browsers offer a prompt; iPhones only have the
// Share menu, so there the button explains it.
const install = document.querySelector(".install");
if (install) {
  navigator.serviceWorker?.register("/sw.js").catch(() => {});
  const installed = matchMedia("(display-mode: standalone)").matches || navigator.standalone;
  const apple = /iphone|ipad|ipod/i.test(navigator.userAgent) || (/mac/i.test(navigator.userAgent) && navigator.maxTouchPoints > 1);
  let offer;
  if (apple && !installed) install.hidden = false;
  addEventListener("beforeinstallprompt", (e) => {
    e.preventDefault();
    offer = e;
    install.hidden = false;
  });
  addEventListener("appinstalled", () => { install.hidden = true; });
  install.querySelector("button").addEventListener("click", async () => {
    if (!offer) {
      install.querySelector(".install-how").hidden = false;
      return;
    }
    offer.prompt();
    await offer.userChoice;
    offer = null;
    install.hidden = true;
  });
}
