<template>
  <div class="calibration-page">
    <RouterLink v-if="route.query.from === 'rule'" class="btn return-rule" :to="{ name: 'alert-rules' }">‹ 返回规则编辑</RouterLink>
    <section class="card editor-card" aria-labelledby="calibration-title">
      <div class="top-bar">
        <div class="editor-heading">
          <h2 id="calibration-title">区域标定</h2>
          <div class="row">
            <span class="muted">{{ calVersion ? `当前版本: v${calVersion}` : '尚无已保存版本' }}</span>
            <span v-if="retryPending" class="badge badge-medium">标定已保存，待自动重试</span>
            <span v-else-if="stale" class="badge badge-medium">⚠️ 需要重新标定</span>
          </div>
        </div>
        <label class="camera-picker" for="calibration-camera">
          <span class="muted">摄像头</span>
          <select id="calibration-camera" v-model="streamId" class="select" :disabled="saving || !store.streams.length" @change="selectSavedRegion(streamId)">
            <option v-if="!store.streams.length" value="">暂无摄像头</option>
            <option v-for="s in store.streams" :key="s.id" :value="s.id">{{ s.name }}</option>
          </select>
        </label>
      </div>

      <p v-if="zoneTypesLoadError" class="type-error" role="alert">{{ zoneTypesLoadError }} <button class="btn" @click="loadZoneTypes">重试区域类型</button></p>
      <div ref="editorRef" class="cal-grid" tabindex="-1" aria-label="当前摄像头区域标定编辑器">
        <div class="editor-preview">
          <div class="preview-toolbar">
            <strong>{{ livePreview ? '实时画面' : '标定画面' }}</strong>
            <div class="row">
              <button v-if="!livePreview" class="btn" :disabled="!streamId || loading || saving" @click="refreshSnapshot">刷新底图</button>
              <button :class="['btn', livePreview ? 'btn-primary' : '']" :aria-pressed="livePreview" :disabled="!streamId || loading || saving" @click="toggleLivePreview">{{ livePreview ? '关闭实时预览' : '实时预览' }}</button>
            </div>
          </div>
          <div class="canvas-wrap" :style="{ aspectRatio: `${imageSize.width} / ${imageSize.height}` }" @click="addPoint">
            <img v-if="livePreview ? frameUrl : snapUrl" :key="streamId" :src="livePreview ? frameUrl : snapUrl" :data-stream-id="streamId" class="bg-img" @load="onBaseImageLoaded" @error="imgLoaded = false" alt="摄像头标定画面" />
            <svg viewBox="0 0 1 1" preserveAspectRatio="none" class="overlay-svg">
              <template v-for="(zones, key) in polygons" :key="key">
                <polygon
                  v-for="(z, idx) in zones"
                  :key="idx"
                  :points="z.points.map((p: number[]) => `${p[0]},${p[1]}`).join(' ')"
                  :fill="zoneColor(String(key), 0.22)"
                  :stroke="zoneColor(String(key), 0.9)"
                  stroke-width="0.005"
                />
              </template>
              <polygon
                v-if="draftPoints.length >= 2"
                :points="draftPoints.map((p) => `${p[0]},${p[1]}`).join(' ')"
                fill="rgba(56,189,248,0.25)"
                stroke="#38bdf8"
                stroke-width="0.006"
              />
              <circle
                v-for="(p, i) in draftPoints"
                :key="i"
                :cx="p[0]"
                :cy="p[1]"
                r="0.012"
                fill="#38bdf8"
              />
            </svg>
            <span v-if="!imgLoaded" class="editor-image-note muted">{{ loading ? '正在加载标定…' : !streamId ? '请选择摄像头' : livePreview ? '正在等候实时画面…' : '底图未就绪，可刷新底图或开启实时预览' }}</span>
          </div>
          <p class="muted preview-help">点击画面添加顶点。保存标定时会尝试抓取底图存档。</p>
        </div>

        <fieldset class="tools-col" :disabled="saving">
          <strong>区域编辑</strong>
          <label class="muted" for="calibration-zone-type">区域类型</label>
          <div class="row type-picker">
            <select id="calibration-zone-type" v-model="zoneType" class="select">
              <option v-for="type in zoneTypes" :key="type.key" :value="type.key">{{ type.label }}</option>
            </select>
            <button class="btn" @click="openZoneTypeSettings">管理类型</button>
          </div>
          <label class="muted" for="calibration-zone-name">区域名称</label>
          <input id="calibration-zone-name" v-model="zoneName" placeholder="给这个区域命名，例如：客厅沙发" class="input" aria-label="区域名称" />
          <div v-if="showZoneTypeSettings" class="type-settings">
            <div class="type-settings-head">
              <div><strong>区域类型设置</strong><div class="muted">预设类型保留告警用途；自定义类型可用于自己的区域分类。</div></div>
              <button class="btn" @click="closeZoneTypeSettings">关闭</button>
            </div>
            <div v-for="type in zoneTypeDraft" :key="type.key" class="type-setting-row">
              <input v-model="type.label" class="input" :aria-label="`${type.label || '区域类型'}名称`" maxlength="40" />
              <span v-if="type.builtin" class="muted">预设</span>
              <button v-else class="btn" :disabled="zoneTypeInUse(type.key)" :title="zoneTypeInUse(type.key) ? '请先删除所有摄像头中属于此类型的区域' : '删除类型'" @click="removeZoneType(type.key)">删除</button>
            </div>
            <div class="row add-type-row">
              <input v-model="newZoneTypeName" class="input" placeholder="新增类型名称，例如：猫砂盆" maxlength="40" @keydown.enter.prevent="addZoneType" />
              <button class="btn" @click="addZoneType" :disabled="!newZoneTypeName.trim()">添加类型</button>
            </div>
            <p v-if="zoneTypeSettingsError" class="type-error" role="alert">{{ zoneTypeSettingsError }}</p>
            <div class="row type-settings-actions">
              <button class="btn btn-primary" :disabled="zoneTypesSaving" @click="saveZoneTypeSettings">{{ zoneTypesSaving ? '保存中…' : '保存类型设置' }}</button>
              <span v-if="zoneTypeSettingsSaved" class="badge badge-ok">已保存</span>
            </div>
          </div>
          <div class="row">
            <label class="muted" for="calibration-preset">预置位 ID</label>
            <input id="calibration-preset" type="number" v-model.number="presetId" class="input preset-input" min="0" />
          </div>
          <div class="row">
            <button class="btn" @click="finishPolygon" :disabled="draftPoints.length < 3">完成多边形 ({{ draftPoints.length }}点)</button>
            <button class="btn" @click="draftPoints = []">清空草稿</button>
          </div>
          <div v-for="(zones, key) in polygons" :key="key" class="zone-group">
            <strong v-if="zones.length">{{ zoneLabel(String(key)) }}</strong>
            <div v-for="(z, idx) in zones" :key="idx" class="zone-item">
              <span>{{ z.name || '未命名区域' }} ({{ z.points.length }}点)</span>
              <button class="btn" @click="zones.splice(idx, 1)">删除</button>
            </div>
          </div>
          <div class="row editor-actions">
            <button class="btn btn-primary" :disabled="!canPublish" @click="save()">{{ saving ? '发布中…' : '保存并下发新版本标定' }}</button>
            <button class="btn" @click="clearAll">清空区域</button>
          </div>
          <div v-if="savedMsg && !restoreFrom" :class="['badge', stale ? 'badge-medium' : 'badge-ok']" role="status">{{ savedMsg }}</div>
          <div v-if="loadError && !restoreFrom" class="type-error" role="alert">{{ loadError }}</div>
        </fieldset>
      </div>
    </section>

    <CalibrationHistory :stream-id="streamId" :refresh-key="historyRevision" :busy="saving" :can-restore="canPublish"
      :zone-label="zoneLabel" :zone-color="zoneColor" :publication-message="restoreFrom ? savedMsg : ''"
      :publication-error="restoreFrom ? loadError : ''" @restore="save" @clear-publication="clearRestoreFeedback" />

    <details class="card saved-regions">
      <summary>已保存的区域（全部流）</summary>
      <p class="muted">点击卡片，切换到对应摄像头并在上方编辑已保存的区域。</p>
      <div v-if="!store.streams.length" class="muted">暂无摄像头，请先到摄像头管理页添加</div>
      <div v-else class="reg-grid">
        <div v-for="s in store.streams" :key="s.id" :class="['reg-card', { selected: s.id === streamId }]" role="button" :tabindex="saving ? -1 : 0" :aria-pressed="s.id === streamId" :aria-disabled="saving" :aria-label="`编辑 ${s.name} 的标定区域`" @click="selectSavedRegion(s.id)" @keydown.enter.prevent="selectSavedRegion(s.id)" @keydown.space.prevent="selectSavedRegion(s.id)">
          <div class="reg-head">
            <strong>{{ s.name }}</strong>
            <span class="muted" style="font-size:12px">({{ s.id }})</span>
            <span v-if="s.id === streamId && retryPending" class="badge badge-medium">已保存，待自动重试</span>
            <span v-else-if="isStale(s.id)" class="badge badge-medium">⚠️ 标定待更新</span>
          </div>
          <template v-if="curCal(s.id)">
            <div class="muted" style="font-size:12px;margin-bottom:6px">
              v{{ curVersion(s.id) }} · 预置位 #{{ curPreset(s.id) }} · {{ fmtTime(curCreatedAt(s.id)) }}
            </div>
            <div class="canvas-wrap" :style="{ aspectRatio: savedAspectRatio(s.id) }">
              <img v-if="snapUrls[s.id]" :src="snapUrls[s.id]" class="bg-img" @load="onSavedImageLoaded(s.id, $event)" alt="calibration snapshot" />
              <svg viewBox="0 0 1 1" preserveAspectRatio="none" class="overlay-svg">
                <template v-for="key in savedZoneKeys(s.id)" :key="key">
                  <polygon
                    v-for="(z, idx) in curPolygons(s.id, key)"
                    :key="idx"
                    :points="z.points.map((p: number[]) => `${p[0]},${p[1]}`).join(' ')"
                    :fill="zoneColor(key, 0.22)"
                    :stroke="zoneColor(key, 0.9)"
                    stroke-width="0.005"
                  />
                </template>
              </svg>
            </div>
            <div class="muted reg-counts">{{ zoneCounts(s.id) }}</div>
          </template>
          <div v-else class="muted" style="font-size:13px">该流尚未保存标定区域，请在上方绘制</div>
        </div>
      </div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { RouterLink, useRoute } from 'vue-router'
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import { api, type CalibrationVersion } from '../api/client'
import CalibrationHistory from '../components/CalibrationHistory.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const route = useRoute()
const streamId = ref(store.activeStreamId || 'cam1')
const editorRef = ref<HTMLElement | null>(null)
const imageSize = ref({ width: 640, height: 360 })
const savedImageSizes = ref<Record<string, { width: number; height: number }>>({})
const snapUrl = ref('')
const calVersion = ref(0)
const presetId = ref(0)
const stale = ref(false)
const retryPending = ref(false)
const DEFAULT_ZONE_TYPES = [
  { key: 'rest_zones', label: '休息区', builtin: true },
  { key: 'danger_zones', label: '危险区/禁区', builtin: true },
  { key: 'cat_zones', label: '宠物禁区', builtin: true },
  { key: 'bathroom_zones', label: '卫生间区域', builtin: true },
  { key: 'bedroom_zones', label: '卧室区域', builtin: true },
  { key: 'entry_zones', label: '大门区域', builtin: true },
]
const ZONE_TYPES_KEY = 'ding-butler.calibration.zone-types'
type ZoneType = { key: string; label: string; builtin: boolean }
function readZoneTypes(): ZoneType[] {
  try {
    const parsed = JSON.parse(window.localStorage?.getItem(ZONE_TYPES_KEY) || 'null')
    if (!Array.isArray(parsed)) return DEFAULT_ZONE_TYPES.map((item) => ({ ...item }))
    const saved = new Map<string, string>(parsed.filter((item: any) => item && typeof item.key === 'string' && typeof item.label === 'string').map((item: any) => [item.key, item.label.trim()]))
    const builtins = DEFAULT_ZONE_TYPES.map((item) => ({ ...item, label: saved.get(item.key) || item.label }))
    const builtinKeys = new Set(DEFAULT_ZONE_TYPES.map((item) => item.key))
    const custom = parsed
      .filter((item: any) => item && typeof item.key === 'string' && !builtinKeys.has(item.key) && typeof item.label === 'string' && item.label.trim())
      .map((item: any) => ({ key: item.key, label: item.label.trim(), builtin: false }))
    return [...builtins, ...custom.filter((item: ZoneType, index: number, list: ZoneType[]) => list.findIndex((entry) => entry.key === item.key) === index)]
  } catch {
    return DEFAULT_ZONE_TYPES.map((item) => ({ ...item }))
  }
}
const zoneTypes = ref<ZoneType[]>(DEFAULT_ZONE_TYPES.map(item => ({ ...item })))
const zoneTypesLoadError = ref('')
const zoneTypesSaving = ref(false)
const zoneKeys = computed(() => zoneTypes.value.map((item) => item.key))
const polygons = ref<Record<string, any[]>>(emptyPolygons())
const draftPoints = ref<number[][]>([])
const zoneType = ref('danger_zones')
const zoneName = ref('')
const showZoneTypeSettings = ref(false)
const zoneTypeDraft = ref<ZoneType[]>([])
const newZoneTypeName = ref('')
const zoneTypeSettingsError = ref('')
const zoneTypeSettingsSaved = ref(false)
const savedMsg = ref('')
const loading = ref(false)
const saving = ref(false)
const loadedStreamId = ref('')
const loadError = ref('')
const historyRevision = ref(0)
const restoreFrom = ref(0)
const canPublish = computed(() => Boolean(streamId.value && !loading.value && !saving.value && loadedStreamId.value === streamId.value))
let loadSequence = 0
let savedLoadSequence = 0
let snapshotSequence = 0

