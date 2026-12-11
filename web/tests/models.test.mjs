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
const clone = (value) => JSON.parse(JSON.stringify(value))
const deferred = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}
function fixture(overrides = {}) {
  return {
    environment: { system: 'Darwin', architecture: 'arm64', providers: ['CoreMLExecutionProvider', 'CPUExecutionProvider'], recommended_profile: 'macos', model_dir: '/models' },
    selected_profile: 'macos',
    profiles: [{ id: 'macos', label: 'macOS', description: 'FP32' }, { id: 'linux', label: 'Linux', description: 'UINT8' }, { id: 'fp32', label: '通用 · FP32', description: 'FP32' }],
    models: [
      { id: 'person_pet', name: '人员宠物', filename: 'yolov8n.onnx', downloadable: true, installed: false, size_bytes: 0, variant: 'fp32', source: 'https://example.org/model.onnx', sha256: 'fixed-hash', download_size_bytes: 12000, license: 'AGPL-3.0' },
      { id: 'pose', name: '姿态', filename: 'yolov8n-pose.onnx', downloadable: true, installed: false, size_bytes: 0, variant: 'fp32', source: 'https://example.org/pose.onnx', sha256: 'fixed-hash', download_size_bytes: 15000, license: 'AGPL-3.0' },
      { id: 'fire', name: '烟火', filename: 'fire.onnx', downloadable: false, installed: false, size_bytes: 0, variant: '', source: '', sha256: '', download_size_bytes: 0, license: '', manual_reason: '手动准备' },
    ],
    jobs: [],
    ...overrides,
  }
}
function job(overrides = {}) {
  return { id: 'job-1', model_id: 'pose', profile: 'macos', variant: 'fp32', status: 'downloading', downloaded_bytes: 50, total_bytes: 100, error: '', filename: 'yolov8n-pose.onnx', created_at: 1, updated_at: 1, ...overrides }
}
function mount(api, confirm = () => true) {
  const hooks = { mounted: [], unmounted: [] }
  const timers = new Map()
  let timerId = 0
  const source = readFileSync(root + 'src/views/ModelsView.vue', 'utf8')
  const compiled = compileScript(parse(source).descriptor, { id: 'model-test' }).content
  const code = transformSync(compiled, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, {
    module, exports: module.exports,
    require(id) {
      if (id === '../api/client') return { api }
      if (id === 'vue') return {
        ...vue,
        onMounted(fn) { hooks.mounted.push(fn) },
        onUnmounted(fn) { hooks.unmounted.push(fn) },
      }
      return require(id)
    },
    setTimeout(fn) { const id = ++timerId; timers.set(id, fn); return id },
    clearTimeout(id) { timers.delete(id) },
    window: { confirm }, console, URL, AbortController,
  })
  const state = module.exports.default.setup({}, { expose() {} })
  return { state, hooks, timers, unmount: () => hooks.unmounted.forEach(fn => fn()) }
}

test('model profile responses cannot overwrite newer selection and unmount aborts reads', async () => {
  const old = deferred(), fresh = deferred(), late = deferred()
  const signals = []
  const page = mount({ getAnalyzerModels(profile, signal) { signals.push(signal); return profile === 'auto' ? old.promise : profile === 'linux' ? fresh.promise : late.promise } })
  const first = page.state.load()
  page.state.profile.value = 'linux'
  const second = page.state.load()
  assert.equal(signals[0].aborted, true)
  fresh.resolve(fixture({ selected_profile: 'linux' }))
  await second
  old.resolve(fixture())
  await first
  assert.equal(page.state.catalog.value.selected_profile, 'linux')
  page.state.profile.value = 'windows'
  const third = page.state.load()
  page.unmount()
  assert.equal(signals[2].aborted, true)
  late.resolve(fixture({ selected_profile: 'windows' }))
  await third
  assert.equal(page.state.catalog.value.selected_profile, 'linux')
  assert.equal(page.timers.size, 0)
})

test('existing background tasks resume polling, failed polls keep retrying, completion stops polling', async () => {
  let calls = 0
  const page = mount({ getAnalyzerModels: async () => {
    calls++
    if (calls === 2) throw new Error('temporary offline')
    return fixture({ jobs: [job({ status: calls >= 3 ? 'completed' : 'downloading' })] })
  } })
  await page.state.load()
  assert.equal(page.state.hasActiveJobs.value, true)
  assert.equal(page.timers.size, 1)
  await page.state.load(true)
  assert.match(page.state.error.value, /temporary offline/)
  assert.equal(page.timers.size, 1)
  await page.state.load(true)
  assert.equal(page.state.error.value, '')
  assert.equal(page.state.hasActiveJobs.value, false)
  assert.equal(page.timers.size, 0)
  page.unmount()
})

test('bulk download skips manual, installed and active models and uses the selected profile', async () => {
  const payloads = []
  const data = fixture()
  data.models[0].installed = true
  const page = mount({
    getAnalyzerModels: async () => data,
    downloadAnalyzerModels: async (...args) => { payloads.push(args); return { jobs: [job({ status: 'queued' })], skipped: [] } },
  })
  await page.state.load()
  page.state.profile.value = 'linux'
  await page.state.downloadMissing()
  assert.equal(payloads.length, 1)
  assert.equal(payloads[0][0], 'linux')
  assert.deepEqual(clone(payloads[0][1]), ['pose'])
  assert.equal(payloads[0][2], false)
  page.state.catalog.value.jobs = [job()]
  assert.equal(page.state.missingModels.value.length, 0)
  assert.equal(page.state.modelBusy('pose'), true)
  assert.equal(page.state.submitting.value, false)
  page.unmount()
})

