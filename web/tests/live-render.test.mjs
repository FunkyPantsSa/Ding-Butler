import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { createPinia } from 'pinia'

import { requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const root = new URL('../src/', import.meta.url)
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }

// Model the DOM behavior used by Vue's real vModelSelect/vShow directives,
// including selectedIndex selecting the corresponding native <option>.
function element(type, text = '') {
  let selectedIndex = -1
  return vue.markRaw({
    type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null,
    listeners: new Map(), style: {}, mediaCalls: [], clientWidth: 960, clientHeight: 540,
    readyState: 0, videoWidth: 0, videoHeight: 0, naturalWidth: 0, naturalHeight: 0,
    networkState: 0, currentTime: 0, paused: false, src: '', buffered: { length: 0 },
    get currentSrc() { return this.src },
    get options() { return this.children.filter(child => child.type === 'option') },
    get selectedIndex() { return selectedIndex },
    set selectedIndex(value) { selectedIndex = value; this.options.forEach((option, index) => { option.selected = index === value }) },
    addEventListener(name, fn) { const handlers = this.listeners.get(name) || []; handlers.push(fn); this.listeners.set(name, handlers) },
    removeEventListener(name, fn) { this.listeners.set(name, (this.listeners.get(name) || []).filter(handler => handler !== fn)) },
    dispatchEvent(event) { event.target ||= this; event.currentTarget = this; for (const fn of this.listeners.get(event.type) || []) fn(event) },
    pause() { this.mediaCalls.push('pause'); this.paused = true },
    play() { this.mediaCalls.push('play'); this.paused = false; return Promise.resolve() },
    removeAttribute(name) { this.mediaCalls.push(`remove:${name}`); delete this.props[name]; if (name === 'src') this.src = '' },
    load() { this.mediaCalls.push('load') },
    getContext(kind) {
      if (type !== 'canvas' || kind !== '2d') return null
      return {
        drawImage: (source, ...rect) => { this.drawnVideo = source; this.drawnRect = rect },
        fillRect() {}, clearRect: () => { this.drawnVideo = undefined },
      }
    },
    getVideoPlaybackQuality() { return { totalVideoFrames: 0, droppedVideoFrames: 0 } },
  })
}
const renderer = vue.createRenderer({
  createElement: element, createText: text => element('#text', text), createComment: text => element('#comment', text),
  setText(node, text) { node.text = text }, setComment(node, text) { node.text = text },
  setElementText(node, text) { node.text = text; node.children = [] },
  insert(node, parent, anchor = null) {
    if (node.parent) node.parent.children.splice(node.parent.children.indexOf(node), 1)
    const index = anchor ? parent.children.indexOf(anchor) : -1
    if (index < 0) parent.children.push(node); else parent.children.splice(index, 0, node)
    node.parent = parent
  },
  remove(node) { node.parent?.children.splice(node.parent.children.indexOf(node), 1); node.parent = null },
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1] || null,
  patchProp(node, key, _previous, value) {
    node.props[key] = value
    if (key === 'value') { node.value = value; node._value = value }
    else if (['checked', 'multiple', 'type', 'src', 'width', 'height'].includes(key)) node[key] = value
    else if (key === 'style' && value && typeof value === 'object') Object.assign(node.style, value)
  },
})
const textOf = node => node.type === '#comment' ? '' : node.text + node.children.map(textOf).join('')
const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]
const videoOf = page => all(page.tree, node => node.type === 'video')[0]
const jpegCanvasOf = page => all(page.tree, node => node.type === 'canvas' && node.props.role === 'img')[0]
function selectCamera(page, id) {
  const picker = all(page.tree, node => node.props.role === 'group' && node.props['aria-label'] === '切换摄像头')[0]
  const button = all(picker, node => node.type === 'button' && node.props.title === `摄像头${id}`)[0]
  assert.ok(button, `camera ${id} has a directly clickable control`)
  button.props.onClick({ currentTarget: button, target: button })
}
function loaded(video, width = 1920, height = 1080) {
  video.readyState = 2; video.videoWidth = width; video.videoHeight = height
  video.props.onLoadeddata({ currentTarget: video, target: video })
}
function loadedAnalyzedFrame(page, width = 1280, height = 960) {
  const image = all(page.tree, node => node.props.class === 'analyzed-jpeg-decoder').at(-1)
  assert.ok(image, 'the analyzed image is waiting to be displayed')
  image.naturalWidth = width
  image.naturalHeight = height
  image.props.onLoad({ currentTarget: image })
  return image
}
function toggleBoxes(page, checked) {
  const checkbox = all(page.tree, node => node.tagName === 'INPUT' && node.props.type === 'checkbox')[0]
  assert.ok(checkbox.listeners.has('change'), 'Vue must attach its native checkbox model handler')
  checkbox.checked = checked
  checkbox.dispatchEvent({ type: 'change' })
}
function toggleCalibrationRegions(page, checked) {
  const label = all(page.tree, node => node.tagName === 'LABEL' && textOf(node).includes('显示标定区域'))[0]
  const checkbox = all(label, node => node.tagName === 'INPUT' && node.props.type === 'checkbox')[0]
  assert.ok(checkbox?.listeners.has('change'), 'the calibration visibility option is interactive')
  checkbox.checked = checked
  checkbox.dispatchEvent({ type: 'change' })
}
const token = (id, suffix = '') => ({ stream_id: id, mp4_url: `/live/mp4?stream_id=${id}&token=${suffix}`, frame_url: `/live/frame?stream_id=${id}&token=${suffix}`, expires_at: Date.now() + 60000 })

