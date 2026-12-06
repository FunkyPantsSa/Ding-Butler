import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const source = readFileSync(new URL('../src/components/AnalysisConfidenceSettings.vue', import.meta.url), 'utf8')
const code = transformSync(compileScript(parse(source).descriptor, { id: 'analysis-confidence-test' }).content, { loader: 'ts', format: 'cjs' }).code
const deferred = () => { let resolve; const promise = new Promise(r => { resolve = r }); return { promise, resolve } }
const flush = async () => { await new Promise(setImmediate); await vue.nextTick() }
function mount(api) {
  const module = { exports: {} }, mounted = [], unmounted = [], events = []
  vm.runInNewContext(code, { module, exports: module.exports, Error, console, require(id) {
    if (id === '../api/client') return { api }
    if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onBeforeUnmount(fn) { unmounted.push(fn) } }
    return require(id)
  } })
  const state = module.exports.default.setup({}, { expose() {}, emit: (...args) => events.push(args) })
  mounted.forEach(fn => fn())
  return { state, events, dispose: () => unmounted.forEach(fn => fn()) }
}

test('confidence changes preserve the latest notification settings and confirm the saved value', async () => {
  const writes = []
  let latest = { confidence_threshold: 0.5, channels: ['console'], enabled_detectors: ['person', 'fire'], retain_days: 30 }
  const page = mount({ getSettings: async () => latest,
    updateNotificationSettings: async changes => { writes.push(changes); latest = { ...latest, ...changes }; return { ok: true, settings: latest } } })
  await flush()
  assert.equal(page.state.effectiveThreshold.value, 0.5)
  page.state.draftPercent.value = 70
  assert.equal(page.state.dirty.value, true)
  latest.channels = ['feishu']
  await page.state.saveThreshold()
  assert.deepEqual(JSON.parse(JSON.stringify(writes)), [{ confidence_threshold: 0.7 }])
  assert.deepEqual(latest.channels, ['feishu'])
  assert.equal(page.state.effectiveThreshold.value, 0.7)
  assert.equal(page.state.draftPercent.value, 70)
  assert.equal(page.state.saved.value, true)
  assert.equal(page.state.dirty.value, false)
  assert.deepEqual(page.events, [['updated', 0.5], ['updated', 0.7]])
  page.dispose()
})

test('confidence save failures keep the draft and previously saved threshold', async () => {
  const page = mount({ getSettings: async () => ({ confidence_threshold: 0.5 }),
    updateNotificationSettings: async () => { throw new Error('{"error":"保存失败"}') } })
  await flush()
  page.state.draftPercent.value = 85
  await page.state.saveThreshold()
  assert.equal(page.state.effectiveThreshold.value, 0.5)
  assert.equal(page.state.draftPercent.value, 85)
  assert.equal(page.state.saved.value, false)
  assert.equal(page.state.saveError.value, '保存失败')
  page.state.resetDraft()
  assert.equal(page.state.draftPercent.value, 50)
  assert.equal(page.state.dirty.value, false)
  page.dispose()
})

test('configuration loading can retry independently and invalid drafts never reach the API', async () => {
  let reads = 0, writes = 0
  const page = mount({ getSettings: async () => { if (++reads === 1) throw new Error('网络不可用'); return { confidence_threshold: 0.6 } },
    updateNotificationSettings: async () => { writes++; return { ok: true } } })
  await flush()
  assert.equal(page.state.loaded.value, false)
  assert.match(page.state.loadError.value, /网络不可用/)
  await page.state.loadThreshold()
  assert.equal(page.state.loaded.value, true)
  for (const invalid of ['', NaN, -1, 101]) {
    page.state.draftPercent.value = invalid
    assert.equal(page.state.validDraft.value, false)
    await page.state.saveThreshold()
  }
  assert.equal(writes, 0)
  assert.equal(reads, 2)
  assert.equal(page.state.effectiveThreshold.value, 0.6)
  page.dispose()
})

test('pending confidence saves cannot duplicate requests or update the page after leaving', async () => {
  const response = deferred()
  let writes = 0
  const page = mount({ getSettings: async () => ({ confidence_threshold: 0.5 }),
    updateNotificationSettings: () => { writes++; return response.promise } })
  await flush()
  page.state.draftPercent.value = 80
  const pending = page.state.saveThreshold()
  await page.state.saveThreshold()
  assert.equal(writes, 1)
  page.dispose()
  response.resolve({ ok: true, settings: { confidence_threshold: 0.8 } })
  await pending
  assert.equal(writes, 1)
  assert.equal(page.events.length, 1)
})

test('an unconfirmed confidence save never reports success', async () => {
  const page = mount({ getSettings: async () => ({ confidence_threshold: 0.5 }),
    updateNotificationSettings: async () => ({ ok: false }) })
  await flush()
  page.state.draftPercent.value = 75
  await page.state.saveThreshold()
  assert.equal(page.state.saved.value, false)
  assert.equal(page.state.effectiveThreshold.value, 0.5)
  assert.equal(page.state.draftPercent.value, 75)
  assert.match(page.state.saveError.value, /未确认保存成功/)
  page.dispose()
})
