<template>
  <section class="playback-timeline" aria-label="事件时间轴">
    <div class="timeline-toolbar">
      <div class="timeline-title"><strong>事件时间轴</strong><span class="muted">{{ sortedEvents.length }} 个事件 · 更早 → 最新</span></div>
      <div class="timeline-actions">
        <button type="button" class="btn pan-button" aria-label="时间轴向左移动" :disabled="scrollLeft <= 0" @click="pan(-1)">‹</button>
        <button type="button" class="btn pan-button" aria-label="时间轴向右移动" :disabled="scrollLeft >= maxScroll" @click="pan(1)">›</button>
        <button type="button" class="btn zoom-button" aria-label="时间轴放大" :disabled="!regions.length || tickMs === scales[0].ms" @click="zoom(-1)">＋</button>
        <button type="button" class="btn zoom-button" aria-label="时间轴缩小" :disabled="!regions.length || tickMs === scales[scales.length - 1].ms" @click="zoom(1)">−</button>
        <select class="scale-select" aria-label="时间轴刻度" :value="tickMs" @change="changeScale(Number(($event.target as HTMLSelectElement).value))">
          <option v-for="scale in scales" :key="scale.ms" :value="scale.ms">{{ scale.label }}</option>
        </select>
        <button type="button" :class="['btn', 'follow-button', { following }]" :aria-pressed="following" :disabled="playheadLeft === null" @click="followPlayhead">跟随播放</button>
      </div>
    </div>
    <div v-if="regions.length" class="timeline-window muted">{{ formatDateTime(visibleStart) }} — {{ formatDateTime(visibleEnd) }}</div>
    <div
      ref="viewport"
      :class="['timeline-viewport', { dragging }]"
      :style="{ height: `${Math.min(228, trackHeight + 16)}px` }"
      tabindex="0"
      role="group"
      aria-label="从更早到最新的录像时间轴，可左右滚动、放大缩小，点击事件或录像刻度定位播放"
      @scroll="syncScroll"
      @wheel="onWheel"
      @pointerdown="startDrag"
      @pointermove="moveDrag"
      @pointerup="endDrag"
      @pointercancel="cancelDrag"
      @lostpointercapture="cancelDrag"
      @click.capture="suppressDragClick"
      @keydown.left.prevent="pan(-1)"
      @keydown.right.prevent="pan(1)"
    >
      <div class="timeline-track" :style="{ width: `${trackWidth}px`, height: `${trackHeight}px` }" @click="seekOnTrack">
        <div v-for="tick in ticks" :key="tick.time" class="time-tick" :style="{ left: `${tick.left}px` }" aria-hidden="true">
          <span v-if="tick.left + 6 >= scrollLeft && tick.left + 82 <= scrollLeft + viewportWidth" :title="formatDateTime(tick.time)">{{ formatTick(tick.time) }}</span>
        </div>
        <div v-for="region in visibleRegions" :key="region.end" class="recording-rail" :style="{ left: `${region.left}px`, width: `${region.width}px` }" aria-hidden="true" />
        <span v-for="segment in visibleSegments" :key="segment.id" class="recorded-span" :style="{ left: `${segment.left}px`, width: `${segment.width}px` }" aria-hidden="true" />
        <span v-for="gap in visibleGaps" :key="gap.newer" class="recording-gap" :style="{ left: `${gap.left}px`, width: `${gap.width}px` }" :title="`${formatDateTime(gap.older)} — ${formatDateTime(gap.newer)} 无录像，已折叠`" aria-label="无录像时段已折叠">⋯</span>
        <button
          v-for="marker in visibleMarkers"
          :key="marker.event.id"
          type="button"
          :class="['event-marker', 'badge', `badge-${marker.event.severity}`, { selected: marker.event.id === selectedEventId }]"
          :style="{ left: `${marker.left}px`, top: `${68 + marker.lane * 36}px` }"
          :title="`${formatDateTime(marker.event.occurred_at)} · ${marker.event.event_type}${marker.event.summary ? ` · ${marker.event.summary}` : ''}`"
          :aria-pressed="marker.event.id === selectedEventId"
          @click.stop="chooseEvent(marker.event)"
          @keydown.stop
        ><span class="event-dot" aria-hidden="true" />{{ formatTime(marker.event.occurred_at) }} {{ marker.event.event_type }}</button>
        <div v-if="playheadLeft !== null" class="playhead" :style="{ left: `${playheadLeft}px` }" aria-hidden="true"><span /></div>
        <div v-if="!regions.length" class="timeline-empty muted">所选时段暂无录像或事件</div>
      </div>
    </div>
    <div class="timeline-help muted">拖动或点击录像刻度定位 · 滚轮 / 方向按钮浏览 · ＋ / − 缩放 · 点击事件回放 · <span class="recording-key" /> 有录像 · ⋯ 无录像时段已折叠<span v-if="!following"> · 已暂停跟随</span></div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import type { BusinessEvent, RecordingSegment } from '../api/client'

