<template>
  <section id="recording-management" class="card recording-management" aria-label="录像管理与上传">
    <div class="top-bar"><h3>录像管理与上传</h3><RouterLink v-if="showPlaybackLink" class="btn" to="/playback">打开录像回放</RouterLink></div>
    <section class="recording-storage" aria-label="录像存储与归档">
      <div class="top-bar"><h4>录像存储状态</h4><div class="row"><button class="btn" :disabled="recordingStorageLoading || archivingRecordings || cleaningRecordings" @click="loadRecordingStorage">{{ recordingStorageLoading ? '正在刷新…' : '刷新存储状态' }}</button><button class="btn" :disabled="!canArchiveRecordings || !recordingStorage?.pending_count" @click="archiveRecordings">{{ archivingRecordings ? '正在上传…' : '上传现有录像到 RustFS / S3' }}</button></div></div>
      <p v-if="recordingStorageError" class="notice cleanup-error" role="alert">{{ recordingStorageError }}</p>
      <p v-else-if="recordingStorageLoading && !recordingStorage" class="muted" role="status">正在读取录像存储状态…</p>
      <template v-if="recordingStorage && !recordingStorageError">
        <dl class="storage-metrics"><div><dt>录像存储</dt><dd>{{ recordingStorage.storage_mode === 's3' ? 'RustFS / S3' : '本地磁盘' }}</dd></div><template v-if="recordingStorage.storage_mode === 's3'"><div><dt>已归档录像</dt><dd>{{ formatCount(recordingStorage.archived_count) }} 段</dd></div><div><dt>待上传录像</dt><dd>{{ formatCount(recordingStorage.pending_count) }} 段</dd></div><div><dt>云端录像占用</dt><dd>{{ formatBytes(recordingStorage.archived_bytes) }}</dd></div></template><div><dt>其他存储的归档</dt><dd>{{ formatCount(recordingStorage.unavailable_count) }} 段</dd></div></dl>
        <p v-if="recordingStorage.storage_mode === 's3'" class="muted">新录像先以短段供即时回放，后台合并后上传。<template v-if="!recordingStorage.local_cache_managed_by_unified">云端单独保留 {{ recordingStorage.archive_retention_days }} 天。</template>本地缓存只回收已确认归档的录像，待上传和上传失败的文件继续保留。</p>
        <p v-else class="muted">本地磁盘保存唯一的录像副本。到期清理会同时移除录像文件和回放索引。</p>
        <form class="cleanup-filters" @submit.prevent="saveRecordingCache">
          <label><span>本地录像保留（分钟）</span><input v-model.number="cacheMinutes" type="number" min="10" max="525600" step="1" required :disabled="savingCacheMinutes" /></label>
          <button type="submit" class="btn" :disabled="savingCacheMinutes || recordingStorageLoading || !cacheMinutesChanged">{{ savingCacheMinutes ? '保存中…' : '保存保留时长' }}</button>
        </form>
        <p v-if="recordingStorage.local_cache_managed_by_unified" class="muted">统一自动清理已接管录像保留。关闭统一自动清理后，此设置生效。</p>
        <p v-if="cacheSaveError" class="notice cleanup-error" role="alert">{{ cacheSaveError }}</p>
        <p v-if="cacheSaveMessage" class="notice cleanup-success" role="status">{{ cacheSaveMessage }}</p>
        <p v-if="recordingStorage.storage_mode === 's3'" class="muted">“上传现有录像”每次处理最多 100 段；有剩余时可再次点击。上传的是服务器已录制的全部摄像头录像，不受回放时间范围和下方清理范围限制。</p>
        <p v-if="recordingStorage.storage_mode === 's3' && !recordingStorage.pending_count" class="muted">当前没有待上传录像。</p>
        <p v-if="recordingStorage.unavailable_count" class="notice cleanup-warning">有 {{ formatCount(recordingStorage.unavailable_count) }} 段录像归档在其他存储配置中；请恢复对应存储配置后访问。</p>
        <p v-if="recordingStorage.last_upload_error" class="notice cleanup-warning" role="status">最近上传失败：{{ recordingStorage.last_upload_error }}。文件仍保留，请检查对象存储后重试。</p>
      </template>
      <p v-if="recordingArchiveError" class="notice cleanup-error" role="alert">{{ recordingArchiveError }}</p>
      <p v-if="recordingArchiveMessage" class="notice" :class="recordingArchiveIncomplete ? 'cleanup-warning' : 'cleanup-success'" role="status">{{ recordingArchiveMessage }}</p>
    </section>

    <section class="recording-tasks" aria-label="录像清理后台任务">
      <div class="top-bar"><h4>录像清理任务</h4><button class="btn" :disabled="recordingJobsLoading || submittingRecordingCleanup || cancellingRecordingCleanup" @click="loadRecordingCleanupJobs">{{ recordingJobsLoading ? '正在核对…' : '刷新任务状态' }}</button></div>
      <p v-if="manualRefresh" class="muted">任务在服务器执行，点击「刷新任务状态」查看最新进度。</p>
      <p class="muted">确认后由服务器按固定清单在后台执行；可以关闭、刷新页面或切换摄像头，回来后自动读取最近 20 条任务。更改下方条件不会改变已确认的任务。</p>
      <p v-if="!recordingJobsLoaded" class="notice muted" role="status">{{ recordingJobsLoading ? '正在恢复清理任务…' : '尚未读取到清理任务状态。' }}首次成功核对前不能提交清理或上传录像。</p>
      <p v-if="recordingJobsError" class="notice cleanup-error" role="alert">{{ recordingJobsError }}</p>
      <p v-if="recordingCleanupError" class="notice cleanup-error" role="alert">{{ recordingCleanupError }}</p>
      <p v-if="submittingRecordingCleanup" class="notice muted" role="status">正在提交后台清理任务，请等待确认；不会重复提交。</p>
      <article v-if="currentRecordingCleanupJob" class="cleanup-job" :aria-busy="isActiveRecordingJob(currentRecordingCleanupJob)">
        <div class="top-bar"><strong :class="jobNeedsAttention(currentRecordingCleanupJob) || recordingJobsError ? 'cleanup-warning' : currentRecordingCleanupJob.state === 'completed' ? 'cleanup-success' : ''">{{ recordingJobsError ? '上次读取状态：' : '' }}{{ jobStateLabel(currentRecordingCleanupJob) }}</strong><code>{{ currentRecordingCleanupJob.id }}</code></div>
        <p class="muted">固定范围：{{ streamName(currentRecordingCleanupJob.stream_id) }} · 保留最近 {{ formatCount(currentRecordingCleanupJob.retain_hours) }} 小时 · 仅处理 {{ formatDateTime(currentRecordingCleanupJob.before_ms) }} 之前已结束且在预览清单内的录像。</p>
        <div class="cleanup-progress" role="status" aria-live="polite">
          <p>已处理 {{ formatCount(recordingCleanupProgress?.processed ?? 0) }} / {{ formatCount(recordingCleanupProgress?.total ?? 0) }} 段。</p>
          <progress v-if="isActiveRecordingJob(currentRecordingCleanupJob)" :value="currentRecordingCleanupJob.processed_count" :max="currentRecordingCleanupJob.total_count || 1" aria-label="录像清理进度" />
          <p>{{ jobSummary(currentRecordingCleanupJob) }}</p>
        </div>
        <p class="muted job-times">创建：{{ formatDateTime(currentRecordingCleanupJob.created_at) }} · 更新：{{ formatDateTime(currentRecordingCleanupJob.updated_at) }}<template v-if="currentRecordingCleanupJob.finished_at"> · 结束：{{ formatDateTime(currentRecordingCleanupJob.finished_at) }}</template></p>
        <p v-if="currentRecordingCleanupJob.error" class="notice cleanup-warning">{{ currentRecordingCleanupJob.error }}</p>
        <p v-if="jobNeedsAttention(currentRecordingCleanupJob)" class="notice cleanup-warning">已删除的内容无法恢复。剩余或失败的录像需重新预览后再确认，服务不会自动重试删除；服务重启后中断的任务也不会自动续跑。</p>
        <button v-if="isActiveRecordingJob(currentRecordingCleanupJob)" class="btn" :disabled="cancellingRecordingCleanup || currentRecordingCleanupJob.state === 'cancelling'" @click="stopRecordingCleanup">{{ cancellingRecordingCleanup ? '正在请求停止…' : currentRecordingCleanupJob.state === 'cancelling' ? '当前对象完成后停止…' : '停止清理任务' }}</button>
      </article>
      <p v-else-if="recordingJobsLoaded && !recordingJobsError" class="muted">最近没有录像清理任务。</p>
      <details v-if="recordingCleanupHistory.length" class="cleanup-history"><summary>最近任务历史（{{ recordingCleanupHistory.length }} 条）</summary><article v-for="job in recordingCleanupHistory" :key="job.id" class="cleanup-job"><div class="top-bar"><strong :class="jobNeedsAttention(job) ? 'cleanup-warning' : ''">{{ jobStateLabel(job) }} · {{ streamName(job.stream_id) }}</strong><code>{{ job.id }}</code></div><p>{{ jobSummary(job) }}</p><p class="muted">保留最近 {{ formatCount(job.retain_hours) }} 小时 · 固定截止 {{ formatDateTime(job.before_ms) }}</p><p class="muted job-times">创建：{{ formatDateTime(job.created_at) }} · 更新：{{ formatDateTime(job.updated_at) }} · 结束：{{ formatDateTime(job.finished_at) }}</p><p v-if="job.error" class="cleanup-warning">{{ job.error }}</p></article></details>
    </section>

    <details class="recording-cleanup" open>
      <summary>清理历史录像</summary>
      <p class="muted">按保留时长删除已结束的连续录像文件，并清理对应数据库录像索引和临时回放引用；不会清理原始检测或告警历史。正在生成事件片段所需的录像、标定和事件关联素材会保留。</p>
      <fieldset :disabled="submittingRecordingCleanup || archivingRecordings">
        <div class="cleanup-filters">
          <label><span>清理范围</span><select v-model="cleanupScope" class="select" aria-label="录像清理范围"><option value="current">当前摄像头</option><option value="all">全部摄像头</option></select></label>
          <label v-if="cleanupScope === 'current' && !props.streamId"><span>摄像头</span><select v-model="streamId" class="select" aria-label="待清理录像的摄像头"><option v-for="stream in store.streams" :key="stream.id" :value="stream.id">{{ stream.name }}</option></select></label>
          <label><span>保留最近</span><span class="retention-input"><input v-model.number="cleanupRetainValue" class="select hours-input" type="number" min="1" :max="cleanupRetainUnit === 'hours' ? 87600 : 3650" step="1" aria-label="录像保留时长" /><select v-model="cleanupRetainUnit" class="select" aria-label="录像保留时长单位"><option value="hours">小时</option><option value="days">天</option></select></span></label>
          <button class="btn" :disabled="!canPreviewRecordings || !validRecordingRetention || recordingPreviewLoading || (cleanupScope === 'current' && !streamId)" @click="previewRecordingCleanup">{{ recordingPreviewLoading ? '计算中…' : recordingCleanupSubmissionUncertain ? '重新预览核对剩余录像' : '预览录像清理' }}</button>
        </div>
      </fieldset>
      <div v-if="recordingCleanupPreview" class="cleanup-summary">
        <strong>{{ recordingCleanupPreview.all_batches ? '预计删除' : '本批预计删除' }} {{ recordingCleanupPreview.candidates_count.toLocaleString() }} 段录像 · 预计 {{ formatBytes(recordingCleanupPreview.size_bytes) }}</strong>
        <p v-if="recordingCleanupPreview.all_batches" class="muted">确认后服务器自动分批处理上述预览清单中的全部录像。清理清单与时间边界已固定，执行前会复核引用和对象状态；实际删除数量和释放空间以任务结果为准。</p>
        <p v-else-if="recordingCleanupPreview.total_candidates_count !== undefined" class="muted">按当前条件符合约 {{ recordingCleanupPreview.total_candidates_count.toLocaleString() }} 段，归档账本估算 {{ formatBytes(recordingCleanupPreview.total_size_bytes ?? 0) }}。本次只确认删除上方本批数量，执行前会复核引用和对象状态。</p>
        <p class="muted">{{ streamName(recordingCleanupPreview.stream_id) }} · 仅删除 {{ formatDateTime(recordingCleanupPreview.before_ms) }} 之前已结束的录像。保留 {{ recordingCleanupPreview.protected_count.toLocaleString() }} 段受保护录像。</p>
        <p class="muted">预览有效至 {{ formatDateTime(recordingCleanupPreview.expires_at) }}，执行时会重新检查文件和引用；只处理本次预览，跳过后来受保护的录像。</p>
        <p class="muted">数据库影响：清理成功删除录像的索引及临时回放引用；检测数据、告警历史和关联素材不在本次清理范围。</p>
        <p v-if="recordingCleanupPreview.partial" class="cleanup-warning">本次为分批结果，完成后可再次预览，继续清理剩余录像。</p>
        <label class="cleanup-confirm"><input v-model="recordingCleanupConfirmed" type="checkbox" :disabled="!canStartRecordingCleanup" />我已确认上述范围，了解录像删除后无法恢复。</label>
        <button class="btn btn-danger" :disabled="!recordingCleanupConfirmed || !recordingCleanupPreview.candidates_count || !canStartRecordingCleanup || !validRecordingRetention" @click="cleanupRecordings">{{ submittingRecordingCleanup ? '正在提交…' : '确认并后台清理上述录像' }}</button>
      </div>
      <p class="muted cleanup-help">本页清理连续录像；RustFS / S3 模式同时清理对应云端对象、录像索引和本地缓存，删除失败会保留索引以便重试。告警图片和事件片段仍先通过 <RouterLink to="/database">历史数据清理</RouterLink> 清理已完成告警，再到 <RouterLink to="/storage">对象存储与媒体清理</RouterLink> 回收不再引用的素材。</p>
    </details>

  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type RecordingCleanupJob, type RecordingCleanupPreview, type RecordingStorageStatus } from '../api/client'
