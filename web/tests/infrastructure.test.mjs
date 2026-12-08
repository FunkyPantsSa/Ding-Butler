import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { loadTypeScript, requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const root = fileURLToPath(new URL('../', import.meta.url))
const plain = (value) => JSON.parse(JSON.stringify(value))
const deferred = () => { let resolve, reject; const promise = new Promise((yes, no) => { resolve = yes; reject = no }); return { promise, resolve, reject } }
function mount(name, api) {
  const hooks = { mounted: [], unmounted: [] }
  const compiled = compileScript(parse(readFileSync(root + `src/views/${name}View.vue`, 'utf8')).descriptor, { id: 'infrastructure-test' }).content
  const code = transformSync(compiled, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }
  vm.runInNewContext(code, {
    module, exports: module.exports,
    require(id) {
      if (id === '../api/client') return { api }
      if (id.endsWith('.vue')) return { default: {} }
      if (id === 'vue') return { ...vue, onMounted(fn) { hooks.mounted.push(fn) }, onUnmounted(fn) { hooks.unmounted.push(fn) } }
      return requireViewModule(id)
    },
    console, Date, Error, AbortController,
  })
  return { state: module.exports.default.setup({}, { expose() {} }), unmount: () => hooks.unmounted.forEach(fn => fn()) }
}
const redisOverview = () => ({ available: true, mode: 'external', db: 2, total_keys: 5, scope: 'project', cleanup_scopes: ['cache'], categories: [{ category: 'rules', count: 2 }], scan_complete: true, warnings: [] })
const redisPage = (overrides = {}) => ({ items: [], next_cursor: '0', limit: 50, ...overrides })
const redisPreview = (overrides = {}) => ({ preview_token: 'test-preview', expires_at: new Date(Date.now() + 60000).toISOString(), scope: 'cache', keys: [], count: 2, truncated: false, next_cursor: '0', warnings: [], ...overrides })
const storageOverview = () => ({ driver: 'local', bucket: '', prefix: '', objects_count: 4, size_bytes: 1024, protected_count: 1, referenced_count: 2, scanned_count: 4, partial: false, scope: 'configured media storage', cleanup_supported: true })
const storagePage = (overrides = {}) => ({ driver: 'local', bucket: '', prefix: '', directory: '', directories: [], objects: [], next_cursor: '', partial: false, ...overrides })
const storagePreview = (overrides = {}) => ({ preview_token: 'test-preview', expires_at: Date.now() + 60000, retain_days: 30, cutoff: 1, candidates_count: 2, size_bytes: 2048, protected_count: 1, referenced_count: 1, scanned_count: 4, partial: false, next_cursor: '', objects: [], ...overrides })

test('Redis pagination keeps cursor history and changing filters resets the page', async () => {
  const calls = []
  const page = mount('Redis', { getRedisKeys: async (...args) => { calls.push(args); return redisPage({ next_cursor: args[0] === '0' ? '42' : '0' }) } })
  await page.state.loadKeys()
  await page.state.nextPage()
  assert.equal(page.state.cursor.value, '42')
  assert.deepEqual(plain(page.state.cursorHistory.value), ['0'])
  await page.state.previousPage()
  assert.equal(page.state.cursor.value, '0')
  page.state.prefix.value = 'rules:cooldown:'
  await page.state.applyFilter()
  assert.deepEqual(calls.at(-1).slice(0, 3), ['0', 'rules:cooldown:', 50])
  const signal = calls.at(-1)[3]
  assert.equal(signal.aborted, false)
  assert.equal(page.state.cursorHistory.value.length, 0)
  page.unmount()
  assert.equal(signal.aborted, true)
})

test('late Redis key and detail replies cannot overwrite a newer filter or unmounted page', async () => {
  const old = deferred(), fresh = deferred(), detail = deferred()
  const api = { getRedisKeys: (cursor, prefix) => prefix ? fresh.promise : old.promise, getRedisKey: () => detail.promise }
  const page = mount('Redis', api)
  const first = page.state.loadKeys()
  const request = page.state.showDetail('rules:window:cam1')
  page.state.appliedPrefix.value = 'rules:'
  const second = page.state.loadKeys()
  fresh.resolve(redisPage({ items: [{ key: 'rules:current' }] })); await second
  old.resolve(redisPage({ items: [{ key: 'rules:stale' }] })); await first
  detail.resolve({ key: 'rules:stale', value_preview: '[redacted]' }); await request
  assert.equal(page.state.keyPage.value.items[0].key, 'rules:current')
  assert.equal(page.state.detail.value, null)
  const late = deferred()
  api.getRedisKeys = () => late.promise
  const lateRequest = page.state.loadKeys()
  page.unmount()
  late.resolve(redisPage({ items: [{ key: 'late' }] })); await lateRequest
  assert.equal(page.state.keyPage.value, null)
})

test('editing then restoring a Redis prefix invalidates the pending cleanup preview', async () => {
  const pending = deferred()
  const page = mount('Redis', { previewRedisCleanup: () => pending.promise })
  page.state.overview.value = redisOverview()
  const request = page.state.previewCleanup()
  page.state.prefix.value = 'rules:'
  page.state.prefix.value = ''
  pending.resolve(redisPreview()); await request
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.previewLoading.value, false)
  assert.equal(page.state.confirmed.value, false)
  page.unmount()
})