const props = defineProps<{
  events: BusinessEvent[]
  segments: RecordingSegment[]
  playheadMs: number
  selectedEventId?: string
  rangeStart?: number
  rangeEnd?: number
}>()
const emit = defineEmits<{
  (event: 'select-event', value: BusinessEvent): void
  (event: 'seek', value: number): void
}>()

const padding = 48
const endPadding = 176
const markerWidth = 160
const scales = [
  { ms: 1_000, label: '1 秒 / 格' },
  { ms: 5_000, label: '5 秒 / 格' },
  { ms: 15_000, label: '15 秒 / 格' },
  { ms: 60_000, label: '1 分钟 / 格' },
  { ms: 300_000, label: '5 分钟 / 格' },
  { ms: 900_000, label: '15 分钟 / 格' },
  { ms: 3_600_000, label: '1 小时 / 格' },
]
const tickMs = ref(60_000)
const viewport = ref<HTMLDivElement | null>(null)
const viewportWidth = ref(960)
const scrollLeft = ref(0)
const following = ref(true)
const dragging = ref(false)
let pointer: { id: number; x: number } | null = null
let suppressClick = false
let observer: ResizeObserver | undefined
let disposed = false

const sortedEvents = computed(() => [...props.events].filter(event => Number.isFinite(event.occurred_at))
  .sort((a, b) => a.occurred_at - b.occurred_at || a.id.localeCompare(b.id)))
const bounds = computed(() => {
  let first = Infinity, last = -Infinity
  for (const event of sortedEvents.value) { first = Math.min(first, event.occurred_at); last = Math.max(last, event.occurred_at) }
  for (const segment of props.segments) {
    if (Number.isFinite(segment.start_wall_ms)) first = Math.min(first, segment.start_wall_ms)
    if (Number.isFinite(segment.end_wall_ms)) last = Math.max(last, segment.end_wall_ms)
  }
  const start = Number.isFinite(props.rangeStart) ? props.rangeStart! : Number.isFinite(first) ? first : 0
  const end = Number.isFinite(props.rangeEnd) ? props.rangeEnd! : Number.isFinite(last) ? last : start + 1000
  return { start, end: Math.max(start + 1000, end) }
})
// Only recorded time consumes ruler space. Saved events without a continuous
// recording retain a point anchor so their independent clips remain reachable.
const intervals = computed(() => {
  const parts = props.segments.filter(segment => Number.isFinite(segment.start_wall_ms) && Number.isFinite(segment.end_wall_ms) && segment.end_wall_ms > segment.start_wall_ms)
    .map(segment => ({ start: Math.max(bounds.value.start, segment.start_wall_ms), end: Math.min(bounds.value.end, segment.end_wall_ms) }))
    .filter(part => part.end > part.start)
  for (const event of sortedEvents.value) {
    if (event.occurred_at >= bounds.value.start && event.occurred_at <= bounds.value.end) parts.push({ start: event.occurred_at, end: event.occurred_at })
  }
  parts.sort((a, b) => a.start - b.start || a.end - b.end)
  const merged: { start: number; end: number }[] = []
  for (const part of parts) {
    const previous = merged[merged.length - 1]
    if (previous && part.start <= previous.end) previous.end = Math.max(previous.end, part.end)
    else merged.push({ ...part })
  }
  return merged
})
const recordedDuration = computed(() => intervals.value.reduce((sum, region) => sum + Math.max(1000, region.end - region.start), 0))
const gapWidthAfter = (index: number) => index < intervals.value.length - 1 && intervals.value[index + 1].start - intervals.value[index].end >= 1000 ? 22 : 0
const gapsWidth = computed(() => intervals.value.reduce((sum, _, index) => sum + gapWidthAfter(index), 0))
const contentWidth = computed(() => Math.max(1, viewportWidth.value - padding - endPadding,
  Math.min(1_000_000, recordedDuration.value / tickMs.value * 100 + gapsWidth.value)))
