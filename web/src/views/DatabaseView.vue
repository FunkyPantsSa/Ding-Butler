<template>
  <div class="database-view admin-dashboard">
    <header class="card admin-hero">
      <div>
        <h2>数据库</h2>
        <p class="muted"><template v-if="overview">{{ driverLabel }} · </template>数据库状态、表占用与记录浏览</p>
      </div>
      <div class="admin-refresh">
        <time v-if="loadedAt" :datetime="new Date(loadedAt).toISOString()">上次更新 {{ formatTime(loadedAt) }}</time>
        <button class="btn" :disabled="overviewLoading || tableLoading || cleaning" @click="refresh">{{ overviewLoading || tableLoading ? '刷新中…' : '刷新数据' }}</button>
      </div>
    </header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>

    <template v-if="overview">
      <dl class="admin-metrics" aria-label="数据库概览">
        <div><dt>数据库大小</dt><dd>{{ formatBytes(overview.size_bytes) }}</dd><small>{{ overview.size_kind === 'database' ? '当前库的全部数据与索引' : 'SQLite 已分配空间' }}</small></div>
        <div><dt>业务记录</dt><dd>{{ formatCount(totalRows) }}</dd><small>{{ overview.tables.length }} 张可浏览表</small></div>
        <div v-if="isPostgres"><dt>当前库连接数</dt><dd>{{ overview.postgres ? formatCount(overview.postgres.connections) : '—' }}</dd><small>含空闲连接</small></div>
        <div v-else><dt>可复用页空间</dt><dd>{{ overview.sqlite ? formatBytes(overview.sqlite.free_bytes) : '—' }}</dd><small>SQLite 空闲页</small></div>
        <div><dt>原始检测保留期</dt><dd>{{ formatCount(overview.retain_days) }} 天</dd><small>数据库自动清理</small></div>
      </dl>

      <section class="card">
        <div class="top-bar">
          <div><h3>业务表分布</h3><p class="muted">{{ isPostgres ? '占用包含表数据与索引，死元组为 PostgreSQL 估计值。' : '按业务表查看记录数量与时间范围。' }}</p></div>
          <div class="admin-table-tools">
            <label>筛选表<input v-model="tableSearch" class="input" type="search" placeholder="表名或用途" /></label>
            <label>排序<select v-model="tableSort" class="input"><option value="rows">记录数</option><option v-if="isPostgres" value="size">占用</option><option value="recent">最新记录</option></select></label>
          </div>
        </div>
        <div class="table-scroll" tabindex="0" aria-label="各数据表记录分布">
          <table class="distribution-table">
            <thead><tr><th>数据表 / 用途</th><th>记录数</th><th v-if="isPostgres">总占用</th><th v-if="isPostgres">表数据 / 索引</th><th v-if="isPostgres">死元组估计值</th><th>记录时间范围（北京时间）</th><th aria-label="操作"></th></tr></thead>
            <tbody><tr v-for="table in visibleTables" :key="table.name">
              <td><strong>{{ table.label }}</strong><code>{{ table.name }}</code><small class="muted">{{ table.description }}</small><small v-if="table.oldest_at !== null" class="muted compact-table-range">{{ formatTime(table.oldest_at, false) }} 至 {{ formatTime(table.newest_at, false) }}</small></td>
              <td class="number-cell"><strong>{{ formatCount(table.row_count) }}</strong><div class="count-track"><span :style="{ width: `${table.row_count / largestTable * 100}%` }"></span></div></td>
              <td v-if="isPostgres" class="number-cell">{{ table.storage ? formatBytes(table.storage.total_bytes) : '—' }}</td>
              <td v-if="isPostgres" class="number-cell">{{ table.storage ? `${formatBytes(table.storage.table_bytes)} / ${formatBytes(table.storage.index_bytes)}` : '—' }}</td>
              <td v-if="isPostgres" class="number-cell">{{ table.storage ? formatCount(table.storage.dead_rows_estimate) : '—' }}<small v-if="table.storage?.last_autovacuum_at" class="muted">自动 VACUUM {{ formatTime(table.storage.last_autovacuum_at, false) }}</small></td>
              <td class="time-cell"><template v-if="table.oldest_at !== null"><span>{{ formatTime(table.oldest_at, false) }}</span><small>至 {{ formatTime(table.newest_at, false) }}</small></template><span v-else>—</span></td>
              <td><button class="btn" :disabled="cleaning" @click="selectTable(table.name)">查看数据</button></td>
            </tr></tbody>
          </table>
        </div>
        <p v-if="!visibleTables.length" class="empty">没有匹配的数据表。</p>
      </section>
      <section v-if="isPostgres || overview.sqlite" class="card" aria-labelledby="database-runtime">
        <div class="top-bar"><div><h3 id="database-runtime">{{ isPostgres ? 'PostgreSQL 运行指标' : 'SQLite 页统计' }}</h3><p v-if="overview.postgres" class="muted">累计指标以 PostgreSQL 统计为准<span v-if="overview.postgres.stats_reset_at"> · 重置于 {{ formatTime(overview.postgres.stats_reset_at) }}</span></p></div></div>
        <dl v-if="overview.postgres" class="admin-facts">
          <div><dt>服务版本</dt><dd>{{ overview.postgres.version }}</dd></div>
          <div><dt>缓冲命中率</dt><dd>{{ blockHitRate }}</dd></div>
          <div><dt>缓冲命中 / 读取块</dt><dd>{{ formatCount(overview.postgres.blocks_hit) }} / {{ formatCount(overview.postgres.blocks_read) }}</dd></div>
          <div><dt>提交 / 回滚</dt><dd>{{ formatCount(overview.postgres.committed) }} / {{ formatCount(overview.postgres.rolled_back) }}</dd></div>
          <div><dt>临时文件累计写入</dt><dd>{{ formatBytes(overview.postgres.temp_bytes) }}</dd></div>
          <div><dt>死锁次数</dt><dd>{{ formatCount(overview.postgres.deadlocks) }}</dd></div>
        </dl>
        <dl v-else-if="overview.sqlite" class="admin-facts">
          <div><dt>页面大小</dt><dd>{{ formatBytes(overview.sqlite.page_size) }}</dd></div>
          <div><dt>已分配页面</dt><dd>{{ formatCount(overview.sqlite.page_count) }}</dd></div>
          <div><dt>可复用页空间</dt><dd>{{ formatBytes(overview.sqlite.free_bytes) }}</dd></div>
        </dl>
        <p v-else class="muted">当前连接未返回运行指标。</p>
      </section>

    </template>
    <div v-else-if="overviewLoading" class="card muted">正在读取数据库统计…</div>

    <section v-if="overview" id="database-records" class="card records">
      <div class="top-bar">
        <div><h3>浏览数据</h3><p class="muted">敏感字段由服务端隐藏。</p></div>
        <label class="table-selector">数据表 <select v-model="selectedTable" class="input" :disabled="cleaning"><option v-for="table in overview.tables" :key="table.name" :value="table.name">{{ table.label }} · {{ table.name }}</option></select></label>
      </div>
      <p v-if="tableError" class="error" role="alert">{{ tableError }} <button class="btn" @click="loadTable(page)">重试</button></p>
      <template v-if="selectedTable === 'rule_match_failures'">
        <p v-if="ruleRetryError" class="error" role="alert">{{ ruleRetryError }}</p>
        <p v-if="ruleRetryMessage" class="success" role="status">{{ ruleRetryMessage }}</p>
      </template>
      <p v-if="tableLoading" class="muted" role="status">正在加载记录…</p>
      <template v-else-if="tableData">
        <p v-if="!tableData.rows.length" class="empty">此页暂无记录。</p>
        <div v-else class="table-scroll" tabindex="0" aria-label="数据库表记录">
          <table class="records-table"><thead><tr><th v-for="column in tableData.columns" :key="column">{{ column }}</th><th>详情</th></tr></thead>
            <tbody><tr v-for="(row, index) in tableData.rows" :key="index"><td v-for="column in tableData.columns" :key="column"><span class="cell-value">{{ formatRecordCell(row, column) }}</span></td><td><button class="btn" @click="detailRow = row">展开</button><button v-if="selectedTable === 'rule_match_failures'" class="btn" :disabled="!!retryingRuleMatch" @click="retryRuleMatch(String(row.match_id))">重试交付</button></td></tr></tbody>
          </table>
        </div>
        <div class="pagination"><span class="muted">共 {{ formatCount(tableData.total) }} 条 · 第 {{ tableData.page }} / {{ Math.max(1, Math.ceil(tableData.total / tableData.page_size)) }} 页 · 每页 {{ tableData.page_size }} 条</span><div class="button-row"><button class="btn" :disabled="page <= 1 || tableLoading || cleaning" @click="loadTable(page - 1)">上一页</button><button class="btn" :disabled="page * tableData.page_size >= tableData.total || tableLoading || cleaning" @click="loadTable(page + 1)">下一页</button></div></div>
      </template>
    </section>

    <details v-if="overview" id="database-cleanup" class="card cleanup">
      <summary class="admin-summary-trigger">清理历史数据</summary>
      <p class="muted">先预览影响范围，再确认删除。摄像头配置、区域标定、预置位和系统设置会保留。</p>
      <p class="muted">保留小时按当前时间向前计算；最小支持 1 小时。只匹配所选范围、截止时间之前且允许清理的记录。</p>
      <fieldset :disabled="cleaning"><legend>选择清理范围</legend>
        <label class="scope-option"><input v-model="cleanupScope" type="radio" value="detections" /><span><strong>仅原始检测记录</strong><small class="muted">清理过期的逐帧检测数据；保留告警事件。旧录像的检测叠加信息会减少。</small></span></label>
        <label class="scope-option"><input v-model="cleanupScope" type="radio" value="history" /><span><strong>原始检测与已完成历史</strong><small class="muted">同时清理已确认或标记误报的旧告警及关联记录、旧已发送通知和已过期临时媒体引用。未处理告警、通知待发送或失败、待生成片段的事件会保留。</small></span></label>
        <div class="retention-row"><label for="retain-hours">保留最近</label><input id="retain-hours" v-model.number="retainHours" type="number" min="1" max="87600" step="1" class="input hours-input" /><span>小时的数据</span><button class="btn" :disabled="!validRetention || previewLoading" @click="previewCleanup">{{ previewLoading ? '计算中…' : '预览清理范围' }}</button></div>
      </fieldset>
      <p v-if="!validRetention" class="error">保留小时须为 1–87600 的整数。</p>
      <p v-if="cleanupError" class="error" role="alert">{{ cleanupError }}</p>
      <p v-if="cleanupMessage" class="success" role="status">{{ cleanupMessage }}</p>
      <p v-if="cleanupMessage" class="muted">下一步：<RouterLink to="/storage">预览回收未引用的本地 / RustFS 媒体</RouterLink>。对象文件仍需单独确认，已引用的文件会保留。</p>
      <div v-if="cleanupPreview" class="preview-box">
        <strong>预计删除 {{ formatCount(previewTotal) }} 条记录</strong><p class="muted">仅处理 {{ formatTime(cleanupPreview.before_ms) }} 之前的数据。预览有效期为 15 分钟；执行时会再次检查记录状态。</p>
        <p v-if="previewTotal === 0" class="muted">此范围没有可清理的过期记录；最近 {{ cleanupPreview.retain_hours }} 小时内的数据及受保护记录会保留。此数量不包含录像分段或 RustFS / S3 对象文件。</p>
        <dl class="cleanup-counts"><template v-for="(count, table) in cleanupPreview.counts" :key="table"><dt>{{ tableLabel(String(table)) }}</dt><dd>{{ formatCount(count) }} 条</dd></template></dl>
        <label class="confirm-label"><input v-model="confirmed" type="checkbox" :disabled="cleaning" /><span>我已确认清理范围，了解删除无法撤销；媒体文件需另行管理。</span></label>
        <button class="btn btn-danger" :disabled="!confirmed || cleaning || previewTotal === 0" @click="executeCleanup">{{ cleaning ? '正在清理…' : '确认删除上述历史记录' }}</button>
      </div>
    </details>

    <div v-if="detailRow" class="modal-mask" v-escape-dismiss="() => { detailRow = null }" @click.self="detailRow = null">
      <section class="modal-card card" role="dialog" aria-modal="true" aria-label="记录详情"><div class="top-bar"><strong>记录详情 · {{ selectedTable }}</strong><button class="btn" @click="detailRow = null">关闭</button></div><dl class="admin-facts"><div v-for="(value, name) in detailRow" :key="name"><dt><code>{{ name }}</code></dt><dd>{{ formatCell(value) }}</dd></div></dl></section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type DatabaseCleanupPreview, type DatabaseCleanupScope, type DatabaseOverview, type DatabaseTablePage } from '../api/client'
