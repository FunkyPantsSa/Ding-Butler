<template>
  <div class="management-view">
    <header class="top-bar"><div><h2>对象存储与媒体清理</h2><p class="muted">浏览本地媒体或 S3 / RustFS 对象，回收过期且未被引用的文件。</p></div><button class="btn" :disabled="loading || cleaning" @click="refresh">{{ loading ? '刷新中…' : '刷新数据' }}</button></header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>
    <div v-if="overview" class="metrics">
      <div class="card"><span class="muted">当前媒体存储</span><strong>{{ overview.driver === 's3' ? 'S3 / RustFS' : '本地媒体' }}</strong><small class="muted">{{ overview.driver === 's3' ? `桶：${overview.bucket} · 前缀：${overview.prefix || '未设置'}` : '服务端配置的媒体目录' }}</small></div>
      <div class="card"><span class="muted">{{ overview.partial ? '已扫描对象数' : '媒体对象数' }}</span><strong>{{ formatCount(overview.objects_count) }}</strong><small class="muted">{{ formatCount(overview.protected_count) }} 个受保护 · {{ formatCount(overview.referenced_count) }} 个已引用</small></div>
      <div class="card"><span class="muted">{{ overview.partial ? '已扫描对象占用' : '媒体对象占用' }}</span><strong>{{ formatBytes(overview.size_bytes) }}</strong><small class="muted">{{ overview.partial ? '有界扫描样本，非全部存储容量' : '已列出的媒体对象大小，不含数据库' }}</small></div>
    </div>
    <div v-else-if="loading" class="card muted">正在读取媒体存储状态…</div>
    <section class="card">
      <div class="top-bar"><div><h3>媒体文件夹</h3><p class="muted">按存储中的实际目录浏览，点击文件夹后读取该层文件和子文件夹。文件夹大小包含下级文件。</p></div><button class="btn" :disabled="objectsLoading || cleaning" @click="loadObjects(cursor, cursorHistory)">刷新当前目录</button></div>
      <nav class="breadcrumbs" aria-label="媒体目录"><button class="path-button" :disabled="!directory || objectsLoading || cleaning" @click="openDirectory('')">媒体根目录</button><template v-for="crumb in breadcrumbs" :key="crumb.key"><span aria-hidden="true">/</span><button class="path-button" :disabled="crumb.key === directory || objectsLoading || cleaning" @click="openDirectory(crumb.key)">{{ crumb.name }}</button></template></nav>
      <button v-if="directory" class="btn parent-directory" :disabled="objectsLoading || cleaning" @click="openDirectory(parentDirectory)">返回上一级</button>
      <p v-if="objectsError" class="error" role="alert">{{ objectsError }} <button class="btn" :disabled="cleaning" @click="loadObjects(cursor, cursorHistory)">重试</button></p>
      <p v-if="objectsLoading" class="muted" role="status">正在读取当前目录与文件夹大小…</p>
      <template v-else-if="objectPage">
        <p v-if="!entryCount" class="empty">当前目录为空。</p>
        <div v-else class="table-scroll" tabindex="0" aria-label="媒体存储文件夹与文件列表"><table><thead><tr><th>名称</th><th>用途</th><th>大小</th><th>最后修改时间</th><th>清理说明</th></tr></thead><tbody>
          <tr v-for="folder in objectPage.directories" :key="folder.key" class="folder-row"><td class="key-cell"><button class="folder-button" :disabled="objectsLoading || cleaning" @click="openDirectory(folder.key)"><span aria-hidden="true">📁</span><span>{{ folder.name }}</span><span aria-hidden="true">›</span></button></td><td class="nowrap">文件夹</td><td class="nowrap">{{ folder.size_partial ? (folder.objects_count > 0 ? '至少 ' + formatBytes(folder.size_bytes) : '统计未完成') : formatBytes(folder.size_bytes) }}<small class="muted protection-reason">{{ folderSizeDetail(folder) }}</small></td><td class="nowrap">{{ formatTime(folder.last_modified) }}</td><td class="muted">进入文件夹查看各文件的清理条件</td></tr>
          <tr v-for="item in objectPage.objects" :key="item.key"><td class="key-cell"><span aria-hidden="true">📄 </span><code>{{ fileName(item.key) }}</code></td><td class="nowrap">{{ kindLabel(item.kind) }}</td><td class="nowrap">{{ formatBytes(item.size_bytes) }}</td><td class="nowrap">{{ formatTime(item.last_modified) }}</td><td><span :class="['badge', item.protected || item.referenced ? 'badge-neutral' : 'badge-low']">{{ cleanupLabel(item) }}</span><small v-if="item.protection_reason" class="muted protection-reason">{{ protectionLabel(item.protection_reason) }}</small></td></tr>
        </tbody></table></div>
        <p v-if="objectPage.partial" class="warning">{{ objectPageWarning }}</p>
        <div class="pagination"><span class="muted">第 {{ cursorHistory.length + 1 }} 页 · {{ objectPage.directories.length }} 个文件夹 · {{ objectPage.objects.length }} 个文件</span><div class="button-row"><button class="btn" :disabled="!cursorHistory.length || objectsLoading || cleaning" @click="previousPage">上一页</button><button class="btn" :disabled="!objectPage.next_cursor || objectsLoading || cleaning" @click="nextPage">下一页</button></div></div>
      </template>
    </section>
    <RecordingManagementPanel @changed="refresh" />
    <section class="card explanation">
      <h3>用途与清理状态说明</h3><p>本地模式管理配置的媒体目录；S3 模式管理当前桶和配置前缀内的项目媒体目录。</p><p class="muted">“未识别用途”表示路径或文件名不符合当前用途识别规则，不代表数据库没有记录。“保留”表示本次媒体清理会跳过该文件，原因会列在下方；这不是 RustFS 的对象锁状态。</p><p class="muted">数据库仍在引用的文件和标定底图会保留；连续录像由上方“录像管理与上传”管理；无法核验引用时也会保留。标为“按保留期清理”的文件仍须满足保留天数并通过预览后才会删除。</p><p v-if="overview?.driver === 's3'" class="warning">版本化桶仅删除本次确认的对象版本，较旧版本可能重新出现。清理期间请避免同时覆盖候选路径。</p><p v-if="overview?.partial" class="warning">顶部统计只覆盖本次扫描范围，非整个桶的总容量；文件夹大小以各行统计结果为准。</p>
    </section>
    <section class="card">
      <h3>清理过期且未引用的媒体</h3><p class="muted">此处预览全部媒体目录中的过期图片和事件片段，不受当前浏览目录限制。仍被事件、媒体引用或标定使用的文件会保留；要清理旧事件媒体，请先在 <RouterLink to="/database">数据库管理</RouterLink> 中清理“原始检测与已完成历史”，再回到此处重新预览。连续录像请使用上方“录像管理与上传”。</p>
      <fieldset :disabled="cleaning"><legend>选择保留期</legend><div class="filters"><label for="storage-retain-days">保留最近<input id="storage-retain-days" v-model.number="retainDays" class="input days-input" type="number" min="1" max="3650" step="1" />天</label><button class="btn" :disabled="!canCleanup || !validRetention || previewLoading" @click="previewCleanup()">{{ previewLoading ? '预览中…' : '从头预览媒体清理' }}</button><button v-if="nextScanCursor" class="btn" :disabled="!canCleanup || !validRetention || previewLoading || !!cleanupPreview?.candidates_count" @click="continueScan">继续扫描下一批</button></div></fieldset>
      <p v-if="nextScanCursor && cleanupPreview?.candidates_count" class="muted">请先清理当前候选，再继续扫描；“从头预览”会替换当前预览。</p>
      <p v-if="!validRetention" class="error">保留天数须为 1–3650 的整数。</p>
      <p v-if="cleanupError" class="error" role="alert">{{ cleanupError }}</p><p v-if="cleanupMessage" :class="cleanupIncomplete ? 'warning' : 'success'" role="status">{{ cleanupMessage }}</p>
      <div v-if="cleanupPreview" class="preview-box"><strong>预计删除 {{ formatCount(cleanupPreview.candidates_count) }} 个对象 · {{ formatBytes(cleanupPreview.size_bytes) }}</strong><p class="muted">仅处理 {{ formatTime(cleanupPreview.cutoff) }} 之前修改的未引用媒体。预览有效至 {{ formatTime(cleanupPreview.expires_at) }}，仅限本次使用；执行前会重新核对文件和引用状态。</p><p class="muted">扫描 {{ formatCount(cleanupPreview.scanned_count) }} 个对象，受保护 {{ formatCount(cleanupPreview.protected_count) }} 个，已引用 {{ formatCount(cleanupPreview.referenced_count) }} 个。</p><p v-if="cleanupPreview.partial" class="warning">本次只预览部分扫描范围，执行后可再次预览分批清理。</p><ul class="preview-keys"><li v-for="item in cleanupPreview.objects" :key="item.key">{{ item.key }} · {{ formatBytes(item.size_bytes) }}</li></ul><p v-if="cleanupPreview.objects.length < cleanupPreview.candidates_count" class="muted">仅展示前 {{ cleanupPreview.objects.length }} 个候选；确认后将处理本次预览的全部 {{ formatCount(cleanupPreview.candidates_count) }} 个候选。</p><label class="confirm-label"><input v-model="confirmed" type="checkbox" :disabled="cleaning" /><span>我已确认上述媒体不再需要，了解实体文件删除后无法通过页面恢复。</span></label><button class="btn btn-danger" :disabled="!confirmed || !cleanupPreview.candidates_count || cleaning || !validRetention || !canCleanup" @click="executeCleanup">{{ cleaning ? '清理中…' : '确认删除上述媒体' }}</button></div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type StorageCleanupPreview, type StorageObject, type StorageObjectPage, type StorageOverview } from '../api/client'
