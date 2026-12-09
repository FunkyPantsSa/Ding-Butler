import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { createSourceLoader } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const source = readFileSync(new URL('../src/views/AlertRulesView.vue', import.meta.url), 'utf8')
const code = transformSync(compileScript(parse(source).descriptor, { id: 'alert-rules-test' }).content, { loader: 'ts', format: 'cjs' }).code
const plain = value => JSON.parse(JSON.stringify(value))
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }
const capabilities = [
  { id: 'PET', label: '宠物', spatial: true, supports: ['track', 'zone_transition', 'dwell'], status: 'available' },
  { id: 'SCREAM', label: '尖叫声', spatial: false, supports: ['detection', 'window_count'], status: 'model_missing', reason: '未加载音频模型' },
  { id: 'FIRE', label: '明火', spatial: true, supports: ['detection', 'window_count', 'zone'], status: 'available' },
  { id: 'POSE', label: '人体姿态', spatial: true, supports: ['track', 'zone_transition', 'dwell'], status: 'available' },
]
function definition() { return { schema_version: 1, name: '猫咪离开阳台', enabled: true, scope: { stream_ids: ['cam-a'], modes: ['pet'], schedule: { start: '22:00', end: '07:00', timezone: 'Asia/Shanghai' } }, when: { event: 'zone.exited', entity: { capability: 'PET', attributes: { species: 'cat' } }, zone_id: 'zone-balcony', confidence_threshold: .6, confirmation: { inside_hits: 2, outside_hits: 2, lost_grace_ms: 2000, max_observation_gap_ms: 2000 } }, then: { event_type: 'zone_exit', severity: 'medium', channels: 'inherit', deduplication: 'once_per_visit', cooldown_seconds: 0 } } }
function rule() { return { id: 'ar-cat', revision: 3, definition: definition(), summary: '猫确认离开阳台时告警', runtime_status: 'available' } }
function mount(overrides = {}, clientOverrides = {}) {
  const hooks = { mounted: [], unmounted: [] }, calls = []
  const api = { getStreams: async () => ({ streams: [{ id: 'cam-a', name: '客厅' }] }), getCalibrations: async () => ({ items: [{ stream_id: 'cam-a', stale: false, calibration: { polygons: { custom: [{ id: 'zone-balcony', name: '阳台', enabled: true, points: [[0, 0], [1, 0], [1, 1]] }] } } }] }), ...clientOverrides }
  const rulesAPI = { list: async () => ({ rules: [rule()] }), capabilities: async () => ({ capabilities, confidence_threshold: .5 }), validate: async body => { calls.push(['validate', plain(body)]); return { valid: true, summary: '服务器生成的规则摘要', errors: [], warnings: [] } }, create: async body => { calls.push(['create', plain(body)]); return { ...rule(), id: 'ar-new', revision: 1, definition: body } }, update: async (id, revision, body) => { calls.push(['update', id, revision, plain(body)]); return { ...rule(), revision: revision + 1, definition: body } }, archive: async (id, revision) => { calls.push(['archive', id, revision]); return { deleted: true } }, simulate: async (...args) => { calls.push(['simulate', ...args]); return { matches: [], steps: [], history_incomplete: true, limitations: ['历史观测不完整'], observation_count: 0 } }, ...overrides }
  const module = { exports: {} }
  vm.runInNewContext(code, { module, exports: module.exports, console, AbortController, window: { confirm: () => true }, require(id) {
    if (id === 'vue') return { ...vue, onActivated() {}, onMounted: fn => hooks.mounted.push(fn), onUnmounted: fn => hooks.unmounted.push(fn) }
    if (id === '../api/client') return { api }
    if (id === '../api/alertRules') return { alertRulesAPI: rulesAPI }
    if (id === 'vue-router') return { onBeforeRouteLeave() {}, RouterLink: {} }
    return require(id)
  } })
  const state = module.exports.default.setup({}, { expose() {} })
  return { state, calls, load: () => hooks.mounted[0](), dispose: () => hooks.unmounted.forEach(fn => fn()) }
}