import { useButlerStore } from '../stores/butler'

const props = withDefaults(defineProps<{ streamId?: string; showPlaybackLink?: boolean; manualRefresh?: boolean }>(), { streamId: '', showPlaybackLink: true, manualRefresh: false })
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
const recordingCleanupError = ref('')
const recordingCleanupJobs = ref<RecordingCleanupJob[]>([])
const recordingJobsLoaded = ref(false)
const recordingJobsLoading = ref(false)
const recordingJobsError = ref('')
const submittingRecordingCleanup = ref(false)
const cancellingRecordingCleanup = ref(false)
const recordingCleanupSubmissionUncertain = ref(false)
const activeRecordingCleanupJob = computed(() => recordingCleanupJobs.value.find(isActiveRecordingJob))
const currentRecordingCleanupJob = computed(() => activeRecordingCleanupJob.value || recordingCleanupJobs.value[0])
const recordingCleanupHistory = computed(() => recordingCleanupJobs.value.filter(job => job.id !== currentRecordingCleanupJob.value?.id))
const cleaningRecordings = computed(() => submittingRecordingCleanup.value || !!activeRecordingCleanupJob.value)
const recordingCleanupProgress = computed(() => currentRecordingCleanupJob.value ? { processed: currentRecordingCleanupJob.value.processed_count, total: currentRecordingCleanupJob.value.total_count } : null)
const canPreviewRecordings = computed(() => recordingJobsLoaded.value && !recordingJobsError.value && !cleaningRecordings.value && !archivingRecordings.value)
const canStartRecordingCleanup = computed(() => canPreviewRecordings.value && !recordingCleanupSubmissionUncertain.value)
const validRecordingRetention = computed(() => Number.isInteger(cleanupRetainValue.value) && cleanupRetainValue.value >= 1 && cleanupRetainHours.value <= 87600)
const recordingCleanupSignature = computed(() => `${cleanupScope.value}:${cleanupRetainValue.value}:${cleanupRetainUnit.value}:${cleanupScope.value === 'current' ? streamId.value : ''}`)
let recordingPreviewSequence = 0
let recordingCleanupActive = true
let recordingStorageRead: AbortController | undefined
let recordingJobsSequence = 0
let recordingJobsPollTimer: ReturnType<typeof setTimeout> | undefined
let recordingJobsReadTimer: ReturnType<typeof setTimeout> | undefined
let recordingJobsController: AbortController | undefined
let uncertainRecordingPlan: RecordingCleanupPreview | undefined
const knownJobsBeforeSubmission = new Set<string>()
const notifiedFinishedJobs = new Set<string>()
const recordingStorage = ref<RecordingStorageStatus | null>(null)
const recordingStorageLoading = ref(false)
const recordingStorageError = ref('')
const cacheMinutes = ref<number | string>('')
const savingCacheMinutes = ref(false)
const cacheSaveError = ref('')
const cacheSaveMessage = ref('')
const cacheMinutesChanged = computed(() => typeof cacheMinutes.value === 'number' && Number.isInteger(cacheMinutes.value)
  && cacheMinutes.value >= 10 && cacheMinutes.value <= 525600 && cacheMinutes.value !== recordingStorage.value?.local_cache_minutes)
