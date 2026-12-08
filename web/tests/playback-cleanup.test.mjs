import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, compileTemplate, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { renderToString } from '@vue/server-renderer'
import { loadTypeScript, requireViewModule } from './source-loader.mjs'
const require = createRequire(import.meta.url)
const plain = value => JSON.parse(JSON.stringify(value))
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const storageStatus = (overrides = {}) => ({ storage_mode: 's3', archive_retention_days: 7, local_cache_minutes: 120, archived_count: 4, pending_count: 3, unavailable_count: 0, archived_bytes: 4096, ...overrides })
const job = (overrides = {}) => ({ id: 'cleanup-1', state: 'queued', stream_id: 'cam1', retain_hours: 168, before_ms: 123, created_at: 1700000000000, updated_at: 1700000000000, finished_at: 0, total_count: 5, processed_count: 0, remaining_count: 5, deleted_count: 0, deleted_refs: 0, skipped_count: 0, failed_count: 0, freed_bytes: 0, ...overrides })
const finishedJob = (overrides = {}) => job({ state: 'completed', processed_count: 5, remaining_count: 0, deleted_count: 5, updated_at: 1700000005000, finished_at: 1700000005000, ...overrides })
const plan = () => ({ preview_token: 'test-single-use', expires_at: Date.now() + 60000, retain_hours: 168, stream_id: 'cam1', before_ms: 123, candidates_count: 5, protected_count: 2, size_bytes: 4096, partial: false })
const allPlan = (count = 1201) => ({ ...plan(), candidates_count: count, all_batches: true })
const setRetentionHours = (page, hours) => { page.state.cleanupRetainUnit.value = 'hours'; page.state.cleanupRetainValue.value = hours }
const confirmPlan = (page, preview = plan()) => { page.state.recordingCleanupPreview.value = preview; page.state.recordingCleanupConfirmed.value = true }
function mount(apiOverrides = {}, componentProps = { streamId: 'cam1' }, ready = true) {
  const source = readFileSync(new URL('../src/components/RecordingManagementPanel.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'cleanup' }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, hooks = [], mounted = [], emitted = [], timers = new Map()
  let nextTimer = 0
  const setTimeout = (fn, delay) => { const id = ++nextTimer; timers.set(id, { fn, delay }); return id }
  const clearTimeout = id => timers.delete(id)
  const api = { getSegments: async () => ({ segments: [] }), getEvents: async () => ({ events: [] }), getRecordingStorage: async () => storageStatus(), getRecordingCleanupJobs: async () => ({ items: [] }), cleanupRecordings: async () => { throw new Error('the UI must never execute synchronous cleanup') }, ...apiOverrides }
  vm.runInNewContext(code, { module, exports: module.exports, console, URL, AbortController, window: { setTimeout, clearTimeout }, setTimeout, clearTimeout,
    require(id) {
      if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onUnmounted(fn) { hooks.push(fn) } }
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => vue.reactive({ activeStreamId: 'cam1', streams: [{ id: 'cam1', name: 'Camera' }], events: [] }) }
      return requireViewModule(id)
    }
  })
  const props = vue.reactive(componentProps)
  const state = module.exports.default.setup(props, { expose() {}, emit(event) { emitted.push(event) } })
  // Most unit cases start after an already successful empty-list read; recovery tests start uninitialized.
  state.recordingJobsLoaded.value = ready
  return { state, props, api, emitted, mounted, timers, dispose: () => hooks.forEach(fn => fn()), async poll() { const [id, timer] = timers.entries().next().value || []; assert.ok(timer, 'a status-only poll must be scheduled'); timers.delete(id); await timer.fn() } }
}

test('local recording retention validates minutes and updates the saved state immediately', async () => {
  const writes = []
  const page = mount({ saveRecordingCache: async minutes => {
    writes.push(minutes)
    return { local_cache_minutes: minutes, local_cache_managed_by_unified: true }
  } })
  await page.state.loadRecordingStorage()
  assert.equal(page.state.cacheMinutes.value, 120)
  for (const invalid of [9, 30.5, 525601, '']) {
    page.state.cacheMinutes.value = invalid
    await page.state.saveRecordingCache()
  }
  assert.deepEqual(writes, [])
  page.state.cacheMinutes.value = 30
  await page.state.saveRecordingCache()
  assert.deepEqual(writes, [30])
  assert.equal(page.state.recordingStorage.value.local_cache_minutes, 30)
  assert.match(page.state.cacheSaveMessage.value, /统一自动清理关闭/)
  assert.equal(page.state.cacheMinutesChanged.value, false)
  page.dispose()
})