import RecordingManagementPanel from '../components/RecordingManagementPanel.vue'

const overview = ref<StorageOverview | null>(null)
const loading = ref(false), overviewError = ref('')
const objectPage = ref<StorageObjectPage | null>(null)
const objectsLoading = ref(false), objectsError = ref('')
const cursor = ref(''), cursorHistory = ref<string[]>([])
const directory = ref('')
const breadcrumbs = computed(() => directory.value.split('/').filter(Boolean).map((name, index, parts) => ({ name, key: parts.slice(0, index + 1).join('/') + '/' })))
const parentDirectory = computed(() => breadcrumbs.value.at(-2)?.key || '')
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
const validRetention = computed(() => Number.isInteger(retainDays.value) && retainDays.value >= 1 && retainDays.value <= 3650)
const canCleanup = computed(() => !!overview.value?.cleanup_supported && !overviewError.value)
function formatCount(value: number) { return Number.isFinite(value) ? value.toLocaleString('zh-CN') : '—' }
function formatBytes(value: number) { if (!Number.isFinite(value) || value < 0) return '暂不可用'; if (value < 1024) return `${value} B`; const exponent = Math.min(4, Math.floor(Math.log(value) / Math.log(1024))); return `${(value / 1024 ** exponent).toFixed(1)} ${['B', 'KiB', 'MiB', 'GiB', 'TiB'][exponent]}` }
function formatTime(value: number) { return value ? new Date(value).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' : '—' }
function folderSizeDetail(folder: StorageObjectPage['directories'][number]) { if (folder.size_error) return '读取失败，检查存储连接或权限'; if (folder.size_partial) return `已统计 ${formatCount(folder.objects_count)} 个文件，大小未完整`; return `共 ${formatCount(folder.objects_count)} 个文件` }
function fileName(key: string) { return key.split('/').at(-1) || key }
function kindLabel(kind: StorageObject['kind']) { return ({ snapshot: '抓拍', event: '事件图片', clip: '事件视频', basemap: '标定底图', segment: '本地连续录像', recording: '云端连续录像', unknown: '未识别用途' })[kind] || kind }
function cleanupLabel(item: StorageObject) { return item.referenced ? '仍被引用 · 保留' : ['recording_ring', 'recording_archive'].includes(item.protection_reason) ? '由录像管理清理' : item.protected ? '本次清理保留' : '按保留期清理' }
function protectionLabel(reason: string) { return ({ calibration_basemap: '标定底图，保留', recording_ring: '环形录像 / 本地缓存，请使用录像管理预览和清理', recording_archive: '连续录像归档，请使用录像管理预览和清理', database_reference: '数据库仍在引用，保留', reference_check_unavailable: '暂时无法核验引用，已保留；请检查媒体服务与共享数据库', unknown_object: '未识别用途：路径或命名未匹配规则，本次保留；不代表缺少数据库记录' } as Record<string, string>)[reason] || reason }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }
async function loadOverview() {
  const sequence = ++overviewSequence
  loading.value = true; overviewError.value = ''
  try { const data = await api.getStorage(); if (active && sequence === overviewSequence) overview.value = data }
  catch (error) { if (active && sequence === overviewSequence) overviewError.value = errorText(error, '媒体存储状态加载失败') }
  finally { if (active && sequence === overviewSequence) loading.value = false }
}
async function loadObjects(nextCursor = '', history: string[] = []) {
  const sequence = ++objectSequence
  const requestedDirectory = directory.value
  objectsLoading.value = true; objectsError.value = ''; objectPage.value = null
  cursor.value = nextCursor; cursorHistory.value = [...history]
  try {
    const data = await api.getStorageObjects(nextCursor, 50, requestedDirectory)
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
async function refresh() { if (cleaning.value) return; invalidatePreview(); await Promise.all([loadOverview(), loadObjects(cursor.value, cursorHistory.value)]) }
async function previewCleanup(batchCursor = '') {
  if (!validRetention.value || cleaning.value || !canCleanup.value) return
  invalidatePreview(false); scanCursor.value = batchCursor; nextScanCursor.value = ''; const sequence = ++previewSequence, days = retainDays.value; previewLoading.value = true
  try { const data = await api.previewStorageCleanup({ retain_days: days, cursor: batchCursor }); if (active && sequence === previewSequence && days === retainDays.value) { cleanupPreview.value = data; nextScanCursor.value = data.next_cursor || '' } }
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
  } catch (error) { if (active) { cleanupPreview.value = null; confirmed.value = false; cleanupError.value = errorText(error, '清理失败，请重新预览') } }
  finally { if (active) cleaning.value = false }
}
watch(retainDays, () => invalidatePreview(), { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; ++overviewSequence; ++objectSequence; ++previewSequence })
</script>

<style scoped src="../styles/management.css"></style>
<style scoped>
.protection-reason { display: block; margin-top: 5px; max-width: 270px; }
.breadcrumbs { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-top: 20px; font-size: 13px; }
.path-button, .folder-button { color: var(--accent); background: none; border: 0; padding: 4px 0; text-align: left; cursor: pointer; font: inherit; overflow-wrap: anywhere; }
.path-button:disabled { color: var(--muted); cursor: default; }
.path-button:focus-visible, .folder-button:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; }
.parent-directory { margin-top: 12px; }
.folder-button { display: inline-flex; align-items: center; gap: 8px; width: 100%; }
.folder-row { background: var(--panel-alt); }
</style>
