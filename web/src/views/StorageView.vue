<template>
  <div class="management-view admin-dashboard storage-dashboard">
    <header class="card admin-hero">
      <div>
        <h2>对象存储</h2>
        <p class="muted"><template v-if="overview">{{ overview.driver === 's3' ? 'RustFS / S3' : '本地存储' }} · </template>项目媒体用量、文件目录与清理状态</p>
      </div>
      <div class="admin-refresh">
        <time v-if="loadedAt" :datetime="new Date(loadedAt).toISOString()">上次更新 {{ formatTime(loadedAt) }}</time>
        <button class="btn" :disabled="loading || objectsLoading || cleaning" @click="refresh">{{ loading || objectsLoading ? '刷新中…' : '刷新数据' }}</button>
      </div>
    </header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>
    <dl v-if="overview" class="admin-metrics" aria-label="媒体存储概览">
      <div><dt>{{ overview.driver === 's3' ? '项目所在桶' : '存储模式' }}</dt><dd>{{ overview.driver === 's3' ? overview.bucket || '—' : '本地媒体' }}</dd><small>{{ overview.driver === 's3' ? `前缀 ${overview.prefix || '桶根目录'}` : '媒体服务配置的目录' }}</small></div>
      <div><dt>{{ scanLimited ? '已扫描对象' : '项目对象' }}</dt><dd>{{ formatCount(overview.objects_count) }}</dd><small>{{ scanLimited ? '部分扫描 · 数量为下限' : '当前配置的项目范围' }}</small></div>
      <div><dt>{{ scanLimited ? '已扫描对象占用' : '项目对象占用' }}</dt><dd>{{ formatBytes(overview.size_bytes) }}</dd><small>当前可见媒体文件</small></div>
      <div><dt>受保护对象</dt><dd>{{ formatCount(overview.protected_count) }}</dd><small>已确认引用 {{ formatCount(overview.referenced_count) }} 个</small></div>
    </dl>
    <div v-else-if="loading" class="card muted">正在读取媒体存储状态…</div>
    <section class="card" aria-labelledby="storage-browser">
      <div class="top-bar"><div><h3 id="storage-browser">媒体目录</h3><p class="muted">文件夹占用包含下级文件。选择文件可查看完整对象键与保护原因。</p></div><button class="btn" :disabled="objectsLoading || cleaning" @click="loadObjects(cursor, cursorHistory)">刷新当前目录</button></div>
      <nav class="breadcrumbs" aria-label="媒体目录"><button class="path-button" :disabled="!directory || objectsLoading || cleaning" @click="openDirectory('')">媒体根目录</button><template v-for="crumb in breadcrumbs" :key="crumb.key"><span aria-hidden="true">/</span><button class="path-button" :disabled="crumb.key === directory || objectsLoading || cleaning" @click="openDirectory(crumb.key)">{{ crumb.name }}</button></template></nav>
      <button v-if="directory" class="btn parent-directory" :disabled="objectsLoading || cleaning" @click="openDirectory(parentDirectory)">返回上一级</button>
      <p v-if="objectsError" class="error" role="alert">{{ objectsError }} <button class="btn" :disabled="cleaning" @click="loadObjects(cursor, cursorHistory)">重试</button></p>
      <p v-if="objectsLoading" class="muted" role="status">正在读取当前目录与文件夹大小…</p>
      <template v-else-if="objectPage">
        <p v-if="!entryCount" class="empty">当前目录为空。</p>
        <div v-if="objectKinds.length > 1" class="admin-table-tools object-filters"><label>本页文件用途<select v-model="kindFilter" class="input" @change="selectedObject = null"><option value="">全部用途</option><option v-for="kind in objectKinds" :key="kind" :value="kind">{{ kindLabel(kind) }}</option></select></label></div>
        <div v-if="entryCount" class="table-scroll object-table" tabindex="0" aria-label="媒体存储文件夹与文件列表"><table><thead><tr><th>名称</th><th>用途</th><th>大小</th><th>最后修改时间</th><th>清理说明</th></tr></thead><tbody>
          <tr v-for="folder in objectPage.directories" :key="folder.key" class="folder-row"><td class="key-cell"><button class="folder-button" :disabled="objectsLoading || cleaning" @click="openDirectory(folder.key)"><span aria-hidden="true">📁</span><span>{{ folder.name }}</span><span aria-hidden="true">›</span></button></td><td class="nowrap">文件夹</td><td class="nowrap">{{ folder.size_partial ? (folder.objects_count > 0 ? '至少 ' + formatBytes(folder.size_bytes) : '统计未完成') : formatBytes(folder.size_bytes) }}<small class="muted protection-reason">{{ folderSizeDetail(folder) }}</small></td><td class="nowrap">{{ formatTime(folder.last_modified) }}</td><td class="muted">进入文件夹查看各文件的清理条件</td></tr>
          <tr v-for="item in visibleObjects" :key="item.key"><td class="key-cell"><button class="folder-button" type="button" :aria-pressed="selectedObject?.key === item.key" @click="selectedObject = item"><span aria-hidden="true">📄</span><code>{{ fileName(item.key) }}</code></button></td><td class="nowrap">{{ kindLabel(item.kind) }}</td><td class="nowrap">{{ formatBytes(item.size_bytes) }}</td><td class="nowrap">{{ formatTime(item.last_modified) }}</td><td><span :class="['badge', item.protected || item.referenced ? 'badge-neutral' : 'badge-low']">{{ cleanupLabel(item) }}</span><small v-if="item.protection_reason" class="muted protection-reason">{{ protectionLabel(item.protection_reason) }}</small></td></tr>
        </tbody></table></div>
        <div v-if="selectedObject" class="admin-detail">
          <div class="top-bar"><div><h4 class="detail-title">对象详情</h4><code>{{ selectedObject.key }}</code></div><button class="btn" type="button" @click="selectedObject = null">关闭</button></div>
          <dl class="admin-facts"><div><dt>文件大小</dt><dd>{{ formatCount(selectedObject.size_bytes) }} B</dd></div><div><dt>用途</dt><dd>{{ kindLabel(selectedObject.kind) }}</dd></div><div><dt>最后修改</dt><dd>{{ formatTime(selectedObject.last_modified) }}</dd></div><div><dt>清理条件</dt><dd>{{ selectedObject.protection_reason ? protectionLabel(selectedObject.protection_reason) : cleanupLabel(selectedObject) }}</dd></div></dl>
        </div>
        <p v-if="objectPage.partial" class="warning">{{ objectPageWarning }}</p>
        <div class="pagination"><span class="muted">第 {{ cursorHistory.length + 1 }} 页 · {{ objectPage.directories.length }} 个文件夹 · {{ visibleObjects.length }}<template v-if="kindFilter"> / {{ objectPage.objects.length }}</template> 个文件</span><div class="button-row"><button class="btn" :disabled="!cursorHistory.length || objectsLoading || cleaning" @click="previousPage">上一页</button><button class="btn" :disabled="!objectPage.next_cursor || objectsLoading || cleaning" @click="nextPage">下一页</button></div></div>
      </template>
    </section>
    <section v-if="overview" class="card" aria-labelledby="storage-usage">
      <div class="top-bar"><div><h3 id="storage-usage">按用途查看用量</h3><p class="muted">统计口径为项目范围内的当前对象。{{ overview.driver === 's3' ? '桶的历史版本和集群容量由存储服务统计。' : '' }}</p></div><span v-if="scanLimited" class="badge badge-medium">部分扫描</span></div>
      <p v-if="overview.unverified_count" class="warning">{{ formatCount(overview.unverified_count) }} 个对象的引用暂未核验，已计入受保护。</p>
      <div v-if="overview.kinds?.length" class="table-scroll usage-table" tabindex="0" aria-label="对象用途与占用">
        <table><thead><tr><th>用途</th><th>对象数</th><th>占用</th><th>占本次统计</th><th>受保护 / 已引用</th><th>最近修改</th></tr></thead>
          <tbody><tr v-for="item in overview.kinds" :key="item.kind">
            <th scope="row">{{ kindLabel(item.kind) }}</th><td>{{ formatCount(item.objects_count) }}</td><td class="nowrap">{{ formatBytes(item.size_bytes) }}</td>
            <td class="usage-cell">{{ usageShare(item.size_bytes).toFixed(1) }}%<div class="admin-data-bar" aria-hidden="true"><span :style="{ width: `${usageShare(item.size_bytes)}%` }"></span></div></td>
            <td>{{ formatCount(item.protected_count) }} / {{ formatCount(item.referenced_count) }}</td><td>{{ formatTime(item.newest_at) }}</td>
          </tr></tbody>
        </table>
      </div>
      <p v-else class="empty">{{ overview.objects_count ? '媒体服务尚未返回用途明细。' : '本次扫描未发现项目媒体。' }}</p>
    </section>
    <details class="card admin-drawer" @toggle="recordingsOpen = ($event.currentTarget as HTMLDetailsElement).open">
      <summary class="admin-summary-trigger">录像归档与清理任务</summary>
      <RecordingManagementPanel v-if="recordingsOpen" manual-refresh @changed="refresh" />
    </details>
    <details id="media-cleanup" class="card admin-drawer">
      <summary class="admin-summary-trigger">清理过期媒体</summary><p class="muted">预览范围覆盖全部项目媒体目录。仍被引用的文件、标定底图和连续录像分别由其管理流程处理。要清理旧告警的媒体，请先在 <RouterLink to="/database">数据库管理</RouterLink> 清理“原始检测与已完成历史”。</p>
      <p v-if="overview?.driver === 's3'" class="warning">版本化桶只删除本次确认的对象版本，较旧版本可能重新出现。</p>
      <fieldset :disabled="cleaning"><legend>选择保留期</legend><div class="filters"><label for="storage-retain-days">保留最近<input id="storage-retain-days" v-model.number="retainDays" class="input days-input" type="number" min="1" max="3650" step="1" />天</label><button class="btn" :disabled="!canCleanup || !validRetention || previewLoading" @click="previewCleanup()">{{ previewLoading ? '预览中…' : '从头预览媒体清理' }}</button><button v-if="nextScanCursor" class="btn" :disabled="!canCleanup || !validRetention || previewLoading || !!cleanupPreview?.candidates_count" @click="continueScan">继续扫描下一批</button></div></fieldset>
      <p v-if="nextScanCursor && cleanupPreview?.candidates_count" class="muted">请先清理当前候选，再继续扫描；“从头预览”会替换当前预览。</p>
      <p v-if="!validRetention" class="error">保留天数须为 1–3650 的整数。</p>
      <p v-if="cleanupError" class="error" role="alert">{{ cleanupError }}</p><p v-if="cleanupMessage" :class="cleanupIncomplete ? 'warning' : 'success'" role="status">{{ cleanupMessage }}</p>
      <div v-if="cleanupPreview" class="preview-box"><strong>预计删除 {{ formatCount(cleanupPreview.candidates_count) }} 个对象 · {{ formatBytes(cleanupPreview.size_bytes) }}</strong><p class="muted">仅处理 {{ formatTime(cleanupPreview.cutoff) }} 之前修改的未引用媒体。预览有效至 {{ formatTime(cleanupPreview.expires_at) }}，仅限本次使用；执行前会重新核对文件和引用状态。</p><p class="muted">扫描 {{ formatCount(cleanupPreview.scanned_count) }} 个对象，受保护 {{ formatCount(cleanupPreview.protected_count) }} 个，已引用 {{ formatCount(cleanupPreview.referenced_count) }} 个。</p><p v-if="cleanupPreview.partial" class="warning">本次只预览部分扫描范围，执行后可再次预览分批清理。</p><ul class="preview-keys"><li v-for="item in cleanupPreview.objects" :key="item.key">{{ item.key }} · {{ formatBytes(item.size_bytes) }}</li></ul><p v-if="cleanupPreview.objects.length < cleanupPreview.candidates_count" class="muted">仅展示前 {{ cleanupPreview.objects.length }} 个候选；确认后将处理本次预览的全部 {{ formatCount(cleanupPreview.candidates_count) }} 个候选。</p><label class="confirm-label"><input v-model="confirmed" type="checkbox" :disabled="cleaning" /><span>我已确认上述媒体不再需要，了解实体文件删除后无法通过页面恢复。</span></label><button class="btn btn-danger" :disabled="!confirmed || !cleanupPreview.candidates_count || cleaning || !validRetention || !canCleanup" @click="executeCleanup">{{ cleaning ? '清理中…' : '确认删除上述媒体' }}</button></div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type StorageCleanupPreview, type StorageObject, type StorageObjectPage, type StorageOverview } from '../api/client'