test('storage recording task panel only reloads status when requested in manual mode', async () => {
  let reads = 0
  const page = mount({ getRecordingCleanupJobs: async () => { reads++; return { items: [job({ state: 'running' })] } } }, { manualRefresh: true })
  await page.mounted[0]()
  assert.equal(reads, 1)
  assert.equal(page.timers.size, 0)
  await page.state.loadRecordingCleanupJobs()
  assert.equal(reads, 2)
  assert.equal(page.timers.size, 0)
  page.dispose()
})
async function renderPanel(jobs = [], error = '', preview = null) {
  const descriptor = parse(readFileSync(new URL('../src/components/RecordingManagementPanel.vue', import.meta.url), 'utf8')).descriptor
  const script = compileScript(descriptor, { id: 'cleanup-render' })
  const template = compileTemplate({ source: descriptor.template.content, filename: 'RecordingManagementPanel.vue', id: 'cleanup-render', compilerOptions: { bindingMetadata: script.bindings } })
  const scriptModule = { exports: {} }, templateModule = { exports: {} }
  const context = module => ({ module, exports: module.exports, console, require(id) {
    if (id === 'vue') return vue
    if (id === '../api/client') return { api: {} }
    if (id === '../stores/butler') return { useButlerStore: () => ({ streams: [{ id: 'cam1', name: 'Camera' }], activeStreamId: 'cam1' }) }
    return requireViewModule(id)
  } })
  vm.runInNewContext(transformSync(script.content, { loader: 'ts', format: 'cjs' }).code, context(scriptModule))
  vm.runInNewContext(transformSync(template.code, { loader: 'ts', format: 'cjs' }).code, context(templateModule))
  const component = scriptModule.exports.default, setup = component.setup
  component.setup = (props, ctx) => {
    const state = setup(props, ctx)
    state.recordingCleanupJobs.value = jobs
    state.recordingJobsLoaded.value = true
    state.recordingJobsError.value = error
    state.recordingCleanupPreview.value = preview
    return state
  }
  component.render = templateModule.exports.render
  const app = vue.createSSRApp(component, { streamId: 'cam1' })
  app.component('RouterLink', vue.defineComponent({ setup: (_, { slots }) => () => vue.h('a', slots.default?.()) }))
  return renderToString(app)
}

test('recording cleanup renders hour/day retention, fixed preview scope and database impact', async () => {
  const html = await renderPanel([], '', allPlan())
  assert.match(html, /按保留时长删除/)
  assert.match(html, /<input[^>]+min="1"[^>]+max="3650"[^>]+aria-label="录像保留时长"[^>]+value="7"[^>]*>/)
  assert.match(html, /<option value="hours">小时<\/option><option value="days">天<\/option>/)
  assert.match(html, /服务器自动分批处理上述预览清单/)
  assert.match(html, /数据库影响：清理成功删除录像的索引及临时回放引用/)
  assert.match(html, /保留 2 段受保护录像/)
  assert.match(html, /北京时间/)
  assert.doesNotMatch(html, /请保持此页面打开/)
})

test('recording preview distinguishes this deletion batch from the optional archive estimate', async () => {
  const html = await renderPanel([], '', { ...plan(), total_candidates_count: 505, total_size_bytes: 40960 })
  assert.match(html, /本批预计删除 5 段录像/)
  assert.match(html, /按当前条件符合约 505 段/)
  assert.match(html, /归档账本估算/)
  assert.match(html, /本次只确认删除上方本批数量/)
  assert.match(html, /执行前会复核引用和对象状态/)
})

test('recording cleanup invalidates requests when retention or camera changes and rejects invalid values', async () => {
  let resolve, calls = 0
  const page = mount({ previewRecordingCleanup: () => { calls++; return new Promise(r => { resolve = r }) } })
  for (const value of [0, -1, 1.5, 87601, NaN, '']) {
    setRetentionHours(page, value)
    await page.state.previewRecordingCleanup(); assert.equal(calls, 0)
  }
  setRetentionHours(page, 168)
  const pending = page.state.previewRecordingCleanup()
  page.state.streamId.value = 'cam2'; page.state.streamId.value = 'cam1'
  resolve(plan()); await pending
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingPreviewLoading.value, false)
  page.dispose()
})

test('one-hour cleanup sends hours and edited or stale previews cannot create tasks', async () => {
  const calls = [], pending = deferred()
  let starts = 0
  const oneHourPlan = { ...plan(), retain_hours: 1 }
  const page = mount({ previewRecordingCleanup: body => { calls.push(plain(body)); return calls.length === 1 ? Promise.resolve(oneHourPlan) : pending.promise }, startRecordingCleanupJob: async () => { starts++ } })
  setRetentionHours(page, 1)
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls, [{ retain_hours: 1, stream_id: 'cam1', all_batches: true }])
  page.state.recordingCleanupConfirmed.value = true
  setRetentionHours(page, 2)
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingCleanupConfirmed.value, false)
  confirmPlan(page, oneHourPlan)
  await page.state.cleanupRecordings()
  assert.equal(starts, 0)
  setRetentionHours(page, 1)
  const request = page.state.previewRecordingCleanup()
  setRetentionHours(page, 2); setRetentionHours(page, 1)
  pending.resolve(oneHourPlan); await request
  assert.equal(page.state.recordingCleanupPreview.value, null)
  page.dispose()
})

test('recording cleanup supports day/hour units and editing even an equivalent duration invalidates consent', async () => {
  const calls = []
  const page = mount({ previewRecordingCleanup: async body => { calls.push(plain(body)); return { ...plan(), retain_hours: body.retain_hours } } })
  page.state.cleanupRetainValue.value = 1
  page.state.cleanupRetainUnit.value = 'days'
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls.at(-1), { retain_hours: 24, stream_id: 'cam1', all_batches: true })
  page.state.recordingCleanupConfirmed.value = true
  page.state.cleanupRetainUnit.value = 'hours'; page.state.cleanupRetainValue.value = 24
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingCleanupConfirmed.value, false)
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls.at(-1), { retain_hours: 24, stream_id: 'cam1', all_batches: true })
  page.state.cleanupRetainValue.value = 3651
  assert.equal(page.state.validRecordingRetention.value, true)
  page.state.cleanupRetainUnit.value = 'days'
  assert.equal(page.state.validRecordingRetention.value, false)
  page.dispose()
})

