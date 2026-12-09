<template>
  <div class="management-view admin-dashboard redis-dashboard">
    <header class="card admin-hero">
      <div><h2>Redis</h2><p class="muted">实例指标、键空间与项目缓存</p></div>
      <div class="admin-refresh">
        <time v-if="loadedAt" :datetime="new Date(loadedAt).toISOString()">上次更新 {{ formatTime(loadedAt) }}</time>
        <button class="btn" :disabled="loading || keysLoading || cleaning" @click="refresh">{{ loading || keysLoading ? '刷新中…' : '刷新数据' }}</button>
      </div>
    </header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>
    <dl v-if="overview" class="admin-metrics" aria-label="Redis 概览">
      <div><dt>服务连接</dt><dd>{{ overviewError || !overview.available ? '状态未确认' : '已连接' }}</dd><small>{{ overview.mode === 'embedded' ? '内嵌 Redis' : '外部 Redis' }} · DB {{ overview.db }}<template v-if="runtime?.ping_ms !== undefined"> · {{ runtime.ping_ms.toFixed(1) }} ms</template></small></div>
      <div><dt>实例已用内存</dt><dd>{{ formatBytes(runtime?.used_memory) }}</dd><small>峰值 {{ formatBytes(runtime?.used_memory_peak) }}</small></div>
      <div><dt>当前 DB 键数</dt><dd>{{ formatCount(overview.total_keys) }}</dd><small>包含共享此 DB 的其他应用</small></div>
      <div><dt>识别到的项目键</dt><dd>{{ formatCount(projectKeys) }}</dd><small>{{ overview.scan_complete ? '完整扫描' : '有界扫描 · 数量为下限' }}</small></div>
    </dl>
    <div v-else-if="loading" class="card muted">正在检查 Redis 状态…</div>
    <section class="card">
      <h3>浏览项目键</h3>
      <form class="admin-table-tools redis-filters" @submit.prevent="applyFilter"><label for="redis-prefix">键名前缀<input id="redis-prefix" v-model="prefix" class="input" maxlength="256" placeholder="例如 rules:cooldown:" :disabled="cleaning" /></label><button class="btn" :disabled="keysLoading || cleaning">应用筛选</button></form>
      <p class="muted">当前筛选：{{ appliedPrefix || '全部项目键' }} · 每页最多 50 项；游标扫描可能出现空页，可继续下一页。</p>
      <p v-if="keysError" class="error" role="alert">{{ keysError }} <button class="btn" :disabled="cleaning" @click="loadKeys(cursor, cursorHistory)">重试</button></p>
      <p v-if="keysLoading" class="muted" role="status">正在扫描项目键…</p>
      <template v-else-if="keyPage">
        <p v-if="!keyPage.items.length" class="empty">本页没有符合条件的项目键。</p>
        <div v-else class="table-scroll" tabindex="0" aria-label="Redis 项目键"><table><thead><tr><th>键名</th><th>类型 / 分类</th><th>剩余有效期</th><th>长度</th><th>清理保护</th><th>详情</th></tr></thead><tbody><tr v-for="item in keyPage.items" :key="item.key"><td class="key-cell"><code>{{ item.key }}</code></td><td>{{ item.type }}<br /><small class="muted">{{ categoryLabel(item.category) }}</small></td><td class="nowrap">{{ formatTTL(item.ttl_ms) }}</td><td>{{ formatCount(item.length) }}</td><td><span :class="['badge', item.protected ? 'badge-neutral' : 'badge-low']">{{ item.protected ? '保留' : '缓存可清理' }}</span></td><td><button class="btn" :disabled="detailLoading || cleaning" @click="showDetail(item.key)">查看</button></td></tr></tbody></table></div>
        <div class="pagination"><span class="muted">第 {{ cursorHistory.length + 1 }} 页 · {{ keyPage.items.length }} 项</span><div class="button-row"><button class="btn" :disabled="!cursorHistory.length || keysLoading || cleaning" @click="previousPage">上一页</button><button class="btn" :disabled="keyPage.next_cursor === '0' || keysLoading || cleaning" @click="nextPage">下一页</button></div></div>
      </template>
      <p v-if="detailError" class="error" role="alert">{{ detailError }}</p>
      <p v-if="detailLoading" class="muted" role="status">正在读取脱敏详情…</p>
      <div v-if="detail" class="admin-detail">
        <div class="top-bar"><div><h4 class="detail-title">键详情</h4><code>{{ detail.key }}</code></div><button class="btn" @click="closeDetail">关闭</button></div>
        <dl class="admin-facts">
          <div><dt>数据类型</dt><dd>{{ detail.type }}</dd></div><div><dt>项目分类</dt><dd>{{ categoryLabel(detail.category) }}</dd></div>
          <div><dt>剩余有效期</dt><dd>{{ detail.ttl_ms >= 0 ? `${formatCount(detail.ttl_ms)} ms` : formatTTL(detail.ttl_ms) }}</dd></div>
          <div><dt>{{ detail.type === 'string' ? '数据长度（字节）' : '元素数量' }}</dt><dd>{{ formatCount(detail.length) }}</dd></div>
          <div><dt>清理状态</dt><dd>{{ detail.protected ? '受保护' : '缓存可清理' }}</dd></div>
        </dl>
        <details v-if="detail.value_preview"><summary>{{ detail.redacted ? '查看脱敏值预览' : '查看值预览' }}</summary><pre class="redis-value">{{ detail.value_preview }}</pre></details>
      </div>
    </section>
    <div v-if="overview" class="admin-summary">
      <section class="card" aria-labelledby="redis-runtime">
        <h3 id="redis-runtime">实例运行指标</h3>
        <p class="muted">实例级统计，覆盖该实例的所有 DB。缺失字段以“—”显示。</p>
        <dl class="admin-facts">
          <div><dt>服务版本</dt><dd>{{ runtime?.redis_version || '—' }}</dd></div>
          <div><dt>运行时长</dt><dd>{{ formatUptime(runtime?.uptime_in_seconds) }}</dd></div>
          <div><dt>连接 / 阻塞客户端</dt><dd>{{ formatCount(runtime?.connected_clients) }} / {{ formatCount(runtime?.blocked_clients) }}</dd></div>
          <div><dt>每秒操作</dt><dd>{{ formatCount(runtime?.instantaneous_ops_per_sec) }}</dd></div>
          <div><dt>键命中率</dt><dd>{{ hitRate }}</dd></div>
          <div><dt>累计命中 / 未命中</dt><dd>{{ formatCount(runtime?.keyspace_hits) }} / {{ formatCount(runtime?.keyspace_misses) }}</dd></div>
          <div><dt>累计过期 / 淘汰</dt><dd>{{ formatCount(runtime?.expired_keys) }} / {{ formatCount(runtime?.evicted_keys) }}</dd></div>
          <div><dt>内存上限</dt><dd>{{ runtime?.maxmemory === 0 ? '未设置' : formatBytes(runtime?.maxmemory) }}</dd></div>
          <div><dt>淘汰策略</dt><dd><code>{{ runtime?.maxmemory_policy || '—' }}</code></dd></div>
        </dl>
      </section>
      <section class="card" aria-labelledby="redis-categories">
        <h3 id="redis-categories">项目键分布</h3>
        <p class="muted">占比按本次扫描识别出的项目键计算。</p>
        <ul v-if="sortedCategories.length" class="redis-category-list">
          <li v-for="category in sortedCategories" :key="category.category">
            <div><span>{{ categoryLabel(category.category) }}</span><strong>{{ formatCount(category.count) }}</strong></div>
            <div class="admin-data-bar" aria-hidden="true"><span :style="{ width: `${category.count / Math.max(1, projectKeys) * 100}%` }"></span></div>
          </li>
        </ul>
        <p v-else class="empty">本轮未发现项目键。</p>
      </section>
    </div>
    <details class="card">
      <summary class="admin-summary-trigger">清理应用缓存</summary><p class="muted">使用键名前缀限定范围。单次最多处理 200 个预览候选。</p>
      <ul v-if="overview?.warnings?.length" class="notes warning"><li v-for="warning in overview.warnings" :key="warning">{{ warning }}</li></ul>
      <fieldset :disabled="cleaning"><legend>当前范围：{{ prefix.trim() || '全部项目缓存' }}</legend><div class="filters"><button class="btn" :disabled="!canCleanup || previewLoading" @click="previewCleanup()">{{ previewLoading ? '预览中…' : '从头预览缓存清理' }}</button><button v-if="nextScanCursor !== '0'" class="btn" :disabled="!canCleanup || previewLoading || !!cleanupPreview?.count" @click="continueScan">继续扫描下一批</button></div></fieldset>
      <p v-if="nextScanCursor !== '0' && cleanupPreview?.count" class="muted">请先清理当前候选，再继续扫描；“从头预览”会替换当前预览。</p>
      <p v-if="cleanupError" class="error" role="alert">{{ cleanupError }}</p><p v-if="cleanupMessage" :class="cleanupIncomplete ? 'warning' : 'success'" role="status">{{ cleanupMessage }}</p>
      <div v-if="cleanupPreview" class="preview-box"><strong>预计删除 {{ formatCount(cleanupPreview.count) }} 个缓存键</strong><p class="muted">有效至 {{ formatTime(cleanupPreview.expires_at) }}，仅限本次预览。执行时已变化的键会跳过。</p><p v-if="cleanupPreview.truncated" class="warning">本次只扫描了部分范围。如有候选，请先清理本批，再继续扫描下一批。</p><ul v-if="cleanupPreview.warnings?.length" class="notes warning"><li v-for="warning in cleanupPreview.warnings" :key="warning">{{ warning }}</li></ul><ul class="preview-keys"><li v-for="item in cleanupPreview.keys" :key="item.key">{{ item.key }}</li></ul><label class="confirm-label"><input v-model="confirmed" type="checkbox" :disabled="cleaning" /><span>我已确认这些缓存可以删除，了解规则时间窗和冷却状态会重置。</span></label><button class="btn btn-danger" :disabled="!confirmed || !cleanupPreview.count || cleaning || !canCleanup" @click="executeCleanup">{{ cleaning ? '清理中…' : '确认清理上述缓存' }}</button></div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type RedisCleanupPreview, type RedisKeyDetail, type RedisKeyPage, type RedisOverview } from '../api/client'
