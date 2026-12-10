<template>
  <section class="playback-timeline" aria-label="录像时间轴">
    <div class="timeline-toolbar">
      <div class="timeline-title">
        <h2>回放时间轴</h2>
        <span v-if="regions.length" class="ruler-step muted">刻度 {{ tickLabel }}</span>
      </div>
      <div class="timeline-actions">
        <button type="button" class="btn pan-button" aria-label="时间轴向左移动" :disabled="scrollLeft <= 0" @click="pan(-1)">‹</button>
        <button type="button" class="btn pan-button" aria-label="时间轴向右移动" :disabled="scrollLeft >= maxScroll" @click="pan(1)">›</button>
        <button type="button" class="btn zoom-button" aria-label="时间轴放大" title="放大（滚轮向上）" :disabled="!regions.length || zoomLevel >= maxZoom" @click="zoom(1)">＋</button>
        <button type="button" class="btn zoom-button" aria-label="时间轴缩小" title="缩小（滚轮向下）" :disabled="!regions.length || zoomLevel === 0" @click="zoom(-1)">−</button>
        <button type="button" :class="['btn', 'follow-button', { following }]" :aria-pressed="following" :disabled="playheadLeft === null" @click="followPlayhead">跟随播放</button>
      </div>
    </div>
    <div class="timeline-meta muted">
      <span v-if="regions.length" class="timeline-window">{{ formatDateTime(visibleStart) }} — {{ formatDateTime(visibleEnd) }}</span>
      <span class="timeline-legend"><span><i class="recording-key" />录像</span><span><i class="alert-key" />告警</span><span>⋯ 无录像</span></span>
    </div>
    <div ref="lane" class="timeline-lane" @keydown.esc="closeMarker(true)">
      <div
        ref="viewport"
        :class="['timeline-viewport', { dragging }]"
        tabindex="0"
        role="group"
        aria-label="点击或拖动时间轴定位播放，滚轮缩放，Shift 加滚轮横移"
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
        <div class="timeline-track" :style="{ width: `${trackWidth}px` }" @click="seekOnTrack">
          <div v-for="tick in ticks" :key="tick.time" class="time-tick" :style="{ left: `${tick.left}px` }" aria-hidden="true">
            <span v-if="tick.left >= scrollLeft && tick.left + 62 <= scrollLeft + viewportWidth" :title="formatDateTime(tick.time)">{{ formatTick(tick.time) }}</span>
          </div>
          <div v-for="region in visibleRecordings" :key="region.end" class="recording-rail" :style="{ left: `${region.left}px`, width: `${region.width}px` }" aria-hidden="true" />
          <span v-for="segment in visibleSegments" :key="segment.id" class="recorded-span" :style="{ left: `${segment.left}px`, width: `${segment.width}px` }" aria-hidden="true" />
          <span v-for="gap in visibleGaps" :key="gap.newer" class="recording-gap" :style="{ left: `${gap.left}px`, width: `${gap.width}px` }" :title="`${formatDateTime(gap.older)} — ${formatDateTime(gap.newer)} 无录像，已折叠`" aria-label="无录像时段已折叠">⋯</span>
          <div v-if="rangeHighlight" class="range-highlight" :style="rangeHighlight" aria-hidden="true" />
          <span v-if="rangeStartLeft !== null" class="range-endpoint" :style="{ left: `${rangeStartLeft}px` }" aria-hidden="true">起</span>
          <span v-if="rangeEndLeft !== null" class="range-endpoint" :style="{ left: `${rangeEndLeft}px` }" aria-hidden="true">止</span>
          <button
            v-for="marker in visibleMarkers"
            :key="marker.events[0].id"
            type="button"
            :class="['event-marker', marker.events.length > 1 ? 'event-group' : `badge-${marker.events[0].severity}`, { selected: marker.events.some(event => event.id === selectedEventId) }]"
            :style="{ left: `${marker.left}px` }"
            :title="markerLabel(marker)"
            :aria-label="markerLabel(marker)"
            :aria-expanded="marker.events.length > 1 ? openedMarker === marker : undefined"
            :aria-pressed="marker.events.length === 1 ? marker.events[0].id === selectedEventId : undefined"
            :disabled="loading"
            @click.stop="activateMarker(marker, $event)"
            @keydown.left.stop
            @keydown.right.stop
          >
            <span v-if="marker.events.length > 1" class="event-count">{{ marker.events.length > 99 ? '99+' : marker.events.length }}</span>
            <span v-else class="event-dot" aria-hidden="true" />
          </button>
          <div v-if="cursorLeft !== null" class="playhead" :style="{ left: `${cursorLeft}px` }" aria-hidden="true">
            <span /><time v-if="draftTime !== null">{{ formatTime(draftTime) }}</time>
          </div>
          <div v-if="!regions.length" class="timeline-empty muted">{{ loading ? '' : '所选时段暂无录像或告警' }}</div>
        </div>
      </div>
      <div v-if="openedMarker" ref="markerPicker" class="marker-picker" :style="{ left: `${pickerLeft}px` }" role="group" aria-label="选择要回放的告警">
        <div class="marker-picker-header"><strong>{{ openedMarker.events.length }} 条告警</strong><button type="button" class="btn" aria-label="关闭告警列表" @click="closeMarker(true)">×</button></div>
        <div class="marker-picker-list">
          <button v-for="event in openedMarker.events" :key="event.id" type="button" @click="chooseEvent(event)">
            <time>{{ formatTime(event.occurred_at) }}</time>
            <span>{{ event.rule_name || event.event_type }}</span>
          </button>
        </div>
      </div>
    </div>
    <div class="scroll-hint muted"><span>滚轮缩放</span><span><kbd>Shift</kbd> + 滚轮横移</span></div>
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import type { BusinessEvent, RecordingSegment } from '../api/client'
import { formatLocalDateTime as formatDateTime } from '../utils/format'