test('Redis cleanup requires a fresh confirmed preview and reports actual deleted and skipped keys', async () => {
  const calls = []
  const page = mount('Redis', {
    cleanupRedis: async (body) => { calls.push(body); return { deleted: 1, skipped: 1 } },
    getRedis: async () => redisOverview(), getRedisKeys: async () => redisPage(),
  })
  page.state.overview.value = redisOverview(); page.state.cleanupPreview.value = redisPreview()
  await page.state.executeCleanup(); assert.equal(calls.length, 0)
  page.state.confirmed.value = true; page.state.cleanupPreview.value.expires_at = '1970-01-01T00:00:00Z'
  await page.state.executeCleanup(); assert.equal(calls.length, 0); assert.match(page.state.cleanupError.value, /过期/)
  page.state.cleanupPreview.value = redisPreview(); page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.deepEqual(plain(calls[0]), { preview_token: 'test-preview', confirm: true })
  assert.match(page.state.cleanupMessage.value, /删除 1.*跳过 1/)
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.confirmed.value, false)
  page.unmount()
})

test('Redis offline state cannot preview a cleanup and failed execution clears the token', async () => {
  let previews = 0
  const page = mount('Redis', { previewRedisCleanup: async () => { previews++; return redisPreview() }, cleanupRedis: async () => { throw new Error('expired preview') } })
  page.state.overview.value = { ...redisOverview(), available: false }
  await page.state.previewCleanup(); assert.equal(previews, 0)
  page.state.overview.value.available = true; page.state.cleanupPreview.value = redisPreview(); page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.cleanupMessage.value, '')
  assert.match(page.state.cleanupError.value, /expired preview/)
  page.unmount()
})

test('Redis partial cleanup failures remain visible and do not appear as a full success', async () => {
  const page = mount('Redis', {
    cleanupRedis: async () => ({ deleted: 1, skipped: 0, error_count: 2, warnings: ['部分键读取失败'] }),
    getRedis: async () => redisOverview(), getRedisKeys: async () => redisPage(),
  })
  page.state.overview.value = redisOverview(); page.state.cleanupPreview.value = redisPreview(); page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.equal(page.state.cleanupIncomplete.value, true)
  assert.match(page.state.cleanupMessage.value, /失败 2.*部分键读取失败/)
  page.unmount()
})

test('Redis cleanup advances empty bounded scans, preserves opaque offsets, and resets when the prefix changes', async () => {
  const calls = []
  const page = mount('Redis', {
    previewRedisCleanup: async (body) => { calls.push(body); return redisPreview({ count: body.cursor === '0' ? 0 : 1, truncated: true, next_cursor: body.cursor === '0' ? '42:17' : '99:3' }) },
    cleanupRedis: async () => ({ deleted: 1, skipped: 0 }),
    getRedis: async () => redisOverview(), getRedisKeys: async () => redisPage(),
  })
  page.state.overview.value = redisOverview()
  await page.state.previewCleanup()
  assert.equal(page.state.cleanupPreview.value.count, 0)
  assert.equal(page.state.cleanupPreview.value.truncated, true)
  await page.state.continueScan()
  assert.deepEqual(plain(calls), [{ scope: 'cache', prefix: '', cursor: '0' }, { scope: 'cache', prefix: '', cursor: '42:17' }])
  await page.state.continueScan(); assert.equal(calls.length, 2)
  page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.equal(page.state.nextScanCursor.value, '99:3')
  await page.state.continueScan()
  assert.equal(calls.at(-1).cursor, '99:3')
  page.state.prefix.value = 'rules:'
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.scanCursor.value, '0')
  assert.equal(page.state.nextScanCursor.value, '0')
  page.unmount()
})

