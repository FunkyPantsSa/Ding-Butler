<template>
  <div class="analysis-page">
    <header class="page-heading">
      <div>
        <h2>分析服务</h2>
        <p class="muted">查看 Analyzer 服务、逐路解码与推理状态、模型加载情况和实时处理性能。</p>
      </div>
      <div class="heading-actions">
        <span v-if="lastUpdated" class="muted update-time">更新于 {{ formatTime(lastUpdated) }}</span>
        <button class="btn" :disabled="loading" @click="load(true)">{{ loading ? '刷新中…' : '刷新状态' }}</button>
      </div>
    </header>

    <div v-if="error" class="message error" role="alert">{{ error }}</div>

    <section class="service-banner" :class="serviceStateClass">
      <span class="service-indicator" aria-hidden="true"></span>
      <div class="service-copy">
        <strong>{{ serviceTitle }}</strong>
        <span>{{ serviceSubtitle }}</span>
      </div>
      <div v-if="status" class="service-meta">
        <span>实例 <code>{{ status.instance_id || '—' }}</code></span>
        <span>运行 {{ formatDuration(status.uptime_sec) }}</span>
        <span>Redis {{ status.redis_ok ? '已连接' : '未连接' }}</span>
      </div>
    </section>

    <div v-if="!status && loading" class="card loading-card muted">正在连接分析服务并读取运行指标…</div>
    <div v-else-if="!status && !loading" class="card empty-card">
      <strong>暂时无法读取 Analyzer 状态</strong>
      <p class="muted">检查 Analyzer 服务与 BFF_ANALYZER_HTTP 配置后重试。</p>
      <button class="btn btn-primary" @click="load(true)">重新连接</button>
    </div>

    <template v-if="status">
      <section class="summary-grid" aria-label="分析服务汇总">
        <article class="summary-card">
          <span class="summary-label">活动会话</span>
          <strong>{{ sessions.length }}<small> / {{ streams.length }} 路</small></strong>
          <span class="summary-foot">{{ stalledCount ? `${stalledCount} 路解码可能卡顿` : '会话连接状态' }}</span>
        </article>
        <article class="summary-card">
          <span class="summary-label">总解码速度</span>
          <strong>{{ formatRate(totalDecodeFps) }}<small> fps</small></strong>
          <span class="summary-foot">各路当前分析输入速度之和</span>
        </article>
        <article class="summary-card">
          <span class="summary-label">总推理速度</span>
          <strong>{{ formatRate(totalInferenceFps) }}<small> fps</small></strong>
          <span class="summary-foot">已完成检测帧速率之和</span>
        </article>
        <article class="summary-card">
          <span class="summary-label">累计处理</span>
          <strong>{{ formatCount(totalFrames) }}</strong>
          <span class="summary-foot">检测事件 {{ formatCount(totalEvents) }} 条 · 丢帧 {{ formatCount(totalDropped) }}</span>
        </article>
      </section>

      <section class="section-block">
        <div class="section-heading">
          <div>
            <h3>摄像头分析会话</h3>
            <p class="muted">指标由 Analyzer 按摄像头实时采样；流地址、凭据等敏感连接信息不会展示。</p>
          </div>
          <span class="badge" :class="stalledCount ? 'badge-high' : 'badge-ok'">{{ stalledCount ? '需要关注' : '运行平稳' }}</span>
        </div>

        <div v-if="!streams.length" class="card empty-card muted">还没有配置摄像头。添加摄像头后，这里会显示对应分析会话。</div>
        <div v-else class="session-grid">
          <article v-for="stream in streams" :key="stream.id" class="session-card">
            <header class="session-header">
              <div class="stream-title">
                <span class="camera-dot" :class="streamStatus(stream.id).tone"></span>
                <div>
                  <h4>{{ stream.name }}</h4>
                  <span class="muted stream-id">{{ stream.id }}</span>
                </div>
              </div>
              <span class="badge" :class="streamStatus(stream.id).badge">{{ streamStatus(stream.id).label }}</span>
            </header>

            <template v-if="session(stream.id)">
              <div v-if="session(stream.id)!.synthetic_fallback" class="inline-warning" role="status">当前输入已降级为合成测试画面，尚未取得真实摄像头帧。</div>
              <div v-if="session(stream.id)!.degraded" class="inline-warning" role="status">已启用的检测器缺少模型，相关识别能力不可用。</div>

              <div class="performance-row">
                <div class="performance-card">
                  <span>解码帧率</span>
                  <strong>{{ formatRate(session(stream.id)!.decode_fps) }} <small>fps</small></strong>
                  <span class="muted">目标 {{ session(stream.id)!.target_fps || configuredFps }} fps</span>
                  <div class="meter"><i :style="{ width: ratePercent(session(stream.id)!.decode_fps, session(stream.id)!.target_fps || configuredFps) + '%' }"></i></div>
                </div>
                <div class="performance-card">
                  <span>推理速度</span>
                  <strong>{{ formatRate(session(stream.id)!.inference_fps) }} <small>fps</small></strong>
                  <span class="muted">单帧耗时 {{ formatMs(session(stream.id)!.infer_latency_ms) }}</span>
                  <div class="meter infer-meter"><i :style="{ width: ratePercent(session(stream.id)!.inference_fps, session(stream.id)!.target_fps || configuredFps) + '%' }"></i></div>
                </div>
              </div>

              <details class="session-diagnostics">
                <summary>输入参数与累计统计</summary>
              <dl class="detail-grid">
                <div><dt>输入分辨率</dt><dd>{{ resolution(session(stream.id)!) }}</dd></div>
                <div><dt>源标称帧率</dt><dd>{{ session(stream.id)!.input_fps > 0 ? `${formatRate(session(stream.id)!.input_fps)} fps` : '未提供' }}</dd></div>
                <div><dt>视频编码</dt><dd>{{ session(stream.id)!.input_codec || '未提供' }}</dd></div>
                <div><dt>解码后端</dt><dd>{{ session(stream.id)!.decoder_backend || '尚未协商' }}</dd></div>
                <div><dt>输入类型</dt><dd>{{ sourceLabel(session(stream.id)!) }}</dd></div>
                <div><dt>最后一帧</dt><dd>{{ frameAge(session(stream.id)!) }}</dd></div>
                <div><dt>推理队列</dt><dd>{{ session(stream.id)!.queue_depth }} / {{ session(stream.id)!.queue_capacity || 3 }} 帧</dd></div>
                <div><dt>累计丢帧</dt><dd>{{ formatCount(session(stream.id)!.frames_dropped) }}</dd></div>
                <div><dt>处理帧（会话启动以来）</dt><dd>{{ formatCount(session(stream.id)!.frames_processed) }}</dd></div>
                <div><dt>检测事件</dt><dd>{{ formatCount(session(stream.id)!.events_emitted) }}</dd></div>
                <div><dt>最近检测</dt><dd>{{ session(stream.id)!.last_detection_at ? formatTime(session(stream.id)!.last_detection_at! * 1000) : '暂无事件' }}</dd></div>
                <div><dt>音频分析</dt><dd>{{ session(stream.id)!.audio_listener_active ? '监听中' : '未启动 / 不可用' }}</dd></div>
              </dl>
              </details>

              <div class="model-block">
                <div class="model-heading"><span>模型版本</span><code>{{ session(stream.id)!.model_version || '未知' }}</code></div>
                <div v-if="session(stream.id)!.model_backends" class="tag-row">
                  <span class="tag-label">推理后端</span>
                  <span v-for="(backend, model) in session(stream.id)!.model_backends" :key="model" class="detector-tag">{{ detectorLabel(String(model)) }} · {{ backendLabel(backend) }}</span>
                  <span v-if="!Object.keys(session(stream.id)!.model_backends!).length" class="muted">没有运行中的模型</span>
                </div>
                <div class="tag-row">
                  <span class="tag-label">已加载</span>
                  <span v-for="detector in session(stream.id)!.loaded_detectors || []" :key="'loaded-' + detector" class="detector-tag loaded">{{ detectorLabel(detector) }}</span>
                  <span v-if="!session(stream.id)!.loaded_detectors?.length" class="muted">暂无已加载检测器</span>
                </div>
                <div class="tag-row">
                  <span class="tag-label">已启用</span>
                  <span v-for="detector in session(stream.id)!.enabled_detectors || []" :key="'enabled-' + detector" class="detector-tag">{{ detectorLabel(detector) }}</span>
                  <span v-if="!session(stream.id)!.enabled_detectors?.length" class="muted">未配置检测器</span>
                </div>
              </div>
            </template>

            <div v-else class="inactive-session">
              <p>{{ stream.enabled ? '当前没有活动分析会话' : '摄像头已停用' }}</p>
              <span class="muted">{{ stream.enabled ? '请在主页启动分析，或检查 Analyzer 连接状态。' : '启用摄像头后即可开始解码和分析。' }}</span>
            </div>
          </article>
        </div>
      </section>

      <section class="environment-grid">
        <article class="card environment-card">
          <div class="section-heading"><h3>运行环境</h3><RouterLink to="/models" class="text-link">模型管理 →</RouterLink></div>
          <dl class="detail-grid compact-grid">
            <div><dt>服务实例</dt><dd>{{ status.instance_id || '—' }}</dd></div>
            <div><dt>服务运行时间</dt><dd>{{ formatDuration(status.uptime_sec) }}</dd></div>
            <div><dt>检测队列 Redis</dt><dd>{{ status.redis_ok ? '连接正常' : '连接异常' }}</dd></div>
            <div><dt>模型执行后端</dt><dd>{{ providers.length ? providers.join(' · ') : '请前往模型管理查看' }}</dd></div>
          </dl>
        </article>
        <article class="card environment-card">
          <div class="section-heading"><h3>当前分析配置</h3><RouterLink to="#analysis-runtime" class="text-link">检测器与帧率设置 ↓</RouterLink></div>
          <dl class="detail-grid compact-grid">
            <div><dt>目标分析帧率</dt><dd>{{ configuredFps }} fps</dd></div>
            <div><dt>全局置信度阈值</dt><dd>{{ Math.round(confidenceThreshold * 100) }}%</dd></div>
            <div class="full-row"><dt>启用的检测器</dt><dd>{{ configuredDetectors.length ? configuredDetectors.map(detectorLabel).join(' · ') : '未启用检测器' }}</dd></div>
          </dl>
        </article>
      </section>
      <p class="muted footnote">“解码后端”指 OpenCV 实际协商的输入后端，不代表硬件解码状态。源分辨率、编码和帧率取决于摄像头是否提供有效元数据；显示“未提供”时不影响实际帧处理。</p>
    </template>

    <section id="analysis-runtime" class="card runtime-card" aria-labelledby="analysis-runtime-title">
      <div class="section-heading">
        <div>
          <h3 id="analysis-runtime-title">检测器与默认帧率</h3>
          <p class="muted">摄像头可以在设备管理中覆盖默认帧率。保存后会请求重载分析会话。</p>
        </div>
        <RouterLink to="/models" class="text-link">管理模型 →</RouterLink>
      </div>
      <form v-if="runtimeLoaded" class="runtime-form" @submit.prevent="saveRuntime">
        <fieldset :disabled="runtimeSaving">
          <legend>启用的检测器</legend>
          <div class="runtime-options">
            <label v-for="detector in defaultDetectors" :key="detector">
              <input v-model="draftDetectors" type="checkbox" :value="detector" @change="runtimeSaved = false" />
              {{ detectorLabel(detector) }}
            </label>
          </div>
          <label class="runtime-fps" for="analysis-fps">
            默认分析帧率
            <input id="analysis-fps" v-model.number="draftFps" class="input" type="number" min="1" max="15" step="1" required @input="runtimeSaved = false" />
            fps
          </label>
        </fieldset>
        <div class="runtime-actions">
          <button class="btn btn-primary" type="submit" :disabled="runtimeSaving || !runtimeDirty || !validRuntimeFps">{{ runtimeSaving ? '保存中…' : '保存分析设置' }}</button>
          <span v-if="runtimeSaved" class="badge badge-ok" role="status">分析设置已保存</span>
        </div>
      </form>
      <p v-else class="muted runtime-notice" role="status">{{ runtimeLoadError ? '暂时无法读取分析设置，页面会继续尝试。' : '正在读取分析设置…' }}</p>
      <p v-if="runtimeSaveError" class="message error" role="alert">{{ runtimeSaveError }}</p>
    </section>

    <AnalysisConfidenceSettings @updated="confidenceThreshold = $event" />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import AnalysisConfidenceSettings from '../components/AnalysisConfidenceSettings.vue'
