import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const root = fileURLToPath(new URL('../', import.meta.url))
const deferred = () => {
  let resolve
  const promise = new Promise((r) => { resolve = r })
  return { promise, resolve }
}
const plain = (value) => JSON.parse(JSON.stringify(value))

// Execute the real setup functions with controlled API replies and lifecycle hooks.
// No browser, camera, backend, or production data is used by these regressions.
function loadSource(file, overrides = {}, globals = {}) {
  let source = readFileSync(root + file, 'utf8')
  const hooks = { mounted: [], unmounted: [] }
  if (file.endsWith('.vue')) {
    source = compileScript(parse(source).descriptor, { id: 'regression' }).content
  }
  const code = transformSync(source, {
    loader: 'ts', format: 'cjs', define: { 'import.meta.env': '{}' },
  }).code
  const module = { exports: {} }
  let nextTimer = 0
  const timers = new Map()
  const intervals = new Map()
  const timerApi = {
    setTimeout(fn) { const id = ++nextTimer; timers.set(id, fn); return id },
    clearTimeout(id) { timers.delete(id) },
    setInterval(fn) { const id = ++nextTimer; intervals.set(id, fn); return id },
    clearInterval(id) { intervals.delete(id) },
  }
  vm.runInNewContext(code, {
    module, exports: module.exports,
    require(id) {
      if (Object.hasOwn(overrides, id)) return overrides[id]
      if (id === 'vue') return {
        ...vue,
        onMounted(fn) { hooks.mounted.push(fn) },
        onUnmounted(fn) { hooks.unmounted.push(fn) },
      }
      if (id.endsWith('.vue')) return {}
      return require(id)
    },
    ...timerApi, window: timerApi, console, URL, AbortController,
    ...globals,
  }, { filename: file })
  return { exports: module.exports, hooks, timers, intervals }
}
function component(file, api, store, props = {}, route = { query: {}, fullPath: '/playback' }) {
  const loaded = loadSource(file, {
    '../api/client': { api },
    '../stores/butler': { useButlerStore: () => store },
    'vue-router': { useRoute: () => vue.reactive(route) },
  })
  return { ...loaded, state: loaded.exports.default.setup(vue.reactive(props), { expose() {}, emit() {} }) }
}
function storeWith(api, subscribeEvents = () => () => {}) {
  return loadSource('src/stores/butler.ts', { '../api/client': { api, subscribeEvents } }).exports.useButlerStore(require('pinia').createPinia())
}

test('database browser rejects older table replies and clears the previous record details', async () => {
  const old = deferred()
  const fresh = deferred()
  const { state } = component('src/views/DatabaseView.vue', {
    getDatabaseTable: (table) => table === 'detection_events' ? old.promise : fresh.promise,
  }, {})
  state.detailRow.value = { private: 'old-row' }
  const first = state.loadTable(2)
  assert.equal(state.detailRow.value, null)
  state.selectedTable.value = 'business_events'
  fresh.resolve({ table: 'business_events', columns: ['id'], rows: [{ id: 'current' }], total: 1, page: 1, page_size: 25 })
  await Promise.resolve()
  old.resolve({ table: 'detection_events', columns: ['id'], rows: [{ id: 'stale' }], total: 100, page: 2, page_size: 25 })
  await first
  assert.equal(state.tableData.value.table, 'business_events')
  assert.equal(state.tableData.value.rows[0].id, 'current')
  assert.equal(state.page.value, 1)
})

test('database cleanup preview is invalidated by parameter edits even when the user restores the old value', async () => {
  const reply = deferred()
  const { state } = component('src/views/DatabaseView.vue', { previewDatabaseCleanup: () => reply.promise }, {})
  const request = state.previewCleanup()
  state.retainDays.value = 30
  state.retainDays.value = 7
  state.confirmed.value = true
  reply.resolve({ scope: 'detections', retain_days: 7, before_ms: 123456, counts: { detection_events: 120 } })
  await request
  assert.equal(state.cleanupPreview.value, null)
  assert.equal(state.previewLoading.value, false)
  state.retainDays.value = 0
  assert.equal(state.validRetention.value, false)
  assert.equal(state.confirmed.value, false)
})