import RecordingManagementPanel from '../components/RecordingManagementPanel.vue'
import { formatBytes as formatByteCount } from '../utils/format'

const overview = ref<StorageOverview | null>(null)
const loadedAt = ref(0)
const scanLimited = computed(() => overview.value?.scan_limited ?? overview.value?.partial ?? false)
const recordingsOpen = ref(false)
const selectedObject = ref<StorageObject | null>(null)
const kindFilter = ref('')
const objectPage = ref<StorageObjectPage | null>(null)
const objectKinds = computed(() => [...new Set(objectPage.value?.objects.map(item => item.kind))])
const visibleObjects = computed(() => (objectPage.value?.objects || []).filter(item => !kindFilter.value || item.kind === kindFilter.value))
const loading = ref(false), overviewError = ref('')
const objectsLoading = ref(false), objectsError = ref('')
const cursor = ref(''), cursorHistory = ref<string[]>([])
const directory = ref('')
const breadcrumbs = computed(() => directory.value.split('/').filter(Boolean).map((name, index, parts) => ({ name, key: parts.slice(0, index + 1).join('/') + '/' })))
const parentDirectory = computed(() => breadcrumbs.value[breadcrumbs.value.length - 2]?.key || '')
const entryCount = computed(() => (objectPage.value?.directories.length || 0) + (objectPage.value?.objects.length || 0))
const hasPartialSizes = computed(() => objectPage.value?.directories.some(folder => folder.size_partial))
const hasSizeErrors = computed(() => objectPage.value?.directories.some(folder => folder.size_error))
const hasReferenceCheckErrors = computed(() => objectPage.value?.objects.some(item => item.protection_reason === 'reference_check_unavailable'))
const objectPageWarning = computed(() => {
  const page = objectPage.value
  if (!page?.partial) return ''
  const messages = []
  if (page.next_cursor) messages.push('当前目录还有内容，可翻到下一页继续查看。')
  if (hasSizeErrors.value) messages.push('部分文件夹读取失败，常见原因是存储连接或权限问题；已显示已统计数据，请检查媒体服务日志和存储配置后刷新。')
  else if (hasPartialSizes.value) messages.push('文件夹大小正在分批统计，刷新当前目录可继续；完成前显示的是下限。')
  if (hasReferenceCheckErrors.value) messages.push('部分文件的引用核验未完成，这些文件已按受保护处理；请检查共享数据库连接后刷新。')
  return messages.join(' ')
})
const retainDays = ref(30), confirmed = ref(false), previewLoading = ref(false), cleaning = ref(false)
const cleanupPreview = ref<StorageCleanupPreview | null>(null)
const scanCursor = ref(''), nextScanCursor = ref('')
const cleanupError = ref(''), cleanupMessage = ref(''), cleanupIncomplete = ref(false)
let active = true, overviewSequence = 0, objectSequence = 0, previewSequence = 0
const pageRead = new AbortController()
const validRetention = computed(() => Number.isInteger(retainDays.value) && retainDays.value >= 1 && retainDays.value <= 3650)
const canCleanup = computed(() => !!overview.value?.cleanup_supported && !overviewError.value)
function formatCount(value: number) { return Number.isFinite(value) ? value.toLocaleString('zh-CN') : '—' }
function formatBytes(value: number) { return formatByteCount(value, '暂不可用') }
function formatTime(value: number) { return value ? new Date(value).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' : '—' }
function folderSizeDetail(folder: StorageObjectPage['directories'][number]) { if (folder.size_error) return '读取失败，检查存储连接或权限'; if (folder.size_partial) return `已统计 ${formatCount(folder.objects_count)} 个文件，大小未完整`; return `共 ${formatCount(folder.objects_count)} 个文件` }
function fileName(key: string) { return key.slice(key.lastIndexOf('/') + 1) || key }
function kindLabel(kind: string) { return ({ snapshot: '抓拍', event: '事件图片', clip: '事件视频', basemap: '标定底图', segment: '本地连续录像', recording: '云端连续录像', unknown: '未识别用途' } as Record<string, string>)[kind] || kind }
function usageShare(bytes: number) { return overview.value?.size_bytes ? bytes / overview.value.size_bytes * 100 : 0 }
function cleanupLabel(item: StorageObject) { return item.referenced ? '仍被引用 · 保留' : ['recording_ring', 'recording_archive'].includes(item.protection_reason) ? '由录像管理清理' : item.protected ? '本次清理保留' : '按保留期清理' }
function protectionLabel(reason: string) { return ({ calibration_basemap: '标定底图，保留', recording_ring: '环形录像 / 本地缓存，请使用录像管理预览和清理', recording_archive: '连续录像归档，请使用录像管理预览和清理', database_reference: '数据库仍在引用，保留', reference_check_unavailable: '暂时无法核验引用，已保留；请检查媒体服务与共享数据库', unknown_object: '未识别用途：路径或命名未匹配规则，本次保留；不代表缺少数据库记录' } as Record<string, string>)[reason] || reason }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }
async function loadOverview() {
  const sequence = ++overviewSequence
  loading.value = true; overviewError.value = ''
  try { const data = await api.getStorage(pageRead.signal); if (active && sequence === overviewSequence) { overview.value = data; loadedAt.value = Date.now() } }
  catch (error) { if (active && sequence === overviewSequence) overviewError.value = errorText(error, '媒体存储状态加载失败') }
  finally { if (active && sequence === overviewSequence) loading.value = false }
}
async function loadObjects(nextCursor = '', history: string[] = []) {
  const sequence = ++objectSequence
  const requestedDirectory = directory.value
  objectsLoading.value = true; objectsError.value = ''; objectPage.value = null
  selectedObject.value = null; kindFilter.value = ''
  cursor.value = nextCursor; cursorHistory.value = [...history]
  try {
    const data = await api.getStorageObjects(nextCursor, 50, requestedDirectory, pageRead.signal)
    if (active && sequence === objectSequence) {
      if (data.directory !== requestedDirectory || !Array.isArray(data.directories) || !Array.isArray(data.objects)) throw new Error('媒体服务未返回当前目录列表，请更新媒体服务后重试')
      objectPage.value = data
    }
  }
  catch (error) { if (active && sequence === objectSequence) objectsError.value = errorText(error, '媒体对象加载失败') }
  finally { if (active && sequence === objectSequence) objectsLoading.value = false }
}
function openDirectory(key: string) { if (objectsLoading.value || cleaning.value) return; directory.value = key; return loadObjects('', []) }
function nextPage() { if (objectPage.value?.next_cursor && !objectsLoading.value && !cleaning.value) return loadObjects(objectPage.value.next_cursor, [...cursorHistory.value, cursor.value]) }
function previousPage() { if (!cursorHistory.value.length || objectsLoading.value || cleaning.value) return; const history = [...cursorHistory.value]; const previous = history.pop()!; return loadObjects(previous, history) }
function invalidatePreview(resetScan = true) { ++previewSequence; cleanupPreview.value = null; confirmed.value = false; previewLoading.value = false; cleanupError.value = ''; cleanupMessage.value = ''; cleanupIncomplete.value = false; if (resetScan) { scanCursor.value = ''; nextScanCursor.value = '' } }
async function refresh() { if (!active || cleaning.value || loading.value || objectsLoading.value) return; invalidatePreview(); await Promise.all([loadOverview(), loadObjects(cursor.value, cursorHistory.value)]) }
async function previewCleanup(batchCursor = '') {
  if (!validRetention.value || cleaning.value || !canCleanup.value) return
  invalidatePreview(false); scanCursor.value = batchCursor; nextScanCursor.value = ''; const sequence = ++previewSequence, days = retainDays.value; previewLoading.value = true
  try { const data = await api.previewStorageCleanup({ retain_days: days, cursor: batchCursor }, pageRead.signal); if (active && sequence === previewSequence && days === retainDays.value) { cleanupPreview.value = data; nextScanCursor.value = data.next_cursor || '' } }
  catch (error) { if (active && sequence === previewSequence) cleanupError.value = errorText(error, '媒体清理预览失败') }
  finally { if (active && sequence === previewSequence) previewLoading.value = false }
}
function continueScan() { if (nextScanCursor.value && !previewLoading.value && !cleaning.value && !cleanupPreview.value?.candidates_count) return previewCleanup(nextScanCursor.value) }
async function executeCleanup() {
  const preview = cleanupPreview.value
  if (!preview || !confirmed.value || cleaning.value || !validRetention.value || preview.retain_days !== retainDays.value || !preview.candidates_count || !canCleanup.value) return
  if (!Number.isFinite(preview.expires_at) || Date.now() >= preview.expires_at) { invalidatePreview(); cleanupError.value = '预览已过期，请重新预览。'; return }
  cleaning.value = true; cleanupError.value = ''; cleanupMessage.value = ''
  try {
    const result = await api.cleanupStorage({ preview_token: preview.preview_token, confirm: true })
    if (!active) return
    cleanupPreview.value = null; confirmed.value = false; nextScanCursor.value = preview.next_cursor || ''
    await Promise.all([loadOverview(), loadObjects('', [])])
    if (active) { cleanupIncomplete.value = result.failed_count > 0 || result.partial; cleanupMessage.value = `本次清理：删除 ${formatCount(result.deleted_count)} 个，释放 ${formatBytes(result.freed_bytes)}；跳过 ${formatCount(result.skipped_count)} 个，失败 ${formatCount(result.failed_count)} 个。${result.partial ? '本次仅完成部分范围，请重新预览继续清理。' : ''}${result.failed_count ? '失败对象仍保留，请检查存储服务或引用数据库连接，修复后从头预览重试。' : ''}` }
  } catch (error) { if (active) { cleanupPreview.value = null; confirmed.value = false; cleanupError.value = errorText(error, '清理结果待核对，请刷新对象并重新预览；不要重复提交原请求') } }
  finally { if (active) cleaning.value = false }
}
watch(retainDays, () => invalidatePreview(), { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; pageRead.abort() })
</script>

