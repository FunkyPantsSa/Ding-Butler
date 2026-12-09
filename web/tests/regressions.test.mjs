import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const { toLocalInput } = requireViewModule('../utils/format')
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
  const hooks = { mounted: [], beforeUnmount: [], unmounted: [] }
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
  const timerDelays = new Map()
  const intervalDelays = new Map()
  const timerApi = {
    setTimeout(fn, delay) { const id = ++nextTimer; timers.set(id, fn); timerDelays.set(id, delay); return id },
    clearTimeout(id) { timers.delete(id); timerDelays.delete(id) },
    setInterval(fn, delay) { const id = ++nextTimer; intervals.set(id, fn); intervalDelays.set(id, delay); return id },
    clearInterval(id) { intervals.delete(id); intervalDelays.delete(id) },
  }
  vm.runInNewContext(code, {
    module, exports: module.exports,
    require(id) {
      if (Object.hasOwn(overrides, id)) return overrides[id]
      if (id === 'vue') return {
        ...vue,
        onMounted(fn) { hooks.mounted.push(fn) },
        onBeforeUnmount(fn) { hooks.beforeUnmount.push(fn) },
        onUnmounted(fn) { hooks.unmounted.push(fn) },
      }
      if (id.endsWith('.vue')) return {}
      return requireViewModule(id)
    },
    ...timerApi, window: { ...timerApi, localStorage: globals.localStorage }, console, URL, AbortController,
    ...globals,
  }, { filename: file })
  return { exports: module.exports, hooks, timers, intervals, timerDelays, intervalDelays }
}
function component(file, api, store, props = {}, route = { query: {}, fullPath: '/playback' }, globals = {}) {
  const loaded = loadSource(file, {
    '../api/client': { api },
    '../stores/butler': { useButlerStore: () => store },
    'vue-router': { useRoute: () => vue.reactive(route), useRouter: () => ({}) },
  }, globals)
  return { ...loaded, state: loaded.exports.default.setup(vue.reactive(props), { expose() {}, emit() {} }) }
}
function storeWith(api, subscribeEvents = () => () => {}) {
  return loadSource('src/stores/butler.ts', { '../api/client': { api, subscribeEvents } }).exports.useButlerStore(require('pinia').createPinia())
}

async function flushAsync() {
  // Drain token, response-body, frame, and Vue watcher continuations.
  for (let i = 0; i < 12; i++) await Promise.resolve()
  await vue.nextTick()
}

function disposeComponent(loaded) {
  for (const beforeUnmount of loaded.hooks.beforeUnmount) beforeUnmount()
  for (const unmount of loaded.hooks.unmounted) unmount()
}

async function fireTimeouts(loaded, delay) {
  const ids = [...loaded.timerDelays].filter(([, ms]) => ms === delay).map(([id]) => id)
  assert.ok(ids.length, `expected an active ${delay} ms timeout`)
  for (const id of ids) {
    const fn = loaded.timers.get(id)
    loaded.timers.delete(id)
    loaded.timerDelays.delete(id)
    fn?.()
  }
  await flushAsync()
}

function liveToken(id, suffix = '') {
  return { stream_id: id, frame_url: '', mp4_url: `/live/${id}${suffix}.mp4` }
}

function liveDetections(id, overrides = {}) {
  return { stream_id: id, session_id: 'test-session', analysis_active: true, frame_age_ms: 0,
    wall_time_ms: Date.now(), frame_width: 800, frame_height: 640, confidence_threshold: 0.5,
    frame_id: `${id}:1`, jpeg: 'AA==', detections: [], ...overrides }
}

function presentAnalyzedFrame(state) {
  const frame = state.analyzedFrames.value.at(-1)
  assert.ok(frame)
  mockJPEGCanvas(state)
  state.showAnalyzedFrame(frame, { currentTarget: { src: frame.url, naturalWidth: 800, naturalHeight: 640 } })
}

function mockJPEGCanvas(state) {
  state.jpegCanvasRef.value = { width: 1920, height: 1080, getContext: () => ({ drawImage() {}, fillRect() {}, clearRect() {} }) }
}

function liveComponent(apiOverrides = {}, globals = {}, mock = false) {
  const store = vue.reactive({
    streams: ['A', 'B'].map((id) => ({ id, internal_rtsp_url: `${mock ? 'mock' : 'rtsp'}://${id}`, analysis_active: false })),
    activeStreamId: 'A', loadStreams: async () => {}, events: [],
    rememberStream(id) { if (this.streams.some(stream => stream.id === id)) this.activeStreamId = id },
    get activeStream() { return this.streams.find((stream) => stream.id === this.activeStreamId) },
  })
  const api = {
    getLiveToken: async (id) => liveToken(id),
    getSystemStatus: async () => ({}),
    getAnalyzerStatus: async () => ({ sessions: {} }),
    getPresets: async () => ({ presets: [] }),
    getLiveDetections: async id => liveDetections(id),
    ...apiOverrides,
  }
  return { store, api, ...component('src/views/LiveView.vue', api, store, {}, undefined, globals) }
}

function mockVideo(src, released = []) {
  return vue.markRaw({
    src, currentSrc: src, videoWidth: 1920, videoHeight: 1080,
    readyState: 2, paused: false, currentTime: 0,
    pause() { released.push('pause') },
    removeAttribute(name) { released.push(`remove:${name}`); this.src = '' },
    load() { released.push('load') },
  })
}

function liveVideoSource(state) {
  return state.videoPlayers.value[0]?.src ?? ''
}

function attachLiveVideo(state, released, index = 0) {
  const player = state.videoPlayers.value[index]
  const video = mockVideo(player.src, released)
  state.setVideoElement(player.id, video)
  video.emit = (event) => state[event](player, { currentTarget: video })
  return video
}

function objectUrls() {
  const created = []
  const revoked = []
  return {
    created, revoked,
    URL: class extends URL {
      static createObjectURL(blob) { const url = `blob:${blob.label}`; created.push(url); return url }
      static revokeObjectURL(url) { revoked.push(url) }
    },
  }
}

