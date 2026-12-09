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
const source = readFileSync(new URL('../src/components/XiaomiStreamDiagnostics.vue', import.meta.url), 'utf8')
const code = transformSync(compileScript(parse(source).descriptor, { id: 'xiaomi-test' }).content, { loader: 'ts', format: 'cjs' }).code
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const fixture = (id = 'cam1') => ({ stream_id: id, subtype: '2', source_tracks: [], output_tracks: [], warnings: [], relay_video: { width: 800, height: 640, codec_name: 'hevc', pix_fmt: 'yuv420p', avg_frame_rate: '15/1', bit_rate: '' } })
function mount(api) {
  const module = { exports: {} }, hooks = [], events = [], timers = new Map()
  let timerID = 0
  vm.runInNewContext(code, { module, exports: module.exports, URL, Error, console,
    setTimeout(fn, delay) { assert.equal(delay, 1500); timers.set(++timerID, fn); return timerID },
    clearTimeout(id) { timers.delete(id) }, require(id) {
    if (id === '../api/streamDiagnostics') return { streamDiagnosticsAPI: api }
    if (id === 'vue') return { ...vue, onBeforeUnmount(fn) { hooks.push(fn) } }
    return require(id)
  } })
  const props = vue.reactive({ stream: { id: 'cam1', internal_rtsp_url: 'xiaomi://test-user:cn@192.0.2.1?model=test&subtype=2' }, browserWidth: 800, browserHeight: 640 })
  const state = module.exports.default.setup(props, { expose() {}, emit: (...args) => events.push(args) })
  return { state, props, events, timers, tick: async () => {
    const [id, fn] = timers.entries().next().value
    timers.delete(id); fn(); await new Promise(setImmediate); await vue.nextTick()
  }, dispose: () => hooks.forEach(fn => fn()) }
}

test('Xiaomi diagnostics show measured relay dimensions and reject late replies after camera switch', async () => {
  const old = deferred()
  const page = mount({ get: id => id === 'cam1' ? old.promise : Promise.resolve(fixture(id)) })
  page.props.stream = { ...page.props.stream, id: 'cam2' }
  await vue.nextTick(); await Promise.resolve()
  old.resolve(fixture('cam1')); await Promise.resolve(); await vue.nextTick()
  assert.equal(page.state.diagnostics.value.stream_id, 'cam2')
  assert.match(page.state.relayResolution.value, /800 × 640/)
  assert.match(page.state.resolutionNote.value, /MP4 转封装没有缩放/)
  page.props.browserWidth = 1920
  assert.match(page.state.resolutionNote.value, /尺寸与内部中转流不同/)
  page.dispose()
})

test('Xiaomi quality switch sends symbolic subtype and reports reconnect failure truthfully', async () => {
  const calls = []
  const page = mount({ get: async () => fixture(), setQuality: async (id, subtype) => { calls.push([id, subtype]); return { ok: true, reconnected: true, subtype } } })
  await vue.nextTick()
  assert.equal(page.state.quality.value, '2')
  page.state.quality.value = 'hd'
  await page.state.applyQuality()
  assert.deepEqual(JSON.parse(JSON.stringify(calls)), [['cam1', { subtype: 'hd', channel: '', subdid: '' }]])
  assert.match(page.state.message.value, /保存.*重连/)
  assert.equal(page.events.length, 1)
  page.state.quality.value = '4'
  page.state.channel.value = '2'
  page.state.subdid.value = '123456'
  await page.state.applyQuality()
  assert.deepEqual(JSON.parse(JSON.stringify(calls[1])), ['cam1', { subtype: '4', channel: '2', subdid: '123456' }])
  page.dispose()
  const failed = mount({ get: async () => fixture(), setQuality: async () => { throw Object.assign(new Error('配置已保存但媒体重连失败'), { configurationSaved: true }) } })
  failed.state.quality.value = 'sd'
  await failed.state.applyQuality()
  assert.match(failed.state.error.value, /重连失败/)
  assert.equal(failed.state.message.value, '')
  assert.equal(failed.events.length, 1)
  failed.props.stream = { ...failed.props.stream, internal_rtsp_url: 'xiaomi://test-user:cn@192.0.2.1?model=test&subtype=sd' }
  await vue.nextTick()
  assert.match(failed.state.error.value, /重连失败/, 'same-camera configuration refresh must preserve the failed reconnect notice')
  failed.dispose()
})