// 实时预览（单帧 JPEG 轮询，避免长连接泄漏）
const livePreview = ref(false)
const frameUrl = ref('')
const liveTimer = ref<number>()
const frameTimer = ref<number>()
const imgLoaded = ref(false)
let frameBase = ''
let frameGeneration = 0
let frameInFlight = false
let frameController: AbortController | null = null
let frameObjectUrl = ''
let liveTokenSequence = 0
let livePreviewSequence = 0
let mounted = false

// 已保存的区域（全部流）
const calItems = ref<Record<string, any>>({})
const snapUrls = ref<Record<string, string>>({})

function zoneColor(key: string, alpha: number) {
  if (key === 'danger_zones') return `rgba(239, 68, 68, ${alpha})`
  if (key === 'cat_zones') return `rgba(245, 158, 11, ${alpha})`
  if (key === 'bathroom_zones') return `rgba(168, 85, 247, ${alpha})`
  if (key === 'bedroom_zones') return `rgba(56, 189, 248, ${alpha})`
  if (key === 'entry_zones') return `rgba(236, 72, 153, ${alpha})`
  return `rgba(34, 197, 94, ${alpha})`
}

function emptyPolygons() {
  return Object.fromEntries(DEFAULT_ZONE_TYPES.map((item) => [item.key, []])) as Record<string, any[]>
}

