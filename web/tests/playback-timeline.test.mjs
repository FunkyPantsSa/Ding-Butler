import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const { toLocalInput } = requireViewModule('../utils/format')
const base = Date.UTC(2026, 11, 5, 0, 0, 0)
const event = (id, seconds, extra = {}) => ({ id, stream_id: 'cam1', event_type: 'smoke', severity: 'warning', occurred_at: base + seconds * 1000, ...extra })
const segment = (start, end) => ({ segment_id: `seg-${start}`, stream_id: 'cam1', start_wall_ms: base + start * 1000, end_wall_ms: base + end * 1000, codec: 'h264', media_url: '/recording.mp4' })

function mount(overrides = {}) {
  const source = readFileSync(new URL('../src/components/PlaybackTimeline.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'playback-timeline' }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, mounted = [], unmounted = [], emitted = []
  vm.runInNewContext(code, {
    module, exports: module.exports, console, setTimeout, clearTimeout,
    window: { setTimeout, clearTimeout, addEventListener() {}, removeEventListener() {} },
    ResizeObserver: class { observe() {} disconnect() {} },
    require(id) {
      if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onBeforeUnmount(fn) { unmounted.push(fn) }, onUnmounted(fn) { unmounted.push(fn) } }
      return requireViewModule(id)
    },
  })
  const props = vue.reactive({ events: [], segments: [segment(0, 24 * 3600)], playheadMs: base, ...overrides })
  const state = module.exports.default.setup(props, { expose() {}, emit(...args) { emitted.push(args) } })
  const viewport = vue.markRaw({
    clientWidth: 600, scrollLeft: 0,
    querySelector() { return null },
    getBoundingClientRect() { return { left: 0, width: this.clientWidth } },
    setPointerCapture() {}, releasePointerCapture() {}, hasPointerCapture() { return true },
    scrollTo(value) { this.scrollLeft = value.left },
    addEventListener() {}, removeEventListener() {},
  })
  state.viewport.value = viewport
  state.viewportWidth.value = viewport.clientWidth
  return { state, props, viewport, emitted, mounted, dispose: () => unmounted.forEach(fn => fn()) }
}

function pointer(viewport, clientX, extra = {}) {
  return { clientX, clientY: 20, pointerId: 1, pointerType: 'mouse', isPrimary: true, button: 0, buttons: 1, target: viewport, currentTarget: viewport, preventDefault() {}, ...extra }
}

function mountPlayback() {
  const source = readFileSync(new URL('../src/views/PlaybackView.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'timeline-parent' }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, unmounted = []
  const store = vue.reactive({ activeStreamId: 'cam1', streams: [], events: [] })
  vm.runInNewContext(code, {
    module, exports: module.exports, console, setTimeout, clearTimeout, window: { setTimeout, clearTimeout },
    require(id) {
      if (id === 'vue') return { ...vue, onMounted() {}, onUnmounted(fn) { unmounted.push(fn) } }
      if (id === 'vue-router') return { useRoute: () => vue.reactive({ query: {}, fullPath: '/playback' }) }
      if (id === '../api/client') return { api: {} }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id.endsWith('.vue')) return {}
      return requireViewModule(id)
    },
  })
  return { state: module.exports.default.setup({}, { expose() {}, emit() {} }), dispose: () => unmounted.forEach(fn => fn()) }
}

test('timeline sorts events from oldest to newest with a deterministic tie break without mutating input', () => {
  const events = [event('later', 30), event('b', 10), event('a', 10)]
  const page = mount({ events })
  assert.deepEqual(Array.from(page.state.sortedEvents.value, item => item.id), ['a', 'b', 'later'])
  assert.deepEqual(events.map(item => item.id), ['later', 'b', 'a'])
  page.dispose()
})

test('event-only history keeps old saved events inside its timeline bounds', () => {
  const page = mount({ segments: [], events: [event('early', 0), event('late', 3600)] })
  const { start, end } = page.state.bounds.value
  assert.ok(Number.isFinite(start) && Number.isFinite(end) && end > start)
  assert.ok(start <= base)
  assert.ok(end >= base + 3600_000)
  assert.equal(page.state.eventMarkers.value.length, 2)
  page.dispose()
})

test('timeline places events chronologically and groups simultaneous events', () => {
  const page = mount({ events: [event('first', 0), event('middle', 3600), event('last', 10800), event('same-time', 3600)] })
  const byId = new Map(page.state.eventMarkers.value.map(marker => [marker.event.id, marker]))
  const first = byId.get('first'), middle = byId.get('middle'), last = byId.get('last'), simultaneous = byId.get('same-time')
  assert.ok(first && middle && last && simultaneous)
  assert.ok(first.left < middle.left && middle.left < last.left)
  assert.ok(Math.abs((last.left - first.left) / (middle.left - first.left) - 3) < 1e-8)
  assert.equal(middle.left, simultaneous.left)
  const group = page.state.visibleMarkers.value.find(marker => marker.events.some(item => item.id === 'middle'))
  assert.ok(group.events.some(item => item.id === 'same-time'))
  page.dispose()
})

test('unrecorded hours collapse into a narrow break while recorded time remains proportional', async () => {
  const page = mount({ segments: [segment(0, 60), segment(4 * 3600, 4 * 3600 + 60)], rangeStart: base - 3600_000, rangeEnd: base + 24 * 3600_000 })
  const { state } = page
  await state.zoom(1)
  assert.equal(state.intervals.value.length, 2)
  assert.equal(state.recordedDuration.value, 120_000, 'leading, trailing and internal empty time must not consume ruler duration')
  assert.ok(state.regions.value.filter(region => region.folded).every(region => region.width <= 22))
  assert.ok(state.trackWidth.value < 13_000, 'four empty hours must not expand the timeline')
  const newest = base + (4 * 3600 + 60) * 1000
  const [older, newer] = state.regions.value.filter(region => region.recorded)
  assert.equal(state.leftAt(newest), newer.right)
  assert.ok(state.leftAt(base) < state.leftAt(newest), 'older time must appear to the left of newer time')
  for (const seconds of [0, 15, 60, 4 * 3600, 4 * 3600 + 30, 4 * 3600 + 60]) {
    const time = base + seconds * 1000
    assert.ok(Math.abs(state.timeAt(state.leftAt(time)) - time) < 1, `wall time ${seconds}s must round-trip through its compressed position`)
  }
  assert.ok(Math.abs(older.width - newer.width) < 1e-8, 'equally long recordings retain equally long spans')
  assert.ok(state.ticks.value.every(tick => state.intervals.value.some(region => tick.time >= region.start && tick.time <= region.end)), 'ticks must never label a collapsed empty interval')
  page.dispose()
})

test('clicking either side of a folded break seeks to a real recording boundary', async () => {
  const page = mount({ segments: [segment(0, 60), segment(3600, 3660)], playheadMs: base + 1800_000 })
  const { state } = page
  assert.equal(state.playheadLeft.value, null, 'a missing recording must not create a misleading playback pointer')
  const gap = state.visibleGaps.value[0]
  assert.ok(gap)
  const click = clientX => state.seekOnTrack({ clientX, target: { closest() { return null } } })
  click(gap.left + gap.width * 0.25)
  click(gap.left + gap.width * 0.75)
  assert.deepEqual(page.emitted.map(item => Array.from(item)), [['seek', base + 60_000 - 1], ['seek', base + 3600_000]], 'an end boundary must stay inside the chosen recording instead of skipping over the gap')
  page.dispose()
})

test('overlapping recordings merge for ruler sizing and invalid segments do not corrupt time mapping', () => {
  const page = mount({ segments: [segment(0, 60), segment(30, 90), segment(90, 120), segment(200, 100), segment(NaN, 300), segment(500, Infinity)] })
  assert.equal(page.state.intervals.value.length, 1)
  assert.equal(page.state.recordedDuration.value, 120_000)
  assert.equal(page.state.gapsWidth.value, 0)
  assert.ok(Number.isFinite(page.state.trackWidth.value))
  assert.ok(page.state.visibleSegments.value.every(item => Number.isFinite(item.left) && item.width > 0))
  page.dispose()
})

test('independent saved events remain selectable without stretching empty hours or implying a recording', () => {
  const page = mount({ segments: [], events: [event('old', 0), event('new', 24 * 3600)] })
  assert.equal(page.state.eventMarkers.value.length, 2)
  assert.equal(page.state.visibleSegments.value.length, 0)
  assert.ok(page.state.trackWidth.value <= page.viewport.clientWidth, 'independent event anchors must not display a day of empty ruler')
  page.state.chooseEvent(page.state.sortedEvents.value[0])
  assert.equal(page.emitted[0][1].id, 'old')
  page.dispose()
})

test('zoom buttons enlarge a short recording immediately and preserve an anchor in compressed history', async () => {
  const short = mount({ segments: [segment(0, 20)], playheadMs: base + 10_000 })
  const shortWidth = short.state.contentWidth.value
  await short.state.zoom(1)
  assert.equal(short.state.contentWidth.value, shortWidth * 2, 'zoom doubles the content width independently of the ruler step')
  short.dispose()
  const page = mount({ segments: [segment(0, 1800), segment(6 * 3600, 6 * 3600 + 1800)] })
  await page.state.zoom(1)
  const center = base + 1200_000
  page.state.scrollTo(page.state.leftAt(center) - page.viewport.clientWidth / 2)
  const before = page.state.timeAt(page.viewport.scrollLeft + page.viewport.clientWidth / 2)
  await page.state.zoom(1)
  const after = page.state.timeAt(page.viewport.scrollLeft + page.viewport.clientWidth / 2)
  assert.ok(Math.abs(after - before) < 1)
  page.dispose()
})

test('a requested range with no recordings or events stays empty', () => {
  const page = mount({ segments: [], events: [], rangeStart: base, rangeEnd: base + 24 * 3600_000 })
  assert.equal(page.state.regions.value.length, 0)
  assert.equal(page.state.ticks.value.length, 0)
  assert.equal(page.state.playheadLeft.value, null)
  assert.equal(page.state.trackWidth.value, page.viewport.clientWidth)
  page.dispose()
})

test('timeline limits rendered ruler ticks to the visible portion of a day', async () => {
  const page = mount()
  assert.equal(page.state.trackWidth.value, page.state.viewportWidth.value)
  await page.state.zoom(1)
  await page.state.zoom(1)
  assert.ok(page.state.ticks.value.length > 0)
  assert.ok(page.state.ticks.value.length < 100, 'a day of history should not render every minute tick at once')
  page.state.scrollTo(page.state.trackWidth.value / 2)
  assert.ok(page.state.ticks.value.length < 100)
  assert.ok(page.state.ticks.value.some(tick => tick.time > base + 8 * 3600_000))
  page.dispose()
})

test('timeline opens on the newest playhead at the right side of the ruler', async () => {
  const latest = base + 24 * 3600_000
  const page = mount({ playheadMs: latest })
  page.mounted.forEach(fn => fn())
  await vue.nextTick()
  assert.equal(page.state.playheadLeft.value, page.state.leftAt(latest))
  assert.equal(page.viewport.scrollLeft, 0, 'the full range fits without scrolling before zooming')
  assert.ok(page.state.playheadLeft.value > page.viewport.scrollLeft + page.viewport.clientWidth / 2, 'the latest playhead should appear on the right half')
  assert.ok(page.state.playheadLeft.value <= page.viewport.scrollLeft + page.viewport.clientWidth)
  page.dispose()
})

test('dragging scrubs to the selected time and suppresses the release click', () => {
  const page = mount({ events: [event('chosen', 120)] })
  const { state, viewport } = page
  state.following.value = true
  state.startDrag(pointer(viewport, 300))
  state.moveDrag(pointer(viewport, 180))
  assert.equal(page.emitted.length, 0, 'drag movement previews a timestamp without repeatedly restarting playback')
  state.endDrag(pointer(viewport, 180))
  assert.equal(viewport.scrollLeft, 0, 'scrubbing must leave the timeline position stable')
  assert.ok(page.emitted.some(item => item[0] === 'seek'), 'dragging across the ruler must seek playback')
  assert.equal(state.following.value, true, 'playhead following resumes at the selected historical time')
  let prevented = false, stopped = false
  state.suppressDragClick({ detail: 1, preventDefault() { prevented = true }, stopPropagation() { stopped = true }, stopImmediatePropagation() { stopped = true } })
  assert.ok(prevented && stopped, 'a drag release must not activate an event beneath the pointer')
  assert.ok(page.emitted.every(item => item[0] === 'seek'), 'the suppressed release click must not activate an event marker')
  page.dispose()
})

test('an ordinary event click still selects and emits the original event', () => {
  const chosen = event('chosen', 120)
  const page = mount({ events: [chosen] })
  page.state.startDrag(pointer(page.viewport, 200))
  page.state.endDrag(pointer(page.viewport, 200))
  let stopped = false
  page.state.suppressDragClick({ preventDefault() { stopped = true }, stopPropagation() { stopped = true }, stopImmediatePropagation() { stopped = true } })
  assert.equal(stopped, false)
  page.state.chooseEvent(chosen)
  assert.equal(page.emitted.length, 1)
  assert.equal(page.emitted.at(-1)[0], 'select-event')
  assert.equal(page.emitted[0][1].id, chosen.id)
  page.dispose()
})

test('horizontal wheel and direction controls pan without changing magnification', async () => {
  const page = mount()
  const { state, viewport } = page
  await state.zoom(1)
  state.scrollTo(0)
  let prevented = false
  state.onWheel({ deltaX: 120, deltaY: 0, deltaMode: 0, ctrlKey: false, preventDefault() { prevented = true } })
  assert.ok(viewport.scrollLeft > 0)
  assert.equal(prevented, true)
  assert.equal(state.zoomLevel.value, 1)
  assert.equal(state.following.value, false)
  const prior = viewport.scrollLeft
  state.pan(1)
  assert.ok(viewport.scrollLeft > prior)
  state.pan(-1)
  assert.ok(viewport.scrollLeft >= 0)
  page.dispose()
})

test('Shift and diagonal horizontal gestures pan without spilling into zoom', async () => {
  const page = mount()
  const { state, viewport } = page
  await state.zoom(1)
  state.scrollTo(0)
  const wheel = (deltaX, deltaY, timeStamp, shiftKey = false) => ({
    clientX: 250, deltaX, deltaY, timeStamp, shiftKey, deltaMode: 0, preventDefault() {},
  })
  await state.onWheel(wheel(80, 10, 500))
  const afterHorizontal = viewport.scrollLeft
  await state.onWheel(wheel(5, -85, 510))
  assert.equal(viewport.scrollLeft, afterHorizontal + 5)
  assert.equal(state.zoomLevel.value, 1)
  await state.onWheel(wheel(0, 100, 520, true))
  assert.equal(viewport.scrollLeft, afterHorizontal + 105)
  assert.equal(state.zoomLevel.value, 1)
  await state.onWheel(wheel(5, -85, 800))
  assert.equal(state.zoomLevel.value, 2)
  page.dispose()
})

test('vertical wheel zooms in and out around the timestamp under the pointer', async () => {
  const page = mount()
  const { state, viewport } = page
  await state.zoom(1)
  state.scrollTo(state.maxScroll.value / 2)
  const clientX = 155
  const anchor = state.timeAt(viewport.scrollLeft + clientX)
  let prevented = 0
  const wheel = deltaY => ({ clientX, deltaX: 0, deltaY, deltaMode: 0, timeStamp: 100, preventDefault() { prevented++ } })
  await state.onWheel(wheel(-120))
  assert.equal(state.zoomLevel.value, 2)
  assert.ok(Math.abs(state.timeAt(viewport.scrollLeft + clientX) - anchor) < 1)
  await state.onWheel(wheel(120))
  assert.equal(state.zoomLevel.value, 1)
  assert.ok(Math.abs(state.timeAt(viewport.scrollLeft + clientX) - anchor) < 1)
  assert.equal(prevented, 2)
  assert.equal(state.following.value, false)
  assert.deepEqual(page.emitted, [])
  page.dispose()
})

test('small trackpad steps accumulate and vertical scrolling passes through at zoom limits', async () => {
  const page = mount()
  let prevented = 0
  const wheel = (deltaY, timeStamp) => ({ clientX: 200, deltaX: 0, deltaY, deltaMode: 0, timeStamp, preventDefault() { prevented++ } })
  await page.state.onWheel(wheel(120, 0))
  assert.equal(prevented, 0)
  await page.state.onWheel(wheel(-25, 200))
  await page.state.onWheel(wheel(-25, 220))
  assert.equal(page.state.zoomLevel.value, 1)
  await page.state.onWheel(wheel(-25, 230))
  await page.state.onWheel(wheel(-25, 500))
  assert.equal(page.state.zoomLevel.value, 1, 'separate gestures must not accumulate')
  page.state.zoomLevel.value = page.state.maxZoom.value
  await page.state.onWheel(wheel(-120, 520))
  assert.equal(prevented, 4)
  page.dispose()
})

test('zooming out preserves the center time when it remains within the scrollable range', async () => {
  const page = mount()
  const { state, viewport } = page
  await state.zoom(1)
  await state.zoom(1)
  state.scrollTo(state.maxScroll.value / 2)
  const centerBefore = state.timeAt(viewport.scrollLeft + viewport.clientWidth / 2)
  await state.zoom(-1)
  await vue.nextTick()
  const centerAfter = state.timeAt(viewport.scrollLeft + viewport.clientWidth / 2)
  assert.ok(Math.abs(centerAfter - centerBefore) < 2, 'zooming should keep the same visible center time')
  page.dispose()
})

test('following playback brings the playhead into view and resumes after manual panning', async () => {
  const page = mount({ playheadMs: base + 12 * 3600_000 })
  page.state.following.value = false
  page.state.followPlayhead()
  await vue.nextTick()
  assert.equal(page.state.following.value, true)
  const position = page.state.playheadLeft.value
  assert.equal(typeof position, 'number')
  assert.ok(position >= page.viewport.scrollLeft)
  assert.ok(position <= page.viewport.scrollLeft + page.viewport.clientWidth)
  page.dispose()
})

test('clicking a ruler position emits its wall time while marker clicks do not seek twice', () => {
  const page = mount()
  const { state, viewport } = page
  const targetTime = base + 2 * 3600_000
  const clientX = state.leftAt(targetTime) - viewport.scrollLeft
  state.seekOnTrack({ clientX, target: { closest() { return null } } })
  assert.equal(page.emitted.length, 1)
  assert.equal(page.emitted[0][0], 'seek')
  assert.equal(page.emitted[0][1], targetTime)
  state.seekOnTrack({ clientX, target: { closest() { return { tagName: 'BUTTON' } } } })
  assert.equal(page.emitted.length, 1, 'selecting an event must not also trigger an unrelated track seek')
  page.dispose()
})

test('wheel gestures preserve browser zoom and pass through at the timeline boundaries', async () => {
  const page = mount()
  await page.state.zoom(1)
  page.state.scrollTo(0)
  let prevented = 0
  const wheel = extra => ({ deltaX: 0, deltaY: 120, shiftKey: true, deltaMode: 0, ctrlKey: false, metaKey: false, preventDefault() { prevented++ }, ...extra })
  page.state.onWheel(wheel({ shiftKey: false, ctrlKey: true }))
  page.state.onWheel(wheel({ shiftKey: false, metaKey: true }))
  page.state.onWheel(wheel({ deltaY: -120 }))
  assert.equal(prevented, 0)
  assert.equal(page.viewport.scrollLeft, 0)
  page.viewport.scrollLeft = page.state.trackWidth.value - page.viewport.clientWidth
  page.state.syncScroll()
  page.state.onWheel(wheel({}))
  assert.equal(prevented, 0)
  page.dispose()
})

test('event metadata and renewed recording URLs preserve manual browsing when time bounds are unchanged', async () => {
  const page = mount({ events: [event('updated', 120)] })
  await page.state.zoom(1)
  page.state.pan(1)
  const left = page.viewport.scrollLeft
  assert.equal(page.state.following.value, false)
  page.props.events = [{ ...page.props.events[0], summary: '片段已生成', clip_url: '/ready.mp4' }]
  page.props.segments = page.props.segments.map(item => ({ ...item, media_url: '/renewed-token.mp4' }))
  await vue.nextTick()
  await vue.nextTick()
  assert.equal(page.viewport.scrollLeft, left)
  assert.equal(page.state.scrollLeft.value, left)
  assert.equal(page.state.following.value, false, 'background metadata must not re-enable following')
  page.dispose()
})

test('programmatic scroll preserves following while a native scroll change pauses future playhead tracking', async () => {
  const page = mount({ playheadMs: base + 12 * 3600_000 })
  await page.state.zoom(1)
  await page.state.zoom(1)
  await page.state.zoom(1)
  page.state.followPlayhead()
  const followedLeft = page.viewport.scrollLeft
  page.state.syncScroll({ type: 'scroll' })
  assert.equal(page.state.following.value, true, 'the browser scroll event caused by following must not disable following')
  page.viewport.scrollLeft = followedLeft + 120
  page.state.syncScroll({ type: 'scroll' })
  assert.equal(page.state.following.value, false)
  const manualLeft = page.viewport.scrollLeft
  page.props.playheadMs = base + 18 * 3600_000
  await vue.nextTick()
  assert.equal(page.viewport.scrollLeft, manualLeft, 'playback updates must not reclaim the manually positioned viewport')
  page.state.followPlayhead()
  assert.equal(page.state.following.value, true)
  assert.ok(page.viewport.scrollLeft > manualLeft, 'following a newer timestamp should move right on the ascending timeline')
  page.dispose()
})

test('a released mouse cancels stale dragging and drag suppression keeps keyboard activation available', () => {
  const page = mount({ events: [event('chosen', 120)] })
  const { state, viewport } = page
  state.startDrag(pointer(viewport, 300))
  state.moveDrag(pointer(viewport, 180, { buttons: 0 }))
  state.moveDrag(pointer(viewport, 100))
  assert.equal(viewport.scrollLeft, 0, 're-entering the viewport after release must not resume an old drag')
  state.startDrag(pointer(viewport, 300))
  state.moveDrag(pointer(viewport, 180))
  state.endDrag(pointer(viewport, 180, { buttons: 0 }))
  let prevented = false
  state.suppressDragClick({ detail: 0, preventDefault() { prevented = true }, stopPropagation() { prevented = true } })
  assert.equal(prevented, false, 'keyboard-generated button clicks have detail=0 and must remain usable')
  state.chooseEvent(page.props.events[0])
  assert.equal(page.emitted.at(-1)[0], 'select-event')
  page.dispose()
})

test('dense alerts in folded gaps do not change the scale or recording positions', async () => {
  const page = mount({ segments: [segment(0, 60), segment(3600, 3660)], rangeStart: base - 60_000, rangeEnd: base + 3720_000 })
  const { state } = page
  await state.zoom(1)
  const snapshot = () => ({
    scale: state.pixelsPerMs.value,
    ticks: state.tickLabel.value,
    width: state.trackWidth.value,
    recordings: Array.from(state.regions.value.filter(region => region.recorded), ({ left, right }) => [left, right]),
  })
  const before = snapshot()
  page.props.events = Array.from({ length: 100 }, (_, index) => event(`dense-${index}`, 1800 + index))
  assert.deepEqual(snapshot(), before)
  assert.equal(state.markerGroups.value.length, 1)
  assert.equal(state.markerGroups.value[0].events.length, 100)
  page.dispose()
})

test('one visible alert row groups nearby events and opens a chooser without seeking', async () => {
  const events = Array.from({ length: 15 }, (_, index) => event(`nearby-${index}`, index))
  events.push(event('later', 12 * 3600))
  const page = mount({ events })
  const { state } = page
  const group = state.visibleMarkers.value[0]
  assert.equal(group.events.length, 15)
  let focusCalls = 0
  await state.activateMarker(group, { currentTarget: { focus() { focusCalls++ } } })
  assert.equal(state.openedMarker.value, group)
  assert.deepEqual(page.emitted, [])
  state.chooseEvent(group.events[4])
  assert.equal(state.openedMarker.value, undefined)
  assert.equal(focusCalls, 1)
  assert.equal(page.emitted[0][1].id, 'nearby-4')

  state.zoomLevel.value = 4
  state.scrollTo(state.leftAt(base + 12 * 3600_000) - 200)
  assert.equal(state.visibleMarkers.value.length, 1)
  const single = state.visibleMarkers.value[0]
  assert.deepEqual(Array.from(single.events, item => item.id), ['later'])
  await state.activateMarker(single, {})
  assert.equal(page.emitted[1][1].id, 'later')
  state.scrollTo(state.leftAt(base + 1800_000))
  assert.equal(state.visibleMarkers.value.length, 0)
  page.dispose()
})

test('independent saved clips expose their real timeline coverage and support seeking within it', () => {
  const page = mountPlayback()
  page.state.fromTime.value = toLocalInput(new Date(base + 25_000))
  page.state.toTime.value = toLocalInput(new Date(base + 40_000))
  page.state.playEventClip(event('clip', 30, { clip_url: '/saved.mp4', clip_start_wall_ms: base + 20_000, clip_end_wall_ms: base + 50_000 }))
  assert.equal(page.state.chrono.value.length, 0, 'saved clips do not become original recording segments')
  assert.equal(page.state.timelineSegments.value.length, 1)
  assert.equal(page.state.timelineDisplayRange.value.start, base + 20_000)
  assert.equal(page.state.timelineDisplayRange.value.end, base + 50_000)
  const timeline = mount({ segments: page.state.timelineSegments.value, events: [page.state.selectedEvent.value], playheadMs: base + 32_000 })
  assert.notEqual(timeline.state.playheadLeft.value, null, 'the saved clip playback pointer remains visible between event timestamps')
  page.state.seekFromTimeline(base + 35_000)
  assert.equal(page.state.activeSeg.value.codec, 'event-clip')
  assert.equal(page.state.selectedEvent.value.id, 'clip')
  assert.equal(page.state.startAt.value, 15)
  assert.equal(page.state.playheadMS.value, base + 35_000)
  page.state.selectSeg(segment(60, 90))
  assert.equal(page.state.timelineSegments.value.length, 0, 'leaving a clip removes its temporary timeline coverage')
  timeline.dispose()
  page.dispose()
})

test('saved clips with reliable timestamps advance the playback pointer and clamp it at the clip end', () => {
  const page = mountPlayback()
  page.state.playEventClip(event('clip', 30, { clip_url: '/saved.mp4', clip_start_wall_ms: base + 20_000, clip_end_wall_ms: base + 50_000 }))
  assert.equal(page.state.playheadMS.value, base + 30_000)
  page.state.onTimeUpdate(12)
  assert.equal(page.state.clipElapsed.value, 12)
  assert.equal(page.state.playheadMS.value, base + 32_000)
  page.state.onTimeUpdate(90)
  assert.equal(page.state.clipElapsed.value, 90)
  assert.equal(page.state.playheadMS.value, base + 50_000)
  page.state.selectedEvent.value = { ...page.state.selectedEvent.value, clip_end_wall_ms: undefined }
  page.state.onTimeUpdate(35)
  assert.equal(page.state.playheadMS.value, base + 55_000, 'a missing clip end must not invent a boundary')
  page.dispose()
})

test('saved clips without a reliable starting timestamp preserve the selected event wall time', () => {
  const page = mountPlayback()
  page.state.playEventClip(event('legacy-clip', 30, { clip_url: '/legacy.mp4' }))
  page.state.onTimeUpdate(12)
  assert.equal(page.state.clipElapsed.value, 12)
  assert.equal(page.state.playheadMS.value, base + 30_000, 'clip elapsed seconds alone cannot reconstruct its wall clock')
  page.state.selectedEvent.value = { ...page.state.selectedEvent.value, clip_start_wall_ms: NaN }
  page.state.onTimeUpdate(15)
  assert.equal(page.state.clipElapsed.value, 15)
  assert.equal(page.state.playheadMS.value, base + 30_000, 'an invalid start timestamp must not corrupt the pointer')
  page.dispose()
})

test('seeking into a recording gap selects the next recording and clears event selection', () => {
  const page = mountPlayback()
  page.state.segments.value = [segment(60, 90), segment(0, 30)]
  page.state.selectSeg(page.state.chrono.value[0])
  page.state.selectedEvent.value = event('previous-event', 10)
  page.state.seekFromTimeline(base + 45_000)
  assert.equal(page.state.activeSeg.value.segment_id, 'seg-60')
  assert.equal(page.state.playheadMS.value, base + 60_000)
  assert.equal(page.state.startAt.value, 0)
  assert.equal(page.state.selectedEvent.value, null)
  assert.match(page.state.playbackMsg.value, /下一段录像/)
  page.dispose()
})
