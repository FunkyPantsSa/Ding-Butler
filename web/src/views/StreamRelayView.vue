<template>
  <div class="relay-page">
    <header class="relay-heading">
      <div>
        <h2>摄像头中转</h2>
        <p class="muted">查看小米源流经过 go2rtc 中转后的实际参数，调整拉流清晰度并核对分析输入。</p>
      </div>
      <button class="btn" :disabled="loading" @click="load">{{ loading ? '刷新中…' : '刷新设备与分析状态' }}</button>
    </header>

    <div v-if="error" class="relay-message error" role="alert">{{ error }}</div>
    <div v-if="loading && !xiaomiStreams.length" class="card muted" role="status">正在加载已接入的摄像头…</div>
    <div v-else-if="!xiaomiStreams.length && !error" class="card empty-state">
      <h3>暂无已接入的小米摄像头</h3>
      <p class="muted">先在系统设置中登录小米账号并接入摄像头，接入后即可在这里查看中转详情。</p>
      <RouterLink :to="{ name: 'settings', query: { section: 'mijia' } }" class="btn btn-primary">前往小米设备接入</RouterLink>
    </div>

    <template v-if="selectedStream">
      <section class="card camera-selector" aria-label="选择小米摄像头">
        <label for="relay-camera">当前摄像头</label>
        <select id="relay-camera" v-model="selectedId" class="select">
          <option v-for="stream in xiaomiStreams" :key="stream.id" :value="stream.id">{{ stream.name }} · {{ stream.id }}</option>
        </select>
        <span :class="['badge', selectedStream.enabled ? 'badge-ok' : 'badge-medium']">{{ selectedStream.enabled ? '已启用' : '已停用' }}</span>
        <RouterLink :to="{ name: 'live', query: { stream_id: selectedStream.id } }" class="text-link">打开实时看护 →</RouterLink>
        <p v-if="!selectedStream.enabled" class="muted camera-note">此摄像头已停用，可能没有注册中转流。请在摄像头管理中启用后刷新。</p>
      </section>

      <XiaomiStreamDiagnostics :stream="selectedStream" @changed="onSourceChanged" />

      <section class="card consumer-card">
        <div class="relay-heading">
          <div><h3>播放与分析输入</h3><p class="muted">分析指标来自当前摄像头会话；实际播放状态请在实时看护页查看。</p></div>
          <RouterLink to="/settings/analysis-service" class="text-link">分析服务详情 →</RouterLink>
        </div>
        <div v-if="analyzerError" class="relay-message error" role="alert">分析状态读取失败：{{ analyzerError }}</div>
        <dl class="consumer-grid">
          <div><dt>浏览器播放方式</dt><dd>原始视频转封装 MP4；无视频时尝试 JPEG 预览</dd></div>
          <div><dt>分析会话</dt><dd>{{ sessionLabel }}</dd></div>
          <template v-if="analyzerSession">
            <div><dt>分析解码画面</dt><dd>{{ dimensions(analyzerSession.frame_width, analyzerSession.frame_height) }}</dd></div>
            <div><dt>实际分析尺寸</dt><dd>{{ dimensions(analyzerSession.analysis_width, analyzerSession.analysis_height) }}</dd></div>
            <div><dt>分析输入编码 / 解码后端</dt><dd>{{ analyzerSession.input_codec || '未知' }} / {{ analyzerSession.decoder_backend || '未知' }}</dd></div>
            <div><dt>解码 / 推理速度</dt><dd>{{ rate(analyzerSession.decode_fps) }} / {{ rate(analyzerSession.inference_fps) }} fps</dd></div>
          </template>
        </dl>
        <p v-if="analyzerSession?.synthetic_fallback" class="relay-message warning">当前分析使用合成测试画面，请检查源连接。这里的分析尺寸不代表摄像头实际输出尺寸。</p>
        <p class="muted consumer-note">小米源流由 go2rtc 转为内部 RTSP，播放器对原始视频转封装，分析服务可按摄像头配置缩放。以上各环节的分辨率可能不同。</p>
      </section>
      <PresetCapabilityProbe :stream="selectedStream" />
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { api, type AnalyzerRuntimeStatus, type StreamItem } from '../api/client'
import XiaomiStreamDiagnostics from '../components/XiaomiStreamDiagnostics.vue'
import PresetCapabilityProbe from '../components/PresetCapabilityProbe.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const route = useRoute()
const loading = ref(false)
const error = ref('')
const analyzerError = ref('')
const analyzer = ref<AnalyzerRuntimeStatus | null>(null)
const selectedId = ref(store.activeStreamId)
let sequence = 0
let alive = true
const xiaomiStreams = computed(() => store.streams.filter((stream: StreamItem) => {
  try { return new URL(stream.internal_rtsp_url).protocol === 'xiaomi:' } catch { return false }
}))
const selectedStream = computed(() => xiaomiStreams.value.find((stream: StreamItem) => stream.id === selectedId.value))
const analyzerSession = computed(() => selectedStream.value ? analyzer.value?.sessions?.[selectedStream.value.id] : undefined)
const sessionLabel = computed(() => {
  const session = analyzerSession.value
  if (!session) return analyzerError.value ? '状态不可用' : loading.value ? '读取中…' : '未运行'
  if (session.synthetic_fallback) return '合成画面回退'
  if (session.status === 'stalled') return '解码卡顿'
  if (!session.has_frame) return '等待首帧'
  return session.degraded ? '降级运行' : session.status === 'running' ? '运行中' : session.status
})
watch([xiaomiStreams, () => route.query.stream_id], ([streams, linked]) => {
  const match = streams.find(stream => stream.id === linked)
  if (match) selectedId.value = match.id
  else if (!streams.some(stream => stream.id === selectedId.value)) selectedId.value = streams[0]?.id || ''
}, { immediate: true, flush: 'sync' })