function mount(overrides = {}, runtime = {}) {
  const streams = ['A', 'B'].map(id => ({ id, name: `摄像头${id}`, internal_rtsp_url: runtime.xiaomiPresetsAPI ? `xiaomi://test-mi:cn@192.0.2.2?did=${id}&model=vendor.camera.example` : `rtsp://camera/${id}`, enabled: true, analysis_active: runtime.analysisActive ?? true, mode: 'home' }))
  const requests = [], frames = [], objectURLs = [], revoked = [], timers = new Map()
  let timerId = 0
  const timerAPI = {
    setTimeout(fn, delay) { const id = ++timerId; timers.set(id, { fn, delay, repeat: false }); return id },
    clearTimeout(id) { timers.delete(id) },
    setInterval(fn, delay) { const id = ++timerId; timers.set(id, { fn, delay, repeat: true }); return id },
    clearInterval(id) { timers.delete(id) },
  }
  const api = {
    getStreams: async () => ({ streams }),
    getLiveToken: async (id, signal) => { requests.push({ id, signal }); return token(id) },
    getSystemStatus: async () => ({}), getAnalyzerStatus: async () => ({ sessions: {} }),
    getPresets: async () => ({ presets: [] }),
    getCalibration: async id => ({ stream_id: id, resolution_w: 1920, resolution_h: 1080, polygons: {} }),
    getLiveDetections: async id => ({ stream_id: id, analysis_active: true, frame_age_ms: 0, wall_time_ms: Date.now(), confidence_threshold: 0.5, detections: [] }),
    ...overrides,
  }
  const context = {
    console, AbortController, performance, ...timerAPI,
    Date: class extends Date { static now() { return runtime.now?.() ?? super.now() } },
    window: { ...timerAPI, location: { origin: 'http://example.test' }, localStorage: {
      getItem: key => key === 'ding-butler.live.show-calibration-regions' ? String(!!runtime.showCalibrationRegions) : null,
      setItem(key, value) { runtime.preferences ||= {}; runtime.preferences[key] = value },
    } },
    URL: class extends URL {
      static createObjectURL(blob) { const result = `blob:${blob.id}:${objectURLs.length}`; objectURLs.push(result); return result }
      static revokeObjectURL(url) { revoked.push(url) }
    },
    fetch: async (url, init) => {
      frames.push({ url, signal: init.signal })
      const id = new URL(url, 'http://example.test').searchParams.get('stream_id')
      return runtime.fetchFrame ? runtime.fetchFrame(id, init.signal) : { ok: true, blob: async () => ({ id }) }
    },
  }
  function load(file) {
    let source = readFileSync(new URL(file, root), 'utf8')
    if (file.endsWith('.vue')) source = compileScript(parse(source).descriptor, { id: 'live-render-test', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
    const code = transformSync(source, { loader: 'ts', format: 'cjs' }).code
    const module = { exports: {} }
    vm.runInNewContext(code, { ...context, module, exports: module.exports, require(id) {
      if (id === 'vue') return vue
      if (id === '../api/client') return { api, subscribeEvents: () => () => {} }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === '../components/CameraPicker.vue') return load('components/CameraPicker.vue')
      if (id === '../components/NavIcon.vue') return load('components/NavIcon.vue')
      if (id === '../components/XiaomiPresetManager.vue') return load('components/XiaomiPresetManager.vue')
      if (id === '../api/xiaomiPresets') return { xiaomiPresetsAPI: runtime.xiaomiPresetsAPI }
      if (id === 'vue-router') return { useRoute: () => ({ query: runtime.query || {} }), useRouter: () => ({ replace() {} }), RouterLink: vue.defineComponent({ props: ['to'], setup: (props, { slots }) => () => vue.h('a', { to: props.to }, slots.default?.()) }) }
      return requireViewModule(id)
    } })
    return module.exports
  }
  const pinia = createPinia()
  const store = load('stores/butler.ts').useButlerStore(pinia)
  store.streams = streams
  store.activeStreamId = 'A'
  const app = renderer.createApp(load('views/LiveView.vue').default)
  app.use(pinia)
  const tree = element('root')
  app.mount(tree)
  return {
    tree, store, api, requests, frames, objectURLs, revoked,
    get preferences() { return runtime.preferences || {} },
    async fireTimer(delay) {
      for (const [id, timer] of [...timers]) {
        if (typeof delay === 'function' ? delay(timer.delay) : timer.delay === delay) {
          if (!timer.repeat) timers.delete(id)
          timer.fn()
        }
      }
      await flush()
    },
    dispose: () => app.unmount(),
  }
}

test('rendered camera buttons change Pinia state, title and video element A → B → A', async () => {
  const page = mount()
  await flush()
  const first = videoOf(page)
  assert.match(first.src, /stream_id=A/)
  loaded(first, 864, 480)
  await flush()
  assert.match(textOf(page.tree), /摄像头A \(A\) · MP4 实时流/)

  selectCamera(page, 'B')
  await flush()
  assert.equal(page.store.activeStreamId, 'B')
  assert.equal(page.requests.at(-1).id, 'B')
  const second = videoOf(page)
  assert.notEqual(second, first)
  assert.match(second.src, /stream_id=B/)
  assert.equal(first.parent, null)
  assert.deepEqual(first.mediaCalls, ['pause', 'remove:src', 'load'])
  loaded(second, 2304, 1296)
  await flush()
  assert.match(textOf(page.tree), /摄像头B \(B\) · MP4 实时流/)
  assert.match(textOf(page.tree), /2304 × 1296/)

  selectCamera(page, 'A')
  await flush()
  const third = videoOf(page)
  assert.notEqual(third, first)
  assert.notEqual(third, second)
  assert.match(third.src, /stream_id=A/)
  loaded(third)
  await flush()
  assert.match(textOf(page.tree), /摄像头A \(A\) · MP4 实时流/)
  assert.deepEqual(page.requests.map(request => request.id), ['A', 'B', 'A'])
  assert.match(page.frames.at(-1).url, /stream_id=A/)
  page.dispose()
  assert.deepEqual(third.mediaCalls, ['pause', 'remove:src', 'load'])
})

test('rendered camera switching ignores late token replies and detached video events', async () => {
  const pending = deferred(), calls = []
  const page = mount({ getLiveToken: (id, signal) => { calls.push({ id, signal }); return id === 'B' ? pending.promise : Promise.resolve(token(id)) } })
  await flush()
  const oldVideo = videoOf(page)
  loaded(oldVideo)
  await flush()
  selectCamera(page, 'B')
  await flush()
  assert.equal(page.store.activeStreamId, 'B')
  assert.equal(videoOf(page), undefined)
  selectCamera(page, 'A')
  await flush()
  const currentVideo = videoOf(page)
  assert.equal(calls[1].signal.aborted, true)
  loaded(oldVideo)
  await flush()
  assert.doesNotMatch(textOf(page.tree), /MP4 实时流/)
  pending.resolve(token('B'))
  await flush()
  assert.equal(videoOf(page), currentVideo)
  assert.match(currentVideo.src, /stream_id=A/)
  loaded(currentVideo)
  await flush()
  assert.match(textOf(page.tree), /摄像头A \(A\) · MP4 实时流/)
  page.dispose()
})

test('rendered video restart after ended attaches a fresh ref and accepts its playback event', async () => {
  let serial = 0
  const page = mount({ getLiveToken: async id => token(id, String(++serial)) })
  await flush()
  const previous = videoOf(page)
  loaded(previous)
  await flush()
  await page.fireTimer(45000)
  assert.equal(videoOf(page), previous, 'renewing the token alone preserves the current player')
  previous.props.onEnded({ currentTarget: previous, target: previous })
  await flush()
  const next = videoOf(page)
  assert.ok(next)
  assert.notEqual(next, previous)
  assert.match(next.src, /token=3/)
  const held = all(page.tree, node => node.type === 'canvas')[0]
  assert.equal(held.drawnVideo, previous)
  assert.notEqual(held.style.display, 'none', 'keep the last frame visible during the same-camera reconnect')
  loaded(next)
  await flush()
  assert.equal(held.style.display, 'none')
  assert.match(textOf(page.tree), /摄像头A \(A\) · MP4 实时流/)
  page.dispose()
})

test('token rollover keeps playing video visible until the replacement can render', async () => {
  let serial = 0
  const page = mount({ getLiveToken: async id => token(id, String(++serial)) })
  await flush()
  const current = videoOf(page)
  loaded(current)
  await flush()
  await page.fireTimer(delay => delay > 54000 && delay <= 55000)
  const [stillPlaying, replacement] = all(page.tree, node => node.type === 'video')
  assert.equal(stillPlaying, current)
  assert.equal(stillPlaying.props['aria-hidden'], false)
  assert.equal(replacement.props['aria-hidden'], true)
  assert.match(replacement.src, /token=2/)
  assert.deepEqual(stillPlaying.mediaCalls, [])
  replacement.props.onLoadedmetadata({ currentTarget: replacement })
  await flush()
  assert.equal(videoOf(page), stillPlaying)

  loaded(replacement)
  await flush()
  assert.equal(videoOf(page), replacement)
  assert.equal(replacement.props['aria-hidden'], false)
  assert.deepEqual(stillPlaying.mediaCalls, ['pause', 'remove:src', 'load'])
  assert.equal(all(page.tree, node => node.type === 'canvas')[0].style.display, 'none')
  page.dispose()
})

test('a token rollover keeps its replacement if the previous video ends before decoding', async () => {
  let serial = 0
  const page = mount({ getLiveToken: async id => token(id, String(++serial)) })
  await flush()
  const previous = videoOf(page)
  loaded(previous)
  await flush()
  await page.fireTimer(delay => delay > 54000 && delay <= 55000)
  const replacement = all(page.tree, node => node.type === 'video')[1]
  previous.props.onEnded({ currentTarget: previous })
  await flush()
  const held = all(page.tree, node => node.type === 'canvas')[0]
  assert.equal(videoOf(page), replacement)
  assert.equal(held.drawnVideo, previous)
  assert.notEqual(held.style.display, 'none')
  assert.equal(serial, 2)
  loaded(replacement)
  await flush()
  assert.equal(held.style.display, 'none')
  assert.equal(replacement.props['aria-hidden'], false)
  page.dispose()
})

test('browser decoding failure stays visible with JPEG fallback or missing frames', async () => {
  let frameAvailable = false
  const page = mount({}, { fetchFrame: async id => frameAvailable ? { ok: true, blob: async () => ({ id }) } : { ok: false, status: 503 } })
  await flush()
  const player = videoOf(page)
  player.error = { code: 4 }
  player.props.onError({ currentTarget: player })
  await flush()
  assert.match(textOf(page.tree), /浏览器无法播放此视频.*暂时也没有可用的实时帧/)

  frameAvailable = true
  await page.fireTimer(900)
  const img = all(page.tree, node => node.type === 'img')[0]
  img.naturalWidth = 640
  img.naturalHeight = 360
  img.props.onLoad({ currentTarget: img })
  await flush()
  assert.match(textOf(page.tree), /浏览器无法播放此视频.*当前使用实时帧预览/)

  await page.fireTimer(45000)
  loaded(videoOf(page))
  await flush()
  assert.doesNotMatch(textOf(page.tree), /浏览器无法播放此视频/)
  page.dispose()
})

test('rendered frame preview keeps the selected camera after an aborted old frame resolves', async () => {
  const oldFrame = deferred()
  const page = mount({}, { fetchFrame: async id => id === 'A' ? oldFrame.promise : { ok: true, blob: async () => ({ id }) } })
  await flush()
  assert.equal(all(page.tree, node => node.type === 'img').length, 0)
  selectCamera(page, 'B')
  await flush()
  assert.equal(page.frames[0].signal.aborted, true)
  const currentImage = all(page.tree, node => node.type === 'img')[0]
  assert.match(currentImage.src, /^blob:B:/)
  oldFrame.resolve({ ok: true, blob: async () => ({ id: 'A' }) })
  await flush()
  assert.equal(all(page.tree, node => node.type === 'img')[0], currentImage)
  assert.match(currentImage.src, /^blob:B:/)
  assert.equal(page.objectURLs.some(url => url.startsWith('blob:A:')), false)
  currentImage.naturalWidth = 2304; currentImage.naturalHeight = 1296
  currentImage.props.onLoad({ currentTarget: currentImage, target: currentImage })
  await flush()
  assert.match(textOf(page.tree), /2304 × 1296/)
  page.dispose()
})

test('a real camera waits for its first decoded frame when the JPEG preview is unavailable', async () => {
  const page = mount({}, { fetchFrame: async () => ({ ok: false, status: 503 }) })
  await flush()
  const video = videoOf(page)
  assert.ok(video, 'the real video must connect even while JPEG is unavailable')
  assert.equal(page.objectURLs.length, 0, 'a missing preview must not produce an image')
  assert.equal(all(page.tree, node => node.type === 'img').length, 0)
  const waiting = all(page.tree, node => node.props.class === 'video-loading')[0]
  assert.equal(waiting.props.role, 'status')
  assert.match(textOf(waiting), /正在连接摄像头，等待真实画面/)
  assert.match(textOf(page.tree), /媒体模式: 未知/)

  video.readyState = 1; video.videoWidth = 1920; video.videoHeight = 1080
  video.props.onLoadedmetadata({ currentTarget: video, target: video })
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'video-loading').length, 1,
    'metadata alone must not replace the waiting state')
  loaded(video)
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'video-loading').length, 0)
  assert.equal(all(page.tree, node => node.type === 'img').length, 0)
  assert.match(textOf(page.tree), /MP4 实时流/)
  page.dispose()
})

