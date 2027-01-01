"use strict";
// Run by TestSuggestions, or by hand: node --test internal/app/testdata/suggest_test.js
const test = require("node:test");
const { deepStrictEqual: same, strictEqual: is } = require("node:assert");
const { suggest, nightOf } = require("../static/suggest.js");

const tonight = "2027-01-20";
const ago = (n) => new Date(Date.parse(tonight) - n * 864e5).toISOString().slice(0, 10);
const nights = (o) => Object.fromEntries(Object.entries(o).map(([n, [slept, why = ""]]) => [ago(+n), { slept, why }]));
const go = (o, more = {}) => suggest({ tonight, nights: nights(o), home: "body-breath", ...more });

test("says nothing without a reason", () => {
  is(go({}), null);
  is(go({ 1: ["badly", "mind"] }), null, "one bad night");
  is(go({ 1: ["okay"], 2: ["badly"] }), null);
  is(go({ 1: ["badly"], 2: ["well"], 3: ["badly"] }), null, "not in a row");
  is(go({ 4: ["badly"], 5: ["badly"] }), null, "too long ago");
  is(go({ 1: ["badly"], 6: ["badly"] }), null, "too far apart");
  is(go({ 0: ["badly"], 1: ["badly"] }), null, "tonight isn't over");
});
test("two bad nights: fits the reason", () => {
  same(go({ 1: ["badly", "mind"], 2: ["badly"] }), { kind: "try", why: "mind", clip: "tomorrow-a" });
  same(go({ 1: ["badly"], 2: ["badly", "body"] }), { kind: "try", why: "body", clip: "body-breath-long" });
  same(go({ 1: ["badly"], 2: ["badly"] }), { kind: "try", why: "", clip: "body-breath-long" });
  same(go({ 1: ["badly", "woke"], 2: ["badly", "mind"] }), { kind: "woke" });
  same(go({ 1: ["badly", "late"], 2: ["badly"] }), { kind: "late" });
  same(go({ 1: ["badly", "nonsense"], 2: ["badly"] }).clip, "body-breath-long");
});
test("doesn't repeat what was just tried", () => {
  const o = { 1: ["badly", "mind"], 2: ["badly", "mind"] };
  is(go(o, { used: { [ago(1)]: ["tomorrow-a"] } }).clip, "breathing-b");
  is(go(o, { used: { [ago(1)]: ["tomorrow-a", "tomorrow-b"], [ago(2)]: ["breathing-b"] } }).clip, "tomorrow-a", "all tried");
  is(go({ 1: ["badly", "late"], 2: ["badly"] }, { asked: { late: ago(3) } }), null, "asked this week");
  same(go({ 1: ["badly", "late"], 2: ["badly"] }, { asked: { late: ago(8) } }), { kind: "late" });
});
test("three good nights with the same one", () => {
  const o = { 1: ["well"], 2: ["well"], 3: ["well"] };
  const all = (id) => ({ used: { [ago(1)]: [id], [ago(2)]: [id], [ago(3)]: [id] } });
  same(go(o, all("tomorrow-a")), { kind: "same", clip: "tomorrow-a" });
  is(go(o, all("body-breath")), null, "that one plays anyway");
  is(go(o), null);
  is(go({ ...o, 2: ["okay"] }, all("tomorrow-a")), null);
});
test("weeks of bad nights: a doctor, not another ritual", () => {
  const o = {};
  for (const n of [1, 2, 4, 6, 8, 10, 12, 14]) o[n] = ["badly", "mind"];
  is(go(o).kind, "try", "eight");
  o[16] = ["badly"];
  is(go(o).kind, "doctor", "nine");
  is(go(o, { asked: { doctor: ago(3) } }).kind, "try", "already said");
  is(go(o, { asked: { doctor: ago(15) } }).kind, "doctor");
  const week = {};
  for (let n = 1; n <= 9; n++) week[n] = ["badly"];
  is(go(week).kind, "try", "one bad stretch is too short to say");
});
test("nights run noon to noon", () => {
  is(nightOf(new Date(2027, 0, 20, 22, 0)), "2027-01-20");
  is(nightOf(new Date(2027, 0, 21, 0, 30)), "2027-01-20");
  is(nightOf(new Date(2027, 0, 21, 11, 59)), "2027-01-20");
  is(nightOf(new Date(2027, 0, 1, 7, 0)), "2026-12-31");
});