test('Storage browsing rejects stale pages and follows opaque cursors', async () => {
  const old = deferred(), fresh = deferred(), late = deferred()
  let lastSignal
  const page = mount('Storage', { getStorageObjects: (cursor, _limit, _directory, signal) => {
    lastSignal = signal
    return cursor === 'old' ? old.promise : cursor === 'new' ? fresh.promise : late.promise
  } })
  const first = page.state.loadObjects('old', [])
  const second = page.state.loadObjects('new', [''])
  fresh.resolve(storagePage({ objects: [{ key: 'snapshots/current.jpg' }], next_cursor: 'next' })); await second
  old.resolve(storagePage({ objects: [{ key: 'snapshots/stale.jpg' }] })); await first
  assert.equal(page.state.objectPage.value.objects[0].key, 'snapshots/current.jpg')
  assert.equal(page.state.cursor.value, 'new')
  const request = page.state.loadObjects('late', ['', 'new'])
  page.unmount()
  assert.equal(lastSignal.aborted, true)
  late.resolve(storagePage({ objects: [{ key: 'late' }] })); await request
  assert.equal(page.state.objectPage.value, null)
})

test('Storage fetches only the opened directory, resets pagination and retains location on refresh', async () => {
  const calls = []
  const page = mount('Storage', {
    getStorage: async () => storageOverview(),
    getStorageObjects: async (cursor, limit, directory) => {
      calls.push({ cursor, limit, directory })
      return storagePage({ directory, next_cursor: cursor ? '' : 'next-page', directories: directory ? [] : [{ key: 'images/', name: 'images', size_bytes: 4096, objects_count: 2, size_partial: false }] })
    },
  })
  await page.state.loadObjects()
  assert.equal(calls.length, 1, 'listing root must not prefetch child file lists')
  assert.equal(page.state.objectPage.value.directories[0].size_bytes, 4096)
  await page.state.nextPage()
  assert.equal(page.state.cursorHistory.value.length, 1)
  await page.state.openDirectory('images/')
  assert.deepEqual(calls.at(-1), { cursor: '', limit: 50, directory: 'images/' })
  assert.equal(page.state.cursorHistory.value.length, 0)
  await page.state.openDirectory('images/events/')
  assert.equal(page.state.parentDirectory.value, 'images/')
  assert.deepEqual(plain(page.state.breadcrumbs.value), [{ name: 'images', key: 'images/' }, { name: 'events', key: 'images/events/' }])
  await page.state.refresh()
  assert.equal(calls.at(-1).directory, 'images/events/')
  await page.state.openDirectory(page.state.parentDirectory.value)
  assert.equal(page.state.directory.value, 'images/')
  page.unmount()
})

test('Storage rejects flat or mismatched directory replies instead of pretending they are folder contents', async () => {
  const page = mount('Storage', { getStorageObjects: async () => ({ objects: [{ key: 'images/events/nested.jpg' }] }) })
  await page.state.loadObjects()
  assert.equal(page.state.objectPage.value, null)
  assert.match(page.state.objectsError.value, /当前目录列表/)
  page.unmount()
})

test('Storage cleanup preview rejects invalid retention and stale replies after parameter changes', async () => {
  let calls = 0
  const pending = deferred()
  const page = mount('Storage', { previewStorageCleanup: () => { calls++; return pending.promise } })
  page.state.overview.value = storageOverview()
  page.state.retainDays.value = 0
  await page.state.previewCleanup(); assert.equal(calls, 0)
  page.state.retainDays.value = 30
  const request = page.state.previewCleanup()
  page.state.retainDays.value = 7; page.state.retainDays.value = 30
  pending.resolve(storagePreview()); await request
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.previewLoading.value, false)
  page.unmount()
})

test('Storage cleanup requires confirmation, clears its token, and reports partial failures truthfully', async () => {
  const calls = []
  const page = mount('Storage', {
    cleanupStorage: async (body) => { calls.push(body); return { deleted_count: 1, skipped_count: 2, failed_count: 1, freed_bytes: 1024, partial: true } },
    getStorage: async () => storageOverview(), getStorageObjects: async () => storagePage(),
  })
  page.state.overview.value = storageOverview(); page.state.cleanupPreview.value = storagePreview()
  await page.state.executeCleanup(); assert.equal(calls.length, 0)
  page.state.confirmed.value = true; page.state.cleanupPreview.value.expires_at = 1
  await page.state.executeCleanup(); assert.equal(calls.length, 0)
  page.state.cleanupPreview.value = storagePreview(); page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.deepEqual(plain(calls[0]), { preview_token: 'test-preview', confirm: true })
  assert.match(page.state.cleanupMessage.value, /删除 1.*跳过 2.*失败 1/)
  assert.equal(page.state.cleanupIncomplete.value, true)
  assert.equal(page.state.cleanupPreview.value, null)
  page.unmount()
})