test('the preview retries an unavailable first frame and shows only the later camera image', async () => {
  let calls = 0
  const page = mount({}, { fetchFrame: async () => ++calls === 1
    ? { ok: false, status: 503 }
    : { ok: true, blob: async () => ({ id: 'camera-frame' }) } })
  await flush()
  assert.equal(page.objectURLs.length, 0)
  assert.match(textOf(page.tree), /等待真实画面/)
  await page.fireTimer(900)
  assert.equal(calls, 2)
  const image = all(page.tree, node => node.type === 'img')[0]
  assert.match(image.src, /^blob:camera-frame:/)
  image.naturalWidth = 1920; image.naturalHeight = 1080
  image.props.onLoad({ currentTarget: image, target: image })
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'video-loading').length, 0)
  assert.match(textOf(page.tree), /JPEG 帧预览/)
  page.dispose()
})

test('JPEG preview updates one canvas while retaining its pixels through failed fetches and decoding', async () => {
  let count = 0
  const page = mount({}, { fetchFrame: async () => ++count === 3
    ? { ok: false, status: 503 }
    : { ok: true, blob: async () => ({ id: `frame-${count}` }) } })
  const jpegs = () => all(page.tree, node => node.props.class === 'jpeg-decoder')
  const load = (image, width = 640, height = 360) => {
    image.naturalWidth = width
    image.naturalHeight = height
    image.props.onLoad({ currentTarget: image })
  }
  await flush()
  const [first] = jpegs()
  const canvas = jpegCanvasOf(page)
  load(first)
  await flush()
  assert.equal(canvas.drawnVideo, first)
  assert.notEqual(canvas.style.display, 'none')
  assert.equal(first.parent, null, 'the decoder can be removed after the pixels are copied')
  assert.ok(page.revoked.includes(first.src))

  await page.fireTimer(900)
  const [bad] = jpegs()
  assert.equal(canvas.drawnVideo, first)
  assert.equal(bad.props.hidden, '')
  bad.props.onError({ currentTarget: bad })
  await flush()
  await page.fireTimer(900)
  assert.equal(canvas.drawnVideo, first)
  assert.doesNotMatch(textOf(page.tree), /画面暂未更新/, 'a missed poll should not flash the recovery badge')
  await page.fireTimer(3500)
  assert.match(textOf(page.tree), /画面暂未更新/)

  await page.fireTimer(900)
  const [next] = jpegs()
  load(next, 640, 480)
  await flush()
  assert.equal(jpegCanvasOf(page), canvas)
  assert.equal(canvas.drawnVideo, next)
  assert.deepEqual(canvas.drawnRect, [240, 0, 1440, 1080], 'contain the new geometry without resizing the canvas')
  assert.deepEqual(jpegs(), [])
  assert.doesNotMatch(textOf(page.tree), /画面暂未更新/)
  page.dispose()
})

