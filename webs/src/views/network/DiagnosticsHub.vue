<script setup lang="ts">
import { computed, defineAsyncComponent, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";

defineOptions({ name: "DiagnosticsHub" });

const DiagnosticView = defineAsyncComponent(
  () => import("@/views/subcription/diagnostic.vue")
);
const UnlockView = defineAsyncComponent(() => import("@/views/test/index.vue"));
const TracerouteView = defineAsyncComponent(() => import("./Traceroute.vue"));
const ThroughputView = defineAsyncComponent(() => import("./Throughput.vue"));

type HubTab = "diagnostic" | "unlock" | "traceroute" | "throughput";

const route = useRoute();
const router = useRouter();

const tabs: { key: HubTab; label: string }[] = [
  { key: "diagnostic", label: "故障诊断" },
  { key: "unlock", label: "解锁与可达" },
  { key: "traceroute", label: "路由追踪" },
  { key: "throughput", label: "吞吐互测" },
];

const activeTab = computed<HubTab>(() => {
  const q = String(route.query.tab || "");
  if (
    q === "diagnostic" ||
    q === "unlock" ||
    q === "traceroute" ||
    q === "throughput"
  ) {
    return q;
  }
  return "diagnostic";
});

const mountedTabs = ref<Record<HubTab, boolean>>({
  diagnostic: activeTab.value === "diagnostic",
  unlock: activeTab.value === "unlock",
  traceroute: activeTab.value === "traceroute",
  throughput: activeTab.value === "throughput",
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
    <nav class="hub-tabs" role="tablist" aria-label="网络诊断分区">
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
      <div v-if="mountedTabs.diagnostic" v-show="activeTab === 'diagnostic'">
        <DiagnosticView />
      </div>
      <div v-if="mountedTabs.unlock" v-show="activeTab === 'unlock'">
        <UnlockView />
      </div>
      <div v-if="mountedTabs.traceroute" v-show="activeTab === 'traceroute'">
        <TracerouteView />
      </div>
      <div v-if="mountedTabs.throughput" v-show="activeTab === 'throughput'">
        <ThroughputView />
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
