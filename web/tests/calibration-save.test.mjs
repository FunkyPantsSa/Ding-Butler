import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const source = readFileSync(new URL('../src/views/CalibrationView.vue', import.meta.url), 'utf8')
const plain = value => JSON.parse(JSON.stringify(value))
const deferred = () => {
  let resolve
  const promise = new Promise(done => { resolve = done })
  return { promise, resolve }
}
const flush = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve()
  await vue.nextTick()
}
const calibration = version => ({ version, preset_id: 2, stale: true, snapshot_url: `/v${version}.jpg`, polygons: {} })
const savedItems = (version, extra = {}) => ({ items: [{ stream_id: 'A', stale: true, calibration: calibration(version), ...extra }] })

function page(apiOverrides = {}, storeOverrides = {}, inlineTemplate = false) {
  const calls = { saves: [], histories: [], streamLoads: 0, listLoads: 0 }
  const hooks = { mounted: [], unmounted: [] }
  const timers = []
  const store = vue.reactive({
    activeStreamId: 'A', streams: [{ id: 'A', name: '客厅' }, { id: 'B', name: '玄关' }],
    loadStreams: async () => { calls.streamLoads++ },
    ...storeOverrides,
  })
  const api = {
    getZoneTypes: async () => ({ types: [] }),
    getCalibration: async () => calibration(3),
    getCalibrations: async () => { calls.listLoads++; return savedItems(4) },
    putCalibration: async (id, body) => { calls.saves.push({ id, body: plain(body) }); return { version: 4, configuration_saved: true, retry_pending: false, stale: false } },
    ...apiOverrides,
  }
  const history = vue.defineComponent({
    props: ['streamId', 'refreshKey'],
    setup(props) {
      vue.watch(() => [props.streamId, props.refreshKey], value => calls.histories.push([...value]), { immediate: true })
      return () => vue.h('div', { 'data-history-version': props.refreshKey }, '标定版本历史')
    },
  })
  const script = compileScript(parse(source).descriptor, { id: 'calibration-save', inlineTemplate, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
  const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, {
    module, exports: module.exports, console, URL, AbortController,
    setTimeout: callback => { timers.push(callback); return timers.length },
    window: { localStorage: { getItem: () => null } },
    require(id) {
      if (id === 'vue') return inlineTemplate ? vue : {
        ...vue,
        onMounted: callback => hooks.mounted.push(callback),
        onUnmounted: callback => hooks.unmounted.push(callback),
      }
      if (id === 'vue-router') return { useRoute: () => ({ query: {} }) }
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === '../components/CalibrationHistory.vue') return { default: history, __esModule: true }
      return require(id)
    },
  }, { filename: 'CalibrationView.vue' })
  const component = module.exports.default
  if (inlineTemplate) return { component, calls, timers }
  const state = component.setup({}, { expose() {} })
  return { state, calls, timers, mount: () => hooks.mounted[0](), dispose: () => hooks.unmounted.forEach(callback => callback()) }
}

globalThis.Document ||= class Document {}
globalThis.ShadowRoot ||= class ShadowRoot {}

function element(type, text = '') {
  return vue.markRaw({ type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null, listeners: new Map(),
    getRootNode() { return this.parent?.getRootNode() || this },
    addEventListener(name, callback) { const handlers = this.listeners.get(name) || []; handlers.push(callback); this.listeners.set(name, handlers) },
    removeEventListener(name, callback) { this.listeners.set(name, (this.listeners.get(name) || []).filter(handler => handler !== callback)) },
    get options() { return this.children.filter(child => child.type === 'option') },
  })
}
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
  patchProp(node, key, _previous, value) {
    node.props[key] = value
    if (['value', 'checked', 'multiple', 'type'].includes(key)) node[key] = value
  },
})
const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]
const textOf = node => node.type === '#comment' ? '' : node.text + node.children.map(textOf).join('')

const pendingResponse = { version: 4, configuration_saved: true, retry_pending: true, stale: true }
const pendingError = () => Object.assign(new Error('HTTP 502: analyzer offline'), {
  status: 502, configurationSaved: true, retryPending: true, stale: true, version: 4,
})