test('rendered detection boxes wait for their own analyzed image and use its displayed bounds', async () => {
  const calls = []
  const page = mount({ getLiveDetections: async id => {
    calls.push(id)
    return { stream_id: id, analysis_active: true, frame_age_ms: 0, wall_time_ms: Date.now(), confidence_threshold: 0.5, frame_id: 'sessionA:1', jpeg: 'AA==',
      detections: [{ event_id: 'pet-current', type: 'PET', confidence: 0.9, bbox: { x: 0.1, y: 0.2, w: 0.3, h: 0.4 } }] }
  } })
  await flush()
  const video = videoOf(page)
  loaded(video, 1920, 1080)
  await flush()
  assert.equal(calls.length, 0, 'hidden boxes do not request inference results')
  toggleBoxes(page, true)
  await flush()
  assert.deepEqual(calls, ['A'])
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 0)
  loadedAnalyzedFrame(page)
  await flush()
  assert.ok(video.mediaCalls.includes('pause'), 'the MP4 does not keep running behind analyzed images')
  const overlay = all(page.tree, node => node.props.class === 'det-overlay')[0]
  assert.deepEqual({ ...overlay.props.style }, { left: '120px', top: '0px', width: '720px', height: '540px' })
  const box = all(overlay, node => node.props.class?.includes('det-pet'))[0]
  assert.deepEqual(['left', 'top', 'width', 'height'].map(key => Math.round(parseFloat(box.props.style[key]))), [10, 20, 30, 40])
  assert.match(textOf(box), /宠物 90%/)
  toggleBoxes(page, false)
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 0)
  assert.ok(videoOf(page), 'turning off the boxes restores normal live video')
  page.dispose()
})