const props = defineProps<{
  events: BusinessEvent[]
  segments: RecordingSegment[]
  playheadMs: number
  selectedEventId?: string
  loading?: boolean
  rangeStart?: number
  rangeEnd?: number
  selectingRange?: boolean
  exportStart?: number
  exportEnd?: number
}>()
const emit = defineEmits<{
  (event: 'select-event', value: BusinessEvent): void
  (event: 'seek', value: number): void
}>()

const padding = 18
const endPadding = 26
const markerSpacing = 36
const pickerWidth = 276
const rulerSteps = [1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400, 21600, 43200, 86400]
const zoomLevel = ref(0)
const draftTime = ref<number | null>(null)
const viewport = ref<HTMLDivElement | null>(null)
const lane = ref<HTMLDivElement | null>(null)
const markerPicker = ref<HTMLDivElement | null>(null)
const openMarkerId = ref<string | null>(null)
let markerTrigger: HTMLButtonElement | undefined
const viewportWidth = ref(960)
const scrollLeft = ref(0)
const following = ref(true)
const dragging = ref(false)
let pointer: { id: number; x: number } | null = null
let suppressClick = false
let observer: ResizeObserver | undefined
let disposed = false
let wheelZoomDelta = 0
let lastWheelAt = -Infinity
let wheelAxis: 'x' | 'y' | undefined

const validSegments = computed(() => props.segments.filter(segment => Number.isFinite(segment.start_wall_ms)
  && Number.isFinite(segment.end_wall_ms) && segment.end_wall_ms > segment.start_wall_ms))
const sortedEvents = computed(() => [...props.events].filter(event => Number.isFinite(event.occurred_at))
  .sort((a, b) => a.occurred_at - b.occurred_at || a.id.localeCompare(b.id)))