<style scoped src="../styles/management.css"></style>
<style scoped src="../styles/admin-dashboard.css"></style>
<style scoped>
.storage-dashboard { --admin-accent: var(--ok); }
.usage-cell { min-width: 108px; font-variant-numeric: tabular-nums; }
.object-filters { margin-top: 12px; }
.admin-drawer > .recording-management { box-shadow: none; }
.protection-reason { display: block; margin-top: 5px; max-width: 270px; }
.breadcrumbs { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 20px; font-size: 13px; }
.path-button, .folder-button { color: var(--accent); background: none; border: 0; padding: 4px 0; text-align: left; cursor: pointer; font: inherit; overflow-wrap: anywhere; }
.path-button:disabled { color: var(--muted); cursor: default; }
.path-button:focus-visible, .folder-button:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.parent-directory { margin-top: 12px; }
.folder-button { display: inline-flex; align-items: center; gap: 8px; width: 100%; }
.folder-row { background: var(--panel-alt); }
@container management-panel (max-width: 640px) {
  .storage-dashboard .table-scroll .key-cell { min-width: 0; }
  .storage-dashboard .table-scroll :is(th, td) { padding-inline: 7px; }
  .storage-dashboard .table-scroll table { table-layout: fixed; min-width: 0; width: 100%; }
  .object-table :is(th, td):nth-child(3) { width: 42%; white-space: normal; }
  .object-table :is(th, td):is(:nth-child(2), :nth-child(n+4)),
  .usage-table :is(th, td):nth-child(n+4) { display: none; }
  .storage-dashboard .table-scroll .folder-button { min-height: 44px; }
  .storage-dashboard .folder-button code { min-width: 0; display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
}

</style>