test('analyzer gaps keep the displayed image until live video has decoded and do not bounce on one recovered frame', async () => {
  let phase = 'first'
  let now = Date.now()
  const page = mount({ getLiveDetections: async id => ({
    stream_id: id, analysis_active: true, frame_age_ms: phase === 'gap' ? 3100 : 0,
    frame_id: phase === 'gap' ? '' : `session:${phase}`, jpeg: phase === 'gap' ? '' : 'AA==',
    detections: [{ event_id: 'pet', type: 'PET', confidence: 0.9, bbox: { x: 0.1, y: 0.1, w: 0.2, h: 0.2 } }],
  }) }, { now: () => now })
  await flush()
  loaded(videoOf(page))
  toggleBoxes(page, true)
  await flush()
  const previous = loadedAnalyzedFrame(page)
  const canvas = jpegCanvasOf(page)
  await flush()
  assert.equal(videoOf(page), undefined)

  phase = 'gap'
  await page.fireTimer(250)
  assert.equal(canvas.drawnVideo, previous, 'keep the last picture through the gap')
  assert.notEqual(canvas.style.display, 'none')
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 0, 'hide stale detection boxes')
  assert.equal(videoOf(page), undefined, 'one stale response must not reopen the video')
  await page.fireTimer(1500)
  const fallback = videoOf(page)
  assert.ok(fallback)
  assert.equal(fallback.props['aria-hidden'], true)
  assert.notEqual(canvas.style.display, 'none')
  loaded(fallback)
  await flush()
  assert.equal(canvas.style.display, 'none')
  assert.equal(fallback.props['aria-hidden'], false)

  now += 1500
  phase = 'first-recovered'
  await page.fireTimer(250)
  assert.equal(all(page.tree, node => node.props.class === 'analyzed-jpeg-decoder').length, 0)
  phase = 'second-recovered'
  await page.fireTimer(250)
  assert.equal(fallback.props['aria-hidden'], false)
  const recovered = loadedAnalyzedFrame(page)
  await flush()
  assert.equal(canvas.drawnVideo, recovered)
  assert.notEqual(canvas.style.display, 'none')
  assert.equal(fallback.parent, null)
  page.dispose()
})

