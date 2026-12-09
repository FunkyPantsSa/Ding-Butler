import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { loadTypeScript } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const root = new URL('../src/', import.meta.url)
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const camera = (id = 'cam1', enabled = true) => ({ id, name: id, enabled, internal_rtsp_url: `xiaomi://test-user:cn@192.0.2.1?did=test-device&model=chuangmi.camera.test&camera=${id}` })
const fixture = (overrides = {}) => ({
  stream_id: 'cam1', checked_at: '2026-12-05T09:00:00Z', source: 'xiaomi_miot', status: 'supported',
  reason: 'presets_found', message: '已读取到摄像头返回的位置列表。', model: 'chuangmi.camera.test',
  presets: [{ token: 'test-native-token-7', name: '客厅全景' }],
  capabilities: { list: 'supported', goto: 'unknown', set: 'unknown', remove: 'unknown' }, warnings: [],
  ...overrides,
})
function element(type, text = '') {
  return { type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null, listeners: {},
    addEventListener(name, fn) { this.listeners[name] = fn },
    removeEventListener(name) { delete this.listeners[name] },
    get options() { return this.children.filter(child => child.type === 'option') },
  }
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
  parentNode: node => node.parent, nextSibling: node => node.parent?.children[node.parent.children.indexOf(node) + 1] || null,
  patchProp(node, key, _previous, value) {
    node.props[key] = value
    if (['value', 'checked', 'multiple', 'type'].includes(key)) node[key] = value
  },
})
const textOf = node => node.type === '#comment' ? '' : node.text + node.children.map(textOf).join('')
const all = (node, predicate) => [...(predicate(node) ? [node] : []), ...node.children.flatMap(child => all(child, predicate))]

function mount(api, { enabled = true, relayPage = false } = {}) {
  const timers = new Map(), cache = new Map()
  const props = vue.reactive({ stream: camera('cam1', enabled) })
  const store = vue.reactive({ activeStreamId: 'cam1', streams: [props.stream], loadStreams: async () => {} })
  function load(file) {
    if (cache.has(file)) return cache.get(file)
    const descriptor = parse(readFileSync(new URL(file, root), 'utf8')).descriptor
    const script = compileScript(descriptor, { id: 'preset-probe-test', inlineTemplate: true, templateOptions: { compilerOptions: { hoistStatic: false } } }).content
    const module = { exports: {} }
    vm.runInNewContext(transformSync(script, { loader: 'ts', format: 'cjs' }).code, {
      module, exports: module.exports, URL, Error, AbortController, console,
      setTimeout(fn, delay) { assert.equal(delay, 20000); timers.set(fn, fn); return fn },
      clearTimeout(fn) { timers.delete(fn) },
      require(id) {
        if (id === 'vue') return vue
        if (id === '../api/presetProbe') return { presetProbeAPI: api }
        if (id === '../api/client') return { api: { getAnalyzerStatus: async () => ({ sessions: {} }) } }
        if (id === '../stores/butler') return { useButlerStore: () => store }
        if (id === '../components/PresetCapabilityProbe.vue') return { default: load('components/PresetCapabilityProbe.vue'), __esModule: true }
        if (id === '../components/XiaomiStreamDiagnostics.vue') return { default: vue.defineComponent({ setup: () => () => vue.h('div', '现有流诊断') }), __esModule: true }
        if (id === 'vue-router') return { useRoute: () => ({ query: {} }), RouterLink: vue.defineComponent({ props: ['to'], setup: (props, { slots }) => () => vue.h('a', { to: props.to }, slots.default?.()) }) }
        return require(id)
      },
    })
    cache.set(file, module.exports.default)
    return module.exports.default
  }
  const tree = element('root')
  const app = renderer.createApp({ setup: () => () => vue.h(load(relayPage ? 'views/StreamRelayView.vue' : 'components/PresetCapabilityProbe.vue'), relayPage ? {} : props) })
  app.mount(tree)
  return {
    props, store, tree, timers, text: () => textOf(tree),
    button: label => all(tree, node => node.type === 'button' && textOf(node).trim() === label)[0],
    ofType: type => all(tree, node => node.type === type),
    timeout() { const callback = timers.keys().next().value; assert.ok(callback); timers.delete(callback); callback() },
    dispose: () => app.unmount(),
  }
}