import { api, type AnalyzerRuntimeStatus, type AnalyzerSessionStatus, type NotificationSettings, type StreamItem } from '../api/client'

const route = useRoute()
const status = ref<AnalyzerRuntimeStatus | null>(null)
const streams = ref<StreamItem[]>([])
const providers = ref<string[]>([])
const configuredFps = ref(5)
const confidenceThreshold = ref(0.5)
const configuredDetectors = ref<string[]>([])
const defaultDetectors = ['person', 'pet', 'pose', 'fire', 'smoke', 'audio', 'stgcn']
const draftDetectors = ref<string[]>([])
const draftFps = ref<number | string>(5)
const runtimeLoaded = ref(false)
const runtimeLoadError = ref(false)
const runtimeSaving = ref(false)
const runtimeSaved = ref(false)
const runtimeSaveError = ref('')
const validRuntimeFps = computed(() => typeof draftFps.value === 'number' && Number.isInteger(draftFps.value) && draftFps.value >= 1 && draftFps.value <= 15)
const detectorDraftChanged = computed(() => draftDetectors.value.length !== configuredDetectors.value.length
  || draftDetectors.value.some(detector => !configuredDetectors.value.includes(detector)))
const runtimeDirty = computed(() => runtimeLoaded.value && (draftFps.value !== configuredFps.value || detectorDraftChanged.value))
const loading = ref(false)
const error = ref('')
const lastUpdated = ref(0)
let disposed = false
let pollTimer: ReturnType<typeof setTimeout> | undefined
let controller: AbortController | undefined
let sequence = 0