test('database cleanup requires confirmation, preserves the preview cutoff, and prevents duplicate execution', async () => {
  const cleanup = deferred()
  const calls = []
  const { state } = component('src/views/DatabaseView.vue', {
    cleanupDatabase: (body) => { calls.push(plain(body)); return cleanup.promise },
    getDatabase: async () => ({ driver: 'postgres', size_bytes: 1024, size_kind: 'database', tables: [], retain_days: 7, notes: [] }),
    getDatabaseTable: async () => ({ table: 'detection_events', columns: [], rows: [], total: 0, page: 1, page_size: 25 }),
  }, {})
  state.cleanupPreview.value = { scope: 'history', retain_days: 30, before_ms: 999, counts: { business_events: 5, detection_events: 10 } }
  state.cleanupScope.value = 'history'
  state.retainDays.value = 30
  // Parameter edits require a new preview.
  assert.equal(state.cleanupPreview.value, null)
  state.cleanupPreview.value = { scope: 'history', retain_days: 30, before_ms: 999, counts: { business_events: 5, detection_events: 10 } }
  await state.executeCleanup()
  assert.equal(calls.length, 0)
  state.confirmed.value = true
  const execution = state.executeCleanup()
  assert.equal(state.cleaning.value, true)
  await state.executeCleanup()
  assert.deepEqual(calls, [{ scope: 'history', retain_days: 30, before_ms: 999, confirm: true }])
  cleanup.resolve({ scope: 'history', before_ms: 999, deleted: { business_events: 4, detection_events: 10 } })
  await execution
  assert.equal(state.cleaning.value, false)
  assert.equal(state.cleanupPreview.value, null)
  assert.match(state.cleanupMessage.value, /14/)
  assert.match(state.cleanupMessage.value, /媒体文件未删除/)
  assert.equal(state.driverLabel.value, 'PostgreSQL')
})

test('failed database cleanup cannot report success or reuse a possibly expired preview', async () => {
  const { state } = component('src/views/DatabaseView.vue', {
    cleanupDatabase: async () => { throw new Error('preview expired') },
  }, {})
  state.cleanupPreview.value = { scope: 'detections', retain_days: 7, before_ms: 999, counts: { detection_events: 10 } }
  state.confirmed.value = true
  await state.executeCleanup()
  assert.equal(state.cleanupMessage.value, '')
  assert.match(state.cleanupError.value, /清理失败/)
  assert.equal(state.cleanupPreview.value, null)
  assert.equal(state.confirmed.value, false)
  assert.equal(state.cleaning.value, false)
})

test('logout closes SSE, clears private state, and discards pending replies and queued events', async () => {
  const streams = deferred()
  const events = deferred()
  const status = deferred()
  let receive
  let closed = false
  const store = storeWith({ getStreams: () => streams.promise, getEvents: () => events.promise, getSystemStatus: () => status.promise },
    (onEvent, onStatus) => { receive = onEvent; onStatus(true); return () => { closed = true } })
  const pending = [store.loadStreams(), store.loadEvents(), store.loadStatus()]
  store.startSSE()
  assert.equal(store.sseConnected, true)
  store.clearSession()
  assert.equal(closed, true)
  streams.resolve({ streams: [{ id: 'private-camera' }] })
  events.resolve({ events: [{ id: 'private-event' }] })
  status.resolve({ secret: 'private-status' })
  receive({ id: 'queued-event' })
  await Promise.all(pending)
  assert.deepEqual(plain(store.streams), [])
  assert.deepEqual(plain(store.events), [])
  assert.deepEqual(plain(store.toasts), [])
  assert.equal(store.systemStatus, null)
  assert.equal(store.sseConnected, false)
})