function dimensions(width?: number, height?: number) { return Number(width) > 0 && Number(height) > 0 ? `${width} × ${height}` : '等待画面' }
function rate(value: number) { return Number.isFinite(Number(value)) ? Number(value).toFixed(1) : '—' }
function messageOf(cause: unknown) { return cause instanceof Error ? cause.message : String(cause || '服务暂不可用') }
async function load() {
  const request = ++sequence
  loading.value = true
  error.value = ''
  analyzerError.value = ''
  const responses = await Promise.allSettled([store.loadStreams(), api.getAnalyzerStatus()])
  if (!alive || request !== sequence) return
  if (responses[0].status === 'rejected') error.value = `摄像头列表刷新失败：${messageOf(responses[0].reason)}`
  if (responses[1].status === 'fulfilled') analyzer.value = responses[1].value
  else { analyzer.value = null; analyzerError.value = messageOf(responses[1].reason) }
  loading.value = false
}
async function onSourceChanged() {
  analyzer.value = null
  await load()
}
onMounted(() => { void load() })
onBeforeUnmount(() => { alive = false; ++sequence })
</script>

<style scoped>
.relay-page { display:grid; gap:18px; min-width:0; }
.relay-heading { display:flex; align-items:center; justify-content:space-between; gap:16px; flex-wrap:wrap; }
.relay-heading h2, .relay-heading h3 { margin:0; }
.relay-heading p { margin:5px 0 0; font-size:13px; max-width:70ch; }
.relay-heading>div { min-width:0; }
.relay-heading h2 { font-size:20px; }
.relay-heading h3 { font-size:17px; }
.camera-selector { display:grid; grid-template-columns:auto minmax(0,460px) auto minmax(0,1fr); gap:10px 14px; align-items:center; }
.camera-selector>label { font-size:13px; font-weight:600; }
.select { background:var(--panel-alt); border:1px solid var(--border); border-radius:8px; padding:8px 10px; }
.camera-selector .select { width:100%; min-width:0; font-size:13px; }
.camera-selector .text-link { justify-self:end; }
.camera-selector .badge { justify-self:start; white-space:nowrap; }
.text-link { color:var(--accent); font-size:13px; }
.camera-note { grid-column:1 / -1; font-size:12px; margin:0; }
.empty-state h3 { margin:0; }.empty-state p { margin:7px 0 18px; font-size:13px; }.empty-state .btn { display:inline-block; }
.relay-message { padding:10px 12px; border:1px solid var(--border); border-radius:8px; font-size:13px; }
.error { color:var(--danger); border-color:color-mix(in srgb,var(--danger) 45%,var(--border)); }
.warning { color:var(--warn); border-color:color-mix(in srgb,var(--warn) 45%,var(--border)); }
.consumer-grid { display:grid; grid-template-columns:repeat(3,minmax(0,1fr)); gap:12px; margin:16px 0; }
.consumer-grid>div { padding:12px 14px; border-radius:8px; background:color-mix(in srgb,var(--panel-alt) 45%,var(--panel)); }
.consumer-grid>div { min-width:0; }.consumer-grid dt { color:var(--muted); font-size:12px; }.consumer-grid dd { margin:5px 0 0; font-size:13px; overflow-wrap:anywhere; }
.consumer-note { margin:10px 0 0; font-size:12px; line-height:1.7; }
@media(max-width:1000px) { .camera-selector { grid-template-columns:auto minmax(0,1fr) auto; }.camera-selector .text-link { grid-column:2 / -1; justify-self:start; }.consumer-grid { grid-template-columns:repeat(2,minmax(0,1fr)); } }
@media(max-width:540px) { .consumer-grid { grid-template-columns:minmax(0,1fr); }.camera-selector { grid-template-columns:minmax(0,1fr) auto; }.camera-selector>label { grid-column:1 / -1; }.camera-selector .text-link { grid-column:1 / -1; } }
</style>