const sessions = computed(() => Object.values(status.value?.sessions || {}))
const stalledCount = computed(() => sessions.value.filter(item => item.status === 'stalled').length)
const totalDecodeFps = computed(() => sessions.value.reduce((sum, item) => sum + finite(item.decode_fps), 0))
const totalInferenceFps = computed(() => sessions.value.reduce((sum, item) => sum + finite(item.inference_fps), 0))
const totalFrames = computed(() => sessions.value.reduce((sum, item) => sum + finite(item.frames_processed), 0))
const totalDropped = computed(() => sessions.value.reduce((sum, item) => sum + finite(item.frames_dropped), 0))
const totalEvents = computed(() => sessions.value.reduce((sum, item) => sum + finite(item.events_emitted), 0))
const serviceTitle = computed(() => !status.value ? 'Analyzer 未连接' : status.value.status === 'ok' ? 'Analyzer 服务在线' : `Analyzer 状态：${status.value.status}`)
const serviceSubtitle = computed(() => !status.value
  ? '未收到 Analyzer 健康状态'
  : status.value.degraded
    ? '服务可连接，但至少一个会话处于降级状态'
    : `${sessions.value.length} 个分析会话 · 服务健康检查正常`)
const serviceStateClass = computed(() => !status.value ? 'service-down' : status.value.degraded || stalledCount.value ? 'service-warn' : 'service-ok')

