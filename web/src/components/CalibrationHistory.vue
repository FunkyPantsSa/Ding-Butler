<template>
  <section id="calibration-history" class="card cal-history" aria-labelledby="calibration-history-title">
    <header class="history-heading">
      <div>
        <h3 id="calibration-history-title">标定版本历史</h3>
        <span v-if="items.length" class="muted">{{ items.length }} 个版本</span>
      </div>
      <div class="history-actions">
        <button class="btn mini-btn" type="button" :disabled="actionDisabled || items.length < 2" @click="openConfirmation('cleanup', $event)">批量清理</button>
        <button class="btn mini-btn" type="button" :disabled="loading || mutating || busy || !streamId" @click="load">{{ loading ? '加载中…' : '刷新历史' }}</button>
      </div>
    </header>

    <p v-if="operationMessage || publicationMessage" class="history-message" role="status">{{ publicationMessage || operationMessage }}</p>
    <p v-if="error || publicationError" class="history-error" role="alert">{{ publicationError || error }}</p>
    <p v-if="loading && !items.length" class="muted" role="status">正在加载标定历史…</p>
    <p v-else-if="!streamId" class="muted">请先选择摄像头。</p>
    <p v-else-if="!items.length && !error" class="muted">该摄像头还没有保存过标定版本。</p>

    <div v-if="confirmation" class="history-confirmation" aria-labelledby="history-confirmation-title" role="region">
      <strong id="history-confirmation-title" ref="confirmationTitle" tabindex="-1">
        {{ confirmation.kind === 'cleanup' ? '批量清理历史版本' : confirmation.kind === 'delete' ? `删除版本 v${confirmation.item.version}` : `使用版本 v${confirmation.item.version}` }}
      </strong>
      <template v-if="confirmation.kind === 'cleanup'">
        <div class="history-actions">
          <label for="history-keep">保留版本</label>
          <select id="history-keep" v-model.number="keepCount" :disabled="mutating">
            <option :value="5">最近 5 个</option>
            <option :value="3">最近 3 个</option>
            <option :value="10">最近 10 个</option>
            <option :value="1">仅当前版本</option>
          </select>
        </div>
        <p v-if="cleanupItems.length" class="muted">将删除 {{ cleanupItems.length }} 条版本记录（{{ cleanupRange }}）。删除后无法恢复。</p>
        <p v-else class="muted">没有符合条件的旧版本。</p>
      </template>
      <p v-else-if="confirmation.kind === 'delete'" class="muted">删除后无法恢复。当前配置和底图文件会保留。</p>
      <p v-else class="muted">会复制旧版区域、预置位和底图，发布为新版本，并替换编辑器内未保存的修改。请确认摄像头画面与旧版底图一致。</p>
      <div class="history-actions">
        <button class="btn mini-btn" type="button" :disabled="mutating" @click="closeConfirmation()">取消</button>
        <button :class="['btn', 'mini-btn', confirmation.kind === 'restore' ? 'btn-primary' : 'btn-danger']" type="button"
          :disabled="actionDisabled || (confirmation.kind === 'cleanup' && !cleanupItems.length)" @click="confirmAction">
          {{ mutating ? '处理中…' : confirmation.kind === 'restore' ? '确认发布' : confirmation.kind === 'cleanup' ? '确认清理' : '确认删除' }}
        </button>
      </div>
    </div>

    <div v-if="selected" class="history-layout">
      <ul class="version-list" aria-label="版本列表">
        <li v-for="item in items" :key="item.version">
          <button type="button" class="version-button" :class="{ 'version-selected': item.version === selected.version }"
            :aria-pressed="item.version === selected.version" @click="selectVersion(item.version)">
            <span class="version-name">
              <strong>v{{ item.version }}</strong>
              <span v-if="item.version === current?.version" class="badge badge-low">当前配置</span>
            </span>
            <span class="muted">{{ formatTime(item.created_at) }}</span>
          </button>
        </li>
      </ul>

      <div class="history-detail">
        <header class="detail-heading">
          <h4>版本 v{{ selected.version }}</h4>
          <div v-if="selected.version !== current?.version" class="history-actions">
            <button class="btn mini-btn" type="button" :aria-pressed="comparing" @click="comparing = !comparing">{{ comparing ? '结束对比' : '与当前对比' }}</button>
            <button class="btn mini-btn history-delete" type="button" :disabled="actionDisabled" @click="openConfirmation('delete', $event, selected)">删除版本</button>
            <button class="btn btn-primary mini-btn" type="button" :disabled="actionDisabled || !canRestore" @click="openConfirmation('restore', $event, selected)">{{ busy ? '发布中…' : '使用此版本' }}</button>
          </div>
        </header>
        <div class="history-previews" :class="{ 'is-comparing': previews.length > 1 }">
          <figure v-for="item in previews" :key="item.version" class="history-preview">
            <figcaption>
              <strong v-if="previews.length > 1">{{ item.version === current?.version ? '当前配置' : '历史版本' }} v{{ item.version }}</strong>
              <span class="muted">预置位 #{{ item.preset_id }} · {{ item.resolution_w }} × {{ item.resolution_h }} · {{ zoneCount(item) }} 个区域</span>
            </figcaption>
            <div class="history-canvas" :style="{ aspectRatio: imageRatio(item) }">
              <img v-if="item.snapshot_url && !failedImages[item.snapshot_url]" :src="item.snapshot_url" alt="该版本保存时的摄像头底图"
                @load="onImageLoad(item.snapshot_url, $event)" @error="failedImages[item.snapshot_url] = true" />
              <svg viewBox="0 0 1 1" preserveAspectRatio="none" role="img" aria-label="标定区域轮廓">
                <template v-for="(zones, key) in item.polygons || {}" :key="key">
                  <polygon v-for="(zone, index) in zones" :key="zone.id || index" :points="points(zone.points)"
                    :fill="zoneColor(String(key), 0.24)" :stroke="zoneColor(String(key), 0.95)" stroke-width="0.005"
                    :stroke-dasharray="zone.enabled === false ? '0.015 0.01' : undefined" />
                </template>
              </svg>
              <span v-if="!item.snapshot_url || failedImages[item.snapshot_url]" class="history-image-note">
                {{ item.snapshot_url ? '底图加载失败' : '此版本没有保存底图' }}
              </span>
            </div>
            <ul v-if="zoneCount(item)" class="zone-summary">
              <li v-for="(zones, key) in item.polygons || {}" v-show="zones.length" :key="key">
                <span class="zone-dot" :style="{ backgroundColor: zoneColor(String(key), 0.95) }" aria-hidden="true"></span>
                <strong>{{ zoneLabel(String(key)) }}</strong>
                <span>{{ zones.map(zone => (zone.name || '未命名区域') + (zone.enabled === false ? '（已停用）' : '')).join('、') }}</span>
              </li>
            </ul>
          </figure>
        </div>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { api, type CalibrationVersion } from '../api/client'

