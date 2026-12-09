<template>
  <section class="card preset-probe" aria-label="设备预置位能力检测" :aria-busy="busy">
    <div class="probe-heading">
      <div>
        <h3>设备预置位能力检测</h3>
        <p class="muted">直接查询当前摄像头向米家接口暴露的已保存位置，不使用本地预置位列表判断。</p>
      </div>
      <button class="btn" :disabled="busy || !stream.enabled" @click="check">
        {{ busy ? '正在检测…' : '检测预置位支持' }}
      </button>
    </div>

    <p class="muted probe-note">此项测试只读查询，不转动摄像头，不修改设备预置位、标定、录像或分析会话。</p>
    <p v-if="!stream.enabled" class="probe-message warning">请先启用并连接此摄像头，再进行检测。</p>
    <p v-if="busy" class="probe-message" role="status">正在查询设备预置位，通常需要几秒钟…</p>
    <div v-if="error" class="probe-message error" role="alert">
      <strong>本次检测未完成，尚无法判断设备是否支持。</strong>
      <p>{{ error }}</p>
    </div>

    <div v-if="result" class="probe-result" aria-live="polite">
      <div :class="['probe-message', result.status === 'supported' ? 'success' : 'warning']" role="status">
        <strong>{{ conclusion }}</strong>
        <p>{{ result.message }}</p>
      </div>
      <dl class="probe-meta">
        <div><dt>接入型号</dt><dd>{{ result.model || '接入配置未提供' }}</dd></div>
        <div><dt>检测时间</dt><dd>{{ checkedAt }}</dd></div>
        <div><dt>检测方式</dt><dd>米家设备预置位列表查询</dd></div>
      </dl>
      <dl class="capability-grid" aria-label="各项预置位能力">
        <div v-for="capability in capabilityItems" :key="capability.key">
          <dt>{{ capability.label }}</dt>
          <dd>{{ capabilityLabel(capability.key) }}</dd>
        </div>
      </dl>

      <div v-if="result.presets.length" class="device-presets">
        <h4>设备返回的位置（{{ result.presets.length }}）</h4>
        <ul>
          <li v-for="(preset, index) in result.presets" :key="`${preset.token}-${index}`">
            <span>{{ preset.name || '未命名位置' }}</span>
            <span class="muted preset-token">设备位置 ID：<code>{{ preset.token }}</code></span>
          </li>
        </ul>
      </div>
      <p v-else class="muted probe-note">本次未读到已保存的位置；空列表不等于摄像头不支持预置位。</p>
      <ul v-if="result.warnings.length" class="probe-warnings">
        <li v-for="(warning, index) in result.warnings" :key="index">{{ warning }}</li>
      </ul>
      <p class="muted probe-note">读到位置仅说明当前接口暴露了预置位；实际回位、保存和删除仍需另行验证，本次不会执行这些操作。</p>
    </div>

    <p v-if="!busy && (error || result && result.status !== 'supported')" class="probe-guidance">
      若米家 App 提供“收藏点／常看位置”，可先在 App 中保存一个临时位置并确认能够回位，再重新检测。接口未开放、设备离线或认证失败，都不能据此判定硬件不支持。
    </p>
    <p class="muted probe-note">本次仅验证米家接口；当前尚未绑定单台设备的 ONVIF 能力不在检测范围内。</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { StreamItem } from '../api/client'
import { presetProbeAPI, type PresetProbeResult } from '../api/presetProbe'

const props = defineProps<{ stream: StreamItem }>()
const busy = ref(false)
const error = ref('')
const result = ref<PresetProbeResult | null>(null)
let controller: AbortController | undefined
let timeout: ReturnType<typeof setTimeout> | undefined
let sequence = 0
let alive = true
const capabilityItems = [
  { key: 'list', label: '读取设备位置' },
  { key: 'goto', label: '转到设备位置' },
  { key: 'set', label: '保存设备位置' },
  { key: 'remove', label: '删除设备位置' },
] as const
type CapabilityKey = typeof capabilityItems[number]['key']
const conclusion = computed(() => {
  if (result.value?.status === 'supported') return '已读到设备预置位'
  if (result.value?.status === 'unsupported') return '当前检测接口未提供预置位'
  return '尚无法判断设备是否支持预置位'
})
const checkedAt = computed(() => {
  const date = new Date(result.value?.checked_at || '')
  return Number.isFinite(date.getTime()) ? date.toLocaleString('zh-CN', { hour12: false }) : '设备未提供'
})
function capabilityLabel(key: CapabilityKey) {
  const state = result.value?.capabilities[key]
  if (state === 'supported') return key === 'list' ? '接口可读' : '接口声明支持（未实测）'
  return state === 'unsupported' ? '当前接口未提供' : '尚未验证'
}
function clearRequest() {
  controller?.abort()
  controller = undefined
  if (timeout !== undefined) clearTimeout(timeout)
  timeout = undefined
}
function reset() {
  ++sequence
  clearRequest()
  busy.value = false
  error.value = ''
  result.value = null
}
watch(() => [props.stream.id, props.stream.internal_rtsp_url, props.stream.enabled], reset, { flush: 'sync' })