test('older stream responses cannot overwrite the current stream list', async () => {
  const old = deferred()
  const fresh = deferred()
  let calls = 0
  const store = storeWith({ getStreams: () => (++calls === 1 ? old.promise : fresh.promise) })
  const first = store.loadStreams()
  const second = store.loadStreams()
  fresh.resolve({ streams: [{ id: 'new' }] })
  await second
  old.resolve({ streams: [{ id: 'old' }] })
  await first
  assert.equal(store.activeStreamId, 'new')
  assert.deepEqual(plain(store.streams), [{ id: 'new' }])
})

test('SSE respects event filters and connection errors update online status', async () => {
  let receive, connection
  const store = storeWith({ getEvents: async () => ({ events: [] }) }, (onEvent, onStatus) => {
    receive = onEvent; connection = onStatus; return () => {}
  })
  await store.loadEvents({ stream_id: 'B', type: 'fall', from: '100', to: '200' })
  store.startSSE()
  assert.equal(store.sseConnected, false)
  connection(true)
  assert.equal(store.sseConnected, true)
  const good = { id: 'yes', stream_id: 'B', event_type: 'fall', occurred_at: 150 }
  receive({ ...good, id: 'wrong-camera', stream_id: 'A' })
  receive({ ...good, id: 'wrong-type', event_type: 'fire' })
  receive({ ...good, id: 'too-old', occurred_at: 99 })
  receive(good)
  assert.deepEqual(plain(store.events), [good])
  connection(false)
  assert.equal(store.sseConnected, false)
})

test('playback clears old selection and rejects out-of-order camera responses', async () => {
  const old = deferred()
  const fresh = deferred()
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: (id) => id === 'A' ? old.promise : fresh.promise,
    getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' })
  state.activeSeg.value = { segment_id: 'old-private-video' }
  const first = state.load()
  assert.equal(state.activeSeg.value, null)
  state.streamId.value = 'B'
  const second = state.load()
  fresh.resolve({ segments: [{ segment_id: 'B1', codec: 'h264' }] })
  await second
  old.resolve({ segments: [{ segment_id: 'A1', codec: 'h264' }] })
  await first
  assert.equal(state.activeSeg.value.segment_id, 'B1')
  state.jumpToEvent({ id: 'event', occurred_at: 50, clip_url: '/api/media/ref_clip', clip_mime_type: 'video/mp4' })
  assert.equal(state.activeSeg.value.codec, 'event-clip')
  assert.equal(state.activeSeg.value.mime_type, 'video/mp4')
})

test('extensionless event clips use video and JPEG MIME selects the image fallback', async () => {
  const props = vue.reactive({ src: '/api/media/ref_clip', isClip: true, mimeType: 'video/mp4' })
  const loaded = loadSource('src/components/MediaPreview.vue')
  const state = loaded.exports.default.setup(props, { expose() {}, emit() {} })
  assert.equal(state.imageFallback.value, false)
  props.mimeType = 'image/jpeg'
  await vue.nextTick()
  assert.equal(state.imageFallback.value, true)
  props.src = '/api/media/another_clip'
  props.mimeType = undefined
  await vue.nextTick()
  assert.equal(state.imageFallback.value, false)
})

test('calibration switches clear drafts, block saving stale zones, and ignore late responses', async () => {
  const old = deferred()
  const fresh = deferred()
  let saves = 0
  const { state, hooks } = component('src/views/CalibrationView.vue', {
    getCalibration: (id) => id === 'A' ? old.promise : fresh.promise,
    getCalibrations: async () => ({ items: [] }),
    putCalibration: async () => { saves++; return { version: 9 } },
  }, { activeStreamId: 'A', streams: [{ id: 'A' }, { id: 'B' }], loadStreams: async () => {} })
  const mounted = hooks.mounted[0]()
  state.draftPoints.value = [[0.1, 0.2], [0.3, 0.4]]
  state.streamId.value = 'B'
  const second = state.load()
  assert.deepEqual(plain(state.draftPoints.value), [])
  await state.save()
  assert.equal(saves, 0)
  fresh.resolve({ version: 2, snapshot_url: '/B.jpg', polygons: { danger_zones: [{ name: 'B zone' }] } })
  await second
  old.resolve({ version: 1, snapshot_url: '/A.jpg', polygons: { danger_zones: [{ name: 'A zone' }] } })
  await mounted
  assert.equal(state.calVersion.value, 2)
  assert.equal(state.loadedStreamId.value, 'B')
  assert.equal(state.snapUrl.value, '/B.jpg')
  assert.equal(state.polygons.value.danger_zones[0].name, 'B zone')
})