test('Xiaomi API methods use escaped stream IDs and body-only quality settings', async () => {
  const calls = []
  const { streamDiagnosticsAPI } = loadTypeScript('src/api/streamDiagnostics.ts', { fetch: async (...args) => { calls.push(args); return { ok: true, json: async () => ({}) } } })
  await streamDiagnosticsAPI.get('cam/a')
  await streamDiagnosticsAPI.setQuality('cam/a', { subtype: 'hd', channel: '1', subdid: '' })
  assert.equal(calls[0][0], '/api/streams/cam%2Fa/diagnostics')
  assert.equal(calls[1][0], '/api/streams/cam%2Fa/quality')
  assert.deepEqual(JSON.parse(calls[1][1].body), { subtype: 'hd', channel: '1', subdid: '' })
  assert.equal(calls[1][1].credentials, 'include')
  await streamDiagnosticsAPI.startProbe('cam/a', { channel: '2', subdid: '' })
  await streamDiagnosticsAPI.getProbe('cam/a', 'qp/a')
  await streamDiagnosticsAPI.cancelProbe('cam/a', 'qp/a')
  assert.equal(calls[2][0], '/api/streams/cam%2Fa/quality-probes')
  assert.deepEqual(JSON.parse(calls[2][1].body), { channel: '2', subdid: '' })
  assert.equal(calls[3][0], '/api/streams/cam%2Fa/quality-probes/qp%2Fa')
  assert.equal(calls[4][1].method, 'DELETE')
})

const probeResult = (subtype = 'hd', status = 'success') => ({ subtype, status, probe_status: '视频流已实测', video: status === 'success' ? { codec_name: 'hevc', width: 2560, height: 1440, pix_fmt: 'yuv420p', profile: 'Main', avg_frame_rate: '15/1', declared_bit_rate_bps: null } : null, average_receive_bitrate_bps: status === 'success' ? 1840000 : null, measurement_window_seconds: status === 'success' ? 10 : null, audio_tracks: [] })
const probe = (state = 'running', results = []) => ({ probe_id: 'qp_test', stream_id: 'cam1', state, candidate_count: 10, completed_candidates: results.length, current_candidate: state === 'running' ? 'sd' : null, created_at: '2026-12-05T09:00:00Z', started_at: null, finished_at: null, results, warnings: [] })
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }

