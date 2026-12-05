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
const root = new URL('../src/', import.meta.url)
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }

function element(type, text = '') {
  let selected = -1
  let time = 0
  return vue.markRaw({
    type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null,
    style: {}, listeners: new Map(), mediaCalls: [], frameCallbacks: new Map(), cancelledFrames: [],
    clientWidth: 960, clientHeight: 540, readyState: 0, duration: 10, videoWidth: 1920, videoHeight: 1080,
    paused: true, ended: false, muted: false, volume: 1, playbackRate: 1, networkState: 0, seeking: false,
    get currentTime() { return time },
    set currentTime(value) { if (time !== value) this.seeking = true; time = value },
    src: '', buffered: { length: 0 },
    get currentSrc() { return this.src },
    get selectedIndex() { return selected },
    set selectedIndex(value) { selected = value },
    addEventListener(name, fn) { const handlers = this.listeners.get(name) || []; handlers.push(fn); this.listeners.set(name, handlers) },
    removeEventListener(name, fn) { this.listeners.set(name, (this.listeners.get(name) || []).filter(handler => handler !== fn)) },
    dispatchEvent(event) { event.target ||= this; event.currentTarget = this; for (const fn of this.listeners.get(event.type) || []) fn(event) },
    pause() { this.mediaCalls.push('pause'); this.paused = true },
    play() { this.mediaCalls.push('play'); this.paused = false; return Promise.resolve() },
    load() { this.mediaCalls.push('load') },
    removeAttribute(name) { this.mediaCalls.push(`remove:${name}`); delete this.props[name]; if (name === 'src') this.src = '' },
    requestVideoFrameCallback(callback) { const id = this.frameCallbacks.size + 1; this.frameCallbacks.set(id, callback); return id },
    cancelVideoFrameCallback(id) { this.cancelledFrames.push(id); this.frameCallbacks.delete(id) },
  })
}

const renderer = vue.createRenderer({
  createElement: element,
  createText: text => element('#text', text),
  createComment: text => element('#comment', text),
  setText(node, text) { node.text = text },
  setComment(node, text) { node.text = text },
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
    if (key === 'src') node.src = value || ''
    else if (key === 'class') node.className = value
    else if (key === 'style' && value && typeof value === 'object') Object.assign(node.style, value)
    else if (['muted', 'volume', 'playbackRate', 'controls', 'autoplay', 'playsinline', 'preload'].includes(key)) node[key] = value
  },
})

const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]
const videos = page => all(page.tree, node => node.type === 'video')
const bySrc = (page, src) => videos(page).find(node => node.src === src)
const classText = node => `${node.props.class || ''} ${node.className || ''}`
const visible = node => classText(node).split(/\s+/).includes('is-visible')

function mount(props = {}, documentState = { fullscreenEnabled: false }) {
  const state = vue.reactive({ src: '/one.mp4', nextSrc: '/two.mp4', isClip: true, mimeType: 'video/mp4', startAt: 0, playRequest: 0, ...props })
  const file = fileURLToPath(new URL('components/MediaPreview.vue', root))
  const source = compileScript(parse(readFileSync(file, 'utf8')).descriptor, {
    id: 'media-preview-render-test', inlineTemplate: true,
    templateOptions: { compilerOptions: { hoistStatic: false } },
  }).content
  const module = { exports: {} }
  const animationFrames = new Map()
  let nextAnimationFrame = 0
  const frameAPI = {
    requestAnimationFrame(callback) { const id = ++nextAnimationFrame; animationFrames.set(id, callback); return id },
    cancelAnimationFrame(id) { animationFrames.delete(id) },
  }
  const context = vm.createContext({ console, AbortController, window: frameAPI, document: documentState, setTimeout, clearTimeout, ...frameAPI })
  const code = transformSync(source, { loader: 'ts', format: 'cjs' }).code
  vm.runInContext(`(function(require, module, exports) { ${code}\n})`, context)(id => {
    if (id === 'vue') return vue
    if (id === './DetectionOverlay.vue') return { default: vue.defineComponent({ setup: () => () => null }) }
    return require(id)
  }, module, module.exports)

  const events = { ended: [], timeupdate: [], error: [] }
  const app = renderer.createApp({ setup: () => () => vue.h(module.exports.default, {
    ...state,
    onEnded: (...args) => events.ended.push(args),
    onTimeupdate: (...args) => events.timeupdate.push(args),
    onError: (...args) => events.error.push(args),
  }) })
  const tree = element('root')
  app.mount(tree)
  return {
    state, tree, events, dispose: () => app.unmount(),
    async paint() {
      for (let pass = 0; animationFrames.size && pass < 4; pass++) {
        const callbacks = [...animationFrames.values()]
        animationFrames.clear()
        callbacks.forEach(callback => callback(0))
        await flush()
      }
    },
  }
}

