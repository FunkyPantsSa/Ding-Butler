<template>
  <section v-if="isXiaomi" class="card xiaomi-diagnostics">
    <div class="diagnostic-heading">
      <div><h3>小米拉流与中转信息</h3><p class="muted diagnostic-caption">源流与中转参数来自 go2rtc 和内部 RTSP 实测。</p></div>
      <div class="diagnostic-actions">
        <span v-if="sampledAt" class="muted">采样于 {{ sampleTime }}</span>
        <button class="btn" :disabled="loading || saving || probeBusy" @click="refresh()">{{ loading ? '探测中…' : '刷新实际流参数' }}</button>
      </div>
    </div>
    <div v-if="loading" class="probe-message muted" role="status">正在读取 go2rtc 连接并探测内部 RTSP，可能需要数秒…</div>
    <div class="relay-chain" aria-label="小米视频转换链路">
      <div class="chain-step">
        <span class="step-index">1 · 小米源流</span>
        <strong>{{ diagnostics?.model || sourceModel || '小米摄像头' }}</strong>
        <span class="muted">{{ diagnostics?.source || '来源信息待探测' }}</span>
        <span>{{ diagnostics ? `${diagnostics.producers} 个源连接` : '等待源连接数据' }}</span>
      </div>
      <span class="chain-arrow" aria-hidden="true">→</span>
      <div class="chain-step">
        <span class="step-index">2 · go2rtc 中转</span>
        <strong :class="relayState.tone">{{ relayState.label }}</strong>
        <span class="muted">内部 RTSP · {{ relayResolution }}</span>
        <span>{{ diagnostics ? `${diagnostics.consumers} 个消费连接` : '等待中转数据' }}</span>
      </div>
      <span class="chain-arrow" aria-hidden="true">→</span>
      <div class="chain-step">
        <span class="step-index">3 · 播放 / 分析 / 录像</span>
        <strong>共用中转视频</strong>
        <span class="muted">MP4 原视频转封装 · Analyzer 解码</span>
        <span>输出轨道：{{ trackLabel(diagnostics?.output_tracks) }}</span>
      </div>
    </div>
    <div v-if="error" class="diagnostic-feedback error" role="alert">{{ error }}</div>
    <div class="diagnostic-workspace">
      <form class="source-settings diagnostic-panel" @submit.prevent="applyQuality">
        <div class="panel-heading"><h4>拉流设置</h4><span class="muted">修改后保存生效</span></div>
        <label class="quality-field"><span>请求清晰度</span><select v-model="quality" class="select" :disabled="saving">
          <option value="">设备默认</option><option value="hd">高清 HD</option><option value="sd">标清 SD</option><option value="auto">设备自动</option>
          <option v-for="subtype in numericQualities" :key="subtype" :value="subtype">数字 subtype={{ subtype }}</option>
          <option v-if="legacyQuality" :value="legacyQuality">现有 subtype={{ legacyQuality }}（需改选）</option>
        </select></label>
        <p class="muted field-help">不同型号的可用档位不同，以右侧实测参数为准。</p>
        <details class="advanced-settings" :open="!!configuredChannel || !!configuredSubdid">
          <summary>通道与子设备 <span class="muted">选填</span></summary>
          <div class="advanced-fields">
            <label class="quality-field"><span>双镜头通道</span><input v-model="channel" class="input" maxlength="128" :disabled="saving" placeholder="留空使用设备默认" /></label>
            <label class="quality-field"><span>Hub 子设备 DID</span><input v-model="subdid" class="input" maxlength="128" :disabled="saving" placeholder="留空使用主设备" /></label>
          </div>
        </details>
        <div class="save-settings">
          <button type="submit" class="btn btn-primary" :disabled="saving || probeBusy || !canApply">{{ saving ? '保存并重连中…' : '保存拉流设置并重连' }}</button>
          <p class="muted">将重连拉流和录制，并重建正在运行的分析。</p>
        </div>
        <p v-if="message" class="diagnostic-feedback success" role="status">{{ message }}</p>
      </form>

      <section class="diagnostic-panel measured-settings" aria-label="当前实测参数">
        <div class="panel-heading"><h4>当前实测参数</h4><span class="muted">内部 RTSP</span></div>
        <dl class="measured-summary">
          <div class="resolution-metric"><dt>视频分辨率</dt><dd>{{ relayResolution }}</dd></div>
          <div><dt>实际注册档位</dt><dd>{{ diagnostics ? subtypeLabel(diagnostics.subtype) : '待探测' }}</dd></div>
          <div><dt>视频编码</dt><dd>{{ diagnostics?.relay_video?.codec_name || '待探测' }}</dd></div>
        </dl>
        <dl class="diagnostic-grid">
          <div><dt>像素格式 / 编码档次</dt><dd>{{ diagnostics?.relay_video ? `${diagnostics.relay_video.pix_fmt || '未知'} / ${diagnostics.relay_video.profile || '设备未提供'}` : '待探测' }}</dd></div>
          <div><dt>声明帧率 / 码率</dt><dd>{{ relayRate }}</dd></div>
          <div v-if="browserWidth && browserHeight"><dt>浏览器画面尺寸</dt><dd>{{ browserWidth }} × {{ browserHeight }}</dd></div>
        </dl>
        <details class="stream-details">
          <summary>更多流参数与连接信息</summary>
          <dl class="diagnostic-grid">
            <div><dt>设备型号</dt><dd>{{ diagnostics?.model || sourceModel || '未知' }}</dd></div>
            <div><dt>源连接 / 消费连接</dt><dd>{{ diagnostics ? `${diagnostics.producers} / ${diagnostics.consumers}` : '待探测' }}</dd></div>
            <div><dt>源流轨道</dt><dd>{{ trackLabel(diagnostics?.source_tracks) }}</dd></div>
            <div><dt>中转输出轨道</dt><dd>{{ trackLabel(diagnostics?.output_tracks) }}</dd></div>
            <div><dt>累计接收 / 发送</dt><dd>{{ diagnostics ? `${formatBytes(diagnostics.received_bytes)} / ${formatBytes(diagnostics.sent_bytes)}` : '待探测' }}</dd></div>
          </dl>
          <p v-if="diagnostics" class="muted">{{ diagnostics.mp4_mode }}。{{ diagnostics.probe_status }}</p>
        </details>
      </section>
    </div>
    <p v-if="resolutionNote" class="diagnostic-feedback notice">{{ resolutionNote }}</p>
    <p v-for="warning in diagnostics?.warnings || []" :key="warning" class="diagnostic-feedback notice">{{ warning }}</p>
    <section class="quality-probe" aria-label="米家拉流档位检测">
      <div class="diagnostic-heading">
        <div><h4>档位检测</h4><p class="muted diagnostic-caption">对比各档的实际画质与接收速率，选择适合当前设备的清晰度。</p></div>
        <div class="diagnostic-actions"><span class="muted">约 2–4 分钟</span><button class="btn" :disabled="saving || loading || probeBusy || !!probeUnavailableReason" @click="startProbe">{{ startingProbe ? '正在创建检测…' : '检测可用档位' }}</button></div>
      </div>
      <p class="muted probe-caution">检测可能影响现有画面；仅点击“应用此档”后才保存并重连。</p>
      <details class="probe-help"><summary>检测范围与结果说明</summary><p class="muted">依次尝试设备默认、HD、SD、自动和数字 0–5。数字含义与可用档位随型号变化。检测会增加设备连接，部分型号可能受并发限制而拒绝连接。短时样本随场景变化，连接失败或超时仅表示本次未能验证。</p></details>
      <p v-if="probeUnavailableReason" class="notice">{{ probeUnavailableReason }}</p>
      <p v-if="probeError" class="error" role="alert">{{ probeError }}</p>
      <div v-if="probeTask" class="probe-progress">
        <div class="diagnostic-actions" role="status" aria-live="polite">
          <strong>{{ probeStateLabel }}</strong>
          <span>{{ probeTask.completed_candidates }} / {{ probeTask.candidate_count }} 档已完成</span>
          <span v-if="probeTask.current_candidate !== null && probeActive">当前：{{ subtypeLabel(probeTask.current_candidate) }}</span>
          <button v-if="probeActive" class="btn" :disabled="cancellingProbe || probeTask.state === 'cancelling'" @click="cancelProbe">{{ cancellingProbe || probeTask.state === 'cancelling' ? '正在取消并清理…' : '取消检测' }}</button>
          <button v-if="probeError && !probeExpired" class="btn" :disabled="readingProbe || cancellingProbe" @click="readProbe">重试查询</button>
        </div>
        <progress :value="probeTask.completed_candidates" :max="probeTask.candidate_count" aria-label="档位检测进度" />
        <p class="muted">“应用此档”使用本次检测开始时的通道与子设备设置；后续表单修改不影响检测结果。</p>
        <div v-if="probeTask.results.length" class="probe-table-wrapper" role="region" aria-label="各档实际拉流结果，可横向滚动" tabindex="0">
          <table class="probe-table">
            <caption>各档实际拉流结果</caption>
            <thead><tr><th scope="col">请求档位</th><th scope="col">状态</th><th scope="col">实际分辨率</th><th scope="col">编码 / 像素格式 / Profile</th><th scope="col">帧率</th><th scope="col">声明码率</th><th scope="col">平均接收速率</th><th scope="col">音轨</th><th scope="col">操作</th></tr></thead>
            <tbody><tr v-for="result in probeTask.results" :key="result.subtype">
              <th scope="row">{{ subtypeLabel(result.subtype) }}</th>
              <td :class="result.status === 'success' ? 'success' : 'notice'">{{ candidateStatusLabel(result.status) }}<small>{{ result.probe_status }}</small></td>
              <td>{{ result.video ? `${result.video.width} × ${result.video.height}` : '不可用' }}</td>
              <td>{{ result.video ? `${result.video.codec_name || '未知'} / ${result.video.pix_fmt || '未知'} / ${result.video.profile || '未知'}` : '不可用' }}</td>
              <td>{{ formatFrameRate(result.video?.avg_frame_rate) }}</td>
              <td>{{ formatBitrate(result.video?.declared_bit_rate_bps, '设备未提供') }}</td>
              <td>{{ formatBitrate(result.average_receive_bitrate_bps) }}<small v-if="result.measurement_window_seconds != null">采样 {{ result.measurement_window_seconds.toFixed(1) }} 秒</small></td>
              <td>{{ result.audio_tracks.length ? result.audio_tracks.join(' / ') : '未检测到' }}</td>
              <td><button v-if="result.status === 'success'" class="btn" :disabled="saving || probeBusy || probeExpired || props.stream.enabled === false" @click="applyProbeResult(result)">应用此档</button><span v-else>—</span></td>
            </tr></tbody>
          </table>
        </div>
        <p class="muted">声明码率来自流元数据；平均接收速率为同一源连接的字节增量，包含音频及传输开销，不代表纯视频码率。无有效样本时显示不可用。连接失败或超时仅表示本次未能验证。</p>
        <p v-for="warning in probeTask.warnings" :key="warning" class="notice">{{ warning }}</p>
      </div>
    </section>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { StreamItem } from '../api/client'