function normalizePolygons(value: Record<string, any[]> | undefined) {
  const normalized = emptyPolygons()
  for (const type of zoneTypes.value) normalized[type.key] = Array.isArray(value?.[type.key]) ? [...value[type.key]] : []
  for (const [key, zones] of Object.entries(value || {})) {
    if (Array.isArray(zones)) normalized[key] = [...zones]
  }
  return normalized
}

function mergeUnknownZoneTypes(value: Record<string, any[]> | undefined) {
  const known = new Set(zoneTypes.value.map((item) => item.key))
  const discovered = Object.entries(value || {})
    .filter(([key, zones]) => !known.has(key) && Array.isArray(zones))
    .map(([key]) => ({ key, label: key, builtin: false }))
  if (discovered.length) zoneTypes.value = [...zoneTypes.value, ...discovered]
}

function zoneLabel(key: string) {
  return zoneTypes.value.find((item) => item.key === key)?.label || DEFAULT_ZONE_TYPES.find((item) => item.key === key)?.label || key
}

function savedZoneKeys(id: string) {
  const saved = curCal(id)?.polygons || {}
  return [...new Set([...zoneKeys.value, ...Object.keys(saved)])]
}

function openZoneTypeSettings() {
  zoneTypeDraft.value = zoneTypes.value.map((item) => ({ ...item }))
  newZoneTypeName.value = ''
  zoneTypeSettingsError.value = ''
  zoneTypeSettingsSaved.value = false
  showZoneTypeSettings.value = true
}

