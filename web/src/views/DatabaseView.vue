<template>
  <div class="database-view">
    <header class="top-bar">
      <div><h2>数据库与数据清理</h2><p class="muted">查看记录分布，按保留时间清理历史数据。</p></div>
      <button class="btn" :disabled="overviewLoading || cleaning" @click="refresh">{{ overviewLoading ? '刷新中…' : '刷新数据' }}</button>
    </header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>

    <template v-if="overview">
      <div class="metrics">
        <div class="card"><span class="muted">当前数据库</span><strong>{{ driverLabel }}</strong></div>
        <div class="card"><span class="muted">数据库占用</span><strong>{{ formatBytes(overview.size_bytes) }}</strong><small class="muted">{{ overview.size_kind === 'database' ? '数据库整体大小' : '数据库文件与索引' }}，不含媒体文件</small></div>
        <div class="card"><span class="muted">当前记录总数</span><strong>{{ formatCount(totalRows) }}</strong><small class="muted">{{ overview.tables.length }} 张业务表</small></div>
      </div>

      <section class="card explanation">
        <h3>数据为什么会增长？</h3>
        <p>分析器会持续写入原始检测结果，同一摄像头每秒可能产生多条记录；告警、通知投递记录、抓拍与录像索引也会逐步累积。图片和视频存放在媒体目录或对象存储中。</p>
        <p class="muted">自动清理使用设置中的 {{ overview.retain_days }} 天保留期。下方手动清理只删除数据库记录，不删除图片、视频或对象存储文件。删除告警媒体引用后，相关历史媒体将无法从页面访问。</p>
        <p class="muted">回收 RustFS / S3 或本地媒体空间：先清理下方“原始检测与已完成历史”，再前往 <RouterLink to="/storage">对象存储与媒体清理</RouterLink> 预览并删除已解除引用的过期文件。<RouterLink to="/playback">录像分段清理</RouterLink> 在录像回放页单独操作。</p>
        <ul v-if="overview.notes?.length" class="muted"><li v-for="note in overview.notes" :key="note">{{ note }}</li></ul>
        <details>
          <summary>切换 SQLite / PostgreSQL</summary>
          <p>在服务端环境配置中选择数据库，重启 BFF 和 media 后生效。两个服务需连接同一个数据库；切换后不会自动迁移旧数据。</p>
          <pre>SQLite：BFF_DB_DRIVER=sqlite / MEDIA_DB_DRIVER=sqlite
