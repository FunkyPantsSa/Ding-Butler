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
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }
// Vue's native v-model checks the root's DOM type while updating input values.
globalThis.Document ||= class Document {}
globalThis.ShadowRoot ||= class ShadowRoot {}

function element(type, text = '') {
  return vue.markRaw({ kind: type, type, tagName: type.toUpperCase(), text, props: {}, style: {}, children: [], parent: null, listeners: new Map(),
    querySelector() { return null },
    scrollIntoView() {},
    getRootNode() { return this.parent?.getRootNode() || this },
    addEventListener(name, fn) { const handlers = this.listeners.get(name) || []; handlers.push(fn); this.listeners.set(name, handlers) },
    removeEventListener(name, fn) { this.listeners.set(name, (this.listeners.get(name) || []).filter(handler => handler !== fn)) },
    dispatchEvent(event) { event.target ||= this; event.currentTarget = this; for (const fn of this.listeners.get(event.type) || []) fn(event) },
    get options() { return this.children.filter(child => child.type === 'option') },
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
    if (['value', 'checked', 'multiple', 'type'].includes(key)) node[key] = value
  },
})
const textOf = node => node.kind === '#comment' ? '' : node.text + node.children.map(textOf).join('')
const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]
const button = (tree, label) => all(tree, node => node.kind === 'button' && textOf(node) === label)[0]
const input = (tree, label) => all(tree, node => node.kind === 'input' && node.props['aria-label'] === label)[0]
const panel = tree => all(tree, node => node.kind === 'section' && node.props['aria-label'] === '拼接录像并下载')[0]
const form = tree => all(panel(tree), node => node.kind === 'form')[0]
function click(node) {
  assert.ok(node, 'the rendered button exists')
  assert.equal(Boolean(node.props.disabled), false, 'the rendered button is enabled')
  node.props.onClick({ type: 'click', target: node, currentTarget: node })
}
function mount(apiOverrides = {}, streams = [{ id: 'A', name: '客厅' }, { id: 'B', name: '玄关' }]) {
  const store = vue.reactive({ activeStreamId: 'A', streams, events: [] })
  const requests = { exports: [], playback: [], play: 0 }
  const start = Math.floor(Date.now() / 1000) * 1000 - 5 * 60_000
  const segment = (id, from, to) => ({ segment_id: id, stream_id: 'A', start_wall_ms: start + from, end_wall_ms: start + to, codec: 'h264', media_url: `/${id}.mp4` })
  const recordings = [segment('first', 123, 20_000), segment('second', 20_400, 40_987), segment('isolated', 60_000, 80_000)]
  const alert = { id: 'event-1', stream_id: 'A', occurred_at: start + 12_000, event_type: '检测告警', rule_name: '人员进入危险区', severity: 'medium' }
  const api = {
    getSegments: async (...args) => { requests.playback.push(args); return { segments: recordings } },
    getEvents: async () => ({ events: [alert], has_more: false }),
    exportRecordings: async body => { requests.exports.push(body); return { filename: 'joined.mp4', size_bytes: 100, start_wall_ms: body.start_wall_ms, end_wall_ms: body.end_wall_ms, download_url: 'https://example.invalid/joined.mp4', expires_at: Date.now() + 60_000 } },
    ...apiOverrides,
  }
  const source = readFileSync(new URL('../src/views/PlaybackView.vue', import.meta.url), 'utf8')
  function loadControl(name) {
    const source = readFileSync(new URL(`../src/components/${name}.vue`, import.meta.url), 'utf8')
    const script = compileScript(parse(source).descriptor, { id: name, inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
    const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
    const module = { exports: {} }
    vm.runInNewContext(code, { module, exports: module.exports, console, require(id) {
      if (id === 'vue') return vue
      return requireViewModule(id)
    } })
    return module.exports
  }
  const script = compileScript(parse(source).descriptor, { id: 'playback-export-render', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
  const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, { module, exports: module.exports, console, URL, setTimeout, clearTimeout,
    AbortController, window: { setTimeout, clearTimeout, localStorage: { getItem: () => 'false' } }, require(id) {
      if (id === 'vue') return vue
      if (id === 'vue-router') return { useRoute: () => vue.reactive({ query: {}, fullPath: '/playback' }) }
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === '../components/TimeRangePreset.vue') return loadControl('TimeRangePreset')
      if (id === '../components/CameraPicker.vue') return loadControl('CameraPicker')
      if (id === '../components/PlaybackTimeline.vue') return { default: vue.defineComponent({
        setup(_, { attrs }) { return () => vue.h('div', { id: 'ruler' }, [
          vue.h('button', { onClick: () => attrs.onSeek(start + 12_000) }, '测试起点'),
          vue.h('button', { onClick: () => attrs.onSeek(start + 34_000) }, '测试终点'),
          vue.h('button', { onClick: () => attrs.onSeek(start + 65_000) }, '测试跨间隔终点'),
          vue.h('button', { onClick: () => attrs.onSelectEvent(alert) }, '测试告警标记'),
        ]) },
      }), __esModule: true }
      if (id === '../components/MediaPreview.vue') return { default: vue.defineComponent({
        setup(_, { expose, attrs }) {
          expose({ pause() {}, play() { requests.play++ } })
          return () => vue.h('div', { id: 'media', src: attrs.src, startAt: attrs['start-at'], autoStart: attrs['auto-start'] })
        },
      }), __esModule: true }
      if (id.endsWith('.vue')) return { default: vue.defineComponent({ setup: () => () => null }), __esModule: true }
      return requireViewModule(id)
    },
  })
  const tree = element('root')
  const app = renderer.createApp(module.exports.default)
  app.mount(tree)
  return { tree, requests, start, dispose: () => app.unmount() }
}

test('a playback preset reloads both sources using a second-precision local range', async () => {
  const page = mount()
  try {
    await flush()
    const select = all(page.tree, node => node.kind === 'select' && node.props['aria-label'] === '回放时间')[0]
    assert.equal(String(select.value), '60')
    assert.match(textOf(select.options.find(option => Number(option.props.value) === 60)), /最近 1 小时（默认）/)
    const [, defaultFrom, defaultTo] = page.requests.playback[0]
    assert.equal(defaultTo - defaultFrom, 60 * 60_000)
    select.value = '15'
    select.props.onChange({ type: 'change', target: select, currentTarget: select })
    await flush()
    const [, from, to] = page.requests.playback.at(-1)
    assert.equal(to - from, 15 * 60_000)
    assert.ok(Math.abs(Date.now() - to) < 2_000)
    assert.equal(to % 1000, 0)
    assert.equal(new Date(input(page.tree, '开始时间').value).getTime(), from)
    assert.equal(new Date(input(page.tree, '结束时间').value).getTime(), to)
    assert.equal(String(select.value), '15')
    assert.equal(page.requests.playback.length, 2)
  } finally { page.dispose() }
})

test('opening the export form suggests available footage and preparing a range does not submit', async () => {
  const page = mount()
  try {
    await flush()
    assert.equal(form(page.tree).style.display, 'none')
    click(button(page.tree, '拼接录像'))
    await flush()
    assert.equal(new Date(input(page.tree, '拼接开始时间').value).getTime(), page.start + 60_000)
    assert.equal(new Date(input(page.tree, '拼接结束时间').value).getTime(), page.start + 80_000)
    assert.match(textOf(form(page.tree)), /时长 20 秒/)
    assert.deepEqual(page.requests.exports, [])
  } finally { page.dispose() }
})

test('choosing two timeline points joins adjacent segments and offers the resulting download', async () => {
  const page = mount()
  try {
    await flush()
    click(button(page.tree, '拼接录像'))
    await flush()
    click(button(page.tree, '在时间轴选取'))
    await flush()
    assert.ok(button(page.tree, '生成 MP4').props.disabled)
    assert.match(textOf(form(page.tree)), /点击起点/)
    click(button(page.tree, '测试终点'))
    await flush()
    assert.match(textOf(form(page.tree)), /点击终点/)
    click(button(page.tree, '测试起点'))
    await flush()
    assert.match(textOf(form(page.tree)), /时长 22 秒/)
    assert.deepEqual(page.requests.exports, [])
    await form(page.tree).props.onSubmit({ preventDefault() {} })
    await flush()
    assert.deepEqual(JSON.parse(JSON.stringify(page.requests.exports)), [{ stream_id: 'A', start_wall_ms: page.start + 12_000, end_wall_ms: page.start + 34_000 }])
    const download = all(page.tree, node => node.kind === 'a' && textOf(node) === '下载 MP4')[0]
    assert.equal(download.props.href, 'https://example.invalid/joined.mp4')
    assert.equal(page.requests.playback.length, 1)
  } finally { page.dispose() }
})

test('an export across a known recording gap shows the problem before submitting', async () => {
  const page = mount()
  try {
    await flush()
    click(button(page.tree, '拼接录像'))
    await flush()
    click(button(page.tree, '在时间轴选取'))
    click(button(page.tree, '测试起点'))
    click(button(page.tree, '测试跨间隔终点'))
    await flush()
    assert.match(textOf(form(page.tree)), /缺少连续录像/)
    assert.ok(button(page.tree, '生成 MP4').props.disabled)
    await form(page.tree).props.onSubmit({ preventDefault() {} })
    assert.deepEqual(page.requests.exports, [])
  } finally { page.dispose() }
})

test('switching cameras during export loads the new camera and hides the previous export result', async () => {
  let finishExport
  let submitted
  const pending = new Promise(resolve => { finishExport = resolve })
  const segments = [], events = []
  const page = mount({
    exportRecordings: body => { submitted = body; return pending },
    getSegments: async (camera, from, to, signal) => {
      segments.push({ camera, from, to, signal })
      return { segments: [{
        segment_id: camera, stream_id: camera, codec: 'h264', media_url: `/${camera}.mp4`,
        start_wall_ms: to - (camera === 'B' ? 65_000 : 60_000), end_wall_ms: to - 30_000,
      }] }
    },
    getEvents: async ({ stream_id }) => {
      events.push(stream_id)
      return { events: [{ id: stream_id, stream_id, occurred_at: Date.now(), event_type: `告警 ${stream_id}` }] }
    },
  })
  try {
    await flush()
    click(button(page.tree, '拼接录像'))
    await flush()
    const request = form(page.tree).props.onSubmit({ preventDefault() {} })
    await flush()
    const camera = button(page.tree, '玄关')
    assert.equal(camera.props['aria-pressed'], false)
    assert.equal(submitted.stream_id, 'A')
    click(camera)
    await flush()
    assert.equal(camera.props['aria-pressed'], true)
    assert.deepEqual(segments.map(request => request.camera), ['A', 'B'])
    assert.equal(segments[0].signal.aborted, true)
    assert.equal(segments[0].from, segments[1].from)
    assert.equal(segments[0].to, segments[1].to)
    assert.deepEqual(events, ['A', 'B'])
    const media = all(page.tree, node => node.props.id === 'media')[0]
    assert.equal(media.props.src, '/B.mp4')
    assert.equal(media.props.startAt, 5)
    assert.match(textOf(page.tree), /告警 B/)
    assert.doesNotMatch(textOf(page.tree), /告警 A/)
    finishExport({ filename: 'joined.mp4', size_bytes: 100, download_url: 'https://example.invalid/joined.mp4', expires_at: Date.now() + 60_000 })
    await request
    await flush()
    assert.doesNotMatch(textOf(page.tree), /下载 MP4/)
  } finally { page.dispose() }
})

test('both the alert list and ruler start the recording at the event with autoplay turned off', async () => {
  const page = mount()
  try {
    await flush()
    const row = all(page.tree, node => node.props.class === 'alert-row')[0]
    click(row)
    await flush()
    assert.equal(row.props['aria-pressed'], true)
    const media = all(page.tree, node => node.props.id === 'media')[0]
    assert.equal(media.props.src, '/first.mp4')
    assert.equal(media.props.startAt, 11.877)
    assert.equal(media.props.autoStart, false)
    assert.equal(page.requests.play, 1)
    click(button(page.tree, '测试告警标记'))
    await flush()
    assert.equal(page.requests.play, 2)
  } finally { page.dispose() }
})

test('loading older alerts extends the matching time range without reloading the recording', async () => {
  const pages = []
  const page = mount({
    getEvents: async params => {
      pages.push(params)
      return { has_more: params.page === '1', events: [
        { id: params.page, stream_id: 'A', occurred_at: Date.now() - Number(params.page) * 60_000, event_type: '告警', severity: 'low' },
      ] }
    },
  })
  try {
    await flush()
    click(button(page.tree, '加载更早告警'))
    await flush()
    assert.deepEqual(pages.map(params => params.page), ['1', '2'])
    assert.equal(pages[0].stream_id, 'A')
    assert.equal(pages[1].from, pages[0].from)
    assert.equal(pages[1].to, pages[0].to)
    assert.equal(all(page.tree, node => node.props.class === 'alert-row').length, 2)
    assert.equal(page.requests.playback.length, 1)
    assert.equal(button(page.tree, '加载更早告警'), undefined)
  } finally { page.dispose() }
})