function closeZoneTypeSettings() {
  showZoneTypeSettings.value = false
  zoneTypeSettingsError.value = ''
}

function addZoneType() {
  const label = newZoneTypeName.value.trim()
  if (!label) return
  if (zoneTypeDraft.value.some((item) => item.label.trim().toLocaleLowerCase() === label.toLocaleLowerCase())) {
    zoneTypeSettingsError.value = '区域类型名称不能重复。'
    return
  }
  const base = `custom_zones_${Date.now().toString(36)}`
  let key = base
  let suffix = 2
  while (zoneTypeDraft.value.some((item) => item.key === key)) key = `${base}_${suffix++}`
  zoneTypeDraft.value.push({ key, label, builtin: false })
  newZoneTypeName.value = ''
  zoneTypeSettingsError.value = ''
}

function zoneTypeInUse(key: string) {
  if ((polygons.value[key] || []).length) return true
  return Object.values(calItems.value).some((item: any) => (item.calibration?.polygons?.[key] || []).length > 0)
}

function removeZoneType(key: string) {
  if (zoneTypeInUse(key)) return
  zoneTypeDraft.value = zoneTypeDraft.value.filter((item) => item.key !== key)
}

async function loadZoneTypes() {
  zoneTypesLoadError.value = ''
  try {
    const response = await api.getZoneTypes()
    if (!mounted) return
    let types = response.types
    const serverKeys = new Set(types.map(item => item.key))
    const legacy = readZoneTypes().filter(item => !item.builtin && !serverKeys.has(item.key))
    if (legacy.length) {
      const migrated = await api.putZoneTypes([...types, ...legacy])
      if (!mounted) return
      types = migrated.types
    }
    zoneTypes.value = types.map(item => ({ ...item }))
    for (const item of Object.values(calItems.value)) mergeUnknownZoneTypes(item.calibration?.polygons)
    mergeUnknownZoneTypes(polygons.value)
    try { window.localStorage?.removeItem?.(ZONE_TYPES_KEY) } catch {}
  } catch (error: any) {
    if (mounted) zoneTypesLoadError.value = error?.message || '加载服务端区域类型失败。现有多边形仍可编辑，请重试类型同步。'
  }
}

