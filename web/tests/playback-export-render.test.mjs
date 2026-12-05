import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }
// Vue's native v-model checks the root's DOM type while updating input values.
globalThis.Document ||= class Document {}
globalThis.ShadowRoot ||= class ShadowRoot {}

function element(type, text = '') {
  return vue.markRaw({ kind: type, type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null, listeners: new Map(),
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
const rangeMessage = tree => all(panel(tree), node => node.props.class === 'export-range-message')[0]
function fill(node, value) { node.value = value; node.dispatchEvent({ type: 'input' }) }
function click(node) {
  assert.ok(node, 'the rendered button exists')
  assert.equal(Boolean(node.props.disabled), false, 'the rendered button is enabled')
  node.props.onClick({ type: 'click', target: node, currentTarget: node })
}
function mount() {
  const store = vue.reactive({ activeStreamId: 'A', streams: [{ id: 'A', name: '客厅' }, { id: 'B', name: '玄关' }], events: [] })
  const requests = { exports: [], playback: [] }
  const start = new Date('2026-12-04T10:01:00').getTime()
  const segment = { segment_id: 'saved', stream_id: 'A', start_wall_ms: start + 123, end_wall_ms: start + 20_987, codec: 'h264', media_url: '/saved.mp4' }
  const api = {
    getSegments: async (...args) => { requests.playback.push(args); return { segments: [segment] } },
    getEvents: async () => ({ events: [] }),
    exportRecordings: async body => { requests.exports.push(body); return { filename: 'joined.mp4', size_bytes: 100, start_wall_ms: body.start_wall_ms, end_wall_ms: body.end_wall_ms, download_url: 'https://example.invalid/joined.mp4', expires_at: Date.now() + 60_000 } },
  }
  const source = readFileSync(new URL('../src/views/PlaybackView.vue', import.meta.url), 'utf8')
  const presetSource = readFileSync(new URL('../src/components/TimeRangePreset.vue', import.meta.url), 'utf8')
  const presetScript = compileScript(parse(presetSource).descriptor, { id: 'time-range-preset', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
  const presetCode = transformSync(presetScript, { loader: 'ts', format: 'cjs' }).code
  const presetModule = { exports: {} }
  vm.runInNewContext(presetCode, { module: presetModule, exports: presetModule.exports, console, require(id) {
    if (id === 'vue') return vue
    return require(id)
  } })
  const script = compileScript(parse(source).descriptor, { id: 'playback-export-render', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
  const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, { module, exports: module.exports, console, URL, setTimeout, clearTimeout,
    window: { setTimeout, clearTimeout, localStorage: { getItem: () => 'false' } }, require(id) {
      if (id === 'vue') return vue
      if (id === 'vue-router') return { useRoute: () => vue.reactive({ query: {}, fullPath: '/playback' }) }
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === '../components/TimeRangePreset.vue') return presetModule.exports
      if (id.endsWith('.vue')) return { default: vue.defineComponent({ setup: () => () => null }), __esModule: true }
      return require(id)
    },
  })
  const tree = element('root')
  const app = renderer.createApp(module.exports.default)
  app.mount(tree)
  return { tree, store, requests, dispose: () => app.unmount() }
}

test('recent range presets fill playback and export date fields with local timestamps', async () => {
  const page = mount()
  try {
    await flush()
    const playbackRequests = page.requests.playback.length
    const picker = label => all(page.tree, node => node.kind === 'select' && node.props['aria-label'] === label)[0]
    const choose = (label, minutes) => {
      const select = picker(label)
      assert.ok(select, `${label} is rendered`)
      assert.ok(select.options.some(option => option.value === String(minutes)), `${minutes} minute preset is available`)
      select.value = String(minutes)
      select.props.onChange({ type: 'change', target: select, currentTarget: select })
      return select
    }
    const checkRange = (from, to, minutes) => {
      const start = new Date(from).getTime(), end = new Date(to).getTime()
      assert.equal(end - start, minutes * 60_000)
      assert.ok(Math.abs(Date.now() - end) < 2_000, 'the selected range ends at the current local time')
      assert.equal(new Date(end).getMilliseconds(), 0)
    }

    const playbackPicker = choose('回放快捷时间范围', 60)
    await flush()
    const playback = page.requests.playback.at(-1)
    const playbackFrom = input(page.tree, '开始时间').value
    const playbackTo = input(page.tree, '结束时间').value
    checkRange(playbackFrom, playbackTo, 60)
    assert.equal(playback[1], new Date(playbackFrom).getTime())
    assert.equal(playback[2], new Date(playbackTo).getTime())
    assert.ok(page.requests.playback.length > playbackRequests, 'choosing a playback preset reloads recordings')
    assert.equal(playbackPicker.value, '', 'the picker returns to its neutral prompt after selection')

    const exportPicker = choose('拼接快捷时间范围', 15)
    await flush()
    checkRange(input(page.tree, '拼接开始时间').value, input(page.tree, '拼接结束时间').value, 15)
    assert.equal(exportPicker.value, '', 'the export picker returns to its neutral prompt after selection')
    assert.equal(page.requests.exports.length, 0, 'choosing an export range never starts an export')
  } finally { page.dispose() }
})

test('the rendered playback-range shortcut copies filter inputs without exporting or reloading playback', async () => {
  const page = mount()
  try {
    await flush()
    const originalRequests = page.requests.playback.length
    fill(input(page.tree, '开始时间'), '2026-12-04T10:00:00')
    fill(input(page.tree, '结束时间'), '2026-12-04T10:05:00')
    fill(input(page.tree, '拼接开始时间'), '2026-12-04T09:00:00')
    fill(input(page.tree, '拼接结束时间'), '2026-12-04T09:05:00')
    await flush()
    click(button(page.tree, '使用回放筛选时间'))
    await flush()
    assert.equal(input(page.tree, '拼接开始时间').value, '2026-12-04T10:00:00')
    assert.equal(input(page.tree, '拼接结束时间').value, '2026-12-04T10:05:00')
    assert.match(textOf(rangeMessage(page.tree)), /已填入回放筛选时间.*10:00:00.*10:05:00/)
    assert.match(textOf(rangeMessage(page.tree)), /点击「拼接并保存到 RustFS」/)
    assert.equal(page.requests.exports.length, 0)
    assert.equal(page.requests.playback.length, originalRequests)
  } finally { page.dispose() }
})


test('clicking the already-selected playback range shows a live confirmation while initialization stays quiet', async () => {
  const page = mount()
  try {
    await flush()
    assert.equal(rangeMessage(page.tree), undefined, 'automatic initialization must not look like a user action')
    const initial = [input(page.tree, '拼接开始时间').value, input(page.tree, '拼接结束时间').value]
    for (let clickCount = 0; clickCount < 2; clickCount++) {
      click(button(page.tree, '使用回放筛选时间'))
      await flush()
      const message = rangeMessage(page.tree)
      assert.ok(message, 'a same-value click must produce visible feedback')
      assert.equal(message.props.role, 'status')
      assert.equal(message.props['aria-live'], 'polite')
      assert.match(textOf(message), /当前拼接时间已与回放筛选一致/)
      assert.match(textOf(message), /点击「拼接并保存到 RustFS」开始拼接/)
      assert.deepEqual([input(page.tree, '拼接开始时间').value, input(page.tree, '拼接结束时间').value], initial)
    }
    assert.equal(page.requests.exports.length, 0, 'a fill shortcut never starts an export')
    assert.equal(page.requests.playback.length, 1, 'a fill shortcut does not query recordings again')
  } finally { page.dispose() }
})

test('changing native input or camera controls clears stale range confirmations', async () => {
  const page = mount()
  try {
    await flush()
    for (const label of ['拼接开始时间', '拼接结束时间', '开始时间', '结束时间']) {
      click(button(page.tree, '使用回放筛选时间'))
      await flush()
      assert.ok(rangeMessage(page.tree))
      const field = input(page.tree, label)
      const previous = new Date(field.value).getTime()
      const next = new Date(previous - 1000)
      const pad = value => String(value).padStart(2, '0')
      fill(field, `${next.getFullYear()}-${pad(next.getMonth() + 1)}-${pad(next.getDate())}T${pad(next.getHours())}:${pad(next.getMinutes())}:${pad(next.getSeconds())}`)
      await flush()
      assert.equal(rangeMessage(page.tree), undefined, `${label} must invalidate the old confirmation`)
    }
    click(button(page.tree, '使用回放筛选时间'))
    await flush()
    const camera = all(page.tree, node => node.kind === 'select' && node.props['aria-label'] === '摄像头')[0]
    camera.options.forEach(option => { option.selected = option.value === 'B' })
    camera.dispatchEvent({ type: 'change' })
    await flush()
    assert.equal(rangeMessage(page.tree), undefined)
    assert.match(textOf(panel(page.tree)), /摄像头：玄关/)
    assert.equal(page.requests.exports.length, 0)
  } finally { page.dispose() }
})

test('the rendered current-segment shortcut fills covered times and reports what to do next', async () => {
  const page = mount()
  try {
    await flush()
    click(button(page.tree, '使用当前录像段'))
    await flush()
    assert.equal(input(page.tree, '拼接开始时间').value, '2026-12-04T10:01:01')
    assert.equal(input(page.tree, '拼接结束时间').value, '2026-12-04T10:01:20')
    assert.match(textOf(rangeMessage(page.tree)), /已填入当前录像段时间.*10:01:01.*10:01:20/)
    assert.match(textOf(rangeMessage(page.tree)), /点击「拼接并保存到 RustFS」/)
    assert.equal(page.requests.exports.length, 0)
    assert.equal(page.requests.playback.length, 1)
  } finally { page.dispose() }
})