function abortable(promise, signal) {
  return new Promise((resolve, reject) => {
    signal?.addEventListener('abort', () => reject(new Error('aborted')), { once: true })
    promise.then(resolve, reject)
  })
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

test('database administration reads the initial table once and aborts reads when leaving', async () => {
  const signals = [], tables = []
  const loaded = component('src/views/DatabaseView.vue', {
    getDatabase: async signal => {
      signals.push(signal)
      return { driver: 'postgres', tables: [{ name: 'business_events' }], retain_days: 7 }
    },
    getDatabaseTable: async (name, page, size, signal) => {
      signals.push(signal)
      tables.push(name)
      return { table: name, page, page_size: size, columns: [], rows: [], total: 0 }
    },
  }, {})
  await loaded.hooks.mounted[0]()
  assert.deepEqual(tables, ['business_events'])
  assert.equal(loaded.timers.size + loaded.intervals.size, 0)
  disposeComponent(loaded)
  assert.ok(signals.every(signal => signal.aborted))
})

test('database cleanup supports hourly retention and invalidates previews after parameter edits', async () => {
  const reply = deferred()
  const { state } = component('src/views/DatabaseView.vue', { previewDatabaseCleanup: () => reply.promise }, {})
  const request = state.previewCleanup()
  state.retainHours.value = 720
  state.retainHours.value = 168
  state.confirmed.value = true
  reply.resolve({ scope: 'detections', retain_hours: 168, before_ms: 123456, counts: { detection_events: 120 } })
  await request
  assert.equal(state.cleanupPreview.value, null)
  assert.equal(state.previewLoading.value, false)
  state.retainHours.value = 0
  assert.equal(state.validRetention.value, false)
  assert.equal(state.confirmed.value, false)
  state.retainHours.value = 1
  assert.equal(state.validRetention.value, true)
})

test('database cleanup requires confirmation, preserves the preview cutoff, and prevents duplicate execution', async () => {
  const cleanup = deferred()
  const calls = []
  const { state } = component('src/views/DatabaseView.vue', {
    cleanupDatabase: (body) => { calls.push(plain(body)); return cleanup.promise },
    getDatabase: async () => ({ driver: 'postgres', size_bytes: 1024, size_kind: 'database', tables: [], retain_days: 7, notes: [] }),
    getDatabaseTable: async () => ({ table: 'detection_events', columns: [], rows: [], total: 0, page: 1, page_size: 25 }),
  }, {})
  state.cleanupPreview.value = { scope: 'history', retain_hours: 720, before_ms: 999, counts: { business_events: 5, detection_events: 10 } }
  state.cleanupScope.value = 'history'
  state.retainHours.value = 720
  // Parameter edits require a new preview.
  assert.equal(state.cleanupPreview.value, null)
  state.cleanupPreview.value = { scope: 'history', retain_hours: 720, before_ms: 999, counts: { business_events: 5, detection_events: 10 } }
  await state.executeCleanup()
  assert.equal(calls.length, 0)
  state.confirmed.value = true
  const execution = state.executeCleanup()
  assert.equal(state.cleaning.value, true)
  await state.executeCleanup()
  assert.deepEqual(calls, [{ scope: 'history', retain_hours: 720, before_ms: 999, confirm: true }])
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
  state.cleanupPreview.value = { scope: 'detections', retain_hours: 168, before_ms: 999, counts: { detection_events: 10 } }
  state.confirmed.value = true
  await state.executeCleanup()
  assert.equal(state.cleanupMessage.value, '')
  assert.match(state.cleanupError.value, /结果待核对.*不要重复提交/)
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

test('saved calibration cards select the camera, load its saved polygons, and focus the editor', async () => {
  const store = { activeStreamId: 'A', streams: [{ id: 'A' }, { id: 'B' }], loadStreams: async () => {} }
  const loaded = component('src/views/CalibrationView.vue', {
    getCalibration: async (id) => ({ version: id === 'B' ? 7 : 1, preset_id: id === 'B' ? 3 : 0, snapshot_url: `/${id}.jpg`, polygons: { danger_zones: [{ name: `${id} zone`, points: [[0, 0], [1, 0], [1, 1]] }] } }),
    getCalibrations: async () => ({ items: [] }),
  }, store)
  await loaded.hooks.mounted[0]()
  const calls = []
  loaded.state.editorRef.value = vue.markRaw({ focus: () => calls.push('focus'), scrollIntoView: () => calls.push('scroll') })
  loaded.state.draftPoints.value = [[0.2, 0.2]]
  await loaded.state.selectSavedRegion('B')
  assert.equal(loaded.state.streamId.value, 'B')
  assert.equal(store.activeStreamId, 'A', 'changing calibration does not change the live camera')
  assert.equal(loaded.state.loadedStreamId.value, 'B')
  assert.equal(loaded.state.snapUrl.value, '/B.jpg')
  assert.equal(loaded.state.calVersion.value, 7)
  assert.equal(loaded.state.presetId.value, 3)
  assert.equal(loaded.state.polygons.value.danger_zones[0].name, 'B zone')
  assert.deepEqual(plain(loaded.state.draftPoints.value), [])
  assert.deepEqual(calls, ['focus', 'scroll'])
  loaded.state.saving.value = true
  await loaded.state.selectSavedRegion('A')
  assert.equal(loaded.state.streamId.value, 'B')
  loaded.state.saving.value = false
  await loaded.state.selectSavedRegion('missing-camera')
  assert.equal(loaded.state.streamId.value, 'B')
  disposeComponent(loaded)
})

test('calibration keeps custom area types, lets users name them, and saves their polygons', async () => {
  const values = new Map([['ding-butler.calibration.zone-types', JSON.stringify([
    { key: 'custom_zones_cat_litter', label: '猫砂盆区', builtin: false },
  ])]])
  let saved, serverTypes = [
    { key: 'rest_zones', label: '休息区', builtin: true },
    { key: 'danger_zones', label: '危险区/禁区', builtin: true },
    { key: 'cat_zones', label: '宠物禁区', builtin: true },
    { key: 'bathroom_zones', label: '卫生间区域', builtin: true },
    { key: 'bedroom_zones', label: '卧室区域', builtin: true },
    { key: 'entry_zones', label: '大门区域', builtin: true },
  ]
  const loaded = component('src/views/CalibrationView.vue', {
    getZoneTypes: async () => ({ types: serverTypes }),
    putZoneTypes: async types => { serverTypes = plain(types); return { types: serverTypes } },
    getCalibration: async () => ({ version: 3, snapshot_url: '/A.jpg', polygons: {
      custom_zones_cat_litter: [{ name: '书房猫砂盆', points: [[0.1, 0.1], [0.3, 0.1], [0.2, 0.3]] }],
      custom_zones_legacy: [{ name: '旧类型区域', points: [[0.4, 0.4], [0.6, 0.4], [0.5, 0.6]] }],
    } }),
    getCalibrations: async () => ({ items: [{ stream_id: 'A', snapshot_url: '/A.jpg', calibration: { version: 3, polygons: {
      custom_zones_cat_litter: [{ name: '书房猫砂盆', points: [[0.1, 0.1], [0.3, 0.1], [0.2, 0.3]] }],
      custom_zones_legacy: [{ name: '旧类型区域', points: [[0.4, 0.4], [0.6, 0.4], [0.5, 0.6]] }],
    } } }] }),
    putCalibration: async (_id, body) => { saved = body; return { version: 4 } },
  }, { activeStreamId: 'A', streams: [{ id: 'A' }], loadStreams: async () => {} }, {}, undefined, {
    localStorage: { getItem: key => values.get(key) ?? null, setItem: (key, value) => values.set(key, value) },
  })
  await loaded.hooks.mounted[0]()
  assert.equal(loaded.state.zoneLabel('custom_zones_cat_litter'), '猫砂盆区')
  assert.equal(loaded.state.polygons.value.custom_zones_legacy[0].name, '旧类型区域')
  assert.deepEqual(Array.from(loaded.state.savedZoneKeys('A')).slice(-2), ['custom_zones_cat_litter', 'custom_zones_legacy'])

  loaded.state.openZoneTypeSettings()
  loaded.state.newZoneTypeName.value = '饮水区'
  loaded.state.addZoneType()
  await loaded.state.saveZoneTypeSettings()
  const customType = loaded.state.zoneTypes.value.find(type => type.label === '饮水区')
  assert.ok(customType)
  assert.equal(serverTypes.some(type => type.key === customType.key), true)
  assert.equal(serverTypes.some(type => type.key === 'custom_zones_cat_litter'), true)

  loaded.state.zoneType.value = customType.key
  loaded.state.zoneName.value = '厨房饮水机'
  loaded.state.draftPoints.value = [[0.6, 0.1], [0.8, 0.1], [0.7, 0.3]]
  loaded.state.finishPolygon()
  assert.equal(loaded.state.polygons.value[customType.key][0].name, '厨房饮水机')
  await loaded.state.save()
  assert.equal(saved.polygons[customType.key][0].name, '厨房饮水机')
  assert.match(saved.polygons[customType.key][0].id, /^zone_/)
  assert.equal(saved.polygons[customType.key][0].enabled, true)
  assert.equal(saved.polygons.custom_zones_legacy[0].name, '旧类型区域')
  disposeComponent(loaded)
})

test('calibration preserves the full source image ratio and saves measured dimensions', async () => {
  let body
  const loaded = component('src/views/CalibrationView.vue', {
    getCalibration: async () => ({ version: 4, preset_id: 2, snapshot_url: '/A.jpg', resolution_w: 640, resolution_h: 360 }),
    getCalibrations: async () => ({ items: [] }),
    getLiveToken: async () => ({ frame_url: '' }),
    putCalibration: async (id, value) => { body = value; return { version: 5 } },
  }, { activeStreamId: 'A', streams: [{ id: 'A' }], loadStreams: async () => {} })
  await loaded.hooks.mounted[0]()
  loaded.state.onBaseImageLoaded({ target: { dataset: { streamId: 'B' }, naturalWidth: 1920, naturalHeight: 1080 } })
  assert.equal(loaded.state.imageSize.value.width, 640, 'ignore image events from the old camera')
  loaded.state.onBaseImageLoaded({ target: { dataset: { streamId: 'A' }, naturalWidth: 800, naturalHeight: 640 } })
  assert.equal(loaded.state.imageSize.value.width, 800)
  assert.equal(loaded.state.imageSize.value.height, 640)
  loaded.state.onSavedImageLoaded('A', { target: { naturalWidth: 800, naturalHeight: 640 } })
  assert.equal(loaded.state.savedAspectRatio('A'), '800 / 640')
  await loaded.state.startLivePreview()
  assert.equal(loaded.state.calVersion.value, 4)
  assert.equal(loaded.state.presetId.value, 2)
  assert.equal(loaded.state.imageSize.value.width, 800)
  await loaded.state.save()
  assert.equal(body.resolution_w, 800)
  assert.equal(body.resolution_h, 640)
  disposeComponent(loaded)
})

test('live camera changes reject detections and presets from the previous camera', async () => {
  const store = vue.reactive({
    streams: [{ id: 'A', internal_rtsp_url: 'mock://A', analysis_active: true }, { id: 'B', internal_rtsp_url: 'mock://B', analysis_active: true }],
    activeStreamId: 'A', loadStreams: async () => {}, events: [],
    rememberStream(id) { if (this.streams.some(stream => stream.id === id)) this.activeStreamId = id },
    get activeStream() { return this.streams.find((s) => s.id === this.activeStreamId) },
  })
  const api = {
    getLiveToken: async () => ({ frame_url: '', mp4_url: '' }),
    getSystemStatus: async () => ({}),
    getAnalyzerStatus: async () => ({ sessions: {} }),
    getPresets: async () => ({ presets: [] }),
    getLiveDetections: async id => liveDetections(id),
  }
  const { state, hooks } = component('src/views/LiveView.vue', api, store)
  state.showDetectionBoxes.value = true
  await hooks.mounted[0]()
  presentAnalyzedFrame(state)
  const oldPresets = deferred()
  const oldDetections = deferred()
  api.getPresets = (id) => id === 'A' ? oldPresets.promise : Promise.resolve({ presets: [{ preset_id: 2, name: 'B preset' }] })
  api.getLiveDetections = (id) => id === 'A' ? oldDetections.promise : Promise.resolve(liveDetections(id, { detections: [{ event_id: 'B detection', type: 'PERSON', confidence: 0.9, bbox: { x: 0.1, y: 0.1, w: 0.2, h: 0.4 } }] }))
  const presetRequest = state.loadPresets()
  const detectionRequest = state.loadDetections()
  store.activeStreamId = 'B'
  await vue.nextTick()
  await Promise.resolve()
  oldPresets.resolve({ presets: [{ preset_id: 1, name: 'A preset' }] })
  oldDetections.resolve(liveDetections('A', { detections: [{ event_id: 'A detection', type: 'PERSON', confidence: 0.9, bbox: { x: 0.1, y: 0.1, w: 0.2, h: 0.4 } }] }))
  await Promise.all([presetRequest, detectionRequest])
  assert.equal(state.presets.value[0].name, 'B preset')
  presentAnalyzedFrame(state)
  assert.equal(state.boxes.value[0].event_id, 'B detection')
  for (const unmount of hooks.unmounted) unmount()
})

test('live detection box preference persists, pauses requests, and rejects replies after hiding or stopping analysis', async (t) => {
  const values = new Map([['ding-butler.live.show-detection-boxes', 'false']])
  const localStorage = { getItem: key => values.get(key) ?? null, setItem: (key, value) => values.set(key, value) }
  const pending = deferred()
  let calls = 0
  const loaded = liveComponent({ getLiveDetections: () => { calls++; return pending.promise } }, { localStorage })
  t.after(() => disposeComponent(loaded))
  loaded.store.streams[0].analysis_active = true
  await loaded.hooks.mounted[0]()
  assert.equal(loaded.state.showDetectionBoxes.value, false)
  assert.equal(calls, 0, 'hidden overlays do not poll for detection boxes')
  loaded.state.showDetectionBoxes.value = true
  await flushAsync()
  assert.equal(calls, 1)
  assert.equal(values.get('ding-butler.live.show-detection-boxes'), 'true')
  loaded.state.showDetectionBoxes.value = false
  await flushAsync()
  pending.resolve(liveDetections('A', { detections: [{ event_id: 'late', type: 'PERSON', confidence: 0.9, bbox: { x: 0.1, y: 0.1, w: 0.3, h: 0.6 } }] }))
  await flushAsync()
  assert.deepEqual(plain(loaded.state.boxes.value), [])
  assert.equal(values.get('ding-butler.live.show-detection-boxes'), 'false')

  loaded.state.showDetectionBoxes.value = true
  await flushAsync()
  presentAnalyzedFrame(loaded.state)
  assert.equal(loaded.state.boxes.value[0].event_id, 'late')
  loaded.api.getLiveDetections = async id => liveDetections(id, { analysis_active: false })
  await loaded.state.loadDetections()
  await flushAsync()
  assert.deepEqual(plain(loaded.state.boxes.value), [])
  assert.match(loaded.state.detectionOverlayHint.value, /开始分析/)
})

test('live boxes use the current inference frame, filter invalid results, and follow the contained image', async (t) => {
  const now = Date.now()
  const detection = (event_id, track_id, wall_time_ms, changes = {}) => ({
    event_id, track_id, wall_time_ms, type: 'PERSON', confidence: 0.9,
    bbox: { x: 0.1, y: 0.2, w: 0.3, h: 0.4 }, ...changes,
  })
  const loaded = liveComponent({ getLiveDetections: async id => liveDetections(id, { confidence_threshold: 0.7, detections: [
    detection('older-position', 'p1', now - 900), detection('new-position', 'p1', now - 100),
    detection('pet', 'pet1', now - 100, { type: 'PET' }),
    detection('smoke', 's1', now, { type: 'SMOKE' }), detection('low', 'p3', now, { confidence: 0.6 }),
    detection('invalid', 'p4', now, { bbox: { x: NaN, y: 0, w: 0.2, h: 0.3 } }),
  ] }) })
  t.after(() => disposeComponent(loaded))
  loaded.store.streams[0].analysis_active = true
  loaded.state.showDetectionBoxes.value = true
  await loaded.hooks.mounted[0]()
  await flushAsync()
  loaded.state.videoBoxRef.value = vue.markRaw({ clientWidth: 960, clientHeight: 540 })
  presentAnalyzedFrame(loaded.state)
  assert.deepEqual(plain(loaded.state.boxes.value.map(box => box.event_id)), ['smoke', 'new-position', 'pet'])

  assert.deepEqual(plain(loaded.state.overlayStyle.value), { left: '142.5px', top: '0px', width: '675px', height: '540px' })
  loaded.state.videoBoxRef.value.clientWidth = 600
  loaded.state.videoBoxRef.value.clientHeight = 600
  loaded.state.measurePreview()
  assert.deepEqual(plain(loaded.state.overlayStyle.value), { left: '0px', top: '60px', width: '600px', height: '480px' })
  const clipped = loaded.state.boxStyle({ bbox: { x: 0.8, y: -0.1, w: 0.4, h: 0.5 } })
  assert.equal(clipped.left, '80%')
  assert.equal(clipped.top, '0%')
  assert.ok(Math.abs(parseFloat(clipped.width) - 20) < 0.001)
  assert.equal(clipped.height, '40%')

  loaded.api.getLiveDetections = async id => liveDetections(id, { frame_id: `${id}:2`, detections: [] })
  await loaded.state.loadDetections()
  presentAnalyzedFrame(loaded.state)
  assert.deepEqual(plain(loaded.state.boxes.value), [], 'an empty inference image clears previous targets when displayed')
  loaded.api.getLiveDetections = async id => liveDetections(id, { frame_age_ms: 4000, detections: [detection('stale-frame', 'p1', now)] })
  await loaded.state.loadDetections()
  assert.deepEqual(plain(loaded.state.boxes.value), [], 'server frame age controls expiry independently of the browser clock')
})

test('live camera switches release the old video and ignore its late media events', async (t) => {
  const loaded = liveComponent()
  t.after(() => disposeComponent(loaded))
  const { state, store, hooks } = loaded
  await hooks.mounted[0]()
  const released = []
  const oldVideo = attachLiveVideo(state, released)
  oldVideo.emit('onVideoLoaded')
  assert.equal(state.videoReady.value, true)

  store.activeStreamId = 'B'
  await flushAsync()
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(state.videoRef.value, null)
  assert.equal(liveVideoSource(state), '/live/B.mp4')

  const newVideo = attachLiveVideo(state)
  oldVideo.emit('onVideoLoaded')
  assert.equal(state.videoReady.value, false)
  newVideo.emit('onVideoLoaded')
  assert.equal(state.videoReady.value, true)
  oldVideo.emit('onVideoError')
  assert.equal(liveVideoSource(state), '/live/B.mp4')
  assert.equal(state.videoReady.value, true)
})

test('changing Xiaomi quality restarts the current player even when the camera id stays the same', async (t) => {
  let tokens = 0
  const loaded = liveComponent({ getLiveToken: async (id) => { tokens++; return liveToken(id, `-${tokens}`) } })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  const released = []
  attachLiveVideo(loaded.state, released)
  loaded.state.videoStats.value.width = 800
  loaded.state.videoStats.value.height = 640
  const before = tokens
  await loaded.state.onStreamSourceChanged()
  assert.equal(tokens, before + 1)
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(loaded.state.videoStats.value.width, 0)
  assert.match(liveVideoSource(loaded.state), new RegExp(`-${tokens}\\.mp4$`))
})

test('live MP4 reconnects before its token expires while periodic frame renewal preserves the playing connection', async (t) => {
  let now = 1_800_000_000_000, calls = 0
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id, `-${++calls}`), expires_at: now + 60_000 }),
  }, { Date: class extends Date { static now() { return now } } })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  const released = [], video = attachLiveVideo(loaded.state, released)
  video.emit('onVideoLoaded')
  const initialURL = liveVideoSource(loaded.state)
  const initialTimer = [...loaded.timerDelays].find(([, delay]) => delay === 55_000)?.[0]
  assert.ok(initialTimer)

  now += 45_000
  const periodicRefresh = [...loaded.intervalDelays].find(([, delay]) => delay === 45_000)?.[0]
  loaded.intervals.get(periodicRefresh)()
  await flushAsync()
  assert.equal(calls, 2)
  assert.equal(liveVideoSource(loaded.state), initialURL)
  assert.equal(loaded.timers.has(initialTimer), true)
  assert.equal(loaded.state.videoReady.value, true)
  assert.deepEqual(released, [])

  now += 10_000
  await fireTimeouts(loaded, 55_000)
  assert.equal(calls, 3)
  assert.equal(liveVideoSource(loaded.state), initialURL)
  assert.equal(loaded.state.videoPlayers.value[1].src, '/live/A-3.mp4')
  assert.deepEqual(released, [])
  assert.equal(loaded.state.videoReady.value, true)

  attachLiveVideo(loaded.state, undefined, 1).emit('onVideoLoaded')
  assert.equal(liveVideoSource(loaded.state), '/live/A-3.mp4')
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(loaded.state.videoReady.value, true)
  assert.equal(loaded.timers.has(initialTimer), false)
  assert.equal([...loaded.timerDelays.values()].includes(55_000), true)
})

