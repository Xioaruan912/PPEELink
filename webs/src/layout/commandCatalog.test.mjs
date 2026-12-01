import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import ts from "typescript";

function loadTs(relPath, mocks = {}) {
  const exports = {};
  const source = readFileSync(new URL(relPath, import.meta.url), "utf8");
  const js = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  }).outputText;
  vm.runInNewContext(js, {
    exports,
    require: (name) => {
      if (name in mocks) return mocks[name];
      return { default: {} };
    },
  });
  return exports;
}

const { filterCommands } = loadTs("../ui/commandMatcher.ts");
const navMod = loadTs("./navigation.ts", {
  "@/utils/i18n": { translateRouteTitle: (t) => t },
});
const { buildCommandCatalog } = loadTs("./commandCatalog.ts", {
  "./navigation": navMod,
});

const fullNav = navMod.organizeNavigation(
  navMod.buildNavigation([
    {
      path: "/subcription",
      meta: { title: "subcription" },
      children: [
        { path: "subs", meta: { title: "subs" } },
        { path: "nodes", meta: { title: "nodes" } },
        { path: "servers", meta: { title: "servers" } },
        { path: "diagnostic", meta: { title: "diagnostic" } },
      ],
    },
    {
      path: "/template",
      meta: { title: "template" },
      children: [{ path: "builder", meta: { title: "builder" } }],
    },
    {
      path: "/monitor",
      meta: { title: "monitor" },
      children: [
        { path: "index", meta: { title: "index" } },
        { path: "workspace", meta: { title: "workspace" } },
        { path: "user-agent", meta: { title: "user-agent" } },
      ],
    },
    {
      path: "/system",
      meta: { title: "system" },
      children: [{ path: "settings", meta: { title: "settings" } }],
    },
  ])
);

test("builds deep-action and live host commands and routes to exact tabs", () => {
  const visited = [];
  const items = buildCommandCatalog({
    navigation: fullNav,
    hosts: [
      { id: 7, name: "DMIT_USA", group: "美西", sshHost: "1.2.3.4", online: true },
      { id: 8, name: "HiddenBox", online: false, hidden: true },
    ],
    isAdmin: true,
    isDark: false,
    navigate: (target) => visited.push(JSON.parse(JSON.stringify(target))),
    toggleTheme: () => {},
    openTasks: () => {},
    logout: () => {},
  });

  // Hidden host should not appear
  assert.equal(items.some((i) => i.label.includes("HiddenBox")), false);

  // Multi-token search: "dmit bbr" hits DMIT_USA · 内核与安全 first
  const dmitBbr = filterCommands(items, "dmit bbr");
  assert.ok(dmitBbr.length >= 1);
  assert.equal(dmitBbr[0].id, "host:7:ops");
  dmitBbr[0].run();
  assert.deepEqual(visited.at(-1), {
    path: "/monitor/workspace",
    query: { id: "7", tab: "ops" },
  });

  // Multi-token search: "dmit ssh" hits DMIT_USA · WebShell 终端 first
  const dmitSsh = filterCommands(items, "dmit ssh");
  assert.equal(dmitSsh[0].id, "host:7:terminal");
  dmitSsh[0].run();
  assert.deepEqual(visited.at(-1), {
    path: "/monitor/workspace",
    query: { id: "7", tab: "terminal" },
  });

  // Keyword search: "rustdesk" hits pinned rules
  const rustdesk = filterCommands(items, "rustdesk");
  assert.equal(rustdesk[0].id, "action:pinned-rules");

  // Keyword search: "nat" hits Clash console tab
  const nat = filterCommands(items, "nat");
  assert.equal(nat[0].id, "action:clash-console");
  nat[0].run();
  assert.deepEqual(visited.at(-1), {
    path: "/monitor/user-agent",
    query: { tab: "clash" },
  });

  // Keyword search: "webdav" hits backup settings
  const webdav = filterCommands(items, "webdav");
  assert.equal(webdav[0].id, "action:webdav-backup");

  // Keyword search: "解锁" hits diagnostic unlock tab
  const unlock = filterCommands(items, "解锁");
  assert.equal(unlock[0].id, "action:diag-unlock");
  unlock[0].run();
  assert.deepEqual(visited.at(-1), {
    path: "/subcription/diagnostic",
    query: { tab: "unlock" },
  });
});

test("respects route permissions for non-admin users", () => {
  const userNav = navMod.organizeNavigation(
    navMod.buildNavigation([
      {
        path: "/my",
        meta: { title: "my" },
        children: [{ path: "subscriptions", meta: { title: "subscriptions" } }],
      },
    ])
  );
  const items = buildCommandCatalog({
    navigation: userNav,
    hosts: [{ id: 1, name: "DMIT_USA", online: true }],
    isAdmin: false,
    isDark: true,
    navigate: () => {},
    toggleTheme: () => {},
    openTasks: () => {},
    logout: () => {},
  });

  assert.equal(items.some((i) => i.id.startsWith("host:")), false);
  assert.equal(items.some((i) => i.id === "action:kernel-ops"), false);
  assert.equal(items.some((i) => i.id === "sys:tasks"), false);
  assert.equal(items.some((i) => i.id === "page:/my/subscriptions"), true);
});
