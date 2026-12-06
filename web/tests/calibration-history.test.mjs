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
const previewProps = { canRestore: true, zoneLabel: key => key === 'entry_zones' ? '大门' : key, zoneColor: () => '#38bdf8' }
const deferred = () => {
  let resolve
  const promise = new Promise((done) => { resolve = done })
  return { promise, resolve }
}

function historyComponent(api, hooks, inlineTemplate = false) {
  const source = readFileSync(`${root}src/components/CalibrationHistory.vue`, 'utf8')
  const script = compileScript(parse(source).descriptor, { id: 'calibration-history', inlineTemplate }).content
  const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, {
    module,
    exports: module.exports,
    console,
    URL,
    AbortController,
    require(id) {
      if (id === 'vue') return hooks ? { ...vue, onUnmounted: callback => hooks.unmounted.push(callback) } : vue
      if (id === '../api/client') return { api }
      return require(id)
    },
  })
  return module.exports.default
}

function createHistory(api, streamId = 'cam-a') {
  const hooks = { unmounted: [] }
  const props = vue.reactive({ ...previewProps, streamId, refreshKey: 0 })
  const events = []
  const state = historyComponent(api, hooks).setup(props, { expose() {}, emit: (...event) => events.push(event) })
  return { state, hooks, props, events }
}

function element(type, text = '') { return { type, text, props: {}, style: {}, children: [], parent: null } }
const renderer = vue.createRenderer({
  createElement: element, createText: text => element('#text', text), createComment: text => element('#comment', text),
  setText(node, text) { node.text = text }, setElementText(node, text) { node.text = text; node.children = [] },
  insert(node, parent, anchor = null) {
    if (node.parent) node.parent.children.splice(node.parent.children.indexOf(node), 1)
    const index = anchor ? parent.children.indexOf(anchor) : -1
    if (index < 0) parent.children.push(node); else parent.children.splice(index, 0, node)
    node.parent = parent
  },
  remove(node) { node.parent?.children.splice(node.parent.children.indexOf(node), 1); node.parent = null },
  parentNode: node => node.parent,
  nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1] || null,
  patchProp(node, key, _previous, value) { node.props[key] = value },
})
const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]
const textOf = node => node.type === '#comment' ? '' : node.text + node.children.map(textOf).join('')

test('calibration history displays each saved version from newest to oldest', async () => {
  const versions = [
    { id: 1, version: 1, preset_id: 0, resolution_w: 640, resolution_h: 360, created_at: 1000, snapshot_url: null, polygons: { rest_zones: [{ name: '沙发', points: [[0, 0], [1, 0], [1, 1]] }] } },
    { id: 2, version: 2, preset_id: 4, resolution_w: 1920, resolution_h: 1080, created_at: 2000, snapshot_url: '/v2.jpg', polygons: { entry_zones: [{ name: '大门', points: [[0, 0], [1, 0], [1, 1]] }] } },
  ]
  const { state } = createHistory({ getStreamCalibrations: async id => {
    assert.equal(id, 'cam-a')
    return { items: versions }
  } })
  await new Promise(setImmediate)
  assert.deepEqual(Array.from(state.items.value, item => item.version), [2, 1])
  assert.equal(state.selected.value.version, 2)
  assert.equal(state.points([[0, 0], [1, 1]]), '0,0 1,1')
  const view = readFileSync(`${root}src/views/CalibrationView.vue`, 'utf8')
  assert.match(view, /<CalibrationHistory :stream-id="streamId" :refresh-key="historyRevision"/)
})

test('camera changes and unmounts discard late calibration history replies', async () => {
  const first = deferred()
  const second = deferred()
  const third = deferred()
  const calls = []
  const signals = []
  const { state, hooks, props } = createHistory({ getStreamCalibrations(id, signal) {
    calls.push(id)
    signals.push(signal)
    return id === 'cam-a' ? first.promise : id === 'cam-b' ? second.promise : third.promise
  } })
  props.streamId = 'cam-b'
  await new Promise(setImmediate)
  assert.deepEqual(calls, ['cam-a', 'cam-b'])
  assert.equal(signals[0].aborted, true)
  second.resolve({ items: [{ id: 2, version: 2 }] })
  await new Promise(setImmediate)
  first.resolve({ items: [{ id: 1, version: 1 }] })
  await new Promise(setImmediate)
  assert.deepEqual(Array.from(state.items.value, item => item.version), [2])
  props.streamId = 'cam-c'
  await new Promise(setImmediate)
  hooks.unmounted[0]()
  assert.equal(signals[2].aborted, true)
  third.resolve({ items: [{ id: 3, version: 3 }] })
  await new Promise(setImmediate)
  assert.equal(state.items.value.length, 0)
  assert.deepEqual(calls, ['cam-a', 'cam-b', 'cam-c'])
})