import { formatBytes } from '../utils/format'

const overview = ref<RedisOverview | null>(null)
const loadedAt = ref(0)
const loading = ref(false), overviewError = ref('')
const prefix = ref(''), appliedPrefix = ref(''), cursor = ref('0')
const cursorHistory = ref<string[]>([])
const keyPage = ref<RedisKeyPage | null>(null)
const keysLoading = ref(false), keysError = ref('')
const detail = ref<RedisKeyDetail | null>(null)
const detailLoading = ref(false), detailError = ref('')
const cleanupPreview = ref<RedisCleanupPreview | null>(null)
const scanCursor = ref('0'), nextScanCursor = ref('0')
const previewLoading = ref(false), cleaning = ref(false), confirmed = ref(false)
const cleanupError = ref(''), cleanupMessage = ref(''), cleanupIncomplete = ref(false)
let active = true, overviewSequence = 0, keySequence = 0, detailSequence = 0, previewSequence = 0
const pageRead = new AbortController()
const projectKeys = computed(() => overview.value?.categories.reduce((sum, item) => sum + item.count, 0) || 0)
const sortedCategories = computed(() => [...(overview.value?.categories || [])].sort((a, b) => b.count - a.count))
const runtime = computed(() => overview.value?.runtime)
const hitRate = computed(() => {
  const hits = runtime.value?.keyspace_hits, misses = runtime.value?.keyspace_misses
  return hits === undefined || misses === undefined || hits + misses === 0 ? '—' : `${(hits / (hits + misses) * 100).toFixed(1)}%`
})
const canCleanup = computed(() => !!overview.value?.available && overview.value.cleanup_scopes.includes('cache') && !overviewError.value)
function formatCount(value?: number) { return typeof value === 'number' && Number.isFinite(value) ? value.toLocaleString('zh-CN') : '—' }
function formatTime(value: string | number) { return new Date(value).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' }
function formatUptime(seconds?: number) {
  if (seconds === undefined) return '—'
  if (seconds < 60) return `${seconds} 秒`
  const days = Math.floor(seconds / 86400), hours = Math.floor(seconds / 3600) % 24
  return `${days ? `${days} 天 ` : ''}${hours ? `${hours} 小时 ` : ''}${Math.floor(seconds / 60) % 60} 分钟`
}
function categoryLabel(category: string) { return ({ event_stream: '检测事件流', stream_state: '摄像头状态', runtime_lock: '运行锁', rule_window: '规则时间窗', rule_cooldown: '规则冷却', last_seen: '最近识别', recent_signal: '近期事件信号' } as Record<string, string>)[category] || category }
function formatTTL(value: number) { return value === -1 ? '无过期时间' : value < 0 ? '已失效' : value < 1000 ? '不足 1 秒' : value < 60000 ? `${Math.ceil(value / 1000)} 秒` : value < 3600000 ? `${Math.floor(value / 60000)} 分钟` : `${(value / 3600000).toFixed(1)} 小时` }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }
async function loadOverview() {
  const sequence = ++overviewSequence
  loading.value = true; overviewError.value = ''
  try { const data = await api.getRedis(pageRead.signal); if (active && sequence === overviewSequence) { overview.value = data; loadedAt.value = Date.now() } }
  catch (error) { if (active && sequence === overviewSequence) overviewError.value = errorText(error, 'Redis 状态加载失败') }
  finally { if (active && sequence === overviewSequence) loading.value = false }
}
function closeDetail() { ++detailSequence; detail.value = null; detailLoading.value = false; detailError.value = '' }
async function loadKeys(nextCursor = '0', history: string[] = []) {
  const sequence = ++keySequence, filter = appliedPrefix.value
  keysLoading.value = true; keysError.value = ''; keyPage.value = null; closeDetail()
  cursor.value = nextCursor; cursorHistory.value = [...history]
  try {
    const data = await api.getRedisKeys(nextCursor, filter, 50, pageRead.signal)
    if (!active || sequence !== keySequence || filter !== appliedPrefix.value) return
    keyPage.value = data; cursor.value = nextCursor; cursorHistory.value = [...history]
  } catch (error) { if (active && sequence === keySequence) keysError.value = errorText(error, '项目键加载失败') }
  finally { if (active && sequence === keySequence) keysLoading.value = false }
}
function applyFilter() { if (cleaning.value) return; appliedPrefix.value = prefix.value.trim(); invalidatePreview(); return loadKeys('0', []) }
function nextPage() { if (keyPage.value?.next_cursor && keyPage.value.next_cursor !== '0' && !keysLoading.value && !cleaning.value) return loadKeys(keyPage.value.next_cursor, [...cursorHistory.value, cursor.value]) }
function previousPage() { if (!cursorHistory.value.length || keysLoading.value || cleaning.value) return; const history = [...cursorHistory.value]; const previous = history.pop()!; return loadKeys(previous, history) }
async function showDetail(key: string) {
  const sequence = ++detailSequence
  detail.value = null; detailError.value = ''; detailLoading.value = true
  try { const data = await api.getRedisKey(key, pageRead.signal); if (active && sequence === detailSequence) detail.value = data }
  catch (error) { if (active && sequence === detailSequence) detailError.value = errorText(error, '键详情加载失败') }
  finally { if (active && sequence === detailSequence) detailLoading.value = false }
}
function invalidatePreview(resetScan = true) { ++previewSequence; cleanupPreview.value = null; previewLoading.value = false; confirmed.value = false; cleanupError.value = ''; cleanupMessage.value = ''; cleanupIncomplete.value = false; if (resetScan) { scanCursor.value = '0'; nextScanCursor.value = '0' } }
async function refresh() { if (!active || cleaning.value || loading.value || keysLoading.value) return; invalidatePreview(); await Promise.all([loadOverview(), loadKeys(cursor.value, cursorHistory.value)]) }
async function previewCleanup(batchCursor = '0') {
  if (cleaning.value || !canCleanup.value) return
  invalidatePreview(false); scanCursor.value = batchCursor; nextScanCursor.value = '0'; const sequence = ++previewSequence, filter = prefix.value; previewLoading.value = true
  try {
    const data = await api.previewRedisCleanup({ scope: 'cache', prefix: filter.trim(), cursor: batchCursor }, pageRead.signal)
    if (active && sequence === previewSequence && filter === prefix.value) { cleanupPreview.value = data; nextScanCursor.value = data.next_cursor || '0' }
  } catch (error) { if (active && sequence === previewSequence) cleanupError.value = errorText(error, '缓存清理预览失败') }
  finally { if (active && sequence === previewSequence) previewLoading.value = false }
}
function continueScan() { if (nextScanCursor.value !== '0' && !previewLoading.value && !cleaning.value && !cleanupPreview.value?.count) return previewCleanup(nextScanCursor.value) }
async function executeCleanup() {
  const preview = cleanupPreview.value
  if (!preview || !confirmed.value || cleaning.value || !preview.count || !canCleanup.value) return
  const expiresAt = Date.parse(preview.expires_at)
  if (!Number.isFinite(expiresAt) || Date.now() >= expiresAt) { invalidatePreview(); cleanupError.value = '预览已过期，请重新预览。'; return }
  cleaning.value = true; cleanupError.value = ''; cleanupMessage.value = ''
  try {
    const result = await api.cleanupRedis({ preview_token: preview.preview_token, confirm: true })
    if (!active) return
    cleanupPreview.value = null; confirmed.value = false; nextScanCursor.value = preview.next_cursor || '0'
    await Promise.all([loadOverview(), loadKeys('0', [])])
    if (active) { cleanupIncomplete.value = !!result.error_count || !!result.warnings?.length; cleanupMessage.value = `本次清理：删除 ${formatCount(result.deleted)} 个缓存键，跳过 ${formatCount(result.skipped)} 个已变化或受保护的键。${result.error_count ? `失败 ${formatCount(result.error_count)} 个，请重新预览后重试。` : ''}${result.warnings?.join(' ') || ''}` }
  } catch (error) { if (active) { cleanupPreview.value = null; confirmed.value = false; cleanupError.value = errorText(error, '清理结果待核对，请刷新缓存键并重新预览；不要重复提交原请求') } }
  finally { if (active) cleaning.value = false }
}
watch(prefix, () => invalidatePreview(), { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; pageRead.abort() })
</script>

