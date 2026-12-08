<script setup lang="ts">
import { computed, reactive, ref, watch } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import { Delete, Download, Key, Refresh } from "@element-plus/icons-vue";
import { StatusDot, UiButton, UiDrawer } from "@/ui";
import {
  deleteProbe,
  pushProbeConfig,
  updateProbe,
  type Probe,
  type ProbeConfigResult,
  type ProbeUpgradeReceipt,
} from "@/api/subcription/probe";
import {
  commonFleetValue,
  describeUpgrade,
  fleetRuntimePatch,
  fleetTargets,
  pendingUpgrade,
  type FleetRuntimeDraft,
} from "./fleetSettings";

const props = defineProps<{
  modelValue: boolean;
  probes: Probe[];
}>();

const emit = defineEmits<{
  (e: "update:modelValue", v: boolean): void;
  (e: "refresh"): void;
  (e: "reset-token", probe: Probe): void;
  (e: "upgrade-receipt", id: number, receipt: ProbeUpgradeReceipt): void;
}>();

const visible = computed({
  get: () => props.modelValue,
  set: (v: boolean) => emit("update:modelValue", v),
});

const selectedIds = ref<Set<number>>(new Set());
const batchBusy = ref(false);
const dispatchErrors = ref<Record<number, string>>({});

// Panel URL migration, runtime, and Clash each show their own device outcomes.
const migrateUrl = ref("");
const migratingUrl = ref(false);
const urlResults = ref<ProbeConfigResult[]>([]);
const runtimeResults = ref<ProbeConfigResult[]>([]);
const clashResults = ref<ProbeConfigResult[]>([]);

const emptyRuntime = (): FleetRuntimeDraft => ({
  autoProbe: null,
  reportPublicIp: null,
  allowClash: null,
  concurrency: null,
});
const runtimeForm = reactive(emptyRuntime());
const runtimeFields = [
  { key: "autoProbe", label: "1 分钟自动采样" },
  { key: "reportPublicIp", label: "上报本机公网 IP 与运营商" },
  { key: "allowClash", label: "允许 Clash / Mihomo 联动" },
] as const;
const savingRuntime = ref(false);
const patch = computed(() => fleetRuntimePatch(runtimeForm));

const clashForm = reactive({ clashApi: "", clashSecret: "" });
const savingClash = ref(false);

const latestVersion = computed(
  () => props.probes.find(p => p.latestVersion)?.latestVersion || ""
);
const onlineProbes = computed(() => props.probes.filter(p => p.enabled && p.online));
const updatableOnline = computed(() =>
  onlineProbes.value.filter(p => p.updateAvailable && !pendingUpgrade(p.upgradeReceipt))
);
const selectedProbes = computed(() =>
  props.probes.filter(p => selectedIds.value.has(p.id))
);
const selectedOnline = computed(() => selectedProbes.value.filter(p => p.online));
const targets = computed(() => fleetTargets(props.probes, selectedIds.value));
const targetScopeLabel = computed(() => selectedIds.value.size
  ? `所选在线设备（${targets.value.length}/${selectedIds.value.size}）`
  : `全部在线（${targets.value.length}）`
);
const commonConcurrency = computed(() => commonFleetValue(targets.value, p => p.concurrency || 4));

function unchanged(key: (typeof runtimeFields)[number]["key"]) {
  const value = commonFleetValue(targets.value, p => key === "autoProbe" ? Boolean(p.autoProbe) : p[key] ?? true);
  return value === null && targets.value.length
    ? "保持原样（设备设置不同）"
    : value === null ? "保持原样" : `保持原样（当前${value ? "开启" : "关闭"}）`;
}

function toggleOne(id: number) {
  const next = new Set(selectedIds.value);
  if (next.has(id)) next.delete(id);
  else next.add(id);
  selectedIds.value = next;
}

function resetDrafts() {
  Object.assign(runtimeForm, emptyRuntime());
  clashForm.clashApi = "";
  clashForm.clashSecret = "";
}
watch(() => props.modelValue, open => {
  if (open) {
    urlResults.value = [];
    runtimeResults.value = [];
    clashResults.value = [];
    if (!migrateUrl.value) migrateUrl.value = window.location.origin;
  } else {
    selectedIds.value = new Set();
    dispatchErrors.value = {};
  }
  resetDrafts();
});
watch(selectedIds, resetDrafts);

