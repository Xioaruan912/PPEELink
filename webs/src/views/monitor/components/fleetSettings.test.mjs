import test from "node:test";
import assert from "node:assert/strict";
import {
  commonFleetValue,
  describeUpgrade,
  fleetRuntimePatch,
  fleetTargets,
  pendingUpgrade,
} from "./fleetSettings.ts";

test("fixed explicit selection only includes enabled, online target devices", () => {
  const devices = [
    { id: 1, enabled: true, online: true, reportPublicIp: false },
    { id: 2, enabled: true, online: true, reportPublicIp: true },
    { id: 3, enabled: true, online: false },
    { id: 4, enabled: false, online: true },
  ];
  const targets = fleetTargets(devices, new Set());
  const ids = targets.map(p => p.id);
  assert.deepEqual(ids, [1, 2]);
  assert.equal(commonFleetValue(targets, p => p.reportPublicIp), null);
  assert.deepEqual(fleetTargets(devices, new Set([2, 3])).map(p => p.id), [2]);
  devices[2].online = true; // Does not modify the captured request.
  assert.deepEqual(ids, [1, 2]);
});

test("explicit false is serialized while untouched privacy settings are not", () => {
  const untouched = { autoProbe: null, reportPublicIp: null, allowClash: null, concurrency: null };
  assert.deepEqual(fleetRuntimePatch(untouched), {});
  assert.deepEqual(fleetRuntimePatch({ ...untouched, concurrency: 6 }), { concurrency: 6 });
  assert.deepEqual(fleetRuntimePatch({ ...untouched, reportPublicIp: false }), { reportPublicIp: false });
});

test("upgrade status distinguishes request, delivery, matching report and same-version reinstall", () => {
  const receipt = { targetVersion: "1.16", requestedAt: "2026-12-08T15:00:00Z" };
  assert.equal(pendingUpgrade({ ...receipt, status: "queued" }), true);
  assert.equal(describeUpgrade({ ...receipt, status: "queued" }), "升级请求已受理，等待设备取走");
  assert.equal(describeUpgrade({ ...receipt, status: "waiting-version" }), "已下发，等待设备上报 v1.16");
  assert.equal(describeUpgrade({ ...receipt, status: "verified" }), "设备已回报 v1.16");
  assert.match(describeUpgrade({ ...receipt, status: "restart-unverified" }), /无法确认同版本重装/);
  assert.match(describeUpgrade({ ...receipt, status: "unconfirmed" }), /未确认设备收到/);
  assert.match(describeUpgrade({ ...receipt, status: "unconfirmed", deliveredAt: receipt.requestedAt }), /未收到目标版本/);
  assert.match(describeUpgrade({ ...receipt, status: "failed", error: "fixture" }), /升级失败：fixture/);
});