test('live camera changes reject detections and presets from the previous camera', async () => {
  const store = vue.reactive({
    streams: [{ id: 'A', internal_rtsp_url: 'mock://A', analysis_active: true }, { id: 'B', internal_rtsp_url: 'mock://B', analysis_active: true }],
    activeStreamId: 'A', loadStreams: async () => {},
    get activeStream() { return this.streams.find((s) => s.id === this.activeStreamId) },
  })
  const api = {
    getLiveToken: async () => ({ frame_url: '', mp4_url: '' }),
    getSystemStatus: async () => ({}),
    getAnalyzerStatus: async () => ({ sessions: {} }),
    getPresets: async () => ({ presets: [] }),
    getDetections: async () => ({ detections: [] }),
  }
  const { state, hooks } = component('src/views/LiveView.vue', api, store)
  await hooks.mounted[0]()
  const oldPresets = deferred()
  const oldDetections = deferred()
  api.getPresets = (id) => id === 'A' ? oldPresets.promise : Promise.resolve({ presets: [{ preset_id: 2, name: 'B preset' }] })
  api.getDetections = (id) => id === 'A' ? oldDetections.promise : Promise.resolve({ detections: [{ event_id: 'B detection', type: 'PERSON', confidence: 0.9, bbox: {} }] })
  const presetRequest = state.loadPresets()
  const detectionRequest = state.loadDetections()
  store.activeStreamId = 'B'
  await vue.nextTick()
  await Promise.resolve()
  oldPresets.resolve({ presets: [{ preset_id: 1, name: 'A preset' }] })
  oldDetections.resolve({ detections: [{ event_id: 'A detection', type: 'PERSON', confidence: 0.9, bbox: {} }] })
  await Promise.all([presetRequest, detectionRequest])
  assert.equal(state.presets.value[0].name, 'B preset')
  assert.equal(state.boxes.value[0].event_id, 'B detection')
  for (const unmount of hooks.unmounted) unmount()
})

test('quick calibration preview toggles do not leak polling intervals', async () => {
  const firstToken = deferred()
  const secondToken = deferred()
  let calls = 0
  const { state, hooks, intervals } = component('src/views/CalibrationView.vue', {
    getCalibration: async () => ({ snapshot_url: '/A.jpg' }),
    getCalibrations: async () => ({ items: [] }),
    getLiveToken: () => ++calls === 1 ? firstToken.promise : secondToken.promise,
  }, { activeStreamId: 'A', streams: [{ id: 'A' }], loadStreams: async () => {} })
  await hooks.mounted[0]()
  const firstStart = state.startLivePreview()
  state.stopLivePreview()
  const secondStart = state.startLivePreview()
  firstToken.resolve({ frame_url: '' })
  await firstStart
  assert.equal(intervals.size, 0)
  secondToken.resolve({ frame_url: '' })
  await secondStart
  assert.equal(intervals.size, 2)
  for (const unmount of hooks.unmounted) unmount()
  assert.equal(intervals.size, 0)
})