function finite(value: unknown) { const n = Number(value); return Number.isFinite(n) ? n : 0 }
function session(id: string): AnalyzerSessionStatus | undefined { return status.value?.sessions?.[id] }
function streamStatus(id: string) {
  const stream = streams.value.find(item => item.id === id)
  const current = session(id)
  if (!stream?.enabled) return { tone: 'muted-dot', badge: 'badge-low', label: '已停用' }
  if (!current) return { tone: 'muted-dot', badge: 'badge-medium', label: '未运行' }
  if (current.enabled_detectors?.length === 0) return { tone: 'muted-dot', badge: 'badge-low', label: '检测器已停用' }
  if (current.enabled_detectors?.every(detector => detector === 'audio') && current.audio_source_available) {
    return { tone: 'ok-dot', badge: 'badge-ok', label: '音频分析中' }
  }
  if (current.status === 'stalled' || !current.has_frame) return { tone: 'warn-dot', badge: 'badge-high', label: current.status === 'stalled' ? '解码卡顿' : '等待首帧' }
  if (current.degraded || current.synthetic_fallback) return { tone: 'warn-dot', badge: 'badge-medium', label: '降级运行' }
  return { tone: 'ok-dot', badge: 'badge-ok', label: '运行中' }
}
function formatRate(value: unknown) { return finite(value).toFixed(1) }
function formatMs(value: unknown) { const ms = finite(value); return ms > 0 ? `${ms.toFixed(1)} ms` : '等待数据' }
function formatCount(value: unknown) { return Math.round(finite(value)).toLocaleString() }
function formatTime(value: number) { return new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }).format(value) }
function formatDuration(value: unknown) {
  let seconds = Math.max(0, Math.floor(finite(value)))
  const days = Math.floor(seconds / 86400); seconds %= 86400
  const hours = Math.floor(seconds / 3600); seconds %= 3600
  const minutes = Math.floor(seconds / 60); seconds %= 60
  return [days ? `${days}天` : '', hours ? `${hours}小时` : '', minutes ? `${minutes}分` : '', `${seconds}秒`].filter(Boolean).join(' ')
}
function resolution(item: AnalyzerSessionStatus) { return item.frame_width > 0 && item.frame_height > 0 ? `${item.frame_width} × ${item.frame_height}` : item.has_frame ? '读取中…' : '等待首帧' }
function frameAge(item: AnalyzerSessionStatus) {
  if (!item.has_frame || item.last_frame_age_sec === null || item.last_frame_age_sec === undefined) return '未收到视频帧'
  const age = finite(item.last_frame_age_sec)
  return age < 1 ? '刚刚' : `${age.toFixed(1)} 秒前`
}
function ratePercent(value: unknown, target: unknown) { return Math.min(100, Math.max(0, finite(target) ? finite(value) / finite(target) * 100 : 0)) }
function sourceLabel(item: AnalyzerSessionStatus) {
  if (item.synthetic_fallback) return '合成测试画面（源连接失败）'
  if (item.source_kind === 'rtsp') return 'RTSP 摄像头'
  if (item.source_kind === 'http') return 'HTTP 视频源'
  if (item.source_kind === 'mock') return '模拟视频源'
  if (item.source_kind === 'file_or_local') return '本地文件 / 其他输入'
  return item.source_kind || '未知'
}
function detectorLabel(value: string) {
  const names: Record<string, string> = { person: '人员', pet: '宠物', person_pet: '人员与宠物', pose: '姿态', fire: '明火', smoke: '烟雾', audio: '音频', stgcn: '摔倒模型', fire_smoke: '火焰/烟雾模型', synthetic_mock: '模拟检测' }
  return names[value] || value
}
function backendLabel(value: string) {
  if (value.startsWith('OpenVINO GPU')) return 'Intel 核显 GPU'
  if (value === 'CPUExecutionProvider') return 'CPU'
  return value.replace(/ExecutionProvider/g, '')
}
function messageOf(cause: unknown, fallback: string) {
  const message = cause instanceof Error ? cause.message : String(cause || '')
  try { const parsed = JSON.parse(message); return typeof parsed.error === 'string' ? parsed.error : message || fallback } catch { return message || fallback }
}
function schedulePoll() { clearTimeout(pollTimer); if (!disposed) pollTimer = setTimeout(() => load(false, true), 2500) }