async function runBatchUpgrade(candidates: Probe[]) {
  const onlineTargets = candidates.filter(p => p.enabled && p.online && !pendingUpgrade(p.upgradeReceipt));
  if (!onlineTargets.length) {
    ElMessage.warning("没有可升级的在线设备");
    return;
  }
  batchBusy.value = true;
  let accepted = 0;
  await Promise.all(onlineTargets.map(async p => {
    delete dispatchErrors.value[p.id];
    try {
      const { data } = await updateProbe(p.id);
      if (data) emit("upgrade-receipt", p.id, data);
      accepted++;
    } catch (err: any) {
      dispatchErrors.value[p.id] = err?.message || "升级请求失败";
    }
  }));
  batchBusy.value = false;
  if (accepted === onlineTargets.length) {
    ElMessage.info(`已受理 ${accepted} 台设备的升级请求，结果以设备回报为准`);
  } else {
    ElMessage.warning(`受理 ${accepted}/${onlineTargets.length} 台设备的升级请求`);
  }
  emit("refresh");
}

async function runBatchDelete() {
  if (!selectedProbes.value.length) return;
  const onlineCnt = selectedOnline.value.length;
  const tip =
    onlineCnt > 0
      ? `确定删除选中的 ${selectedProbes.value.length} 台设备？其中 ${onlineCnt} 台在线设备将执行无痕卸载。`
      : `确定移除选中的 ${selectedProbes.value.length} 台离线设备？`;
  try {
    await ElMessageBox.confirm(tip, "批量无痕卸载", {
      type: "warning",
      confirmButtonText: "确认删除",
      cancelButtonText: "取消",
    });
  } catch {
    return;
  }
  batchBusy.value = true;
  let okCount = 0;
  await Promise.allSettled(
    selectedProbes.value.map(async (p) => {
      try {
        await deleteProbe(p.id);
        okCount++;
      } catch {
        // ignore individual failure
      }
    })
  );
  batchBusy.value = false;
  selectedIds.value = new Set();
  ElMessage.success(`已完成 ${okCount} 台设备删除`);
  emit("refresh");
}

async function handleSingleDelete(p: Probe) {
  const tip = p.online
    ? `将通知「${p.name}」自动无痕卸载并从面板移除。`
    : `确定删除离线设备「${p.name}」？`;
  try {
    await ElMessageBox.confirm(tip, "无痕卸载并删除", {
      type: "warning",
      confirmButtonText: p.online ? "无痕卸载" : "删除",
      cancelButtonText: "取消",
    });
    const res = (await deleteProbe(p.id)) as any;
    ElMessage.success(res?.msg || "已删除");
    selectedIds.value.delete(p.id);
    emit("refresh");
  } catch (err: any) {
    if (err?.message) ElMessage.error(err.message);
  }
}

function resultText(result: ProbeConfigResult) {
  return result.saved && !result.ok ? `面板已保存；${result.message}` : result.message;
}

function notifyResults(data: { okCount: number; total: number } | undefined) {
  if (!data) return;
  const message = `已完成 ${data.okCount}/${data.total} 台，详情见设备结果`;
  if (data.okCount === data.total) ElMessage.success(message);
  else ElMessage.warning(message);
}

async function handleMigrateURL() {
  const url = migrateUrl.value.trim().replace(/\/+$/, "");
  if (!url.startsWith("http://") && !url.startsWith("https://")) {
    ElMessage.warning("请输入 http:// 或 https:// 开头的面板地址");
    return;
  }
  // Freeze this exact scope before showing the confirmation.
  const probeIds = targets.value.map(p => p.id);
  if (!probeIds.length) return;
  try {
    await ElMessageBox.confirm(
      `将向当前 ${probeIds.length} 台在线设备下发新面板地址「${url}」。`,
      "确认迁移面板地址",
      { type: "warning", confirmButtonText: "立即下发", cancelButtonText: "取消" }
    );
  } catch {
    return;
  }
  migratingUrl.value = true;
  urlResults.value = [];
  try {
    const { data } = await pushProbeConfig({ probeIds, panelUrl: url });
    urlResults.value = data?.results || [];
    notifyResults(data);
  } catch (err: any) {
    ElMessage.error(err?.message || "地址下发失败");
  } finally {
    migratingUrl.value = false;
  }
}

async function handleSaveRuntime() {
  const probeIds = targets.value.map(p => p.id);
  const changes = patch.value;
  if (!probeIds.length || !Object.keys(changes).length || savingRuntime.value) return;
  savingRuntime.value = true;
  runtimeResults.value = [];
  try {
    const { data } = await pushProbeConfig({ probeIds, ...changes });
    runtimeResults.value = data?.results || [];
    notifyResults(data);
    if (data && data.okCount === data.total) Object.assign(runtimeForm, emptyRuntime());
    emit("refresh");
  } catch (err: any) {
    ElMessage.error(err?.message || "参数下发失败");
  } finally {
    savingRuntime.value = false;
  }
}