function mountRendered(api) {
  const module = { exports: {} }, timers = new Map()
  const script = compileScript(parse(source).descriptor, { id: 'xiaomi-render-test', inlineTemplate: true }).content
  vm.runInNewContext(transformSync(script, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports, URL, Error, console,
    setTimeout(fn) { timers.set(fn, fn); return fn }, clearTimeout(fn) { timers.delete(fn) },
    require(id) { return id === '../api/streamDiagnostics' ? { streamDiagnosticsAPI: api } : require(id) },
  })
  const node = (type, text = '') => ({ type, tagName: type.toUpperCase(), text, props: {}, children: [], parent: null, listeners: {},
    addEventListener(name, fn) { this.listeners[name] = fn }, removeEventListener(name) { delete this.listeners[name] },
    get options() { return this.children.filter(child => child.type === 'option') },
  })
  const renderer = vue.createRenderer({
    createElement: node, createText: text => node('#text', text), createComment: text => node('#comment', text),
    setText(el, text) { el.text = text }, setElementText(el, text) { el.text = text; el.children = [] },
    insert(el, parent, anchor = null) {
      if (el.parent) el.parent.children.splice(el.parent.children.indexOf(el), 1)
      const index = anchor ? parent.children.indexOf(anchor) : -1
      if (index < 0) parent.children.push(el); else parent.children.splice(index, 0, el)
      el.parent = parent
    },
    remove(el) { el.parent?.children.splice(el.parent.children.indexOf(el), 1); el.parent = null },
    parentNode: el => el.parent, nextSibling: el => el.parent?.children[el.parent.children.indexOf(el) + 1] || null,
    patchProp(el, key, _previous, value) { el.props[key] = value; if (['value', 'checked', 'multiple', 'type'].includes(key)) el[key] = value },
  })
  const props = vue.reactive({ stream: { id: 'cam1', enabled: true, internal_rtsp_url: 'xiaomi://test-user:cn@192.0.2.1?model=test' }, autoRefresh: false })
  const tree = node('root'), app = renderer.createApp({ setup: () => () => vue.h(module.exports.default, props) })
  app.mount(tree)
  const textOf = el => el.type === '#comment' ? '' : el.text + el.children.map(textOf).join('')
  const find = (el, predicate) => [el, ...el.children.flatMap(child => find(child, predicate))].filter(predicate)
  return { tree, props, timers, text: () => textOf(tree), button: label => find(tree, el => el.tagName === 'BUTTON' && textOf(el) === label)[0],
    tick: async () => { const fn = timers.keys().next().value; timers.delete(fn); fn(); await flush() }, dispose: () => app.unmount() }
}

test('rendered diagnostics expose a scan entry, progressive table, cancellation and explicit application', async () => {
  let reads = 0, saves = 0
  const page = mountRendered({ get: async () => fixture(), startProbe: async () => probe('running', [probeResult()]),
    getProbe: async () => probe(++reads === 1 ? 'running' : 'completed', [probeResult(), probeResult('sd', 'timeout')]),
    setQuality: async () => { saves++; return { ok: true, reconnected: true } },
  })
  const entry = page.button('检测可用档位')
  assert.ok(entry)
  assert.equal(entry.props.disabled, false)
  await entry.props.onClick(); await flush()
  assert.match(page.text(), /1 \/ 10 档已完成/)
  assert.match(page.text(), /2560 × 1440/)
  assert.match(page.text(), /1840 kbps/)
  assert.match(page.text(), /设备未提供/)
  assert.ok(page.button('取消检测'))
  assert.equal(page.button('保存拉流设置并重连').props.disabled, true)
  assert.equal(page.button('应用此档').props.disabled, true)
  await page.tick()
  assert.match(page.text(), /本次未能验证（超时）/)
  await page.tick()
  assert.match(page.text(), /检测完成/)
  assert.equal(page.button('取消检测'), undefined)
  assert.equal(page.button('应用此档').props.disabled, false)
  assert.equal(saves, 0)
  await page.button('应用此档').props.onClick(); await flush()
  assert.equal(saves, 1)
  page.dispose()
})

test('rendered disabled camera explains the enable requirement next to the scan entry', async () => {
  const page = mountRendered({})
  page.props.stream.enabled = false; await flush()
  assert.equal(page.button('检测可用档位').props.disabled, true)
  assert.match(page.text(), /先在摄像头管理中启用/)
  page.dispose()
})

