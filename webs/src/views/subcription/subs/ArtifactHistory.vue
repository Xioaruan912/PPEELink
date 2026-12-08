<script setup lang="ts">
import { ref, watch } from "vue";
import { getSubHistory, type ArtifactSummary } from "@/api/subcription/subs";
import { EmptyState, UiSkeleton, UiButton } from "@/ui";

const props = defineProps<{ id: number }>();
const rows = ref<ArtifactSummary[]>([]);
const phase = ref<"loading" | "ok" | "error">("loading");
const refresh = ref(0);
watch(() => [props.id, refresh.value], async (_, __, onCleanup) => {
  let active = true;
  onCleanup(() => { active = false; });
  phase.value = "loading";
  rows.value = [];
  try {
    const result = await getSubHistory(props.id);
    if (active) { rows.value = result.data; phase.value = "ok"; }
  } catch {
    if (active) phase.value = "error";
  }
}, { immediate: true });

function describe(c: NonNullable<ArtifactSummary["change"]>) {
  const parts = [c.content && "产物内容", c.template && "模板", c.rules && "规则", c.inputs && "构建输入"].filter(Boolean);
  const bytes = c.sizeDelta > 0 ? "+" + c.sizeDelta : String(c.sizeDelta);
  return `较 #${c.previous}：${parts.length ? parts.join("、") + "有变" : "无变化"}（${bytes} 字节）`;
}
</script>
<template>
  <section class="history" aria-label="下发版本历史">
    <p>每种客户端配置保留最近 5 个版本。仅检查配置结构，未测试真实出口；比较不会显示节点链接、凭据或配置原文。</p>
    <UiSkeleton v-if="phase === 'loading'" :lines="3" />
    <EmptyState v-else-if="phase === 'error'" title="版本历史加载失败" size="section">
      <template #action><UiButton @click="refresh++">重试</UiButton></template>
    </EmptyState>
    <EmptyState v-else-if="!rows.length" title="还没有下发版本" description="客户端首次成功拉取后，会在这里留下记录。" size="section" />
    <ol v-else>
      <li v-for="row in rows" :key="row.id">
        <strong>#{{ row.id }} · {{ row.client }}</strong><span v-if="row.current">最近发布</span>
        <p>{{ new Date(row.createdAt).toLocaleString() }} · {{ row.bytes }} 字节 · {{ row.structure === 'valid' ? '结构校验通过' : '旧版记录' }} · 出口未测试</p>
        <p>{{ row.change ? describe(row.change) : '没有更早的保留版本可比较' }}</p>
      </li>
    </ol>
  </section>
</template>
<style scoped>
.history { min-width:0; color:var(--c-ink); }
.history p { color: var(--c-muted); margin: .4rem 0; overflow-wrap:anywhere; }
.history ol { list-style:none; padding:0; margin:1rem 0; }
.history li { padding:.7rem 0; border-bottom:1px solid var(--c-line); }
.history li span { margin-inline-start:.6rem; color:var(--c-muted); font-size:.85em; }
</style>