async function handleSaveClash() {
  const probeIds = targets.value.map(p => p.id);
  const clashApi = clashForm.clashApi.trim();
  const clashSecret = clashForm.clashSecret.trim();
  if (!probeIds.length || (!clashApi && !clashSecret) || savingClash.value) return;
  if (clashApi && !clashApi.startsWith("http://") && !clashApi.startsWith("https://")) {
    ElMessage.warning("请输入有效的 Clash API 地址");
    return;
  }
  savingClash.value = true;
  clashResults.value = [];
  try {
    const { data } = await pushProbeConfig({
      probeIds,
      ...(clashApi && { clashApi }),
      ...(clashSecret && { clashSecret }),
    });
    clashResults.value = data?.results || [];
    notifyResults(data);
    if (data && data.okCount === data.total) {
      clashForm.clashApi = "";
      clashForm.clashSecret = "";
    }
    emit("refresh");
  } catch (err: any) {
    ElMessage.error(err?.message || "下发失败");
  } finally {
    savingClash.value = false;
  }
}
</script>

<template>
  <UiDrawer
    v-model="visible"
    title="用户 Agent 管理"
    size="min(680px, 100vw)"
    append-to-body
  >
    <div class="fleet-stack">
      <!-- Card 1: Fleet Version & Devices -->
      <section class="fleet-card">
        <header class="fleet-card-head">
          <div class="fleet-title-group">
            <h3>版本与设备</h3>
            <span v-if="latestVersion" class="fleet-pill mono">目标 v{{ latestVersion }}</span>
            <span class="fleet-pill is-ok mono">
              在线 {{ onlineProbes.length }}/{{ probes.length }}
            </span>
          </div>
          <div class="fleet-head-actions">
            <UiButton
              variant="ghost"
              size="sm"
              :icon="Refresh"
              :disabled="batchBusy"
              @click="emit('refresh')"
            >
              刷新
            </UiButton>
            <UiButton
              v-if="selectedIds.size > 0"
              variant="danger"
              size="sm"
              :disabled="batchBusy"
              @click="runBatchDelete"
            >
              卸载 ({{ selectedIds.size }})
            </UiButton>
            <UiButton
              v-if="updatableOnline.length"
              variant="primary"
              size="sm"
              :icon="Download"
              :loading="batchBusy"
              @click="runBatchUpgrade(updatableOnline)"
            >
              升级全部 ({{ updatableOnline.length }})
            </UiButton>
          </div>
        </header>

        <div v-if="probes.length" class="fleet-node-list">
          <article
            v-for="p in probes"
            :key="p.id"
            class="fleet-node-row"
            :class="{ 'is-selected': selectedIds.has(p.id) }"
          >
            <div class="fleet-node-left">
              <el-checkbox
                :model-value="selectedIds.has(p.id)"
                :aria-label="`选择设备 ${p.name}`"
                :disabled="savingRuntime || savingClash || migratingUrl"
                @change="toggleOne(p.id)"
              />
              <StatusDot :state="p.online ? 'ok' : 'idle'" />
              <div class="fleet-node-meta">
                <div class="fleet-node-title">
                  <strong>{{ p.name }}</strong>
                  <span v-if="p.region" class="fleet-mini-tag">{{ p.region }}</span>
                  <span v-if="p.isp" class="fleet-mini-tag">{{ p.isp }}</span>
                </div>
                <span class="mono">
                  {{ p.version ? `v${p.version}` : "未知" }}
                  <template v-if="p.updateAvailable">
                    → v{{ latestVersion }}
                  </template>
                  <template v-if="dispatchErrors[p.id] || p.upgradeReceipt">
                    · {{ dispatchErrors[p.id] || describeUpgrade(p.upgradeReceipt) }}
                  </template>
                </span>
              </div>
            </div>

            <div class="fleet-node-actions">
              <button
                v-if="p.online"
                type="button"
                class="fleet-pill-btn"
                :class="{ 'is-primary': p.updateAvailable }"
                :disabled="batchBusy || pendingUpgrade(p.upgradeReceipt)"
                @click="runBatchUpgrade([p])"
              >
                {{ p.updateAvailable ? "升级" : "重装" }}
              </button>
              <button
                type="button"
                class="fleet-icon-btn"
                title="重置令牌"
                @click="emit('reset-token', p)"
              >
                <el-icon><Key /></el-icon>
              </button>
              <button
                type="button"
                class="fleet-icon-btn is-danger"
                :title="p.online ? '无痕卸载' : '删除设备'"
                @click="handleSingleDelete(p)"
              >
                <el-icon><Delete /></el-icon>
              </button>
            </div>
          </article>
        </div>

        <div v-else class="fleet-empty">暂无已配置的用户 Agent 设备</div>
      </section>

      <!-- Card 2: Panel URL Migration -->
      <section class="fleet-card">
        <header class="fleet-card-head">
          <div class="fleet-title-group">
            <h3>面板地址迁移</h3>
            <span class="fleet-pill">{{ targetScopeLabel }}</span>
          </div>
        </header>

        <div class="fleet-url-row">
          <el-input
            v-model="migrateUrl"
            placeholder="https://new-panel.example.com"
            clearable
          />
          <UiButton
            variant="primary"
            size="sm"
            :loading="migratingUrl"
            :disabled="!targets.length"
            @click="handleMigrateURL"
          >
            一键下发 URL
          </UiButton>
        </div>

        <div v-if="urlResults.length" class="fleet-result-list">
          <div
            v-for="r in urlResults"
            :key="r.probeId"
            class="fleet-result-chip"
            :class="r.ok ? 'is-ok' : 'is-err'"
          >
            <strong>{{ r.probeName || `设备 #${r.probeId}` }}</strong>
            <span>{{ resultText(r) }}</span>
          </div>
        </div>
      </section>

      <!-- Card 3: Privacy & Runtime Parameters -->
      <section class="fleet-card">
        <header class="fleet-card-head">
          <div class="fleet-title-group">
            <h3>隐私与运行参数</h3>
            <span class="fleet-pill">{{ targetScopeLabel }}</span>
          </div>
          <UiButton
            variant="primary"
            size="sm"
            :loading="savingRuntime"
            :disabled="!targets.length || !Object.keys(patch).length"
            @click="handleSaveRuntime"
          >
            应用参数
          </UiButton>
        </header>

        <div class="fleet-settings">
          <label v-for="field in runtimeFields" :key="field.key" class="fleet-setting-row">
            <span>{{ field.label }}</span>
            <select v-model="runtimeForm[field.key]" class="fleet-select" :disabled="savingRuntime">
              <option :value="null">{{ unchanged(field.key) }}</option>
              <option :value="true">开启</option>
              <option :value="false">关闭</option>
            </select>
          </label>
          <label class="fleet-setting-row">
            <span>并发探测线程数</span>
            <select v-model="runtimeForm.concurrency" class="fleet-select" :disabled="savingRuntime">
              <option :value="null">
                {{ commonConcurrency === null && targets.length ? "保持原样（设备设置不同）" : commonConcurrency === null ? "保持原样" : `保持原样（当前 ${commonConcurrency}）` }}
              </option>
              <option v-for="n in 8" :key="n" :value="n">{{ n }}</option>
            </select>
          </label>
        </div>
        <div v-if="runtimeResults.length" class="fleet-result-list" aria-live="polite">
          <div v-for="r in runtimeResults" :key="r.probeId" class="fleet-result-chip" :class="r.ok ? 'is-ok' : 'is-err'">
            <strong>{{ r.probeName || `设备 #${r.probeId}` }}</strong>
            <span>{{ resultText(r) }}</span>
          </div>
        </div>
      </section>

      <!-- Card 4: Clash External Control -->
      <section class="fleet-card">
        <header class="fleet-card-head">
          <div class="fleet-title-group">
            <h3>Clash 外部控制</h3>
            <span class="fleet-pill">{{ targetScopeLabel }}</span>
          </div>
          <UiButton
            variant="ghost"
            size="sm"
            :loading="savingClash"
            :disabled="!targets.length || !(clashForm.clashApi.trim() || clashForm.clashSecret.trim())"
            @click="handleSaveClash"
          >
            下发设置
          </UiButton>
        </header>

        <div class="fleet-clash-grid">
          <el-input
            v-model="clashForm.clashApi"
            :disabled="savingClash"
            placeholder="API 地址（留空不变）"
            clearable
          />
          <el-input
            v-model="clashForm.clashSecret"
            :disabled="savingClash"
            type="password"
            show-password
            placeholder="API Secret（留空不变）"
            clearable
          />
        </div>
        <div v-if="clashResults.length" class="fleet-result-list" aria-live="polite">
          <div v-for="r in clashResults" :key="r.probeId" class="fleet-result-chip" :class="r.ok ? 'is-ok' : 'is-err'">
            <strong>{{ r.probeName || `设备 #${r.probeId}` }}</strong>
            <span>{{ resultText(r) }}</span>
          </div>
        </div>
      </section>
    </div>
  </UiDrawer>