test('quality scan polls progressively and applies the tested options even after draft edits', async () => {
  const calls = []
  let reads = 0
  const page = mount({ get: async () => fixture(),
    startProbe: async (id, options) => { calls.push(['start', id, options]); return probe('queued') },
    getProbe: async () => ++reads === 1 ? probe('running', [probeResult()]) : probe('completed', [probeResult(), probeResult('sd', 'timeout')]),
    setQuality: async (id, settings) => { calls.push(['apply', id, settings]); return { ok: true, reconnected: true } },
  })
  await flush()
  page.state.channel.value = ' 2 '; page.state.subdid.value = 'test-device'
  await page.state.startProbe()
  await page.state.startProbe(); await page.state.applyQuality()
  assert.equal(calls.length, 1, 'no duplicate task or quality change during scanning')
  assert.equal(page.state.probeTask.value.state, 'queued')
  await page.tick()
  assert.equal(page.state.probeTask.value.results.length, 1)
  await page.state.applyProbeResult(page.state.probeTask.value.results[0])
  assert.equal(calls.length, 1)
  page.state.channel.value = '3'; page.state.subdid.value = 'different-device'
  await page.tick()
  assert.equal(page.timers.size, 0, 'terminal tasks stop polling')
  assert.equal(page.state.probeTask.value.results.length, 2)
  assert.match(page.state.candidateStatusLabel('timeout'), /本次未能验证/)
  assert.equal(page.state.formatBitrate(null), '不可用')
  assert.equal(page.state.formatBitrate(null, '设备未提供'), '设备未提供')
  await page.state.applyProbeResult(page.state.probeTask.value.results[0])
  assert.deepEqual(JSON.parse(JSON.stringify(calls)), [
    ['start', 'cam1', { channel: '2', subdid: 'test-device' }],
    ['apply', 'cam1', { subtype: 'hd', channel: '2', subdid: 'test-device' }],
  ])
  assert.equal(page.events.length, 1)
  await flush()
  assert.ok(page.state.diagnostics.value, 'the formal stream is refreshed after application')
  page.dispose()
})

test('poll errors retain results, retry resumes polling, and missing tasks allow a new scan', async () => {
  let fail = true
  const page = mount({ get: async () => fixture(), startProbe: async () => probe('running', [probeResult()]), getProbe: async () => {
    if (fail) throw Object.assign(new Error('任务查询暂不可用'), { status: 502 })
    return probe('running', [probeResult(), probeResult('sd')])
  } })
  await flush(); await page.state.startProbe(); await page.tick()
  assert.match(page.state.probeError.value, /查询暂不可用/)
  assert.equal(page.state.probeTask.value.results.length, 1)
  assert.equal(page.timers.size, 0)
  assert.equal(page.state.probeBusy.value, true, 'unknown server progress must still block quality writes')
  fail = false; await page.state.readProbe()
  assert.equal(page.state.probeTask.value.results.length, 2)
  assert.equal(page.timers.size, 1)
  page.dispose()
  assert.equal(page.timers.size, 0)
  const missing = mount({ get: async () => fixture(), startProbe: async () => probe(), getProbe: async () => { throw Object.assign(new Error('gone'), { status: 404 }) } })
  await flush(); await missing.state.startProbe(); await missing.tick()
  assert.match(missing.state.probeError.value, /失效.*重新检测/)
  assert.equal(missing.state.probeExpired.value, true)
  assert.equal(missing.state.probeBusy.value, false)
  await missing.state.startProbe()
  assert.equal(missing.state.probeExpired.value, false)
  missing.dispose()
})

test('cancel waits for server cleanup and ignores an older running reply', async () => {
  const old = deferred()
  let reads = 0, cancels = 0
  const page = mount({ get: async () => fixture(), startProbe: async () => probe(),
    getProbe: async () => ++reads === 1 ? old.promise : probe(reads === 2 ? 'cancelling' : 'cancelled', [probeResult('', 'cancelled')]),
    cancelProbe: async () => { cancels++; return { ok: true, state: 'cancelling' } },
  })
  await flush(); await page.state.startProbe()
  const pending = page.state.readProbe()
  await page.state.cancelProbe()
  old.resolve(probe('running', [probeResult()])); await pending
  assert.equal(page.state.probeTask.value.state, 'cancelling')
  assert.equal(page.state.probeBusy.value, true)
  await page.tick()
  assert.equal(page.state.probeTask.value.state, 'cancelled')
  assert.equal(page.state.probeBusy.value, false)
  assert.equal(page.timers.size, 0)
  assert.equal(cancels, 1)
  page.dispose()
})