test('playback starts at the oldest recording, seeks within events, and keeps advancing chronologically', async () => {
  const base = Date.UTC(2026, 11, 4, 10, 0, 0)
  const seg = (id, start, end) => ({ segment_id: id, stream_id: 'A', start_wall_ms: base + start * 1000, end_wall_ms: base + end * 1000, codec: 'h264', media_url: '/' + id })
  const recordings = [seg('third', 50, 70), seg('second', 20, 40), seg('first', 0, 20)]
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: recordings }), getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' })
  await state.load()
  assert.equal(state.activeSeg.value.segment_id, 'first')
  assert.equal(state.continuous.value, true)
  state.jumpToEvent({ id: 'event', stream_id: 'A', occurred_at: base + 35000 })
  assert.equal(state.activeSeg.value.segment_id, 'first')
  assert.equal(state.startAt.value, 10)
  state.jumpToEvent({ id: 'event', stream_id: 'A', occurred_at: base + 35000 }, 0)
  assert.equal(state.activeSeg.value.segment_id, 'second')
  assert.equal(state.startAt.value, 15)
  assert.equal(state.selectedEventRecorded.value, true)
  const request = state.playRequest.value
  state.jumpToEvent({ id: 'event', stream_id: 'A', occurred_at: base + 35000 }, 0)
  assert.equal(state.playRequest.value, request + 1, 'the same event must seek and resume again')
  assert.equal(state.nextVideoURL.value, '/third')
  state.onVideoEnded()
  assert.equal(state.activeSeg.value.segment_id, 'third')
  assert.match(state.playbackMsg.value, /10.0 秒/)
  state.onVideoEnded()
  assert.match(state.playbackMsg.value, /末尾/)
})

test('playback uses the same second-precision time window for events and recordings and rejects reversed dates', async () => {
  let segmentCalls = 0
  let eventParams
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => { segmentCalls++; return { segments: [] } },
    getEvents: async (params) => { eventParams = params; return { events: [] } },
  }, { activeStreamId: 'A' })
  state.fromTime.value = '2026-12-04T10:00:03'
  state.toTime.value = '2026-12-04T10:05:47'
  await state.load()
  assert.equal(eventParams.from, String(new Date(state.fromTime.value).getTime()))
  assert.equal(eventParams.to, String(new Date(state.toTime.value).getTime()))
  assert.equal(state.toLocalInput(new Date(2026, 11, 4, 10, 5, 47)), '2026-12-04T10:05:47')
  state.fromTime.value = '2026-12-04T10:06:00'
  await state.load()
  assert.equal(segmentCalls, 1)
  assert.match(state.loadError.value, /起止时间/)
})

test('video seeks after metadata, clamps historical short recordings, and exposes blocked autoplay', async () => {
  const props = vue.reactive({ src: '/first', isClip: true, mimeType: 'video/mp4', startAt: 10, playRequest: 1 })
  const loaded = loadSource('src/components/MediaPreview.vue')
  const state = loaded.exports.default.setup(props, { expose() {}, emit() {} })
  await vue.nextTick()
  let playCalls = 0
  const player = vue.markRaw({ readyState: 1, duration: 3.1, currentTime: 0,
    load() {}, play() { playCalls++; return Promise.resolve() } })
  state.video.value = player
  state.onLoadedMetadata()
  await Promise.resolve()
  assert.ok(player.currentTime > 3 && player.currentTime < 3.1)
  assert.equal(playCalls, 1)
  player.play = async () => { throw { name: 'NotAllowedError' } }
  await state.play()
  assert.equal(state.autoplayBlocked.value, true)
  player.play = async () => {}
  await state.play()
  assert.equal(state.autoplayBlocked.value, false)
  props.startAt = 1.2
  props.playRequest++
  await vue.nextTick()
  await vue.nextTick()
  await new Promise(setImmediate)
  assert.equal(player.currentTime, 1.2)
})