test('cat exit form saves zone, debounce, mode and schedule contract after backend validation', async () => {
  const page = mount(); await page.load(); page.state.openEdit(page.state.records.value[0]); await flush()
  assert.equal(page.state.selectedZones.value[0].id, 'zone-balcony'); assert.equal(page.state.editingRevision.value, 3)
  page.state.draft.name = '猫离开阳台时通知'; await page.state.validateRule()
  assert.equal(page.state.validation.value.summary, '服务器生成的规则摘要'); await page.state.saveRule()
  const update = page.calls.find(call => call[0] === 'update')
  assert.deepEqual(update.slice(1, 3), ['ar-cat', 3]); assert.deepEqual(update[3], { ...definition(), name: '猫离开阳台时通知' })
  assert.equal(page.state.records.value[0].revision, 4); assert.equal(page.state.editing.value, false); page.dispose()
})
test('audio and untracked fire signals cannot retain a zone transition', async () => {
  const page = mount(); await page.load(); page.state.openNew('zone.entered'); await flush()
  for (const capability of ['SCREAM', 'FIRE']) {
    page.state.draft.trigger = 'zone.entered'; page.state.draft.capability = capability; page.state.changeCapability()
    assert.equal(page.state.draft.trigger, 'detection.match'); assert.equal(page.state.buildDefinition().when.zone_id, undefined)
    assert.equal(page.state.buildDefinition().when.entity.attributes, undefined)
  }
  page.dispose()
})
test('revision conflicts preserve the draft and prohibit silent overwrite', async () => {
  let updates = 0
  const page = mount({ update: async () => { updates++; throw Object.assign(new Error('修订冲突'), { status: 409 }) } }); await page.load()
  page.state.openEdit(page.state.records.value[0]); await flush(); page.state.draft.name = '我的修改'
  await page.state.saveRule(); await page.state.saveRule()
  assert.equal(updates, 1); assert.equal(page.state.conflicted.value, true); assert.equal(page.state.draft.name, '我的修改')
  assert.equal(page.state.records.value[0].revision, 3); assert.equal(page.state.editing.value, true); page.dispose()
})
test('stale validation cannot submit an edited rule', async () => {
  let resolve
  const page = mount({ validate: () => new Promise(done => { resolve = done }) }); await page.load()
  page.state.openNew(); await flush(); page.state.draft.zoneId = 'zone-balcony'
  const pending = page.state.saveRule(); page.state.draft.name = '校验期间修改的新名称'
  resolve({ valid: true, errors: [], summary: '旧草稿摘要' }); await pending
  assert.equal(page.calls.some(call => call[0] === 'create'), false); assert.equal(page.state.validation.value, null); assert.equal(page.state.editing.value, true); page.dispose()
})
test('closing an editor during validation cancels the pending save before any mutation', async () => {
  for (const existing of [false, true]) {
    let resolve
    const page = mount({ validate: () => new Promise(done => { resolve = done }) }); await page.load()
    if (existing) page.state.openEdit(page.state.records.value[0]); else page.state.openNew()
    await flush()
    const pending = page.state.saveRule()
    page.state.closeEditor()
    assert.equal(page.state.editing.value, false)
    resolve({ valid: true, errors: [], summary: '已关闭的草稿' }); await pending
    assert.equal(page.calls.some(call => ['create', 'update'].includes(call[0])), false)
    assert.equal(page.state.records.value[0].revision, 3)
    assert.equal(page.state.validation.value, null)
    assert.equal(page.state.validating.value, false)
    page.dispose()
  }
})

test('reopening the same rule invalidates prior validation even when no draft fields changed', async () => {
  const replies = []
  const page = mount({ validate: () => new Promise((resolve, reject) => replies.push({ resolve, reject })) }); await page.load()
  page.state.openEdit(page.state.records.value[0]); await flush()
  const old = page.state.saveRule()
  page.state.closeEditor()
  page.state.openEdit(page.state.records.value[0]); await flush()
  assert.equal(page.state.validating.value, false)
  const fresh = page.state.saveRule()
  assert.equal(replies.length, 2)
  replies[0].resolve({ valid: true, errors: [], summary: '旧编辑器' }); await old
  assert.equal(page.calls.some(call => call[0] === 'update'), false)
  assert.equal(page.state.validating.value, true, 'an old completion cannot unlock the active validation')
  replies[1].resolve({ valid: true, errors: [], summary: '当前编辑器' }); await fresh
  assert.equal(page.calls.filter(call => call[0] === 'update').length, 1)
  assert.equal(page.state.records.value[0].revision, 4)
  page.dispose()
})

