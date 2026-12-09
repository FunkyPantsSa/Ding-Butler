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
const deferred = () => {
  let resolve, reject
  const promise = new Promise((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}
const daily = date => ({ date, total_events: 1, by_type: { fall: 1 }, hourly_active: Array(24).fill(0), heatmap: [], routine_insights: [], markdown: `# ${date}` })

function mount(getDailyReport) {
  const source = readFileSync(new URL('../src/views/ReportView.vue', import.meta.url), 'utf8')
  const code = transformSync(compileScript(parse(source).descriptor, { id: 'report-loading' }).content, { loader: 'ts', format: 'cjs' }).code
  const module = { exports: {} }, mounted = [], unmounted = [], calls = [], charts = []
  let disconnected = false
  vm.runInNewContext(code, {
    module, exports: module.exports, console, AbortController,
    getComputedStyle: () => ({ getPropertyValue: () => '#21322d' }),
    ResizeObserver: class { observe() {} disconnect() { disconnected = true } },
    require(id) {
      if (id === 'vue') return { ...vue, onMounted(fn) { mounted.push(fn) }, onUnmounted(fn) { unmounted.push(fn) } }
      if (id === '../api/client') return { api: { getDailyReport(date, signal) { calls.push({ date, signal }); return getDailyReport(date, signal) } } }
      if (id === 'echarts/core') return { use() {}, init() {
        const chart = { options: [], disposed: false, clears: 0, setOption(option) { this.options.push(option) }, clear() { this.clears++ }, resize() {}, dispose() { this.disposed = true } }
        charts.push(chart)
        return chart
      } }
      if (id.startsWith('echarts/')) return {}
      return requireViewModule(id)
    },
  })
  const scope = vue.effectScope()
  const state = scope.run(() => module.exports.default.setup({}, { expose() {} }))
  return { state, calls, charts, mounted, get disconnected() { return disconnected }, dispose() { unmounted.forEach(fn => fn()); scope.stop() } }
}

test('report date changes cancel the old request and keep only the latest response', async () => {
  const old = deferred(), fresh = deferred()
  const view = mount(date => date === '2026-12-01' ? old.promise : fresh.promise)
  view.state.dateStr.value = '2026-12-01'
  const first = view.state.load()
  view.state.dateStr.value = '2026-12-02'
  const second = view.state.load()
  assert.equal(view.calls[0].signal.aborted, true)
  assert.equal(view.state.loading.value, true)
  fresh.resolve(daily('2026-12-02'))
  await second
  old.resolve(daily('2026-12-01'))
  await first
  assert.equal(view.state.report.value.date, '2026-12-02')
  assert.equal(view.state.loading.value, false)
  assert.equal(view.state.loadError.value, '')
  view.dispose()
})

test('failed refresh clears the old date, reports the failure and can recover', async () => {
  let fail = false
  const view = mount(async date => { if (fail) throw new Error('日报服务暂时不可用'); return daily(date) })
  view.state.dateStr.value = '2026-12-01'
  await view.state.load()
  assert.equal(view.state.report.value.date, '2026-12-01')
  fail = true
  view.state.dateStr.value = '2026-12-02'
  await view.state.load()
  assert.equal(view.state.report.value, null)
  assert.match(view.state.loadError.value, /日报服务暂时不可用/)
  assert.equal(view.state.loading.value, false)
  fail = false
  await view.state.load()
  assert.equal(view.state.report.value.date, '2026-12-02')
  assert.equal(view.state.loadError.value, '')
  view.dispose()
})

test('empty or invalid dates do not silently request today and invalidate pending loads', async () => {
  const old = deferred()
  const view = mount(() => old.promise)
  view.state.dateStr.value = '2026-12-01'
  const pending = view.state.load()
  for (const date of ['', 'invalid', '2026-02-30']) {
    view.state.dateStr.value = date
    await view.state.load()
    assert.match(view.state.loadError.value, /日期/)
    assert.equal(view.state.loading.value, false)
  }
  assert.equal(view.calls.length, 1)
  assert.equal(view.calls[0].signal.aborted, true)
  old.resolve(daily('2026-12-01'))
  await pending
  assert.equal(view.state.report.value, null)
  view.dispose()
})

test('late errors cannot replace the new date or recreate charts after leaving the page', async () => {
  const old = deferred()
  const view = mount(date => date === '2026-12-01' ? old.promise : Promise.resolve(daily(date)))
  view.state.dateStr.value = '2026-12-01'
  const first = view.state.load()
  view.state.dateStr.value = '2026-12-02'
  await view.state.load()
  old.reject(new Error('旧请求失败'))
  await first
  assert.equal(view.state.report.value.date, '2026-12-02')
  assert.equal(view.state.loadError.value, '')
  view.dispose()

  const pending = deferred()
  const leaving = mount(() => pending.promise)
  leaving.state.barRef.value = {}
  leaving.mounted[0]()
  leaving.dispose()
  pending.resolve(daily('2026-12-03'))
  await Promise.resolve()
  await vue.nextTick()
  assert.equal(leaving.calls[0].signal.aborted, true)
  assert.equal(leaving.state.report.value, null)
  assert.equal(leaving.charts.length, 0)
  assert.equal(leaving.disconnected, true)
})

test('loading a different date clears existing charts and disposal releases chart instances', async () => {
  const next = deferred()
  const view = mount(date => date === '2026-12-02' ? next.promise : Promise.resolve(daily(date)))
  view.state.dateStr.value = '2026-12-01'
  view.state.barRef.value = {}
  await view.mounted[0]()
  assert.equal(view.charts.length, 1)
  assert.equal(view.charts[0].options.length, 1)
  view.state.dateStr.value = '2026-12-02'
  const load = view.state.load()
  assert.equal(view.state.report.value, null)
  assert.equal(view.charts[0].clears, 1)
  next.resolve(daily('2026-12-02'))
  await load
  assert.equal(view.charts[0].options.length, 2)
  view.dispose()
  assert.equal(view.charts.every(chart => chart.disposed), true)
})

test('recent report events link to their recording and skip unavailable snapshots', async () => {
  const events = [
    { id: 'latest', stream_id: 'cam-b', occurred_at: 1796092230000, snapshot_url: '/api/media/latest' },
    { id: 'older', stream_id: 'cam-a', occurred_at: 1796092200000, snapshot_url: '/api/media/older' },
  ]
  const view = mount(async date => ({
    ...daily(date), recent_events: events, markdown: '# 日报\n\n## 最近事件\n- 事件摘要',
  }))
  await view.state.load()
  assert.equal(view.state.snapshotEvent.value.id, 'latest')
  const link = view.state.playbackLink(view.state.recentEvents.value[0])
  assert.equal(link.name, 'playback')
  assert.equal(link.query.stream_id, 'cam-b')
  assert.equal(link.query.event_id, 'latest')
  assert.equal(link.query.time, '1796092230000')
  assert.equal(link.query.autoplay, '1')
  assert.doesNotMatch(view.state.renderedHtml.value, /最近事件|事件摘要/)
  view.state.unavailableSnapshots.value.add('latest')
  assert.equal(view.state.snapshotEvent.value.id, 'older')
  view.state.unavailableSnapshots.value.add('older')
  assert.equal(view.state.snapshotEvent.value, undefined)
  view.dispose()
})