for (const [name, putCalibration] of [
  ['200 pending', async () => pendingResponse],
  ['502 saved-pending', async () => { throw pendingError() }],
]) {
  test(`${name} records the saved version and history while keeping a persistent automatic-retry notice`, async () => {
    const loaded = page({ putCalibration })
    try {
      await loaded.mount()
      const previousListLoads = loaded.calls.listLoads
      await loaded.state.save()
      assert.equal(loaded.state.calVersion.value, 4)
      assert.equal(loaded.state.historyRevision.value, 1)
      assert.equal(loaded.state.stale.value, true)
      assert.equal(loaded.state.retryPending.value, true)
      assert.equal(loaded.state.curVersion('A'), 4)
      assert.ok(loaded.calls.listLoads > previousListLoads)
      assert.equal(loaded.state.loadError.value, '')
      assert.match(loaded.state.savedMsg.value, /已保存.*v4/)
      assert.match(loaded.state.savedMsg.value, /尚未生效.*自动重试.*无需再次保存/)
      assert.doesNotMatch(loaded.state.savedMsg.value, /已发布/)
      for (const timer of loaded.timers) timer()
      assert.match(loaded.state.savedMsg.value, /自动重试/)
      assert.equal(loaded.state.saving.value, false)
    } finally { loaded.dispose() }
  })

  test(`${name} renders pending status without asking the user to recalibrate or claiming publication`, async () => {
    const loaded = page({ putCalibration }, {}, true)
    const tree = element('root')
    const app = renderer.createApp(loaded.component)
    app.mount(tree)
    try {
      await flush()
      const button = all(tree, node => node.type === 'button' && textOf(node).includes('保存并下发'))[0]
      assert.equal(button.props.disabled, false)
      await button.props.onClick()
      await flush()
      assert.match(textOf(tree), /当前版本: v4/)
      assert.match(textOf(tree), /尚未生效.*自动重试.*无需再次保存/)
      assert.doesNotMatch(textOf(tree), /需要重新标定|标定待更新|已发布标定/)
      assert.deepEqual(loaded.calls.histories, [['A', 0], ['A', 1]])
      const notice = all(tree, node => node.props.role === 'status' && textOf(node).includes('无需再次保存'))[0]
      assert.ok(notice, 'the saved-but-pending notice is announced as a status update')
      assert.match(notice.props.class, /badge-medium/)
    } finally { app.unmount() }
  })
}

test('loading the current calibration restores its saved-pending status', async () => {
  const loaded = page({ getCalibration: async () => ({ ...calibration(4), retry_pending: true }) })
  try {
    await loaded.mount()
    assert.equal(loaded.state.calVersion.value, 4)
    assert.equal(loaded.state.retryPending.value, true)
    assert.equal(loaded.state.stale.value, true)
    assert.match(loaded.state.savedMsg.value, /尚未生效.*自动重试.*无需再次保存/)
  } finally { loaded.dispose() }
})

test('normal success clears stale, records the published version, and refreshes history', async () => {
  const loaded = page()
  try {
    await loaded.mount()
    await loaded.state.save()
    assert.equal(loaded.state.calVersion.value, 4)
    assert.equal(loaded.state.historyRevision.value, 1)
    assert.equal(loaded.state.stale.value, false)
    assert.equal(loaded.state.retryPending.value, false)
    assert.equal(loaded.state.savedMsg.value, '已发布标定 v4')
    assert.equal(loaded.state.loadError.value, '')
    assert.equal(loaded.calls.saves.length, 1)
  } finally { loaded.dispose() }
})

test('a stale 200 response cannot report that the saved calibration is effective', async () => {
  const loaded = page({ putCalibration: async () => ({ ...pendingResponse, retry_pending: false }) })
  try {
    await loaded.mount()
    await loaded.state.save()
    assert.equal(loaded.state.stale.value, true)
    assert.doesNotMatch(loaded.state.savedMsg.value, /已发布/)
  } finally { loaded.dispose() }
})

test('a previous success timeout cannot erase a newer saved-pending notice', async () => {
  let count = 0
  const loaded = page({ putCalibration: async () => ++count === 1
    ? { version: 4, configuration_saved: true, retry_pending: false, stale: false }
    : { ...pendingResponse, version: 5 } })
  try {
    await loaded.mount()
    await loaded.state.save()
    await loaded.state.save()
    for (const timer of loaded.timers) timer()
    assert.match(loaded.state.savedMsg.value, /已保存.*v5.*自动重试/)
  } finally { loaded.dispose() }
})

for (const [name, response] of [
  ['normal success', async () => ({ version: 4, configuration_saved: true, retry_pending: false, stale: false })],
  ['200 pending', async () => pendingResponse],
  ['502 saved-pending', async () => { throw pendingError() }],
]) {
  test(`${name} remains saved when the follow-up stream refresh fails`, async () => {
    let failRefresh = false
    const loaded = page({ putCalibration: response }, { loadStreams: async () => { if (failRefresh) throw new Error('refresh offline') } })
    try {
      await loaded.mount()
      failRefresh = true
      await loaded.state.save()
      assert.equal(loaded.state.calVersion.value, 4)
      assert.equal(loaded.state.historyRevision.value, 1)
      assert.equal(loaded.state.loadError.value, '')
      assert.match(loaded.state.savedMsg.value, name === 'normal success' ? /已发布标定 v4/ : /已保存.*v4.*自动重试/)
      assert.equal(loaded.state.saving.value, false)
    } finally { loaded.dispose() }
  })
}