test('camera switch and disposal reject stale task creation, reads and cancellations', async () => {
  for (const operation of ['start', 'read', 'cancel']) {
    const late = deferred()
    const page = mount({ get: async id => fixture(id), startProbe: () => operation === 'start' ? late.promise : Promise.resolve(probe()), getProbe: () => late.promise, cancelProbe: () => late.promise })
    await flush()
    let pending = page.state.startProbe()
    if (operation !== 'start') { await pending; pending = operation === 'read' ? page.state.readProbe() : page.state.cancelProbe() }
    page.props.stream = { ...page.props.stream, id: 'cam2' }
    late.resolve(operation === 'cancel' ? { ok: true, state: 'cancelling' } : probe())
    await pending
    assert.equal(page.state.probeTask.value, null)
    assert.equal(page.timers.size, 0)
    assert.equal(page.state.probeBusy.value, false)
    page.dispose()
  }
  const late = deferred()
  const page = mount({ get: async () => fixture(), startProbe: () => late.promise })
  await flush()
  const pending = page.state.startProbe(); page.dispose(); late.resolve(probe()); await pending
  assert.equal(page.state.probeTask.value, null)
  assert.equal(page.timers.size, 0)
})

test('a late terminal query cannot leave the next scan stuck without polling', async () => {
  const old = deferred()
  let starts = 0, reads = 0
  const page = mount({ get: async () => fixture(), startProbe: async () => ++starts === 1 ? probe('completed') : { ...probe(), probe_id: 'qp_next' },
    getProbe: async () => ++reads === 1 ? old.promise : { ...probe('completed', [probeResult()]), probe_id: 'qp_next' },
  })
  await flush(); await page.state.startProbe()
  const pending = page.state.readProbe()
  await page.state.startProbe()
  assert.equal(page.state.readingProbe.value, false)
  await page.tick()
  assert.equal(page.state.probeTask.value.probe_id, 'qp_next')
  assert.equal(page.state.probeTask.value.state, 'completed')
  old.resolve(probe('completed')); await pending
  assert.equal(page.state.probeTask.value.probe_id, 'qp_next')
  page.dispose()
})

test('disabled and mock cameras do not create pretend probe tasks', async () => {
  let calls = 0
  const page = mount({ get: async () => ({ ...fixture(), mock_mode: true }), startProbe: async () => { calls++; return probe() } })
  await flush(); await page.state.startProbe()
  assert.match(page.state.probeUnavailableReason.value, /演示流/)
  page.props.stream.enabled = false
  await page.state.startProbe()
  assert.match(page.state.probeUnavailableReason.value, /先.*启用/)
  assert.equal(calls, 0)
  page.dispose()
})

test('pending quality requests cannot duplicate or overwrite a newly selected camera', async () => {
  const pending = deferred()
  let calls = 0
  const page = mount({ get: async id => fixture(id), setQuality: () => { calls++; return pending.promise } })
  page.state.quality.value = 'hd'
  const first = page.state.applyQuality()
  await page.state.applyQuality()
  assert.equal(calls, 1)
  page.props.stream = { ...page.props.stream, id: 'cam2' }
  pending.resolve({ ok: true, reconnected: true, subtype: 'hd' })
  await first; await vue.nextTick()
  assert.equal(page.state.message.value, '')
  assert.equal(page.events.length, 0)
  assert.equal(page.state.diagnostics.value.stream_id, 'cam2')
  page.dispose()
})

test('diagnostic refresh clears old healthy samples and reports an unavailable relay truthfully', async () => {
  let calls = 0
  const page = mount({ get: async () => {
    if (++calls === 1) return { ...fixture(), running: true, producers: 1 }
    throw new Error('媒体中转暂不可用')
  } })
  for (let i = 0; i < 8; i++) await Promise.resolve()
  await vue.nextTick()
  assert.equal(page.state.relayState.value.label, 'go2rtc 运行中')
  assert.ok(page.state.sampledAt.value)
  await page.state.refresh()
  assert.equal(page.state.diagnostics.value, null)
  assert.equal(page.state.sampledAt.value, 0)
  assert.equal(page.state.relayState.value.label, '状态读取失败')
  assert.match(page.state.error.value, /媒体中转暂不可用/)
  page.dispose()
})

