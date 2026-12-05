<template>
  <section id="recording-management" class="card recording-management" aria-label="录像管理与上传">
    <div class="top-bar"><h3>录像管理与上传</h3><RouterLink v-if="showPlaybackLink" class="btn" to="/playback">打开录像回放</RouterLink></div>
    <section class="recording-storage" aria-label="录像存储与归档">
      <div class="top-bar"><h4>录像存储状态</h4><div class="row"><button class="btn" :disabled="recordingStorageLoading || archivingRecordings || cleaningRecordings" @click="loadRecordingStorage">{{ recordingStorageLoading ? '正在刷新…' : '刷新存储状态' }}</button><button class="btn" :disabled="!canArchiveRecordings || !recordingStorage?.pending_count" @click="archiveRecordings">{{ archivingRecordings ? '正在上传…' : '上传现有录像到 RustFS / S3' }}</button></div></div>
      <p v-if="recordingStorageError" class="notice cleanup-error" role="alert">{{ recordingStorageError }}</p>
      <p v-else-if="recordingStorageLoading && !recordingStorage" class="muted" role="status">正在读取录像存储状态…</p>
      <template v-if="recordingStorage && !recordingStorageError">
        <dl class="storage-metrics"><div><dt>录像存储</dt><dd>{{ recordingStorage.storage_mode === 's3' ? 'RustFS / S3' : '本地磁盘' }}</dd></div><template v-if="recordingStorage.storage_mode === 's3'"><div><dt>已归档录像</dt><dd>{{ formatCount(recordingStorage.archived_count) }} 段</dd></div><div><dt>待上传录像</dt><dd>{{ formatCount(recordingStorage.pending_count) }} 段</dd></div><div><dt>云端录像占用</dt><dd>{{ formatBytes(recordingStorage.archived_bytes) }}</dd></div></template><div><dt>其他存储的归档</dt><dd>{{ formatCount(recordingStorage.unavailable_count) }} 段</dd></div></dl>
        <p v-if="recordingStorage.storage_mode === 's3'" class="muted">新录像先以短段供即时回放，后台合并为约 10 分钟一条后上传；停止录制的不足 10 分钟尾段单独保存，历史本地录像会后台补传。云端保留 {{ recordingStorage.archive_retention_days }} 天；已上传的本地缓存目标为 {{ recordingStorage.local_cache_minutes }} 分钟。上传失败会保留本地文件。</p>
        <p v-else class="muted">当前使用本地录像，按 {{ recordingStorage.local_cache_minutes }} 分钟环形保留。尚未开启录像云端上传；启用 RustFS / S3 后可自动归档，并上传已有的本地录像。</p>
        <p v-if="recordingStorage.storage_mode === 's3'" class="muted">“上传现有录像”每次处理最多 100 段；有剩余时可再次点击。上传的是服务器已录制的全部摄像头录像，不受回放时间范围和下方清理范围限制。</p>
        <p v-if="recordingStorage.storage_mode === 's3' && !recordingStorage.pending_count" class="muted">当前没有待上传录像。</p>
        <p v-if="recordingStorage.unavailable_count" class="notice cleanup-warning">有 {{ formatCount(recordingStorage.unavailable_count) }} 段录像归档在其他存储配置中；请恢复对应存储配置后访问。</p>
        <p v-if="recordingStorage.last_upload_error" class="notice cleanup-warning" role="status">最近上传失败：{{ recordingStorage.last_upload_error }}。文件仍保留，请检查对象存储后重试。</p>
      </template>
      <p v-if="recordingArchiveError" class="notice cleanup-error" role="alert">{{ recordingArchiveError }}</p>
      <p v-if="recordingArchiveMessage" class="notice" :class="recordingArchiveIncomplete ? 'cleanup-warning' : 'cleanup-success'" role="status">{{ recordingArchiveMessage }}</p>
    </section>

    <details class="recording-cleanup" open>
      <summary>清理历史录像</summary>
      <p class="muted">按保留时长删除已结束的连续录像文件、录像索引和临时回放引用。正在生成事件片段所需的录像、标定和事件关联素材会保留。</p>
      <fieldset :disabled="cleaningRecordings || archivingRecordings">
        <div class="cleanup-filters">
          <label><span>清理范围</span><select v-model="cleanupScope" class="select" aria-label="录像清理范围"><option value="current">当前摄像头</option><option value="all">全部摄像头</option></select></label>
          <label v-if="cleanupScope === 'current' && !props.streamId"><span>摄像头</span><select v-model="streamId" class="select" aria-label="待清理录像的摄像头"><option v-for="stream in store.streams" :key="stream.id" :value="stream.id">{{ stream.name }}</option></select></label>
          <label><span>保留最近</span><span class="retention-input"><input v-model.number="cleanupRetainValue" class="select hours-input" type="number" min="1" :max="cleanupRetainUnit === 'hours' ? 87600 : 3650" step="1" aria-label="录像保留时长" /><select v-model="cleanupRetainUnit" class="select" aria-label="录像保留时长单位"><option value="hours">小时</option><option value="days">天</option></select></span></label>
          <button class="btn" :disabled="!validRecordingRetention || recordingPreviewLoading || (cleanupScope === 'current' && !streamId)" @click="previewRecordingCleanup">{{ recordingPreviewLoading ? '计算中…' : '预览录像清理' }}</button>
        </div>
      </fieldset>
      <p v-if="recordingCleanupError" class="notice cleanup-error" role="alert">{{ recordingCleanupError }}</p>
      <p v-if="recordingCleanupMessage" class="notice" :class="recordingCleanupIncomplete ? 'cleanup-warning' : 'cleanup-success'" role="status">{{ recordingCleanupMessage }}</p>
      <div v-if="cleaningRecordings" class="cleanup-progress" role="status">
        <p>正在清理已确认的录像：已处理 {{ formatCount(recordingCleanupProgress?.processed ?? 0) }} / {{ formatCount(recordingCleanupProgress?.total ?? 0) }} 段。请保持此页面打开。</p>
        <button class="btn" :disabled="recordingCleanupStopRequested" @click="stopRecordingCleanup">{{ recordingCleanupStopRequested ? '当前批完成后停止…' : '停止后续清理' }}</button>
      </div>
      <div v-if="recordingCleanupPreview" class="cleanup-summary">
        <strong>{{ recordingCleanupPreview.all_batches ? '预计删除' : '本批预计删除' }} {{ recordingCleanupPreview.candidates_count.toLocaleString() }} 段录像 · {{ formatBytes(recordingCleanupPreview.size_bytes) }}</strong>
        <p v-if="recordingCleanupPreview.all_batches" class="muted">确认后自动分批处理上述全部录像，显示累计进度。清理清单与时间边界已固定，执行前会复核引用和对象状态。</p>
        <p v-else-if="recordingCleanupPreview.total_candidates_count !== undefined" class="muted">按当前条件符合约 {{ recordingCleanupPreview.total_candidates_count.toLocaleString() }} 段，归档账本估算 {{ formatBytes(recordingCleanupPreview.total_size_bytes ?? 0) }}。本次只确认删除上方本批数量，执行前会复核引用和对象状态。</p>
        <p class="muted">{{ recordingCleanupPreview.stream_id ? (store.streams.find(s => s.id === recordingCleanupPreview?.stream_id)?.name || recordingCleanupPreview.stream_id) : '全部摄像头' }} · 仅删除 {{ formatDateTime(recordingCleanupPreview.before_ms) }} 之前已结束的录像。保留 {{ recordingCleanupPreview.protected_count.toLocaleString() }} 段受保护录像。</p>
        <p class="muted">预览有效至 {{ formatDateTime(recordingCleanupPreview.expires_at) }}，执行时会重新检查文件和引用；只处理本次预览。</p>
        <p v-if="recordingCleanupPreview.partial" class="cleanup-warning">本次为分批结果，完成后可再次预览，继续清理剩余录像。</p>
        <label class="cleanup-confirm"><input v-model="recordingCleanupConfirmed" type="checkbox" :disabled="cleaningRecordings || archivingRecordings" />我已确认上述范围，了解录像删除后无法恢复。</label>
        <button class="btn btn-danger" :disabled="!recordingCleanupConfirmed || !recordingCleanupPreview.candidates_count || cleaningRecordings || archivingRecordings || !validRecordingRetention" @click="cleanupRecordings">{{ cleaningRecordings ? '正在清理…' : '确认删除上述录像' }}</button>
      </div>
      <p class="muted cleanup-help">本页清理连续录像；RustFS / S3 模式同时清理对应云端对象、录像索引和本地缓存，删除失败会保留索引以便重试。告警图片和事件片段仍先通过 <RouterLink to="/database">历史数据清理</RouterLink> 清理已完成告警，再到 <RouterLink to="/storage">对象存储与媒体清理</RouterLink> 回收不再引用的素材。</p>
    </details>

  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type RecordingCleanupPreview, type RecordingStorageStatus } from '../api/client'
