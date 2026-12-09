<template>
  <div class="report-wrap">
    <div class="card" :aria-busy="loading">
      <div class="top-bar">
        <h1 class="page-title">看护日报</h1>
        <div class="row">
          <input type="date" v-model="dateStr" class="input" aria-label="报告日期" @change="load" />
          <button class="btn btn-primary" :disabled="loading" @click="load">{{ loading ? '生成中…' : '生成 / 刷新' }}</button>
        </div>
      </div>

      <p v-if="loading" class="muted" role="status">正在生成 {{ dateStr }} 的看护日报…</p>
      <p v-if="loadError" class="report-error" role="alert">{{ loadError }} 请检查日期后点击「生成 / 刷新」重试。</p>

      <div v-if="report" class="stats-row">
        <div class="stat-box">
          <div class="muted">原始检测记录</div>
          <div class="stat-num">{{ report.detection_count ?? report.hourly_active.reduce((sum, value) => sum + value, 0) }}</div>
        </div>
        <div class="stat-box">
          <div class="muted">业务告警数</div>
          <div class="stat-num">{{ report.total_events }}</div>
        </div>
        <div class="stat-box">
          <div class="muted">事件类型数</div>
          <div class="stat-num">{{ Object.keys(report.by_type || {}).length }}</div>
        </div>
      </div>

      <div v-if="report?.routine_insights?.length" class="insights-box">
        <h2>检测记录趋势</h2>
        <ul>
          <li v-for="(item, idx) in report.routine_insights" :key="idx">{{ item }}</li>
        </ul>
      </div>

      <section v-if="recentEvents" class="recent-events" aria-labelledby="report-recent-events">
        <h2 id="report-recent-events">最近事件（最多 10 条）</h2>
        <p v-if="!recentEvents.length" class="muted">当日暂无告警事件</p>
        <ul v-else class="event-list">
          <li v-for="event in recentEvents" :key="event.id">
            <RouterLink :to="eventLink(event.id)" class="event-link">
              <time :datetime="new Date(event.occurred_at).toISOString()">{{ formatEventTime(event.occurred_at) }}</time>
              <span class="event-detail">
                <strong>{{ event.rule_name || eventTypeName(event.event_type) }}</strong>
                <span v-if="event.summary && event.summary.trim() !== (event.rule_name || eventTypeName(event.event_type)).trim()" class="muted">{{ event.summary }}</span>
              </span>
              <span class="muted">{{ severityName(event.severity) }}</span>
              <span class="play-label">查看详情</span>
            </RouterLink>
          </li>
        </ul>
      </section>

      <div v-show="report" class="charts-grid">
        <div class="chart-card">
          <h2>按小时统计</h2>
          <select v-model="hourlyMetric" class="input" aria-label="每小时统计口径" @change="renderActivityChart">
            <option v-if="report?.hourly_alerts" value="alerts">规则告警</option>
            <option value="detections">原始检测记录</option>
          </select>
          <p class="muted">{{ hourlyMetric === 'alerts' && report?.hourly_alerts
            ? '每柱是本小时由规则生成的告警数。按服务端时区汇总全部摄像头。'
            : '每柱是本小时保存的检测记录数。同一人、宠物或声音可能连续产生多条记录。' }}</p>
          <div ref="barRef" class="chart-el"></div>
        </div>
        <div v-if="snapshotEvent" class="chart-card">
          <h2>告警快照</h2>
          <RouterLink :key="snapshotEvent.id" :to="eventLink(snapshotEvent.id)" class="snapshot-link">
            <img :src="snapshotEvent.snapshot_url" alt="" @error="unavailableSnapshots.add(snapshotEvent.id)" />
            <span class="snapshot-caption">
              <span>{{ formatEventTime(snapshotEvent.occurred_at) }} · {{ snapshotEvent.rule_name || snapshotEvent.summary || eventTypeName(snapshotEvent.event_type) }}</span>
              <span class="play-label">查看详情</span>
            </span>
          </RouterLink>
          <RouterLink :to="playbackLink(snapshotEvent)" class="btn snapshot-play">播放录像</RouterLink>
        </div>
      </div>

      <section v-if="report?.event_breakdown" class="recent-events" aria-labelledby="report-breakdown">
        <h2 id="report-breakdown">告警明细统计</h2>
        <p class="muted">汇总所选日期内全部规则告警，按事件类型、触发规则和风险级别分组。</p>
        <table v-if="report.event_breakdown.length" class="report-table">
          <thead><tr><th scope="col">事件类型</th><th scope="col">触发规则</th><th scope="col">风险</th><th scope="col">次数</th></tr></thead>
          <tbody>
            <tr v-for="row in report.event_breakdown" :key="JSON.stringify([row.event_type, row.rule_name, row.severity])">
              <td>{{ eventTypeName(row.event_type) }}</td><td>{{ row.rule_name || '—' }}</td>
              <td>{{ severityName(row.severity) }}</td><td>{{ row.count }}</td>
            </tr>
          </tbody>
        </table>
        <p v-else class="muted">当日暂无告警事件</p>
      </section>
      <div v-else-if="report" class="md-box" v-html="renderedHtml"></div>


    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { eventLink } from '../router/navigation'