test('preset probe API uses an escaped ID, an empty body and the supplied cancellation signal', async () => {
  const calls = [], controller = new AbortController()
  const { presetProbeAPI } = loadTypeScript('src/api/presetProbe.ts', { fetch: async (...args) => { calls.push(args); return { ok: true, json: async () => fixture() } } })
  await presetProbeAPI.check('cam/a', controller.signal)
  assert.equal(calls[0][0], '/api/streams/cam%2Fa/preset-probe')
  assert.equal(calls[0][1].method, 'POST')
  assert.equal(calls[0][1].body, '{}')
  assert.equal(calls[0][1].credentials, 'include')
  assert.equal(calls[0][1].signal, controller.signal)
})

test('requestJSON preserves string backend codes together with existing error metadata', async () => {
  for (const [status, code] of [[503, 'preset_probe_unavailable'], [409, 'stream_not_registered'], [404, 'stream_not_found']]) {
    const { presetProbeAPI } = loadTypeScript('src/api/presetProbe.ts', { fetch: async () => ({
      ok: false, status, text: async () => JSON.stringify({ error: '既有错误消息', code, configuration_saved: true, errors: [{ field: 'test', message: '既有字段错误' }] }),
    }) })
    await assert.rejects(presetProbeAPI.check('cam1'), cause => {
      assert.equal(cause.message, '既有错误消息')
      assert.equal(cause.status, status)
      assert.equal(cause.code, code)
      assert.equal(cause.configurationSaved, true)
      assert.deepEqual(JSON.parse(JSON.stringify(cause.errors)), [{ field: 'test', message: '既有字段错误' }])
      return true
    })
  }
})

test('requestJSON ignores non-string codes and preserves an uncoded response error', async () => {
  for (const code of [undefined, 404, { value: 'stream_not_found' }]) {
    const { presetProbeAPI } = loadTypeScript('src/api/presetProbe.ts', { fetch: async () => ({
      ok: false, status: 404, text: async () => JSON.stringify({ error: '原始错误行为', code }),
    }) })
    await assert.rejects(presetProbeAPI.check('cam1'), cause => {
      assert.equal(cause.message, '原始错误行为')
      assert.equal(cause.status, 404)
      assert.equal(Object.hasOwn(cause, 'code'), false)
      assert.equal(cause.configurationSaved, false)
      assert.equal(cause.errors.length, 0)
      return true
    })
  }
})

test('real relay page renders a manual entry and preserves existing stream diagnostics', async () => {
  let requests = 0
  const page = mount({ check: async () => { requests++; return fixture() } }, { relayPage: true })
  await flush()
  assert.equal(requests, 0, 'opening the page must not query the cloud automatically')
  assert.match(page.text(), /现有流诊断/)
  assert.ok(page.button('检测预置位支持'))
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.equal(requests, 1)
  assert.match(page.text(), /已读到设备预置位/)
  assert.match(page.text(), /客厅全景/)
  assert.match(page.text(), /test-native-token-7/)
  assert.match(page.text(), /chuangmi.camera.test/)
  assert.match(page.text(), /检测时间/)
  assert.match(page.text(), /接口可读/)
  assert.equal((page.text().match(/尚未验证/g) || []).length, 3)
  assert.match(page.text(), /不转动摄像头/)
  assert.match(page.text(), /实际回位、保存和删除仍需另行验证/)
  assert.equal(page.ofType('button').filter(node => /转到|删除|保存设备位置/.test(textOf(node))).length, 0)
  page.dispose()
})

test('empty device list stays unknown and displays recovery guidance', async () => {
  const page = mount({ check: async () => fixture({ status: 'unknown', reason: 'empty_list', presets: [], message: '列表可读，但尚无已保存位置。' }) })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /尚无法判断设备是否支持预置位/)
  assert.match(page.text(), /接口可读/)
  assert.match(page.text(), /空列表不等于摄像头不支持预置位/)
  assert.match(page.text(), /在 App 中保存一个临时位置/)
  assert.doesNotMatch(page.text(), /已读到设备预置位/)
  page.dispose()
})

