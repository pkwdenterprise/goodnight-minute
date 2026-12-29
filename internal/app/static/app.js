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

for (const box of document.querySelectorAll(".player")) {
  const button = box.querySelector(".lamp-button");
  const label = box.querySelector(".lamp-label");
  const cue = box.querySelector(".cue");
  const note = box.querySelector(".player-note");
  const cues = JSON.parse(box.dataset.cues);
  const post = box.dataset.post;
  const path = document.querySelector("[data-path]")?.dataset.path;
  let audio, shade, lock, shown;

  const reset = () => {
    box.classList.remove("playing", "low");
    cue.classList.remove("on");
    box.style.removeProperty("--lit");
    box.style.removeProperty("--lit-o");
    shade.remove();
    shade = null;
    shown = undefined;
    label.textContent = "Start the minute";
    lock?.release?.().catch(() => {});
    lock = null;
  };

  const frame = () => {
    if (!shade) return;
    const part = Math.min(1, audio.currentTime / (audio.duration || 60));
    box.style.setProperty("--lit", (1 - part * 0.85).toFixed(3));
    box.style.setProperty("--lit-o", (1 - part * 0.9).toFixed(3));
    box.classList.toggle("low", part > 0.35); // light lettering once the lamp is dim
    shade.style.opacity = (0.35 + part * 0.62).toFixed(3);
    const now = cues.findLast((c) => c.At <= audio.currentTime);
    if (now && now !== shown) {
      shown = now;
      cue.classList.remove("on");
      setTimeout(() => { cue.textContent = now.Text; cue.classList.add("on"); }, 300);
    }
  };

  const finish = async () => {
    if (post) {
      await tell(post, { action: "done" });
      location.replace(post + "?go=goodnight");
      return;
    }
    reset();
    note.textContent = "That's the whole thing.";
  };

  button.addEventListener("click", async () => {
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
    requestAnimationFrame(() => shade?.classList.add("on"));
    box.classList.add("playing");
    label.textContent = "Stop";
    try {
      await audio.play();
    } catch (e) {
      if (!shade) return; // stopped before it began
      reset();
      note.textContent = "The audio didn't load. You can read it instead, just below.";
      return;
    }
    if (post) tell(post, { action: "start", path: path, clip: box.dataset.clip });
    // Without this the phone locks itself mid-minute and may cut the sound.
    lock = await navigator.wakeLock?.request("screen").catch(() => null);
  });
}