test('camera switches and unmount clear MP4 expiry timers and reject already queued expiry callbacks', async () => {
  const now = 1_800_000_000_000; let calls = 0
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id, `-${++calls}`), expires_at: now + 60_000 }),
  }, { Date: class extends Date { static now() { return now } } })
  await loaded.hooks.mounted[0]()
  attachLiveVideo(loaded.state).emit('onVideoLoaded')
  const firstTimer = [...loaded.timerDelays].find(([, delay]) => delay === 55_000)?.[0]
  const oldCallback = loaded.timers.get(firstTimer)
  loaded.store.activeStreamId = 'B'
  await flushAsync()
  assert.equal(loaded.timers.has(firstTimer), false)
  attachLiveVideo(loaded.state).emit('onVideoLoaded')
  const currentTimer = [...loaded.timerDelays].find(([, delay]) => delay === 55_000)?.[0]
  assert.ok(currentTimer)
  oldCallback(); await flushAsync()
  assert.equal(calls, 2)
  assert.equal(loaded.timers.has(currentTimer), true)
  const currentCallback = loaded.timers.get(currentTimer)
  disposeComponent(loaded)
  assert.equal(loaded.timers.size, 0)
  currentCallback(); await flushAsync()
  assert.equal(calls, 2)
  assert.equal(liveVideoSource(loaded.state), '')
})

