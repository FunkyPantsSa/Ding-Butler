<template>
  <div class="report-wrap">
    <div class="card" :aria-busy="loading">
      <div class="top-bar">
        <h2 style="margin:0">看护日报</h2>
        <div class="row">
          <input type="date" v-model="dateStr" class="input" aria-label="报告日期" @change="load" />
          <button class="btn btn-primary" :disabled="loading" @click="load">{{ loading ? '生成中…' : '生成 / 刷新' }}</button>
        </div>
      </div>

      <p v-if="loading" class="muted" role="status">正在生成 {{ dateStr }} 的看护日报…</p>
      <p v-if="loadError" class="report-error" role="alert">{{ loadError }} 请检查日期后点击「生成 / 刷新」重试。</p>

      <div v-if="report" class="stats-row">
        <div class="stat-box">
          <div class="muted">业务告警数</div>
          <div class="stat-num">{{ report.total_events }}</div>
        </div>
        <div class="stat-box">
          <div class="muted">事件类型数</div>
          <div class="stat-num">{{ Object.keys(report.by_type || {}).length }}</div>
        </div>
        <div class="stat-box">
          <div class="muted">报告日期</div>
          <div class="stat-num" style="font-size:20px">{{ report.date }}</div>
        </div>
      </div>

      <div v-if="report?.routine_insights?.length" class="insights-box">
        <strong>作息基线观察</strong>
        <ul>
          <li v-for="(item, idx) in report.routine_insights" :key="idx">{{ item }}</li>
        </ul>
      </div>

      <div v-show="report" class="charts-grid">
        <div class="chart-card">
          <h4>24 小时活跃度</h4>
          <div ref="barRef" class="chart-el"></div>
        </div>
        <div class="chart-card">
          <h4>告警快照</h4>
          <RouterLink v-if="snapshotEvent" :key="snapshotEvent.id" :to="playbackLink(snapshotEvent)" class="snapshot-link">
            <img :src="snapshotEvent.snapshot_url" alt="" @error="unavailableSnapshots.add(snapshotEvent.id)" />
            <span class="snapshot-caption">
              <span>{{ formatEventTime(snapshotEvent.occurred_at) }} · {{ snapshotEvent.rule_name || snapshotEvent.summary || snapshotEvent.event_type }}</span>
              <span class="play-label">播放录像</span>
            </span>
          </RouterLink>
          <div v-else class="snapshot-empty muted">当日暂无可用的告警快照</div>
        </div>
      </div>

      <div v-if="report" class="md-box" v-html="renderedHtml"></div>

      <section v-if="recentEvents" class="recent-events" aria-labelledby="report-recent-events">
        <h4 id="report-recent-events">最近事件</h4>
        <p v-if="!recentEvents.length" class="muted">当日暂无告警事件</p>
        <ul v-else class="event-list">
          <li v-for="event in recentEvents" :key="event.id">
            <RouterLink :to="playbackLink(event)" class="event-link">
              <time :datetime="new Date(event.occurred_at).toISOString()">{{ formatEventTime(event.occurred_at) }}</time>
              <span class="event-detail">
                <strong>{{ event.rule_name || event.event_type }}</strong>
                <span v-if="event.summary" class="muted">{{ event.summary }}</span>
              </span>
              <span class="muted">{{ severityLabels[event.severity] }}</span>
              <span class="play-label">播放录像</span>
            </RouterLink>
          </li>
        </ul>
      </section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import * as echarts from 'echarts'
import { api, type DailyReport, type RecentReportEvent } from '../api/client'

const now = new Date()
const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
const dateStr = ref(today)
const report = ref<DailyReport | null>(null)
const loading = ref(false)
const loadError = ref('')
const unavailableSnapshots = ref(new Set<string>())
let loadSequence = 0
let loadController: AbortController | undefined
let disposed = false
const barRef = ref<HTMLElement | null>(null)
let barChart: echarts.ECharts | undefined
let chartObserver: ResizeObserver | undefined
let mounted = false