import { useButlerStore } from '../stores/butler'

const props = withDefaults(defineProps<{ streamId?: string; showPlaybackLink?: boolean }>(), { streamId: '', showPlaybackLink: true })
const emit = defineEmits<{ changed: [] }>()
const store = useButlerStore()
const streamId = ref(props.streamId || store.activeStreamId || store.streams[0]?.id || '')
watch(() => props.streamId, value => { if (value) streamId.value = value }, { flush: 'sync' })
const cleanupScope = ref<'current' | 'all'>(props.streamId ? 'current' : 'all')
const cleanupRetainValue = ref(7)
const cleanupRetainUnit = ref<'hours' | 'days'>('days')
const cleanupRetainHours = computed(() => cleanupRetainValue.value * (cleanupRetainUnit.value === 'days' ? 24 : 1))
const recordingCleanupPreview = ref<RecordingCleanupPreview | null>(null)
const recordingCleanupConfirmed = ref(false)
const recordingPreviewLoading = ref(false)
const cleaningRecordings = ref(false)
const recordingCleanupError = ref('')
const recordingCleanupMessage = ref('')
const recordingCleanupIncomplete = ref(false)
const recordingCleanupProgress = ref<{ processed: number; total: number } | null>(null)
const recordingCleanupStopRequested = ref(false)
const validRecordingRetention = computed(() => Number.isInteger(cleanupRetainValue.value) && cleanupRetainValue.value >= 1 && cleanupRetainHours.value <= 87600)
const recordingCleanupSignature = computed(() => `${cleanupScope.value}:${cleanupRetainValue.value}:${cleanupRetainUnit.value}:${cleanupScope.value === 'current' ? streamId.value : ''}`)
let recordingPreviewSequence = 0
let recordingCleanupActive = true
const recordingStorage = ref<RecordingStorageStatus | null>(null)
const recordingStorageLoading = ref(false)
const recordingStorageError = ref('')
const archivingRecordings = ref(false)
const recordingArchiveError = ref('')
const recordingArchiveMessage = ref('')
const recordingArchiveIncomplete = ref(false)
let recordingStorageSequence = 0
const canArchiveRecordings = computed(() => recordingStorage.value?.storage_mode === 's3' && !recordingStorageError.value && !recordingStorageLoading.value && !archivingRecordings.value && !cleaningRecordings.value && !recordingPreviewLoading.value)
function formatCount(value: number) { return Number.isFinite(value) && value >= 0 ? value.toLocaleString('zh-CN') : '—' }
function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes < 0) return '—'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1024, unit = 0
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++ }
  return `${value.toFixed(1)} ${units[unit]}`
}
async function loadRecordingStorage() {
  const sequence = ++recordingStorageSequence
  recordingStorageLoading.value = true
  recordingStorageError.value = ''
  try {
    const status = await api.getRecordingStorage()
    if (!status || !['local', 's3'].includes(status.storage_mode)) throw new Error('服务返回了未知的录像存储模式')
    if (![status.archive_retention_days, status.local_cache_minutes, status.archived_count, status.pending_count, status.unavailable_count, status.archived_bytes].every(value => Number.isSafeInteger(value) && value >= 0)) throw new Error('服务返回的录像存储统计不完整')
    if (recordingCleanupActive && sequence === recordingStorageSequence) recordingStorage.value = status
  } catch (error: any) {
    if (recordingCleanupActive && sequence === recordingStorageSequence) {
      recordingStorage.value = null
      recordingStorageError.value = `录像存储状态不可用：${error?.message || '请检查媒体服务与接口版本'}`
    }
  } finally {
    if (recordingCleanupActive && sequence === recordingStorageSequence) recordingStorageLoading.value = false
  }
}
async function archiveRecordings() {
  if (!canArchiveRecordings.value || !recordingStorage.value?.pending_count) return
  archivingRecordings.value = true
  recordingArchiveError.value = ''
  recordingArchiveMessage.value = ''
  recordingArchiveIncomplete.value = false
  invalidateRecordingPreview()
  try {
    const result = await api.archiveRecordings()
    if (!recordingCleanupActive) return
    if (!result || typeof result.partial !== 'boolean' || ![result.uploaded_count, result.failed_count, result.pending_count].every(value => Number.isSafeInteger(value) && value >= 0)) throw new Error('媒体服务返回了无效的录像补传结果')
    recordingArchiveIncomplete.value = result.failed_count > 0 || result.partial || result.pending_count > 0
    recordingArchiveMessage.value = `本批已上传 ${formatCount(result.uploaded_count)} 段，失败 ${formatCount(result.failed_count)} 段，仍待上传 ${formatCount(result.pending_count)} 段。${result.failed_count ? '上传失败的文件仍保留在本地，可检查对象存储后重试。' : ''}${result.partial || result.pending_count > 0 ? '可再次点击批量补传，继续处理剩余录像。' : ''}`
    await loadRecordingStorage()
    if (recordingCleanupActive) emit('changed')
  } catch (error: any) {
    if (recordingCleanupActive) {
      recordingArchiveError.value = `录像补传未完成：${error?.message || '请检查对象存储后重试'}。上传失败的本地文件会保留。`
      await loadRecordingStorage()
    }
  } finally {
    if (recordingCleanupActive) archivingRecordings.value = false
  }
}
function invalidateRecordingPreview() {
  recordingPreviewSequence++
  recordingCleanupPreview.value = null
  recordingCleanupConfirmed.value = false
  recordingPreviewLoading.value = false
  if (cleaningRecordings.value) { recordingCleanupStopRequested.value = true; return }
  recordingCleanupError.value = ''
  recordingCleanupMessage.value = ''
  recordingCleanupIncomplete.value = false
  recordingCleanupProgress.value = null
}
watch(recordingCleanupSignature, invalidateRecordingPreview, { flush: 'sync' })
async function previewRecordingCleanup() {
  if (!validRecordingRetention.value || cleaningRecordings.value || archivingRecordings.value || recordingPreviewLoading.value || (cleanupScope.value === 'current' && !streamId.value)) return
  invalidateRecordingPreview()
  const sequence = recordingPreviewSequence
  const signature = recordingCleanupSignature.value
  recordingPreviewLoading.value = true
  try {
    const result = await api.previewRecordingCleanup({ retain_hours: cleanupRetainHours.value, stream_id: cleanupScope.value === 'current' ? streamId.value : '', all_batches: true })
    if (recordingCleanupActive && sequence === recordingPreviewSequence && signature === recordingCleanupSignature.value) recordingCleanupPreview.value = result
  } catch (error: any) {
    if (recordingCleanupActive && sequence === recordingPreviewSequence) recordingCleanupError.value = error?.message || '录像清理预览失败，请重试。'
  } finally {
    if (recordingCleanupActive && sequence === recordingPreviewSequence) recordingPreviewLoading.value = false
  }
}
function stopRecordingCleanup() {
  if (cleaningRecordings.value) recordingCleanupStopRequested.value = true
}
async function cleanupRecordings() {
  const plan = recordingCleanupPreview.value
  const expectedStream = cleanupScope.value === 'current' ? streamId.value : ''
  if (!plan || !recordingCleanupConfirmed.value || cleaningRecordings.value || archivingRecordings.value || !validRecordingRetention.value || !Number.isSafeInteger(plan.candidates_count) || plan.candidates_count < 1 || typeof plan.preview_token !== 'string' || !plan.preview_token || plan.retain_hours !== cleanupRetainHours.value || plan.stream_id !== expectedStream) return
  if (!Number.isFinite(plan.expires_at) || Date.now() >= plan.expires_at) { invalidateRecordingPreview(); recordingCleanupError.value = '预览已过期，请重新预览。'; return }
  invalidateRecordingPreview()
  cleaningRecordings.value = true
  recordingCleanupStopRequested.value = false
  recordingCleanupProgress.value = { processed: 0, total: plan.candidates_count }
  const totals = { deleted_count: 0, deleted_refs: 0, skipped_count: 0, failed_count: 0, freed_bytes: 0 }
  let remaining = plan.candidates_count
  let token = plan.preview_token
  let acknowledged = false
  const usedTokens = new Set<string>([token])
  const summary = () => `已删除 ${totals.deleted_count.toLocaleString()} 段录像和 ${totals.deleted_refs.toLocaleString()} 条临时引用，释放 ${formatBytes(totals.freed_bytes)}；跳过 ${totals.skipped_count.toLocaleString()} 段，失败 ${totals.failed_count.toLocaleString()} 段。`
  try {
    while (recordingCleanupActive) {
      const result = await api.cleanupRecordings({ preview_token: token, confirm: true })
      if (!recordingCleanupActive) return
      if (!result || typeof result.partial !== 'boolean' || ![result.deleted_count, result.deleted_refs, result.skipped_count, result.failed_count, result.freed_bytes].every(value => Number.isSafeInteger(value) && value >= 0)) throw new Error('媒体服务返回了无效的录像清理结果')
      const processed = result.deleted_count + result.skipped_count + result.failed_count
      if (!Number.isSafeInteger(processed) || processed > remaining) throw new Error('媒体服务返回的清理数量超出已确认清单')
      const keys = Object.keys(totals) as Array<keyof typeof totals>
      if (!keys.every(key => Number.isSafeInteger(totals[key] + result[key]))) throw new Error('媒体服务返回的清理统计超出有效范围')
      for (const key of keys) totals[key] += result[key]
      acknowledged = true
      recordingCleanupProgress.value = { processed: plan.candidates_count - remaining + processed, total: plan.candidates_count }
      recordingCleanupMessage.value = summary()
      recordingCleanupIncomplete.value = totals.failed_count > 0 || result.partial
      if (plan.all_batches !== true) {
        if (result.partial || result.next_preview_token) {
          recordingCleanupIncomplete.value = true
          recordingCleanupMessage.value += '请再次预览，继续清理剩余录像。'
        }
        break
      }
      const next = result.next_preview_token
      const nextRemaining = result.remaining_count
      if (typeof nextRemaining !== 'number' || !Number.isSafeInteger(nextRemaining) || nextRemaining < 0 || nextRemaining !== remaining - processed || processed === 0 || (next !== undefined && (typeof next !== 'string' || !next || usedTokens.has(next))) || (nextRemaining > 0) !== Boolean(next)) throw new Error('媒体服务返回了无效的续批进度，已停止后续清理')
      remaining = nextRemaining
      recordingCleanupIncomplete.value = totals.failed_count > 0 || remaining > 0 || result.partial
      if (!next) break
      if (recordingCleanupStopRequested.value) {
        recordingCleanupMessage.value += `已停止后续清理，剩余 ${remaining.toLocaleString()} 段需重新预览。`
        break
      }
      usedTokens.add(next)
      token = next
    }
    if (totals.failed_count) recordingCleanupMessage.value += '部分文件清理失败，请检查媒体服务后重新预览。'
  } catch (error: any) {
    if (recordingCleanupActive) {
      recordingCleanupIncomplete.value = true
      recordingCleanupError.value = `${error?.message || '录像清理请求失败'}。当前批可能已执行，请重新预览后核对剩余录像；不会自动重试。`
      if (acknowledged) recordingCleanupMessage.value = summary()
    }
  } finally {
    if (recordingCleanupActive) {
      await loadRecordingStorage()
      if (recordingCleanupActive) { cleaningRecordings.value = false; emit('changed') }
    }
  }
}