import { formatBytes as formatByteCount } from '../utils/format'

const overview = ref<DatabaseOverview | null>(null)
const overviewLoading = ref(false)
const overviewError = ref('')
const loadedAt = ref(0)
const tableSearch = ref('')
const tableSort = ref<'rows' | 'size' | 'recent'>('rows')
const selectedTable = ref('detection_events')
const page = ref(1)
const tableData = ref<DatabaseTablePage | null>(null)
const tableLoading = ref(false)
const tableError = ref('')
const retryingRuleMatch = ref('')
const ruleRetryError = ref('')
const ruleRetryMessage = ref('')
const detailRow = ref<Record<string, unknown> | null>(null)
const cleanupScope = ref<DatabaseCleanupScope>('detections')
const retainHours = ref(168)
const cleanupPreview = ref<DatabaseCleanupPreview | null>(null)
const confirmed = ref(false)
const previewLoading = ref(false)
const cleaning = ref(false)
const cleanupError = ref('')
const cleanupMessage = ref('')
let active = true
let overviewSequence = 0
let tableSequence = 0
let previewSequence = 0
let initializedRetention = false
const pageRead = new AbortController()
const signature = computed(() => `${cleanupScope.value}:${retainHours.value}`)
const validRetention = computed(() => Number.isInteger(retainHours.value) && retainHours.value >= 1 && retainHours.value <= 87600)
const totalRows = computed(() => overview.value?.tables.reduce((sum, table) => sum + table.row_count, 0) || 0)
const largestTable = computed(() => Math.max(1, ...(overview.value?.tables.map((table) => table.row_count) || [])))
const previewTotal = computed(() => Object.values(cleanupPreview.value?.counts || {}).reduce((sum, count) => sum + count, 0))
const isPostgres = computed(() => ['postgres', 'postgresql', 'pgsql'].includes(overview.value?.driver || ''))
const driverLabel = computed(() => isPostgres.value ? 'PostgreSQL' : 'SQLite')
const visibleTables = computed(() => {
  const query = tableSearch.value.trim().toLocaleLowerCase()
  const matches = (overview.value?.tables || []).filter(table => [table.name, table.label, table.description].some(value => value.toLocaleLowerCase().includes(query)))
  const metric = (table: DatabaseOverview['tables'][number]) => {
    if (tableSort.value === 'size') return table.storage?.total_bytes ?? -1
    if (tableSort.value === 'recent') return table.newest_at ?? -1
    return table.row_count
  }
  return matches.sort((a, b) => metric(b) - metric(a))
})
const blockHitRate = computed(() => {
  const stats = overview.value?.postgres
  if (!stats || stats.blocks_hit + stats.blocks_read === 0) return '—'
  return `${(stats.blocks_hit / (stats.blocks_hit + stats.blocks_read) * 100).toFixed(1)}%`
})

