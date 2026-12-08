<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from "vue";
import QrcodeVue from "qrcode.vue";
import {
  checkImportDiagnostic,
  startImportDiagnostic,
  type ImportDiagnostic,
  type ImportStatus,
} from "@/api/subcription/importDiagnostic";
import { UiButton } from "@/ui";
import SecretLink from "@/views/subcription/subs/SecretLink.vue";

const props = defineProps<{
  subscriptionId: number;
  client: string;
  link: string;
}>();
const emit = defineEmits<{ activeChange: [active: boolean] }>();
const result = ref<ImportDiagnostic>();
const starting = ref(false);
const stopping = ref(false);
const showQR = ref(false);
const error = ref("");
const finished = ref("");
let pending: AbortController | undefined;
let poll: number | undefined;

const labels: Record<ImportStatus, string> = {
  waiting: "还没看到这条链接的有效拉取请求",
  served: "面板已返回订阅配置",
  served_fallback: "面板已返回上一次可用的配置",
  incompatible: "面板没有可下发给此客户端的节点",
  failed: "面板收到了请求，但没有成功返回配置",
  unavailable: "诊断已结束或已过期",
};

const diagnosticLink = computed(() => {
  if (!result.value?.id) return "";
  try {
    const url = new URL(props.link);
    if (!/^https?:$/.test(url.protocol) || url.pathname !== "/c/") return "";
    url.searchParams.set("import_check", result.value.id);
    return url.href;
  } catch {
    return "";
  }
});

function cancelPending() {
  if (poll !== undefined) window.clearTimeout(poll);
  poll = undefined;
  pending?.abort();
  pending = undefined;
}

function finish(message: string) {
  result.value = undefined;
  showQR.value = false;
  finished.value = message;
  emit("activeChange", false);
}

function scheduleCheck() {
  if (poll !== undefined) window.clearTimeout(poll);
  poll = window.setTimeout(() => void refresh(), 3000);
}

async function start() {
  if (starting.value) return;
  cancelPending();
  starting.value = true;
  error.value = "";
  finished.value = "";
  const controller = new AbortController();
  pending = controller;
  try {
    const { data } = await startImportDiagnostic(props.subscriptionId, props.client, controller.signal);
    if (controller.signal.aborted) return;
    result.value = data;
    emit("activeChange", true);
    scheduleCheck();
  } catch {
    if (!controller.signal.aborted) error.value = "没能开始诊断，请重试。";
  } finally {
    if (!controller.signal.aborted) starting.value = false;
  }
}

async function refresh(stop = false) {
  const active = result.value;
  if (!active) return;
  if (!stop && Date.parse(active.expiresAt) <= Date.now()) {
    cancelPending();
    finish(active.status === "waiting" ? "诊断已过期，未看到有效的拉取请求。" : `诊断已过期。最后状态：${labels[active.status]}。`);
    return;
  }
  cancelPending();
  error.value = "";
  stopping.value = stop;
  const controller = new AbortController();
  pending = controller;
  try {
    const { data } = await checkImportDiagnostic(props.subscriptionId, active.id, controller.signal, stop ? "delete" : "get");
    if (controller.signal.aborted) return;
    if (stop || !data.id || data.status === "unavailable") {
      finish(stop ? "已结束诊断。" : labels.unavailable);
    } else {
      result.value = data;
      scheduleCheck();
    }
  } catch {
    if (!controller.signal.aborted) error.value = stop ? "暂时无法结束，诊断会自动过期。" : "暂时无法读取结果。";
  } finally {
    if (!controller.signal.aborted) stopping.value = false;
  }
}

onBeforeUnmount(cancelPending);
</script>

<template>
  <section class="check" aria-label="手机导入诊断">
    <template v-if="!result">
      <UiButton :loading="starting" @click="start">手机导入没反应？</UiButton>
      <p v-if="!finished && !error" class="hint">开启 5 分钟诊断，查看手机有没有向面板拉取配置。</p>
    </template>
    <template v-else>
      <p role="status" class="check-result">{{ labels[result.status] }}</p>
      <p class="hint">把下方排查链接粘贴到订阅客户端，或在客户端里扫码。请勿用浏览器直接打开。诊断只说明面板有没有返回配置，不代表客户端已导入。</p>
      <SecretLink v-if="diagnosticLink" :value="diagnosticLink" label="排查链接" />
      <div class="actions">
        <UiButton v-if="diagnosticLink" :aria-expanded="showQR" @click="showQR = !showQR">{{ showQR ? "隐藏二维码" : "显示二维码" }}</UiButton>
        <UiButton v-if="error" @click="refresh()">重查状态</UiButton>
        <UiButton :loading="stopping" @click="refresh(true)">结束诊断</UiButton>
      </div>
      <QrcodeVue v-if="showQR && diagnosticLink" class="check-qr" :value="diagnosticLink" :size="168" level="M" aria-label="排查链接二维码" />
      <p class="hint">面板诊断不保存手机 IP 或订阅密钥。诊断结束后链接仍是普通订阅链接，请妥善保管。</p>
    </template>
    <p v-if="error" class="hint" role="alert">{{ error }}</p>
    <p v-else-if="finished" class="hint" role="status">{{ finished }}</p>
  </section>
</template>

<style scoped>
.check {
  display: grid;
  gap: 8px;
  min-width: 0;
  justify-items: start;
  padding-block: 8px;
}
.check > .secret-link { width: 100%; }
.hint { color: var(--c-muted); font-size: 13px; }
.check-result { font-weight: 600; }
.actions { display: flex; flex-wrap: wrap; gap: 8px; }
.check-qr { box-sizing: content-box; padding: 8px; background: #fff; border-radius: var(--radius-control); }
</style>
