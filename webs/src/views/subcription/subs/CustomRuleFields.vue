<script setup lang="ts">
import { computed, reactive } from "vue";
import { ElMessage } from "element-plus";
import { UiButton } from "@/ui";
import { useSubscriptions } from "./useSubscriptions";

const { customRules, NodesList } = useSubscriptions();

const ruleTypes = [
  { label: "精确域名", value: "DOMAIN" },
  { label: "域名后缀", value: "DOMAIN-SUFFIX" },
  { label: "域名关键词", value: "DOMAIN-KEYWORD" },
  { label: "IP / CIDR", value: "IP-CIDR" },
] as const;

const draft = reactive({
  type: "DOMAIN" as "DOMAIN" | "DOMAIN-SUFFIX" | "DOMAIN-KEYWORD" | "IP-CIDR",
  value: "",
  target: "DIRECT",
  note: "",
});

const targetOptions = computed(() => {
  const base = ["DIRECT", "REJECT", "PROXY", "日常使用"];
  const nodeNames = NodesList.value.map((n) => n.Name).filter(Boolean);
  return Array.from(new Set([...base, ...nodeNames]));
});

const addRule = () => {
  const val = draft.value.trim();
  const target = draft.target.trim();
  if (!val) {
    ElMessage.warning("请填写域名或 IP / CIDR");
    return;
  }
  if (!target) {
    ElMessage.warning("请选择或输入目标出站");
    return;
  }
  if (customRules.value.length >= 64) {
    ElMessage.warning("置顶分流规则最多 64 条");
    return;
  }
  customRules.value.push({
    type: draft.type,
    value: val,
    target,
    note: draft.note.trim() || undefined,
  });
  draft.value = "";
  draft.note = "";
};

const removeRule = (index: number) => {
  customRules.value.splice(index, 1);
};
</script>

<template>
  <section class="cr-wrap">
    <div class="cr-head">
      <h4 class="cr-title">置顶分流规则</h4>
      <span class="cr-sub">优先于模板内置规则，同步生效于 Clash / Loon / Surge / sing-box</span>
    </div>

    <div class="cr-form">
      <el-select v-model="draft.type" class="cr-type">
        <el-option
          v-for="item in ruleTypes"
          :key="item.value"
          :label="item.label"
          :value="item.value"
        />
      </el-select>

      <el-input
        v-model="draft.value"
        class="cr-val"
        placeholder="rs.fofa.im 或 103.117.120.98/32"
        clearable
        @keyup.enter="addRule"
      />

      <el-select
        v-model="draft.target"
        class="cr-target"
        filterable
        allow-create
        default-first-option
        placeholder="目标出站"
      >
        <el-option
          v-for="t in targetOptions"
          :key="t"
          :label="t"
          :value="t"
        />
      </el-select>

      <el-input
        v-model="draft.note"
        class="cr-note"
        placeholder="备注（可选）"
        clearable
        @keyup.enter="addRule"
      />

      <UiButton variant="primary" size="sm" @click="addRule">添加</UiButton>
    </div>

    <div v-if="customRules.length" class="cr-list">
      <div v-for="(r, idx) in customRules" :key="`${r.type}-${r.value}-${idx}`" class="cr-row">
        <span class="cr-badge mono">{{ r.type }}</span>
        <span class="cr-value mono">{{ r.value }}</span>
        <span class="cr-arrow">→</span>
        <span class="cr-target-tag">{{ r.target }}</span>
        <span v-if="r.note" class="cr-note-tag">{{ r.note }}</span>
        <button type="button" class="cr-del" aria-label="删除规则" @click="removeRule(idx)">
          删除
        </button>
      </div>
    </div>

    <div v-else class="cr-empty">
      暂无置顶规则。适合为自建服务（如 RustDesk、NAS、私有域名）固定指定节点或直连。
    </div>
  </section>
</template>

<style scoped>
.cr-wrap {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.cr-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}

.cr-title {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--c-ink);
}

.cr-sub {
  font-size: 12.5px;
  color: var(--c-muted);
}

.cr-form {
  display: grid;
  grid-template-columns: 120px minmax(180px, 1.4fr) minmax(150px, 1fr) 120px auto;
  gap: 8px;
  align-items: center;
}

.cr-list {
  display: flex;
  flex-direction: column;
  border: 1px solid var(--c-line);
  border-radius: 10px;
  overflow: hidden;
  background: var(--c-surface);
}

.cr-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 12px;
  border-bottom: 1px solid var(--c-line);
  font-size: 13px;
}

.cr-row:last-child {
  border-bottom: none;
}

.mono {
  font-family: var(--font-mono);
  font-variant-numeric: tabular-nums;
}

.cr-badge {
  padding: 2px 7px;
  border-radius: 6px;
  background: var(--c-surface-2, rgba(0, 0, 0, 0.05));
  color: var(--c-muted);
  font-size: 11px;
  flex-shrink: 0;
}

.cr-value {
  color: var(--c-ink);
  font-weight: 500;
  word-break: break-all;
}

.cr-arrow {
  color: var(--c-muted);
}

.cr-target-tag {
  color: var(--c-ink);
  font-weight: 500;
}

.cr-note-tag {
  font-size: 12px;
  color: var(--c-muted);
}

.cr-del {
  margin-left: auto;
  border: none;
  background: transparent;
  color: var(--c-muted);
  font-size: 12px;
  cursor: pointer;
  padding: 2px 6px;
  border-radius: 6px;
}

.cr-del:hover {
  color: #dc2626;
  background: rgba(220, 38, 38, 0.08);
}

.cr-empty {
  padding: 18px 14px;
  border-radius: 10px;
  border: 1px dashed var(--c-line);
  font-size: 13px;
  color: var(--c-muted);
}

@media (max-width: 760px) {
  .cr-form {
    grid-template-columns: 1fr;
  }
}
</style>