test('late validation errors from a dismissed editor cannot appear in a new draft', async () => {
  let reject
  const page = mount({ validate: () => new Promise((_, no) => { reject = no }) }); await page.load()
  page.state.openNew(); await flush()
  const pending = page.state.saveRule()
  page.state.closeEditor(); page.state.openNew(); await flush()
  reject(new Error('旧草稿校验失败')); await pending
  assert.equal(page.state.saveError.value, '')
  assert.equal(page.state.validation.value, null)
  assert.equal(page.state.editing.value, true)
  assert.equal(page.state.validating.value, false)
  page.dispose()
})

test('copy creates a separate rule and archival retains the source rule', async () => {
  const page = mount(); await page.load(); page.state.copyRule(page.state.records.value[0]); await flush()
  assert.equal(page.state.editingId.value, ''); assert.match(page.state.draft.name, /副本/); await page.state.saveRule()
  assert.equal(page.state.records.value.length, 2); assert.equal(page.state.records.value.some(item => item.id === 'ar-cat'), true)
  page.state.archiveTarget.value = page.state.records.value.find(item => item.id === 'ar-new'); await page.state.archiveRule()
  assert.deepEqual(page.calls.find(call => call[0] === 'archive'), ['archive', 'ar-new', 1]); assert.equal(page.state.records.value.length, 1); page.dispose()
})
test('history simulation bounds its range and displays incomplete data', async () => {
  const page = mount(); await page.load(); page.state.openSimulation(page.state.records.value[0])
  page.state.simulationFrom.value = '2026-12-01T00:00'; page.state.simulationTo.value = '2026-12-03T00:00'; await page.state.runSimulation()
  assert.match(page.state.simulationError.value, /24 小时/); assert.equal(page.calls.some(call => call[0] === 'simulate'), false)
  page.state.simulationTo.value = '2026-12-01T01:00'; await page.state.runSimulation()
  assert.equal(page.state.simulation.value.history_incomplete, true); assert.deepEqual(Array.from(page.state.simulation.value.limitations), ['历史观测不完整']); page.dispose()
})
test('rule HTTP methods retain field errors, revision, escaped IDs and simulation bounds', async () => {
  const calls = []
  const loader = createSourceLoader({ fetch: async (url, init) => { calls.push({ url, init }); if (calls.length === 1) return { ok: false, status: 400, text: async () => JSON.stringify({ error: '字段错误', errors: [{ field: 'when.zone_id', message: '区域不存在' }] }) }; return { ok: true, json: async () => ({}) } } })
  const { alertRulesAPI } = loader.load('src/api/alertRules.ts')
  await assert.rejects(alertRulesAPI.create(definition()), error => error.status === 400 && error.errors[0].field === 'when.zone_id')
  await alertRulesAPI.update('a/b', 7, definition()); await alertRulesAPI.archive('a/b', 7); await alertRulesAPI.simulate('a/b', 1000, 2000)
  assert.equal(calls[1].url, '/api/alert-rules/a%2Fb'); assert.equal(JSON.parse(calls[1].init.body).revision, 7)
  assert.equal(calls[2].url, '/api/alert-rules/a%2Fb?revision=7'); assert.deepEqual(JSON.parse(calls[3].init.body), { from: 1000, to: 2000, limit: 1000 })
  assert.equal(calls.every(call => call.init.credentials === 'include'), true)
})