function applyRuntimeSettings(settings: NotificationSettings, resetDraft = false) {
  const syncFpsDraft = resetDraft || !runtimeLoaded.value || draftFps.value === configuredFps.value
  const syncDetectorDraft = resetDraft || !runtimeLoaded.value || !detectorDraftChanged.value
  const fps = Number(settings.analysis_fps)
  configuredFps.value = Number.isFinite(fps) && fps > 0 ? Math.min(15, Math.max(1, Math.trunc(fps))) : 5
  configuredDetectors.value = Array.isArray(settings.enabled_detectors) ? [...settings.enabled_detectors] : [...defaultDetectors]
  if (syncFpsDraft) draftFps.value = configuredFps.value
  if (syncDetectorDraft) draftDetectors.value = [...configuredDetectors.value]
  runtimeLoaded.value = true
  runtimeLoadError.value = false
}

async function saveRuntime() {
  if (!runtimeDirty.value || !validRuntimeFps.value || runtimeSaving.value) return
  runtimeSaving.value = true
  runtimeSaved.value = false
  runtimeSaveError.value = ''
  try {
    const response = await api.updateNotificationSettings({
      ...(draftFps.value !== configuredFps.value ? { analysis_fps: Number(draftFps.value) } : {}),
      ...(detectorDraftChanged.value ? { enabled_detectors: draftDetectors.value } : {}),
    })
    if (disposed) return
    if (!response.ok || !response.settings) throw new Error('服务未确认保存结果，请重试。')
    applyRuntimeSettings(response.settings, true)
    runtimeSaved.value = true
    void load(false, true)
  } catch (cause) {
    if (!disposed) runtimeSaveError.value = messageOf(cause, '分析设置保存失败，请重试。')
  } finally {
    runtimeSaving.value = false
  }
}