test('a current live video ending reconnects immediately and stale ended events cannot restart the replacement', async (t) => {
  const now = 1_800_000_000_000; let calls = 0
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id, `-${++calls}`), expires_at: now + 60_000 }),
  }, { Date: class extends Date { static now() { return now } } })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  const oldVideo = attachLiveVideo(loaded.state)
  oldVideo.emit('onVideoLoaded')
  const oldTimer = [...loaded.timerDelays].find(([, delay]) => delay === 55_000)?.[0]
  oldVideo.emit('onVideoEnded')
  await flushAsync()
  assert.equal(calls, 2)
  assert.equal(liveVideoSource(loaded.state), '/live/A-2.mp4')
  assert.equal(loaded.timers.has(oldTimer), false)
  const newVideo = attachLiveVideo(loaded.state)
  oldVideo.emit('onVideoEnded')
  await flushAsync()
  assert.equal(calls, 2)
  newVideo.emit('onVideoEnded')
  await flushAsync()
  assert.equal(calls, 3)
  assert.equal(liveVideoSource(loaded.state), '/live/A-3.mp4')
})

test('live metadata without a decoded frame keeps the JPEG fallback visible', async (t) => {
  const loaded = liveComponent()
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  const video = attachLiveVideo(loaded.state)
  video.readyState = 1
  video.emit('onVideoLoaded')
  assert.equal(loaded.state.videoReady.value, false)
  video.readyState = 2
  video.emit('onVideoLoaded')
  assert.equal(loaded.state.videoReady.value, true)
})

