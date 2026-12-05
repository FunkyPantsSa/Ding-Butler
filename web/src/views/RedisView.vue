<template>
  <div class="management-view">
    <header class="top-bar"><div><h2>Redis 管理</h2><p class="muted">查看项目键、有效期与缓存分布，预览后清理应用缓存。</p></div><button class="btn" :disabled="loading || cleaning" @click="refresh">{{ loading ? '刷新中…' : '刷新数据' }}</button></header>
    <p v-if="overviewError" class="error" role="alert">{{ overviewError }}</p>
    <div v-if="overview" class="metrics">
      <div class="card"><span class="muted">连接模式</span><strong>{{ overview.mode === 'embedded' ? '内嵌 Redis' : '外部 Redis' }}</strong><small :class="overview.available ? 'success' : 'error'">{{ overview.available ? '服务在线' : '暂不可用' }} · DB {{ overview.db }}</small></div>
      <div class="card"><span class="muted">当前 DB 键总数</span><strong>{{ formatCount(overview.total_keys) }}</strong><small class="muted">包括同一 DB 中其他应用的键；下方仅展示本项目键</small></div>
      <div class="card"><span class="muted">扫描到的项目键</span><strong>{{ formatCount(projectKeys) }}</strong><small class="muted">{{ overview.scan_complete ? '本轮扫描完成' : '有界扫描结果，仅代表已扫描部分' }}</small></div>
    </div>
    <div v-else-if="loading" class="card muted">正在检查 Redis 状态…</div>
    <section class="card explanation">
      <h3>清理范围</h3><p>仅管理当前 Redis DB 的项目命名空间。清理会重置规则时间窗、冷却计时、最近识别与近期事件缓存，下一次检测将重新建立缓存，可能重新触发告警。</p><p class="muted">摄像头租约、会话、分析开关、运行锁及 detection.events 事件流受到保护；其他应用的键不会被删除。键值详情默认脱敏。</p>
      <ul v-if="overview?.warnings?.length" class="notes warning"><li v-for="warning in overview.warnings" :key="warning">{{ warning }}</li></ul>
      <div v-if="overview?.categories?.length" class="category-list"><span v-for="category in overview.categories" :key="category.category">{{ categoryLabel(category.category) }}<strong>{{ formatCount(category.count) }}</strong></span></div>
    </section>
    <section class="card">
      <h3>浏览项目键</h3>
      <form class="filters" @submit.prevent="applyFilter"><label for="redis-prefix">键名前缀<input id="redis-prefix" v-model="prefix" class="input prefix-input" maxlength="256" placeholder="例如 rules:cooldown:；留空查看全部项目键" :disabled="cleaning" /></label><button class="btn" :disabled="keysLoading || cleaning">应用筛选</button></form>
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
      <div v-if="detail" class="detail"><div class="top-bar"><strong>键详情</strong><button class="btn" @click="closeDetail">关闭</button></div><pre>{{ JSON.stringify(detail, null, 2) }}</pre></div>
    </section>
    <section class="card">
      <h3>清理应用缓存</h3><p class="muted">使用输入框中的键名前缀限定清理范围。单次最多清理 200 个预览候选；可重复预览分批处理。</p>
      <fieldset :disabled="cleaning"><legend>当前范围：{{ prefix.trim() || '全部项目缓存' }}</legend><div class="filters"><button class="btn" :disabled="!canCleanup || previewLoading" @click="previewCleanup()">{{ previewLoading ? '预览中…' : '从头预览缓存清理' }}</button><button v-if="nextScanCursor !== '0'" class="btn" :disabled="!canCleanup || previewLoading || !!cleanupPreview?.count" @click="continueScan">继续扫描下一批</button></div></fieldset>
      <p v-if="nextScanCursor !== '0' && cleanupPreview?.count" class="muted">请先清理当前候选，再继续扫描；“从头预览”会替换当前预览。</p>
      <p v-if="cleanupError" class="error" role="alert">{{ cleanupError }}</p><p v-if="cleanupMessage" :class="cleanupIncomplete ? 'warning' : 'success'" role="status">{{ cleanupMessage }}</p>
      <div v-if="cleanupPreview" class="preview-box"><strong>预计删除 {{ formatCount(cleanupPreview.count) }} 个缓存键</strong><p class="muted">有效至 {{ formatTime(cleanupPreview.expires_at) }}，仅限本次预览。执行时已变化的键会跳过。</p><p v-if="cleanupPreview.truncated" class="warning">本次只扫描了部分范围。如有候选，请先清理本批，再继续扫描下一批。</p><ul v-if="cleanupPreview.warnings?.length" class="notes warning"><li v-for="warning in cleanupPreview.warnings" :key="warning">{{ warning }}</li></ul><ul class="preview-keys"><li v-for="item in cleanupPreview.keys" :key="item.key">{{ item.key }}</li></ul><label class="confirm-label"><input v-model="confirmed" type="checkbox" :disabled="cleaning" /><span>我已确认这些缓存可以删除，了解规则时间窗和冷却状态会重置。</span></label><button class="btn btn-danger" :disabled="!confirmed || !cleanupPreview.count || cleaning || !canCleanup" @click="executeCleanup">{{ cleaning ? '清理中…' : '确认清理上述缓存' }}</button></div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type RedisCleanupPreview, type RedisKeyDetail, type RedisKeyPage, type RedisOverview } from '../api/client'