async function saveZoneTypeSettings() {
  if (zoneTypesSaving.value) return
  const labels = zoneTypeDraft.value.map((item) => item.label.trim())
  if (labels.some((label) => !label)) {
    zoneTypeSettingsError.value = '请填写所有区域类型名称。'
    return
  }
  if (new Set(labels.map((label) => label.toLocaleLowerCase())).size !== labels.length) {
    zoneTypeSettingsError.value = '区域类型名称不能重复。'
    return
  }
  zoneTypesSaving.value = true
  zoneTypeSettingsError.value = ''
  try {
    const saved = await api.putZoneTypes(zoneTypeDraft.value.map(item => ({ ...item, label: item.label.trim() })))
    if (!mounted) return
    zoneTypes.value = saved.types
    if (!zoneTypes.value.some((item) => item.key === zoneType.value)) zoneType.value = 'danger_zones'
    polygons.value = normalizePolygons(polygons.value)
    zoneTypeSettingsSaved.value = true
    zoneTypesLoadError.value = ''
    try { window.localStorage?.removeItem?.(ZONE_TYPES_KEY) } catch {}
  } catch (error: any) {
    if (mounted) zoneTypeSettingsError.value = error?.message || '服务端未确认保存区域类型，请重试。'
  } finally {
    if (mounted) zoneTypesSaving.value = false
  }
}

async function selectSavedRegion(id: string) {
  if (saving.value || !store.streams.some((stream) => stream.id === id)) return
  streamId.value = id
  const request = load()
  const sequence = loadSequence
  await request
  if (!mounted || streamId.value !== id || sequence !== loadSequence) return
  await nextTick()
  if (!mounted || streamId.value !== id || sequence !== loadSequence) return
  editorRef.value?.focus({ preventScroll: true })
  editorRef.value?.scrollIntoView({ block: 'start' })
}

function onBaseImageLoaded(event: Event) {
  const image = event.target as HTMLImageElement
  if (image.dataset.streamId !== streamId.value || !image.naturalWidth || !image.naturalHeight) return
  imageSize.value = { width: image.naturalWidth, height: image.naturalHeight }
  imgLoaded.value = true
}

function onSavedImageLoaded(id: string, event: Event) {
  const image = event.target as HTMLImageElement
  if (image.naturalWidth && image.naturalHeight) savedImageSizes.value[id] = { width: image.naturalWidth, height: image.naturalHeight }
}

function savedAspectRatio(id: string) {
  const cal = curCal(id)
  const size = savedImageSizes.value[id]
  return size ? `${size.width} / ${size.height}` : `${cal?.resolution_w || 640} / ${cal?.resolution_h || 360}`
}

async function refreshSnapshot() {
  const stream = streamId.value
  const sequence = ++snapshotSequence
  if (!stream) return
  const res = await api.getSnapshot(stream, 'calibration')
  if (mounted && sequence === snapshotSequence && streamId.value === stream) snapUrl.value = res.snapshot_url
}

async function toggleLivePreview() {
  if (livePreview.value) {
    stopLivePreview()
  } else {
    await startLivePreview()
  }
}

async function startLivePreview() {
  const sequence = ++livePreviewSequence
  livePreview.value = true
  imgLoaded.value = false
  await refreshLiveToken()
  if (!mounted || !livePreview.value || sequence !== livePreviewSequence) return
  liveTimer.value = window.setInterval(refreshLiveToken, 30000)
  frameTimer.value = window.setInterval(frameTick, 800)
}

function stopLivePreview() {
  livePreviewSequence++
  livePreview.value = false
  if (liveTimer.value) {
    clearInterval(liveTimer.value)
    liveTimer.value = undefined
  }
  if (frameTimer.value) {
    clearInterval(frameTimer.value)
    frameTimer.value = undefined
  }
  resetLiveFrame()
}

function frameTick() {
  if (!frameBase || frameInFlight || !mounted || !livePreview.value) return

  const base = frameBase
  const generation = frameGeneration
  const separator = base.includes('?') ? '&' : '?'
  const src = `${base}${separator}_t=${Date.now()}`
  const controller = new AbortController()
  frameController = controller
  frameInFlight = true

  void fetch(src, { cache: 'no-store', signal: controller.signal })
    .then((response) => {
      if (!response.ok) throw new Error(`Frame request failed: ${response.status}`)
      return response.blob()
    })
    .then((blob) => {
      if (mounted && livePreview.value && generation === frameGeneration && base === frameBase) {
        const nextUrl = URL.createObjectURL(blob)
        const previousUrl = frameObjectUrl
        frameObjectUrl = nextUrl
        frameUrl.value = nextUrl
        if (previousUrl) void nextTick(() => URL.revokeObjectURL(previousUrl))
      }
    })
    .catch(() => {
      // The next timer tick retries; aborted requests are expected on stream changes.
    })
    .finally(() => {
      if (frameController === controller) {
        frameController = null
        frameInFlight = false
      }
    })
}