function formatCount(count: number) { return count.toLocaleString('zh-CN') }
function formatBytes(value: number) { return formatByteCount(value, '暂不可用') }
function formatTime(ms: number | null, showZone = true) { return ms ? new Date(ms).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + (showZone ? '（北京时间）' : '') : '—' }
function formatCell(value: unknown) { return value === null || value === undefined ? 'NULL' : typeof value === 'object' ? JSON.stringify(value) : String(value) }
function formatRecordCell(row: Record<string, unknown>, column: string) {
  if (selectedTable.value === 'rule_match_failures') {
    if (column === 'reason') return row.reason === 'invalid_candidate' ? '告警数据无效，已隔离' : '交付失败，等待重试'
    if (column === 'updated_at' || column === 'next_attempt_at' || column === 'failed_at') return formatTime(Number(row[column]))
  }
  return formatCell(row[column])
}
async function retryRuleMatch(id: string) {
  if (retryingRuleMatch.value) return
  retryingRuleMatch.value = id
  ruleRetryError.value = ''
  ruleRetryMessage.value = ''
  try {
    await api.retryRuleMatch(id)
    if (!active) return
    ruleRetryMessage.value = '已安排重试，后台将重新尝试交付。'
    if (selectedTable.value === 'rule_match_failures') await loadTable(1)
  } catch (error) {
    if (active) ruleRetryError.value = errorText(error, '重试告警交付失败')
  } finally {
    retryingRuleMatch.value = ''
  }
}
function tableLabel(name: string) { return overview.value?.tables.find((table) => table.name === name)?.label || name }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }

async function loadOverview() {
  const sequence = ++overviewSequence
  overviewLoading.value = true
  overviewError.value = ''
  try {
    const data = await api.getDatabase(pageRead.signal)
    if (!active || sequence !== overviewSequence) return
    overview.value = data
    loadedAt.value = Date.now()
    if (!initializedRetention) {
      retainHours.value = data.retain_days * 24
      initializedRetention = true
    }
    if (!data.tables.some((table) => table.name === selectedTable.value)) selectedTable.value = data.tables[0]?.name || ''
  } catch (error) {
    if (active && sequence === overviewSequence) overviewError.value = errorText(error, '数据库统计加载失败')
  } finally {
    if (active && sequence === overviewSequence) overviewLoading.value = false
  }
}

async function loadTable(nextPage = 1) {
  const sequence = ++tableSequence
  const table = selectedTable.value
  page.value = nextPage
  tableData.value = null
  detailRow.value = null
  tableError.value = ''
  tableLoading.value = !!table
  if (!table) return
  try {
    const data = await api.getDatabaseTable(table, nextPage, 25, pageRead.signal)
    if (!active || sequence !== tableSequence || selectedTable.value !== table) return
    tableData.value = data
    page.value = data.page
  } catch (error) {
    if (active && sequence === tableSequence) tableError.value = errorText(error, '记录加载失败')
  } finally {
    if (active && sequence === tableSequence) tableLoading.value = false
  }
}
function selectTable(table: string) {
  if (cleaning.value) return
  if (selectedTable.value === table) void loadTable(1)
  else selectedTable.value = table
  document.getElementById('database-records')?.scrollIntoView({ block: 'start' })
}
async function refresh() {
  if (!active || cleaning.value || overviewLoading.value) return
  const selection = selectedTable.value
  await loadOverview()
  if (active && overview.value && selection === selectedTable.value) await loadTable(page.value)
}