test('rendered calibration regions overlay the live image and can be hidden independently', async () => {
  const requests = []
  const page = mount({ getCalibration: async id => {
    requests.push(id)
    return { stream_id: id, resolution_w: 1920, resolution_h: 1080, polygons: {
      danger_zones: [
        { name: '厨房', points: [[0.1, 0.2], [0.5, 0.2], [0.4, 0.7]] },
        { name: '阳台', points: [[0.6, 0.1], [0.9, 0.1], [0.9, 0.4], [0.6, 0.4]] },
      ],
      rest_zones: [{ name: '休息区', points: [[0.1, 0.7], [0.3, 0.7], [0.2, 0.9]] }],
      custom_zones_litter: [{ name: '猫砂盆区', points: [[0.7, 0.6], [0.9, 0.6], [0.8, 0.8]] }],
    } }
  } })
  await flush()
  loaded(videoOf(page), 1280, 960)
  toggleCalibrationRegions(page, true)
  await flush()

  assert.deepEqual(requests, ['A'])
  const overlay = all(page.tree, node => node.type === 'svg' && node.props.class === 'zone-overlay')[0]
  assert.deepEqual({ ...overlay.props.style }, { left: '120px', top: '0px', width: '720px', height: '540px' })
  const polygons = all(overlay, node => node.type === 'polygon')
  assert.equal(polygons.length, 4)
  assert.ok(polygons.some(polygon => polygon.props.points === '0.1,0.2 0.5,0.2 0.4,0.7'))
  assert.ok(polygons.some(polygon => polygon.props.points === '0.7,0.6 0.9,0.6 0.8,0.8'))
  const controls = all(page.tree, node => node.props.class === 'zone-controls')[0]
  assert.ok(controls)
  const checkboxes = all(controls, node => node.tagName === 'INPUT' && node.props.type === 'checkbox')
  assert.equal(checkboxes.length, 4)
  checkboxes[1].checked = false
  checkboxes[1].dispatchEvent({ type: 'change' })
  await flush()
  assert.equal(all(all(page.tree, node => node.type === 'svg' && node.props.class === 'zone-overlay')[0], node => node.type === 'polygon').length, 3)
  assert.match(textOf(controls), /阳台/)
  assert.match(textOf(controls), /猫砂盆区/)
  toggleCalibrationRegions(page, false)
  await flush()
  assert.equal(all(page.tree, node => node.type === 'svg' && node.props.class === 'zone-overlay').length, 0)
  assert.equal(page.store.activeStreamId, 'A')
  assert.equal(page.preferences['ding-butler.live.show-calibration-regions'], 'false')
  page.dispose()
})