function mountRelayPage(api, streams = []) {
  const source = readFileSync(new URL('../src/views/StreamRelayView.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'relay-page-test' }).content, { loader: 'ts', format: 'cjs' }).code
  const hooks = [], module = { exports: {} }
  const store = vue.reactive({ activeStreamId: 'cam1', streams, loadStreams: async () => {} })
  vm.runInNewContext(code, { module, exports: module.exports, URL, Error, console, require(id) {
    if (id === 'vue-router') return { useRoute: () => ({ query: {} }) }
    if (id === '../api/client') return { api }
    if (id === '../stores/butler') return { useButlerStore: () => store }
    if (id.endsWith('.vue')) return { default: {} }
    if (id === 'vue') return { ...vue, onMounted() {}, onBeforeUnmount(fn) { hooks.push(fn) } }
    return require(id)
  } })
  const state = module.exports.default.setup({}, { expose() {} })
  return { state, store, dispose: () => hooks.forEach(fn => fn()) }
}
const camera = (id, protocol = 'xiaomi') => ({ id, name: id, internal_rtsp_url: `${protocol}://camera/${id}` })

test('relay settings list only Xiaomi cameras and maintain a valid selection as devices change', () => {
  const page = mountRelayPage({}, [camera('rtsp', 'rtsp'), camera('cam2'), camera('cam3'), { id: 'invalid', internal_rtsp_url: 'invalid' }])
  assert.deepEqual(Array.from(page.state.xiaomiStreams.value, stream => stream.id), ['cam2', 'cam3'])
  assert.equal(page.state.selectedStream.value.id, 'cam2')
  page.state.selectedId.value = 'cam3'
  page.store.streams = [camera('cam2'), camera('cam3')]
  assert.equal(page.state.selectedStream.value.id, 'cam3')
  page.store.streams = [camera('cam2')]
  assert.equal(page.state.selectedStream.value.id, 'cam2')
  page.store.streams = []
  assert.equal(page.state.selectedStream.value, undefined)
  page.dispose()
})

test('relay settings reject old analysis replies and clear metrics on failure or disposal', async () => {
  const old = deferred(), current = deferred()
  let calls = 0
  const page = mountRelayPage({ getAnalyzerStatus: () => ++calls === 1 ? old.promise : current.promise }, [camera('cam1')])
  const first = page.state.load(), second = page.state.load()
  current.resolve({ sessions: { cam1: { status: 'running', has_frame: true } }, instance_id: 'new' })
  await second
  old.resolve({ sessions: { cam1: { status: 'stalled' } }, instance_id: 'old' })
  await first
  assert.equal(page.state.analyzer.value.instance_id, 'new')
  assert.equal(page.state.sessionLabel.value, '运行中')
  page.dispose()
  const failed = mountRelayPage({ getAnalyzerStatus: async () => { throw new Error('分析服务离线') } }, [camera('cam1')])
  failed.state.analyzer.value = { sessions: { cam1: { status: 'running', has_frame: true } } }
  await failed.state.load()
  assert.equal(failed.state.analyzer.value, null)
  assert.match(failed.state.analyzerError.value, /分析服务离线/)
  assert.equal(failed.state.sessionLabel.value, '状态不可用')
  failed.dispose()
  const late = deferred()
  const disposed = mountRelayPage({ getAnalyzerStatus: () => late.promise }, [camera('cam1')])
  const request = disposed.state.load()
  disposed.dispose()
  late.resolve({ sessions: { cam1: { status: 'running', has_frame: true } } })
  await request
  assert.equal(disposed.state.analyzer.value, null)
})