test('Storage execution failure never displays a successful cleanup', async () => {
  const page = mount('Storage', { cleanupStorage: async () => { throw new Error('storage unavailable') } })
  page.state.overview.value = storageOverview(); page.state.cleanupPreview.value = storagePreview(); page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.equal(page.state.cleanupMessage.value, '')
  assert.equal(page.state.cleanupPreview.value, null)
  assert.equal(page.state.cleaning.value, false)
  assert.match(page.state.cleanupError.value, /storage unavailable/)
  page.unmount()
})

test('Storage protection reasons are explained in Chinese and unknown codes remain visible', () => {
  const page = mount('Storage', {})
  assert.match(page.state.protectionLabel('calibration_basemap'), /标定底图/)
  assert.match(page.state.protectionLabel('recording_ring'), /环形录像/)
  assert.match(page.state.protectionLabel('database_reference'), /数据库.*引用/)
  assert.match(page.state.protectionLabel('reference_check_unavailable'), /无法核验/)
  assert.match(page.state.protectionLabel('unknown_object'), /未识别用途.*不代表缺少数据库记录/)
  assert.equal(page.state.kindLabel('recording'), '云端连续录像')
  assert.equal(page.state.cleanupLabel({ protected: true, referenced: false, protection_reason: 'recording_archive' }), '由录像管理清理')
  assert.equal(page.state.protectionLabel('new_backend_reason'), 'new_backend_reason')
  page.unmount()
})

test('Storage cleanup can advance past protected batches and retains continuation after execution', async () => {
  const calls = []
  const page = mount('Storage', {
    previewStorageCleanup: async (body) => { calls.push(body); return storagePreview({ candidates_count: body.cursor ? 2 : 0, partial: true, next_cursor: body.cursor ? 'third-batch' : 'second-batch' }) },
    cleanupStorage: async () => ({ deleted_count: 2, skipped_count: 0, failed_count: 0, freed_bytes: 2048, partial: true }),
    getStorage: async () => storageOverview(), getStorageObjects: async () => storagePage(),
  })
  page.state.overview.value = storageOverview()
  await page.state.previewCleanup(); await page.state.continueScan()
  assert.deepEqual(plain(calls), [{ retain_days: 30, cursor: '' }, { retain_days: 30, cursor: 'second-batch' }])
  await page.state.continueScan(); assert.equal(calls.length, 2)
  page.state.confirmed.value = true
  await page.state.executeCleanup()
  assert.equal(page.state.nextScanCursor.value, 'third-batch')
  await page.state.continueScan()
  assert.equal(calls.at(-1).cursor, 'third-batch')
  page.state.retainDays.value = 7
  assert.equal(page.state.nextScanCursor.value, '')
  assert.equal(page.state.scanCursor.value, '')
  page.unmount()
})

test('infrastructure API methods encode key cursors and send only preview tokens to execute cleanup', async () => {
  const calls = []
  const { api } = loadTypeScript('src/api/client.ts', { fetch: async (url, init) => { calls.push({ url, init }); return { ok: true, json: async () => ({}) } } })
  await api.getRedisKeys('42', 'rules:key&with=separator')
  await api.getStorageObjects('opaque+/=', 50, 'images/目录 & 录像/')
  await api.cleanupRedis({ preview_token: 'test-preview', confirm: true })
  await api.cleanupStorage({ preview_token: 'test-preview', confirm: true })
  assert.equal(new URL(calls[0].url, 'https://example.test').searchParams.get('prefix'), 'rules:key&with=separator')
  assert.equal(new URL(calls[1].url, 'https://example.test').searchParams.get('cursor'), 'opaque+/=')
  assert.equal(new URL(calls[1].url, 'https://example.test').searchParams.get('directory'), 'images/目录 & 录像/')
  for (const call of calls.slice(2)) {
    assert.equal(call.init.method, 'POST')
    assert.equal(call.init.credentials, 'include')
    assert.deepEqual(JSON.parse(call.init.body), { preview_token: 'test-preview', confirm: true })
  }
})