test('live MP4 playback cancels pending JPEG work and rejects its late response body', async (t) => {
  const urls = objectUrls()
  const body = deferred()
  const requests = []
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id), frame_url: `/frame/${id}` }),
  }, {
    URL: urls.URL,
    fetch: async (url, options) => {
      requests.push({ url, signal: options.signal })
      return { ok: true, blob: () => body.promise }
    },
  })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  assert.equal(requests.length, 1)
  const video = attachLiveVideo(loaded.state)
  video.emit('onVideoLoaded')
  assert.equal(requests[0].signal.aborted, true)
  body.resolve({ label: 'late-hidden-frame' })
  await flushAsync()
  assert.equal(loaded.state.videoReady.value, true)
  assert.equal(loaded.state.frameUrl.value, '')
  assert.deepEqual(urls.created, [])
})

test('live MP4 playback releases the JPEG image and suppresses polling across token renewal', async (t) => {
  const urls = objectUrls()
  const requests = []
  let tokens = 0
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id, `-${++tokens}`), frame_url: `/frame/${id}?token=${tokens}` }),
  }, {
    URL: urls.URL,
    fetch: async url => {
      requests.push(url)
      return { ok: true, blob: async () => ({ label: 'startup-preview' }) }
    },
  })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  assert.equal(loaded.state.frameUrl.value, 'blob:startup-preview')
  const video = attachLiveVideo(loaded.state)
  video.emit('onVideoLoaded')
  await flushAsync()
  assert.equal(loaded.state.frameUrl.value, '')
  assert.deepEqual(urls.revoked, ['blob:startup-preview'])
  const pollId = [...loaded.intervalDelays].find(([, delay]) => delay === 900)?.[0]
  assert.ok(pollId)
  loaded.intervals.get(pollId)()
  await loaded.state.refreshToken()
  loaded.intervals.get(pollId)()
  await flushAsync()
  assert.equal(tokens, 2)
  assert.equal(loaded.state.videoReady.value, true)
  assert.equal(liveVideoSource(loaded.state), '/live/A-1.mp4')
  assert.equal(requests.length, 1, 'playing MP4 must not keep requesting hidden JPEG frames')
})

test('live MP4 errors resume JPEG immediately with the most recently renewed token', async (t) => {
  const urls = objectUrls()
  const requests = []
  let tokens = 0
  const loaded = liveComponent({
    getLiveToken: async id => ({ ...liveToken(id, `-${++tokens}`), frame_url: `/frame/${id}?token=${tokens}` }),
  }, {
    URL: urls.URL,
    fetch: async url => {
      requests.push(url)
      return { ok: true, blob: async () => ({ label: `preview-${requests.length}` }) }
    },
  })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  const released = [], video = attachLiveVideo(loaded.state, released)
  video.emit('onVideoLoaded')
  await loaded.state.refreshToken()
  await flushAsync()
  assert.equal(requests.length, 1)
  video.emit('onVideoError')
  await flushAsync()
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(liveVideoSource(loaded.state), '')
  assert.equal(loaded.state.videoReady.value, false)
  assert.equal(requests.length, 2)
  assert.match(requests[1], /\/frame\/A\?token=2&/)
  assert.equal(loaded.state.frameUrl.value, 'blob:preview-2')
})

test('live video startup times out, releases the connection, and keeps JPEG polling', async (t) => {
  const urls = objectUrls()
  let frames = 0
  const loaded = liveComponent({
    getLiveToken: async (id) => ({ ...liveToken(id), frame_url: `/frame/${id}`, expires_at: Date.now() + 60_000 }),
  }, {
    URL: urls.URL,
    fetch: async () => ({ ok: true, blob: async () => ({ label: `frame-${++frames}` }) }),
  })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  const released = []
  const video = attachLiveVideo(loaded.state, released)
  video.readyState = 1
  video.emit('onVideoLoaded')
  assert.equal(loaded.state.frameUrl.value, 'blob:frame-1')
  mockJPEGCanvas(loaded.state)
  loaded.state.onFrameLoaded({ currentTarget: { src: 'blob:frame-1', naturalWidth: 640, naturalHeight: 360 } })

  await fireTimeouts(loaded, 8000)
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(liveVideoSource(loaded.state), '')
  assert.equal(loaded.state.videoReady.value, false)
  assert.equal([...loaded.timerDelays.values()].some(delay => delay > 8000), false, 'JPEG fallback must cancel the old video expiry timer')
  assert.equal(loaded.state.frameUrl.value, 'blob:frame-2')
})

test('live frame timeout permits a retry and rejects a body arriving after cancellation', async (t) => {
  const urls = objectUrls()
  const body = deferred()
  const requests = []
  const loaded = liveComponent({
    getLiveToken: async (id) => ({ ...liveToken(id), frame_url: `/frame/${id}` }),
  }, {
    URL: urls.URL,
    fetch: async (url, options) => {
      requests.push({ url, signal: options.signal })
      return { ok: true, blob: () => requests.length === 1 ? body.promise : Promise.resolve({ label: 'fresh' }) }
    },
  }, true)
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  assert.equal(requests.length, 1)
  loaded.state.frameTick()
  assert.equal(requests.length, 1, 'do not overlap healthy pending frame requests')

  await fireTimeouts(loaded, 8000)
  assert.equal(requests[0].signal.aborted, true)
  loaded.state.frameTick()
  await flushAsync()
  assert.equal(requests.length, 2)
  assert.equal(loaded.state.frameUrl.value, 'blob:fresh')
  body.resolve({ label: 'late-cancelled-frame' })
  await flushAsync()
  assert.equal(loaded.state.frameUrl.value, 'blob:fresh')
  assert.deepEqual(urls.created, ['blob:fresh'])
})