const archivingRecordings = ref(false)
const recordingArchiveError = ref('')
const recordingArchiveMessage = ref('')
const recordingArchiveIncomplete = ref(false)
let recordingStorageSequence = 0
const canArchiveRecordings = computed(() => recordingStorage.value?.storage_mode === 's3' && !recordingStorageError.value && !recordingStorageLoading.value && canStartRecordingCleanup.value && !recordingPreviewLoading.value)
const jobStates = ['queued', 'running', 'cancelling', 'completed', 'completed_with_errors', 'cancelled', 'interrupted', 'failed']
function isActiveRecordingJob(job: RecordingCleanupJob) { return ['queued', 'running', 'cancelling'].includes(job.state) }
function jobStateLabel(job: RecordingCleanupJob) { return ({ queued: '排队中', running: '正在清理', cancelling: '正在停止', completed: '清理完成', completed_with_errors: '已完成，部分失败', cancelled: '已停止', interrupted: '任务已中断', failed: '任务失败' })[job.state] }
function jobNeedsAttention(job: RecordingCleanupJob) { return job.failed_count > 0 || ['completed_with_errors', 'cancelled', 'interrupted', 'failed'].includes(job.state) }
function streamName(id: string) { return id ? store.streams.find(stream => stream.id === id)?.name || id : '全部摄像头' }
function jobSummary(job: RecordingCleanupJob) { return `已删除 ${formatCount(job.deleted_count)} 段录像及其数据库索引、${formatCount(job.deleted_refs)} 条临时回放引用，实际释放 ${formatBytes(job.freed_bytes)}；跳过 ${formatCount(job.skipped_count)} 段，失败 ${formatCount(job.failed_count)} 段，剩余 ${formatCount(job.remaining_count)} 段。` }
function formatCount(value: number) { return Number.isFinite(value) && value >= 0 ? value.toLocaleString('zh-CN') : '—' }
function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes < 0) return '—'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1024, unit = 0
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++ }
  return `${value.toFixed(1)} ${units[unit]}`
}
function validateRecordingJob(job: RecordingCleanupJob) {
  const counts = job && [job.total_count, job.processed_count, job.remaining_count, job.deleted_count, job.deleted_refs, job.skipped_count, job.failed_count, job.freed_bytes]
  if (!job || typeof job.id !== 'string' || !job.id || !jobStates.includes(job.state) || typeof job.stream_id !== 'string'
    || !Number.isSafeInteger(job.retain_hours) || job.retain_hours < 1 || job.retain_hours > 87600
    || ![job.before_ms, job.created_at, job.updated_at, job.finished_at].every(value => Number.isSafeInteger(value) && value >= 0)
    || !counts.every(value => Number.isSafeInteger(value) && value >= 0)
    || job.processed_count > job.total_count || job.remaining_count !== job.total_count - job.processed_count
    || job.deleted_count + job.skipped_count + job.failed_count !== job.processed_count
    || (['completed', 'completed_with_errors'].includes(job.state) && job.remaining_count !== 0)
    || (job.state === 'completed' && job.failed_count !== 0)
    || (job.error !== undefined && typeof job.error !== 'string')) throw new Error('媒体服务返回了无效的录像清理任务统计，请刷新核对')
  return job
}
function jobMatchesPlan(job: RecordingCleanupJob, plan: RecordingCleanupPreview) { return job.stream_id === plan.stream_id && job.retain_hours === plan.retain_hours && job.before_ms === plan.before_ms && job.total_count === plan.candidates_count }
function applyRecordingJobs(items: RecordingCleanupJob[], notifyNewFinished = false) {
  const previous = new Map(recordingCleanupJobs.value.map(job => [job.id, job]))
  const merged = new Map(previous)
  const finished: string[] = []
  for (const item of items) {
    const job = validateRecordingJob(item)
    const old = previous.get(job.id)
    if (old && (old.stream_id !== job.stream_id || old.retain_hours !== job.retain_hours || old.before_ms !== job.before_ms || old.total_count !== job.total_count || old.created_at !== job.created_at)) throw new Error('清理任务的固定范围已变化，请刷新核对')
    const rank = (value: RecordingCleanupJob) => !isActiveRecordingJob(value) ? 3 : value.state === 'cancelling' ? 2 : value.state === 'running' ? 1 : 0
    if (old && (job.updated_at < old.updated_at || job.processed_count < old.processed_count || rank(job) < rank(old))) continue
    merged.set(job.id, job)
    if (!isActiveRecordingJob(job) && ((old && isActiveRecordingJob(old)) || (!old && notifyNewFinished))) finished.push(job.id)
  }
  recordingCleanupJobs.value = [...merged.values()].sort((a, b) => b.created_at - a.created_at || b.updated_at - a.updated_at || a.id.localeCompare(b.id)).slice(0, 20)
  if (recordingCleanupSubmissionUncertain.value && uncertainRecordingPlan && recordingCleanupJobs.value.some(job => !knownJobsBeforeSubmission.has(job.id) && jobMatchesPlan(job, uncertainRecordingPlan!))) {
    recordingCleanupSubmissionUncertain.value = false
    uncertainRecordingPlan = undefined
    recordingCleanupError.value = ''
  }
  if (activeRecordingCleanupJob.value && (recordingCleanupPreview.value || recordingPreviewLoading.value)) invalidateRecordingPreview()
  for (const id of finished) void refreshAfterRecordingJob(id)
}
async function refreshAfterRecordingJob(id: string) {
  if (notifiedFinishedJobs.has(id)) return
  notifiedFinishedJobs.add(id)
  await loadRecordingStorage()
  if (recordingCleanupActive) emit('changed')
}
function scheduleRecordingJobsPoll() {
  clearTimeout(recordingJobsPollTimer)
  if (!props.manualRefresh && recordingCleanupActive && !submittingRecordingCleanup.value && !cancellingRecordingCleanup.value) {
    const delay = recordingJobsError.value || recordingCleanupSubmissionUncertain.value ? 5000 : activeRecordingCleanupJob.value ? 1800 : 10000
    recordingJobsPollTimer = setTimeout(() => { recordingJobsPollTimer = undefined; return loadRecordingCleanupJobs() }, delay)
  }
}
function invalidateRecordingJobReads() {
  ++recordingJobsSequence
  clearTimeout(recordingJobsPollTimer)
  clearTimeout(recordingJobsReadTimer)
  recordingJobsController?.abort()
  recordingJobsController = undefined
  recordingJobsLoading.value = false
}
async function loadRecordingCleanupJobs() {
  if (!recordingCleanupActive || submittingRecordingCleanup.value || cancellingRecordingCleanup.value) return
  invalidateRecordingJobReads()
  const sequence = recordingJobsSequence
  const controller = new AbortController()
  recordingJobsController = controller
  let timedOut = false
  let rejectAbortedRead: () => void
  const abortedRead = new Promise<never>((_, reject) => {
    rejectAbortedRead = () => reject(new Error(timedOut ? '读取任务状态超时（12 秒）' : '读取任务状态已取消'))
    controller.signal.addEventListener('abort', rejectAbortedRead, { once: true })
  })
  const deadline = setTimeout(() => { timedOut = true; controller.abort() }, 12000)
  recordingJobsReadTimer = deadline
  recordingJobsLoading.value = true
  try {
    const response = await Promise.race([api.getRecordingCleanupJobs(controller.signal), abortedRead])
    if (!recordingCleanupActive || sequence !== recordingJobsSequence || controller.signal.aborted) return
    if (!response || !Array.isArray(response.items) || new Set(response.items.map(job => job?.id)).size !== response.items.length) throw new Error('媒体服务返回了无效的录像清理任务列表')
    applyRecordingJobs(response.items)
    recordingJobsLoaded.value = true
    recordingJobsError.value = ''
  } catch (error: any) {
    if (recordingCleanupActive && sequence === recordingJobsSequence) recordingJobsError.value = `无法核对录像清理任务：${error?.message || '请检查媒体服务'}。下方保留上次读取的状态，任务可能仍在后台运行。${props.manualRefresh ? '请手动刷新核对。' : '将自动重读，也可手动刷新。'}`
  } finally {
    clearTimeout(deadline)
    controller.signal.removeEventListener('abort', rejectAbortedRead!)
    if (recordingJobsReadTimer === deadline) recordingJobsReadTimer = undefined
    if (recordingJobsController === controller) recordingJobsController = undefined
    if (recordingCleanupActive && sequence === recordingJobsSequence) { recordingJobsLoading.value = false; scheduleRecordingJobsPoll() }
  }
}
async function loadRecordingStorage() {
  if (!recordingCleanupActive || savingCacheMinutes.value) return
  recordingStorageRead?.abort()
  const controller = new AbortController()
  recordingStorageRead = controller
  const sequence = ++recordingStorageSequence
  recordingStorageLoading.value = true
  recordingStorageError.value = ''
  try {
    const status = await api.getRecordingStorage(controller.signal)
    if (!status || !['local', 's3'].includes(status.storage_mode)) throw new Error('服务返回了未知的录像存储模式')
    if (![status.archive_retention_days, status.local_cache_minutes, status.archived_count, status.pending_count, status.unavailable_count, status.archived_bytes].every(value => Number.isSafeInteger(value) && value >= 0)) throw new Error('服务返回的录像存储统计不完整')
    if (recordingCleanupActive && sequence === recordingStorageSequence) {
      if (!recordingStorage.value || cacheMinutes.value === recordingStorage.value.local_cache_minutes) cacheMinutes.value = status.local_cache_minutes
      recordingStorage.value = status
    }
  } catch (error: any) {
    if (recordingCleanupActive && sequence === recordingStorageSequence) {
      recordingStorage.value = null
      recordingStorageError.value = `录像存储状态不可用：${error?.message || '请检查媒体服务与接口版本'}`
    }
  } finally {
    if (recordingStorageRead === controller) recordingStorageRead = undefined
    if (recordingCleanupActive && sequence === recordingStorageSequence) recordingStorageLoading.value = false
  }
}
async function saveRecordingCache() {
  const minutes = cacheMinutes.value
  if (!recordingStorage.value || !cacheMinutesChanged.value || typeof minutes !== 'number' || savingCacheMinutes.value || recordingStorageLoading.value) return
  savingCacheMinutes.value = true
  cacheSaveError.value = ''
  cacheSaveMessage.value = ''
  try {
    const policy = await api.saveRecordingCache(minutes)
    if (!recordingCleanupActive || !recordingStorage.value) return
    if (policy?.local_cache_minutes !== minutes || typeof policy.local_cache_managed_by_unified !== 'boolean') throw new Error('服务返回了无效的保留设置')
    recordingStorage.value = { ...recordingStorage.value, ...policy }
    cacheSaveMessage.value = policy.local_cache_managed_by_unified ? '已保存，等待统一自动清理关闭后启用。' : '已保存，下次自动清理生效。'
  } catch (error) {
    if (recordingCleanupActive) cacheSaveError.value = error instanceof Error ? error.message : '保存保留时长失败'
  } finally {
    if (recordingCleanupActive) savingCacheMinutes.value = false
  }
}
async function archiveRecordings() {
  if (!recordingCleanupActive || !canArchiveRecordings.value || !recordingStorage.value?.pending_count) return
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
  if (!recordingCleanupSubmissionUncertain.value) recordingCleanupError.value = ''
}
watch(recordingCleanupSignature, invalidateRecordingPreview, { flush: 'sync' })
async function previewRecordingCleanup() {
  if (!recordingCleanupActive || !validRecordingRetention.value || !canPreviewRecordings.value || recordingPreviewLoading.value || (cleanupScope.value === 'current' && !streamId.value)) return
  invalidateRecordingPreview()
  const sequence = recordingPreviewSequence
  const signature = recordingCleanupSignature.value
  recordingPreviewLoading.value = true
  try {
    const result = await api.previewRecordingCleanup({ retain_hours: cleanupRetainHours.value, stream_id: cleanupScope.value === 'current' ? streamId.value : '', all_batches: true })
    if (recordingCleanupActive && sequence === recordingPreviewSequence && signature === recordingCleanupSignature.value) {
      recordingCleanupPreview.value = result
      recordingCleanupSubmissionUncertain.value = false
      uncertainRecordingPlan = undefined
      recordingCleanupError.value = ''
    }
  } catch (error: any) {
    if (recordingCleanupActive && sequence === recordingPreviewSequence) recordingCleanupError.value = error?.message || '录像清理预览失败，请重试。'
  } finally {
    if (recordingCleanupActive && sequence === recordingPreviewSequence) recordingPreviewLoading.value = false
  }
}
async function stopRecordingCleanup() {
  const job = activeRecordingCleanupJob.value
  if (!recordingCleanupActive || !job || job.state === 'cancelling' || cancellingRecordingCleanup.value || submittingRecordingCleanup.value) return
  cancellingRecordingCleanup.value = true
  invalidateRecordingJobReads()
  recordingCleanupError.value = ''
  try {
    const result = validateRecordingJob(await api.cancelRecordingCleanupJob(job.id))
    if (!recordingCleanupActive) return
    if (result.id !== job.id) throw new Error('停止请求返回了其他任务')
    applyRecordingJobs([result])
  } catch (error: any) {
    if (recordingCleanupActive) recordingCleanupError.value = `停止请求结果未确认：${error?.message || '请求失败'}。任务可能仍在后台运行，请刷新核对；不会自动重复发送停止请求。`
  } finally {
    if (recordingCleanupActive) { cancellingRecordingCleanup.value = false; await loadRecordingCleanupJobs() }
  }
}
async function cleanupRecordings() {
  const plan = recordingCleanupPreview.value
  const expectedStream = cleanupScope.value === 'current' ? streamId.value : ''
  if (!recordingCleanupActive || !plan || !recordingCleanupConfirmed.value || !canStartRecordingCleanup.value || !validRecordingRetention.value || !Number.isSafeInteger(plan.candidates_count) || plan.candidates_count < 1 || typeof plan.preview_token !== 'string' || !plan.preview_token || plan.retain_hours !== cleanupRetainHours.value || plan.stream_id !== expectedStream) return
  if (!Number.isFinite(plan.expires_at) || Date.now() >= plan.expires_at) { invalidateRecordingPreview(); recordingCleanupError.value = '预览已过期，请重新预览。'; return }
  invalidateRecordingPreview()
  submittingRecordingCleanup.value = true
  invalidateRecordingJobReads()
  knownJobsBeforeSubmission.clear()
  recordingCleanupJobs.value.forEach(job => knownJobsBeforeSubmission.add(job.id))
  try {
    const job = validateRecordingJob(await api.startRecordingCleanupJob({ preview_token: plan.preview_token, confirm: true }))
    if (!recordingCleanupActive) return
    if (!jobMatchesPlan(job, plan)) throw new Error('媒体服务返回的任务范围与已确认预览不一致')
    applyRecordingJobs([job], true)
    recordingJobsError.value = ''
  } catch (error: any) {
    if (recordingCleanupActive) {
      recordingCleanupSubmissionUncertain.value = true
      uncertainRecordingPlan = plan
      recordingCleanupError.value = `清理任务提交结果待核对：${error?.message || '请求失联'}。任务可能已在后台执行，正在重新读取任务列表；不会自动重复提交。若未发现对应任务，请重新预览核对剩余录像后再确认。`
    }
  } finally {
    if (recordingCleanupActive) { submittingRecordingCleanup.value = false; await loadRecordingCleanupJobs() }
  }
}

