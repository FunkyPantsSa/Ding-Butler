<template>
  <section class="card analysis-settings" :aria-label="`${stream.name}分析设置`">
    <div class="heading">
      <div>
        <h3>分析设置</h3>
        <span class="muted">只调整分析服务收到的画面；原始拉流、直播和录像保持摄像头原始画质。</span>
      </div>
      <button class="btn mini-btn" :disabled="loading || saving" @click="refreshRuntime">
        {{ loading ? '读取中…' : '刷新运行参数' }}
      </button>
    </div>

    <div class="settings-row">
      <label class="field">
        <span>分析输入画质</span>
        <select v-model="resolution" class="input" :disabled="saving">
          <option value="original">原始分辨率（不缩放）</option>
          <option value="1080p">最高 1920 × 1080</option>
          <option value="720p">最高 1280 × 720</option>
          <option value="480p">最高 854 × 480</option>
          <option value="360p">最高 640 × 360</option>
        </select>
      </label>
      <label class="field fps-field">
        <span>送分析帧率</span>
        <span class="fps-input"><input v-model.number="fps" class="input" type="number" min="0" max="15" step="1" :disabled="saving" /> fps</span>
        <small class="muted">0 继承系统值；1–15 fps 可单独设置。</small>
      </label>
    </div>
    <div class="analysis-actions">
      <button class="btn btn-primary" :disabled="saving || !valid" @click="save">{{ saving ? '处理中…' : '保存分析设置' }}</button>
      <button class="btn" :disabled="saving || !stream.enabled" @click="toggleAnalysis">{{ stream.analysis_active ? '停止分析' : '启动分析' }}</button>
      <span v-if="stream.analysis_active" class="state ok">分析会话正在运行</span>
      <span v-else class="state">{{ stream.enabled ? '分析会话已停止' : '摄像头已停用，启用后可启动分析' }}</span>
    </div>
    <p v-if="message" class="success" role="status">{{ message }}</p>
    <p v-if="error" class="error" role="alert">{{ error }}</p>

    <div class="runtime-grid">
      <div><span>配置档位</span><strong>{{ runtime?.analysis_resolution || stream.analysis_resolution || 'original' }}</strong></div>
      <div><span>原始解码尺寸</span><strong>{{ dimensions(runtime?.frame_width, runtime?.frame_height) }}</strong></div>
      <div><span>实际送分析尺寸</span><strong>{{ dimensions(runtime?.analysis_width, runtime?.analysis_height) }}</strong></div>
      <div><span>实际采样 / 目标</span><strong>{{ runtime ? `${runtime.decode_fps.toFixed(2)} / ${runtime.target_fps} fps` : '等待分析会话' }}</strong></div>
      <div><span>推理速度</span><strong>{{ runtime ? `${runtime.inference_fps.toFixed(2)} fps` : '—' }}</strong></div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api, type AnalyzerSessionStatus, type StreamItem } from '../api/client'

const props = defineProps<{ stream: StreamItem }>()
const emit = defineEmits<{ changed: [] }>()
const resolution = ref(props.stream.analysis_resolution || 'original')
const fps = ref(props.stream.analysis_fps || 0)
const runtime = ref<AnalyzerSessionStatus>()
const loading = ref(false)
const saving = ref(false)
const message = ref('')
const error = ref('')
let alive = true
let runtimeSequence = 0
let runtimeController: AbortController | undefined
const valid = computed(() => ['original', '1080p', '720p', '480p', '360p'].includes(resolution.value)
  && Number.isInteger(fps.value) && fps.value >= 0 && fps.value <= 15)

function dimensions(width?: number, height?: number) {
  return width && height ? `${width} × ${height}` : '等待首帧'
}

async function refreshRuntime() {
  if (!alive) return
  runtimeController?.abort()
  const controller = new AbortController()
  runtimeController = controller
  const sequence = ++runtimeSequence
  const id = props.stream.id
  loading.value = true
  try {
    const result = await api.getAnalyzerStatus(controller.signal)
    if (alive && sequence === runtimeSequence && id === props.stream.id) runtime.value = result.sessions?.[id]
  } catch {
    if (alive && sequence === runtimeSequence) runtime.value = undefined
  } finally {
    if (alive && sequence === runtimeSequence) loading.value = false
  }
}