const props = defineProps<{
  streamId: string
  refreshKey?: number
  busy?: boolean
  canRestore: boolean
  publicationMessage?: string
  publicationError?: string
  zoneLabel: (key: string) => string
  zoneColor: (key: string, alpha: number) => string
}>()
const emit = defineEmits<{
  restore: [item: CalibrationVersion, currentVersion: number]
  clearPublication: []
}>()

type Confirmation = { kind: 'cleanup' } | { kind: 'delete' | 'restore'; item: CalibrationVersion; currentVersion: number }

const items = ref<CalibrationVersion[]>([])
const selectedVersion = ref<number>()
const comparing = ref(false)
const loading = ref(false)
const mutating = ref(false)
const error = ref('')
const operationMessage = ref('')
const confirmation = ref<Confirmation | null>(null)
const confirmationTitle = ref<HTMLElement | null>(null)
const keepCount = ref(5)
const imageRatios = ref<Record<string, string>>({})
const failedImages = ref<Record<string, boolean>>({})
let requestSequence = 0
let cameraSequence = 0
let mounted = true
let controller: AbortController | null = null
let confirmationTrigger: HTMLElement | null = null

const current = computed(() => items.value[0])
const selected = computed(() => items.value.find(item => item.version === selectedVersion.value) || current.value)
const previews = computed(() => {
  if (!selected.value) return []
  if (comparing.value && current.value && selected.value.version !== current.value.version) return [selected.value, current.value]
  return [selected.value]
})
const actionDisabled = computed(() => loading.value || mutating.value || props.busy || !props.streamId)
const cleanupItems = computed(() => items.value.slice(keepCount.value))
const cleanupRange = computed(() => {
  const versions = cleanupItems.value
  if (versions.length <= 1) return versions.length ? `v${versions[0].version}` : ''
  return `v${versions[versions.length - 1].version} 至 v${versions[0].version}`
})