test('live token failures retry promptly without blanking an already displayed frame', async (t) => {
  const urls = objectUrls()
  let calls = 0
  const loaded = liveComponent({
    getLiveToken: async (id) => {
      calls++
      if (calls === 2) throw new Error('temporary connection failure')
      return { ...liveToken(id), frame_url: `/frame/${id}` }
    },
  }, { URL: urls.URL, fetch: async () => ({ ok: true, blob: async () => ({ label: 'current' }) }) }, true)
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  assert.equal(loaded.state.frameUrl.value, 'blob:current')
  await loaded.state.refreshToken()
  assert.equal(loaded.state.frameUrl.value, 'blob:current')
  assert.ok([...loaded.intervalDelays.values()].includes(45000))
  await fireTimeouts(loaded, 2000)
  assert.equal(calls, 3)
  assert.equal([...loaded.timerDelays.values()].includes(2000), false)
})

test('live token timeout aborts the request and retries before the regular renewal', async (t) => {
  const requests = []
  const loaded = liveComponent({
    getLiveToken: (id, signal) => {
      const reply = deferred()
      requests.push({ id, signal, reply })
      return abortable(reply.promise, signal)
    },
  })
  t.after(() => disposeComponent(loaded))
  const mounting = loaded.hooks.mounted[0]()
  await flushAsync()
  assert.equal(requests.length, 1)
  await fireTimeouts(loaded, 8000)
  assert.equal(requests[0].signal.aborted, true)
  await fireTimeouts(loaded, 2000)
  assert.equal(requests.length, 2)
  requests[1].reply.resolve(liveToken('A'))
  await flushAsync()
  await mounting
  assert.equal(liveVideoSource(loaded.state), '/live/A.mp4')
})

test('live A to B to A switches cancel old requests and reject out-of-order tokens and frames', async (t) => {
  const urls = objectUrls()
  const oldBody = deferred()
  const tokens = []
  const frames = []
  const loaded = liveComponent({
    getLiveToken: (id, signal) => {
      if (!tokens.length) {
        tokens.push({ id, signal })
        return Promise.resolve({ ...liveToken(id, '-initial'), frame_url: '/frame/A-initial' })
      }
      const reply = deferred()
      tokens.push({ id, signal, reply })
      return reply.promise
    },
  }, {
    URL: urls.URL,
    fetch: async (url, options) => {
      frames.push({ url, signal: options.signal })
      return { ok: true, blob: () => frames.length === 1 ? oldBody.promise : Promise.resolve({ label: 'A-final' }) }
    },
  })
  t.after(() => disposeComponent(loaded))
  await loaded.hooks.mounted[0]()
  await flushAsync()
  const oldRenewal = loaded.state.refreshToken()
  await flushAsync()
  loaded.store.activeStreamId = 'B'
  await flushAsync()
  loaded.store.activeStreamId = 'A'
  await flushAsync()
  assert.deepEqual(tokens.map(({ id }) => id), ['A', 'A', 'B', 'A'])
  assert.equal(tokens[1].signal.aborted, true)
  assert.equal(tokens[2].signal.aborted, true)
  assert.equal(frames[0].signal.aborted, true)

  tokens[3].reply.resolve({ ...liveToken('A', '-final'), frame_url: '/frame/A-final' })
  await flushAsync()
  assert.equal(liveVideoSource(loaded.state), '/live/A-final.mp4')
  assert.equal(loaded.state.frameUrl.value, 'blob:A-final')
  tokens[1].reply.resolve({ ...liveToken('A', '-stale'), frame_url: '/frame/A-stale' })
  tokens[2].reply.resolve({ ...liveToken('B', '-stale'), frame_url: '/frame/B-stale' })
  oldBody.resolve({ label: 'A-initial-late' })
  await oldRenewal
  await flushAsync()
  assert.equal(liveVideoSource(loaded.state), '/live/A-final.mp4')
  assert.equal(loaded.state.frameUrl.value, 'blob:A-final')
  assert.equal(frames.length, 2)
})

test('live unmount releases video and cancels pending tokens, frames, and retries', async () => {
  const pending = deferred()
  const urls = objectUrls()
  let tokenSignal
  let frameSignal
  const loaded = liveComponent({
    getLiveToken: async (id) => ({ ...liveToken(id), frame_url: `/frame/${id}` }),
  }, {
    URL: urls.URL,
    fetch: (url, options) => { frameSignal = options.signal; return pending.promise },
  })
  await loaded.hooks.mounted[0]()
  const released = []
  const video = attachLiveVideo(loaded.state, released)
  loaded.api.getLiveToken = (id, signal) => { tokenSignal = signal; return pending.promise }
  const renewal = loaded.state.refreshToken()
  await flushAsync()
  disposeComponent(loaded)
  assert.deepEqual(released, ['pause', 'remove:src', 'load'])
  assert.equal(loaded.state.videoRef.value, null)
  assert.equal(tokenSignal.aborted, true)
  assert.equal(frameSignal.aborted, true)
  assert.equal(loaded.timers.size, 0)
  assert.equal(loaded.intervals.size, 0)
  pending.resolve({ ...liveToken('A', '-late'), ok: true, blob: async () => ({ label: 'late-after-unmount' }) })
  await renewal
  await flushAsync()
  assert.equal(liveVideoSource(loaded.state), '')
  assert.equal(loaded.state.frameUrl.value, '')
  assert.deepEqual(urls.created, [])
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

test('playback starts at the newest recording, seeks to the event moment, and keeps advancing chronologically', async () => {
  const base = Date.UTC(2026, 11, 4, 10, 0, 0)
  const seg = (id, start, end) => ({ segment_id: id, stream_id: 'A', start_wall_ms: base + start * 1000, end_wall_ms: base + end * 1000, codec: 'h264', media_url: '/' + id })
  const recordings = [seg('third', 50, 70), seg('second', 20, 40), seg('first', 0, 20)]
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: recordings }), getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' })
  await state.load()
  assert.equal(state.activeSeg.value.segment_id, 'third')
  assert.equal(state.continuous.value, true)
  state.jumpToEvent({ id: 'event', stream_id: 'A', occurred_at: base + 35000 })
  assert.equal(state.activeSeg.value.segment_id, 'second')
  assert.equal(state.startAt.value, 15)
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

test('playback auto-start preference is persisted and events are shown oldest first', async () => {
  const preferences = new Map([['ding-butler.playback.auto-start', 'false']])
  const event = (id, occurred_at) => ({ id, occurred_at })
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: [] }),
    getEvents: async () => ({ events: [event('later', 200), event('earlier', 100)] }),
  }, { activeStreamId: 'A' }, {}, undefined, { localStorage: {
    getItem: key => preferences.get(key) ?? null,
    setItem: (key, value) => preferences.set(key, value),
  } })
  assert.equal(state.autoStart.value, false)
  await state.load()
  assert.deepEqual(plain(state.chronologicalEvents.value.map(item => item.id)), ['earlier', 'later'])
  state.autoStart.value = true
  await vue.nextTick()
  assert.equal(preferences.get('ding-butler.playback.auto-start'), 'true')
})