PostgreSQL：BFF_DB_DRIVER=postgres / MEDIA_DB_DRIVER=postgres
连接地址：BFF_DATABASE_URL / MEDIA_DATABASE_URL</pre>
          <p class="muted">连接地址和密码仅在服务端配置，不在浏览器中保存。</p>
        </details>
      </section>

      <section class="card">
        <h3>数据分布</h3>
        <div class="table-scroll" tabindex="0" aria-label="各数据表记录分布">
          <table class="distribution-table">
            <thead><tr><th>数据表 / 用途</th><th>记录数</th><th>最早记录</th><th>最新记录</th><th><span class="sr-only">操作</span></th></tr></thead>
            <tbody><tr v-for="table in overview.tables" :key="table.name">
              <td><strong>{{ table.label }}</strong><code>{{ table.name }}</code><small class="muted">{{ table.description }}</small></td>
              <td class="number-cell"><strong>{{ formatCount(table.row_count) }}</strong><div class="count-track"><span :style="{ width: `${table.row_count / largestTable * 100}%` }"></span></div></td>
              <td class="time-cell">{{ formatTime(table.oldest_at) }}</td><td class="time-cell">{{ formatTime(table.newest_at) }}</td>
              <td><button class="btn" :disabled="cleaning" @click="selectTable(table.name)">查看数据</button></td>
            </tr></tbody>
          </table>
        </div>
      </section>
    </template>
    <div v-else-if="overviewLoading" class="card muted">正在读取数据库统计…</div>

    <section v-if="overview" id="database-records" class="card records">
      <div class="top-bar">
        <div><h3>浏览数据</h3><p class="muted">只读查看，敏感字段由服务端隐藏。</p></div>
        <label class="table-selector">数据表 <select v-model="selectedTable" class="input" :disabled="cleaning"><option v-for="table in overview.tables" :key="table.name" :value="table.name">{{ table.label }} · {{ table.name }}</option></select></label>
      </div>
      <p v-if="tableError" class="error" role="alert">{{ tableError }} <button class="btn" @click="loadTable(page)">重试</button></p>
      <p v-if="tableLoading" class="muted" role="status">正在加载记录…</p>
      <template v-else-if="tableData">
        <p v-if="!tableData.rows.length" class="empty">此页暂无记录。</p>
        <div v-else class="table-scroll" tabindex="0" aria-label="数据库表记录">
          <table class="records-table"><thead><tr><th v-for="column in tableData.columns" :key="column">{{ column }}</th><th>详情</th></tr></thead>
            <tbody><tr v-for="(row, index) in tableData.rows" :key="index"><td v-for="column in tableData.columns" :key="column"><span class="cell-value">{{ formatCell(row[column]) }}</span></td><td><button class="btn" @click="detailRow = row">展开</button></td></tr></tbody>
          </table>
        </div>
        <div class="pagination"><span class="muted">共 {{ formatCount(tableData.total) }} 条 · 第 {{ tableData.page }} / {{ Math.max(1, Math.ceil(tableData.total / tableData.page_size)) }} 页 · 每页 {{ tableData.page_size }} 条</span><div class="button-row"><button class="btn" :disabled="page <= 1 || tableLoading || cleaning" @click="loadTable(page - 1)">上一页</button><button class="btn" :disabled="page * tableData.page_size >= tableData.total || tableLoading || cleaning" @click="loadTable(page + 1)">下一页</button></div></div>
      </template>
    </section>

    <section v-if="overview" class="card cleanup">
      <h3>清理历史数据</h3>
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
    </section>

    <div v-if="detailRow" class="modal-mask" @click.self="detailRow = null" @keydown.esc="detailRow = null">
      <section class="modal-card card" role="dialog" aria-modal="true" aria-label="记录详情"><div class="top-bar"><strong>记录详情 · {{ selectedTable }}</strong><button class="btn" @click="detailRow = null">关闭</button></div><pre>{{ JSON.stringify(detailRow, null, 2) }}</pre></section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type DatabaseCleanupPreview, type DatabaseCleanupScope, type DatabaseOverview, type DatabaseTablePage } from '../api/client'

const overview = ref<DatabaseOverview | null>(null)
const overviewLoading = ref(false)
const overviewError = ref('')
const selectedTable = ref('detection_events')
const page = ref(1)
const tableData = ref<DatabaseTablePage | null>(null)
const tableLoading = ref(false)
const tableError = ref('')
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
const signature = computed(() => `${cleanupScope.value}:${retainHours.value}`)
const validRetention = computed(() => Number.isInteger(retainHours.value) && retainHours.value >= 1 && retainHours.value <= 87600)
const totalRows = computed(() => overview.value?.tables.reduce((sum, table) => sum + table.row_count, 0) || 0)
const largestTable = computed(() => Math.max(1, ...(overview.value?.tables.map((table) => table.row_count) || [])))
const previewTotal = computed(() => Object.values(cleanupPreview.value?.counts || {}).reduce((sum, count) => sum + count, 0))
const driverLabel = computed(() => ['postgres', 'postgresql', 'pgsql'].includes(overview.value?.driver || '') ? 'PostgreSQL' : 'SQLite')

function formatCount(count: number) { return count.toLocaleString('zh-CN') }
function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes < 0) return '暂不可用'
  if (bytes < 1024) return `${bytes} B`
  const exponent = Math.min(4, Math.floor(Math.log(bytes) / Math.log(1024)))
  return `${(bytes / 1024 ** exponent).toFixed(1)} ${['B', 'KiB', 'MiB', 'GiB', 'TiB'][exponent]}`
}
function formatTime(ms: number | null) { return ms ? new Date(ms).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' : '—' }
function formatCell(value: unknown) { return value === null || value === undefined ? 'NULL' : typeof value === 'object' ? JSON.stringify(value) : String(value) }
function tableLabel(name: string) { return overview.value?.tables.find((table) => table.name === name)?.label || name }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }

async function loadOverview() {
  const sequence = ++overviewSequence
  overviewLoading.value = true
  overviewError.value = ''
  try {
    const data = await api.getDatabase()
    if (!active || sequence !== overviewSequence) return
    overview.value = data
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
    const data = await api.getDatabaseTable(table, nextPage, 25)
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
  document.getElementById('database-records')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}
async function refresh() {
  if (cleaning.value) return
  await loadOverview()
  if (active && overview.value) await loadTable(page.value)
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
    const data = await api.previewDatabaseCleanup({ scope: cleanupScope.value, retain_hours: retainHours.value })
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
      cleanupError.value = errorText(error, '清理失败，请重新预览后重试')
    }
  } finally {
    if (active) cleaning.value = false
  }
}

watch(signature, invalidatePreview, { flush: 'sync' })
watch(selectedTable, () => { void loadTable(1) }, { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; ++overviewSequence; ++tableSequence; ++previewSequence })
</script>

<style scoped>
.database-view { display: grid; gap: 20px; }
h2, h3, p { margin: 0; }
h3 { margin-bottom: 12px; font-size: 17px; }
p + p { margin-top: 10px; }
.muted { color: var(--muted); font-size: 13px; }
.top-bar, .pagination, .button-row { display: flex; justify-content: space-between; align-items: center; gap: 12px; flex-wrap: wrap; }
.top-bar h2 + p { margin-top: 6px; }
.top-bar h3 { margin-bottom: 4px; }
.metrics { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 16px; }
.metrics .card { display: flex; flex-direction: column; gap: 6px; }
.metrics strong { font-size: 27px; font-variant-numeric: tabular-nums; }
.metrics small { font-size: 12px; }
.explanation p { font-size: 13px; line-height: 1.8; }
details { border-top: 1px solid var(--border); margin-top: 14px; padding-top: 12px; }
summary { cursor: pointer; color: var(--accent); font-size: 13px; }
details p, details pre { margin-top: 10px; }
pre { overflow: auto; font-size: 12px; background: var(--bg); padding: 14px; border-radius: 8px; max-width: 100%; }
.table-scroll { overflow: auto; max-width: 100%; margin-top: 14px; }
table { border-collapse: collapse; width: 100%; font-size: 13px; text-align: left; }
th { color: var(--muted); font-weight: 500; background: var(--panel-alt); white-space: nowrap; }
th, td { padding: 12px; border-bottom: 1px solid var(--border); vertical-align: middle; }
.distribution-table td:first-child { min-width: 230px; }
.distribution-table code, .distribution-table small { display: block; }
.distribution-table code { color: var(--accent); font-size: 11px; margin: 3px 0; }
.number-cell { min-width: 100px; font-variant-numeric: tabular-nums; }
.time-cell { min-width: 165px; font-size: 12px; color: var(--muted); }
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
.error { color: #fca5a5; font-size: 13px; margin-top: 10px; }
.success { color: #86efac; font-size: 13px; margin-top: 10px; }
.btn:disabled { opacity: .5; cursor: default; }
.modal-mask { position: fixed; inset: 0; display: grid; place-items: center; background: rgba(0,0,0,.7); z-index: 100; padding: 20px; }
.modal-card { width: min(850px, 100%); max-height: 85dvh; overflow: auto; }
.modal-card pre { white-space: pre-wrap; overflow-wrap: anywhere; }
.sr-only { position: absolute; width: 1px; height: 1px; padding: 0; overflow: hidden; clip: rect(0,0,0,0); white-space: nowrap; border: 0; }
@media (max-width: 700px) { .metrics { grid-template-columns: minmax(0, 1fr); gap: 10px; } .metrics .card { padding: 14px; } .metrics strong { font-size: 23px; } .table-selector { width: 100%; } .table-selector select { width: 100%; } .modal-mask { padding: 12px; } }
</style>
