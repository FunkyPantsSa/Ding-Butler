<template>
  <div class="det-overlay">
    <div
      v-for="d in boxes"
      :key="d.event_id"
      class="det-box"
      :class="'det-' + d.type.toLowerCase()"
      :style="boxStyle(d)"
    >
      <span class="det-label">{{ detLabel(d) }}</span>
    </div>
    <span v-if="loading" class="det-status" role="status">识别框加载中…</span>
    <button v-else-if="loadError" class="det-status det-retry" @click="loadDetections" title="重新加载当前时段的识别框">识别框加载失败，点击重试</button>
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { api, type DetectionEvent } from '../api/client'

const props = defineProps<{ streamId: string; wallTimeMs: number }>()
const chunkMS = 60000
const marginMS = 2000
const staleMS = 1500
const detections = ref<DetectionEvent[]>([])
const confidenceThreshold = ref(0.5)
const loading = ref(false)
const loadError = ref(false)
let requestSequence = 0
let controller: AbortController | undefined

const chunkStart = computed(() => Math.floor(props.wallTimeMs / chunkMS) * chunkMS)
const requestKey = computed(() => props.streamId && Number.isFinite(props.wallTimeMs) && props.wallTimeMs > 0
  ? `${props.streamId}:${chunkStart.value}` : '')

function validDetection(d: DetectionEvent) {
  const b = d.bbox
  return (d.type === 'PERSON' || d.type === 'PET') && b &&
    Number.isFinite(d.confidence) && d.confidence >= confidenceThreshold.value && d.confidence <= 1 &&
    Number.isFinite(d.wall_time_ms) && [b.x, b.y, b.w, b.h].every(Number.isFinite) &&
    b.x < 1 && b.y < 1 && b.x + b.w > 0 && b.y + b.h > 0 && b.w > 0 && b.h > 0
}

// One frame replaces the preceding frame, so moving objects do not leave a
// trail. A short expiry clears the last positive frame when no new boxes arrive.
const frames = computed(() => {
  const byFrame = new Map<string, { time: number; boxes: DetectionEvent[] }>()
  for (const d of detections.value) {
    if (!validDetection(d)) continue
    const key = `${d.wall_time_ms}:${d.session_id || ''}`
    const frame = byFrame.get(key) || { time: d.wall_time_ms, boxes: [] }
    frame.boxes.push(d)
    byFrame.set(key, frame)
  }
  return [...byFrame.values()].sort((a, b) => a.time - b.time)
})

const boxes = computed(() => {
  if (!requestKey.value || loading.value || loadError.value) return []
  const items = frames.value
  let lo = 0
  let hi = items.length
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (items[mid].time <= props.wallTimeMs) lo = mid + 1
    else hi = mid
  }
  const frame = items[lo - 1]
  return frame && props.wallTimeMs - frame.time <= staleMS ? frame.boxes : []
})

async function loadDetections() {
  const sequence = ++requestSequence
  controller?.abort()
  detections.value = []
  loadError.value = false
  loading.value = false
  const key = requestKey.value
  if (!key) return
  controller = new AbortController()
  const signal = controller.signal
  const stream = props.streamId
  const from = Math.max(0, chunkStart.value - marginMS)
  const to = chunkStart.value + chunkMS + marginMS
  loading.value = true
  try {
    const result: DetectionEvent[] = []
    const seenCursors = new Set<string>()
    let cursor = ''
    do {
      const response = await api.getPlaybackDetections(stream, from, to, cursor, signal)
      if (sequence !== requestSequence || requestKey.value !== key) return
      const threshold = Number(response.confidence_threshold)
      if (Number.isFinite(threshold) && threshold >= 0 && threshold <= 1) confidenceThreshold.value = threshold
      result.push(...(response.detections || []))
      if (!response.has_more) break
      const next = response.next_cursor
      if (!next || seenCursors.has(next)) throw new Error('Invalid detection cursor')
      seenCursors.add(next)
      cursor = next
    } while (true)
    detections.value = result
  } catch {
    if (sequence === requestSequence && requestKey.value === key) loadError.value = true
  } finally {
    if (sequence === requestSequence) loading.value = false
  }
}

function boxStyle(d: DetectionEvent) {
  const b = d.bbox!
  const x = Math.max(0, b.x)
  const y = Math.max(0, b.y)
  return {
    left: `${x * 100}%`, top: `${y * 100}%`,
    width: `${(Math.min(1, b.x + b.w) - x) * 100}%`,
    height: `${(Math.min(1, b.y + b.h) - y) * 100}%`,
  }
}

function detLabel(d: DetectionEvent) {
  return `${d.type === 'PET' ? '宠物' : '人员'} ${Math.round(d.confidence * 100)}%`
}

watch(requestKey, () => { void loadDetections() }, { immediate: true, flush: 'sync' })
onUnmounted(() => { requestSequence++; controller?.abort() })
</script>

<style scoped>
.det-overlay { position: absolute; inset: 0; pointer-events: none; z-index: 5; overflow: hidden; border-radius: 8px; }
.det-box { position: absolute; border: 2px solid; border-radius: 4px; box-sizing: border-box; }
.det-person { border-color: var(--accent); }
.det-pet { border-color: var(--warn); }
.det-label { position: absolute; top: 0; left: 0; background: rgba(0,0,0,.6); color: #fff; font-size: 11px; padding: 1px 6px; border-radius: 2px; white-space: nowrap; }
.det-status { position: absolute; top: 8px; right: 8px; color: var(--text); background: rgba(0,0,0,.65); padding: 4px 8px; border: 0; border-radius: 4px; font: inherit; font-size: 12px; }
.det-retry { pointer-events: auto; cursor: pointer; }
</style>