function invalidatePreview() {
  ++previewSequence
  cleanupPreview.value = null
  confirmed.value = false
  previewLoading.value = false
  cleanupError.value = ''
  cleanupMessage.value = ''
}
async function previewCleanup() {
  if (cleaning.value || !validRetention.value) return
  invalidatePreview()
  const sequence = ++previewSequence
  const currentSignature = signature.value
  previewLoading.value = true
  try {
    const data = await api.previewDatabaseCleanup({ scope: cleanupScope.value, retain_hours: retainHours.value }, pageRead.signal)
    if (!active || sequence !== previewSequence || currentSignature !== signature.value) return
    cleanupPreview.value = data
  } catch (error) {
    if (active && sequence === previewSequence) cleanupError.value = errorText(error, '清理预览失败')
  } finally {
    if (active && sequence === previewSequence) previewLoading.value = false
  }
}
async function executeCleanup() {
  const preview = cleanupPreview.value
  if (!preview || !confirmed.value || cleaning.value || !validRetention.value || preview.scope !== cleanupScope.value || preview.retain_hours !== retainHours.value || previewTotal.value === 0) return
  cleaning.value = true
  cleanupError.value = ''
  cleanupMessage.value = ''
  try {
    const result = await api.cleanupDatabase({ scope: preview.scope, retain_hours: preview.retain_hours, before_ms: preview.before_ms, confirm: true })
    if (!active) return
    const deleted = Object.values(result.deleted).reduce((sum, count) => sum + count, 0)
    cleanupPreview.value = null
    confirmed.value = false
    await loadOverview()
    if (active) await loadTable(1)
    if (active) cleanupMessage.value = `清理完成，已删除 ${formatCount(deleted)} 条数据库记录。媒体文件未删除。`
  } catch (error) {
    if (active) {
      cleanupPreview.value = null
      confirmed.value = false
      cleanupError.value = errorText(error, '清理结果待核对，请刷新记录并重新预览；不要重复提交原请求')
    }
  } finally {
    if (active) cleaning.value = false
  }
}

watch(signature, invalidatePreview, { flush: 'sync' })
watch(selectedTable, () => { void loadTable(1) }, { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; pageRead.abort() })
</script>

