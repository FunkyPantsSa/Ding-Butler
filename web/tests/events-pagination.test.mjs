import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const plain = value => JSON.parse(JSON.stringify(value))
const deferred = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}
const event = (id, overrides = {}) => ({ id, stream_id: 'cam1', event_type: 'fall', severity: 'high', summary: id, status: 'open', occurred_at: 200, ...overrides })
const counts = (overrides = {}) => ({ total: 41, pending: 20, acked: 15, false_positive: 6, high: 10, ...overrides })
function mount(overrides = {}, initialStore = {}) {
  const source = readFileSync(new URL('../src/views/EventsView.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'events-pagination' }).content, { loader: 'ts', format: 'cjs' }).code
  const route = vue.reactive({ params: {} })
  const module = { exports: {} }, mounted = [], unmounted = [], timers = new Map()
  const calls = { pages: [], stats: [], marks: [], clears: 0 }
  const store = vue.reactive({ streams: [], events: [], toasts: [], sseConnected: false,
    resetEvents() { this.events = []; this.toasts = [] }, ...initialStore })
  const api = {
    getEvents: async params => ({ events: [event(`page-${params.page}`)], page: Number(params.page), page_size: Number(params.page_size), has_more: Number(params.page) * Number(params.page_size) < 41 }),
    getEventStats: async () => counts(),
    updateEventStatus: async () => ({}), clearEvents: async () => ({}),
    getEventDetail: async id => event(id), ...overrides,
  }
  const instrumented = {
    ...api,
    getEvents(params, signal) { calls.pages.push({ params: plain(params), signal }); return api.getEvents(params, signal) },
    getEventStats(params, signal) { calls.stats.push({ params: plain(params), signal }); return api.getEventStats(params, signal) },
    updateEventStatus(id, status) { calls.marks.push({ id, status }); return api.updateEventStatus(id, status) },
    clearEvents() { calls.clears++; return api.clearEvents() },
  }
  let timerID = 0
  const timerApi = {
    setTimeout(fn) { timers.set(++timerID, fn); return timerID },
    clearTimeout(id) { timers.delete(id) },
  }
  vm.runInNewContext(code, { module, exports: module.exports, console, AbortController, window: { ...timerApi, matchMedia: () => ({ matches: false }) }, ...timerApi,
    require(id) {
      if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onUnmounted(fn) { unmounted.push(fn) } }
      if (id === '../api/client') return { api: instrumented }
      if (id === '../stores/butler') return { useButlerStore: () => store }
      if (id === 'vue-router') return { useRoute: () => route, useRouter: () => ({}) }
      if (id.endsWith('.vue')) return {}
      return requireViewModule(id)
    },
  })
  const scope = vue.effectScope()
  const state = scope.run(() => module.exports.default.setup({}, { expose() {} }))
  return {
    state, store, calls, mounted, timers, route,
    async flushTimers() {
      for (const [id, run] of [...timers]) {
        timers.delete(id)
        run()
      }
      await new Promise(setImmediate)
    },
    dispose() { unmounted.forEach(fn => fn()); scope.stop() },
  }
}

test('event timeline loads bounded pages and gets full-filter statistics only once while paging', async () => {
  const view = mount()
  await view.mounted[0]()
  assert.deepEqual(view.calls.pages[0].params, { include_visits: 'true', compact_visits: 'true', page: '1', page_size: '10' })
  assert.deepEqual(view.calls.stats[0].params, { include_visits: 'true', compact_visits: 'true' })
  assert.equal(view.state.stats.value.total, 41)
  assert.equal(view.state.totalPages.value, 5)
  await view.state.changePage(2)
  assert.equal(view.state.page.value, 2)
  assert.deepEqual(plain(view.state.events.value).map(ev => ev.id), ['page-2'])
  assert.equal(view.calls.stats.length, 1)
  await view.state.changePage(5)
  await view.state.changePage(6)
  assert.equal(view.calls.pages.length, 3, 'no request past the last page')
  await view.state.changePage(2)
  assert.equal(view.state.page.value, 2)
  await view.state.changePage(0)
  assert.equal(view.calls.pages.length, 4)
  view.dispose()
})

test('the preview follows the selected event and updates when that event leaves the page', async () => {
  const first = event('first', { snapshot_url: '/first.jpg' })
  const second = event('second', { snapshot_url: '/second.jpg' })
  const noSnapshot = event('missing')
  const view = mount({ getEventDetail: async () => second, getEvents: async ({ page }) => ({ events: page === '1' ? [first, second, noSnapshot] : [noSnapshot], has_more: page === '1' }) })
  await view.state.reload()
  assert.equal(view.state.selectedEvent.value.id, 'first')
  view.route.params.eventId = 'second'
  await new Promise(setImmediate)
  assert.equal(view.state.selectedEvent.value.id, 'second')
  assert.match(view.state.snapshotKey.value, /second\.jpg/)
  delete view.route.params.eventId
  await vue.nextTick()
  await view.state.changePage(2)
  assert.equal(view.state.selectedEvent.value.id, 'missing')
  assert.equal(view.state.snapshotKey.value, '')
  view.dispose()
})

test('filters reset to page one, include the whole time range in statistics, and page size changes reuse counts', async () => {
  const view = mount()
  await view.state.reload()
  await view.state.changePage(2)
  view.state.streamFilter.value = 'cam2'
  view.state.typeFilter.value = 'fire'
  await view.state.applyTimeRange({ from: '2026-12-01T10:00', to: '2026-12-01T11:00', minutes: 60 })
  const filters = { include_visits: 'true', stream_id: 'cam2', type: 'fire', from: String(new Date('2026-12-01T10:00').getTime()), to: String(new Date('2026-12-01T11:00').getTime()) }
  assert.deepEqual(view.calls.pages.at(-1).params, { ...filters, page: '1', page_size: '10' })
  assert.deepEqual(view.calls.stats.at(-1).params, filters)
  assert.equal(view.state.page.value, 1)
  assert.equal(view.state.presetMinutes.value, 60)
  assert.equal(view.store.eventListBrowsing.presetMinutes, 60)
  view.state.pageSize.value = 50
  await view.state.changePageSize()
  assert.deepEqual(view.calls.pages.at(-1).params, { ...filters, page: '1', page_size: '50' })
  assert.equal(view.calls.stats.length, 2)
  assert.equal(view.state.totalPages.value, 1)
  view.dispose()
})

test('custom time edits apply together and an invalid draft keeps the current event results', async () => {
  const view = mount()
  await view.state.applyTimeRange({ from: '2026-12-01T10:00', to: '2026-12-01T11:00', minutes: 60 })
  await view.state.changePage(2)
  view.state.toggleCustomRange()
  view.state.draftFromTime.value = '2026-12-04T10:00:14'
  view.state.draftToTime.value = '2026-12-04T09:00:37'
  await view.state.submitCustomRange()
  assert.match(view.state.rangeError.value, /开始时间不能晚于结束时间/)
  assert.equal(view.state.showCustomRange.value, true)
  assert.equal(view.state.page.value, 2)
  assert.equal(view.state.presetMinutes.value, 60)
  assert.equal(view.calls.pages.length, 2)

  view.state.draftToTime.value = '2026-12-04T11:00:37'
  await view.state.submitCustomRange()
  const range = {
    include_visits: 'true',
    compact_visits: 'true',
    from: String(new Date('2026-12-04T10:00:14').getTime()),
    to: String(new Date('2026-12-04T11:00:37').getTime()),
  }
  assert.deepEqual(view.calls.pages.at(-1).params, { ...range, page: '1', page_size: '10' })
  assert.deepEqual(view.calls.stats.at(-1).params, range)
  assert.equal(view.state.showCustomRange.value, false)
  assert.equal(view.state.presetMinutes.value, null)
  view.state.toggleCustomRange()
  assert.equal(view.state.draftToTime.value, '2026-12-04T11:00:37')
  await view.state.applyTimeRange({ from: '', to: '' })
  assert.deepEqual(view.calls.stats.at(-1).params, { include_visits: 'true', compact_visits: 'true' })
  view.dispose()
})

test('time filtering publishes matching rows and counts together even if one reply arrives first', async () => {
  const pageReply = deferred(), statsReply = deferred()
  const view = mount({ getEvents: () => pageReply.promise, getEventStats: () => statsReply.promise })
  const request = view.state.applyTimeRange({ from: '2026-12-01T10:00', to: '2026-12-01T11:00', minutes: 60 })
  pageReply.resolve({ events: [event('matched')], has_more: false })
  await new Promise(setImmediate)
  assert.equal(view.state.events.value.length, 0)
  assert.equal(view.state.loading.value, true)
  assert.equal(view.state.statsLoading.value, true)
  statsReply.resolve(counts({ total: 1 }))
  await request
  assert.equal(view.state.events.value[0].id, 'matched')
  assert.equal(view.state.stats.value.total, 1)
  assert.equal(view.state.loading.value, false)
  view.dispose()
})

test('high-risk filtering keeps the other filters and ignores medium-risk live arrivals', async () => {
  const view = mount()
  view.state.streamFilter.value = 'cam2'
  view.state.typeFilter.value = 'fire'
  const from = '2026-12-06T12:00:00'
  const occurred = new Date('2026-12-06T12:01:00').getTime()
  await view.state.applyTimeRange({ from, to: '' })
  await view.state.changePage(2)
  await view.state.toggleHighRisk()
  const filters = { include_visits: 'true', stream_id: 'cam2', type: 'fire', from: String(new Date(from).getTime()) }
  assert.deepEqual(view.calls.pages.at(-1).params, { ...filters, severity: 'high', page: '1', page_size: '10' })
  assert.deepEqual(view.calls.stats.at(-1).params, { ...filters, severity: 'high' })

  view.store.events = [event('medium', { stream_id: 'cam2', event_type: 'fire', severity: 'medium', occurred_at: occurred })]
  await vue.nextTick()
  assert.equal(view.state.hasUpdates.value, false)
  assert.equal(view.timers.size, 0)
  view.store.events = [event('high', { stream_id: 'cam2', event_type: 'fire', occurred_at: occurred }), ...view.store.events]
  await vue.nextTick()
  assert.equal(view.state.hasUpdates.value, true)
  await view.flushTimers()
  assert.deepEqual(view.calls.pages.at(-1).params, { ...filters, severity: 'high', page: '1', page_size: '10' })
  assert.deepEqual(view.calls.stats.at(-1).params, { ...filters, severity: 'high' })
  assert.equal(view.state.hasUpdates.value, false)

  await view.state.toggleHighRisk()
  assert.equal(view.state.highRiskOnly.value, false)
  assert.deepEqual(view.calls.stats.at(-1).params, filters)
  view.dispose()
})

test('cancelled and late page/statistics replies cannot overwrite new filters or unmounted state', async () => {
  const oldPage = deferred(), oldStats = deferred(), freshPage = deferred(), freshStats = deferred()
  const view = mount({
    getEvents: params => params.type === 'fire' ? freshPage.promise : oldPage.promise,
    getEventStats: params => params.type === 'fire' ? freshStats.promise : oldStats.promise,
  })
  const first = view.state.reload()
  view.state.typeFilter.value = 'fire'
  const second = view.state.reload()
  assert.equal(view.calls.pages[0].signal.aborted, true)
  freshPage.resolve({ events: [event('fresh')], has_more: false })
  freshStats.resolve(counts({ total: 1 }))
  await second
  oldPage.resolve({ events: [event('old')], has_more: true })
  oldStats.resolve(counts({ total: 900 }))
  await first
  assert.equal(view.state.events.value[0].id, 'fresh')
  assert.equal(view.state.stats.value.total, 1)
  const pending = deferred()
  const unmounted = mount({ getEvents: () => pending.promise })
  const request = unmounted.state.reload()
  unmounted.dispose()
  pending.resolve({ events: [event('private')], has_more: false })
  await request
  assert.equal(unmounted.calls.pages[0].signal.aborted, true)
  assert.deepEqual(plain(unmounted.state.events.value), [])
  view.dispose()
})

test('invalid ranges send no requests and statistics errors do not hide a successful event page', async () => {
  const view = mount({ getEventStats: async () => { throw new Error('统计服务不可用') } })
  view.state.fromTime.value = '2026-12-02T10:00'
  view.state.toTime.value = '2026-12-01T10:00'
  await view.state.reload()
  assert.match(view.state.loadError.value, /开始时间不能晚于结束时间/)
  assert.equal(view.calls.pages.length, 0)
  assert.equal(view.calls.stats.length, 0)
  view.state.toTime.value = ''
  await view.state.reload()
  assert.equal(view.state.events.value.length, 1)
  assert.equal(view.state.loadError.value, '')
  assert.match(view.state.statsError.value, /统计服务不可用/)
  assert.equal(view.state.loading.value, false)
  view.dispose()
})

test('acknowledging preserves the current page and refreshes full-filter counts', async () => {
  const view = mount()
  await view.state.reload()
  await view.state.changePage(2)
  await view.state.mark('page-2', 'acked')
  assert.deepEqual(view.calls.marks, [{ id: 'page-2', status: 'acked' }])
  assert.equal(view.state.page.value, 2)
  assert.equal(view.calls.stats.length, 2)
  assert.equal(view.calls.clears, 0)
  view.dispose()
})

test('SSE updates matching visible clips while history pages stay fixed and old cache does not undo acknowledgment', async () => {
  const cached = event('visible', { status: 'open' })
  const view = mount({ getEvents: async () => ({ events: [event('visible', { status: 'acked' })], has_more: true }) }, { events: [cached, event('cached-history')] })
  await view.state.reload()
  await view.state.changePage(2)
  view.store.events = [event('other-new'), ...view.store.events]
  await vue.nextTick()
  assert.equal(view.state.events.value.length, 1)
  assert.equal(view.state.events.value[0].status, 'acked', 'an unchanged stale cache record cannot overwrite fresh API status')
  assert.equal(view.state.hasUpdates.value, true)
  assert.equal(view.timers.size, 0)
  view.state.hasUpdates.value = false
  view.store.events = view.store.events.map(ev => ev.id === 'visible' ? { id: ev.id, clip_status: 'ready', clip_url: '/ready.mp4' } : ev)
  await vue.nextTick()
  assert.equal(view.state.events.value.length, 1)
  assert.equal(view.state.events.value[0].clip_url, '/ready.mp4')
  assert.equal(view.state.events.value[0].status, 'acked')
  assert.equal(view.state.page.value, 2)
  assert.equal(view.state.hasUpdates.value, false)
  view.dispose()
})

test('SSE batches new events on page one and refreshes rows and totals without clearing the current view', async () => {
  const refresh = deferred(), refreshStats = deferred()
  const old = event('old'), first = event('new-first'), second = event('new-second', { clip_status: 'ready' })
  let refreshing = false
  const view = mount({
    getEvents: async () => refreshing ? refresh.promise : { events: [old], has_more: false },
    getEventStats: async () => refreshing ? refreshStats.promise : counts({ total: 1 }),
  })
  await view.mounted[0]()
  refreshing = true
  view.store.events = [first]
  await vue.nextTick()
  view.store.events = [second, first]
  await vue.nextTick()
  assert.equal(view.timers.size, 1)
  await view.flushTimers()
  assert.equal(view.calls.pages.length, 2)
  assert.equal(view.calls.stats.length, 2)
  assert.equal(view.state.events.value[0].id, 'old')
  assert.equal(view.state.stats.value.total, 1)

  refresh.resolve({ events: [second, first, old], has_more: false })
  await new Promise(setImmediate)
  assert.equal(view.state.events.value[0].id, 'old')
  assert.equal(view.state.stats.value.total, 1)
  refreshStats.resolve(counts({ total: 3 }))
  await new Promise(setImmediate)
  assert.deepEqual(plain(view.state.events.value).map(ev => ev.id), ['new-second', 'new-first', 'old'])
  assert.equal(view.state.selectedEvent.value.id, 'old', 'live refresh preserves the current selection')
  assert.equal(view.state.stats.value.total, 3)
  assert.equal(view.timers.size, 0)
  view.dispose()
})

test('new events received during a list request schedule a follow-up refresh', async () => {
  const pending = deferred()
  const incoming = event('incoming')
  let requestCount = 0
  const view = mount({ getEvents: async () => ++requestCount === 1 ? pending.promise : { events: [incoming] } })
  const request = view.state.reload()
  view.store.events = [incoming]
  await vue.nextTick()
  assert.equal(view.timers.size, 0)
  pending.resolve({ events: [] })
  await request
  await vue.nextTick()
  assert.equal(view.timers.size, 1)
  await view.flushTimers()
  assert.equal(view.state.events.value[0].id, 'incoming')

  view.store.events = [event('after'), incoming]
  await vue.nextTick()
  assert.equal(view.timers.size, 1)
  view.dispose()
  assert.equal(view.timers.size, 0)
  assert.equal(view.calls.pages.length, 2)
})

test('a clip becoming ready during a page request survives an older HTTP response', async () => {
  const pending = deferred()
  const view = mount({ getEvents: () => pending.promise })
  const request = view.state.reload()
  view.store.events = [event('visible', { clip_status: 'ready', clip_url: '/ready.mp4' })]
  await vue.nextTick()
  pending.resolve({ events: [event('visible', { clip_status: 'processing' })], has_more: false })
  await request
  assert.equal(view.state.events.value[0].clip_status, 'ready')
  assert.equal(view.state.events.value[0].clip_url, '/ready.mp4')
  view.dispose()
})

test('deleting enough events while refreshing a later page clamps to the remaining final page', async () => {
  let total = 41
  const view = mount({ getEventStats: async () => counts({ total }) })
  await view.state.reload()
  await view.state.changePage(3)
  total = 11
  await view.state.mark('page-3', 'false_positive')
  assert.equal(view.state.page.value, 2)
  assert.equal(view.calls.pages.at(-1).params.page, '2')
  assert.equal(view.calls.stats.length, 2, 'clamping does not need another aggregate query')
  view.dispose()
})

test('fresh page has_more allows advancing past cached statistics after new events arrive', async () => {
  const view = mount({
    getEventStats: async () => counts({ total: 20 }),
    getEvents: async ({ page }) => ({ events: [event(`page-${page}`)], has_more: Number(page) < 3 }),
  })
  await view.state.reload()
  assert.equal(view.state.totalPages.value, 2)
  await view.state.changePage(2)
  assert.equal(view.state.hasMore.value, true)
  await view.state.changePage(3)
  assert.equal(view.state.page.value, 3)
  assert.equal(view.state.events.value[0].id, 'page-3')
  assert.equal(view.state.totalPages.value, 3)
  assert.equal(view.calls.stats.length, 1)
  view.dispose()
})

test('page changes preserve a statistics failure until the counts are retried', async () => {
  const view = mount({ getEventStats: async () => { throw new Error('统计服务不可用') } })
  await view.state.reload()
  await view.state.changePage(2)
  assert.match(view.state.statsError.value, /统计服务不可用/)
  assert.equal(view.calls.stats.length, 1)
  view.dispose()
})

test('detail selection ignores old replies and reports missing records without showing stale fallback data', async () => {
  const old = deferred(), current = deferred()
  const view = mount({ getEventDetail: id => id === 'old' ? old.promise : current.promise })
  const first = view.state.inspectEvent('old')
  const second = view.state.inspectEvent('current')
  current.resolve(event('current', { summary: 'fresh-detail' }))
  await second
  old.resolve(event('old'))
  await first
  assert.equal(view.state.detailEv.value.id, 'current')
  assert.equal(view.state.detailLoading.value, false)
  const pending = deferred()
  const closing = mount({ getEventDetail: () => pending.promise })
  const load = closing.state.inspectEvent('closed')
  closing.state.closeDetail()
  pending.resolve(event('closed'))
  await load
  assert.equal(closing.state.detailEv.value, null)
  const missing = mount({ getEventDetail: async () => { throw Object.assign(new Error('event not found'), { status: 404 }) } })
  await missing.state.inspectEvent('deleted')
  assert.equal(missing.state.detailEv.value, null)
  assert.match(missing.state.actionError.value, /已被删除或清理/)
  view.dispose(); closing.dispose(); missing.dispose()
})

test('snapshot zoom stays bound to its event and closes on navigation', async () => {
  const record = event('visible', { snapshot_url: '/private-signed-snapshot' })
  const view = mount({ getEventDetail: async () => record })
  view.state.openSnapshot(event('without-snapshot'))
  assert.equal(view.state.enlargedSnapshot.value, null)
  view.state.openSnapshot(record)
  assert.equal(view.state.enlargedSnapshot.value.id, 'visible')
  assert.equal(view.state.alertSnapshotURL('visible'), '/api/events/visible/snapshot')
  view.route.params.eventId = 'visible'
  await new Promise(setImmediate)
  assert.equal(view.state.enlargedSnapshot.value, null)
  assert.equal(view.state.detailEv.value.id, 'visible')
  view.dispose()
})

test('failed actions keep a successfully loaded timeline and separate action errors from list failures', async () => {
  const view = mount({ updateEventStatus: async () => { throw Object.assign(new Error('event not found'), { status: 404 }) } })
  await view.state.reload()
  await view.state.mark('page-1', 'acked')
  assert.equal(view.state.events.value.length, 1)
  assert.equal(view.state.loadError.value, '')
  assert.match(view.state.actionError.value, /已被删除或清理/)
  assert.equal(view.state.markingId.value, '')
  view.dispose()
})

test('event timeline routes historical cleanup through the protected cleanup center', () => {
  const source = readFileSync(new URL('../src/views/EventsView.vue', import.meta.url), 'utf8')
  assert.match(source, /<RouterLink\b[^>]*\bto="\/cleanup">历史数据清理<\/RouterLink>/)
  assert.doesNotMatch(source, /clearEvents|清空全部事件|doClear|onClearClick/)
  const view = mount()
  assert.equal(view.calls.clears, 0)
  assert.equal(view.state.doClear, undefined)
  view.dispose()
})

test('SSE reconnection refreshes the current history page and statistics after a missed replay window', async () => {
  const view = mount()
  await view.state.reload()
  await view.state.changePage(2)
  view.store.sseConnected = true
  await vue.nextTick()
  await view.flushTimers()
  assert.equal(view.calls.pages.at(-1).params.page, '2')
  assert.equal(view.calls.stats.length, 2)
  view.store.sseConnected = false
  await vue.nextTick()
  view.store.sseConnected = true
  await vue.nextTick()
  await view.flushTimers()
  assert.equal(view.calls.stats.length, 3)
  view.dispose()
})

function mountEventStore(overrides = {}, subscribeEvents = () => () => {}) {
  const source = readFileSync(new URL('../src/stores/butler.ts', import.meta.url), 'utf8')
  const code = transformSync(source, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, timers = new Map()
  let timerID = 0
  vm.runInNewContext(code, { module, exports: module.exports,
    setTimeout(fn) { timers.set(++timerID, fn); return timerID }, clearTimeout(id) { timers.delete(id) },
    require(id) {
      if (id === '../api/client') return { api: { getEvents: async () => ({ events: [] }), ...overrides }, subscribeEvents }
      return requireViewModule(id)
    },
  })
  return { store: module.exports.useButlerStore(require('pinia').createPinia()), timers }
}

test('shared history preserves clip/new-event updates received during a pending list request', async () => {
  const pending = deferred()
  let receive
  const { store } = mountEventStore({ getEvents: () => pending.promise }, onEvent => { receive = onEvent; return () => {} })
  store.startSSE()
  const load = store.loadEvents()
  receive(event('new', { occurred_at: 300 }))
  receive(event('existing', { clip_status: 'ready', clip_url: '/ready' }))
  pending.resolve({ events: [event('existing', { status: 'acked', clip_status: 'processing' })] })
  await load
  assert.deepEqual(plain(store.events).map(item => item.id), ['new', 'existing'])
  assert.equal(store.events[1].clip_url, '/ready')
  assert.equal(store.events[1].status, 'acked')
  receive(event('existing', { status: 'open', clip_status: 'ready', clip_url: '/another-ready' }))
  assert.equal(store.events[1].status, 'acked', 'late clip jobs cannot undo human acknowledgment')
  store.stopSSE()
})

test('resetting events rejects old SSE/list callbacks and clears toast timers before reconnecting', async () => {
  const pending = deferred(), callbacks = []
  let stops = 0
  const { store, timers } = mountEventStore({ getEvents: () => pending.promise }, (onEvent, onStatus) => {
    callbacks.push({ onEvent, onStatus }); return () => { stops++ }
  })
  store.startSSE()
  callbacks[0].onEvent(event('old'))
  assert.equal(timers.size, 1)
  const load = store.loadEvents()
  store.resetEvents()
  assert.equal(timers.size, 0)
  assert.equal(stops, 1)
  assert.equal(callbacks.length, 2)
  callbacks[0].onEvent(event('queued-old'))
  callbacks[0].onStatus(true)
  pending.resolve({ events: [event('from-old-request')] })
  await load
  assert.deepEqual(plain(store.events), [])
  assert.deepEqual(plain(store.toasts), [])
  assert.equal(store.sseConnected, false)
  callbacks[1].onEvent(event('new'))
  assert.equal(store.events[0].id, 'new')
  store.stopSSE()
})

test('compact visit rows use the group count for pagination and their own preview URL', async () => {
  const group = event('vg_rv_first', { record_type: 'visit', event_type: 'rule_visit', rule_name: '宠物在床上',
    summary: '床上', snapshot_url: '/api/events/rv_first/snapshot',
    visit_group: { count: 4, duration_ms: 4536, start_ms: 100, end_ms: 400 } })
  const view = mount({
    getEvents: async () => ({ events: [group], has_more: false }),
    getEventStats: async () => counts({ total: 41, visit_count: 38, timeline_count: 7 }),
    getEventDetail: async () => group,
  })
  await view.state.applyTimeRange({ from: '2026-12-01T10:00', to: '2026-12-01T11:00' })
  assert.equal(view.state.totalPages.value, 1)
  assert.equal(view.state.selectedEvent.value.id, group.id)
  assert.equal(view.state.eventSnapshotURL(group), group.snapshot_url)
  assert.equal(view.state.eventSummary(group), '床上 · 4 段 · 合计 4.5 秒')
  assert.equal(view.state.shownVisitCount.value, 4)
  assert.equal(view.state.timelineEventLink(group).query.from, view.calls.pages[0].params.from)
  view.state.typeFilter.value = 'rule_visit'
  await view.state.reload()
  assert.equal(view.calls.pages.at(-1).params.compact_visits, undefined)
  view.dispose()
})
