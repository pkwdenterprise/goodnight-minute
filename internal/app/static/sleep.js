"use strict";
// Runs before the page is drawn, so nobody who picks up the phone at 2 AM gets
// a bright lamp first. The time is kept only in this browser.
window.sleepUntil = () => {
  try { return Number(localStorage.getItem("asleep-until")) || 0; } catch { return 0; }
};
if (sleepUntil() > Date.now()) document.documentElement.classList.add("asleep");