test('first successful task recovery gates new cleanup and uploads and restores another camera job', async () => {
  const pending = deferred()
  let starts = 0, uploads = 0
  const page = mount({ getRecordingCleanupJobs: () => pending.promise, startRecordingCleanupJob: async () => { starts++ }, archiveRecordings: async () => { uploads++ } }, { streamId: 'cam1' }, false)
  page.state.recordingStorage.value = storageStatus()
  confirmPlan(page)
  const recovery = page.state.loadRecordingCleanupJobs()
  await page.state.cleanupRecordings(); await page.state.archiveRecordings()
  assert.equal(starts, 0); assert.equal(uploads, 0)
  assert.equal(page.state.canArchiveRecordings.value, false)
  pending.resolve({ items: [job({ state: 'running', stream_id: 'another-camera' }), finishedJob({ id: 'older', created_at: 1699999990000 })] })
  await recovery
  assert.equal(page.state.recordingJobsLoaded.value, true)
  assert.equal(page.state.activeRecordingCleanupJob.value.stream_id, 'another-camera')
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingCleanupHistory.value.length, 1)
  assert.equal(page.state.cleaningRecordings.value, true)
  assert.equal(page.timers.size, 1)
  page.dispose(); assert.equal(page.timers.size, 0)
})

test('failed initial task reads cannot enable cleanup or archive and automatic reads recover safely', async () => {
  let reads = 0, starts = 0, uploads = 0
  const page = mount({ getRecordingCleanupJobs: async () => { if (++reads === 1) throw new Error('offline'); return { items: [] } }, startRecordingCleanupJob: async () => { starts++ }, archiveRecordings: async () => { uploads++ } }, {}, false)
  page.state.recordingStorage.value = storageStatus()
  await page.state.loadRecordingCleanupJobs()
  confirmPlan(page)
  await page.state.cleanupRecordings(); await page.state.archiveRecordings()
  assert.equal(starts, 0); assert.equal(uploads, 0)
  assert.equal(page.state.recordingJobsLoaded.value, false)
  assert.match(page.state.recordingJobsError.value, /offline.*自动重读/)
  assert.equal([...page.timers.values()][0].delay, 5000)
  await page.poll()
  assert.equal(page.state.recordingJobsError.value, '')
  assert.equal(page.state.recordingJobsLoaded.value, true)
  assert.equal(page.state.canArchiveRecordings.value, true)
  page.dispose()
})

test('a hung task read times out, aborts and resumes GET polling while its late response is ignored', async () => {
  const hung = deferred(), signals = []
  const page = mount({ getRecordingCleanupJobs: signal => { signals.push(signal); return signals.length === 1 ? hung.promise : Promise.resolve({ items: [job({ state: 'running' })] }) } }, {}, false)
  const request = page.state.loadRecordingCleanupJobs()
  const [id, deadline] = [...page.timers].find(([, timer]) => timer.delay === 12000)
  page.timers.delete(id); deadline.fn()
  await request
  assert.equal(signals[0].aborted, true)
  assert.equal(page.state.recordingJobsLoading.value, false)
  assert.equal(page.state.recordingJobsLoaded.value, false)
  assert.match(page.state.recordingJobsError.value, /超时.*自动重读/)
  assert.equal(page.state.canStartRecordingCleanup.value, false)
  await page.poll()
  assert.equal(signals.length, 2)
  assert.equal(page.state.recordingJobsLoaded.value, true)
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'running')
  hung.resolve({ items: [finishedJob()] })
  await Promise.resolve(); await Promise.resolve()
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'running')
  assert.equal(page.state.recordingJobsError.value, '')
  page.dispose(); assert.equal(page.timers.size, 0)
})

test('unmount aborts only the pending status read and clears its deadline without cancelling the server task', async () => {
  let signal, cancels = 0
  const page = mount({ getRecordingCleanupJobs: requestSignal => { signal = requestSignal; return new Promise(() => {}) }, cancelRecordingCleanupJob: async () => { cancels++ } })
  page.state.recordingCleanupJobs.value = [job({ state: 'running' })]
  const request = page.state.loadRecordingCleanupJobs()
  assert.equal(page.timers.size, 1)
  page.dispose()
  assert.equal(signal.aborted, true)
  assert.equal(page.timers.size, 0)
  await request
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'running')
  assert.equal(page.state.recordingJobsError.value, '')
  assert.equal(cancels, 0)
})