<style scoped src="../styles/admin-dashboard.css"></style>
<style scoped>
.database-view { --admin-accent: var(--accent); }
h2, h3, p { margin: 0; }
h3 { margin-bottom: 12px; font-size: 17px; }
p + p { margin-top: 10px; }
.muted { color: var(--muted); font-size: 13px; }
.top-bar, .pagination, .button-row { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
.top-bar h2 + p { margin-top: 6px; }
.top-bar h3 { margin-bottom: 4px; }
.table-scroll { overflow: auto; min-width: 0; max-width: 100%; margin-top: 14px; border: 1px solid var(--border); border-radius: 9px; }
table { border-collapse: collapse; width: 100%; font-size: 13px; text-align: left; }
th { color: var(--muted); font-weight: 500; background: var(--panel-alt); white-space: nowrap; }
th, td { padding: 12px; border-bottom: 1px solid var(--border); vertical-align: middle; }
.distribution-table td:first-child { min-width: 230px; }
.distribution-table code, .distribution-table small { display: block; }
.distribution-table code { color: var(--accent); font-size: 11px; margin: 3px 0; }
.distribution-table .btn { white-space: nowrap; }
.number-cell { min-width: 100px; font-variant-numeric: tabular-nums; }
.time-cell { min-width: 151px; font-size: 12px; color: var(--muted); }
.count-track { margin-top: 5px; background: var(--panel-alt); height: 4px; border-radius: 4px; overflow: hidden; }
.count-track span { display: block; height: 100%; background: var(--accent); }
.table-selector { display: flex; align-items: center; gap: 8px; color: var(--muted); font-size: 13px; flex-wrap: wrap; }
.input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px 10px; }
.records-table td { white-space: nowrap; }
.records-table .btn { white-space: nowrap; overflow-wrap: normal; }
.records-table td:last-child { min-width: 80px; }
.cell-value { display: block; max-width: 220px; overflow: hidden; text-overflow: ellipsis; }
.pagination { margin-top: 14px; }
.button-row { gap: 8px; }
.empty { padding: 25px 0; text-align: center; color: var(--muted); }
fieldset { margin: 18px 0 0; padding: 0; border: 0; min-width: 0; }
legend { font-size: 13px; color: var(--muted); margin-bottom: 10px; }
.scope-option { display: flex; align-items: flex-start; gap: 10px; padding: 10px 0; font-size: 14px; cursor: pointer; }
.scope-option small { display: block; margin-top: 4px; }
input[type='checkbox'], input[type='radio'] { accent-color: var(--accent); margin: 4px 0 0; flex-shrink: 0; width: 16px; height: 16px; }
.retention-row { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; margin-top: 14px; font-size: 14px; }
.hours-input { width: 110px; }
.preview-box { padding: 16px; border: 1px solid #92400e; background: rgba(245,158,11,.05); margin-top: 16px; border-radius: 10px; }
.preview-box p { margin-top: 8px; }
.cleanup-counts { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 6px 16px; max-width: 540px; font-size: 13px; }
.cleanup-counts dd { margin: 0; text-align: right; font-variant-numeric: tabular-nums; }
.confirm-label { display: flex; align-items: flex-start; gap: 10px; font-size: 13px; margin: 16px 0; cursor: pointer; }
.error { color: var(--danger); font-size: 13px; margin-top: 10px; }
.success { color: var(--ok); font-size: 13px; margin-top: 10px; }
.btn:disabled { opacity: .5; cursor: default; }
.modal-mask { position: fixed; inset: 0; display: grid; place-items: center; background: var(--modal-overlay); z-index: 100; padding: 20px; }
.modal-card { width: min(850px, 100%); max-height: 85dvh; overflow: auto; }
@media (max-width: 700px) { .table-selector { width: 100%; } .table-selector select { width: 100%; } .modal-mask { padding: 12px; } }
.distribution-table .compact-table-range { display: none; }
@container management-panel (max-width: 640px) {
  .database-view .table-scroll table { min-width: 0; width: 100%; table-layout: fixed; }
  .distribution-table :is(th, td):nth-child(n+3):not(:last-child),
  .records-table :is(th, td):nth-child(n+2):not(:last-child) { display: none; }
  .distribution-table :is(th, td):nth-child(2) { width: 58px; }
  .distribution-table :is(th, td):last-child { width: 84px; }
  .records-table :is(th, td):last-child { width: 95px; }
  .database-view .table-scroll :is(th, td) { min-width: 0; white-space: normal; overflow-wrap: anywhere; padding-inline: 7px; }
  .database-view .table-scroll .btn { white-space: normal; padding-inline: 6px; }
  .distribution-table .compact-table-range { display: block; }
}

</style>