function fire(video, name) {
  const key = `on${name}`
  const handler = video.props[key]
  assert.equal(typeof handler, 'function', `${video.src} has a ${name} handler`)
  handler({ target: video, currentTarget: video })
}

async function decodeFirstFrame(video) {
  video.readyState = 2
  fire(video, 'Loadedmetadata')
  fire(video, 'Loadeddata')
  fire(video, 'Canplay')
  fire(video, 'Playing')
  await flush()
  const [id, callback] = [...video.frameCallbacks.entries()].at(-1) || []
  assert.equal(typeof callback, 'function', `${video.src} waits for a decoded video frame`)
  video.frameCallbacks.delete(id)
  callback(0, { presentedFrames: 1 })
  await flush()
}

test('the media canvas reserves space before decoding and follows the loaded source aspect ratio', async () => {
  const page = mount({ autoStart: false })
  try {
    await flush()
    const canvas = all(page.tree, node => classText(node).split(/\s+/).includes('media-canvas'))[0]
    assert.equal(canvas.style.aspectRatio, '16 / 9', 'a pending first frame must not collapse the player')
    const first = bySrc(page, '/one.mp4')
    first.videoWidth = 720
    first.videoHeight = 1280
    first.readyState = 1
    fire(first, 'Loadedmetadata')
    await flush()
    assert.equal(canvas.style.aspectRatio, '720 / 1280', 'portrait media retains its own aspect ratio')
  } finally { page.dispose() }
})

test('the next segment stays paused and a warmed video element is promoted without reloading', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)
  const second = bySrc(page, '/two.mp4')
  assert.ok(first && second, 'the current and next segments have separate video elements')
  assert.equal(second.paused, true, 'preloading does not start playback')
  assert.equal(second.mediaCalls.includes('play'), false)
  assert.equal(visible(first), true)
  second.readyState = 2
  fire(second, 'Loadedmetadata')
  fire(second, 'Loadeddata')
  assert.equal(second.mediaCalls.includes('play'), false, 'buffered metadata does not play the standby source')

  page.state.src = '/two.mp4'
  page.state.nextSrc = '/three.mp4'
  await flush()
  assert.equal(bySrc(page, '/two.mp4'), second, 'the already buffered DOM video becomes active')
  assert.equal(visible(first), true, 'the old frame stays visible while the next segment starts')
  assert.equal(visible(second), false, 'the new segment remains hidden until it has a decoded frame')
  assert.equal(second.mediaCalls.includes('load'), false, 'promotion does not reset the preloaded media element')
  assert.equal(second.mediaCalls.includes('play'), true, 'the promoted video begins playback')

  await decodeFirstFrame(second)
  assert.equal(visible(second), true)
  assert.equal(visible(first), false)
  const third = bySrc(page, '/three.mp4')
  assert.ok(third, 'the standby slot now buffers the third segment')
  assert.equal(videos(page).length, 2, 'only two media elements are retained')
  assert.equal(third.paused, true)
  page.dispose()
})

test('three segment rotations ignore late events from the recycled source', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)

  page.state.src = '/two.mp4'
  page.state.nextSrc = '/three.mp4'
  await flush()
  const second = bySrc(page, '/two.mp4')
  await decodeFirstFrame(second)
  const third = bySrc(page, '/three.mp4')
  assert.ok(third)
  assert.equal(visible(second), true)

  const counts = Object.fromEntries(Object.entries(page.events).map(([key, values]) => [key, values.length]))
  fire(first, 'Timeupdate')
  fire(first, 'Error')
  fire(first, 'Ended')
  await flush()
  assert.deepEqual(Object.fromEntries(Object.entries(page.events).map(([key, values]) => [key, values.length])), counts,
    'events from a removed source cannot advance playback, move the timeline, or report an error')
  assert.equal(visible(second), true, 'stale errors cannot blank the current frame')

  page.state.src = '/three.mp4'
  page.state.nextSrc = undefined
  await flush()
  assert.equal(bySrc(page, '/three.mp4'), third)
  assert.equal(visible(second), true)
  await decodeFirstFrame(third)
  assert.equal(visible(third), true)
  assert.equal(visible(second), false)
  page.dispose()
})