test('a fresh confirmed preview submits only one background task and polls server totals to partial completion', async () => {
  const pending = deferred(), starts = []
  let current = job(), refreshes = 0, synchronous = 0
  const page = mount({ startRecordingCleanupJob: body => { starts.push(plain(body)); return pending.promise }, getRecordingCleanupJobs: async () => ({ items: [current] }), getRecordingStorage: async () => { refreshes++; return storageStatus() }, cleanupRecordings: async () => { synchronous++ } })
  page.state.recordingCleanupPreview.value = plan()
  await page.state.cleanupRecordings(); assert.equal(starts.length, 0)
  page.state.recordingCleanupConfirmed.value = true; page.state.recordingCleanupPreview.value.expires_at = 0
  await page.state.cleanupRecordings(); assert.equal(starts.length, 0); assert.match(page.state.recordingCleanupError.value, /过期/)
  confirmPlan(page)
  const request = page.state.cleanupRecordings()
  await page.state.cleanupRecordings()
  assert.deepEqual(starts, [{ preview_token: 'test-single-use', confirm: true }])
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.submittingRecordingCleanup.value, true)
  pending.resolve(current); await request
  assert.equal(page.state.activeRecordingCleanupJob.value.id, 'cleanup-1')
  current = finishedJob({ state: 'completed_with_errors', deleted_count: 3, failed_count: 1, skipped_count: 1, deleted_refs: 2, freed_bytes: 3072 })
  await page.poll()
  await Promise.resolve()
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 5, total: 5 })
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'completed_with_errors')
  assert.match(page.state.jobSummary(current), /3 段录像及其数据库索引、2 条临时回放引用.*失败 1/)
  assert.equal(page.state.jobNeedsAttention(current), true)
  assert.equal(page.state.cleaningRecordings.value, false)
  assert.equal(refreshes, 1)
  assert.deepEqual(page.emitted, ['changed'])
  await page.state.loadRecordingCleanupJobs()
  await page.state.cleanupRecordings()
  assert.equal(refreshes, 1); assert.equal(starts.length, 1); assert.equal(synchronous, 0)
  page.dispose()
})

test('over 1000 recordings are submitted once and all continuation is read-only progress polling', async () => {
  const starts = [], previews = []
  let current = job({ state: 'running', total_count: 1201, remaining_count: 1201 })
  const page = mount({ previewRecordingCleanup: async body => { previews.push(plain(body)); return allPlan() }, startRecordingCleanupJob: async body => { starts.push(plain(body)); return current }, getRecordingCleanupJobs: async () => ({ items: [current] }) })
  await page.state.previewRecordingCleanup(); page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  current = { ...current, processed_count: 500, remaining_count: 701, deleted_count: 499, skipped_count: 1, updated_at: current.updated_at + 1 }
  await page.poll()
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 500, total: 1201 })
  current = { ...current, state: 'completed', processed_count: 1201, remaining_count: 0, deleted_count: 1200, updated_at: current.updated_at + 1, finished_at: current.updated_at + 1 }
  await page.poll()
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'completed')
  assert.equal(previews.length, 1)
  assert.deepEqual(starts, [{ preview_token: 'test-single-use', confirm: true }])
  page.dispose()
})

test('changing camera or retention invalidates only drafts and never stops a confirmed background task', async () => {
  const pending = deferred()
  let cancels = 0, starts = 0
  const page = mount({ startRecordingCleanupJob: () => { starts++; return pending.promise }, getRecordingCleanupJobs: async () => ({ items: [job({ state: 'running' })] }), cancelRecordingCleanupJob: async () => { cancels++ } })
  confirmPlan(page)
  const request = page.state.cleanupRecordings()
  page.props.streamId = 'cam2'; page.state.cleanupRetainValue.value = 1
  pending.resolve(job({ state: 'running' })); await request
  assert.equal(page.state.activeRecordingCleanupJob.value.stream_id, 'cam1')
  assert.equal(page.state.activeRecordingCleanupJob.value.retain_hours, 168)
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(cancels, 0); assert.equal(starts, 1)
  page.dispose()
})

test('leaving and remounting panels never cancels or resubmits the server task and restores progress', async () => {
  let starts = 0, cancels = 0
  const serverJob = job({ state: 'running', processed_count: 2, remaining_count: 3, deleted_count: 2, updated_at: 1700000000002 })
  const api = { startRecordingCleanupJob: async () => { starts++; return serverJob }, getRecordingCleanupJobs: async () => ({ items: [serverJob] }), cancelRecordingCleanupJob: async () => { cancels++ } }
  const page = mount(api)
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(page.timers.size, 1)
  page.dispose()
  assert.equal(page.timers.size, 0)
  const returned = mount(api, {}, false)
  await Promise.all(returned.mounted.map(fn => fn()))
  assert.equal(returned.state.currentRecordingCleanupJob.value.id, serverJob.id)
  assert.equal(returned.state.recordingCleanupProgress.value.processed, 2)
  assert.equal(starts, 1); assert.equal(cancels, 0)
  returned.dispose()
})

test('unmount during submission ignores the response and performs no cancellation or extra reads', async () => {
  const pending = deferred()
  let starts = 0, reads = 0, cancels = 0
  const page = mount({ startRecordingCleanupJob: () => { starts++; return pending.promise }, getRecordingCleanupJobs: async () => { reads++; return { items: [job()] } }, cancelRecordingCleanupJob: async () => { cancels++ } })
  confirmPlan(page)
  const request = page.state.cleanupRecordings()
  page.dispose(); pending.resolve(job()); await request
  assert.equal(starts, 1); assert.equal(reads, 0); assert.equal(cancels, 0)
  assert.equal(page.state.recordingCleanupJobs.value.length, 0)
  assert.equal(page.timers.size, 0)
  assert.deepEqual(page.emitted, [])
})