test('rendered calibration regions discard a delayed reply from the previous camera', async () => {
  const oldReply = deferred()
  const requests = []
  const page = mount({ getCalibration: id => {
    requests.push(id)
    if (id === 'A') return oldReply.promise
    return Promise.resolve({ stream_id: id, resolution_w: 1920, resolution_h: 1080, polygons: {
      entry_zones: [{ name: 'B大门', points: [[0.2, 0.2], [0.6, 0.2], [0.4, 0.6]] }],
    } })
  } })
  await flush()
  toggleCalibrationRegions(page, true)
  await flush()
  assert.deepEqual(requests, ['A'])

  selectCamera(page, 'B')
  await flush()
  assert.deepEqual(requests, ['A', 'B'])
  loaded(videoOf(page))
  await flush()
  oldReply.resolve({ stream_id: 'A', resolution_w: 1920, resolution_h: 1080, polygons: {
    danger_zones: [{ name: 'A危险区', points: [[0.1, 0.1], [0.4, 0.1], [0.3, 0.4]] }],
  } })
  await flush()

  const overlay = all(page.tree, node => node.type === 'svg' && node.props.class === 'zone-overlay')[0]
  assert.ok(overlay)
  assert.equal(all(overlay, node => node.type === 'polygon').length, 1)
  assert.equal(all(overlay, node => node.type === 'polygon')[0].props.points, '0.2,0.2 0.6,0.2 0.4,0.6')
  page.dispose()
})

test('rendered live inference can show current boxes when the cached camera analysis flag is false', async () => {
  const requests = []
  const page = mount({ getLiveDetections: async id => {
    requests.push(id)
    return { stream_id: id, analysis_active: true, frame_age_ms: 0, wall_time_ms: Date.now(), confidence_threshold: 0.5, frame_id: 'sessionA:1', jpeg: 'AA==',
      detections: [{ event_id: 'live-person', type: 'PERSON', confidence: 0.85, bbox: { x: 0.2, y: 0.1, w: 0.2, h: 0.6 } }] }
  } }, { analysisActive: false })
  await flush()
  assert.equal(page.store.streams[0].analysis_active, false)
  loaded(videoOf(page))
  toggleBoxes(page, true)
  await flush()
  assert.deepEqual(requests, ['A'])
  assert.equal(page.store.streams[0].analysis_active, true)
  loadedAnalyzedFrame(page)
  await flush()
  const box = all(page.tree, node => node.props.class?.includes('det-person'))[0]
  assert.ok(box, 'the current analyzer result controls whether the live box is visible')
  assert.match(textOf(box), /人员 85%/)
  page.dispose()
})