import { effectiveTheme } from '../theme'
import { init, use, type EChartsType } from 'echarts/core'
import { BarChart } from 'echarts/charts'
import { GridComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { api, type DailyReport, type RecentReportEvent } from '../api/client'
import { eventTypeName, severityName } from '../utils/eventLabels'

use([BarChart, GridComponent, TooltipComponent, CanvasRenderer])

const now = new Date()
const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
const dateStr = ref(today)
const report = ref<DailyReport | null>(null)
const loading = ref(false)
const loadError = ref('')
const hourlyMetric = ref<'alerts' | 'detections'>('alerts')
const unavailableSnapshots = ref(new Set<string>())
let loadSequence = 0
let loadController: AbortController | undefined
let disposed = false
const barRef = ref<HTMLElement | null>(null)
let barChart: EChartsType | undefined
let chartObserver: ResizeObserver | undefined
let mounted = false

const recentEvents = computed(() => report.value?.recent_events)
const snapshotEvent = computed(() => recentEvents.value?.find(event => event.snapshot_url && !unavailableSnapshots.value.has(event.id)))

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
      if (line.startsWith('# ')) return `<h2 class="report-text-title">${line.slice(2)}</h2>`
      if (line.startsWith('## ')) return `<h3 class="report-text-section">${line.slice(3)}</h3>`
      const fmt = line
        .replace(/\*\*(.+?)\*\*/g, '<strong>$1</strong>')
        .replace(/`(.+?)`/g, '<code style="background:var(--panel-alt);padding:1px 5px;border-radius:4px">$1</code>')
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
    if (!result.hourly_alerts) hourlyMetric.value = 'detections'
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
  barChart ??= init(barRef.value)
  const palette = getComputedStyle(barRef.value)
  const color = (name: string) => palette.getPropertyValue(name).trim()
  const alerts = hourlyMetric.value === 'alerts' && report.value.hourly_alerts
  barChart.setOption({
    backgroundColor: 'transparent',
    grid: { left: 56, right: 18, top: 18, bottom: 28 },
    tooltip: { trigger: 'axis', backgroundColor: color('--panel'), borderColor: color('--border'), textStyle: { color: color('--text') } },
    xAxis: { type: 'category', data: Array.from({ length: 24 }, (_, i) => `${String(i).padStart(2, '0')}:00`), axisLabel: { color: color('--muted') } },
    yAxis: { type: 'value', minInterval: 1, axisLabel: { color: color('--muted') }, splitLine: { lineStyle: { color: color('--border') } } },
    series: [{ name: alerts ? '告警数' : '检测记录数', type: 'bar', data: alerts || report.value.hourly_active || [], itemStyle: { color: color('--accent') } }],
  })
}