test('SSE clip readiness merges the event without losing its status or displaying another alarm', async () => {
  let receive
  const event = { id: 'event', stream_id: 'A', event_type: 'fall', status: 'acked', occurred_at: 150, snapshot_url: '/snapshot' }
  const store = storeWith({ getEvents: async () => ({ events: [event] }) }, (fn) => { receive = fn; return () => {} })
  await store.loadEvents({ stream_id: 'A' })
  store.startSSE()
  receive({ id: 'event', clip_url: '/clip', clip_mime_type: 'video/mp4', clip_status: 'ready' })
  assert.equal(store.events.length, 1)
  assert.equal(store.events[0].clip_url, '/clip')
  assert.equal(store.events[0].status, 'acked')
  assert.equal(store.events[0].snapshot_url, '/snapshot')
  assert.equal(store.toasts.length, 0)
})


test('an event link selects its camera and history and falls back to the saved clip when the ring recording expired', async () => {
  const event = { id: 'historic', stream_id: 'B', event_type: 'fall', occurred_at: 1700000000000, clip_url: '/saved-clip', clip_mime_type: 'video/mp4' }
  let queriedCamera
  const { state, hooks } = component('src/views/PlaybackView.vue', {
    getEventDetail: async (id) => { assert.equal(id, 'historic'); return event },
    getSegments: async (id) => { queriedCamera = id; return { segments: [] } },
    getEvents: async () => ({ events: [event] }),
  }, { activeStreamId: 'A' }, {}, { query: { event_id: 'historic', stream_id: 'B', time: String(event.occurred_at) }, fullPath: '/playback?event_id=historic' })
  await hooks.mounted[0]()
  assert.equal(queriedCamera, 'B')
  assert.equal(state.streamId.value, 'B')
  assert.ok(new Date(state.fromTime.value).getTime() <= event.occurred_at - 25000)
  assert.ok(new Date(state.toTime.value).getTime() >= event.occurred_at + 25000)
  assert.equal(state.activeSeg.value.media_url, '/saved-clip')
  assert.equal(state.selectedEventRecorded.value, false, 'precise event seek is unavailable without the original recording')
  state.onTimeUpdate(12)
  assert.equal(state.clipElapsed.value, 12)
  assert.equal(state.playheadMS.value, event.occurred_at, 'saved clip duration does not imply an exact wall-clock start')
  for (const unmount of hooks.unmounted) unmount()
})

test('clip readiness reaches the selected playback event without another page refresh', async () => {
  const event = { id: 'waiting', stream_id: 'A', occurred_at: 150, snapshot_url: '/snapshot', clip_status: 'pending' }
  const store = vue.reactive({ activeStreamId: 'A', events: [event] })
  const { state } = component('src/views/PlaybackView.vue', {}, store)
  state.streamEvents.value = [event]
  state.jumpToEvent(event)
  assert.equal(state.selectedEvent.value.clip_url, undefined)
  store.events = [{ ...event, clip_url: '/ready-clip', clip_status: 'ready' }]
  await vue.nextTick()
  assert.equal(state.selectedEvent.value.clip_url, '/ready-clip')
  assert.equal(state.streamEvents.value[0].clip_status, 'ready')
  assert.match(state.playbackMsg.value, /已生成/)
})

test('replay boxes follow the recorded frame, preserve simultaneous tracks, and clear stale boxes', async () => {
  const props = vue.reactive({ streamId: 'A', wallTimeMs: 100100 })
  const detection = (id, time, type = 'PERSON', confidence = 0.9) => ({
    event_id: id, session_id: 'session', type, confidence, wall_time_ms: time,
    bbox: { x: 0.1, y: 0.2, w: 0.2, h: 0.4 },
  })
  const { state, hooks } = component('src/components/DetectionOverlay.vue', {
    getPlaybackDetections: async () => ({ detections: [
      detection('old', 99000), detection('person', 100000), detection('pet', 100000, 'PET'),
      detection('low', 100000, 'PERSON', 0.4), detection('next', 101000),
    ], confidence_threshold: 0.5 }),
  }, {}, props)
  await new Promise(setImmediate)
  assert.deepEqual(plain(state.boxes.value.map((d) => d.event_id)), ['person', 'pet'])
  props.wallTimeMs = 101100
  assert.deepEqual(plain(state.boxes.value.map((d) => d.event_id)), ['next'])
  props.wallTimeMs = 102501
  assert.deepEqual(plain(state.boxes.value), [])
  props.wallTimeMs = 99500
  assert.deepEqual(plain(state.boxes.value.map((d) => d.event_id)), ['old'], 'backward seeks use historical frames')
  props.wallTimeMs = 98000
  assert.deepEqual(plain(state.boxes.value), [], 'boxes never appear before their recorded frame')
  for (const unmount of hooks.unmounted) unmount()
})