const bounds = computed(() => {
  let first = Infinity, last = -Infinity
  for (const event of sortedEvents.value) { first = Math.min(first, event.occurred_at); last = Math.max(last, event.occurred_at) }
  for (const segment of validSegments.value) {
    first = Math.min(first, segment.start_wall_ms)
    last = Math.max(last, segment.end_wall_ms)
  }
  const start = Number.isFinite(props.rangeStart) ? props.rangeStart! : Number.isFinite(first) ? first : 0
  const end = Number.isFinite(props.rangeEnd) ? props.rangeEnd! : Number.isFinite(last) ? last : start + 1000
  return { start, end: Math.max(start + 1000, end) }
})
// Recording coverage defines ruler geometry. Alerts are projected onto it.
const intervals = computed(() => {
  const parts = validSegments.value
    .map(segment => ({ start: Math.max(bounds.value.start, segment.start_wall_ms), end: Math.min(bounds.value.end, segment.end_wall_ms) }))
    .filter(part => part.end > part.start)
    .sort((a, b) => a.start - b.start || a.end - b.end)
  const merged: { start: number; end: number }[] = []
  for (const part of parts) {
    const previous = merged[merged.length - 1]
    if (previous && part.start <= previous.end) previous.end = Math.max(previous.end, part.end)
    else merged.push({ ...part })
  }
  return merged
})
const eventsInRange = computed(() => sortedEvents.value.filter(event => event.occurred_at >= bounds.value.start && event.occurred_at <= bounds.value.end))
const axisSpans = computed(() => {
  const { start, end } = bounds.value
  if (!intervals.value.length) {
    return eventsInRange.value.length ? [{ start, end, recorded: false, folded: false }] : []
  }
  const spans: { start: number; end: number; recorded: boolean; folded: boolean }[] = []
  function addGap(from: number, to: number) {
    if (to > from) spans.push({ start: from, end: to, recorded: false, folded: to - from >= 1000 })
  }
  let cursor = start
  for (const interval of intervals.value) {
    addGap(cursor, interval.start)
    spans.push({ ...interval, recorded: true, folded: false })
    cursor = interval.end
  }
  addGap(cursor, end)
  return spans
})
const recordedDuration = computed(() => intervals.value.reduce((sum, region) => sum + region.end - region.start, 0))
const rulerDuration = computed(() => axisSpans.value.reduce((sum, region) => sum + (!region.folded && !region.recorded ? region.end - region.start : 0), recordedDuration.value))
const gapCount = computed(() => axisSpans.value.filter(region => region.folded).length)
const fittedWidth = computed(() => Math.max(1, viewportWidth.value - padding - endPadding))
const gapSize = computed(() => Math.min(22, fittedWidth.value * 0.3 / Math.max(1, gapCount.value)))
const gapsWidth = computed(() => gapCount.value * gapSize.value)
const contentWidth = computed(() => Math.min(1_000_000, fittedWidth.value * 2 ** zoomLevel.value))
const maxZoom = computed(() => {
  const zoomForFiveMsPerPixel = Math.log2(rulerDuration.value / (fittedWidth.value * 5))
  return Math.min(10, Math.max(1, Math.ceil(zoomForFiveMsPerPixel)))
})
const trackWidth = computed(() => contentWidth.value + padding + endPadding)
const maxScroll = computed(() => Math.max(0, trackWidth.value - viewportWidth.value))
const pixelsPerMs = computed(() => Math.max(1, contentWidth.value - gapsWidth.value) / Math.max(1, rulerDuration.value))
const regions = computed(() => {
  let left = padding
  return axisSpans.value.map((interval, index) => {
    const width = interval.folded ? gapSize.value : (interval.end - interval.start) * pixelsPerMs.value
    const region = { ...interval, index, left, width, right: left + width }
    left += width
    return region
  })
})
const tickSeconds = computed(() => rulerSteps.find(step => step * 1000 * pixelsPerMs.value >= 78) ?? rulerSteps[rulerSteps.length - 1])
const tickLabel = computed(() => {
  const seconds = tickSeconds.value
  if (seconds < 60) return `${seconds} 秒`
  if (seconds < 3600) return `${seconds / 60} 分钟`
  return `${seconds / 3600} 小时`
})
function timeAt(left: number) {
  const region = regions.value.find(part => left <= part.right) ?? regions.value[regions.value.length - 1]
  if (!region) return bounds.value.start
  const fraction = Math.max(0, Math.min(1, (left - region.left) / region.width))
  return region.start + fraction * (region.end - region.start)
}
function leftAt(time: number) {
  const region = regions.value.find(part => time <= part.end) ?? regions.value[regions.value.length - 1]
  if (!region) return padding
  const fraction = Math.max(0, Math.min(1, (time - region.start) / (region.end - region.start)))
  return region.left + fraction * region.width
}
const visibleStart = computed(() => timeAt(scrollLeft.value))
const visibleEnd = computed(() => timeAt(scrollLeft.value + viewportWidth.value))
const visibleRegions = computed(() => regions.value.filter(region => region.right >= scrollLeft.value && region.left <= scrollLeft.value + viewportWidth.value))
const visibleRecordings = computed(() => visibleRegions.value.filter(region => region.recorded))
const visibleGaps = computed(() => visibleRegions.value.filter(region => region.folded).map(region => ({
  newer: region.end, older: region.start, left: region.left, width: region.width,
})))
const ticks = computed(() => {
  // Only render the visible ruler, including one tick of overscan at each edge.
  const interval = tickSeconds.value * 1000
  const result: { time: number; left: number }[] = []
  for (const region of visibleRegions.value) {
    if (region.folded) continue
    const start = Math.max(region.start, visibleStart.value - interval)
    const end = Math.min(region.end, visibleEnd.value + interval)
    const times: number[] = []
    const localOffset = new Date(start).getTimezoneOffset() * 60_000
    for (let time = Math.ceil((start - localOffset) / interval) * interval + localOffset; time <= end; time += interval) times.push(time)
    for (const time of times) {
      const left = region.left + (time - region.start) * pixelsPerMs.value
      if (!result.length || left - result[result.length - 1].left >= 70) result.push({ time, left })
    }
  }
  return result
})
type AlertMarker = { events: BusinessEvent[]; left: number }
const eventMarkers = computed(() => eventsInRange.value
  .map(event => ({ event, left: leftAt(event.occurred_at) })))