const recentEvents = computed(() => report.value?.recent_events)
const snapshotEvent = computed(() => recentEvents.value?.find(event => event.snapshot_url && !unavailableSnapshots.value.has(event.id)))
const severityLabels = { low: '低风险', medium: '中风险', high: '高风险' }

function formatEventTime(ms: number) {
  return new Date(ms).toLocaleTimeString('zh-CN', { hour12: false })
}

function playbackLink(event: RecentReportEvent) {
  return {
    name: 'playback',
    query: { stream_id: event.stream_id, event_id: event.id, time: String(event.occurred_at), autoplay: '1' },
  }
}

const renderedHtml = computed(() => {
  let md = report.value?.markdown || ''
  if (recentEvents.value) md = md.split('\n## 最近事件\n', 1)[0]
  const esc = md.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
  return esc
    .split('\n')
    .map((line) => {
      if (line.startsWith('# ')) return `<h3 style="margin:0 0 8px 0">${line.slice(2)}</h3>`
      if (line.startsWith('## ')) return `<h4 style="margin:12px 0 6px 0;color:#7dd3fc">${line.slice(3)}</h4>`
      const fmt = line
        .replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>')
        .replace(/`(.+?)`/g, '<code style="background:#1e293b;padding:1px 5px;border-radius:4px">$1</code>')
      if (line.startsWith('- ')) return `<div style="padding-left:10px;line-height:1.7">• ${fmt.slice(2)}</div>`
      return fmt ? `<div style="line-height:1.7">${fmt}</div>` : '<div style="height:6px"></div>'
    })
    .join('')
})

async function load() {
  if (disposed) return
  const sequence = ++loadSequence
  loadController?.abort()
  loadController = undefined
  loading.value = false
  loadError.value = ''
  report.value = null
  unavailableSnapshots.value.clear()
  barChart?.clear()

  const date = dateStr.value
  const parsed = new Date(`${date}T00:00:00`)
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date) || !Number.isFinite(parsed.getTime())
    || parsed.getFullYear() !== Number(date.slice(0, 4))
    || parsed.getMonth() + 1 !== Number(date.slice(5, 7))
    || parsed.getDate() !== Number(date.slice(8, 10))) {
    loadError.value = '请选择有效的报告日期。'
    return
  }
  const controller = new AbortController()
  loadController = controller
  loading.value = true
  const current = () => !disposed && sequence === loadSequence && !controller.signal.aborted
  try {
    const result = await api.getDailyReport(date, controller.signal)
    if (!current()) return
    report.value = result
    await nextTick()
    if (current() && mounted) renderActivityChart()
  } catch (error) {
    if (current()) loadError.value = (error as Error)?.message || '生成日报失败。'
  } finally {
    if (current()) {
      loading.value = false
      loadController = undefined
    }
  }
}

function renderActivityChart() {
  if (!report.value || !barRef.value) return
  barChart ??= echarts.init(barRef.value)
  barChart.setOption({
    backgroundColor: 'transparent',
    grid: { left: 56, right: 18, top: 18, bottom: 28 },
    tooltip: { trigger: 'axis' },
    xAxis: { type: 'category', data: Array.from({ length: 24 }, (_, i) => `${i}:00`), axisLabel: { color: '#94a3b8' } },
    yAxis: { type: 'value', axisLabel: { color: '#94a3b8' }, splitLine: { lineStyle: { color: '#1e293b' } } },
    series: [{ type: 'bar', data: report.value.hourly_active || [], itemStyle: { color: '#38bdf8' } }],
  })
}

onMounted(() => {
  mounted = true
  chartObserver = new ResizeObserver(() => barChart?.resize())
  if (barRef.value) chartObserver.observe(barRef.value)
  return load()
})

onUnmounted(() => {
  disposed = true
  mounted = false
  loadSequence++
  loadController?.abort()
  loading.value = false
  chartObserver?.disconnect()
  barChart?.dispose()
})
</script>

