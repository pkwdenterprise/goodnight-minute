"use strict";
// What to suggest tonight, from how the last nights went. Fixed rules, run on
// the phone: the answers they read are never sent anywhere.
(() => {
  const DAY = 864e5;
  // Dates are plain days, so summer time can't shift them.
  const apart = (a, b) => Math.round((Date.parse(b) - Date.parse(a)) / DAY);

  // What has a chance of helping, best first.
  const FOR = {
    mind: ["tomorrow-a", "breathing-b", "tomorrow-b"],
    body: ["body-breath-long", "tension-a", "tension-b"],
    "": ["body-breath-long", "breathing-b", "tomorrow-a"],
  };

  // Nights run noon to noon, as on the server: 12:30 AM belongs to the day before.
  const nightOf = (now) => {
    const d = new Date(now);
    if (d.getHours() < 12) d.setDate(d.getDate() - 1);
    return [d.getFullYear(), d.getMonth() + 1, d.getDate()].map((n) => String(n).padStart(2, "0")).join("-");
  };

  // nights: {date: {slept: "well"|"okay"|"badly", why: "mind"|"body"|"woke"|"late"|""}}
  // used:   {date: [recording IDs played to the end]}
  // asked:  {doctor: date, late: date}, when each was last answered
  // home:   the recording that plays anyway, so not worth suggesting
  const suggest = ({ tonight, nights, used = {}, asked = {}, home = "" }) => {
    const past = Object.keys(nights)
      .filter((d) => apart(d, tonight) >= 1 && apart(d, tonight) <= 21)
      .sort().reverse().map((date) => ({ date, ...nights[date] }));
    const [a, b, c] = past;
    if (!a || apart(a.date, tonight) > 2) return null; // too long ago to say
    const since = (k) => asked[k] ? apart(asked[k], tonight) : Infinity;

    // Three bad nights a week for about three weeks is more than a ritual can fix.
    const bad = past.filter((n) => n.slept === "badly");
    if (a.slept === "badly" && bad.length >= 9 && apart(bad.at(-1).date, tonight) >= 14 && since("doctor") > 14) {
      return { kind: "doctor" };
    }

    if (a.slept === "badly" && b?.slept === "badly" && apart(b.date, a.date) <= 3) {
      const why = a.why || b.why || "";
      if (why === "woke") return { kind: "woke" };
      if (why === "late") return since("late") > 7 ? { kind: "late" } : null;
      const tried = [...(used[a.date] || []), ...(used[b.date] || [])];
      const list = FOR[why] || FOR[""];
      return { kind: "try", why, clip: list.find((id) => !tried.includes(id)) || list[0] };
    }

    if (c && [a, b, c].every((n) => n.slept === "well") && apart(c.date, a.date) <= 4) {
      const same = (used[a.date] || []).find((id) => id !== home && [b, c].every((n) => used[n.date]?.includes(id)));
      if (same) return { kind: "same", clip: same };
    }
    return null;
  };

  const api = { suggest, nightOf };
  if (typeof module !== "undefined") module.exports = api;
  else Object.assign(window, api);
})();
