import assert from "node:assert/strict";
import test from "node:test";
import { alertAgeText, alertSessionText, alertSessionTone, alertsBadge, alertsChipLabel, codeExpiryText, newestFirst } from "../static/alertslib.js";

test("the badge counts unread alerts and waiting device codes, and is zero before the first state", () => {
  assert.equal(alertsBadge(null), 0);
  assert.equal(alertsBadge({ alerts: { unread: 2 }, deviceCodes: [{}, {}] }), 4);
  assert.equal(alertsBadge({ alerts: { unread: 0 }, deviceCodes: [] }), 0);
});

test("the Alerts segment carries its unread count only when there is one", () => {
  assert.equal(alertsChipLabel("Alerts", 0), "Alerts");
  assert.equal(alertsChipLabel("Alerts", 3), "Alerts · 3");
});

test("a device code reads its remaining time, then expired", () => {
  assert.equal(codeExpiryText(100_000 + 540_000, 100_000), "expires in 9m");
  assert.equal(codeExpiryText(100_000 + 30_000, 100_000), "expires in 30s");
  assert.equal(codeExpiryText(100_000, 100_000), "expired");
  assert.equal(codeExpiryText(NaN, 100_000), "expired");
});

test("the caller is shown with its verified state and the unverified default is a warning", () => {
  assert.equal(alertSessionText({ session: "abcd1234", status: "verified" }), "abcd1234 ✓");
  assert.equal(alertSessionText({ session: "", status: "unverified" }), "unknown caller ?");
  assert.equal(alertSessionText({ session: "abcd1234", status: "mismatch" }), "abcd1234 ✗");
  assert.deepEqual(["verified", "mismatch", "unverified"].map((status) => alertSessionTone({ status })), ["ok", "bad", "warn"]);
});

test("age reads as just now, minutes or hours, and the list shows the newest first without mutating", () => {
  assert.equal(alertAgeText(1_000_000, 1_010_000), "just now");
  assert.equal(alertAgeText(1_000_000, 1_000_000 + 5 * 60_000), "5m ago");
  const items = [{ id: "a" }, { id: "b" }];
  assert.deepEqual(newestFirst(items).map((a) => a.id), ["b", "a"]);
  assert.deepEqual(items.map((a) => a.id), ["a", "b"]);
});