test('the rendered rule list explains paused capabilities and keeps new and legacy navigation visible', async () => {
  const { renderToString } = require('@vue/server-renderer')
  const inline = transformSync(compileScript(parse(source).descriptor, { id: 'alert-rules-render', inlineTemplate: true }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  const paused = { ...rule(), runtime_status: 'model_missing', reason: '宠物检测模型未加载' }
  vm.runInNewContext(inline, { module, exports: module.exports, console, require(id) {
    if (id === 'vue') return { ...vue, onMounted: fn => vue.onServerPrefetch(fn) }
    if (id === '../api/client') return { api: { getStreams: async () => ({ streams: [{ id: 'cam-a', name: '客厅摄像头' }] }), getCalibrations: async () => ({ items: [] }) } }
    if (id === '../api/alertRules') return { alertRulesAPI: { list: async () => ({ rules: [paused] }), capabilities: async () => ({ capabilities, confidence_threshold: .5 }) } }
    if (id === 'vue-router') return { onBeforeRouteLeave() {}, RouterLink: { props: ['to'], setup(props, { slots }) { return () => vue.h('a', { href: props.to }, slots.default?.()) } } }
    return require(id)
  } })
  const html = await renderToString(vue.createSSRApp(module.exports.default))
  assert.match(html, /猫咪离开阳台/)
  assert.match(html, /宠物检测模型未加载/)
  assert.match(html, /模型未加载/)
  assert.match(html, /确认离开区域 · 客厅摄像头 · 修订 3/)
  assert.match(html, /href="\/alerts"/)
  assert.match(html, /新建规则/)
  assert.doesNotMatch(html, /\[object Object\]/)
})

test('name edits preserve every camera, mode and the original IANA timezone', async () => {
  const original = { ...rule(), definition: { ...definition(), scope: { stream_ids: ['cam-a', 'cam-b'], modes: ['home', 'night'], schedule: { start: '21:15', end: '06:45', timezone: 'America/New_York' } }, when: { event: 'detection.match', entity: { capability: 'PET', attributes: { species: 'cat' } }, confidence_threshold: .6 } } }
  const page = mount({ list: async () => ({ rules: [original] }) }); await page.load()
  page.state.openEdit(page.state.records.value[0]); await flush(); page.state.draft.name = '修改展示名称'
  await page.state.saveRule()
  const saved = page.calls.find(call => call[0] === 'update')[3]
  assert.deepEqual(saved.scope, original.definition.scope)
  assert.equal(saved.name, '修改展示名称')
  page.dispose()
})

test('late revision reload cannot overwrite a newer editor or edits made while reading', async () => {
  let resolve
  const page = mount({ get: () => new Promise(done => { resolve = done }) }); await page.load()
  page.state.openEdit(page.state.records.value[0]); await flush()
  const pending = page.state.reloadEditing()
  page.state.openNew(); await flush(); page.state.draft.name = '新规则的草稿'
  resolve({ ...rule(), revision: 8 }); await pending
  assert.equal(page.state.editingId.value, '')
  assert.equal(page.state.draft.name, '新规则的草稿')
  page.state.openEdit(page.state.records.value[0]); await flush()
  const second = page.state.reloadEditing(); page.state.draft.name = '读取期间修改'
  resolve({ ...rule(), revision: 9 }); await second
  assert.equal(page.state.draft.name, '读取期间修改')
  assert.equal(page.state.editingRevision.value, 3)
  page.dispose()
})

test('archive revision conflict preserves the rule and failed request never shows success', async () => {
  const page = mount({ archive: async () => { throw Object.assign(new Error('修订冲突'), { status: 409 }) } }); await page.load()
  page.state.archiveTarget.value = page.state.records.value[0]; await page.state.archiveRule()
  assert.equal(page.state.records.value.length, 1)
  assert.equal(page.state.records.value[0].revision, 3)
  assert.match(page.state.actionError.value, /刷新列表/)
  assert.equal(page.state.message.value, '')
  assert.equal(page.state.archiveTarget.value, null)
  page.dispose()
})

test('camera-scoped capabilities discard a late reply from an earlier selection', async () => {
  const replies = new Map()
  const page = mount({ capabilities: id => id ? new Promise(done => replies.set(id, done)) : Promise.resolve({ capabilities, confidence_threshold: .5 }) })
  await page.load(); page.state.openNew()
  page.state.draft.streamId = 'cam-b'; page.state.changeStream()
  replies.get('cam-b')({ capabilities: capabilities.map(item => ({ ...item, status: 'disabled', reason: 'B 已关闭检测器' })), confidence_threshold: .7 })
  await flush()
  replies.get('cam-a')({ capabilities, confidence_threshold: .5 }); await flush()
  assert.equal(page.state.confidenceFloor.value, .7)
  assert.equal(page.state.selectedCapability.value.status, 'disabled')
  assert.equal(page.state.selectedCapability.value.reason, 'B 已关闭检测器')
  assert.equal(page.state.draft.streamId, 'cam-b')
  page.dispose()
})

test('editing a rule that inherits confidence preserves inheritance instead of submitting an invalid zero threshold', async () => {
  const inherited = { ...rule(), definition: { ...definition(), when: { ...definition().when, confidence_threshold: 0 } } }
  const page = mount({ list: async () => ({ rules: [inherited] }) }); await page.load()
  page.state.openEdit(page.state.records.value[0]); await flush()
  assert.equal(page.state.draft.inheritConfidence, true)
  assert.equal(page.state.draft.confidence, .5)
  page.state.draft.name = '修改继承门槛规则名称'
  await page.state.saveRule()
  assert.equal(page.calls.find(call => call[0] === 'update')[3].when.confidence_threshold, 0)
  page.dispose()
})

test('draft preview uses unsaved edits and discards results after the draft changes', async () => {
  let finish
  let sent
  const page = mount({ simulateDraft: (definition, from, to) => { sent = { definition: plain(definition), from, to }; return new Promise(resolve => { finish = resolve }) } })
  await page.load()
  page.state.openNew('window.count_reached')
  await flush()
  page.state.draft.enabled = false
  page.state.draft.minHits = 3
  await page.state.openDraftSimulation()
  const running = page.state.runSimulation()
  assert.equal(sent.definition.enabled, false)
  assert.deepEqual(sent.definition.when.window, { window_ms: 6000, min_hits: 3, trigger_mode: 'threshold_crossing', count_scope: 'camera' })
  page.state.draft.minHits = 4
  finish({ matches: [{}] })
  await running
  assert.equal(page.state.simulation.value, null)
  assert.equal(page.calls.some(call => call[0] === 'create' || call[0] === 'update'), false)
  page.dispose()
})


const frameCapabilities = capabilities.map(item => item.id === 'PET' ? {
  ...item,
  frame_triggers: ['detection.match', 'window.count_reached', 'presence.started', 'zone.visit_recorded',
    'zone.entered', 'zone.exited', 'zone.dwell_threshold', 'presence.accumulated_dwell'],
  streams: [{ stream_id: 'cam-a', status: 'available', analysis_frame_version: 0 }],
} : item)

test('V2 templates use advertised frame triggers and record-only validation sends no alert fields', async () => {
  const page = mount({ capabilities: async () => ({ capabilities: frameCapabilities, confidence_threshold: .5 }) })
  await page.load()
  page.state.openNew('zone.visit_recorded', 'PET', '记录阳台停留')
  await flush()
  const draft = page.state.draft
  draft.zoneId = 'zone-balcony'
  draft.species = 'cat'
  draft.graceSeconds = 3
  assert.equal(page.state.statisticsScope.value, 'track')
  assert.match(page.state.frameSourceWarning.value, /未提供完整采样帧/)
  await page.state.saveRule()
  const submitted = page.calls.find(call => call[0] === 'create')[1]
  assert.equal(submitted.schema_version, 2)
  assert.equal(submitted.when.statistics_scope, 'track')
  assert.equal(submitted.when.confirmation.lost_grace_ms, 3000)
  assert.deepEqual(submitted.then, { action: 'record_only' })
  assert.equal(submitted.when.duration_ms, undefined)
  page.dispose()
})

test('editing V2 keeps its schema and fields while old rules keep their original engine', async () => {
  const existing = {
    ...rule(),
    definition: {
      ...definition(),
      schema_version: 2,
      when: { ...definition().when, event: 'presence.accumulated_dwell', statistics_scope: 'overall',
        accumulation_window_ms: 3600000, duration_ms: 600000 },
      then: { ...definition().then, action: 'record_and_alert', deduplication: 'rule_zone' },
    },
  }
  const page = mount({ capabilities: async () => ({ capabilities: frameCapabilities, confidence_threshold: .5 }) })
  await page.load()
  page.state.openEdit(existing)
  await flush()
  assert.equal(page.state.draft.accumulationSeconds, 3600)
  assert.equal(page.state.draft.durationSeconds, 600)
  assert.equal(page.state.statisticsScope.value, 'overall')
  page.state.draft.name = '调整累计规则名称'
  await page.state.saveRule()
  assert.deepEqual(page.calls.find(call => call[0] === 'update')[3], { ...existing.definition, name: '调整累计规则名称' })
  page.state.openEdit(rule())
  await flush()
  assert.equal(page.state.buildDefinition().schema_version, 1)
  assert.equal(page.state.supportedTriggers.value.includes('presence.started'), false)
  page.dispose()
})