async function save() {
  if (!valid.value || saving.value) return
  saving.value = true; error.value = ''; message.value = ''
  try {
    await api.setAnalysisSettings(props.stream.id, { analysis_resolution: resolution.value, analysis_fps: fps.value })
    if (!alive) return
    message.value = props.stream.analysis_active
      ? '设置已保存，分析会话已重建。'
      : '设置已保存，启动分析后生效。'
    emit('changed')
    await refreshRuntime()
  } catch (e) {
    if (!alive) return
    error.value = e instanceof Error ? e.message : '分析设置保存失败'
    if ((e as { configurationSaved?: boolean })?.configurationSaved) emit('changed')
  } finally {
    if (alive) saving.value = false
  }
}

async function toggleAnalysis() {
  if (!props.stream.enabled || saving.value) return
  saving.value = true; error.value = ''; message.value = ''
  try {
    const active = !props.stream.analysis_active
    await api.setAnalysis(props.stream.id, active)
    if (!alive) return
    message.value = active ? '分析已启动。' : '分析已停止。'
    emit('changed')
    await refreshRuntime()
  } catch (e) {
    if (!alive) return
    error.value = e instanceof Error ? e.message : '分析状态更新失败'
  } finally {
    if (alive) saving.value = false
  }
}

watch(() => [props.stream.analysis_resolution, props.stream.analysis_fps] as const, ([nextResolution, nextFPS]) => {
  resolution.value = nextResolution || 'original'
  fps.value = nextFPS || 0
})
onMounted(refreshRuntime)
onBeforeUnmount(() => { alive = false; ++runtimeSequence; runtimeController?.abort() })
</script>

<style scoped>
.analysis-settings { min-width: 0; container: camera-analysis / inline-size; }
.heading, .analysis-actions { display:flex; align-items:center; justify-content:space-between; gap:12px; flex-wrap:wrap; }
.heading > div { flex:1 1 260px; min-width:0; }.heading h3 { margin:0 0 4px; font-size:15px; }.heading .muted, .state { font-size:12px; line-height:1.6; }
.settings-row { display:grid; grid-template-columns:minmax(0,2fr) minmax(0,1fr); gap:16px; margin-top:18px; max-width:660px; }
.field { display:flex; flex-direction:column; gap:6px; font-size:12px; min-width:0; }
.input { min-width:0; min-height:40px; padding:8px 10px; border:1px solid var(--border); border-radius:8px; background:var(--bg); font-size:13px; }
.field > .input { width:100%; }.fps-input { display:flex; align-items:center; gap:8px; }.fps-input .input { width:90px; }
.analysis-actions { justify-content:flex-start; margin-top:18px; gap:10px; }.analysis-actions > .state { margin-left:auto; }
.state { color:var(--muted); }.state.ok,.success { color:var(--ok); }.error { color:var(--danger); font-size:12px; }
.runtime-grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(min(100%,150px),1fr)); gap:10px; margin-top:18px; padding-top:16px; border-top:1px solid var(--border); }
.runtime-grid>div { display:flex; flex-direction:column; gap:5px; min-width:0; padding:10px 12px; border-radius:8px; background:var(--panel-alt); }.runtime-grid span { color:var(--muted); font-size:12px; }.runtime-grid strong { font-size:13px; overflow-wrap:anywhere; }
@container camera-analysis (max-width:560px) {
  .settings-row { grid-template-columns:minmax(0,1fr); gap:14px; }
  .input { min-height:44px; font-size:16px; }
  .analysis-actions > .state { flex-basis:100%; margin-left:0; }
  .runtime-grid { grid-template-columns:repeat(2,minmax(0,1fr)); }
}
@container camera-analysis (max-width:340px) {
  .analysis-actions { display:grid; grid-template-columns:minmax(0,1fr); }
  .runtime-grid>div { padding:9px 8px; }
  .runtime-grid strong { font-size:12px; }
}
</style>
