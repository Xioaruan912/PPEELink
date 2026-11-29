<script setup lang="ts">
import { computed, defineAsyncComponent, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

defineOptions({ name: "TemplateHub" });

const BuilderView = defineAsyncComponent(() => import("./builder.vue"));
const ListView = defineAsyncComponent(() => import("./list.vue"));
const RulesView = defineAsyncComponent(() => import("./rules-stable.vue"));

type HubTab = "builder" | "list" | "rules";

const route = useRoute();
const router = useRouter();

const tabs: { key: HubTab; label: string }[] = [
  { key: "builder", label: "分流编排" },
  { key: "list", label: "配置模板" },
  { key: "rules", label: "规则仓库" },
];

const activeTab = computed<HubTab>(() => {
  const q = String(route.query.tab || "");
  if (q === "list" || q === "rules" || q === "builder") return q;
  return "builder";
});

const mountedTabs = ref<Record<HubTab, boolean>>({
  builder: activeTab.value === "builder",
  list: activeTab.value === "list",
  rules: activeTab.value === "rules",
});

watch(activeTab, (t) => {
  mountedTabs.value[t] = true;
});

function selectTab(next: HubTab) {
  if (next === activeTab.value) return;
  void router.replace({ query: { ...route.query, tab: next } });
}
</script>

<template>
  <div class="hub-page">
    <nav class="hub-tabs" role="tablist" aria-label="模板与规则分区">
      <button
        v-for="t in tabs"
        :key="t.key"
        type="button"
        role="tab"
        class="hub-tab"
        :class="{ 'is-active': activeTab === t.key }"
        :aria-selected="activeTab === t.key"
        @click="selectTab(t.key)"
      >
        {{ t.label }}
      </button>
    </nav>

    <div class="hub-body">
      <div v-if="mountedTabs.builder" v-show="activeTab === 'builder'">
        <BuilderView />
      </div>
      <div v-if="mountedTabs.list" v-show="activeTab === 'list'">
        <ListView />
      </div>
      <div v-if="mountedTabs.rules" v-show="activeTab === 'rules'">
        <RulesView />
      </div>
    </div>
  </div>
</template>

<style scoped>
.hub-page {
  display: grid;
  gap: 18px;
}

.hub-tabs {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 24px;
  border-bottom: 1px solid var(--c-line);
}

.hub-tab {
  position: relative;
  padding: 2px 0 11px;
  border: none;
  background: transparent;
  font-size: 14px;
  font-weight: 500;
  color: var(--c-muted);
  cursor: pointer;
  transition: color 0.16s ease;
}

.hub-tab:hover,
.hub-tab.is-active {
  color: var(--c-ink);
}

.hub-tab.is-active {
  font-weight: 600;
}

.hub-tab.is-active::after {
  content: "";
  position: absolute;
  left: 0;
  right: 0;
  bottom: -1px;
  height: 2px;
  background: var(--c-ink);
  border-radius: 2px;
}

.hub-body {
  min-width: 0;
}
</style>
