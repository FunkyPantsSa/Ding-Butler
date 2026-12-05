import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { renderToString } from '@vue/server-renderer'
import { loadTypeScript } from './source-loader.mjs'
const require = createRequire(import.meta.url)
const plain = value => JSON.parse(JSON.stringify(value))
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
const storageStatus = (overrides = {}) => ({ storage_mode: 's3', archive_retention_days: 7, local_cache_minutes: 120, archived_count: 4, pending_count: 3, unavailable_count: 0, archived_bytes: 4096, ...overrides })
function mount(apiOverrides = {}, componentProps = { streamId: 'cam1' }) {
  const source = readFileSync(new URL('../src/components/RecordingManagementPanel.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'cleanup' }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, hooks = [], mounted = [], emitted = []
  const api = { getSegments: async () => ({ segments: [] }), getEvents: async () => ({ events: [] }), getRecordingStorage: async () => storageStatus(), ...apiOverrides }
  vm.runInNewContext(code, { module, exports: module.exports, console, URL, window: { setTimeout, clearTimeout }, setTimeout, clearTimeout,
    require(id) {
      if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onUnmounted(fn) { hooks.push(fn) } }
      if (id === 'vue-router') return { useRoute: () => vue.reactive({ query: {}, fullPath: '/playback' }) }
      if (id === '../api/client') return { api }
      if (id === '../stores/butler') return { useButlerStore: () => vue.reactive({ activeStreamId: 'cam1', streams: [{ id: 'cam1', name: 'Camera' }], events: [] }) }
      if (id.endsWith('.vue')) return {}
      return require(id)
    }
  })
  const props = vue.reactive(componentProps)
  return { state: module.exports.default.setup(props, { expose() {}, emit(event) { emitted.push(event) } }), props, emitted, mounted, dispose: () => hooks.forEach(fn => fn()) }
}
const plan = () => ({ preview_token: 'test-single-use', expires_at: Date.now() + 60000, retain_hours: 168, stream_id: 'cam1', before_ms: 123, candidates_count: 5, protected_count: 2, size_bytes: 4096, partial: false })
const allPlan = (count = 1201) => ({ ...plan(), candidates_count: count, all_batches: true })
const cleanupResult = (overrides = {}) => ({ deleted_count: 0, deleted_refs: 0, skipped_count: 0, failed_count: 0, freed_bytes: 0, partial: false, remaining_count: 0, ...overrides })
const setRetentionHours = (page, hours) => { page.state.cleanupRetainUnit.value = 'hours'; page.state.cleanupRetainValue.value = hours }
test('recording cleanup renders retention with selectable hour and day units', async () => {
  const source = readFileSync(new URL('../src/components/RecordingManagementPanel.vue', import.meta.url), 'utf8')
  const script = compileScript(parse(source).descriptor, { id: 'cleanup-render', inlineTemplate: true }).content
  const module = { exports: {} }
  vm.runInNewContext(transformSync(script, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports, console, require(id) {
      if (id === 'vue') return vue
      if (id === '../api/client') return { api: {} }
      if (id === '../stores/butler') return { useButlerStore: () => ({ streams: [{ id: 'cam1', name: 'Camera' }], activeStreamId: 'cam1' }) }
      return require(id)
    },
  })
  const app = vue.createSSRApp(module.exports.default, { streamId: 'cam1' })
  app.component('RouterLink', vue.defineComponent({ setup: (_, { slots }) => () => vue.h('a', slots.default?.()) }))
  const html = await renderToString(app)
  assert.match(html, /按保留时长删除/)
  assert.match(html, /<input[^>]+min="1"[^>]+max="3650"[^>]+aria-label="录像保留时长"[^>]+value="7"[^>]*>/)
  assert.match(html, /<option value="hours">小时<\/option><option value="days">天<\/option>/)
})
test('recording preview distinguishes this deletion batch from the optional archive estimate', () => {
  const source = readFileSync(new URL('../src/components/RecordingManagementPanel.vue', import.meta.url), 'utf8')
  assert.match(source, /recordingCleanupPreview\.all_batches \? '预计删除' : '本批预计删除'/)
  assert.match(source, /v-else-if="recordingCleanupPreview\.total_candidates_count !== undefined"/)
  assert.match(source, /确认后自动分批处理上述全部录像/)
  assert.match(source, /按当前条件符合约 \{\{ recordingCleanupPreview\.total_candidates_count/)
  assert.match(source, /归档账本估算/)
  assert.match(source, /执行前会复核引用和对象状态/)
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
test('one-hour recording cleanup sends hours and changing retention invalidates confirmation and stale replies', async () => {
  const calls = [], pending = deferred()
  let cleanupCalls = 0
  const oneHourPlan = { ...plan(), retain_hours: 1 }
  const page = mount({
    previewRecordingCleanup: body => { calls.push(plain(body)); return calls.length === 1 ? Promise.resolve(oneHourPlan) : pending.promise },
    cleanupRecordings: async () => { cleanupCalls++ },
  })
  setRetentionHours(page, 1)
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls, [{ retain_hours: 1, stream_id: 'cam1', all_batches: true }])
  assert.equal(page.state.recordingCleanupPreview.value.retain_hours, 1)
  page.state.recordingCleanupConfirmed.value = true
  setRetentionHours(page, 2)
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingCleanupConfirmed.value, false)
  page.state.recordingCleanupPreview.value = oneHourPlan
  page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  assert.equal(cleanupCalls, 0, 'a preview for another retention duration cannot be executed')
  setRetentionHours(page, 1)
  const request = page.state.previewRecordingCleanup()
  setRetentionHours(page, 2)
  setRetentionHours(page, 1)
  pending.resolve(oneHourPlan)
  await request
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingPreviewLoading.value, false)
  page.dispose()
})

test('recording cleanup supports day and hour units while sending API hours and invalidating edited previews', async () => {
  const calls = []
  const page = mount({ previewRecordingCleanup: async body => { calls.push(plain(body)); return { ...plan(), retain_hours: body.retain_hours } } })
  page.state.cleanupRetainValue.value = 1
  page.state.cleanupRetainUnit.value = 'days'
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls.at(-1), { retain_hours: 24, stream_id: 'cam1', all_batches: true })
  assert.equal(page.state.recordingCleanupPreview.value.retain_hours, 24)

  page.state.recordingCleanupConfirmed.value = true
  page.state.cleanupRetainUnit.value = 'hours'
  page.state.cleanupRetainValue.value = 24
  assert.equal(page.state.recordingCleanupPreview.value, null, 'changing the displayed unit invalidates even an equivalent duration')
  assert.equal(page.state.recordingCleanupConfirmed.value, false)
  await page.state.previewRecordingCleanup()
  assert.deepEqual(calls.at(-1), { retain_hours: 24, stream_id: 'cam1', all_batches: true })

  page.state.cleanupRetainValue.value = 3651
  assert.equal(page.state.validRecordingRetention.value, true, '3651 hours is valid')
  page.state.cleanupRetainUnit.value = 'days'
  assert.equal(page.state.validRecordingRetention.value, false, 'more than 3650 days exceeds the API maximum')
  page.dispose()
})
test('recording cleanup requires confirmation and fresh token, prevents duplicates and refreshes both parents', async () => {
  let resolve, refreshes = 0
  const calls = []
  const page = mount({ cleanupRecordings: body => { calls.push(plain(body)); return new Promise(r => { resolve = r }) }, getRecordingStorage: async () => { refreshes++; return storageStatus() } })
  const state = page.state
  state.recordingCleanupPreview.value = plan()
  await state.cleanupRecordings(); assert.equal(calls.length, 0)
  state.recordingCleanupConfirmed.value = true; state.recordingCleanupPreview.value.expires_at = 0
  await state.cleanupRecordings(); assert.equal(calls.length, 0); assert.match(state.recordingCleanupError.value, /过期/)
  state.recordingCleanupPreview.value = plan(); state.recordingCleanupConfirmed.value = true
  const pending = state.cleanupRecordings(); await state.cleanupRecordings()
  assert.deepEqual(calls, [{ preview_token: 'test-single-use', confirm: true }])
  resolve({ deleted_count: 3, deleted_refs: 2, skipped_count: 1, failed_count: 1, freed_bytes: 3072, partial: true })
  await pending
  assert.equal(state.recordingCleanupPreview.value, null); assert.equal(state.recordingCleanupConfirmed.value, false)
  assert.equal(state.recordingCleanupIncomplete.value, true); assert.match(state.recordingCleanupMessage.value, /3 段录像和 2 条临时引用/)
  assert.match(state.recordingCleanupMessage.value, /失败 1/); assert.equal(refreshes, 1); assert.deepEqual(page.emitted, ['changed'])
  page.dispose()
})
test('recording cleanup failure consumes the local plan and cannot appear successful', async () => {
  const page = mount({ cleanupRecordings: async () => { throw new Error('media unavailable') } })
  page.state.recordingCleanupPreview.value = plan(); page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  assert.equal(page.state.recordingCleanupPreview.value, null); assert.equal(page.state.recordingCleanupMessage.value, '')
  assert.match(page.state.recordingCleanupError.value, /media unavailable/); assert.equal(page.state.cleaningRecordings.value, false)
  page.dispose()
})
test('one confirmation automatically cleans a frozen list of over 1000 recordings across three batches', async () => {
  const batches = [deferred(), deferred(), deferred()], calls = [], previews = []
  let refreshes = 0
  const page = mount({
    previewRecordingCleanup: async body => { previews.push(plain(body)); return allPlan() },
    cleanupRecordings: body => { calls.push(plain(body)); return batches[calls.length - 1].promise },
    getRecordingStorage: async () => { refreshes++; return storageStatus() },
  })
  await page.state.previewRecordingCleanup()
  assert.deepEqual(previews, [{ retain_hours: 168, stream_id: 'cam1', all_batches: true }])
  page.state.recordingCleanupConfirmed.value = true
  const pending = page.state.cleanupRecordings()
  await page.state.cleanupRecordings()
  assert.equal(calls.length, 1, 'duplicate clicks cannot start a second cleanup')
  assert.equal(page.state.recordingCleanupPreview.value, null, 'the initial token is consumed locally')
  batches[0].resolve(cleanupResult({ deleted_count: 499, skipped_count: 1, deleted_refs: 10, freed_bytes: 1000, partial: true, remaining_count: 701, next_preview_token: 'test-batch-2' }))
  await new Promise(resolve => setImmediate(resolve))
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 500, total: 1201 })
  assert.equal(calls.length, 2)
  batches[1].resolve(cleanupResult({ deleted_count: 498, failed_count: 2, deleted_refs: 11, freed_bytes: 2000, partial: true, remaining_count: 201, next_preview_token: 'test-batch-3' }))
  await new Promise(resolve => setImmediate(resolve))
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 1000, total: 1201 })
  assert.equal(calls.length, 3, 'failed entries do not prevent processing the rest of the fixed list')
  batches[2].resolve(cleanupResult({ deleted_count: 201, deleted_refs: 12, freed_bytes: 3000 }))
  await pending
  assert.deepEqual(calls, [
    { preview_token: 'test-single-use', confirm: true },
    { preview_token: 'test-batch-2', confirm: true },
    { preview_token: 'test-batch-3', confirm: true },
  ])
  assert.equal(previews.length, 1, 'continuation never recomputes or expands the confirmed scope')
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 1201, total: 1201 })
  assert.match(page.state.recordingCleanupMessage.value, /1,198 段录像和 33 条临时引用/)
  assert.match(page.state.recordingCleanupMessage.value, /跳过 1 段，失败 2 段/)
  assert.equal(page.state.recordingCleanupIncomplete.value, true)
  assert.equal(page.state.recordingCleanupError.value, '')
  assert.equal(page.state.cleaningRecordings.value, false)
  assert.equal(refreshes, 1)
  assert.deepEqual(page.emitted, ['changed'])
  await page.state.cleanupRecordings()
  assert.equal(calls.length, 3, 'finished tokens cannot be replayed')
  page.dispose()
})
test('stopping a cleanup waits for the current batch and leaves the rest for a fresh preview', async () => {
  const batch = deferred(), calls = []
  const page = mount({ cleanupRecordings: body => { calls.push(plain(body)); return batch.promise } })
  page.state.recordingCleanupPreview.value = allPlan(10)
  page.state.recordingCleanupConfirmed.value = true
  const pending = page.state.cleanupRecordings()
  page.state.stopRecordingCleanup()
  assert.equal(page.state.recordingCleanupStopRequested.value, true)
  assert.equal(page.state.cleaningRecordings.value, true)
  batch.resolve(cleanupResult({ deleted_count: 5, partial: true, remaining_count: 5, next_preview_token: 'test-unused' }))
  await pending
  assert.equal(calls.length, 1)
  assert.match(page.state.recordingCleanupMessage.value, /已停止后续清理，剩余 5 段需重新预览/)
  assert.equal(page.state.recordingCleanupIncomplete.value, true)
  assert.equal(page.state.cleaningRecordings.value, false)
  page.dispose()
})
test('unmounting a cleanup panel prevents continuation and discards the in-flight response', async () => {
  const batch = deferred()
  let calls = 0, refreshes = 0
  const page = mount({ cleanupRecordings: () => { calls++; return batch.promise }, getRecordingStorage: async () => { refreshes++; return storageStatus() } })
  page.state.recordingCleanupPreview.value = allPlan(10)
  page.state.recordingCleanupConfirmed.value = true
  const pending = page.state.cleanupRecordings()
  page.dispose()
  batch.resolve(cleanupResult({ deleted_count: 5, partial: true, remaining_count: 5, next_preview_token: 'test-unused' }))
  await pending
  assert.equal(calls, 1)
  assert.equal(refreshes, 0)
  assert.equal(page.state.recordingCleanupMessage.value, '')
  assert.deepEqual(page.emitted, [])
})
test('changing a playback camera during cleanup stops subsequent batches even if it changes back', async () => {
  const batch = deferred()
  let calls = 0
  const page = mount({ cleanupRecordings: () => { calls++; return batch.promise } })
  page.state.recordingCleanupPreview.value = allPlan(10)
  page.state.recordingCleanupConfirmed.value = true
  const pending = page.state.cleanupRecordings()
  page.props.streamId = 'cam2'
  page.props.streamId = 'cam1'
  batch.resolve(cleanupResult({ deleted_count: 5, partial: true, remaining_count: 5, next_preview_token: 'test-unused' }))
  await pending
  assert.equal(calls, 1)
  assert.match(page.state.recordingCleanupMessage.value, /已停止后续清理/)
  page.dispose()
})
test('a later request failure retains acknowledged totals and never retries an uncertain batch', async () => {
  let calls = 0
  const page = mount({ cleanupRecordings: async () => {
    calls++
    if (calls === 1) return cleanupResult({ deleted_count: 5, deleted_refs: 2, freed_bytes: 1024, partial: true, remaining_count: 5, next_preview_token: 'test-batch-2' })
    throw new Error('gateway timeout')
  } })
  page.state.recordingCleanupPreview.value = allPlan(10)
  page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  assert.equal(calls, 2)
  assert.match(page.state.recordingCleanupMessage.value, /已删除 5 段录像和 2 条临时引用/)
  assert.match(page.state.recordingCleanupError.value, /gateway timeout.*当前批可能已执行.*不会自动重试/)
  assert.equal(page.state.recordingCleanupIncomplete.value, true)
  assert.equal(page.state.cleaningRecordings.value, false)
  assert.deepEqual(plain(page.state.recordingCleanupProgress.value), { processed: 5, total: 10 })
  page.dispose()
})
test('invalid or stalled continuation results stop instead of looping or exceeding the confirmed list', async () => {
  for (const overrides of [
    { next_preview_token: 'test-single-use' },
    { remaining_count: 10 },
    { remaining_count: -1 },
    { remaining_count: '5' },
    { remaining_count: undefined },
    { next_preview_token: undefined },
    { next_preview_token: '' },
    { next_preview_token: 42 },
    { deleted_count: 0, remaining_count: 10 },
    { deleted_count: 11, remaining_count: 0, next_preview_token: undefined },
    { deleted_count: -1 },
    { deleted_count: 1.5 },
  ]) {
    let calls = 0
    const page = mount({ cleanupRecordings: async () => { calls++; return cleanupResult({ deleted_count: 5, remaining_count: 5, partial: true, next_preview_token: 'test-batch-2', ...overrides }) } })
    page.state.recordingCleanupPreview.value = allPlan(10)
    page.state.recordingCleanupConfirmed.value = true
    await page.state.cleanupRecordings()
    assert.equal(calls, 1, JSON.stringify(overrides))
    assert.match(page.state.recordingCleanupError.value, /无效|超出/)
    assert.equal(page.state.recordingCleanupIncomplete.value, true)
    assert.equal(page.state.cleaningRecordings.value, false)
    page.dispose()
  }
})
test('a legacy single-batch preview never authorizes automatic continuation', async () => {
  let calls = 0
  const page = mount({ cleanupRecordings: async () => { calls++; return cleanupResult({ deleted_count: 5, remaining_count: 500, partial: true, next_preview_token: 'test-unconfirmed-scope' }) } })
  page.state.recordingCleanupPreview.value = { ...plan(), total_candidates_count: 505, partial: true }
  page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  assert.equal(calls, 1)
  assert.match(page.state.recordingCleanupMessage.value, /请再次预览/)
  assert.equal(page.state.recordingCleanupIncomplete.value, true)
  page.dispose()
})
test('a complete automatic cleanup clears the incomplete flag after the final batch', async () => {
  let calls = 0
  const page = mount({ cleanupRecordings: async () => ++calls === 1
    ? cleanupResult({ deleted_count: 5, partial: true, remaining_count: 5, next_preview_token: 'test-batch-2' })
    : cleanupResult({ deleted_count: 4, skipped_count: 1 }) })
  page.state.recordingCleanupPreview.value = allPlan(10)
  page.state.recordingCleanupConfirmed.value = true
  await page.state.cleanupRecordings()
  assert.equal(calls, 2)
  assert.equal(page.state.recordingCleanupIncomplete.value, false)
  assert.equal(page.state.recordingCleanupError.value, '')
  assert.match(page.state.recordingCleanupMessage.value, /已删除 9 段录像.*跳过 1 段，失败 0 段/)
  page.dispose()
})
test('all-camera cleanup sends an empty stream scope and ignores preview replies after unmount', async () => {
  let resolve
  const calls = []
  const page = mount({ previewRecordingCleanup: body => { calls.push(plain(body)); return new Promise(r => { resolve = r }) } })
  page.state.cleanupScope.value = 'all'
  const pending = page.state.previewRecordingCleanup(); page.dispose(); resolve({ ...plan(), stream_id: '' }); await pending
  assert.deepEqual(calls, [{ retain_hours: 168, stream_id: '', all_batches: true }]); assert.equal(page.state.recordingCleanupPreview.value, null)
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

test('recording archive batches prevent duplicate requests, invalidate cleanup and refresh actual status', async () => {
  const pending = deferred(), calls = []
  let refreshes = 0, cleanups = 0
  const page = mount({
    archiveRecordings: body => { calls.push(body); return pending.promise },
    getRecordingStorage: async () => { refreshes++; return storageStatus({ archived_count: 104, pending_count: 20 }) },
    cleanupRecordings: async () => { cleanups++ },
  })
  const state = page.state
  state.recordingStorage.value = storageStatus({ pending_count: 120 })
  state.recordingCleanupPreview.value = plan(); state.recordingCleanupConfirmed.value = true
  const request = state.archiveRecordings()
  await state.archiveRecordings()
  assert.equal(calls.length, 1)
  assert.equal(state.archivingRecordings.value, true)
  assert.equal(state.recordingCleanupPreview.value, null)
  state.recordingCleanupPreview.value = plan(); state.recordingCleanupConfirmed.value = true
  await state.cleanupRecordings(); assert.equal(cleanups, 0)
  pending.resolve({ uploaded_count: 100, failed_count: 0, pending_count: 20, partial: true }); await request
  assert.equal(state.archivingRecordings.value, false)
  assert.equal(state.recordingArchiveIncomplete.value, true)
  assert.match(state.recordingArchiveMessage.value, /上传 100.*仍待上传 20/)
  assert.equal(state.recordingStorage.value.archived_count, 104)
  assert.equal(refreshes, 1)
  assert.deepEqual(page.emitted, ['changed'])
  page.dispose()
})

test('recording archive rejects local, unavailable, idle and cleanup-busy states', async () => {
  let calls = 0
  const page = mount({ archiveRecordings: async () => { calls++; return { uploaded_count: 0, failed_count: 0, pending_count: 0, partial: false } } })
  for (const setup of [
    () => { page.state.recordingStorage.value = storageStatus({ storage_mode: 'local' }) },
    () => { page.state.recordingStorage.value = null },
    () => { page.state.recordingStorage.value = storageStatus({ pending_count: 0 }) },
    () => { page.state.recordingStorage.value = storageStatus(); page.state.cleaningRecordings.value = true },
  ]) {
    setup(); await page.state.archiveRecordings()
  }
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

test('recording clients use authenticated endpoints and serialize cleanup retention in hours', async () => {
  const calls = []
  const { api } = loadTypeScript('src/api/client.ts', { fetch: async (url, init) => { calls.push({ url, init }); return { ok: true, json: async () => ({}) } } })
  await api.getRecordingStorage()
  await api.archiveRecordings()
  await api.previewRecordingCleanup({ retain_hours: 1, stream_id: 'cam1' })
  await api.previewRecordingCleanup({ retain_hours: 1, stream_id: 'cam1', all_batches: true })
  assert.match(calls[0].url, /\/recordings\/storage$/)
  assert.match(calls[1].url, /\/recordings\/archive$/)
  assert.equal(calls[1].init.method, 'POST')
  assert.deepEqual(JSON.parse(calls[1].init.body), {})
  assert.equal(calls[0].init.credentials, 'include')
  assert.equal(calls[1].init.credentials, 'include')
  assert.match(calls[2].url, /\/recordings\/cleanup\/preview$/)
  assert.equal(calls[2].init.method, 'POST')
  assert.equal(calls[2].init.credentials, 'include')
  assert.deepEqual(JSON.parse(calls[2].init.body), { retain_hours: 1, stream_id: 'cam1' })
  assert.deepEqual(JSON.parse(calls[3].init.body), { retain_hours: 1, stream_id: 'cam1', all_batches: true })
})

test('storage-page recording manager defaults to all cameras and loads status without playback requests', async () => {
  let statusRequests = 0
  const previews = []
  const page = mount({
    getRecordingStorage: async () => { statusRequests++; return storageStatus() },
    getSegments: async () => { throw new Error('manager must load independently of playback') },
    previewRecordingCleanup: async body => { previews.push(plain(body)); return { ...plan(), stream_id: '' } },
  }, {})
  assert.equal(page.state.cleanupScope.value, 'all')
  await Promise.all(page.mounted.map(hook => hook()))
  assert.equal(statusRequests, 1)
  assert.equal(page.state.recordingStorage.value.storage_mode, 's3')
  await page.state.previewRecordingCleanup()
  assert.deepEqual(previews, [{ retain_hours: 168, stream_id: '', all_batches: true }])
  page.dispose()
})

test('playback camera props invalidate recording cleanup previews and stale responses', async () => {
  const pending = deferred()
  const page = mount({ previewRecordingCleanup: () => pending.promise })
  assert.equal(page.state.cleanupScope.value, 'current')
  const request = page.state.previewRecordingCleanup()
  page.props.streamId = 'cam2'
  page.props.streamId = 'cam1'
  pending.resolve(plan())
  await request
  assert.equal(page.state.streamId.value, 'cam1')
  assert.equal(page.state.recordingCleanupPreview.value, null)
  assert.equal(page.state.recordingPreviewLoading.value, false)
  page.dispose()
})