test('an unavailable property is an interface result, never a hardware verdict', async () => {
  const page = mount({ check: async () => fixture({ status: 'unknown', reason: 'property_unsupported', presets: [], capabilities: { list: 'unsupported', goto: 'unknown', set: 'unknown', remove: 'unknown' }, message: '此接口未开放该属性。', warnings: ['不同型号可能使用其他接口。'] }) })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /尚无法判断设备是否支持预置位/)
  assert.match(page.text(), /当前接口未提供/)
  assert.match(page.text(), /不同型号可能使用其他接口/)
  assert.match(page.text(), /不能据此判定硬件不支持/)
  page.dispose()
})

test('disabled cameras cannot start and duplicate clicks cannot create extra requests', async () => {
  let calls = 0
  const old = deferred()
  const page = mount({ check: () => { calls++; return old.promise } }, { enabled: false })
  assert.equal(page.button('检测预置位支持').props.disabled, true)
  await page.button('检测预置位支持').props.onClick()
  assert.equal(calls, 0)
  assert.match(page.text(), /请先启用并连接/)
  page.props.stream.enabled = true; await flush()
  const click = page.button('检测预置位支持').props.onClick
  const pending = click(); await flush()
  await click()
  assert.equal(calls, 1)
  assert.equal(page.button('正在检测…').props.disabled, true)
  old.resolve(fixture()); await pending; await flush()
  assert.equal(page.button('检测预置位支持').props.disabled, false)
  assert.equal(page.timers.size, 0)
  page.dispose()
})

test('camera switches abort the old request and reject its late result', async () => {
  const old = deferred(), requests = []
  const page = mount({ check: (id, signal) => { requests.push({ id, signal }); return id === 'cam1' ? old.promise : Promise.resolve(fixture({ stream_id: 'cam2', presets: [{ token: 'test-cam2-token', name: '第二台设备' }] })) } })
  const pending = page.button('检测预置位支持').props.onClick()
  page.props.stream = camera('cam2'); await flush()
  assert.equal(requests[0].signal.aborted, true)
  await page.button('检测预置位支持').props.onClick(); await flush()
  old.resolve(fixture()); await pending; await flush()
  assert.match(page.text(), /第二台设备/)
  assert.doesNotMatch(page.text(), /客厅全景/)
  page.dispose()
})

test('same-camera source changes and unmount cancel pending reads and clear results', async () => {
  const pending = [], signals = []
  const page = mount({ check: (_id, signal) => { const read = deferred(); pending.push(read); signals.push(signal); return read.promise } })
  const first = page.button('检测预置位支持').props.onClick()
  page.props.stream.internal_rtsp_url += '&subtype=hd'; await flush()
  assert.equal(signals[0].aborted, true)
  pending[0].resolve(fixture()); await first; await flush()
  assert.doesNotMatch(page.text(), /已读到设备预置位/)
  const second = page.button('检测预置位支持').props.onClick()
  page.dispose()
  assert.equal(signals[1].aborted, true)
  assert.equal(page.timers.size, 0)
  pending[1].resolve(fixture()); await second
})

test('network failures show a safe unknown result and allow retry', async () => {
  let calls = 0
  const page = mount({ check: async () => { if (++calls === 1) throw new Error('private-token http://private-device/path'); return fixture() } })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /本次检测未完成，尚无法判断设备是否支持/)
  assert.doesNotMatch(page.text(), /private-token|private-device/)
  assert.equal(page.button('检测预置位支持').props.disabled, false)
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /已读到设备预置位/)
  assert.doesNotMatch(page.text(), /本次检测未完成/)
  page.dispose()
})