async function load() {
  if (!mounted) return
  const streamId = props.streamId
  const sequence = ++requestSequence
  controller?.abort()
  controller = null
  error.value = ''
  if (!streamId) {
    loading.value = false
    return
  }
  loading.value = true
  failedImages.value = {}
  controller = new AbortController()
  try {
    const response = await api.getStreamCalibrations(streamId, controller.signal)
    if (!mounted || sequence !== requestSequence || streamId !== props.streamId) return
    const previousCurrent = current.value?.version
    items.value = [...(response.items || [])].sort((a, b) => b.version - a.version)
    if (selectedVersion.value === previousCurrent || !items.value.some(item => item.version === selectedVersion.value)) {
      selectedVersion.value = current.value?.version
    }
  } catch {
    if (mounted && sequence === requestSequence && streamId === props.streamId) error.value = '加载标定历史失败，请重试。'
  } finally {
    if (mounted && sequence === requestSequence) loading.value = false
  }
}

watch(() => [props.streamId, props.refreshKey] as const, ([id], previous) => {
  if (id !== previous?.[0]) {
    cameraSequence++
    items.value = []
    selectedVersion.value = undefined
    comparing.value = false
    confirmation.value = null
    confirmationTrigger = null
    operationMessage.value = ''
    mutating.value = false
    imageRatios.value = {}
  } else if (!mutating.value) {
    closeConfirmation(false)
  }
  void load()
}, { immediate: true })
onUnmounted(() => { mounted = false; requestSequence++; controller?.abort() })

function selectVersion(version: number) {
  if (mutating.value) return
  selectedVersion.value = version
  if (version === current.value?.version) comparing.value = false
  closeConfirmation(false)
}

function openConfirmation(kind: 'cleanup' | 'delete' | 'restore', event: Event, item?: CalibrationVersion) {
  if (actionDisabled.value || !current.value) return
  if (kind === 'cleanup') {
    if (items.value.length < 2) return
    keepCount.value = items.value.length > 5 ? 5 : 3
    confirmation.value = { kind }
  } else {
    if (!item || item.version === current.value.version || (kind === 'restore' && !props.canRestore)) return
    confirmation.value = { kind, item, currentVersion: current.value.version }
  }
  confirmationTrigger = event.currentTarget as HTMLElement | null
  error.value = ''
  operationMessage.value = ''
  emit('clearPublication')
  void nextTick(() => confirmationTitle.value?.focus())
}

function closeConfirmation(returnFocus = true) {
  confirmation.value = null
  if (returnFocus) confirmationTrigger?.focus()
  confirmationTrigger = null
}

async function confirmAction() {
  const action = confirmation.value
  if (!action || actionDisabled.value) return
  if (action.kind === 'restore') {
    if (!props.canRestore) return
    closeConfirmation()
    emit('restore', action.item, action.currentVersion)
    return
  }

  const streamId = props.streamId
  const sequence = cameraSequence
  const cutoff = items.value[keepCount.value - 1]?.version
  if (action.kind === 'cleanup' && (!cleanupItems.value.length || !cutoff)) return
  mutating.value = true
  error.value = ''
  try {
    if (action.kind === 'delete') {
      await api.deleteCalibrationVersion(streamId, action.item.version)
      if (!mounted || sequence !== cameraSequence || streamId !== props.streamId) return
      items.value = items.value.filter(item => item.version !== action.item.version)
      operationMessage.value = `已删除版本 v${action.item.version}。`
    } else {
      const response = await api.cleanupCalibrationVersions(streamId, cutoff)
      if (!mounted || sequence !== cameraSequence || streamId !== props.streamId) return
      items.value = items.value.filter(item => item.version >= cutoff)
      operationMessage.value = `已清理 ${response.deleted_count} 个历史版本。`
    }
    closeConfirmation(action.kind === 'cleanup')
    await load()
  } catch (err) {
    if (mounted && sequence === cameraSequence && streamId === props.streamId) {
      error.value = err instanceof Error ? err.message : '标定版本操作失败，请重试。'
    }
  } finally {
    if (mounted && sequence === cameraSequence && streamId === props.streamId) mutating.value = false
  }
}