</template>

<style scoped>
.fleet-stack {
  display: grid;
  gap: 20px;
  padding-bottom: 16px;
}

.fleet-card {
  display: grid;
  gap: 16px;
  padding: 20px 22px;
  border: 1px solid var(--c-line);
  border-radius: 20px;
  background: var(--c-surface);
}

.fleet-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.fleet-title-group {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.fleet-title-group h3 {
  margin: 0;
  font-size: 15px;
  font-weight: 600;
  letter-spacing: -0.01em;
  color: var(--c-ink);
}

.fleet-head-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.fleet-pill {
  padding: 2px 9px;
  border-radius: 999px;
  background: var(--c-surface-2);
  color: var(--c-muted);
  font-size: 11.5px;
  font-weight: 500;
}

.fleet-pill.is-ok {
  color: var(--c-ok);
}

.fleet-node-list {
  display: grid;
  gap: 10px;
}

.fleet-node-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border: 1px solid var(--c-line);
  border-radius: 14px;
  background: var(--c-surface-2);
  transition: border-color 160ms ease;
}

.fleet-node-row.is-selected {
  border-color: var(--c-ink);
}

.fleet-node-left {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}

.fleet-node-meta {
  display: grid;
  gap: 3px;
  min-width: 0;
  overflow-wrap: anywhere;
}

