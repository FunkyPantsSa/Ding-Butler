<template>
  <div class="card">
    <div class="top-bar">
      <div>
        <h2 style="margin:0">区域标定（归一化多边形）</h2>
        <span class="muted">当前版本: v{{ calVersion }} · 预置位 #{{ presetId }} · 点击画面添加顶点，保存后递增版本并清除偏移提醒</span>
      </div>
      <div class="row">
        <span v-if="stale" class="badge badge-medium">⚠️ 需要重新标定</span>
        <span v-if="livePreview" class="badge badge-ok">实时预览中</span>
        <select v-model="streamId" class="select" @change="load">
          <option v-for="s in store.streams" :key="s.id" :value="s.id">{{ s.name }}</option>
        </select>
        <button v-if="!livePreview" class="btn" @click="refreshSnapshot">刷新底图</button>
        <button :class="['btn', livePreview ? 'btn-primary' : '']" @click="toggleLivePreview">🖥 实时预览</button>
      </div>
    </div>

    <div class="muted" style="margin-bottom:10px">
      绘制时以实时画面为准，保存时会自动抓一张底图存档。
    </div>

    <div class="cal-grid">
      <div class="canvas-wrap" @click="addPoint">
        <img v-if="livePreview ? frameUrl : snapUrl" :src="livePreview ? frameUrl : snapUrl" class="bg-img" @load="imgLoaded = true" @error="imgLoaded = false" alt="calibration base" />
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
      </div>

      <div class="tools-col">
        <label class="muted">区域类型</label>
        <select v-model="zoneType" class="select">
          <option value="rest_zones">休息区 (沙发/床)</option>
          <option value="danger_zones">危险区/禁区 (阳台/灶台)</option>
          <option value="cat_zones">宠物禁区 (餐桌)</option>
          <option value="bathroom_zones">卫生间区域 (久滞/倒卧)</option>
          <option value="bedroom_zones">卧室区域 (夜间离床)</option>
          <option value="entry_zones">大门区域 (进出判定)</option>
        </select>
        <input v-model="zoneName" placeholder="区域名称" class="input" />
        <div class="row">
          <label class="muted">预置位 ID</label>
          <input type="number" v-model.number="presetId" class="input" style="width:90px" min="0" />
        </div>
        <div class="row">
          <button class="btn" @click="finishPolygon" :disabled="draftPoints.length < 3">完成多边形 ({{ draftPoints.length }}点)</button>
          <button class="btn" @click="draftPoints = []">清空草稿</button>
        </div>
        <hr style="border-color:var(--border);width:100%" />
        <div v-for="(zones, key) in polygons" :key="key" class="zone-group">
          <strong v-if="zones.length">{{ key }}</strong>
          <div v-for="(z, idx) in zones" :key="idx" class="zone-item">
            <span>{{ z.name }} ({{ z.points.length }}点)</span>
            <button class="btn" @click="zones.splice(idx, 1)">删除</button>
          </div>
        </div>
        <div class="row">
          <button class="btn btn-primary" style="flex:1" :disabled="loading || saving || loadedStreamId !== streamId" @click="save">保存并下发新版本标定</button>
          <button class="btn" @click="clearAll">清空</button>
        </div>
        <div v-if="savedMsg" class="badge badge-ok">{{ savedMsg }}</div>
        <div v-if="loadError" class="muted">{{ loadError }}</div>
      </div>
    </div>

    <details class="saved-regions">
      <summary>已保存的区域（全部流）</summary>
      <div v-if="!store.streams.length" class="muted">暂无摄像头，请先到摄像头管理页添加</div>
      <div v-else class="reg-grid">
        <div v-for="s in store.streams" :key="s.id" class="reg-card">
          <div class="reg-head">
            <strong>{{ s.name }}</strong>
            <span class="muted" style="font-size:12px">({{ s.id }})</span>
            <span v-if="isStale(s.id)" class="badge badge-medium">⚠️ 标定待更新</span>
          </div>
          <template v-if="curCal(s.id)">
            <div class="muted" style="font-size:12px;margin-bottom:6px">
              v{{ curVersion(s.id) }} · 预置位 #{{ curPreset(s.id) }} · {{ fmtTime(curCreatedAt(s.id)) }}
            </div>
            <div class="canvas-wrap">
              <img v-if="snapUrls[s.id]" :src="snapUrls[s.id]" class="bg-img" alt="calibration snapshot" />
              <svg viewBox="0 0 1 1" preserveAspectRatio="none" class="overlay-svg">
                <template v-for="key in zoneKeys" :key="key">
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
import { nextTick, onMounted, onUnmounted, ref } from 'vue'
import { api } from '../api/client'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const streamId = ref(store.activeStreamId || 'cam1')
const snapUrl = ref('')
const calVersion = ref(1)
const presetId = ref(0)
const stale = ref(false)
const polygons = ref<Record<string, any[]>>({
  rest_zones: [],
  danger_zones: [],
  cat_zones: [],
  bathroom_zones: [],
  bedroom_zones: [],
  entry_zones: [],
})
const draftPoints = ref<number[][]>([])
const zoneType = ref('danger_zones')
const zoneName = ref('新区域')
const savedMsg = ref('')
const loading = ref(false)
const saving = ref(false)
const loadedStreamId = ref('')
const loadError = ref('')
let loadSequence = 0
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
const zoneKeys = ['rest_zones', 'danger_zones', 'cat_zones', 'bathroom_zones', 'bedroom_zones', 'entry_zones']
const zoneLabels: Record<string, string> = {
  rest_zones: '休息区',
  danger_zones: '危险区',
  cat_zones: '宠物禁区',
  bathroom_zones: '卫生间',
  bedroom_zones: '卧室',
  entry_zones: '大门',
}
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
  snapUrl.value = ''
  imgLoaded.value = false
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
    stale.value = Boolean(cal.stale)
    polygons.value = {
      rest_zones: cal.polygons?.rest_zones || [],
      danger_zones: cal.polygons?.danger_zones || [],
      cat_zones: cal.polygons?.cat_zones || [],
      bathroom_zones: cal.polygons?.bathroom_zones || [],
      bedroom_zones: cal.polygons?.bedroom_zones || [],
      entry_zones: cal.polygons?.entry_zones || [],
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
  if (loading.value || !imgLoaded.value || loadedStreamId.value !== streamId.value) return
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
    name: zoneName.value || zoneType.value,
    points: [...draftPoints.value],
  })
  draftPoints.value = []
}