test('a manual seek reveals the target only after seek completion and preserves playback settings', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)
  const second = bySrc(page, '/two.mp4')
  second.readyState = 2
  first.muted = true
  first.volume = 0.35
  first.playbackRate = 1.5

  page.state.src = '/two.mp4'
  page.state.nextSrc = undefined
  page.state.startAt = 4
  page.state.playRequest++
  await flush()
  assert.equal(visible(first), true)
  assert.equal(visible(second), false)
  assert.equal(second.currentTime, 4, 'seek completes at the requested point before the new frame is shown')
  assert.equal(second.muted, true)
  assert.equal(second.volume, 0.35)
  assert.equal(second.playbackRate, 1.5)
  fire(second, 'Loadeddata')
  fire(second, 'Canplay')
  await flush()
  assert.equal(second.frameCallbacks.size, 0, 'a stale pre-seek frame cannot reveal the requested target')
  second.seeking = false
  fire(second, 'Seeked')
  await flush()
  const pending = [...second.frameCallbacks.entries()].at(-1)
  assert.ok(pending, 'the seeked target waits for its own decoded frame')
  second.frameCallbacks.delete(pending[0])
  pending[1](0, { presentedFrames: 1 })
  await flush()
  assert.equal(visible(second), true)
  assert.equal(visible(first), false)
  page.dispose()
})

test('unmount pauses both media elements and cancels pending frame callbacks', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)
  const second = bySrc(page, '/two.mp4')
  second.readyState = 2
  page.state.src = '/two.mp4'
  await flush()
  assert.ok(second.frameCallbacks.size > 0, 'the incoming video has a pending frame callback')
  page.dispose()
  assert.equal(first.paused, true)
  assert.equal(second.paused, true)
  assert.ok(second.cancelledFrames.length > 0, 'unmount cancels the pending frame callback')
})

test('autoStart=false decodes and reveals the selected frame without starting playback', async () => {
  const page = mount({ autoStart: false, nextSrc: undefined })
  await flush()
  const player = bySrc(page, '/one.mp4')
  assert.ok(player)
  assert.equal(player.controls, true, 'manual playback remains available in native controls')

  player.readyState = 2
  fire(player, 'Loadedmetadata')
  fire(player, 'Loadeddata')
  fire(player, 'Canplay')
  await flush()
  assert.equal(player.frameCallbacks.size, 0, 'a paused player does not wait for a video frame callback that may never arrive')
  assert.equal(visible(player), true, 'the first slot remains available to native controls')
  await page.paint()
  await flush()
  assert.equal(visible(player), true)
  assert.equal(player.mediaCalls.includes('play'), false)

  await player.play()
  assert.equal(player.mediaCalls.includes('play'), true, 'native play can start the paused video')
  page.dispose()
})

test('a blocked autoplay reveals the decoded frame and offers an explicit resume button', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)
  const second = bySrc(page, '/two.mp4')
  second.readyState = 2
  second.play = function () { this.mediaCalls.push('play'); return Promise.reject({ name: 'NotAllowedError' }) }
  page.state.src = '/two.mp4'
  page.state.nextSrc = undefined
  await flush()
  assert.equal(visible(first), true)
  assert.equal(second.frameCallbacks.size, 0, 'blocked playback cancels the pending video frame callback')
  await page.paint()
  assert.equal(visible(second), true)
  const resume = all(page.tree, node => node.type === 'button' && classText(node).includes('resume-btn'))[0]
  assert.ok(resume, 'the user can resume after browser autoplay policy blocks playback')
  second.play = function () { this.mediaCalls.push('play'); this.paused = false; return Promise.resolve() }
  resume.props.onClick({ currentTarget: resume, target: resume })
  await flush()
  assert.equal(all(page.tree, node => node.type === 'button' && classText(node).includes('resume-btn')).length, 0)
  page.dispose()
})