test('playback export remains locked across camera changes and discards its stale result', async () => {
  const pending = deferred()
  const requests = []
  const { state } = component('src/views/PlaybackView.vue', {
    exportRecordings: body => { requests.push(plain(body)); return pending.promise },
  }, { activeStreamId: 'A' })
  const end = Date.now() - 60_000
  state.exportFromTime.value = toLocalInput(new Date(end - 60_000))
  state.exportToTime.value = toLocalInput(new Date(end))
  await vue.nextTick()

  const request = state.exportCurrentRange()
  assert.equal(requests.length, 1)
  assert.equal(state.exporting.value, true)
  state.streamId.value = 'B'
  state.streamId.value = 'A'
  assert.equal(state.exporting.value, true, 'changing cameras invalidates results but must not unlock an in-flight POST')
  const exportRange = [state.exportFromTime.value, state.exportToTime.value]
  state.fromTime.value = toLocalInput(new Date(end - 180_000))
  state.toTime.value = toLocalInput(new Date(end - 120_000))
  state.activeSeg.value = { stream_id: 'A', codec: 'h264', start_wall_ms: end - 20_000, end_wall_ms: end - 10_000 }
  state.toggleExport()
  state.toggleExportPicking()
  assert.equal(state.pickingExportRange.value, false)
  assert.deepEqual([state.exportFromTime.value, state.exportToTime.value], exportRange, 'opening the export panel must not edit a pending request')
  await state.exportCurrentRange()
  assert.equal(requests.length, 1, 'an unresolved server-side export cannot be duplicated')

  pending.resolve({ export_id: 'old-camera', stream_id: 'A', filename: 'joined.mp4', size_bytes: 10, download_url: 'https://rustfs.invalid/export', expires_at: Date.now() + 60_000 })
  await request
  assert.equal(state.recordingExport.value, null, 'the result remains discarded after the camera selection changed')
  assert.equal(state.exporting.value, false, 'the actual request settling releases the in-flight lock')
})

test('playback exports an independent interval, preserves it across playback filters, and discards changed-back requests', async () => {
  const pending = deferred()
  const requests = []
  let playbackRequests = 0
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => { playbackRequests++; return { segments: [] } },
    getEvents: async () => ({ events: [] }),
    exportRecordings: body => {
      requests.push(plain(body))
      return requests.length === 1
        ? Promise.resolve({ export_id: 'saved', stream_id: 'A', filename: 'joined.mp4', size_bytes: 10, download_url: 'https://rustfs.invalid/export', expires_at: Date.now() + 60_000 })
        : pending.promise
    },
  }, { activeStreamId: 'A' })
  const start = toLocalInput(new Date(Date.now() - 60_000))
  const end = toLocalInput(new Date(Date.now() - 10_000))
  state.exportFromTime.value = start
  state.exportToTime.value = end
  await vue.nextTick()
  assert.equal(state.validExportRange.value, true)
  assert.equal(playbackRequests, 0, 'editing export times must not reload the player')
  await state.exportCurrentRange()
  assert.equal(state.recordingExport.value.filename, 'joined.mp4')
  state.fromTime.value = toLocalInput(new Date(Date.now() - 3_600_000))
  state.toTime.value = toLocalInput(new Date(Date.now() - 120_000))
  await vue.nextTick()
  assert.equal(state.exportFromTime.value, start)
  assert.equal(state.exportToTime.value, end)
  assert.equal(state.recordingExport.value.filename, 'joined.mp4', 'playback filters do not invalidate an independent export')
  const exporting = state.exportCurrentRange()
  await state.exportCurrentRange()
  assert.equal(requests.length, 2, 'duplicate clicks must not start another export')
  assert.deepEqual(requests[1], {
    stream_id: 'A',
    start_wall_ms: new Date(start).getTime(),
    end_wall_ms: new Date(end).getTime(),
  })
  state.exportToTime.value = toLocalInput(new Date(Date.now() - 5_000))
  state.exportToTime.value = end
  await vue.nextTick()
  pending.resolve({ export_id: 'e1', stream_id: 'A', filename: 'joined.mp4', size_bytes: 10, download_url: 'https://rustfs.invalid/export', expires_at: Date.now() + 60_000 })
  await exporting
  assert.equal(state.recordingExport.value, null)
  assert.equal(state.exporting.value, false)
})

test('export range suggestions stay inside both the video coverage and the playback window', () => {
  const { state } = component('src/views/PlaybackView.vue', {}, { activeStreamId: 'A' })
  state.fromTime.value = '2026-12-04T10:00:00'
  state.toTime.value = '2026-12-04T10:01:15'
  const start = new Date('2026-12-04T10:01:00').getTime()
  state.segments.value = [
    { stream_id: 'A', codec: 'h264', start_wall_ms: start + 123, end_wall_ms: start + 20_987 },
    { stream_id: 'A', codec: 'mjpeg-mock', start_wall_ms: start - 120_000, end_wall_ms: start + 120_000 },
  ]
  state.showExport.value = false
  state.toggleExport()
  assert.equal(new Date(state.exportFromTime.value).getTime(), start + 1000)
  assert.equal(new Date(state.exportToTime.value).getTime(), start + 15_000)
  assert.equal(state.fromTime.value, '2026-12-04T10:00:00')
  assert.equal(state.toTime.value, '2026-12-04T10:01:15')
})

test('exports reject invalid independent dates locally and discard a reply after switching cameras', async () => {
  const pending = deferred()
  let calls = 0
  const { state } = component('src/views/PlaybackView.vue', {
    exportRecordings: () => { calls++; return pending.promise },
  }, { activeStreamId: 'A' })
  const end = Date.now() - 60_000
  const start = end - 60_000
  for (const [from, to, message] of [
    ['', '', /时间/],
    ['invalid', 'invalid', /时间/],
    [toLocalInput(new Date(end)), toLocalInput(new Date(start)), /晚于|先于|顺序/],
    [toLocalInput(new Date(start)), toLocalInput(new Date(end + 3_600_000)), /当前|未来/],
    [toLocalInput(new Date(end - 25 * 3_600_000)), toLocalInput(new Date(end)), /24/],
  ]) {
    state.exportFromTime.value = from
    state.exportToTime.value = to
    assert.equal(state.validExportRange.value, false)
    assert.match(state.exportRangeError.value, message)
    await state.exportCurrentRange()
  }
  assert.equal(calls, 0)
  state.exportFromTime.value = toLocalInput(new Date(start))
  state.exportToTime.value = toLocalInput(new Date(end))
  await vue.nextTick()
  const request = state.exportCurrentRange()
  state.streamId.value = 'B'
  state.streamId.value = 'A'
  await vue.nextTick()
  pending.resolve({ export_id: 'old-camera', stream_id: 'A', filename: 'joined.mp4', size_bytes: 10, download_url: 'https://rustfs.invalid/export', expires_at: Date.now() + 60_000 })
  await request
  assert.equal(state.recordingExport.value, null)
  assert.equal(state.exporting.value, false)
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
  assert.equal(toLocalInput(new Date(2026, 11, 4, 10, 5, 47)), '2026-12-04T10:05:47')
  state.fromTime.value = '2026-12-04T10:06:00'
  await state.load()
  assert.equal(segmentCalls, 1)
  assert.match(state.loadError.value, /起止时间/)
})

