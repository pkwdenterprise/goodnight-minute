"use strict";
// Runs before the page is drawn, so nobody who picks up the phone at 2 AM gets
// a bright lamp first. The time is kept only in this browser.
window.sleepUntil = () => {
  try { return Number(localStorage.getItem("asleep-until")) || 0; } catch { return 0; }
};
// Someone who opens the app in the small hours is awake and shouldn't be. Take
// them to the page for that, unless they asked for the lamp or are offline.
(() => {
  if (location.pathname !== "/") return;
  if (new URLSearchParams(location.search).has("lamp")) {
    try { localStorage.removeItem("asleep-until"); } catch {}
    return;
  }
  const hour = new Date().getHours(), left = sleepUntil() - Date.now();
  const woke = left > 0 && left < 7.25 * 3600e3 && (hour >= 21 || hour < 7); // asleep for 45 minutes or more
  if (navigator.onLine && (woke || (hour >= 1 && hour < 5))) location.replace("/awake");
})();
if (sleepUntil() > Date.now()) document.documentElement.classList.add("asleep");