import { streamDiagnosticsAPI, type StreamDiagnostics, type QualityProbeTask, type QualityProbeOptions, type QualityProbeResult, type QualityProbeCandidateStatus } from '../api/streamDiagnostics'

const props = withDefaults(defineProps<{ stream: StreamItem; browserWidth?: number; browserHeight?: number; autoRefresh?: boolean }>(), { browserWidth: 0, browserHeight: 0, autoRefresh: true })
const emit = defineEmits<{ changed: [] }>()
const diagnostics = ref<StreamDiagnostics | null>(null)
const sampledAt = ref(0)
const loading = ref(false), saving = ref(false), quality = ref(''), error = ref(''), message = ref('')
const channel = ref(''), subdid = ref('')
const probeTask = ref<QualityProbeTask | null>(null)
const probeOptions = ref<QualityProbeOptions | null>(null)
const startingProbe = ref(false), readingProbe = ref(false), cancellingProbe = ref(false)
const probeError = ref(''), probeExpired = ref(false)
let probeSequence = 0, pollSequence = 0
let probeTimer: ReturnType<typeof setTimeout> | undefined
let sequence = 0, alive = true, lastStreamID = ''
const sourceURL = computed(() => { try { return new URL(props.stream.internal_rtsp_url) } catch { return null } })
const isXiaomi = computed(() => sourceURL.value?.protocol === 'xiaomi:')
const configuredQuality = computed(() => sourceURL.value?.searchParams.get('subtype') || '')
const configuredChannel = computed(() => sourceURL.value?.searchParams.get('channel') || '')
const configuredSubdid = computed(() => sourceURL.value?.searchParams.get('subdid') || '')
const sourceModel = computed(() => sourceURL.value?.searchParams.get('model') || '')
const numericQualities = ['0', '1', '2', '3', '4', '5']
const legacyQuality = computed(() => !['', 'hd', 'sd', 'auto', ...numericQualities].includes(configuredQuality.value) ? configuredQuality.value : '')
const canApply = computed(() => isXiaomi.value && ['', 'hd', 'sd', 'auto', ...numericQualities].includes(quality.value))
const probeActive = computed(() => !probeExpired.value && !!probeTask.value && ['queued', 'running', 'cancelling'].includes(probeTask.value.state))
const probeBusy = computed(() => startingProbe.value || cancellingProbe.value || probeActive.value)
const probeUnavailableReason = computed(() => props.stream.enabled === false ? '摄像头已停用，请先在摄像头管理中启用后检测。' : diagnostics.value?.mock_mode ? '演示流无法进行真实档位检测，请连接真实米家摄像头。' : '')
const probeStateLabel = computed(() => probeExpired.value ? '检测任务已失效' : ({ queued: '等待检测', running: '正在检测', completed: '检测完成', failed: '检测中断', cancelling: '正在取消并清理', cancelled: '检测已取消' }[probeTask.value?.state || 'queued']))
const sampleTime = computed(() => new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }).format(sampledAt.value))
const relayState = computed(() => {
  const value = diagnostics.value
  if (!value) return { label: loading.value ? '正在探测' : error.value ? '状态读取失败' : '待探测', tone: 'muted' }
  if (value.mock_mode) return { label: '演示回退', tone: 'notice' }
  if (!value.running) return { label: 'go2rtc 未运行', tone: 'error' }
  if (!value.producers) return { label: '运行中 · 等待源连接', tone: 'notice' }
  return { label: 'go2rtc 运行中', tone: 'success' }
})
const relayResolution = computed(() => diagnostics.value?.relay_video ? `${diagnostics.value.relay_video.width} × ${diagnostics.value.relay_video.height}` : loading.value ? '探测中…' : '未取得（点击刷新）')
const relayRate = computed(() => {
  const video = diagnostics.value?.relay_video
  if (!video) return '待探测'
  const [numerator, denominator = '1'] = video.avg_frame_rate.split('/')
  const fps = Number(numerator) / Number(denominator)
  return `${Number.isFinite(fps) && fps > 0 ? fps.toFixed(2) + ' fps' : '帧率未知'} / ${Number(video.bit_rate) > 0 ? (Number(video.bit_rate) / 1000).toFixed(0) + ' kbps' : '设备未提供码率'}`
})
const resolutionNote = computed(() => {
  const video = diagnostics.value?.relay_video
  if (!video) return ''
  if (props.browserWidth && props.browserHeight && (props.browserWidth !== video.width || props.browserHeight !== video.height)) return '浏览器尺寸与内部中转流不同：当前可能正在显示分析 JPEG 预览或旧连接画面，请等待视频重连后再比较。'
  if (video.width === 800 && video.height === 640) return '内部 RTSP 已实测为 800 × 640，因此该尺寸已存在于小米源流/中转链路中；MP4 转封装没有缩放。请切换请求清晰度后重新探测，核对设备实际返回值。'
  return ''
})
function trackLabel(tracks?: StreamDiagnostics['source_tracks']) { return tracks?.length ? tracks.map(t => `${t.kind === 'video' ? '视频' : '音频'} ${t.codec}`).join(' · ') : '尚无活跃轨道' }
function formatBytes(value: number) { return value >= 1048576 ? `${(value / 1048576).toFixed(1)} MiB` : `${(value / 1024).toFixed(1)} KiB` }
function subtypeLabel(subtype: string) { return ({ '': '设备默认', hd: '高清 HD', sd: '标清 SD', auto: '设备自动' } as Record<string, string>)[subtype] || `subtype=${subtype}` }
function candidateStatusLabel(status: QualityProbeCandidateStatus) { return { queued: '等待检测', running: '正在检测', success: '已验证', connect_failed: '本次未能验证（可能受并发限制）', timeout: '本次未能验证（超时）', no_video: '未收到视频包', probe_unavailable: '探测工具不可用', cancelled: '已取消', internal_error: '检测异常' }[status] }
function formatFrameRate(rate?: string) {
  if (!rate) return '不可用'
  const [numerator, denominator = '1'] = rate.split('/')
  const fps = Number(numerator) / Number(denominator)
  return Number.isFinite(fps) && fps > 0 ? `${fps.toFixed(2)} fps` : '不可用'
}
function formatBitrate(value?: number | null, missing = '不可用') { return value != null && Number.isFinite(value) && value > 0 ? `${(value / 1000).toFixed(0)} kbps` : missing }
function stopProbeTimer() { if (probeTimer !== undefined) clearTimeout(probeTimer); probeTimer = undefined }
function resetProbe() {
  ++probeSequence; ++pollSequence; stopProbeTimer()
  probeTask.value = null; probeOptions.value = null; probeError.value = ''; probeExpired.value = false
  startingProbe.value = false; readingProbe.value = false; cancellingProbe.value = false
}
function scheduleProbe() { stopProbeTimer(); if (alive && probeActive.value) probeTimer = setTimeout(() => { void readProbe() }, 1500) }
function setProbeError(cause: unknown) {
  if ((cause as { status?: number })?.status === 404) { probeExpired.value = true; probeError.value = '检测任务已失效，媒体服务可能已重启或任务已过期，请重新检测。' }
  else probeError.value = cause instanceof Error ? cause.message : '检测状态读取失败，请重试查询。'
}
async function startProbe() {
  if (!isXiaomi.value || saving.value || loading.value || probeBusy.value || probeUnavailableReason.value) return
  const id = props.stream.id, generation = ++probeSequence
  const options = { channel: channel.value.trim(), subdid: subdid.value.trim() }
  stopProbeTimer(); ++pollSequence; readingProbe.value = false; startingProbe.value = true; probeError.value = ''
  try {
    const task = await streamDiagnosticsAPI.startProbe(id, options)
    if (!alive || generation !== probeSequence || id !== props.stream.id) return
    probeTask.value = task; probeOptions.value = options; probeExpired.value = false
    scheduleProbe()
  } catch (cause) { if (alive && generation === probeSequence) setProbeError(cause) }
  finally { if (alive && generation === probeSequence) startingProbe.value = false }
}
async function readProbe() {
  if (!probeTask.value || probeExpired.value || readingProbe.value || cancellingProbe.value) return
  const id = props.stream.id, probeID = probeTask.value.probe_id, generation = probeSequence, request = ++pollSequence
  stopProbeTimer(); readingProbe.value = true; probeError.value = ''
  try {
    const task = await streamDiagnosticsAPI.getProbe(id, probeID)
    if (!alive || generation !== probeSequence || request !== pollSequence || id !== props.stream.id) return
    probeTask.value = task
    scheduleProbe()
  } catch (cause) { if (alive && generation === probeSequence && request === pollSequence) setProbeError(cause) }
  finally { if (alive && generation === probeSequence && request === pollSequence) readingProbe.value = false }
}
async function cancelProbe() {
  if (!probeTask.value || !probeActive.value || cancellingProbe.value || probeTask.value.state === 'cancelling') return
  const id = props.stream.id, probeID = probeTask.value.probe_id, generation = probeSequence
  stopProbeTimer(); ++pollSequence; readingProbe.value = false; cancellingProbe.value = true; probeError.value = ''
  try {
    const result = await streamDiagnosticsAPI.cancelProbe(id, probeID)
    if (!alive || generation !== probeSequence || id !== props.stream.id) return
    probeTask.value = { ...probeTask.value!, state: result.state }
    cancellingProbe.value = false
    await readProbe()
  } catch (cause) { if (alive && generation === probeSequence) setProbeError(cause) }
  finally { if (alive && generation === probeSequence) cancellingProbe.value = false }
}
async function refresh(preserveFeedback = false) {
  if (!isXiaomi.value || saving.value || loading.value || probeBusy.value) return
  const id = props.stream.id, request = ++sequence
  diagnostics.value = null; sampledAt.value = 0
  loading.value = true; if (!preserveFeedback) error.value = ''
  try { const result = await streamDiagnosticsAPI.get(id); if (alive && request === sequence && id === props.stream.id) { diagnostics.value = result; sampledAt.value = Date.now() } }
  catch (e) { if (alive && request === sequence && !error.value) error.value = e instanceof Error ? e.message : '流参数探测失败' }
  finally { if (alive && request === sequence) loading.value = false }
}
async function applyQuality() {
  if (!canApply.value || saving.value || probeBusy.value) return
  await saveQuality({ subtype: quality.value, channel: channel.value.trim(), subdid: subdid.value.trim() })
}
async function applyProbeResult(result: QualityProbeResult) {
  if (result.status !== 'success' || !probeOptions.value || saving.value || probeBusy.value || probeExpired.value || props.stream.enabled === false || !probeTask.value?.results.includes(result)) return
  await saveQuality({ subtype: result.subtype, ...probeOptions.value })
}
async function saveQuality(settings: QualityProbeOptions & { subtype: string }) {
  const id = props.stream.id, request = ++sequence
  saving.value = true; loading.value = false; error.value = ''; message.value = ''; diagnostics.value = null; sampledAt.value = 0
  try {
    const result = await streamDiagnosticsAPI.setQuality(id, settings)
    if (!alive || request !== sequence || id !== props.stream.id) return
    message.value = result.reconnected ? '清晰度配置已保存并发起重连，请刷新实际流参数确认设备返回尺寸。' : '清晰度配置已保存，摄像头启用后生效。'
    emit('changed')
  } catch (e) {
    if (alive && request === sequence) { error.value = e instanceof Error ? e.message : '清晰度切换失败'; if ((e as { configurationSaved?: boolean })?.configurationSaved) emit('changed') }
  } finally { if (alive && request === sequence) { saving.value = false; void refresh(true) } }
}
watch(() => `${props.stream.id}:${props.stream.internal_rtsp_url}`, () => {
  ++sequence; diagnostics.value = null; sampledAt.value = 0; loading.value = false; saving.value = false; quality.value = configuredQuality.value
  channel.value = configuredChannel.value; subdid.value = configuredSubdid.value
  if (props.stream.id !== lastStreamID) { resetProbe(); error.value = ''; message.value = ''; lastStreamID = props.stream.id }
  if (isXiaomi.value && props.autoRefresh !== false) void refresh(true)
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { alive = false; ++sequence; resetProbe() })
</script>

<style scoped>
.xiaomi-diagnostics { container-type:inline-size; }
.diagnostic-heading { display:flex; align-items:center; justify-content:space-between; gap:12px 20px; flex-wrap:wrap; }
.diagnostic-heading>div:first-child { min-width:0; flex:1 1 260px; }
.diagnostic-heading h3, .diagnostic-heading h4 { margin:0; }
.diagnostic-heading h3 { font-size:17px; }
.diagnostic-caption { margin:4px 0 0; }
.diagnostic-actions { display:flex; align-items:center; flex-wrap:wrap; gap:10px; }
.diagnostic-actions>span { font-size:12px; }
.probe-message { font-size:12px; margin-top:12px; }
.relay-chain { display:grid; grid-template-columns:minmax(0,1fr) auto minmax(0,1fr) auto minmax(0,1fr); gap:10px; margin:18px 0; }
.chain-step { display:grid; align-content:start; gap:5px; min-width:0; background:color-mix(in srgb,var(--panel-alt) 55%,var(--panel)); border:1px solid var(--border); border-radius:10px; padding:14px; font-size:12px; overflow-wrap:anywhere; }
.chain-step strong { font-size:14px; font-weight:600; }
.step-index { color:var(--accent); font-size:12px; margin-bottom:3px; }
.chain-arrow { align-self:center; color:var(--muted); font-size:20px; }
.diagnostic-workspace { display:grid; grid-template-columns:minmax(0,.9fr) minmax(0,1.1fr); gap:18px; }
.diagnostic-panel { min-width:0; border:1px solid var(--border); border-radius:10px; padding:18px; }
.panel-heading { display:flex; align-items:baseline; justify-content:space-between; flex-wrap:wrap; gap:8px; margin-bottom:16px; }
.panel-heading h4 { margin:0; font-size:14px; }
.panel-heading>span { font-size:11px; }
.quality-field { display:grid; gap:7px; min-width:0; font-size:13px; }
.select, .input { width:100%; min-width:0; background:var(--panel-alt); border:1px solid var(--border); border-radius:8px; padding:9px 10px; font-size:13px; min-height:40px; }
.field-help { margin:7px 0 14px; }
.advanced-settings { border-top:1px solid var(--border); padding-top:12px; }
summary { cursor:pointer; font-size:12px; color:var(--muted); }
summary:hover { color:var(--text); }
.advanced-settings summary { color:var(--text); }
.advanced-settings summary span { margin-left:6px; font-size:11px; }
.advanced-fields { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:12px; margin-top:12px; }
.save-settings { margin-top:18px; }
.save-settings .btn { font-size:13px; }
.save-settings p { margin:8px 0 0; }
.measured-summary { display:grid; grid-template-columns:1.4fr 1fr .8fr; gap:14px; margin:0; padding-bottom:16px; border-bottom:1px solid var(--border); }
.measured-summary>div, .diagnostic-grid>div { min-width:0; }
dt { color:var(--muted); font-size:12px; }
dd { margin:6px 0 0; font-size:13px; font-weight:500; overflow-wrap:anywhere; }
.resolution-metric dd { color:var(--accent); font-size:18px; line-height:1.35; font-weight:600; }
.diagnostic-grid { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:14px 18px; margin:14px 0; }
.stream-details { border-top:1px solid var(--border); padding-top:12px; }
.xiaomi-diagnostics p { font-size:12px; line-height:1.7; overflow-wrap:anywhere; }
.diagnostic-feedback { padding:10px 12px; border-radius:8px; background:color-mix(in srgb,currentColor 6%,transparent); font-size:12px; margin:12px 0; overflow-wrap:anywhere; }
.quality-probe { margin-top:20px; padding-top:18px; border-top:1px solid var(--border); }
.quality-probe h4 { font-size:14px; }
.probe-caution { margin:8px 0; }
.probe-help { margin:8px 0 0; }
.probe-progress { margin-top:16px; }
.probe-progress progress { width:100%; height:8px; margin-top:12px; accent-color:var(--accent); }
.probe-table-wrapper { overflow-x:auto; margin-top:12px; border:1px solid var(--border); border-radius:8px; }
.probe-table { width:100%; min-width:1020px; border-collapse:collapse; font-size:12px; text-align:left; }
.probe-table caption { text-align:left; font-weight:600; padding:12px; }
.probe-table th, .probe-table td { padding:10px 12px; border-bottom:1px solid var(--border); vertical-align:top; }
.probe-table thead { background:var(--panel-alt); color:var(--muted); }
.probe-table small { display:block; max-width:240px; color:var(--muted); margin-top:5px; line-height:1.5; }
.probe-table .btn { white-space:nowrap; }
.error { color:var(--danger); }.success { color:var(--ok); }.notice { color:var(--warn); }
@container(max-width:800px) {
  .diagnostic-workspace { grid-template-columns:minmax(0,1fr); gap:14px; }
}
@container(max-width:540px) {
  .relay-chain { grid-template-columns:minmax(0,1fr); gap:0; margin:16px 0; }
  .chain-step { padding:12px; gap:4px; }
  .chain-arrow { justify-self:center; transform:rotate(90deg); line-height:1.2; }
  .diagnostic-panel { padding:14px; }
  .advanced-fields { grid-template-columns:minmax(0,1fr); }
  .measured-summary { grid-template-columns:repeat(2,minmax(0,1fr)); }
  .resolution-metric { grid-column:1 / -1; }
  .diagnostic-heading>.diagnostic-actions { width:100%; }
  .quality-field .select, .quality-field .input { min-height:44px; font-size:16px; }
}
</style>