test('history failures render an error state and can be retried', async () => {
  let calls = 0
  const { state } = createHistory({ async getStreamCalibrations() {
    calls++
    if (calls === 1) throw new Error('offline')
    return { items: [] }
  } })
  await new Promise(setImmediate)
  assert.match(state.error.value, /加载标定历史失败/)
  await state.load()
  assert.equal(state.error.value, '')
  assert.equal(state.items.value.length, 0)
  assert.equal(calls, 2)
})

test('history avoids requests when no camera is selected', async () => {
  let calls = 0
  const { state } = createHistory({ async getStreamCalibrations() { calls++; return { items: [] } } }, '')
  await new Promise(setImmediate)
  await state.load()
  assert.equal(calls, 0)
  assert.equal(state.loading.value, false)
  assert.equal(state.items.value.length, 0)
})

test('saving a new calibration reloads history without changing the selected camera', async () => {
  let version = 1
  const calls = []
  const { state, props } = createHistory({ async getStreamCalibrations(id) {
    calls.push(id)
    return { items: [{ id: version, version }] }
  } })
  await new Promise(setImmediate)
  version = 2
  props.refreshKey++
  await new Promise(setImmediate)
  assert.deepEqual(calls, ['cam-a', 'cam-a'])
  assert.deepEqual(Array.from(state.items.value, item => item.version), [2])
})

test('history previews saved zones and exposes actions only for older versions', async () => {
  const tree = element('root')
  const app = renderer.createApp(historyComponent({ getStreamCalibrations: async () => ({ items: [
    { id: 2, version: 2, preset_id: 4, resolution_w: 1920, resolution_h: 1080, created_at: 2000, snapshot_url: '/api/media/saved', polygons: { entry_zones: [{ name: '大门右侧', points: [[0, 0], [1, 0], [1, 1]] }] } },
    { id: 1, version: 1, preset_id: 0, resolution_w: 640, resolution_h: 360, created_at: 1000, snapshot_url: null, polygons: {} },
  ] }) }, null, true), { streamId: 'cam-a', ...previewProps })
  app.mount(tree)
  await new Promise(setImmediate)
  await vue.nextTick()
  assert.match(textOf(tree), /标定版本历史/)
  assert.match(textOf(tree), /版本 v2.*预置位 #4.*1920 × 1080.*大门右侧/)
  assert.match(textOf(tree), /当前配置/)
  assert.deepEqual(all(tree, node => node.type === 'img').map(node => node.props.src), ['/api/media/saved'])
  assert.deepEqual(all(tree, node => node.type === 'polygon').map(node => node.props.points), ['0,0 1,0 1,1'])
  const button = label => all(tree, node => node.type === 'button' && textOf(node).includes(label))[0]
  assert.equal(button('删除版本'), undefined)
  button('v1').props.onClick()
  await vue.nextTick()
  assert.match(textOf(tree), /此版本没有保存底图/)
  assert.ok(button('使用此版本'))
  button('与当前对比').props.onClick()
  await vue.nextTick()
  assert.match(textOf(tree), /历史版本 v1.*当前配置 v2/)
  assert.equal(all(tree, node => node.type === 'figure').length, 2)
  app.unmount()
})

test('cleanup uses the previewed cutoff with gaps and delete requires confirmation', async () => {
  let versions = [12, 10, 7, 3, 1].map(version => ({ version }))
  const calls = []
  const { state } = createHistory({
    getStreamCalibrations: async () => ({ items: versions }),
    async deleteCalibrationVersion(id, version) {
      calls.push([id, version])
      versions = versions.filter(item => item.version !== version)
    },
    async cleanupCalibrationVersions(id, cutoff) {
      calls.push([id, cutoff])
      versions = versions.filter(item => item.version >= cutoff)
      return { deleted_count: 1 }
    },
  })
  await new Promise(setImmediate)
  state.openConfirmation('delete', {}, state.current.value)
  assert.equal(state.confirmation.value, null)
  state.openConfirmation('delete', {}, versions[3])
  assert.deepEqual(calls, [])
  await state.confirmAction()
  assert.deepEqual(calls, [['cam-a', 3]])
  state.openConfirmation('cleanup', {})
  assert.equal(state.keepCount.value, 3)
  assert.deepEqual(Array.from(state.cleanupItems.value, item => item.version), [1])
  await state.confirmAction()
  assert.deepEqual(calls, [['cam-a', 3], ['cam-a', 7]])
  assert.deepEqual(Array.from(state.items.value, item => item.version), [12, 10, 7])
})