const markerGroups = computed(() => {
  const groups: AlertMarker[] = []
  for (const marker of eventMarkers.value) {
    const group = groups[groups.length - 1]
    if (group && marker.left - group.left < markerSpacing) group.events.push(marker.event)
    else groups.push({ events: [marker.event], left: marker.left })
  }
  return groups
})
const visibleMarkers = computed(() => markerGroups.value.filter(marker =>
  marker.left + markerSpacing / 2 >= scrollLeft.value && marker.left - markerSpacing / 2 <= scrollLeft.value + viewportWidth.value))
const openedMarker = computed(() => visibleMarkers.value.find(marker => marker.events[0].id === openMarkerId.value && marker.events.length > 1))
const pickerLeft = computed(() => {
  if (!openedMarker.value) return 0
  const width = Math.min(viewportWidth.value, pickerWidth)
  return Math.max(0, Math.min(viewportWidth.value - width, openedMarker.value.left - scrollLeft.value - width / 2))
})
const visibleSegments = computed(() => validSegments.value.filter(segment => segment.end_wall_ms > bounds.value.start && segment.start_wall_ms < bounds.value.end && segment.end_wall_ms >= visibleStart.value && segment.start_wall_ms <= visibleEnd.value).map(segment => {
  const start = Math.max(bounds.value.start, segment.start_wall_ms)
  const end = Math.min(bounds.value.end, segment.end_wall_ms)
  return { id: segment.segment_id, left: leftAt(start), width: Math.max(1, (end - start) * pixelsPerMs.value) }
}))
const playheadLeft = computed(() => Number.isFinite(props.playheadMs) && (intervals.value.some(region => props.playheadMs >= region.start && props.playheadMs <= region.end)
  || eventsInRange.value.some(event => event.occurred_at === props.playheadMs)) ? leftAt(props.playheadMs) : null)

const cursorLeft = computed(() => draftTime.value === null ? playheadLeft.value : leftAt(draftTime.value))
function exportPointLeft(time?: number) {
  return time !== undefined && Number.isFinite(time) && regions.value.length && time >= bounds.value.start && time <= bounds.value.end ? leftAt(time) : null
}
const rangeStartLeft = computed(() => exportPointLeft(props.exportStart))
const rangeEndLeft = computed(() => exportPointLeft(props.exportEnd))
const rangeHighlight = computed(() => {
  const start = rangeStartLeft.value
  const end = rangeEndLeft.value
  return start === null || end === null || end <= start ? null : { left: `${start}px`, width: `${end - start}px` }
})

function markerLabel(marker: AlertMarker) {
  const first = marker.events[0]
  if (marker.events.length === 1) return `${formatDateTime(first.occurred_at)} ${first.rule_name || first.event_type}`
  const last = marker.events[marker.events.length - 1]
  return `${marker.events.length} 条告警 · ${formatTime(first.occurred_at)} — ${formatTime(last.occurred_at)}`
}
async function activateMarker(marker: AlertMarker, event: MouseEvent) {
  if (marker.events.length === 1) {
    chooseEvent(marker.events[0])
    return
  }
  const id = marker.events[0].id
  if (openMarkerId.value === id) {
    closeMarker(true)
    return
  }
  markerTrigger = event.currentTarget as HTMLButtonElement
  openMarkerId.value = id
  await nextTick()
  markerPicker.value?.querySelector<HTMLButtonElement>('.marker-picker-list button')?.focus()
}
function closeMarker(restoreFocus = false) {
  if (openMarkerId.value === null) return
  openMarkerId.value = null
  if (restoreFocus) markerTrigger?.focus({ preventScroll: true })
  markerTrigger = undefined
}
function onOutsidePointer(event: PointerEvent) {
  if (openMarkerId.value === null) return
  const path = event.composedPath()
  if (!(markerTrigger && path.includes(markerTrigger)) && !(markerPicker.value && path.includes(markerPicker.value))) closeMarker()
}