.fleet-node-title {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.fleet-node-title strong {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--c-ink);
}

.fleet-mini-tag {
  padding: 1px 7px;
  border-radius: 999px;
  background: var(--c-surface);
  color: var(--c-muted);
  font-size: 10.5px;
}

.fleet-node-meta > span {
  font-size: 11.5px;
  color: var(--c-muted);
}

.fleet-node-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.fleet-pill-btn {
  padding: 4px 10px;
  border: 1px solid var(--c-line);
  border-radius: 999px;
  background: var(--c-surface);
  color: var(--c-ink);
  font-size: 11.5px;
  cursor: pointer;
  transition: border-color 140ms ease, transform 140ms ease;
}

.fleet-pill-btn:hover:not(:disabled) {
  border-color: var(--c-ink);
}

.fleet-pill-btn:active:not(:disabled) {
  transform: scale(0.96);
}

.fleet-pill-btn.is-primary {
  background: var(--c-ink);
  border-color: var(--c-ink);
  color: var(--c-surface);
}

.fleet-pill-btn:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.fleet-icon-btn {
  display: grid;
  place-items: center;
  width: 28px;
  height: 28px;
  border: 1px solid var(--c-line);
  border-radius: 50%;
  background: var(--c-surface);
  color: var(--c-muted);
  cursor: pointer;
  transition: color 140ms ease, border-color 140ms ease, transform 140ms ease;
}

.fleet-icon-btn:hover {
  color: var(--c-ink);
  border-color: var(--c-ink);
}

.fleet-icon-btn:active {
  transform: scale(0.95);
}

.fleet-icon-btn.is-danger:hover {
  color: var(--c-bad);
  border-color: var(--c-bad);
}

.fleet-url-row {
  display: grid;
  grid-template-columns: 1fr auto;
  gap: 10px;
  align-items: center;
}

.fleet-result-list {
  display: grid;
  gap: 8px;
}

.fleet-result-chip {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 12px;
  border-radius: 12px;
  font-size: 12px;
  background: var(--c-surface-2);
}

.fleet-result-chip.is-ok span {
  color: var(--c-ok);
}

.fleet-result-chip.is-err span {
  color: var(--c-bad);
}

.fleet-settings {
  display: grid;
}

.fleet-setting-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 13px 2px;
  border-bottom: 1px solid var(--c-line);
  font-size: 13.5px;
  color: var(--c-ink);
}

.fleet-setting-row:first-child {
  padding-top: 4px;
}

.fleet-setting-row:last-child {
  padding-bottom: 2px;
  border-bottom: none;
}

.fleet-select {
  min-width: 0;
  max-width: 100%;
  min-height: 32px;
  padding: 3px 8px;
  border: 1px solid var(--c-line);
  border-radius: 6px;
  color: var(--c-ink);
  background: var(--c-surface);
}
.fleet-select:focus-visible {
  outline: 2px solid var(--c-focus);
  outline-offset: 2px;
}

.fleet-clash-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
}

.fleet-empty {
  padding: 28px 16px;
  text-align: center;
  font-size: 13px;
  color: var(--c-muted);
  border: 1px dashed var(--c-line);
  border-radius: 14px;
}

@media (max-width: 560px) {
  .fleet-setting-row {
    align-items: stretch;
    flex-direction: column;
    gap: 6px;
  }
  .fleet-url-row,
  .fleet-clash-grid {
    grid-template-columns: 1fr;
  }
}
</style>