async function check() {
  if (busy.value || !props.stream.enabled || !props.stream.id || !alive) return
  const request = ++sequence
  const streamID = props.stream.id
  clearRequest()
  const activeController = new AbortController()
  controller = activeController
  let timedOut = false
  timeout = setTimeout(() => { timedOut = true; activeController.abort() }, 20000)
  busy.value = true
  result.value = null
  error.value = ''
  try {
    const response = await presetProbeAPI.check(streamID, activeController.signal)
    if (!alive || request !== sequence) return
    if (timedOut) throw new Error('probe timed out')
    if (response.stream_id !== streamID) throw new Error('invalid probe result')
    result.value = response
  } catch (cause) {
    if (!alive || request !== sequence) return
    const status = (cause as { status?: number })?.status
    const code = (cause as { code?: string })?.code
    if (timedOut) error.value = '检测超时，请确认摄像头在线后重试。'
    else if (status === 401 || status === 403) error.value = '登录状态或访问权限已改变，请重新登录后重试。'
    else if (code === 'preset_probe_unavailable') error.value = '预置位检测接口尚未部署或服务版本未同步。请同步更新并重启后端与媒体服务，刷新页面后重试。'
    else if (code === 'stream_not_registered') error.value = '摄像头尚未注册到媒体服务。请在摄像头管理中重新连接此摄像头后重试。'
    else if (code === 'stream_not_found') error.value = '此摄像头已删除或不存在。请刷新设备列表并重新选择摄像头。'
    else if (status === 404) error.value = '检测接口暂不可用，可能是服务版本尚未同步更新，或摄像头已删除。请刷新设备列表，并确认前后端与媒体服务已同步更新后重试。'
    else if (status === 409) error.value = '请先启用并连接摄像头，或等待正在进行的检测完成后重试。'
    else if (status === 429) error.value = '检测刚刚完成或正在进行，请等待5秒后重试。'
    else if (status === 503) error.value = '媒体服务暂不可用，请恢复服务后重试。'
    else error.value = '暂时无法取得可信的检测结果，请检查服务连接后重试。'
  } finally {
    if (alive && request === sequence) {
      clearRequest()
      busy.value = false
    }
  }
}
onBeforeUnmount(() => { alive = false; reset() })
</script>

<style scoped>
.preset-probe { min-width:0; }
.probe-heading { display:flex; justify-content:space-between; align-items:center; gap:12px 16px; flex-wrap:wrap; }
.probe-heading>div { min-width:0; flex:1 1 300px; }
.probe-heading h3 { margin:0; font-size:17px; }
.probe-heading p { margin:5px 0 0; font-size:13px; line-height:1.7; }
.probe-heading .btn { flex:0 0 auto; }
.probe-note, .probe-guidance { font-size:12px; line-height:1.75; margin:12px 0 0; overflow-wrap:anywhere; }
.probe-message { padding:11px 13px; margin:12px 0 0; border:1px solid var(--border); border-radius:8px; font-size:13px; line-height:1.7; overflow-wrap:anywhere; }
.probe-message p { margin:4px 0 0; }
.warning { color:var(--warn); border-color:color-mix(in srgb,var(--warn) 45%,var(--border)); }
.error { color:var(--danger); border-color:color-mix(in srgb,var(--danger) 45%,var(--border)); }
.success { border-color:color-mix(in srgb,var(--accent) 45%,var(--border)); }
.probe-meta, .capability-grid { display:grid; gap:12px; margin:16px 0; }
.probe-meta { grid-template-columns:repeat(3,minmax(0,1fr)); }
.capability-grid { grid-template-columns:repeat(4,minmax(0,1fr)); }
.probe-meta>div, .capability-grid>div { min-width:0; padding:10px 12px; background:color-mix(in srgb,var(--panel-alt) 45%,var(--panel)); border-radius:8px; }
.probe-meta dt, .capability-grid dt { font-size:12px; color:var(--muted); }
.probe-meta dd, .capability-grid dd { margin:5px 0 0; font-size:13px; overflow-wrap:anywhere; }
.device-presets h4 { font-size:13px; margin:16px 0 8px; }
.device-presets ul { list-style:none; padding:0; margin:0; display:grid; gap:8px; }
.device-presets li { display:flex; justify-content:space-between; flex-wrap:wrap; gap:5px 16px; padding:9px 12px; border:1px solid var(--border); border-radius:8px; font-size:13px; overflow-wrap:anywhere; }
.device-presets li>span { min-width:0; }
.preset-token { font-size:12px; }
.preset-token code { overflow-wrap:anywhere; }
.probe-warnings { font-size:12px; color:var(--muted); line-height:1.75; padding-left:20px; overflow-wrap:anywhere; }
@media(max-width:780px) { .capability-grid { grid-template-columns:repeat(2,minmax(0,1fr)); }.probe-meta { grid-template-columns:minmax(0,1fr); } }
@media(max-width:420px) { .probe-heading .btn { width:100%; }.capability-grid { grid-template-columns:minmax(0,1fr); } }
</style>
