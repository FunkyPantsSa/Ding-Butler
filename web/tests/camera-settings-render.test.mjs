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
    vm.runInNewContext(code, { module, exports: module.exports, console, URL, AbortController, AbortSignal,
      crypto: globalThis.crypto, fetch: apiOverrides.fetch, require(id) {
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

function cameraField(page, label, type = 'input') {
  const field = ofType(page.tree, 'label').find(node => textOf(node.children[0]) === label)
  return field.children.find(node => node.tagName === type.toUpperCase())
}

function fillCameraField(page, label, value) {
  const field = cameraField(page, label)
  field.value = value
  field.listeners.input({ target: field })
}

function selectCameraOption(page, label, value) {
  const select = cameraField(page, label, 'select')
  for (const option of select.options) option.selected = option.value === value
  select.listeners.change()
}

const submitCamera = page => ofType(page.tree, 'form')[0].props.onSubmit({ preventDefault() {} })

test('manual Hikvision add builds the default RTSP source and requests a live frame', async () => {
  const requests = []
  const page = mount({
    createStream: async body => requests.push(body),
    getLiveToken: async id => { requests.push(id); return { frame_url: '/api/live/frame?token=preview' } },
    fetch: async (url, options) => {
      requests.push([url, options.signal.aborted])
      return new Response(null, { headers: { 'Content-Type': 'image/jpeg' } })
    },
  })
  try {
    button(page.tree, '+ 手动添加').props.onClick()
    await flush()
    assert.equal(cameraField(page, '相机密码').props.type, 'password')
    assert.doesNotMatch(textOf(page.tree), /视频源地址/)
    fillCameraField(page, '相机 IP', '192.0.2.10')
    fillCameraField(page, '相机用户名', 'test-viewer')
    fillCameraField(page, '相机密码', 'test-p@ss:/')
    await submitCamera(page)
    await flush()

    const [created, tokenStreamID, frame] = requests
    assert.match(created.id, /^cam_\d+_\d+$/)
    assert.equal(created.name, '海康摄像头 192.0.2.10')
    assert.equal(created.internal_rtsp_url, 'rtsp://test-viewer:test-p%40ss%3A%2F@192.0.2.10:554/Streaming/channels/101')
    assert.equal(tokenStreamID, created.id)
    assert.deepEqual(Array.from(frame), ['/api/live/frame?token=preview', false])
    assert.equal(page.routes[0].query.stream_id, created.id)
    assert.match(textOf(page.tree), /已获取画面/)
    assert.doesNotMatch(textOf(page.tree), /test-p@ss|手动添加摄像头/)
  } finally { page.dispose() }
})

test('manual Hikvision add validates the IP and keeps saved settings when a frame is unavailable', async () => {
  const requests = []
  const page = mount({
    createStream: async body => requests.push(body),
    getLiveToken: async () => ({ frame_url: '/api/live/frame' }),
    fetch: async () => new Response(null, { status: 503 }),
  })
  try {
    button(page.tree, '+ 手动添加').props.onClick()
    await flush()
    fillCameraField(page, '相机 IP', '192.0.2.10:8000')
    fillCameraField(page, '相机用户名', 'test-viewer')
    fillCameraField(page, '相机密码', 'test-camera-password')
    await submitCamera(page)
    await flush()
    assert.equal(requests.length, 0)
    assert.match(textOf(page.tree), /请输入有效的相机 IP/)

    fillCameraField(page, '相机 IP', '2001:db8::1')
    fillCameraField(page, 'RTSP 端口', '10554')
    fillCameraField(page, '通道', '17')
    selectCameraOption(page, '码流', '02')
    await submitCamera(page)
    await flush()
    assert.equal(requests.length, 1)
    assert.equal(requests[0].internal_rtsp_url, 'rtsp://test-viewer:test-camera-password@[2001:db8::1]:10554/Streaming/channels/1702')
    assert.match(textOf(page.tree), /已保存摄像头.*暂未收到画面/)
    assert.doesNotMatch(textOf(page.tree), /已获取画面|test-camera-password/)
  } finally { page.dispose() }
})

test('manual add still accepts a custom video source', async () => {
  const requests = []
  const page = mount({ createStream: async body => requests.push(body) })
  try {
    button(page.tree, '+ 手动添加').props.onClick()
    await flush()
    selectCameraOption(page, '接入方式', 'url')
    await flush()
    fillCameraField(page, '摄像头名称', '测试摄像头')
    fillCameraField(page, '视频源地址（rtsp:// / xiaomi:// / 本地视频路径 / mock://）', 'mock://test')
    await submitCamera(page)
    await flush()
    assert.equal(requests[0].internal_rtsp_url, 'mock://test')
    assert.match(textOf(page.tree), /已添加摄像头「测试摄像头」/)
  } finally { page.dispose() }
})

test('Hikvision connection settings decode credentials and preserve the existing source on rename', async () => {
  const source = 'rtsp://test-admin:test-a%3Ab%40c@192.0.2.10:10554/Streaming/Channels/102'
  const camera = { ...cameras()[1], internal_rtsp_url: source }
  const updates = []
  const page = mount({ updateStream: async (id, body) => updates.push([id, body]) }, [camera])
  try {
    await flush()
    ofType(page.tree, 'details')[0].props.onToggle({ currentTarget: { open: true } })
    await flush()
    button(page.tree, '重命名 / 接入配置').props.onClick()
    await flush()
    assert.equal(cameraField(page, '相机 IP').value, '192.0.2.10')
    assert.equal(cameraField(page, '相机密码').value, 'test-a:b@c')
    fillCameraField(page, '摄像头名称', '后门')
    await submitCamera(page)
    assert.equal(updates[0][0], camera.id)
    assert.equal(updates[0][1].name, '后门')
    assert.equal(updates[0][1].internal_rtsp_url, source)
  } finally { page.dispose() }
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