function resetLiveFrame() {
  frameGeneration++
  frameInFlight = false
  if (frameController) {
    frameController.abort()
    frameController = null
  }
  const previousUrl = frameObjectUrl
  frameObjectUrl = ''
  frameBase = ''
  frameUrl.value = ''
  imgLoaded.value = false
  if (previousUrl) void nextTick(() => URL.revokeObjectURL(previousUrl))
}

async function refreshLiveToken() {
  const stream = streamId.value
  const sequence = ++liveTokenSequence
  try {
    const res = await api.getLiveToken(stream)
    if (!mounted || !livePreview.value || sequence !== liveTokenSequence || streamId.value !== stream) return
    frameBase = res.frame_url
    frameTick()
  } catch {
    // token refresh failure is non-fatal; keep the last url
  }
}

async function load() {
  const stream = streamId.value
  const sequence = ++loadSequence
  snapshotSequence++
  loadedStreamId.value = ''
  loading.value = true
  loadError.value = ''
  savedMsg.value = ''
  restoreFrom.value = 0
  snapUrl.value = ''
  imgLoaded.value = false
  calVersion.value = 0
  presetId.value = 0
  stale.value = false
  retryPending.value = false
  imageSize.value = { width: 640, height: 360 }
  clearAll()
  if (livePreview.value) resetLiveFrame()
  if (!stream) {
    loading.value = false
    return
  }
  try {
    const cal = await api.getCalibration(stream)
    if (!mounted || sequence !== loadSequence || streamId.value !== stream) return
    calVersion.value = cal.version || 0
    presetId.value = cal.preset_id || 0
    retryPending.value = Boolean(cal.retry_pending)
    stale.value = Boolean(cal.stale || retryPending.value)
    if (retryPending.value) savedMsg.value = savedCalibrationMessage(calVersion.value, true, true)
    imageSize.value = { width: cal.resolution_w || 640, height: cal.resolution_h || 360 }
    mergeUnknownZoneTypes(cal.polygons)
    polygons.value = {
      ...normalizePolygons(cal.polygons),
    }
    if (cal.snapshot_url) {
      // 后端保存标定时的底图快照优先
      snapUrl.value = cal.snapshot_url
    } else {
      // 兜底：实时抓拍
      try {
        await refreshSnapshot()
      } catch {
        // A missing snapshot must not prevent editing an existing calibration.
      }
    }
    if (!mounted || sequence !== loadSequence || streamId.value !== stream) return
    loadedStreamId.value = stream
    if (livePreview.value) {
      // 切换流时同步刷新实时预览 token
      await refreshLiveToken()
    }
  } catch {
    if (sequence === loadSequence) loadError.value = '加载标定失败，请重新选择摄像头后重试。'
  } finally {
    if (sequence === loadSequence) loading.value = false
  }
}

function addPoint(e: MouseEvent) {
  if (!canPublish.value || !imgLoaded.value) return
  const el = e.currentTarget as HTMLElement
  const rect = el.getBoundingClientRect()
  const x = Number(((e.clientX - rect.left) / rect.width).toFixed(3))
  const y = Number(((e.clientY - rect.top) / rect.height).toFixed(3))
  draftPoints.value.push([x, y])
}

function finishPolygon() {
  if (draftPoints.value.length < 3) return
  if (!polygons.value[zoneType.value]) polygons.value[zoneType.value] = []
  polygons.value[zoneType.value].push({
    id: `zone_${globalThis.crypto?.randomUUID?.() || `${Date.now().toString(36)}_${Math.random().toString(36).slice(2)}`}`,
    enabled: true,
    name: zoneName.value.trim() || `${zoneLabel(zoneType.value)} ${polygons.value[zoneType.value].length + 1}`,
    points: [...draftPoints.value],
  })
  draftPoints.value = []
  zoneName.value = ''
}

function clearAll() {
  draftPoints.value = []
  polygons.value = normalizePolygons(undefined)
}

function fmtTime(ms: number) {
  if (!ms) return '—'
  return new Date(ms).toLocaleString('zh-CN')
}

function curCal(id: string): any {
  return calItems.value[id]?.calibration ?? null
}

function curVersion(id: string) {
  return curCal(id)?.version ?? 0
}

function curPreset(id: string) {
  return curCal(id)?.preset_id ?? 0
}

function curCreatedAt(id: string) {
  return curCal(id)?.created_at ?? 0
}

function curPolygons(id: string, key: string): any[] {
  return curCal(id)?.polygons?.[key] || []
}

function isStale(id: string) {
  return Boolean(calItems.value[id]?.stale)
}