watch(effectiveTheme, renderActivityChart, { flush: 'post' })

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
.stats-row { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(135px, 100%), 1fr)); gap: 12px; margin-bottom: 16px; }
.report-table { width: 100%; border-collapse: collapse; text-align: left; font-size: 14px; }
.report-table th, .report-table td { padding: 8px 5px; border-bottom: 1px solid var(--border); overflow-wrap: anywhere; }
.stat-box { background: var(--panel-alt); padding: 14px; border-radius: 10px; border: 1px solid var(--border); min-width: 0; }
.stat-num { font-size: 26px; font-weight: 700; margin-top: 4px; color: var(--accent); overflow-wrap: anywhere; }
.insights-box { background: color-mix(in srgb, var(--accent) 8%, transparent); border: 1px solid var(--border); border-radius: 10px; padding: 12px 16px; margin-bottom: 16px; font-size: 13px; }
.insights-box h2 { margin: 0; font-size: 15px; }
.insights-box ul { margin: 6px 0 0 18px; padding: 0; }
.charts-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 340px), 1fr)); gap: 16px; margin-top: 16px; align-items: start; }
.chart-card { background: var(--panel-alt); border-radius: 10px; padding: 12px; border: 1px solid var(--border); min-width: 0; }
.chart-card h2 { margin: 4px 0 12px; font-size: 15px; }
.chart-el { height: 240px; width: 100%; min-width: 0; }
.snapshot-link { border: 1px solid var(--border); border-radius: 8px; background: var(--bg); }
.snapshot-link { display: flex; flex-direction: column; overflow: hidden; color: inherit; text-decoration: none; }
.snapshot-link img { display: block; width: 100%; height: 196px; object-fit: contain; }
.snapshot-caption { display: flex; align-items: center; justify-content: space-between; gap: 12px; min-height: 42px; padding: 8px 12px; border-top: 1px solid var(--border); font-size: 13px; overflow-wrap: anywhere; }
.snapshot-play { display: inline-flex; align-items: center; margin-top: 8px; }
.md-box {
  background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px;
  padding: 16px; margin-top: 16px; white-space: pre-wrap; overflow-wrap: anywhere; font-size: 14px; line-height: 1.75;
}
.md-box :deep(.report-text-title) { margin: 0 0 8px; font-size: 17px; }
.md-box :deep(.report-text-section) { margin: 12px 0 6px; color: var(--accent); font-size: 14px; }
.recent-events { margin-top: 16px; padding: 14px 16px; border: 1px solid var(--border); border-radius: 10px; background: var(--panel-alt); }
.recent-events h2 { margin: 0 0 10px; font-size: 15px; }
.event-list { list-style: none; margin: 0; padding: 0; }
.event-list li + li { border-top: 1px solid var(--border); }
.event-link { display: grid; grid-template-columns: auto minmax(0, 1fr) auto auto; align-items: center; gap: 6px 14px; min-height: 48px; padding: 8px; border-radius: 6px; color: inherit; text-decoration: none; }
.event-link:hover, .snapshot-link:hover .snapshot-caption { background: color-mix(in srgb, var(--accent) 8%, transparent); }
.event-link:focus-visible, .snapshot-link:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.event-link time { color: var(--accent); font-size: 13px; font-variant-numeric: tabular-nums; }
.event-detail { display: flex; flex-direction: column; gap: 2px; overflow-wrap: anywhere; font-size: 14px; }
.play-label { color: var(--accent); font-size: 13px; white-space: nowrap; }
.muted { color: var(--muted); font-size: 13px; }
.report-error { color: var(--danger); overflow-wrap: anywhere; }
@media (max-width: 600px) {
  .top-bar { align-items: flex-start; }
  .top-bar .row { width: 100%; }
  .top-bar .input { flex: 1 1 140px; }
  .stats-row { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
  .stat-box { padding: 12px; }

  .insights-box, .md-box { padding: 12px; }
  .chart-card { padding: 10px 8px; }
  .recent-events { padding: 12px; }
  .event-link { grid-template-columns: auto minmax(0, 1fr) auto; gap: 4px 8px; }
  .event-link .play-label { grid-column: 2 / -1; justify-self: end; }
}
</style>