const overview = ref<RedisOverview | null>(null)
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
const projectKeys = computed(() => overview.value?.categories.reduce((sum, item) => sum + item.count, 0) || 0)
const canCleanup = computed(() => !!overview.value?.available && overview.value.cleanup_scopes.includes('cache') && !overviewError.value)
function formatCount(value: number) { return Number.isFinite(value) ? value.toLocaleString('zh-CN') : '—' }
function formatTime(value: string) { return new Date(value).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' }
function categoryLabel(category: string) { return ({ event_stream: '检测事件流', stream_state: '摄像头状态', runtime_lock: '运行锁', rule_window: '规则时间窗', rule_cooldown: '规则冷却', last_seen: '最近识别', recent_signal: '近期事件信号' } as Record<string, string>)[category] || category }
function formatTTL(value: number) { return value === -1 ? '无过期时间' : value < 0 ? '已失效' : value < 1000 ? '不足 1 秒' : value < 60000 ? `${Math.ceil(value / 1000)} 秒` : value < 3600000 ? `${Math.floor(value / 60000)} 分钟` : `${(value / 3600000).toFixed(1)} 小时` }
function errorText(error: unknown, fallback: string) { return error instanceof Error ? `${fallback}：${error.message}` : fallback }
async function loadOverview() {
  const sequence = ++overviewSequence
  loading.value = true; overviewError.value = ''
  try { const data = await api.getRedis(); if (active && sequence === overviewSequence) overview.value = data }
  catch (error) { if (active && sequence === overviewSequence) overviewError.value = errorText(error, 'Redis 状态加载失败') }
  finally { if (active && sequence === overviewSequence) loading.value = false }
}
function closeDetail() { ++detailSequence; detail.value = null; detailLoading.value = false; detailError.value = '' }
async function loadKeys(nextCursor = '0', history: string[] = []) {
  const sequence = ++keySequence, filter = appliedPrefix.value
  keysLoading.value = true; keysError.value = ''; keyPage.value = null; closeDetail()
  cursor.value = nextCursor; cursorHistory.value = [...history]
  try {
    const data = await api.getRedisKeys(nextCursor, filter, 50)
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
  try { const data = await api.getRedisKey(key); if (active && sequence === detailSequence) detail.value = data }
  catch (error) { if (active && sequence === detailSequence) detailError.value = errorText(error, '键详情加载失败') }
  finally { if (active && sequence === detailSequence) detailLoading.value = false }
}
function invalidatePreview(resetScan = true) { ++previewSequence; cleanupPreview.value = null; previewLoading.value = false; confirmed.value = false; cleanupError.value = ''; cleanupMessage.value = ''; cleanupIncomplete.value = false; if (resetScan) { scanCursor.value = '0'; nextScanCursor.value = '0' } }
async function refresh() { if (cleaning.value) return; invalidatePreview(); await Promise.all([loadOverview(), loadKeys(cursor.value, cursorHistory.value)]) }
async function previewCleanup(batchCursor = '0') {
  if (cleaning.value || !canCleanup.value) return
  invalidatePreview(false); scanCursor.value = batchCursor; nextScanCursor.value = '0'; const sequence = ++previewSequence, filter = prefix.value; previewLoading.value = true
  try {
    const data = await api.previewRedisCleanup({ scope: 'cache', prefix: filter.trim(), cursor: batchCursor })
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
  } catch (error) { if (active) { cleanupPreview.value = null; confirmed.value = false; cleanupError.value = errorText(error, '清理失败，请重新预览') } }
  finally { if (active) cleaning.value = false }
}
watch(prefix, () => invalidatePreview(), { flush: 'sync' })
onMounted(refresh)
onUnmounted(() => { active = false; ++overviewSequence; ++keySequence; ++detailSequence; ++previewSequence })
</script>

<style scoped src="../styles/management.css"></style>