function formatDateTime(ms: number) { return ms ? new Date(ms).toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false }) + '（北京时间）' : '—' }
onMounted(() => Promise.all([loadRecordingStorage(), loadRecordingCleanupJobs()]))
onUnmounted(() => { recordingCleanupActive = false; recordingPreviewSequence++; recordingStorageSequence++; recordingStorageRead?.abort(); invalidateRecordingJobReads() })
</script>

<style scoped>
.recording-management { min-width: 0; scroll-margin-top: 20px; container: recording-management / inline-size; }
.recording-management h3 { margin: 0; font-size: 16px; }
.recording-cleanup { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; font-size: 13px; }
.recording-storage { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; font-size: 13px; }
.recording-storage h4, .recording-tasks h4 { margin: 0; font-size: 15px; }
.recording-tasks { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; font-size: 13px; }
.recording-tasks p { line-height: 1.7; }
.cleanup-job { margin-top: 12px; padding: 12px; border: 1px solid var(--border); border-radius: 8px; background: var(--panel-alt); }
.cleanup-job code { overflow-wrap: anywhere; min-width: 0; }
.cleanup-job progress { width: 100%; height: 10px; accent-color: var(--accent); }
.job-times { font-size: 12px; }
.cleanup-history { margin-top: 14px; }
.cleanup-history summary { cursor: pointer; }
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