test('stopping uses the cancellation endpoint once and waits for the current object before a cancelled result', async () => {
  const pending = deferred(), cancels = []
  let current = job({ state: 'running', processed_count: 2, remaining_count: 3, deleted_count: 2 })
  const page = mount({ getRecordingCleanupJobs: async () => ({ items: [current] }), cancelRecordingCleanupJob: id => { cancels.push(id); return pending.promise } })
  await page.state.loadRecordingCleanupJobs()
  const request = page.state.stopRecordingCleanup()
  await page.state.stopRecordingCleanup()
  assert.deepEqual(cancels, ['cleanup-1'])
  assert.equal(page.state.cancellingRecordingCleanup.value, true)
  pending.resolve({ ...current, state: 'cancelling', updated_at: current.updated_at + 1 }); await request
  assert.equal(page.state.activeRecordingCleanupJob.value.state, 'cancelling', 'an older list response cannot undo accepted cancellation')
  await page.state.stopRecordingCleanup(); assert.equal(cancels.length, 1)
  current = { ...current, state: 'cancelled', processed_count: 3, remaining_count: 2, deleted_count: 3, updated_at: current.updated_at + 2, finished_at: current.updated_at + 2 }
  await page.poll()
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'cancelled')
  assert.equal(page.state.currentRecordingCleanupJob.value.remaining_count, 2)
  assert.equal(page.state.jobNeedsAttention(current), true)
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(cancels.length, 1)
  page.dispose()
})

test('lost cancellation responses keep known running tasks and status reads never retry cancellation', async () => {
  let cancels = 0
  const page = mount({ getRecordingCleanupJobs: async () => ({ items: [job({ state: 'running' })] }), cancelRecordingCleanupJob: async () => { cancels++; throw new Error('gateway timeout') } })
  await page.state.loadRecordingCleanupJobs(); await page.state.stopRecordingCleanup()
  assert.equal(page.state.activeRecordingCleanupJob.value.state, 'running')
  assert.match(page.state.recordingCleanupError.value, /停止请求结果未确认.*gateway timeout.*不会自动重复发送/)
  await page.poll()
  assert.equal(cancels, 1)
  page.dispose()
})

test('status failures preserve acknowledged progress, disable mutations and recover through GET polling', async () => {
  let reads = 0, starts = 0, cancels = 0
  const running = job({ state: 'running', processed_count: 2, remaining_count: 3, deleted_count: 2 })
  const page = mount({ getRecordingCleanupJobs: async () => { reads++; if (reads === 2) throw new Error('temporary offline'); return { items: [reads > 2 ? finishedJob() : running] } }, startRecordingCleanupJob: async () => { starts++ }, cancelRecordingCleanupJob: async () => { cancels++ } })
  page.state.recordingStorage.value = storageStatus()
  await page.state.loadRecordingCleanupJobs(); await page.poll()
  assert.equal(page.state.currentRecordingCleanupJob.value.processed_count, 2)
  assert.match(page.state.recordingJobsError.value, /temporary offline.*上次读取.*可能仍在后台运行/)
  assert.equal(page.state.canStartRecordingCleanup.value, false)
  assert.equal(page.state.canArchiveRecordings.value, false)
  assert.equal([...page.timers.values()][0].delay, 5000)
  await page.poll()
  assert.equal(page.state.recordingJobsError.value, '')
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'completed')
  assert.equal(starts, 0); assert.equal(cancels, 0)
  page.dispose()
})

test('a lost submission response is reconciled from the task list without another POST', async () => {
  let starts = 0, reads = 0
  const page = mount({ startRecordingCleanupJob: async () => { starts++; throw new Error('gateway timeout') }, getRecordingCleanupJobs: async () => { reads++; return { items: [job({ state: 'running' })] } } })
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(starts, 1); assert.equal(reads, 1)
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, false)
  assert.equal(page.state.recordingCleanupError.value, '')
  assert.equal(page.state.activeRecordingCleanupJob.value.id, 'cleanup-1')
  await page.poll(); await page.state.cleanupRecordings()
  assert.equal(starts, 1)
  page.dispose()
})

test('unconfirmed submission outcomes remain blocked and are resolved by later reads, never automatic writes', async () => {
  let starts = 0, reads = 0
  const page = mount({ startRecordingCleanupJob: async () => { starts++; throw new Error('network lost') }, getRecordingCleanupJobs: async () => { if (++reads === 1) throw new Error('offline'); return { items: reads === 2 ? [] : [job({ state: 'running' })] } } })
  page.state.recordingStorage.value = storageStatus()
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.match(page.state.recordingCleanupError.value, /提交结果待核对.*可能已在后台执行.*不会自动重复提交/)
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, true)
  await page.poll()
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, true, 'an empty list cannot prove a lost submission was rejected')
  assert.equal(page.state.canArchiveRecordings.value, false)
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(starts, 1)
  await page.poll()
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, false)
  assert.equal(page.state.recordingCleanupError.value, '')
  assert.equal(starts, 1)
  page.dispose()
})

test('an unresolved submission requires a fresh explicit preview before another confirmed task', async () => {
  const page = mount({ startRecordingCleanupJob: async () => { throw new Error('offline') }, previewRecordingCleanup: async () => ({ ...plan(), preview_token: 'test-recoverable-preview' }) })
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(page.state.canStartRecordingCleanup.value, false)
  await page.state.previewRecordingCleanup()
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, false)
  assert.equal(page.state.recordingCleanupPreview.value.preview_token, 'test-recoverable-preview')
  assert.equal(page.state.recordingCleanupConfirmed.value, false)
  page.dispose()
})