test('browsers without video frame callbacks keep the preceding frame through two animation frames', async () => {
  const page = mount()
  await flush()
  const first = bySrc(page, '/one.mp4')
  await decodeFirstFrame(first)
  const second = bySrc(page, '/two.mp4')
  second.requestVideoFrameCallback = undefined
  second.cancelVideoFrameCallback = undefined
  second.readyState = 2
  page.state.src = '/two.mp4'
  page.state.nextSrc = undefined
  await flush()
  assert.equal(visible(first), true)
  assert.equal(visible(second), false)
  await page.paint()
  assert.equal(visible(second), true)
  assert.equal(visible(first), false)
  page.dispose()
})

test('seamless playback keeps native overlays disabled before, during and after segment promotion', async () => {
  const page = mount({ seamless: true })
  try {
    await flush()
    const first = bySrc(page, '/one.mp4')
    await decodeFirstFrame(first)
    const second = bySrc(page, '/two.mp4')
    second.readyState = 2
    for (const player of videos(page)) assert.equal(player.controls, false)
    page.state.src = '/two.mp4'
    page.state.nextSrc = '/three.mp4'
    await flush()
    assert.equal(visible(first), true, 'the previous frame covers the switch')
    for (const player of videos(page)) assert.equal(player.controls, false, 'neither slot can show a native play overlay')
    await decodeFirstFrame(second)
    for (const player of videos(page)) assert.equal(player.controls, false)
    const pause = all(page.tree, node => node.type === 'button' && node.props['aria-label'] === '暂停录像')[0]
    assert.ok(pause, 'the persistent toolbar still provides playback controls')
    pause.props.onClick()
    await flush()
    assert.equal(second.paused, true)
    assert.ok(all(page.tree, node => node.type === 'button' && node.props['aria-label'] === '播放录像')[0])
  } finally { page.dispose() }
})

test('a manually started seamless session continues into the next segment with autoplay preference off', async () => {
  const page = mount({ seamless: true, autoStart: false })
  try {
    await flush()
    const first = bySrc(page, '/one.mp4')
    first.readyState = 2
    fire(first, 'Loadedmetadata')
    fire(first, 'Loadeddata')
    await page.paint()
    const start = all(page.tree, node => node.type === 'button' && node.props['aria-label'] === '播放录像')[0]
    start.props.onClick()
    await flush()
    assert.equal(first.paused, false)
    first.ended = true
    first.paused = true
    fire(first, 'Ended')
    const second = bySrc(page, '/two.mp4')
    second.readyState = 2
    page.state.src = '/two.mp4'
    page.state.nextSrc = undefined
    await flush()
    assert.equal(second.mediaCalls.includes('play'), true)
    for (const player of videos(page)) assert.equal(player.controls, false)
  } finally { page.dispose() }
})

test('fullscreen includes the persistent toolbar and reports browser refusal without losing playback', async () => {
  const documentState = { fullscreenEnabled: true, fullscreenElement: null, async exitFullscreen() { this.fullscreenElement = null } }
  const page = mount({ seamless: true, detectionStreamId: 'cam1' }, documentState)
  try {
    await flush()
    const container = all(page.tree, node => classText(node).split(/\s+/).includes('media-preview'))[0]
    assert.ok(all(container, node => classText(node).includes('player-controls')).length)
    const fullscreen = all(page.tree, node => node.type === 'button' && classText(node).includes('fullscreen-btn'))[0]
    container.requestFullscreen = async () => { documentState.fullscreenElement = container }
    await fullscreen.props.onClick()
    await flush()
    assert.equal(documentState.fullscreenElement, container, 'the full player, including controls, enters fullscreen')
    await fullscreen.props.onClick()
    await flush()
    assert.equal(documentState.fullscreenElement, null)
    container.requestFullscreen = async () => { throw new Error('not granted') }
    await fullscreen.props.onClick()
    await flush()
    assert.ok(all(page.tree, node => node.props.role === 'status' && node.text.includes('浏览器暂未允许全屏')).length)
  } finally { page.dispose() }
})