const trackWidth = computed(() => contentWidth.value + padding + endPadding)
const maxScroll = computed(() => Math.max(0, trackWidth.value - viewportWidth.value))
const pixelsPerMs = computed(() => Math.max(1, contentWidth.value - gapsWidth.value) / Math.max(1000, recordedDuration.value))
const regions = computed(() => {
  let left = padding
  return intervals.value.map((interval, index) => {
    const width = Math.max(1000, interval.end - interval.start) * pixelsPerMs.value
    const region = { ...interval, index, left, width, right: left + width, gapWidth: gapWidthAfter(index) }
    left += width + region.gapWidth
    return region
  })
})
function timeAt(left: number) {
  for (let index = 0; index < regions.value.length; index++) {
    const region = regions.value[index]
    if (left <= region.right) return Math.max(region.start, Math.min(region.end, region.start + (left - region.left) / pixelsPerMs.value))
    if (left < region.right + region.gapWidth) return left - region.right < region.gapWidth / 2 ? region.end : regions.value[index + 1].start
  }
  return regions.value[regions.value.length - 1]?.end ?? bounds.value.start
}
function leftAt(time: number) {
  for (let index = 0; index < regions.value.length; index++) {
    const region = regions.value[index]
    if (time >= region.start && time <= region.end) return region.left + (time - region.start) * pixelsPerMs.value
    if (time < region.start) {
      const older = regions.value[index - 1]
      return !older || region.start - time < time - older.end ? region.left : older.right
    }
  }
  return regions.value[regions.value.length - 1]?.right ?? padding
}
const visibleStart = computed(() => timeAt(scrollLeft.value))
const visibleEnd = computed(() => timeAt(scrollLeft.value + viewportWidth.value))
const visibleRegions = computed(() => regions.value.filter(region => region.right >= scrollLeft.value && region.left <= scrollLeft.value + viewportWidth.value))
const visibleGaps = computed(() => regions.value.filter(region => region.gapWidth > 0 && region.right + region.gapWidth >= scrollLeft.value && region.right <= scrollLeft.value + viewportWidth.value).map((region) => {
  const newer = regions.value[region.index + 1]
  return { newer: newer.start, older: region.end, left: region.right, width: region.gapWidth }
}))
const ticks = computed(() => {
  // Only render the visible ruler, including one tick of overscan at each edge.
  const interval = Math.max(1, Math.ceil(84 / pixelsPerMs.value / tickMs.value)) * tickMs.value
  const result: { time: number; left: number }[] = []
  for (const region of visibleRegions.value) {
    const start = Math.max(region.start, visibleStart.value - interval)
    const end = Math.min(region.end, visibleEnd.value + interval)
    const times: number[] = []
    for (let time = Math.ceil(start / interval) * interval; time <= end; time += interval) times.push(time)
    if (!times.length) times.push(start)
    for (const time of times) {
      const left = leftAt(time)
      if (!result.length || left - result[result.length - 1].left >= 84) result.push({ time, left })
    }
  }
  return result
})
function arrangeMarkers(markers: { event: BusinessEvent; left: number }[]) {
  const laneEnds: number[] = []
  return markers.map(marker => {
    let lane = laneEnds.findIndex(end => end <= marker.left)
    if (lane < 0) lane = laneEnds.length
    laneEnds[lane] = marker.left + markerWidth + 8
    return { ...marker, lane }
  })
}
const eventMarkers = computed(() => arrangeMarkers(sortedEvents.value
  .filter(event => event.occurred_at >= bounds.value.start && event.occurred_at <= bounds.value.end)
  .map(event => ({ event, left: leftAt(event.occurred_at) }))))