function formatTime(value: number) {
  return value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '时间未知'
}

function points(value?: number[][]) {
  return (value || []).map((point) => `${point[0]},${point[1]}`).join(' ')
}

function zoneCount(item: CalibrationVersion) {
  return Object.values(item.polygons || {}).reduce((sum, zones) => sum + zones.length, 0)
}

function imageRatio(item: CalibrationVersion) {
  return (item.snapshot_url && imageRatios.value[item.snapshot_url]) || `${item.resolution_w || 16} / ${item.resolution_h || 9}`
}

function onImageLoad(url: string, event: Event) {
  const image = event.target as HTMLImageElement
  if (image.naturalWidth && image.naturalHeight) imageRatios.value[url] = `${image.naturalWidth} / ${image.naturalHeight}`
}
</script>

<style scoped>
.cal-history { scroll-margin-top: 16px; }
.history-heading, .detail-heading { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px 16px; }
.history-heading { margin-bottom: 14px; }
.history-heading h3, .detail-heading h4 { margin: 0; }
.history-heading .muted { font-size: 13px; }
.history-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.history-actions .mini-btn { padding-inline: 11px; }
.history-actions select { background: var(--bg); border: 1px solid var(--border-strong); border-radius: 8px; padding: 5px 8px; }
.history-layout { display: grid; grid-template-columns: minmax(148px, 195px) minmax(0, 1fr); gap: 16px; align-items: start; }
.version-list { list-style: none; display: grid; gap: 6px; margin: 0; padding: 6px; max-height: 28rem; overflow: auto; border: 1px solid var(--border); border-radius: 10px; background: var(--bg); }
.version-button { width: 100%; border: 1px solid transparent; border-radius: 7px; padding: 7px 9px; text-align: left; background: transparent; cursor: pointer; }
.version-button:focus-visible { outline-offset: -2px; }
.version-button:hover { background: var(--panel); }
.version-button.version-selected { background: var(--panel-alt); border-color: var(--accent); }
.version-button .muted { display: block; font-size: 12px; }
.version-name { display: flex; align-items: center; justify-content: space-between; gap: 4px 8px; flex-wrap: wrap; }
.history-detail { min-width: 0; padding: 12px; border: 1px solid var(--border); border-radius: 10px; }
.history-delete { color: var(--danger); }
.history-previews { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; margin-top: 10px; }
.history-previews.is-comparing { grid-template-columns: repeat(2, minmax(0, 1fr)); }
.history-preview { min-width: 0; margin: 0; }
.history-preview figcaption { display: grid; gap: 2px; margin-bottom: 8px; font-size: 13px; }
.history-canvas { position: relative; background: var(--media-background); border: 1px solid var(--border); border-radius: 8px; overflow: hidden; }
.history-previews:not(.is-comparing) .history-canvas { max-width: 720px; }
.history-canvas img, .history-canvas svg { position: absolute; inset: 0; width: 100%; height: 100%; }
.history-canvas img { object-fit: contain; }
.history-image-note { position: absolute; bottom: 8px; left: 8px; padding: 3px 7px; border-radius: 5px; background: var(--bg); color: var(--muted); font-size: 12px; }
.zone-summary { display: grid; gap: 5px; list-style: none; margin: 10px 0 0; padding: 0; font-size: 13px; }
.zone-summary li { display: flex; flex-wrap: wrap; gap: 6px 8px; align-items: baseline; }
.zone-dot { flex: none; width: 7px; height: 7px; border-radius: 50%; }
.history-confirmation, .history-message, .history-error { margin: 0 0 12px; padding: 10px 12px; border: 1px solid var(--border-strong); border-radius: 8px; background: var(--bg); }
.history-confirmation { display: grid; gap: 7px; }
.history-confirmation p { margin: 0; }
.history-message { color: var(--text); }
.history-error { color: var(--danger); }
@media (max-width: 760px) {
  .history-layout { grid-template-columns: minmax(0, 1fr); gap: 10px; }
  .version-list { grid-template-columns: repeat(auto-fit, minmax(min(100%, 128px), 1fr)); max-height: 10rem; }
}
@media (max-width: 520px) {
  .history-previews.is-comparing { grid-template-columns: minmax(0, 1fr); }
  .history-actions .btn { min-height: 44px; }
}
</style>
