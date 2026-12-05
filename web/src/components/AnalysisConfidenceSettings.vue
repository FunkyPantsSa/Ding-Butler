<template>
  <section class="card confidence-card" aria-labelledby="analysis-confidence-title">
    <div class="confidence-heading">
      <div>
        <h3 id="analysis-confidence-title">检测置信度</h3>
        <p class="muted">统一控制所有摄像头的检测筛选强度。</p>
      </div>
      <span v-if="loaded" class="badge badge-low">已保存 {{ formatPercent(effectiveThreshold! * 100) }}%</span>
    </div>

    <form class="confidence-form" @submit.prevent="saveThreshold">
      <label for="analysis-confidence-value">全局检测置信度阈值</label>
      <div class="confidence-controls">
        <input id="analysis-confidence-range" v-model.number="draftPercent" type="range" min="0" max="100" step="0.1" aria-label="检测置信度滑块" aria-describedby="confidence-explanation" :disabled="!loaded || saving" @input="clearFeedback" />
        <div class="confidence-number">
          <input id="analysis-confidence-value" v-model.number="draftPercent" class="input" type="number" min="0" max="100" step="0.1" required :disabled="!loaded || saving" aria-describedby="confidence-explanation" @input="clearFeedback" />
          <span>%</span>
        </div>
      </div>
      <div class="confidence-scale muted"><span>更敏感 · 可能增加误报</span><span>更严格 · 可能漏掉目标</span></div>
      <p id="confidence-explanation" class="muted confidence-help">例如设为 70%，置信度 65% 的检测会被过滤。低于阈值的检测不显示检测框，也不触发新告警；达到阈值后仍须满足告警规则。模型分数不代表事件发生的概率。</p>
      <div class="confidence-actions">
        <button class="btn btn-primary" type="submit" :disabled="!loaded || !validDraft || !dirty || saving">{{ saving ? '保存中…' : '保存置信度' }}</button>
        <button v-if="loaded && dirty" class="btn" type="button" :disabled="saving" @click="resetDraft">恢复已保存值</button>
        <button v-if="!loaded" class="btn" type="button" :disabled="loading" @click="loadThreshold">{{ loading ? '加载中…' : '重新加载配置' }}</button>
        <span v-if="loaded && dirty && !saving" class="muted draft-notice">尚未保存</span>
      </div>
      <p v-if="saved" class="confidence-success" role="status">已保存为 {{ formatPercent(effectiveThreshold! * 100) }}%，并请求重载分析会话。可在本页查看分析恢复状态。</p>
      <p v-if="loadError || saveError" class="confidence-error" role="alert">{{ loadError || saveError }}</p>
      <p class="muted confidence-help">分析服务离线时也可保存；服务恢复后的分析将使用已保存配置。</p>
    </form>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { api } from '../api/client'

const emit = defineEmits<{ updated: [threshold: number] }>()
const effectiveThreshold = ref<number | null>(null)
const draftPercent = ref<number | string>(50)
const loaded = ref(false)
const loading = ref(false)
const saving = ref(false)
const saved = ref(false)
const loadError = ref('')
const saveError = ref('')
let alive = true
let sequence = 0

const validDraft = computed(() => draftPercent.value !== '' && Number.isFinite(Number(draftPercent.value)) && Number(draftPercent.value) >= 0 && Number(draftPercent.value) <= 100)
const dirty = computed(() => loaded.value && Number(draftPercent.value) / 100 !== effectiveThreshold.value)

function thresholdOf(settings: unknown): number {
  const threshold = (settings as { confidence_threshold?: unknown })?.confidence_threshold
  if (typeof threshold !== 'number' || !Number.isFinite(threshold) || threshold < 0 || threshold > 1) throw new Error('配置未返回有效的置信度阈值，请重新加载。')
  return threshold
}
function formatPercent(percent: number) { return Number(percent.toFixed(4)).toString() }
function messageOf(cause: unknown, fallback: string) {
  const message = cause instanceof Error ? cause.message : String(cause || '')
  try { const parsed = JSON.parse(message); return typeof parsed.error === 'string' ? parsed.error : message || fallback } catch { return message || fallback }
}
function clearFeedback() { saved.value = false; saveError.value = '' }
function resetDraft() {
  if (!loaded.value || saving.value) return
  draftPercent.value = Number(formatPercent(effectiveThreshold.value! * 100))
  clearFeedback()
}

async function loadThreshold() {
  if (loading.value || saving.value) return
  const request = ++sequence
  loading.value = true
  loadError.value = ''
  try {
    const settings = await api.getSettings()
    if (!alive || request !== sequence) return
    effectiveThreshold.value = thresholdOf(settings)
    loaded.value = true
    resetDraft()
    emit('updated', effectiveThreshold.value)
  } catch (cause) {
    if (alive && request === sequence) loadError.value = messageOf(cause, '置信度配置加载失败，请重试。')
  } finally {
    if (alive && request === sequence) loading.value = false
  }
}

async function saveThreshold() {
  if (!loaded.value || saving.value || !dirty.value) return
  clearFeedback()
  if (!validDraft.value) { saveError.value = '置信度阈值必须是 0 到 100 之间的数字。'; return }
  const threshold = Number(draftPercent.value) / 100
  const request = ++sequence
  saving.value = true
  try {
    // This endpoint replaces the complete settings object; fetch current values
    // so changing confidence keeps notification channels and detector settings.
    const current = await api.getSettings()
    if (!alive || request !== sequence) return
    if (!current || typeof current !== 'object' || Array.isArray(current)) throw new Error('无法读取当前配置，尚未保存置信度。')
    const response = await api.putSettings({ ...current, confidence_threshold: threshold })
    if (!alive || request !== sequence) return
    if (response?.ok !== true) throw new Error('服务未确认保存成功，请重新加载配置核对。')
    const confirmed = thresholdOf(response.settings)
    effectiveThreshold.value = confirmed
    draftPercent.value = Number(formatPercent(confirmed * 100))
    saved.value = true
    emit('updated', confirmed)
  } catch (cause) {
    if (alive && request === sequence) saveError.value = messageOf(cause, '置信度保存失败，请重试。')
  } finally {
    if (alive && request === sequence) saving.value = false
  }
}

onMounted(() => { void loadThreshold() })
onBeforeUnmount(() => { alive = false; ++sequence })
</script>

<style scoped>
.confidence-heading, .confidence-controls, .confidence-number, .confidence-scale, .confidence-actions { display: flex; align-items: center; gap: 12px; }
.confidence-heading { justify-content: space-between; flex-wrap: wrap; }
.confidence-heading h3 { margin: 0 0 4px; font-size: 17px; }
.confidence-heading p { margin: 0; font-size: 12px; }
.confidence-form { margin-top: 18px; display: grid; gap: 10px; }
.confidence-form > label { font-size: 13px; font-weight: 600; }
.confidence-controls input[type=range] { flex: 1; min-width: 0; accent-color: var(--accent); cursor: pointer; }
.confidence-number { gap: 7px; font-size: 13px; }
.confidence-number input { width: 90px; padding: 7px 10px; border: 1px solid var(--border); border-radius: 8px; background: var(--bg); text-align: center; }
.confidence-scale { justify-content: space-between; font-size: 11px; }
.confidence-help { margin: 0; font-size: 12px; line-height: 1.7; }
.confidence-actions { flex-wrap: wrap; }
.draft-notice { font-size: 12px; }
.confidence-success, .confidence-error { margin: 0; font-size: 12px; line-height: 1.7; overflow-wrap: anywhere; }
.confidence-success { color: var(--ok, #21a179); }
.confidence-error { color: #c34343; }
</style>
