import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import ts from "typescript";
const exports = {};
vm.runInNewContext(
  ts.transpileModule(
    readFileSync(new URL("./navigation.ts", import.meta.url), "utf8"),
    {
      compilerOptions: {
        module: ts.ModuleKind.CommonJS,
        target: ts.ScriptTarget.ES2022,
      },
    }
  ).outputText,
  {
    exports,
    require: (name) =>
      name === "@/utils/i18n"
        ? { translateRouteTitle: (title) => title }
        : { default: {} },
  }
);
const { buildNavigation, organizeNavigation, flattenNavigation } = exports;
const route = (path, title, children) => ({
  path,
  meta: { title },
  ...(children ? { children } : {}),
});
const paths = (items) =>
  Array.from(flattenNavigation(items), (item) => item.path);

test("consolidates permitted features into 4 intent-driven domains and absorbs hub sub-tabs", () => {
  const input = [
    route("/", "", [route("dashboard", "dashboard")]),
    route("/monitor", "monitor", [
      route("index", "monitor"),
      route("website", "website"),
      route("workspace", "workspace"),
      route("user-agent", "user-agent"),
    ]),
    route("/subcription", "subcription", [
      route("subs", "subs"),
      route("nodes", "nodes"),
      route("servers", "servers"),
      route("relays", "中转设置"),
      route("diagnostic", "节点一键诊断"),
    ]),
    route("/network", "network", [
      route("traceroute", "traceroute"),
      route("throughput", "throughput"),
    ]),
    route("/test", "test", [route("index", "test")]),
    route("/template", "template", [
      route("builder", "builder"),
      route("list", "list"),
      route("rules", "rules"),
    ]),
    route("/system", "system", [
      route("users", "users"),
      route("settings", "settings"),
    ]),
    route("/future", "Future"),
  ];
  const original = buildNavigation(input);
  const organized = organizeNavigation(original);

  assert.equal(organized[0].label, "订阅与分流");
  assert.deepEqual(paths([organized[0]]), [
    "/subcription/subs",
    "/subcription/nodes",
    "/template/builder",
  ]);
  assert.deepEqual(
    paths([organized.find((item) => item.label === "服务器")]),
    [
      "/subcription/servers",
      "/subcription/relays",
      "/monitor/index",
      "/monitor/workspace",
    ]
  );
  assert.deepEqual(
    paths([organized.find((item) => item.label === "本机与诊断")]),
    ["/monitor/user-agent", "/subcription/diagnostic"]
  );
  assert.deepEqual(
    paths([organized.find((item) => item.label === "系统")]),
    ["/dashboard", "/monitor/website", "/system/users", "/system/settings"]
  );
  // Future unknown route stays preserved.
  assert.ok(paths(organized).includes("/future"));
});

test("ordinary user routes never acquire admin links and hidden routes stay hidden", () => {
  const items = organizeNavigation(
    buildNavigation([
      route("/my", "我的", [route("subscriptions", "我的订阅")]),
      route("/system", "系统", [
        { path: "user/set", meta: { title: "密码", hidden: true } },
      ]),
    ])
  );
  assert.deepEqual(paths(items), ["/my/subscriptions"]);
});

test("missing permissions omit features and unknown future routes remain accessible", () => {
  const items = organizeNavigation(
    buildNavigation([
      route("/monitor", "monitor", [route("index", "monitor")]),
      route("/extra", "extra", [route("one", "one")]),
    ])
  );
  assert.deepEqual(paths(items), ["/monitor/index", "/extra/one"]);
});

test("absorbed sub-routes still appear when their parent hub is not permitted", () => {
  const items = organizeNavigation(
    buildNavigation([
      route("/network", "network", [
        route("traceroute", "路径拓扑"),
        route("throughput", "节点互测"),
      ]),
    ])
  );
  assert.deepEqual(
    paths([items.find((i) => i.label === "本机与诊断")]),
    ["/network/traceroute", "/network/throughput"]
  );
});