function zoneCounts(id: string) {
  const cal = curCal(id)
  if (!cal) return ''
  return savedZoneKeys(id)
    .map((k) => `${zoneLabel(k)} ${(cal.polygons?.[k] || []).length}`)
    .join(' · ')
}

async function loadSaved() {
  const sequence = ++savedLoadSequence
  await store.loadStreams()
  if (!mounted || sequence !== savedLoadSequence) return
  calItems.value = {}
  snapUrls.value = {}
  try {
    const calRes = await api.getCalibrations()
    if (!mounted || sequence !== savedLoadSequence) return
    for (const item of calRes.items || []) {
      calItems.value[item.stream_id] = item
      mergeUnknownZoneTypes(item.calibration?.polygons)
    }
  } catch {
    if (!mounted || sequence !== savedLoadSequence) return
    calItems.value = {}
  }
  const tasks: Promise<void>[] = []
  for (const s of store.streams) {
    const item = calItems.value[s.id]
    if (!item?.calibration) continue
    const snap = item.snapshot_url || item.calibration?.snapshot_url
    if (snap) {
      // 优先使用保存标定时的底图快照
      snapUrls.value[s.id] = snap
    } else {
      // 兜底：实时抓拍
      tasks.push(
        api
          .getSnapshot(s.id, 'calibration')
          .then((res) => {
            if (mounted && sequence === savedLoadSequence) snapUrls.value[s.id] = res.snapshot_url
          })
          .catch(() => {
            // snapshot fetch failure is non-fatal; leave base image blank
          }),
      )
    }
  }
  await Promise.all(tasks)
}

function savedCalibrationMessage(version: number, pending: boolean, outdated: boolean, source?: CalibrationVersion) {
  const saved = source ? `已将 v${source.version} 保存为 v${version}` : `标定已保存 v${version}`
  if (pending) return `${saved}，分析端尚未生效，系统将自动重试，无需再次保存。`
  if (outdated) return `${saved}，分析端尚未确认生效，请检查标定状态。`
  return source ? `已将 v${source.version} 发布为 v${version}` : `已发布标定 v${version}`
}

function clearRestoreFeedback() {
  if (!restoreFrom.value) return
  restoreFrom.value = 0
  savedMsg.value = ''
  loadError.value = ''
}

async function save(source?: CalibrationVersion, currentVersion = calVersion.value) {
  if (!canPublish.value || (source && source.stream_id !== streamId.value)) return
  const stream = streamId.value
  const sequence = loadSequence
  saving.value = true
  restoreFrom.value = source?.version || 0
  loadError.value = ''
  savedMsg.value = ''
  try {
    let res
    try {
      res = source
        ? await api.restoreCalibrationVersion(stream, source.version, currentVersion)
        : await api.putCalibration(stream, {
          preset_id: presetId.value,
          resolution_w: imageSize.value.width,
          resolution_h: imageSize.value.height,
          polygons: polygons.value,
        })
    } catch (error: any) {
      if (!error?.configurationSaved) throw error
      res = {
        version: Number.isInteger(error.version) ? error.version : currentVersion + 1,
        retry_pending: error.retryPending !== false,
        stale: Boolean(error.stale),
      }
    }
    if (!mounted || streamId.value !== stream || sequence !== loadSequence) return
    if (source) {
      if (livePreview.value) stopLivePreview()
      snapshotSequence++
      if (snapUrl.value !== (source.snapshot_url || '')) imgLoaded.value = false
      snapUrl.value = source.snapshot_url || ''
      imageSize.value = { width: source.resolution_w, height: source.resolution_h }
      presetId.value = source.preset_id
      mergeUnknownZoneTypes(source.polygons)
      polygons.value = normalizePolygons(JSON.parse(JSON.stringify(source.polygons || {})))
      draftPoints.value = []
      zoneName.value = ''
    }
    calVersion.value = res.version
    retryPending.value = Boolean(res.retry_pending)
    stale.value = Boolean(res.stale || retryPending.value)
    historyRevision.value++
    const message = savedCalibrationMessage(res.version, retryPending.value, stale.value, source)
    savedMsg.value = message
    try {
      await loadSaved()
    } catch {
      // The save is confirmed; a failed list refresh must not prompt another save.
    }
    if (!stale.value && !source) {
      setTimeout(() => {
        if (mounted && streamId.value === stream && sequence === loadSequence && savedMsg.value === message) savedMsg.value = ''
      }, 3000)
    }
  } catch (error: any) {
    if (mounted && streamId.value === stream && sequence === loadSequence) loadError.value = error?.message || (source ? '使用历史版本失败，请重试。' : '保存标定失败，请重试。')
  } finally {
    saving.value = false
  }
}