test('replay detection pagination completes a frame and rejects late replies after camera switches and unmount', async () => {
  const old = deferred()
  const secondPage = deferred()
  const pendingUnmount = deferred()
  const calls = []
  const props = vue.reactive({ streamId: 'A', wallTimeMs: 100100 })
  const detection = (id) => ({ event_id: id, session_id: 'session', type: 'PERSON', confidence: 0.9,
    wall_time_ms: 100000, bbox: { x: 0.1, y: 0.2, w: 0.2, h: 0.4 } })
  const { state, hooks } = component('src/components/DetectionOverlay.vue', {
    getPlaybackDetections: (id, from, to, cursor, signal) => {
      calls.push({ id, from, to, cursor, signal })
      if (id === 'A') return old.promise
      if (id === 'C') return pendingUnmount.promise
      return cursor ? secondPage.promise : Promise.resolve({ detections: [detection('B1')], has_more: true, next_cursor: 'page2' })
    },
  }, {}, props)
  props.streamId = 'B'
  await new Promise(setImmediate)
  assert.equal(calls[0].signal.aborted, true)
  assert.equal(calls[1].from, 58000)
  assert.equal(calls[1].to, 122000)
  assert.equal(calls[2].cursor, 'page2')
  assert.deepEqual(plain(state.boxes.value), [], 'partially fetched frames are not displayed')
  secondPage.resolve({ detections: [detection('B2')], has_more: false })
  await new Promise(setImmediate)
  old.resolve({ detections: [detection('A stale')] })
  await new Promise(setImmediate)
  assert.deepEqual(plain(state.boxes.value.map((d) => d.event_id)), ['B1', 'B2'])
  props.streamId = 'C'
  for (const unmount of hooks.unmounted) unmount()
  pendingUnmount.resolve({ detections: [detection('unmounted')] })
  await new Promise(setImmediate)
  assert.deepEqual(plain(state.detections.value), [])
  assert.equal(calls.at(-1).signal.aborted, true)
})

test('video overlays use actual clip time after seeks and preserve the source aspect ratio', async () => {
  const props = vue.reactive({ src: '/clip', isClip: true, startAt: 3, playRequest: 1,
    detectionStreamId: 'A', startWallMs: 100000, endWallMs: 110000 })
  const loaded = loadSource('src/components/MediaPreview.vue')
  const state = loaded.exports.default.setup(props, { expose() {}, emit() {} })
  await vue.nextTick()
  const player = vue.markRaw({ readyState: 1, duration: 10, currentTime: 0, videoWidth: 1920, videoHeight: 1080,
    load() {}, play: async () => {} })
  state.video.value = player
  state.onLoadedMetadata()
  assert.equal(state.detectionWallTime.value, 103000)
  assert.equal(state.mediaReady.value, true)
  assert.match(state.canvasStyle.value.maxWidth, /1\.777/)
  player.currentTime = 8
  state.onTimeUpdate()
  assert.equal(state.detectionWallTime.value, 108000)
  props.startAt = 1
  props.playRequest++
  await vue.nextTick()
  await vue.nextTick()
  assert.equal(state.detectionWallTime.value, 101000)
  props.src = '/different-clip'
  await vue.nextTick()
  assert.equal(state.mediaReady.value, false, 'old frame dimensions and boxes disappear while a new source loads')
})