// Repack visible labels so offscreen events cannot leave empty lanes behind.
const visibleMarkers = computed(() => arrangeMarkers(eventMarkers.value.filter(marker => marker.left + markerWidth >= scrollLeft.value && marker.left <= scrollLeft.value + viewportWidth.value)))
const trackHeight = computed(() => visibleMarkers.value.reduce((height, marker) => Math.max(height, 108 + marker.lane * 36), 64))
const visibleSegments = computed(() => props.segments.filter(segment => Number.isFinite(segment.start_wall_ms) && Number.isFinite(segment.end_wall_ms) && segment.end_wall_ms > segment.start_wall_ms && segment.end_wall_ms >= visibleStart.value && segment.start_wall_ms <= visibleEnd.value).map(segment => {
  const start = Math.max(bounds.value.start, segment.start_wall_ms)
  const end = Math.min(bounds.value.end, segment.end_wall_ms)
  return { id: segment.segment_id, left: leftAt(start), width: Math.max(1, (end - start) * pixelsPerMs.value) }
}))
const playheadLeft = computed(() => Number.isFinite(props.playheadMs) && intervals.value.some(region => props.playheadMs >= region.start && props.playheadMs <= region.end) ? leftAt(props.playheadMs) : null)

function formatTime(time: number) { return new Date(time).toLocaleTimeString('zh-CN', { hour12: false }) }
function formatDateTime(time: number) { return new Date(time).toLocaleString('zh-CN', { hour12: false }) }
function formatTick(time: number) {
  const date = new Date(time)
  return date.getHours() === 0 && date.getMinutes() === 0 && date.getSeconds() === 0
    ? `${date.getMonth() + 1}/${date.getDate()} 00:00`
    : date.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit', ...(tickMs.value < 60_000 || date.getSeconds() !== 0 ? { second: '2-digit' } : {}) })
}
function syncScroll(event?: Event) {
  if (!viewport.value) return
  const left = Math.min(maxScroll.value, Math.max(0, viewport.value.scrollLeft))
  if (event && Math.abs(left - scrollLeft.value) > 1) following.value = false
  scrollLeft.value = left
}
function scrollTo(left: number) {
  const clamped = Math.min(maxScroll.value, Math.max(0, left))
  if (viewport.value) viewport.value.scrollLeft = clamped
  scrollLeft.value = clamped
}
function pan(direction: number) {
  following.value = false
  scrollTo(scrollLeft.value + direction * viewportWidth.value * 0.75)
}
function onWheel(event: WheelEvent) {
  if (event.ctrlKey || event.metaKey) return
  const delta = (event.deltaX || event.deltaY) * (event.deltaMode === 1 ? 20 : event.deltaMode === 2 ? viewportWidth.value : 1)
  if (!delta || (delta < 0 && scrollLeft.value <= 0) || (delta > 0 && scrollLeft.value >= maxScroll.value)) return
  event.preventDefault()
  following.value = false
  scrollTo(scrollLeft.value + delta)
}
function startDrag(event: PointerEvent) {
  suppressClick = false
  if (event.button !== 0 || event.isPrimary === false) return
  if ((event.target as HTMLElement).closest?.('button')) return
  pointer = { id: event.pointerId, x: event.clientX }
}
function moveDrag(event: PointerEvent) {
  if (!pointer || pointer.id !== event.pointerId) return
  if (event.buttons === 0) { cancelDrag(); return }
  const delta = event.clientX - pointer.x
  if (!dragging.value && Math.abs(delta) <= 5) return
  if (!dragging.value) viewport.value?.setPointerCapture(event.pointerId)
  dragging.value = true
  following.value = true
  suppressClick = true
  seekAtClientX(event.clientX)
  event.preventDefault()
}
function endDrag(event: PointerEvent) {
  if (!pointer || pointer.id !== event.pointerId) return
  const captured = dragging.value
  if (captured) seekAtClientX(event.clientX)
  pointer = null
  dragging.value = false
  if (captured && viewport.value?.hasPointerCapture(event.pointerId)) viewport.value.releasePointerCapture(event.pointerId)
}
function cancelDrag() { pointer = null; dragging.value = false }
function suppressDragClick(event: MouseEvent) {
  if (!suppressClick || event.detail === 0) return
  event.preventDefault()
  event.stopPropagation()
  suppressClick = false
}
function chooseEvent(event: BusinessEvent) {
  following.value = true
  emit('select-event', event)
}
function seekAtClientX(clientX: number) {
  if (!viewport.value || !regions.value.length) return
  const left = clientX - viewport.value.getBoundingClientRect().left + scrollLeft.value
  let time = Math.round(timeAt(left))
  // Recording ranges exclude their end. A folded edge must seek into the
  // recording rather than make the parent jump across the missing interval.
  if (!props.segments.some(segment => segment.start_wall_ms <= time && time < segment.end_wall_ms)) {
    const ending = props.segments.find(segment => segment.end_wall_ms === time && segment.start_wall_ms < time)
    if (ending) time = Math.max(ending.start_wall_ms, time - 1)
  }
  following.value = true
  emit('seek', time)
}
function seekOnTrack(event: MouseEvent) {
  if ((event.target as HTMLElement).closest?.('button')) return
  seekAtClientX(event.clientX)
}
function ensurePlayheadVisible(center = false) {
  if (!following.value || dragging.value || playheadLeft.value === null) return
  const left = playheadLeft.value
  if (center || left < scrollLeft.value + 40 || left > scrollLeft.value + viewportWidth.value - 80) scrollTo(left - viewportWidth.value * 0.65)
}
function followPlayhead() { following.value = true; ensurePlayheadVisible(true) }
function zoom(direction: number) {
  const index = scales.findIndex(scale => scale.ms === tickMs.value)
  let next = Math.max(0, Math.min(scales.length - 1, index + direction))
  // Skip magnifications that would still fit to the same viewport width.
  if (direction < 0) {
    while (next > 0 && recordedDuration.value / scales[next].ms * 100 + gapsWidth.value <= contentWidth.value) next--
  }
  return changeScale(scales[next].ms)
}
async function changeScale(value: number) {
  if (!scales.some(scale => scale.ms === value)) return
  const center = timeAt(scrollLeft.value + viewportWidth.value / 2)
  following.value = false
  tickMs.value = value
  await nextTick()
  if (!disposed) scrollTo(leftAt(center) - viewportWidth.value / 2)
}
watch(() => props.playheadMs, () => ensurePlayheadVisible())
watch(() => props.selectedEventId, async () => {
  await nextTick()
  if (!disposed) ensurePlayheadVisible()
})
watch([() => bounds.value.start, () => bounds.value.end], async () => {
  cancelDrag()
  following.value = true
  await nextTick()
  if (!disposed) { scrollTo(maxScroll.value); ensurePlayheadVisible(true) }
})
onMounted(() => {
  const measure = () => {
    if (!viewport.value) return
    viewportWidth.value = viewport.value.clientWidth || 960
    syncScroll()
    ensurePlayheadVisible()
  }
  measure()
  if (typeof ResizeObserver !== 'undefined' && viewport.value) { observer = new ResizeObserver(measure); observer.observe(viewport.value) }
  ensurePlayheadVisible(true)
})
onUnmounted(() => { disposed = true; observer?.disconnect(); cancelDrag() })
</script>