onMounted(async () => {
  mounted = true
  const linked = route.query.stream_id
  if (store.streams.some(stream => stream.id === linked)) streamId.value = String(linked)
  if (!store.streams.some((s) => s.id === streamId.value)) streamId.value = store.activeStream?.id || ''
  await Promise.all([loadZoneTypes(), load()])
  if (!mounted) return
  await loadSaved()
})

onUnmounted(() => {
  mounted = false
  loadSequence++
  savedLoadSequence++
  snapshotSequence++
  liveTokenSequence++
  livePreview.value = false
  if (liveTimer.value) {
    clearInterval(liveTimer.value)
    liveTimer.value = undefined
  }
  if (frameTimer.value) {
    clearInterval(frameTimer.value)
    frameTimer.value = undefined
  }
  resetLiveFrame()
})
</script>

<style scoped>
.return-rule { justify-self: start; grid-column: 1 / -1; }
.calibration-page { display: grid; gap: 16px; }
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px; flex-wrap: wrap; gap: 10px 16px; }
.top-bar > div { min-width: 0; max-width: 100%; overflow-wrap: anywhere; }
.editor-heading h2 { margin: 0 0 4px; }
.camera-picker { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; min-width: 0; }
.camera-picker .select { width: min(240px, 100%); }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; min-width: 0; }
.cal-grid { display: grid; grid-template-columns: minmax(0, 1fr) clamp(260px, 29%, 320px); gap: 16px; align-items: start; scroll-margin-top: 16px; }
.editor-preview { min-width: 0; }
.preview-toolbar { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; margin-bottom: 8px; }
.preview-toolbar .btn { padding-inline: 11px; }
.preview-help { margin: 8px 0 0; }
.canvas-wrap {
  position: relative; aspect-ratio: 16 / 9; background: var(--media-background);
  border: 1px solid var(--border); border-radius: 10px; overflow: hidden; cursor: crosshair;
}
.bg-img { width: 100%; height: 100%; object-fit: contain; display: block; }
.overlay-svg { position: absolute; inset: 0; width: 100%; height: 100%; }
.editor-image-note { position: absolute; bottom: 8px; left: 8px; right: 8px; width: fit-content; padding: 4px 8px; border-radius: 6px; background: var(--bg); pointer-events: none; }
.tools-col { display: flex; flex-direction: column; gap: 9px; min-width: 0; margin: 0; padding: 12px; border: 1px solid var(--border); border-radius: 10px; background: var(--bg); }
.editor-actions { border-top: 1px solid var(--border); padding-top: 10px; }
.editor-actions .btn-primary { flex: 1; }
.preset-input { width: 90px; }
.type-picker { flex-wrap: nowrap; }
.type-picker .select { flex: 1; width: 0; }
.type-settings { display: grid; gap: 9px; padding: 12px; border: 1px solid var(--border); border-radius: 10px; background: var(--panel-alt); }
.type-settings-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 8px; }
.type-settings-head .muted { margin-top: 4px; }
.type-setting-row { display: flex; align-items: center; gap: 8px; }
.type-setting-row .input, .add-type-row .input { flex: 1; width: 0; }
.add-type-row { flex-wrap: nowrap; }
.type-settings-actions { justify-content: flex-start; }
.type-error { margin: 0; color: var(--danger); font-size: 13px; }
.zone-help { margin: -5px 0 0; }
.select, .input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 7px 10px; min-width: 0; max-width: 100%; }
.tools-col > .select, .tools-col > .input { width: 100%; }
.tools-col .btn { max-width: 100%; white-space: normal; }
.zone-group { display: flex; flex-direction: column; gap: 4px; font-size: 13px; }
.zone-group:empty { display: none; }
.zone-item { display: flex; justify-content: space-between; align-items: center; gap: 8px; background: var(--panel-alt); padding: 4px 8px; border-radius: 6px; }
.zone-item > span { min-width: 0; overflow-wrap: anywhere; }
.muted { color: var(--muted); font-size: 13px; }
.saved-regions summary { cursor: pointer; font-weight: 600; }
.reg-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 320px), 1fr)); gap: 16px; }
.reg-card { background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; padding: 12px; min-width: 0; overflow-wrap: anywhere; }
.reg-card { cursor: pointer; }
.reg-card:hover, .reg-card.selected { border-color: var(--accent); }
.reg-card:focus-visible { outline: 2px solid var(--accent); outline-offset: 3px; }
.reg-card[aria-disabled="true"] { cursor: wait; opacity: 0.65; }
.reg-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 2px; }
.reg-card .canvas-wrap { cursor: pointer; }
.reg-counts { margin-top: 8px; font-size: 12px; }
@media (max-width: 1000px) { .cal-grid { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 640px) {
  .camera-picker { width: 100%; }
  .camera-picker .select { flex: 1; }
  .cal-grid, .reg-grid { gap: 12px; }
  .editor-actions > .btn { min-height: 44px; }
}
</style>