test('replacing a local model requires confirmation and explicitly sets force', async () => {
  let confirmed = false
  const calls = []
  const data = fixture()
  data.models[1] = { ...data.models[1], installed: true, installed_variant: 'local' }
  const page = mount({ getAnalyzerModels: async () => data, downloadAnalyzerModels: async (...args) => { calls.push(args); return { jobs: [], skipped: ['pose'] } } }, () => confirmed)
  await page.state.load()
  await page.state.downloadModel(page.state.catalog.value.models[1])
  assert.equal(calls.length, 0)
  confirmed = true
  await page.state.downloadModel(page.state.catalog.value.models[1])
  assert.equal(calls.length, 1)
  assert.equal(calls[0][2], true)
  page.unmount()
})

test('failed submission stays visible after recovery and cannot create a false success', async () => {
  const page = mount({ getAnalyzerModels: async () => fixture(), downloadAnalyzerModels: async () => { throw new Error('{"error":"model directory is read-only"}') } })
  await page.state.load()
  await page.state.downloadMissing()
  assert.match(page.state.error.value, /model directory is read-only/)
  assert.equal(page.state.feedback.value, '')
  assert.equal(page.state.catalog.value.models[0].installed, false)
  assert.equal(page.state.submitting.value, false)
  page.unmount()
})

test('duplicate downloads are blocked while submitting and unmount aborts pending actions', async () => {
  const pending = deferred()
  let count = 0, signal
  const page = mount({
    getAnalyzerModels: async () => fixture(),
    downloadAnalyzerModels: (profile, ids, force, requestSignal) => { count++; signal = requestSignal; return pending.promise },
  })
  await page.state.load()
  const action = page.state.downloadMissing()
  await page.state.downloadMissing()
  assert.equal(count, 1)
  assert.equal(page.state.modelBusy('pose'), true)
  page.unmount()
  assert.equal(signal.aborted, true)
  pending.resolve({ jobs: [job()], skipped: [] })
  await action
  assert.equal(page.state.feedback.value, '')
  assert.equal(page.timers.size, 0)
})

test('partial reload failures are reported and active downloads block reload', async () => {
  let calls = 0
  const page = mount({ getAnalyzerModels: async () => fixture(), reloadAnalyzerModels: async () => { calls++; return { ok: false, reloaded: 1, failed: [{ stream_id: 'cam2', error: 'unavailable' }] } } })
  await page.state.load()
  page.state.catalog.value.jobs = [job()]
  await page.state.reloadModels()
  assert.equal(calls, 0)
  page.state.catalog.value.jobs = []
  await page.state.reloadModels()
  assert.equal(calls, 1)
  assert.match(page.state.error.value, /cam2：unavailable/)
  assert.equal(page.state.feedback.value, '')
  assert.equal(page.state.reloading.value, false)
  page.unmount()
})

test('saving mixed inference devices applies the persisted preferences to active sessions', async () => {
  const actions = []
  const modelCatalog = fixture({ devices: { default_device: 'auto', model_devices: {} } })
  const page = mount({
    getAnalyzerModels: async () => modelCatalog,
    saveAnalyzerModelDevices: async settings => {
      actions.push(clone(settings))
      return { default_device: 'gpu', model_devices: { pose: 'cpu' } }
    },
    reloadAnalyzerModels: async () => {
      actions.push('reload')
      return { ok: true, reloaded: 3, failed: [] }
    },
  })
  await page.state.load()
  page.state.deviceDraft.value.default_device = 'gpu'
  page.state.deviceDraft.value.model_devices.pose = 'cpu'
  assert.equal(page.state.devicesChanged.value, true)
  await page.state.saveDevices()
  assert.deepEqual(actions, [{ default_device: 'gpu', model_devices: { person_pet: 'auto', pose: 'cpu', fire: 'auto' } }, 'reload'])
  assert.equal(page.state.devicesChanged.value, false)
  assert.match(page.state.feedback.value, /已重载 3 个分析会话/)
  page.unmount()
})

test('model links reject unsafe protocols and progress handles overrun', () => {
  const page = mount({})
  assert.equal(page.state.safeSource('javascript:alert(1)'), undefined)
  assert.equal(page.state.safeSource('http://127.0.0.1/internal'), undefined)
  assert.equal(page.state.safeSource('https://huggingface.co/model'), 'https://huggingface.co/model')
  assert.equal(page.state.percent(job({ downloaded_bytes: 120, total_bytes: 100 })), 100)
  assert.equal(page.state.formatBytes(1024), '1.0 KiB')
  page.unmount()
})


test('generic FP32 preset can be selected and failed replacement retries still require force confirmation', async () => {
  const calls = []
  let confirms = 0
  const data = fixture({ selected_profile: 'fp32', jobs: [job({ status: 'failed', variant: 'fp32', error: 'checksum mismatch' })] })
  data.models[1] = { ...data.models[1], installed: true, installed_variant: 'uint8' }
  const page = mount({
    getAnalyzerModels: async () => data,
    downloadAnalyzerModels: async (...args) => { calls.push(args); return { jobs: [job({ status: 'queued' })], skipped: [] } },
  }, () => { confirms++; return true })
  page.state.profile.value = 'fp32'
  await page.state.load()
  assert.equal(page.state.selectedDescription.value, 'FP32')
  await page.state.downloadModel(page.state.catalog.value.models[1])
  assert.equal(confirms, 1)
  assert.equal(calls[0][0], 'fp32')
  assert.equal(calls[0][2], true)
  page.unmount()
})