function formatTime(time: number) { return new Date(time).toLocaleTimeString('zh-CN', { hour12: false }) }
function formatTick(time: number) {
  const date = new Date(time)
  return date.getHours() === 0 && date.getMinutes() === 0 && date.getSeconds() === 0
    ? `${date.getMonth() + 1}/${date.getDate()} 00:00`
    : date.toLocaleTimeString('zh-CN', { hour12: false, hour: '2-digit', minute: '2-digit', ...(tickSeconds.value < 60 || date.getSeconds() !== 0 ? { second: '2-digit' } : {}) })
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
  if (event.ctrlKey || event.metaKey || (!event.deltaX && !event.deltaY)) return
  const idle = event.timeStamp - lastWheelAt > 180
  // A diagonal trackpad gesture keeps its initial axis until the user pauses.
  if (idle) {
    wheelAxis = undefined
    wheelZoomDelta = 0
  }
  lastWheelAt = event.timeStamp
  const naturalAxis = Math.abs(event.deltaY) > Math.abs(event.deltaX) ? 'y' : 'x'
  const axis = event.shiftKey ? 'x' : event.deltaX && event.deltaY ? wheelAxis ?? naturalAxis : naturalAxis
  if (!event.shiftKey) wheelAxis = axis
  const deltaUnit = event.deltaMode === 1 ? 20 : event.deltaMode === 2 ? viewportWidth.value : 1
  if (axis === 'y') {
    const delta = event.deltaY * deltaUnit
    if (!delta) return
    const direction = delta < 0 ? 1 : -1
    if (!viewport.value || !regions.value.length || (direction > 0 ? zoomLevel.value >= maxZoom.value : zoomLevel.value === 0)) {
      wheelZoomDelta = 0
      return
    }
    event.preventDefault()
    // Accumulate small trackpad deltas to avoid jumping several levels per gesture.
    if (wheelZoomDelta * delta < 0) wheelZoomDelta = 0
    wheelZoomDelta += delta
    if (Math.abs(wheelZoomDelta) < 40) return
    wheelZoomDelta = 0
    const pointerX = event.clientX - viewport.value.getBoundingClientRect().left
    return zoom(direction, Math.max(0, Math.min(viewportWidth.value, pointerX)))
  }
  wheelZoomDelta = 0
  const delta = (event.deltaX || (event.shiftKey ? event.deltaY : 0)) * deltaUnit
  if (!delta || (delta < 0 && scrollLeft.value <= 0) || (delta > 0 && scrollLeft.value >= maxScroll.value)) return
  event.preventDefault()
  following.value = false
  scrollTo(scrollLeft.value + delta)
}
function startDrag(event: PointerEvent) {
  suppressClick = false
  if (event.button !== 0 || event.isPrimary === false) return
  if ((event.target as HTMLElement).closest?.('button')) return
  closeMarker()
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
  draftTime.value = timeAtClientX(event.clientX)
  event.preventDefault()
}
function endDrag(event: PointerEvent) {
  if (!pointer || pointer.id !== event.pointerId) return
  const captured = dragging.value
  if (captured) seekAtClientX(event.clientX)
  pointer = null
  dragging.value = false
  draftTime.value = null
  if (captured && viewport.value?.hasPointerCapture(event.pointerId)) viewport.value.releasePointerCapture(event.pointerId)
}
function cancelDrag() { pointer = null; dragging.value = false; draftTime.value = null }
function suppressDragClick(event: MouseEvent) {
  if (!suppressClick || event.detail === 0) return
  event.preventDefault()
  event.stopPropagation()
  suppressClick = false
}
function chooseEvent(event: BusinessEvent) {
  closeMarker(true)
  following.value = true
  emit('select-event', event)
}
function timeAtClientX(clientX: number) {
  if (!viewport.value || !regions.value.length) return null
  const left = clientX - viewport.value.getBoundingClientRect().left + scrollLeft.value
  return Math.round(timeAt(left))
}
function seekAtClientX(clientX: number) {
  const target = timeAtClientX(clientX)
  if (target === null) return
  if (props.selectingRange) {
    emit('seek', target)
    return
  }
  let time = target
  const gap = regions.value.find(region => region.folded && region.start < target && target < region.end)
  if (gap) {
    const closerToNewer = gap.end - target <= target - gap.start
    time = gap.index === 0 || (gap.index < regions.value.length - 1 && closerToNewer) ? gap.end : gap.start
  }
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
async function zoom(direction: number, anchorX = viewportWidth.value / 2) {
  const next = Math.max(0, Math.min(maxZoom.value, zoomLevel.value + direction))
  if (next === zoomLevel.value) return
  const anchorTime = timeAt(scrollLeft.value + anchorX)
  closeMarker()
  following.value = false
  zoomLevel.value = next
  await nextTick()
  if (!disposed) scrollTo(leftAt(anchorTime) - anchorX)
}
watch(() => props.playheadMs, () => ensurePlayheadVisible())
watch(scrollLeft, () => closeMarker())
watch(() => props.loading, () => closeMarker())
watch(() => props.selectedEventId, async (id) => {
  closeMarker()
  if (!id) return
  await nextTick()
  if (disposed || id !== props.selectedEventId) return
  following.value = true
  const marker = eventMarkers.value.find(({ event }) => event.id === id)
  if (marker && (marker.left < scrollLeft.value + 18 || marker.left > scrollLeft.value + viewportWidth.value - 18)) {
    scrollTo(marker.left - viewportWidth.value / 2)
  }
})
watch([() => bounds.value.start, () => bounds.value.end], async () => {
  cancelDrag()
  closeMarker()
  following.value = true
  wheelZoomDelta = 0
  wheelAxis = undefined
  zoomLevel.value = 0
  await nextTick()
  if (!disposed) scrollTo(0)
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
onUnmounted(() => {
  disposed = true
  observer?.disconnect()
  cancelDrag()
})
watch(lane, (element, _, onCleanup) => {
  if (!element) return
  const doc = element.ownerDocument
  doc.addEventListener('pointerdown', onOutsidePointer, true)
  onCleanup(() => doc.removeEventListener('pointerdown', onOutsidePointer, true))
})
</script>

<style scoped>
.playback-timeline { min-width: 0; padding: 14px 16px 8px; background: var(--bg); }
.timeline-toolbar, .timeline-title, .timeline-actions, .timeline-meta, .timeline-legend { display: flex; align-items: center; flex-wrap: wrap; }
.timeline-toolbar, .timeline-meta { justify-content: space-between; gap: 8px 14px; }
.timeline-title { gap: 9px; }
.timeline-title h2 { margin: 0; font-size: 15px; }
.ruler-step { padding: 2px 7px; border-radius: 4px; background: var(--panel-alt); font-size: 11px; }
.timeline-actions { gap: 5px; }
.timeline-actions .btn { min-width: 32px; min-height: 32px; padding: 3px 8px; font-size: 12px; border-radius: 7px; }
.timeline-actions .pan-button, .timeline-actions .zoom-button { font-size: 17px; line-height: 1; }
.follow-button { margin-left: 3px; }
.follow-button.following { color: var(--accent); border-color: var(--border); background: var(--selected); }
.timeline-meta { margin-top: 10px; font-size: 11px; font-variant-numeric: tabular-nums; }
.timeline-legend { gap: 12px; }
.timeline-legend span { display: inline-flex; align-items: center; gap: 5px; }
.recording-key { width: 12px; height: 4px; background: var(--ok); border-radius: 2px; }
.alert-key { width: 6px; height: 6px; background: var(--warn); transform: rotate(45deg); }
.timeline-lane { position: relative; min-width: 0; margin-top: 6px; }
.timeline-viewport { position: relative; max-width: 100%; height: 86px; overflow-x: auto; overflow-y: hidden; overscroll-behavior-x: contain; cursor: crosshair; user-select: none; touch-action: pan-y; scrollbar-width: thin; scrollbar-color: var(--border-strong) transparent; }
.timeline-viewport:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.timeline-viewport.dragging { cursor: ew-resize; }
.timeline-track { position: relative; min-width: 100%; height: 74px; }
.timeline-track::before { content: ""; position: absolute; inset: 46px 0 auto; border-top: 1px solid var(--border); pointer-events: none; }
.time-tick { position: absolute; top: 5px; height: 44px; border-left: 1px solid var(--border); pointer-events: none; }
.time-tick > span { position: absolute; top: 0; left: 5px; white-space: nowrap; color: var(--muted); font-size: 11px; font-variant-numeric: tabular-nums; }
.recording-rail, .recorded-span { position: absolute; top: 33px; height: 8px; border-radius: 2px; pointer-events: none; }
.recording-rail { background: #192742; }
.recorded-span { background: var(--ok); opacity: .88; }
.recording-gap { position: absolute; top: 26px; height: 22px; overflow: hidden; text-align: center; color: var(--muted); font-size: 18px; line-height: 20px; }
.timeline-empty { padding: 15px 0; text-align: center; font-size: 12px; }
.event-marker { position: absolute; top: 48px; display: grid; place-items: center; width: 30px; height: 24px; transform: translateX(-50%); padding: 0; border: 0; border-radius: 5px; background: transparent; color: var(--warn); cursor: pointer; }
.event-marker.badge-high { color: var(--danger); }
.event-marker.badge-low { color: var(--accent); }
.event-marker:hover, .event-marker.selected { background: var(--panel-alt); }
.event-dot { display: inline-block; width: 10px; height: 10px; border-radius: 2px; background: currentColor; transform: rotate(45deg); }
.event-marker.selected .event-dot { box-shadow: 0 0 0 2px var(--bg), 0 0 0 3px currentColor; }
.event-group { color: var(--warn); width: 34px; }
.event-count { display: grid; place-items: center; min-width: 19px; height: 18px; padding-inline: 4px; border-radius: 6px; background: var(--warn-bg); border: 1px solid #75541f; font-size: 11px; font-weight: 600; font-variant-numeric: tabular-nums; }
.event-marker.selected .event-count { border-color: currentColor; }
.event-marker:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; }
.marker-picker { position: absolute; z-index: 5; bottom: calc(100% + 4px); width: min(276px, 100%); border: 1px solid var(--border-strong); border-radius: 9px; background: var(--panel); box-shadow: var(--shadow-panel); }
.marker-picker-header { display: flex; align-items: center; justify-content: space-between; padding: 5px 7px 5px 10px; border-bottom: 1px solid var(--border); font-size: 12px; }
.marker-picker-header .btn { min-height: 27px; padding: 0 7px; line-height: 1; border-radius: 5px; }
.marker-picker-list { max-height: min(192px, 38vh); padding: 4px; overflow: auto; overscroll-behavior: contain; }
.marker-picker-list button { display: flex; align-items: center; gap: 9px; width: 100%; min-height: 32px; padding: 5px 7px; text-align: left; border: 0; border-radius: 5px; background: transparent; font-size: 12px; cursor: pointer; }
.marker-picker-list button:hover { background: var(--panel-alt); }
.marker-picker-list button:focus-visible { outline-offset: -2px; }
.marker-picker-list time { color: var(--muted); font-variant-numeric: tabular-nums; white-space: nowrap; }
.scroll-hint { display: flex; gap: 4px 12px; flex-wrap: wrap; font-size: 11px; }
.scroll-hint kbd { font: inherit; color: var(--text); }
@media (hover: none) { .scroll-hint { display: none; } }
.playhead { z-index: 2; position: absolute; top: 24px; height: 25px; width: 2px; background: var(--accent); pointer-events: none; }
.playhead > span { position: absolute; top: -3px; left: -4px; width: 10px; height: 8px; border-radius: 2px; background: var(--accent); }
.playhead time { position: absolute; bottom: 100%; transform: translateX(-50%); padding: 1px 5px; border-radius: 4px; background: var(--selected); color: #fff; font-size: 11px; font-variant-numeric: tabular-nums; }
.range-highlight { position: absolute; top: 26px; height: 22px; background: #38bdf838; border-block: 1px solid var(--accent); pointer-events: none; }
.range-endpoint { position: absolute; top: 25px; transform: translateX(-50%); padding: 2px 4px; border-radius: 3px; background: var(--accent); color: #fff; font-size: 11px; pointer-events: none; }
@media (pointer: coarse) {
  .timeline-actions .btn { min-height: 40px; min-width: 38px; }
}
</style>