<style scoped>
.playback-timeline { min-width: 0; margin-bottom: 12px; padding: 12px; background: var(--panel-alt); border: 1px solid var(--border); border-radius: 8px; }
.timeline-toolbar, .timeline-title, .timeline-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.timeline-toolbar { justify-content: space-between; gap: 10px; }
.timeline-title { font-size: 13px; }
.timeline-title strong { font-size: 14px; }
.timeline-actions .btn { min-height: 32px; padding: 4px 10px; font-size: 12px; }
.timeline-actions .pan-button { min-width: 34px; font-size: 22px; line-height: 1; }
.scale-select { max-width: 140px; min-height: 32px; padding: 4px 6px; background: var(--bg); border: 1px solid var(--border); border-radius: 6px; font-size: 12px; }
.follow-button.following { color: var(--accent); border-color: var(--accent); }
.timeline-window { margin-top: 10px; font-size: 12px; font-variant-numeric: tabular-nums; }
.timeline-viewport { position: relative; max-width: 100%; margin-top: 8px; overflow: auto; overscroll-behavior-x: contain; cursor: crosshair; user-select: none; touch-action: pan-y; scrollbar-width: thin; scrollbar-color: var(--muted) transparent; }
.timeline-viewport.dragging, .timeline-viewport.dragging .event-marker { cursor: ew-resize; }
.timeline-track { position: relative; min-width: 100%; }
.time-tick { position: absolute; top: 8px; bottom: 0; border-left: 1px solid var(--border); pointer-events: none; }
.time-tick > span { position: absolute; top: 0; left: 6px; white-space: nowrap; color: var(--muted); font-size: 11px; font-variant-numeric: tabular-nums; }
.recording-rail { position: absolute; top: 42px; height: 6px; background: var(--bg); border-radius: 3px; }
.recorded-span { position: absolute; top: 42px; height: 6px; background: var(--ok); border-radius: 2px; pointer-events: none; }
.recording-gap { position: absolute; top: 28px; height: 28px; text-align: center; color: var(--muted); font-size: 20px; line-height: 28px; cursor: help; }
.timeline-empty { padding: 36px 0; text-align: center; font-size: 12px; }
.event-marker { position: absolute; display: block; width: 160px; height: 28px; padding: 4px 8px; text-align: left; border: 1px solid transparent; border-radius: 6px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; cursor: pointer; font-size: 11px; font-variant-numeric: tabular-nums; }
.event-marker.selected { border-color: currentColor; box-shadow: 0 0 0 1px currentColor; }
.event-dot { display: inline-block; width: 5px; height: 5px; margin-right: 5px; border-radius: 50%; background: currentColor; vertical-align: 2px; }
.playhead { position: absolute; top: 28px; bottom: 0; width: 2px; background: var(--accent); pointer-events: none; }
.playhead > span { position: absolute; top: -4px; left: -4px; width: 10px; height: 10px; border-radius: 2px; background: var(--accent); transform: rotate(45deg); }
.timeline-help { display: flex; align-items: center; gap: 4px; flex-wrap: wrap; margin-top: 8px; font-size: 11px; line-height: 1.6; }
.recording-key { display: inline-block; width: 12px; height: 5px; background: var(--ok); border-radius: 2px; }
.muted { color: var(--muted); }
button:disabled { opacity: .45; cursor: default; }
@media (max-width: 640px) {
  .playback-timeline { padding: 10px; }
  .timeline-actions { width: 100%; display: grid; grid-template-columns: repeat(4, 28px) minmax(72px, 1fr) auto; gap: 4px; }
  .timeline-actions .btn { min-width: 0; min-height: 36px; padding: 4px; }
  .timeline-actions .follow-button { font-size: 11px; white-space: nowrap; }
  .scale-select { width: 100%; min-width: 0; max-width: none; padding-inline: 2px; font-size: 11px; }
  .timeline-window { line-height: 1.6; }
}
</style>
