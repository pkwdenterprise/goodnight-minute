"use strict";
// Runs before the page is drawn, so nobody who picks up the phone at 2 AM gets
// a bright lamp first. The time is kept only in this browser.
window.sleepUntil = () => {
  try { return Number(localStorage.getItem("asleep-until")) || 0; } catch { return 0; }
};
window.wokeEarly = () => {
  const left = sleepUntil() - Date.now();
  return left > 0 && left < 7.25 * 3600e3;
};
// First-time visitors get a short introduction before the lamp.
const firstVisit = location.pathname === "/" && (() => {
  try { return !["met", "endpoint", "asleep-until"].some((k) => localStorage.getItem(k)); } catch { return false; }
})();
if (firstVisit) document.documentElement.classList.add("first");
// Someone who said goodnight less than 8 hours ago, or opens the app in the small
// hours, probably wants more sleep. The first 45 minutes are still bedtime. Take
// them to the page for that, unless they asked for the lamp or are offline.
(() => {
  if (location.pathname !== "/") return;
  if (new URLSearchParams(location.search).has("lamp")) {
    try { localStorage.removeItem("asleep-until"); } catch {}
    return;
  }
  const hour = new Date().getHours();
  if (navigator.onLine && (wokeEarly() || (!firstVisit && sleepUntil() <= Date.now() && hour >= 1 && hour < 5))) location.replace("/awake");
})();
if (location.pathname === "/" && sleepUntil() > Date.now()) document.documentElement.classList.add("asleep");