test('server conflicts restore the existing task without retrying a deletion request', async () => {
  let starts = 0
  const page = mount({ startRecordingCleanupJob: async () => { starts++; throw Object.assign(new Error('已有清理任务'), { status: 409 }) }, getRecordingCleanupJobs: async () => ({ items: [job({ id: 'other-tab', stream_id: 'cam2' })] }) })
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(page.state.activeRecordingCleanupJob.value.id, 'other-tab')
  assert.equal(page.state.canStartRecordingCleanup.value, false)
  await page.poll()
  assert.equal(starts, 1)
  page.dispose()
})

test('older list responses cannot overwrite a submitted task or a newer read and unmount discards pending reads', async () => {
  const old = deferred(), latest = deferred(), late = deferred()
  let reads = 0
  const page = mount({ getRecordingCleanupJobs: () => [old, latest, late][reads++].promise, startRecordingCleanupJob: async () => job({ state: 'running' }) })
  const first = page.state.loadRecordingCleanupJobs()
  confirmPlan(page)
  const submission = page.state.cleanupRecordings()
  latest.resolve({ items: [finishedJob()] }); await submission
  old.resolve({ items: [job()] }); await first
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'completed')
  const request = page.state.loadRecordingCleanupJobs()
  page.dispose(); late.resolve({ items: [job()] }); await request
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'completed')
  assert.equal(page.timers.size, 0)
})

test('task statistics reject malformed or changed snapshots without replacing known progress', async () => {
  const running = job({ state: 'running', processed_count: 2, remaining_count: 3, deleted_count: 2 })
  let response = { items: [running] }
  const page = mount({ getRecordingCleanupJobs: async () => response })
  await page.state.loadRecordingCleanupJobs()
  for (const overrides of [{ processed_count: -1 }, { total_count: 1 }, { remaining_count: 9 }, { deleted_count: 1.5 }, { deleted_refs: Number.MAX_SAFE_INTEGER + 1 }, { freed_bytes: -1 }, { state: 'completed' }, { state: 'unknown' }, { stream_id: 'changed-camera' }, { before_ms: 456 }, { retain_hours: 0 }, { updated_at: NaN }, { error: {} }]) {
    response = { items: [{ ...running, ...overrides }] }
    await page.state.loadRecordingCleanupJobs()
    assert.equal(page.state.currentRecordingCleanupJob.value.processed_count, 2, JSON.stringify(overrides))
    assert.equal(page.state.currentRecordingCleanupJob.value.stream_id, 'cam1')
    assert.match(page.state.recordingJobsError.value, /无效|固定范围/)
    assert.equal(page.state.canStartRecordingCleanup.value, false)
  }
  response = { items: [running, running] }; await page.state.loadRecordingCleanupJobs()
  assert.match(page.state.recordingJobsError.value, /无效.*列表/)
  page.dispose()
})

test('malformed submission statistics are treated as uncertain and recover only by reading server jobs', async () => {
  let starts = 0
  const page = mount({ startRecordingCleanupJob: async () => { starts++; return job({ processed_count: 99 }) } })
  confirmPlan(page); await page.state.cleanupRecordings()
  assert.equal(starts, 1)
  assert.equal(page.state.recordingCleanupJobs.value.length, 0)
  assert.equal(page.state.recordingCleanupSubmissionUncertain.value, true)
  assert.match(page.state.recordingCleanupError.value, /提交结果待核对.*无效/)
  page.dispose()
})

test('interrupted and failed tasks remain visible without automatic restart and only 20 recent tasks are shown', async () => {
  let starts = 0
  const jobs = Array.from({ length: 25 }, (_, index) => finishedJob({ id: `history-${index}`, created_at: 1700000000000 + index, updated_at: 1700000005000 + index, finished_at: 1700000005000 + index }))
  jobs.push(job({ id: 'interrupted', state: 'interrupted', created_at: 1700000000100, updated_at: 1700000006000, finished_at: 1700000006000, error: '服务重启，需重新预览' }))
  const page = mount({ getRecordingCleanupJobs: async () => ({ items: jobs }), startRecordingCleanupJob: async () => { starts++ } })
  await page.state.loadRecordingCleanupJobs(); await page.poll()
  assert.equal(page.state.recordingCleanupJobs.value.length, 20)
  assert.equal(page.state.currentRecordingCleanupJob.value.state, 'interrupted')
  assert.equal(page.state.jobNeedsAttention(page.state.currentRecordingCleanupJob.value), true)
  assert.equal(page.state.cleaningRecordings.value, false)
  assert.equal(starts, 0)
  page.dispose()
})

test('rendered task cards show fixed scope, server progress, index/reference effects, Beijing times and history', async () => {
  const html = await renderPanel([job({ state: 'running', processed_count: 2, remaining_count: 3, deleted_count: 1, skipped_count: 1, deleted_refs: 3, freed_bytes: 2048 }), finishedJob({ id: 'old-task', state: 'completed_with_errors', deleted_count: 4, failed_count: 1, created_at: 1699999990000, error: '对象存储删除失败' })])
  assert.match(html, /可以关闭、刷新页面或切换摄像头/)
  assert.match(html, /固定范围：Camera/)
  assert.match(html, /保留最近 168 小时/)
  assert.match(html, /已处理 2 \/ 5 段/)
  assert.match(html, /<progress[^>]+value="2"[^>]+max="5"[^>]+aria-label="录像清理进度"/)
  assert.match(html, /1 段录像及其数据库索引、3 条临时回放引用，实际释放 2.0 KB/)
  assert.match(html, /北京时间/)
  assert.match(html, /停止清理任务/)
  assert.match(html, /最近任务历史（1 条）/)
  assert.match(html, /old-task/)
  assert.match(html, /已完成，部分失败/)
  assert.match(html, /对象存储删除失败/)
  const stale = await renderPanel([finishedJob()], '无法核对，保留上次读取状态')
  assert.match(stale, /上次读取状态：清理完成/)
  assert.doesNotMatch(stale, /class="cleanup-success"/)
})