<style scoped>
.report-wrap, .report-wrap > *, .top-bar > *, .row > * { min-width: 0; }
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px; flex-wrap: wrap; gap: 12px; }
.row { display: flex; gap: 8px; flex-wrap: wrap; }
.input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
.stats-row { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; margin-bottom: 16px; }
.stat-box { background: var(--panel-alt); padding: 14px; border-radius: 10px; border: 1px solid var(--border); min-width: 0; }
.stat-num { font-size: 26px; font-weight: 700; margin-top: 4px; color: var(--accent); overflow-wrap: anywhere; }
.insights-box { background: rgba(56,189,248,.08); border: 1px solid var(--border); border-radius: 10px; padding: 12px 16px; margin-bottom: 16px; font-size: 13px; }
.insights-box ul { margin: 6px 0 0 18px; padding: 0; }
.charts-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 340px), 1fr)); gap: 16px; margin-bottom: 16px; }
.chart-card { background: var(--panel-alt); border-radius: 10px; padding: 12px; border: 1px solid var(--border); min-width: 0; }
.chart-card h4 { margin: 4px 0 12px; font-size: 15px; overflow-wrap: anywhere; }
.chart-el { height: 240px; width: 100%; min-width: 0; }
.snapshot-link, .snapshot-empty { min-height: 240px; border: 1px solid var(--border); border-radius: 8px; background: var(--bg); }
.snapshot-link { display: flex; flex-direction: column; overflow: hidden; color: inherit; text-decoration: none; }
.snapshot-link img { display: block; width: 100%; height: 196px; object-fit: contain; }
.snapshot-caption { display: flex; align-items: center; justify-content: space-between; gap: 12px; min-height: 42px; padding: 8px 12px; border-top: 1px solid var(--border); font-size: 13px; overflow-wrap: anywhere; }
.snapshot-empty { display: grid; place-items: center; padding: 12px; text-align: center; }
.md-box {
  background: #020617; border: 1px solid var(--border); border-radius: 10px;
  padding: 16px; white-space: pre-wrap; overflow-wrap: anywhere; font-family: ui-monospace, monospace; font-size: 13px;
}
.recent-events { margin-top: 16px; padding: 14px 16px; border: 1px solid var(--border); border-radius: 10px; background: var(--panel-alt); }
.recent-events h4 { margin: 0 0 10px; font-size: 15px; }
.event-list { list-style: none; margin: 0; padding: 0; }
.event-list li + li { border-top: 1px solid var(--border); }
.event-link { display: grid; grid-template-columns: auto minmax(0, 1fr) auto auto; align-items: center; gap: 6px 14px; min-height: 48px; padding: 8px; border-radius: 6px; color: inherit; text-decoration: none; }
.event-link:hover, .snapshot-link:hover .snapshot-caption { background: rgba(56,189,248,.08); }
.event-link:focus-visible, .snapshot-link:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.event-link time { color: var(--accent); font-size: 13px; font-variant-numeric: tabular-nums; }
.event-detail { display: flex; flex-direction: column; gap: 2px; overflow-wrap: anywhere; font-size: 14px; }
.play-label { color: var(--accent); font-size: 13px; white-space: nowrap; }
.muted { color: var(--muted); font-size: 13px; }
.report-error { color: var(--danger, #f87171); overflow-wrap: anywhere; }
@media (max-width: 600px) {
  .top-bar { align-items: flex-start; }
  .top-bar h2 { font-size: 20px; }
  .top-bar .row { width: 100%; }
  .top-bar .input { flex: 1 1 140px; }
  .stats-row { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
  .stat-box { padding: 12px; }
  .stat-box:last-child { grid-column: 1 / -1; }
  .insights-box, .md-box { padding: 12px; }
  .chart-card { padding: 10px 8px; }
  .recent-events { padding: 12px; }
  .event-link { grid-template-columns: auto minmax(0, 1fr) auto; gap: 4px 8px; }
  .event-link .play-label { grid-column: 2 / -1; justify-self: end; }
}
</style>
