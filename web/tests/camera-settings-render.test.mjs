import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const root = new URL('../src/', import.meta.url)
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }

// Render the real compiled Vue templates and child components into a lightweight
// host tree. This exercises conditional mounts and native toggle/click handlers.
function element(type, text = '') {
  return { type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null, listeners: {},
    addEventListener(name, fn) { this.listeners[name] = fn },
    removeEventListener(name) { delete this.listeners[name] },
    get options() { return this.children.filter(child => child.type === 'option') },
  }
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
  nextSibling(node) { return node.parent?.children[node.parent.children.indexOf(node) + 1] || null },
  patchProp(node, key, _previous, value) {
    node.props[key] = value
    if (['value', 'checked', 'multiple', 'type'].includes(key)) node[key] = value
  },
})
const textOf = node => node.type === '#comment' ? '' : node.text + node.children.map(textOf).join('')
function all(node, predicate) { return [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))] }
const ofType = (node, type) => all(node, child => child.type === type)
const button = (node, name) => all(node, child => child.type === 'button' && textOf(child) === name)[0]

function mount(apiOverrides = {}, streams = cameras()) {
  const store = vue.reactive({ streams, activeStreamId: '', loadStreams: async () => {} })
  const requests = [], routes = [], changes = []
  const api = {
    getSnapshot: async () => ({ snapshot_url: '' }),
    getAnalyzerStatus: async signal => { requests.push(signal); return { sessions: {} } },
    setMode: async (...args) => changes.push(args),
    setAnalysisSettings: async (...args) => changes.push(args),
    ...apiOverrides,
  }
  const cache = new Map()
  function load(file) {
    if (cache.has(file)) return cache.get(file)
    const source = readFileSync(new URL(file, root), 'utf8')
    const script = compileScript(parse(source).descriptor, { id: 'camera-settings-render', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
    const code = transformSync(script, { loader: 'ts', format: 'cjs' }).code
    const module = { exports: {} }
    vm.runInNewContext(code, { module, exports: module.exports, console, URL, AbortController, require(id) {
      if (id === 'vue') return vue
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === '../components/CameraAnalysisSettings.vue') return { default: load('components/CameraAnalysisSettings.vue'), __esModule: true }
      if (id === '../components/XiaomiPresetManager.vue') return { default: load('components/XiaomiPresetManager.vue'), __esModule: true }
      if (id === '../api/xiaomiPresets') return { xiaomiPresetsAPI: apiOverrides.xiaomiPresetsAPI }
      if (id === 'vue-router') return {
        useRoute: () => ({ query: {} }),
        useRouter: () => ({ push: path => routes.push(path) }),
        RouterLink: vue.defineComponent({ props: ['to'], setup: (props, { slots }) => () => vue.h('a', { to: props.to }, slots.default?.()) }),
      }
      return require(id)
    } })
    cache.set(file, module.exports.default)
    return module.exports.default
  }
  const tree = element('root')
  const app = renderer.createApp(load('views/CamerasView.vue'))
  app.mount(tree)
  return { tree, store, api, requests, routes, changes, dispose: () => app.unmount() }
}
function cameras() {
  return ['living', 'entry'].map((id, index) => ({ id, name: index ? '玄关' : '客厅', enabled: true, analysis_active: true,
    internal_rtsp_url: index ? 'rtsp://test-user:test-password@192.0.2.10/live' : 'xiaomi://test-user:test-secret@192.0.2.1?subtype=hd&model=test',
    mode: 'home', analysis_resolution: 'original', analysis_fps: 0 }))
}

test('camera settings render collapsed and mount analysis only for the expanded camera', async () => {
  const page = mount()
  await flush()
  let panels = all(page.tree, node => node.type === 'details' && node.props.class === 'camera-settings')
  assert.equal(panels.length, 2)
  assert.ok(panels.every(panel => panel.props.open === false))
  assert.equal(page.requests.length, 0, 'collapsed cameras must not request analyzer status')
  assert.equal(button(page.tree, '保存分析设置'), undefined)
  assert.ok(button(page.tree, '看护画面'))

  panels[0].props.onToggle({ currentTarget: { open: true } })
  await flush()
  assert.equal(page.requests.length, 1)
  assert.equal(all(page.tree, node => node.type === 'section' && node.props['aria-label'] === '客厅分析设置').length, 1)
  assert.equal(all(page.tree, node => node.type === 'section' && node.props['aria-label'] === '玄关分析设置').length, 0)
  assert.match(textOf(panels[0]), /设备与连接/)
  assert.match(textOf(panels[0]), /小米拉流与中转/)
  assert.doesNotMatch(textOf(page.tree), /secret|password/, 'connection summaries omit source credentials')
  assert.equal(all(page.tree, node => node.type === 'select').length, 2, 'one mode control and one analysis resolution control')

  panels[0].props.onToggle({ currentTarget: { open: false } })
  await flush()
  assert.equal(page.requests[0].aborted, true)
  assert.equal(button(page.tree, '保存分析设置'), undefined)
  panels[1].props.onToggle({ currentTarget: { open: true } })
  await flush()
  assert.equal(page.requests.length, 2)
  assert.equal(all(page.tree, node => node.type === 'section' && node.props['aria-label'] === '玄关分析设置').length, 1)
  page.dispose()
})

test('rendered camera controls select the correct camera for live view and relay settings', async () => {
  const page = mount()
  await flush()
  const cards = all(page.tree, node => node.type === 'article' && node.props.class?.includes('cam-card'))
  button(cards[1], '看护画面').props.onClick()
  assert.equal(page.store.activeStreamId, '')
  assert.equal(page.routes[0].name, 'live')
  assert.equal(page.routes[0].query.stream_id, 'entry')
  const details = ofType(cards[0], 'details')[0]
  details.props.onToggle({ currentTarget: { open: true } })
  await flush()
  const relay = all(cards[0], node => node.type === 'a' && node.props.to?.name === 'stream-relay')[0]
  assert.equal(relay.props.to.query.stream_id, 'living')
  const mode = ofType(cards[0], 'select')[0]
  await mode.props.onChange({ target: { value: 'away' } })
  assert.deepEqual(page.changes, [['living', 'away']])
  button(cards[0], '重命名 / 接入配置').props.onClick()
  await flush()
  assert.match(textOf(page.tree), /重命名与配置摄像头/)
  assert.ok(all(page.tree, node => node.type === 'input' && node.props.disabled === true && node.value === 'living').length)
  page.dispose()
})

test('collapsing a camera cancels runtime reads and late results cannot repopulate hidden settings', async () => {
  const pending = deferred(), signals = []
  const page = mount({ getAnalyzerStatus: signal => { signals.push(signal); return pending.promise } })
  await flush()
  const panel = all(page.tree, node => node.type === 'details' && node.props.class === 'camera-settings')[0]
  panel.props.onToggle({ currentTarget: { open: true } })
  await flush()
  assert.equal(signals.length, 1)
  panel.props.onToggle({ currentTarget: { open: false } })
  await flush()
  assert.equal(signals[0].aborted, true)
  pending.resolve({ sessions: { living: { frame_width: 1920, frame_height: 1080, decode_fps: 5, inference_fps: 5, target_fps: 5 } } })
  await flush()
  assert.equal(button(page.tree, '保存分析设置'), undefined)
  assert.doesNotMatch(textOf(page.tree), /1920 × 1080/)
  page.dispose()
})

test('late configuration export preserves an edited camera import draft', async () => {
  const pending = deferred()
  const page = mount({
    getMiCreds: async () => ({ configured: false }),
    exportStreams: () => pending.promise,
  })
  try {
    await button(page.tree, '导入 / 导出').props.onClick()
    button(page.tree, '批量 JSON 导入/导出').props.onClick()
    await flush()
    const field = ofType(page.tree, 'textarea')[0]
    const draft = '{"streams":[{"id":"entry"}]}'
    field.value = draft
    field.listeners.input({ target: field })
    pending.resolve({ streams: [{ id: 'living' }] })
    await flush()
    assert.equal(field.value, draft)
    await button(page.tree, '米家账号导入').props.onClick()
    await button(page.tree, '批量 JSON 导入/导出').props.onClick()
    await flush()
    assert.equal(ofType(page.tree, 'textarea')[0].value, draft)
  } finally {
    page.dispose()
  }
})

test('camera management uses the Xiaomi device list and confirms deletes explicitly', async () => {
  const commands = []
  const presetSlot = '0'
  const native = [{ token: presetSlot, name: '窗边' }]
  const page = mount({ xiaomiPresetsAPI: {
    list: async () => ({
      provider: 'xiaomi_miot', reason: 'ready', revision: 'a'.repeat(64), presets: native.slice(),
      can_goto: true, can_rename: true, can_remove: true, can_save: false, can_move: false,
    }),
    apply: async (id, action) => {
      commands.push([id, action.command, action.token])
      native.length = 0
      return { reason: 'accepted' }
    },
  } })
  await flush()
  const settings = ofType(page.tree, 'details')[0]
  settings.props.onToggle({ currentTarget: { open: true } })
  await flush()
  button(settings, '预置位管理').props.onClick()
  await flush()
  assert.match(textOf(page.tree), /常看位置.*窗边/)
  assert.equal(button(page.tree, '保存当前位置'), undefined)
  button(page.tree, '删除').props.onClick()
  await flush()
  assert.equal(commands.length, 0)
  button(page.tree, '确认删除').props.onClick()
  await flush()
  assert.deepEqual(commands, [['living', 'remove', '0']])
  assert.match(textOf(page.tree), /暂无已保存的预置位/)
  page.dispose()
})