test('all-camera cleanup sends an empty scope and ignores preview replies after unmount', async () => {
  const pending = deferred(), calls = []
  const page = mount({ previewRecordingCleanup: body => { calls.push(plain(body)); return pending.promise } })
  page.state.cleanupScope.value = 'all'
  const request = page.state.previewRecordingCleanup(); page.dispose(); pending.resolve({ ...plan(), stream_id: '' }); await request
  assert.deepEqual(calls, [{ retain_hours: 168, stream_id: '', all_batches: true }])
  assert.equal(page.state.recordingCleanupPreview.value, null)
})

test('recording storage uses the latest status and ignores replies after unmount', async () => {
  const old = deferred(), current = deferred(), late = deferred()
  let calls = 0
  const page = mount({ getRecordingStorage: () => [old, current, late][calls++].promise })
  const first = page.state.loadRecordingStorage(), second = page.state.loadRecordingStorage()
  current.resolve(storageStatus({ archived_count: 20 })); await second
  old.resolve(storageStatus({ storage_mode: 'local', archived_count: 0 })); await first
  assert.equal(page.state.recordingStorage.value.storage_mode, 's3')
  assert.equal(page.state.recordingStorage.value.archived_count, 20)
  const third = page.state.loadRecordingStorage(); page.dispose()
  late.resolve(storageStatus({ storage_mode: 'local' })); await third
  assert.equal(page.state.recordingStorage.value.storage_mode, 's3')
})

test('missing, failed or unknown recording storage API never pretends to be local', async () => {
  for (const getRecordingStorage of [undefined, async () => { throw new Error('HTTP 404') }, async () => ({ storage_mode: 'unknown' }), async () => ({ storage_mode: 'local' })]) {
    const page = mount({ getRecordingStorage })
    page.state.recordingStorage.value = storageStatus()
    await page.state.loadRecordingStorage()
    assert.equal(page.state.recordingStorage.value, null)
    assert.match(page.state.recordingStorageError.value, /不可用/)
    assert.equal(page.state.canArchiveRecordings.value, false)
    assert.equal(page.state.recordingStorageLoading.value, false)
    page.dispose()
  }
})

test('recording archive batches prevent duplicate requests, invalidate drafts and refresh actual status', async () => {
  const pending = deferred(), calls = []
  let refreshes = 0, cleanups = 0
  const page = mount({ archiveRecordings: body => { calls.push(body); return pending.promise }, getRecordingStorage: async () => { refreshes++; return storageStatus({ archived_count: 104, pending_count: 20 }) }, startRecordingCleanupJob: async () => { cleanups++ } })
  const state = page.state
  state.recordingStorage.value = storageStatus({ pending_count: 120 })
  confirmPlan(page)
  const request = state.archiveRecordings(); await state.archiveRecordings()
  assert.equal(calls.length, 1); assert.equal(state.archivingRecordings.value, true)
  assert.equal(state.recordingCleanupPreview.value, null)
  confirmPlan(page); await state.cleanupRecordings(); assert.equal(cleanups, 0)
  pending.resolve({ uploaded_count: 100, failed_count: 0, pending_count: 20, partial: true }); await request
  assert.equal(state.archivingRecordings.value, false)
  assert.equal(state.recordingArchiveIncomplete.value, true)
  assert.match(state.recordingArchiveMessage.value, /上传 100.*仍待上传 20/)
  assert.equal(state.recordingStorage.value.archived_count, 104)
  assert.equal(refreshes, 1); assert.deepEqual(page.emitted, ['changed'])
  page.dispose()
})

test('recording archive rejects local, unavailable, idle and background-cleanup-busy states', async () => {
  let calls = 0
  const page = mount({ archiveRecordings: async () => { calls++; return { uploaded_count: 0, failed_count: 0, pending_count: 0, partial: false } } })
  for (const setup of [
    () => { page.state.recordingStorage.value = storageStatus({ storage_mode: 'local' }) },
    () => { page.state.recordingStorage.value = null },
    () => { page.state.recordingStorage.value = storageStatus({ pending_count: 0 }) },
    () => { page.state.recordingStorage.value = storageStatus(); page.state.recordingCleanupJobs.value = [job({ state: 'running' })] },
  ]) { setup(); await page.state.archiveRecordings() }
  assert.equal(calls, 0)
  page.dispose()
})

test('recording archive failures retain local-file messaging and never report success', async () => {
  const page = mount({ archiveRecordings: async () => { throw new Error('RustFS unavailable') } })
  page.state.recordingStorage.value = storageStatus()
  await page.state.archiveRecordings()
  assert.equal(page.state.recordingArchiveMessage.value, '')
  assert.match(page.state.recordingArchiveError.value, /RustFS unavailable/)
  assert.match(page.state.recordingArchiveError.value, /本地文件会保留/)
  assert.equal(page.state.archivingRecordings.value, false)
  page.dispose()
})

