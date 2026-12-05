<template>
  <div class="report-wrap">
    <div class="card">
      <div class="top-bar">
        <h2 style="margin:0">看护日报</h2>
        <div class="row">
          <input type="date" v-model="dateStr" class="input" @change="load" />
          <button class="btn btn-primary" @click="load">生成 / 刷新</button>
        </div>
      </div>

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

      <div class="charts-grid">
        <div class="chart-card">
          <h4>24 小时活跃度</h4>
          <div ref="barRef" class="chart-el"></div>
        </div>
        <div class="chart-card">
          <h4>空间活动热力图 (12×8)</h4>
          <div ref="heatRef" class="chart-el"></div>
        </div>
      </div>

      <div v-if="report" class="md-box" v-html="renderedHtml"></div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import * as echarts from 'echarts'
import { api } from '../api/client'

const now = new Date()
const today = `${now.getFullYear()}-${String(now.getMonth() + 1).padStart(2, '0')}-${String(now.getDate()).padStart(2, '0')}`
const dateStr = ref(today)
const report = ref<any>(null)
const barRef = ref<HTMLElement | null>(null)
const heatRef = ref<HTMLElement | null>(null)
let barChart: echarts.ECharts | undefined
let heatChart: echarts.ECharts | undefined
let chartObserver: ResizeObserver | undefined
let mounted = false

const renderedHtml = computed(() => {
  const md: string = report.value?.markdown || ''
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
  report.value = await api.getDailyReport(dateStr.value)
  await nextTick()
  if (mounted) renderCharts()
}

function renderCharts() {
  if (!report.value) return
  if (barRef.value) {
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
  if (heatRef.value) {
    heatChart ??= echarts.init(heatRef.value)
    const mat: number[][] = report.value.heatmap || []
    const pts: [number, number, number][] = []
    let maxV = 1
    mat.forEach((row, y) => {
      row.forEach((v, x) => {
        pts.push([x, 7 - y, v])
        if (v > maxV) maxV = v
      })
    })
    heatChart.setOption({
      backgroundColor: 'transparent',
      grid: { left: 34, right: 18, top: 14, bottom: 58 },
      tooltip: {},
      xAxis: { type: 'category', data: Array.from({ length: 12 }, (_, i) => i), axisLabel: { color: '#94a3b8' } },
      yAxis: { type: 'category', data: Array.from({ length: 8 }, (_, i) => i), axisLabel: { color: '#94a3b8' } },
      visualMap: {
        min: 0,
        max: maxV,
        calculable: true,
        orient: 'horizontal',
        left: 'center',
        bottom: 0,
        itemWidth: 12,
        itemHeight: 120,
        textStyle: { color: '#cbd5e1' },
      },
      series: [{ type: 'heatmap', data: pts }],
    })
  }
}

function resizeCharts() {
  barChart?.resize()
  heatChart?.resize()
}

onMounted(() => {
  mounted = true
  chartObserver = new ResizeObserver(resizeCharts)
  if (barRef.value) chartObserver.observe(barRef.value)
  if (heatRef.value) chartObserver.observe(heatRef.value)
  load()
})

onUnmounted(() => {
  mounted = false
  chartObserver?.disconnect()
  barChart?.dispose()
  heatChart?.dispose()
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
.md-box {
  background: #020617; border: 1px solid var(--border); border-radius: 10px;
  padding: 16px; white-space: pre-wrap; overflow-wrap: anywhere; font-family: ui-monospace, monospace; font-size: 13px;
}
.muted { color: var(--muted); font-size: 13px; }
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
}
</style>