async function load(showBusy = true, silent = false) {
  if (disposed) return
  clearTimeout(pollTimer)
  controller?.abort()
  const currentController = new AbortController()
  controller = currentController
  const currentSequence = ++sequence
  if (showBusy && !silent) loading.value = true
  const statusPromise = api.getAnalyzerStatus(currentController.signal)
  try {
    const responses = await Promise.allSettled([
      statusPromise,
      api.getStreams(),
      api.getSettings(),
    ])
    if (disposed || currentSequence !== sequence) return
    const statusResult = responses[0]
    if (statusResult.status === 'fulfilled') {
      status.value = statusResult.value
      error.value = ''
      lastUpdated.value = Date.now()
    } else {
      error.value = messageOf(statusResult.reason, '无法读取分析服务状态。')
    }
    if (responses[1].status === 'fulfilled') streams.value = responses[1].value.streams || []
    if (responses[2].status === 'fulfilled') {
      const settings = responses[2].value
      const threshold = Number(settings.confidence_threshold)
      confidenceThreshold.value = Number.isFinite(threshold) && threshold >= 0 && threshold <= 1 ? threshold : 0.5
      if (!runtimeSaving.value) applyRuntimeSettings(settings)
    } else {
      runtimeLoadError.value = true
    }
  } catch (cause) {
    if (!disposed && currentSequence === sequence && !currentController.signal.aborted) error.value = messageOf(cause, '读取分析状态失败。')
  } finally {
    if (!disposed && currentSequence === sequence) {
      loading.value = false
      schedulePoll()
    }
  }
}

onMounted(async () => {
  disposed = false
  api.getAnalyzerModels('auto').then(response => {
    if (!disposed) providers.value = response.environment.providers || []
  }).catch(() => { /* optional environment detail */ })
  const linkedToRuntime = route.hash === '#analysis-runtime'
  await load()
  if (linkedToRuntime && !disposed && route.hash === '#analysis-runtime') {
    await nextTick()
    document.getElementById('analysis-runtime')?.scrollIntoView()
  }
})
onUnmounted(() => { disposed = true; clearTimeout(pollTimer); controller?.abort() })
</script>