test('recording archive reports partial failures and discards an upload response after unmount', async () => {
  const page = mount({ archiveRecordings: async () => ({ uploaded_count: 2, failed_count: 1, pending_count: 1, partial: true }) })
  page.state.recordingStorage.value = storageStatus()
  await page.state.archiveRecordings()
  assert.equal(page.state.recordingArchiveIncomplete.value, true)
  assert.match(page.state.recordingArchiveMessage.value, /失败 1.*文件仍保留在本地/)
  page.dispose()
  const pending = deferred()
  let refreshes = 0
  const late = mount({ archiveRecordings: () => pending.promise, getRecordingStorage: async () => { refreshes++; return storageStatus() } })
  late.state.recordingStorage.value = storageStatus()
  const request = late.state.archiveRecordings(); late.dispose()
  pending.resolve({ uploaded_count: 3, failed_count: 0, pending_count: 0, partial: false }); await request
  assert.equal(late.state.recordingArchiveMessage.value, '')
  assert.equal(refreshes, 0)
})

test('malformed recording archive responses cannot appear successful', async () => {
  const page = mount({ archiveRecordings: async () => ({}) })
  page.state.recordingStorage.value = storageStatus()
  await page.state.archiveRecordings()
  assert.equal(page.state.recordingArchiveMessage.value, '')
  assert.match(page.state.recordingArchiveError.value, /无效.*补传结果/)
  assert.equal(page.state.archivingRecordings.value, false)
  page.dispose()
})

test('recording clients use authenticated task endpoints, encode ids and serialize preview hours', async () => {
  const calls = []
  const { api } = loadTypeScript('src/api/client.ts', { fetch: async (url, init) => { calls.push({ url, init }); return { ok: true, json: async () => ({}) } } })
  await api.getRecordingStorage(); await api.archiveRecordings()
  await api.previewRecordingCleanup({ retain_hours: 1, stream_id: 'cam1' })
  await api.previewRecordingCleanup({ retain_hours: 1, stream_id: 'cam1', all_batches: true })
  await api.startRecordingCleanupJob({ preview_token: 'test-recordings-preview-token', confirm: true })
  const signal = new AbortController().signal
  await api.getRecordingCleanupJobs(signal); await api.getRecordingCleanupJob('job/1?', signal)
  await api.cancelRecordingCleanupJob('job/1?')
  assert.match(calls[0].url, /\/recordings\/storage$/)
  assert.match(calls[1].url, /\/recordings\/archive$/)
  assert.equal(calls[1].init.method, 'POST')
  assert.deepEqual(JSON.parse(calls[1].init.body), {})
  assert.match(calls[2].url, /\/recordings\/cleanup\/preview$/)
  assert.deepEqual(JSON.parse(calls[2].init.body), { retain_hours: 1, stream_id: 'cam1' })
  assert.deepEqual(JSON.parse(calls[3].init.body), { retain_hours: 1, stream_id: 'cam1', all_batches: true })
  assert.match(calls[4].url, /\/recordings\/cleanup\/jobs$/)
  assert.equal(calls[4].init.method, 'POST')
  assert.deepEqual(JSON.parse(calls[4].init.body), { preview_token: 'test-recordings-preview-token', confirm: true })
  assert.match(calls[5].url, /\/recordings\/cleanup\/jobs$/)
  assert.match(calls[6].url, /\/recordings\/cleanup\/jobs\/job%2F1%3F$/)
  assert.match(calls[7].url, /\/recordings\/cleanup\/jobs\/job%2F1%3F\/cancel$/)
  assert.equal(calls[7].init.method, 'POST')
  assert.equal(calls[5].init.signal, signal)
  assert.equal(calls[6].init.signal, signal)
  for (const call of calls) assert.equal(call.init.credentials, 'include')
})

test('storage-page manager defaults to all cameras and restores tasks independently of playback', async () => {
  let statusRequests = 0, taskRequests = 0
  const previews = []
  const page = mount({ getRecordingStorage: async () => { statusRequests++; return storageStatus() }, getRecordingCleanupJobs: async () => { taskRequests++; return { items: [] } }, getSegments: async () => { throw new Error('manager must load independently of playback') }, previewRecordingCleanup: async body => { previews.push(plain(body)); return { ...plan(), stream_id: '' } } }, {}, false)
  assert.equal(page.state.cleanupScope.value, 'all')
  await Promise.all(page.mounted.map(hook => hook()))
  assert.equal(statusRequests, 1); assert.equal(taskRequests, 1)
  assert.equal(page.state.recordingStorage.value.storage_mode, 's3')
  await page.state.previewRecordingCleanup()
  assert.deepEqual(previews, [{ retain_hours: 168, stream_id: '', all_batches: true }])
  page.dispose()
})

test('playback camera props invalidate previews and stale responses', async () => {
  const pending = deferred()
  const page = mount({ previewRecordingCleanup: () => pending.promise })
  assert.equal(page.state.cleanupScope.value, 'current')
  const request = page.state.previewRecordingCleanup()
  page.props.streamId = 'cam2'; page.props.streamId = 'cam1'
  pending.resolve(plan()); await request
  assert.equal(page.state.streamId.value, 'cam1')
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingPreviewLoading.value, false)
  page.dispose()
})