function clearAll() {
  draftPoints.value = []
  polygons.value = {
    rest_zones: [],
    danger_zones: [],
    cat_zones: [],
    bathroom_zones: [],
    bedroom_zones: [],
    entry_zones: [],
  }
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
  return zoneKeys
    .map((k) => `${zoneLabels[k]} ${(cal.polygons?.[k] || []).length}`)
    .join(' · ')
}

async function loadSaved() {
  await store.loadStreams()
  calItems.value = {}
  snapUrls.value = {}
  try {
    const calRes = await api.getCalibrations()
    for (const item of calRes.items || []) {
      calItems.value[item.stream_id] = item
    }
  } catch {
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
            snapUrls.value[s.id] = res.snapshot_url
          })
          .catch(() => {
            // snapshot fetch failure is non-fatal; leave base image blank
          }),
      )
    }
  }
  await Promise.all(tasks)
}

async function save() {
  if (loading.value || saving.value || loadedStreamId.value !== streamId.value) return
  const stream = streamId.value
  const sequence = loadSequence
  saving.value = true
  loadError.value = ''
  try {
    const res = await api.putCalibration(stream, {
      preset_id: presetId.value,
      resolution_w: 640,
      resolution_h: 360,
      polygons: polygons.value,
    })
    if (!mounted || streamId.value !== stream || sequence !== loadSequence) return
    calVersion.value = res.version
    stale.value = false
    savedMsg.value = `已发布标定 v${res.version}`
    await store.loadStreams()
    await loadSaved()
    setTimeout(() => (savedMsg.value = ''), 3000)
  } catch {
    if (streamId.value === stream && sequence === loadSequence) loadError.value = '保存标定失败，请重试。'
  } finally {
    saving.value = false
  }
}

onMounted(async () => {
  mounted = true
  if (!store.streams.some((s) => s.id === streamId.value)) streamId.value = store.activeStream?.id || ''
  await load()
  if (!mounted) return
  await loadSaved()
})

onUnmounted(() => {
  mounted = false
  loadSequence++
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
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px; flex-wrap: wrap; gap: 8px; }
.top-bar > div { min-width: 0; max-width: 100%; overflow-wrap: anywhere; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; min-width: 0; }
.cal-grid { display: grid; grid-template-columns: minmax(0, 1fr) 310px; gap: 16px; align-items: start; }
.canvas-wrap {
  position: relative; aspect-ratio: 16 / 9; background: #020617;
  border: 1px solid var(--border); border-radius: 10px; overflow: hidden; cursor: crosshair;
}
.bg-img { width: 100%; height: 100%; object-fit: cover; display: block; }
.overlay-svg { position: absolute; inset: 0; width: 100%; height: 100%; }
.tools-col { display: flex; flex-direction: column; gap: 10px; min-width: 0; }
.select, .input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 7px 10px; min-width: 0; max-width: 100%; }
.tools-col > .select, .tools-col > .input { width: 100%; }
.tools-col .btn { max-width: 100%; white-space: normal; }
.zone-group { display: flex; flex-direction: column; gap: 4px; font-size: 13px; }
.zone-item { display: flex; justify-content: space-between; align-items: center; gap: 8px; background: var(--panel-alt); padding: 4px 8px; border-radius: 6px; }
.zone-item > span { min-width: 0; overflow-wrap: anywhere; }
.muted { color: var(--muted); font-size: 13px; }
.saved-regions { margin-top: 20px; }
.saved-regions summary { cursor: pointer; font-weight: 600; margin-bottom: 10px; }
.reg-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 320px), 1fr)); gap: 16px; }
.reg-card { background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; padding: 12px; min-width: 0; overflow-wrap: anywhere; }
.reg-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-bottom: 2px; }
.reg-card .canvas-wrap { cursor: default; }
.reg-counts { margin-top: 8px; font-size: 12px; }
@media (max-width: 1100px) { .cal-grid { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 640px) {
  .top-bar > .row { width: 100%; }
  .top-bar .select { width: 100%; }
  .cal-grid, .reg-grid { gap: 12px; }
  .tools-col .row > .btn { flex: 1 1 120px; }
}
</style>