<style scoped src="../styles/management.css"></style>
<style scoped src="../styles/admin-dashboard.css"></style>
<style scoped>
.redis-dashboard { --admin-accent: var(--danger); }
.redis-filters { margin: 12px 0; }
.redis-filters input { width: min(340px, 100%); }
.redis-category-list { display: grid; gap: 10px; margin: 12px 0 0; padding: 0; list-style: none; font-size: 13px; }
.redis-category-list li > div:first-child { display: flex; justify-content: space-between; gap: 8px; }
.redis-value { margin: 6px 0 0; overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; }
@container management-panel (max-width: 640px) {
  .redis-dashboard .table-scroll .key-cell { min-width: 0; }
  .redis-dashboard .table-scroll :is(th, td) { padding-inline: 7px; }
  .redis-dashboard .table-scroll table { table-layout: fixed; min-width: 0; width: 100%; }
  .redis-dashboard .table-scroll :is(th, td):last-child { width: 70px; }
  .redis-dashboard .table-scroll :is(th, td):nth-child(3) { width: 72px; white-space: normal; }
  .redis-dashboard .table-scroll :is(th, td):is(:nth-child(2), :nth-child(4), :nth-child(5)) { display: none; }

  .redis-dashboard .table-scroll .btn { padding-inline: 8px; }
  .redis-dashboard .key-cell code { display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; overflow-wrap: anywhere; }
}

</style>