test('video seeks after metadata, clamps historical short recordings, and exposes blocked autoplay', async () => {
  const props = vue.reactive({ src: '/first', isClip: true, mimeType: 'video/mp4', startAt: 10, playRequest: 1, autoStart: true })
  const loaded = loadSource('src/components/MediaPreview.vue')
  const state = loaded.exports.default.setup(props, { expose() {}, emit() {} })
  await vue.nextTick()
  let playCalls = 0
  const player = vue.markRaw({ readyState: 1, duration: 3.1, currentTime: 0,
    pause() {}, removeAttribute() {}, load() {}, play() { playCalls++; return Promise.resolve() } })
  state.setVideo(0, player)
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
  const event = { id: 'event', stream_id: 'A', event_type: 'fall', status: 'acked', occurred_at: 150, snapshot_url: '/snapshot', rule_id: 'builtin-fall', rule_name: '跌倒检测', rule_version: 4, trigger_evidence: { capability: 'POSE', detection_event_ids: ['de-1'] } }
  const store = storeWith({ getEvents: async () => ({ events: [event] }) }, (fn) => { receive = fn; return () => {} })
  await store.loadEvents({ stream_id: 'A' })
  store.startSSE()
  receive({ id: 'event', clip_url: '/clip', clip_mime_type: 'video/mp4', clip_status: 'ready' })
  assert.equal(store.events.length, 1)
  assert.equal(store.events[0].clip_url, '/clip')
  assert.equal(store.events[0].status, 'acked')
  assert.equal(store.events[0].snapshot_url, '/snapshot')
  assert.equal(store.events[0].rule_id, 'builtin-fall')
  assert.equal(store.events[0].rule_name, '跌倒检测')
  assert.equal(store.events[0].rule_version, 4)
  assert.deepEqual(plain(store.events[0].trigger_evidence), { capability: 'POSE', detection_event_ids: ['de-1'] })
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

test('event links load at the event timestamp without briefly auto-playing the range start', async () => {
  const base = Date.UTC(2026, 11, 4, 10, 0, 0)
  const event = { id: 'event', stream_id: 'A', event_type: 'fall', occurred_at: base + 35000 }
  const segment = (id, from, to) => ({ segment_id: id, stream_id: 'A', start_wall_ms: base + from * 1000, end_wall_ms: base + to * 1000, codec: 'h264', media_url: `/${id}` })
  const preferences = new Map([['ding-butler.playback.auto-start', 'false']])
  const { state, hooks } = component('src/views/PlaybackView.vue', {
    getEventDetail: async () => event,
    getSegments: async () => ({ segments: [segment('after', 50, 70), segment('event', 20, 40), segment('before', 0, 20)] }),
    getEvents: async () => ({ events: [event] }),
  }, { activeStreamId: 'A' }, {}, {
    query: { event_id: event.id, time: String(event.occurred_at) }, fullPath: '/playback?event_id=event',
  }, { localStorage: {
    getItem: key => preferences.get(key) ?? null,
    setItem: (key, value) => preferences.set(key, value),
  } })
  await hooks.mounted[0]()
  assert.equal(state.activeSeg.value.segment_id, 'event')
  assert.equal(state.startAt.value, 15)
  assert.equal(state.playerAutoStart.value, false)
  for (const unmount of hooks.unmounted) unmount()
})

test('report playback links explicitly start the saved clip when automatic playback is off', async () => {
  const event = { id: 'report-event', stream_id: 'B', occurred_at: 1796092230000, clip_url: '/saved-clip' }
  const { state, hooks } = component('src/views/PlaybackView.vue', {
    getEventDetail: async () => event,
    getSegments: async () => ({ segments: [] }),
    getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' }, {}, {
    query: { event_id: event.id, stream_id: 'B', time: String(event.occurred_at), autoplay: '1' },
    fullPath: '/playback?event_id=report-event&autoplay=1',
  }, { localStorage: { getItem: () => 'false' } })
  const played = []
  state.preview.value = { play: async () => { played.push(state.activeSeg.value.media_url) } }
  await hooks.mounted[0]()
  assert.equal(state.autoStart.value, false)
  assert.deepEqual(played, ['/saved-clip'])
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
  let submitFrame
  const player = vue.markRaw({ readyState: 1, duration: 10, currentTime: 0, videoWidth: 1920, videoHeight: 1080,
    pause() {}, removeAttribute() {}, load() {}, play: async () => {},
    requestVideoFrameCallback(fn) { submitFrame = fn; return 1 }, cancelVideoFrameCallback() {} })
  state.setVideo(0, player)
  state.onLoadedMetadata()
  assert.equal(state.detectionWallTime.value, 103000)
  assert.equal(state.mediaReady.value, false, 'metadata does not confirm a displayed frame')
  player.readyState = 2
  state.onFrameReady()
  submitFrame()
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
  assert.equal(state.mediaReady.value, false, 'old boxes stay hidden while the incoming frame loads')
})

test('a replaced short recording refreshes the index once and resumes at the same wall time', async () => {
  const base = Date.UTC(2026, 11, 5, 8)
  const short = { segment_id: 'short', stream_id: 'A', start_wall_ms: base + 5000, end_wall_ms: base + 10000, codec: 'h264', media_url: '/short.mp4' }
  const merged = { ...short, segment_id: 'merged', start_wall_ms: base, end_wall_ms: base + 600000, media_url: '/merged.mp4' }
  let calls = 0
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: [++calls === 1 ? short : merged] }),
    getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' })
  await state.load()
  state.onTimeUpdate(2.5)
  await state.onPlaybackError()
  assert.equal(calls, 2)
  assert.equal(state.activeSeg.value.segment_id, 'merged')
  assert.equal(state.startAt.value, 7.5)
  assert.equal(state.playheadMS.value, base + 7500)
  assert.match(state.playbackMsg.value, /重新定位/)
  await state.onPlaybackError()
  assert.equal(calls, 2, 'a codec or network error after recovery must not loop through reloads')
  assert.match(state.playbackMsg.value, /无法播放/)
})

test('a ten-minute recording starts inside the selected range and stops at its end', async () => {
  const base = new Date('2026-12-04T10:00:00').getTime()
  const recording = { segment_id: 'ten-minute', stream_id: 'A', start_wall_ms: base, end_wall_ms: base + 600000, codec: 'h264', media_url: '/complete.mp4' }
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: [recording] }), getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' })
  state.fromTime.value = '2026-12-04T10:05:00'
  state.toTime.value = '2026-12-04T10:08:00'
  await state.load()
  assert.equal(state.startAt.value, 300)
  assert.equal(state.playheadMS.value, base + 300000)
  let pauses = 0
  state.preview.value = { pause() { pauses++ } }
  state.onTimeUpdate(480.2)
  assert.equal(state.playheadMS.value, base + 480000)
  assert.equal(pauses, 1)
  assert.match(state.playbackMsg.value, /末尾/)
})

test('error recovery resumes a manual playback session once without changing the autoplay preference', async () => {
  const base = Date.now() - 600000
  const short = { segment_id: 'short-manual', stream_id: 'A', start_wall_ms: base, end_wall_ms: base + 5000, codec: 'h264', media_url: '/short.mp4' }
  const merged = { ...short, segment_id: 'merged-manual', end_wall_ms: base + 600000, media_url: '/merged.mp4' }
  let calls = 0, resumes = 0
  const { state } = component('src/views/PlaybackView.vue', {
    getSegments: async () => ({ segments: [++calls === 1 ? short : merged] }), getEvents: async () => ({ events: [] }),
  }, { activeStreamId: 'A' }, {}, undefined, { localStorage: { getItem: () => 'false' } })
  await state.load()
  state.preview.value = { isPlaying: () => true, play() { resumes++ } }
  await state.onPlaybackError()
  assert.equal(resumes, 1)
  assert.equal(state.autoStart.value, false)
  assert.equal(state.playerAutoStart.value, false, 'manual recovery is a one-off command')
})