test('a failed unsaved request keeps the current version and reports the save error', async () => {
  const loaded = page({ putCalibration: async () => { throw new Error('保存未完成') } })
  try {
    await loaded.mount()
    await loaded.state.save()
    assert.equal(loaded.state.calVersion.value, 3)
    assert.equal(loaded.state.historyRevision.value, 0)
    assert.equal(loaded.state.savedMsg.value, '')
    assert.equal(loaded.state.loadError.value, '保存未完成')
    assert.equal(loaded.state.saving.value, false)
  } finally { loaded.dispose() }
})

test('restoring a historical version applies its saved geometry and pending state to the editor', async () => {
  const calls = []
  const source = { ...calibration(1), stream_id: 'A', resolution_w: 1280, resolution_h: 720,
    polygons: { rest_zones: [{ id: 'zone_original', name: '旧版区域', points: [[0, 0], [1, 0], [1, 1]] }] } }
  const loaded = page({ restoreCalibrationVersion: async (...args) => {
    calls.push(args)
    throw pendingError()
  } })
  try {
    await loaded.mount()
    loaded.state.draftPoints.value = [[0, 0]]
    await loaded.state.save(source, 3)
    assert.deepEqual(calls, [['A', 1, 3]])
    assert.equal(loaded.calls.saves.length, 0)
    assert.equal(loaded.state.calVersion.value, 4)
    assert.equal(loaded.state.snapUrl.value, '/v1.jpg')
    assert.equal(loaded.state.polygons.value.rest_zones[0].id, 'zone_original')
    assert.deepEqual(plain(loaded.state.draftPoints.value), [])
    assert.equal(loaded.state.historyRevision.value, 1)
    assert.match(loaded.state.savedMsg.value, /v1.*v4.*自动重试/)
  } finally { loaded.dispose() }
})

test('a late initial saved-calibration list cannot overwrite the version refreshed after saving', async () => {
  const old = deferred()
  let lists = 0
  const loaded = page({ getCalibrations: () => ++lists === 1 ? old.promise : Promise.resolve(savedItems(4)) })
  const mounting = loaded.mount()
  try {
    await flush()
    assert.equal(lists, 1)
    assert.equal(loaded.state.loadedStreamId.value, 'A')
    await loaded.state.save()
    assert.equal(loaded.state.curVersion('A'), 4)
    old.resolve(savedItems(3))
    await mounting
    assert.equal(loaded.state.curVersion('A'), 4, 'the old list must not restore the pre-save version')
  } finally { old.resolve(savedItems(3)); loaded.dispose() }
})

test('a late initial saved snapshot cannot replace the snapshot refreshed after saving', async () => {
  const oldSnapshot = deferred()
  let lists = 0
  const loaded = page({
    getCalibrations: async () => ++lists === 1 ? savedItems(3, { calibration: { ...calibration(3), snapshot_url: null } }) : savedItems(4),
    getSnapshot: () => oldSnapshot.promise,
  })
  const mounting = loaded.mount()
  try {
    await flush()
    assert.equal(loaded.state.curVersion('A'), 3)
    await loaded.state.save()
    assert.equal(loaded.state.snapUrls.value.A, '/v4.jpg')
    oldSnapshot.resolve({ snapshot_url: '/old-v3.jpg' })
    await mounting
    assert.equal(loaded.state.snapUrls.value.A, '/v4.jpg')
  } finally { oldSnapshot.resolve({ snapshot_url: '/old-v3.jpg' }); loaded.dispose() }
})

test('current editor loading ignores delayed replies after switching away and back to the same camera', async () => {
  const old = deferred()
  let loads = 0
  const loaded = page({ getCalibration: () => ++loads === 1 ? old.promise : Promise.resolve(calibration(loads + 3)) })
  const mounting = loaded.mount()
  try {
    loaded.state.streamId.value = 'B'
    await loaded.state.load()
    loaded.state.streamId.value = 'A'
    await loaded.state.load()
    old.resolve(calibration(1))
    await mounting
    assert.equal(loaded.state.calVersion.value, 6)
    assert.equal(loaded.state.loadedStreamId.value, 'A')
    assert.equal(loaded.state.snapUrl.value, '/v6.jpg')
    assert.equal(loaded.state.loading.value, false)
  } finally { old.resolve(calibration(1)); loaded.dispose() }
})