function formatDateTime(ms: number) { return new Date(ms).toLocaleString('zh-CN', { hour12: false }) }
onMounted(loadRecordingStorage)
onUnmounted(() => { recordingCleanupActive = false; recordingPreviewSequence++; recordingStorageSequence++ })
</script>

<style scoped>
.recording-management { min-width: 0; scroll-margin-top: 20px; container: recording-management / inline-size; }
.recording-management h3 { margin: 0; font-size: 16px; }
.recording-cleanup { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; font-size: 13px; }
.recording-storage { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; font-size: 13px; }
.recording-storage h4 { margin: 0; font-size: 15px; }
.recording-storage p { line-height: 1.7; }
.storage-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 145px), 1fr)); gap: 10px; margin: 16px 0; }
.storage-metrics > div { min-width: 0; padding: 12px; background: var(--panel-alt); border-radius: 8px; }
.storage-metrics dt { color: var(--muted); font-size: 12px; }
.storage-metrics dd { margin: 5px 0 0; font-size: 17px; font-weight: 600; }
.recording-cleanup summary { font-weight: 600; cursor: pointer; }
.recording-cleanup fieldset { border: 0; padding: 0; margin: 12px 0; min-width: 0; }
.cleanup-filters { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 175px), 1fr)); align-items: end; gap: 12px; max-width: 920px; }
.cleanup-filters label { display: flex; flex-direction: column; gap: 6px; min-width: 0; font-size: 12px; color: var(--muted); }
.cleanup-filters label > .select { width: 100%; }
.cleanup-filters .select { min-height: 40px; }
.retention-input { display: flex; align-items: center; gap: 8px; }
.hours-input { width: 100%; }
.cleanup-summary { border: 1px solid #92400e; border-radius: 8px; padding: 12px; margin-top: 12px; }
.cleanup-confirm { display: flex; align-items: flex-start; gap: 8px; margin: 12px 0; }
.cleanup-confirm input { margin-top: 3px; flex-shrink: 0; }
.cleanup-error { color: #f87171; }
.cleanup-warning { color: #fbbf24; }
.cleanup-success { color: #4ade80; }
.cleanup-help { line-height: 1.7; margin-bottom: 0; }
.cleanup-help a { color: var(--accent); }

.top-bar { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; }
.row { display: flex; gap: 8px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.select { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
.notice { margin: 10px 0; font-size: 13px; }
.muted { color: var(--muted); }
button:disabled { opacity: .45; cursor: default; }
@container recording-management (max-width: 560px) {
  .top-bar > .row { display: grid; grid-template-columns: minmax(0, 1fr); width: 100%; }
  .cleanup-filters { grid-template-columns: minmax(0, 1fr); }
  .storage-metrics { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .recording-storage, .recording-cleanup { padding: 12px; }
}
@media (max-width: 640px) {
  .top-bar > .row { width: 100%; }
  .top-bar > .row .btn { flex: 1; }
}
</style>