<style scoped>
.analysis-page { display: grid; gap: 20px; min-width: 0; }
.runtime-card { scroll-margin-top: 18px; padding: 20px; }
.runtime-card h3 { margin: 0; font-size: 17px; }
.runtime-card .section-heading p { margin: 4px 0 0; font-size: 13px; }
.runtime-form { display: grid; gap: 14px; margin-top: 16px; font-size: 13px; }
.runtime-form fieldset { display: grid; gap: 14px; min-width: 0; margin: 0; padding: 0; border: 0; }
.runtime-form legend { margin-bottom: 8px; padding: 0; font-weight: 600; }
.runtime-options, .runtime-fps, .runtime-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.runtime-options label { display: inline-flex; min-height: 38px; align-items: center; gap: 6px; padding: 5px 9px; border: 1px solid var(--border); border-radius: 8px; background: var(--bg); }
.runtime-options input { margin: 0; accent-color: var(--accent); }
.runtime-fps input { width: 76px; padding: 7px 8px; border: 1px solid var(--border-strong); border-radius: 8px; background: var(--bg); }
.runtime-notice { margin-bottom: 0; font-size: 13px; }
.analysis-page > *, .page-heading > *, .section-heading > *, .session-header > *, .model-heading > *, .service-meta > * { min-width: 0; }
.page-heading, .heading-actions, .section-heading, .service-banner, .service-meta, .session-header, .stream-title, .model-heading { display: flex; align-items: center; }
.page-heading, .section-heading, .session-header, .model-heading { justify-content: space-between; gap: 16px; }
.page-heading, .section-heading { flex-wrap: wrap; }
.page-heading > div:first-child, .section-heading > div:first-child { flex: 1 1 260px; }
.page-heading h2 { margin: 2px 0 4px; }
.page-heading p { margin: 0; font-size: 13px; }
.eyebrow { color: var(--accent); font-size: 11px !important; letter-spacing: .08em; font-weight: 700; }
.heading-actions { gap: 12px; flex-wrap: wrap; }
.update-time { font-size: 12px; white-space: nowrap; }
.service-banner { flex-wrap: wrap; gap: 14px; padding: 16px 18px; border: 1px solid var(--border); border-radius: 14px; background: var(--panel); }
.service-ok { border-color: color-mix(in srgb, var(--ok) 35%, var(--border)); }
.service-warn { border-color: color-mix(in srgb, var(--warning, var(--warn)) 55%, var(--border)); }
.service-down { border-color: color-mix(in srgb, var(--danger) 55%, var(--border)); }
.service-indicator, .camera-dot { flex: 0 0 auto; width: 10px; height: 10px; border-radius: 50%; background: var(--muted); }
.service-ok .service-indicator, .ok-dot { background: var(--ok); box-shadow: 0 0 0 4px rgb(36 161 120 / 12%); }
.service-warn .service-indicator, .warn-dot { background: var(--warn); box-shadow: 0 0 0 4px rgb(216 154 32 / 12%); }
.service-down .service-indicator { background: var(--danger); box-shadow: 0 0 0 4px rgb(215 75 75 / 12%); }
.muted-dot { background: var(--muted); }
.service-copy { display: grid; flex: 1 1 230px; gap: 3px; min-width: 0; }
.service-copy strong { font-size: 15px; }
.service-copy span, .service-meta { color: var(--muted); font-size: 12px; }
.service-meta { margin-left: auto; flex-wrap: wrap; gap: 8px 18px; overflow-wrap: anywhere; }
.service-meta code, .model-heading code { color: var(--text); overflow-wrap: anywhere; }
.summary-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
.summary-card { display: grid; gap: 7px; min-width: 0; padding: 16px; border: 1px solid var(--border); border-radius: 12px; background: var(--panel); }
.summary-label, .summary-foot { color: var(--muted); font-size: 12px; }
.summary-card strong { font-size: clamp(20px, 2vw, 26px); font-variant-numeric: tabular-nums; line-height: 1.1; }
.summary-card small { color: var(--muted); font-size: 12px; font-weight: 500; }
.section-block { display: grid; gap: 12px; }
.section-heading h3 { margin: 0 0 4px; font-size: 17px; }
.section-heading p { margin: 0; font-size: 12px; }
.session-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: start; gap: 14px; }
.session-card { display: grid; gap: 15px; min-width: 0; padding: 16px; border: 1px solid var(--border); border-radius: 14px; background: var(--panel); }
.session-card:only-child { grid-column: 1 / -1; }
.stream-title { justify-content: flex-start; gap: 11px; min-width: 0; }
.stream-title > div { min-width: 0; }
.stream-title h4 { margin: 0; font-size: 15px; }
.stream-id { font-size: 11px; overflow-wrap: anywhere; }
.session-header .badge { white-space: nowrap; }
.performance-row { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.performance-card { display: grid; gap: 6px; min-width: 0; padding: 12px; border-radius: 10px; background: var(--panel-alt, rgb(127 127 127 / 7%)); }
.performance-card > span:first-child { color: var(--muted); font-size: 11px; }
.performance-card strong { font-size: 21px; font-variant-numeric: tabular-nums; }
.performance-card strong small { color: var(--muted); font-size: 12px; }
.performance-card .muted { font-size: 11px; }
.meter { height: 4px; overflow: hidden; border-radius: 99px; background: var(--border); }
.meter i { display: block; height: 100%; border-radius: inherit; background: var(--accent); transition: width .25s ease; }
.infer-meter i { background: var(--ok); }
.detail-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px 16px; margin: 0; }
.detail-grid > div { min-width: 0; }
.detail-grid dt { color: var(--muted); font-size: 11px; }
.detail-grid dd { margin: 3px 0 0; overflow-wrap: anywhere; font-size: 12px; font-weight: 600; font-variant-numeric: tabular-nums; }
.model-block { display: grid; gap: 9px; padding-top: 12px; border-top: 1px solid var(--border); }
.model-heading { gap: 8px; color: var(--muted); font-size: 11px; }
.model-heading code { font-size: 11px; text-align: right; }
.tag-row { display: flex; flex-wrap: wrap; align-items: center; gap: 5px; }
.tag-label { width: 42px; color: var(--muted); font-size: 10px; }
.detector-tag { padding: 3px 7px; border: 1px solid var(--border); border-radius: 99px; color: var(--muted); font-size: 10px; }
.detector-tag.loaded { border-color: color-mix(in srgb, var(--ok) 35%, var(--border)); color: var(--ok); background: color-mix(in srgb, var(--ok) 7%, var(--panel)); }
.inline-warning { padding: 9px 11px; border: 1px solid color-mix(in srgb, var(--warn) 35%, var(--border)); border-radius: 8px; background: color-mix(in srgb, var(--warn) 7%, var(--panel)); color: var(--text); font-size: 12px; }
.inactive-session { display: grid; gap: 5px; padding: 14px 2px; }
.inactive-session p { margin: 0; font-size: 13px; font-weight: 600; }
.inactive-session span { font-size: 12px; }
.environment-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
.environment-card { min-width: 0; }
.environment-card .section-heading { margin-bottom: 16px; }
.environment-card .section-heading h3 { margin: 0; }
.compact-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.full-row { grid-column: 1 / -1; }
.text-link { color: var(--accent); font-size: 12px; white-space: nowrap; }
.footnote { margin: -6px 0 0; font-size: 11px; line-height: 1.6; }
.loading-card, .empty-card { padding: 20px; }
.empty-card p { margin: 6px 0 14px; }
.empty-card .btn { margin-top: 10px; }
.message { padding: 11px 14px; border: 1px solid var(--border); border-radius: 9px; font-size: 13px; }
.message.error { border-color: color-mix(in srgb, var(--danger) 40%, var(--border)); background: rgba(239,68,68,.06); color: var(--danger); overflow-wrap: anywhere; }
@media (max-width: 1000px) { .summary-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } .session-grid { grid-template-columns: 1fr; } }
@media (max-width: 680px) {
  .analysis-page { gap: 16px; }
  .page-heading { align-items: flex-start; }
  .heading-actions { gap: 8px; }
  .update-time { font-size: 10px; }
  .service-banner { align-items: flex-start; flex-wrap: wrap; }
  .service-meta { width: 100%; margin-left: 24px; }
  .summary-grid { gap: 8px; }
  .summary-card { padding: 12px; }
  .summary-foot { font-size: 10px; }
  .environment-grid { grid-template-columns: 1fr; }
  .detail-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .section-heading { align-items: flex-start; }
}
@media (max-width: 420px) { .session-header { align-items: flex-start; flex-wrap: wrap; gap: 8px; } .performance-card { padding: 10px; } }
.session-diagnostics { padding-block: 8px; } .session-diagnostics summary { cursor: pointer; color: var(--muted); }
</style>