test('an unclassified 404 reports an unavailable probe endpoint rather than an unregistered camera', async () => {
  const page = mount({ check: async () => { throw Object.assign(new Error('404 page not found private-upstream-token'), { status: 404 }) } })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /本次检测未完成，尚无法判断设备是否支持/)
  assert.match(page.text(), /检测接口暂不可用/)
  assert.match(page.text(), /服务版本尚未同步更新，或摄像头已删除/)
  assert.match(page.text(), /请刷新设备列表/)
  assert.match(page.text(), /前后端与媒体服务已同步更新后重试/)
  assert.doesNotMatch(page.text(), /尚未注册|未接入媒体|请重新连接摄像头|private-upstream-token/)
  assert.equal(page.button('检测预置位支持').props.disabled, false)
  page.dispose()
})

for (const expectation of [
  { code: 'preset_probe_unavailable', status: 503, shown: /检测接口尚未部署或服务版本未同步/, guidance: /同步更新并重启后端与媒体服务/, absent: /摄像头尚未注册|此摄像头已删除或不存在|媒体服务暂不可用/ },
  { code: 'stream_not_registered', status: 409, shown: /摄像头尚未注册到媒体服务/, guidance: /摄像头管理中重新连接此摄像头/, absent: /接口尚未部署|此摄像头已删除或不存在|服务版本未同步/ },
  { code: 'stream_not_found', status: 404, shown: /此摄像头已删除或不存在/, guidance: /刷新设备列表并重新选择摄像头/, absent: /摄像头尚未注册|接口尚未部署|服务版本尚未同步更新/ },
]) {
  test(`backend ${expectation.code} shows the matching recovery action in the rendered component`, async () => {
    const page = mount({ check: async () => { throw Object.assign(new Error('private-upstream-error'), { status: expectation.status, code: expectation.code }) } })
    await page.button('检测预置位支持').props.onClick(); await flush()
    assert.match(page.text(), expectation.shown)
    assert.match(page.text(), expectation.guidance)
    assert.doesNotMatch(page.text(), expectation.absent)
    assert.doesNotMatch(page.text(), /private-upstream-error/)
    assert.match(page.text(), /本次检测未完成，尚无法判断设备是否支持/)
    assert.equal(page.button('检测预置位支持').props.disabled, false)
    page.dispose()
  })
}

test('rate limits explain the five-second cooldown and keep the outcome unknown', async () => {
  const page = mount({ check: async () => { throw Object.assign(new Error('private-upstream-error'), { status: 429 }) } })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /检测刚刚完成或正在进行，请等待5秒后重试/)
  assert.match(page.text(), /尚无法判断设备是否支持/)
  assert.doesNotMatch(page.text(), /请检查服务连接|private-upstream-error/)
  assert.equal(page.button('检测预置位支持').props.disabled, false)
  page.dispose()
})

test('deadline aborts the read and reports timeout without claiming unsupported', async () => {
  let signal
  const page = mount({ check: (_id, value) => { signal = value; return new Promise((_resolve, reject) => value.addEventListener('abort', () => reject(new Error('aborted')))) } })
  const pending = page.button('检测预置位支持').props.onClick()
  page.timeout(); await pending; await flush()
  assert.equal(signal.aborted, true)
  assert.match(page.text(), /检测超时/)
  assert.match(page.text(), /尚无法判断设备是否支持/)
  assert.equal(page.button('检测预置位支持').props.disabled, false)
  page.dispose()
})

test('position names and native IDs render as text and wrong-stream replies are rejected', async () => {
  const page = mount({ check: async () => fixture({ presets: [{ token: '<script>secret()</script>', name: '<img src=x onerror=alert(1)>' }] }) })
  await page.button('检测预置位支持').props.onClick(); await flush()
  assert.match(page.text(), /<img src=x onerror=alert\(1\)>/)
  assert.equal(page.ofType('img').length, 0)
  assert.equal(page.ofType('script').length, 0)
  page.dispose()
  const mismatch = mount({ check: async () => fixture({ stream_id: 'another-camera' }) })
  await mismatch.button('检测预置位支持').props.onClick(); await flush()
  assert.match(mismatch.text(), /无法取得可信的检测结果/)
  assert.doesNotMatch(mismatch.text(), /客厅全景/)
  mismatch.dispose()
})