test('rendered fire and smoke labels disappear once the next empty inference image loads', async () => {
  let empty = false
  const page = mount({ getLiveDetections: async id => ({ stream_id: id, analysis_active: true, frame_age_ms: 0, wall_time_ms: Date.now(), confidence_threshold: 0.5,
    frame_id: empty ? 'sessionA:2' : 'sessionA:1', jpeg: empty ? 'AQ==' : 'AA==',
    detections: empty ? [] : [
      { event_id: 'live-fire', type: 'FIRE', confidence: 0.95, bbox: { x: 0.1, y: 0.2, w: 0.2, h: 0.3 } },
      { event_id: 'live-smoke', type: 'SMOKE', confidence: 0.8, bbox: { x: 0.6, y: 0.1, w: 0.3, h: 0.4 } },
    ] }) })
  await flush()
  loaded(videoOf(page))
  toggleBoxes(page, true)
  await flush()
  loadedAnalyzedFrame(page)
  await flush()
  assert.match(textOf(all(page.tree, node => node.props.class?.includes('det-fire'))[0]), /火焰 95%/)
  assert.match(textOf(all(page.tree, node => node.props.class?.includes('det-smoke'))[0]), /烟雾 80%/)
  empty = true
  await page.fireTimer(250)
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 1, 'boxes belong to the image still displayed')
  loadedAnalyzedFrame(page)
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 0)
  assert.equal(all(page.tree, node => node.props.class?.includes('det-fire') || node.props.class?.includes('det-smoke')).length, 0)
  page.dispose()
})

test('switching cameras ignores an old analyzed image that finishes decoding later', async () => {
  const page = mount({ getLiveDetections: async id => ({
    stream_id: id, analysis_active: true, frame_age_ms: 0, wall_time_ms: Date.now(), confidence_threshold: 0.5,
    frame_id: `session-${id}:1`, jpeg: 'AA==',
    detections: [{ event_id: id, type: 'PET', confidence: 0.9, bbox: { x: 0.2, y: 0.1, w: 0.2, h: 0.6 } }],
  }) })
  await flush()
  toggleBoxes(page, true)
  await flush()
  const oldImage = all(page.tree, node => node.props.class === 'analyzed-jpeg-decoder')[0]
  assert.ok(oldImage)
  selectCamera(page, 'B')
  await flush()
  oldImage.naturalWidth = 640
  oldImage.naturalHeight = 360
  oldImage.props.onLoad({ currentTarget: oldImage })
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 0)
  loadedAnalyzedFrame(page)
  await flush()
  assert.equal(all(page.tree, node => node.props.class === 'det-overlay').length, 1)
  page.dispose()
})

test('live Xiaomi controls use device tokens and keep the next camera state isolated', async () => {
  const commands = []
  const pending = deferred()
  const page = mount({}, { xiaomiPresetsAPI: {
    list: async id => ({
      reason: 'ready', provider: 'xiaomi_miot', revision: 'r'.repeat(64),
      can_goto: true, presets: [{ token: id === 'A' ? '0' : '11', name: id === 'A' ? '客厅入口' : '窗边' }],
    }),
    apply: async (id, body) => {
      commands.push([id, body.command, body.token])
      return pending.promise
    },
  } })
  await flush()
  assert.doesNotMatch(textOf(page.tree), /预置位1/)
  const button = all(page.tree, node => node.type === 'button' && textOf(node).trim() === '客厅入口')[0]
  assert.ok(button, `native preset label appears in live controls (${page.store.activeStreamId}): ${textOf(page.tree)}`)
  button.props.onClick({})
  await flush()
  assert.deepEqual(commands, [['A', 'goto', '0']])
  selectCamera(page, 'B')
  await flush()
  pending.resolve({ reason: 'accepted', calibration_stale: true })
  await flush()
  assert.match(textOf(page.tree), /窗边/)
  assert.doesNotMatch(textOf(page.tree), /客厅入口|转动指令已发送/)
  page.dispose()
})
