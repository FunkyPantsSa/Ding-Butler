<template>
  <section class="card" aria-labelledby="retention-title">
    <h3 id="retention-title">统一数据清理</h3>
    <p class="muted">按同一个截止时间清理数据库、本地媒体及临时文件、RustFS。正在写入、等待通知或剪辑的数据，及仍有引用的媒体会受到保护。</p>
    <form class="retention-policy" aria-labelledby="retention-policy-title" @submit.prevent="savePolicy">
      <h4 id="retention-policy-title">自动清理</h4>
      <div class="retention-actions">
        <label><input v-model="scheduledEnabled" type="checkbox" :disabled="busy || !policy" /> 每 5 分钟执行</label>
        <label for="scheduled-retention-hours">保留最近</label>
        <input id="scheduled-retention-hours" v-model.number="scheduledHours" type="number" min="1" max="87600" step="1" required :disabled="busy || !policy" />
        <span>小时</span>
        <button class="btn" type="submit" :disabled="busy || !policy || !policyChanged || !validRetentionHours(scheduledHours)">{{ action === 'policy' ? '正在保存…' : '保存自动清理设置' }}</button>
      </div>
      <p v-if="policy?.enabled" class="muted">已启用，保留最近 {{ policy.retain_hours }} 小时。下次计划 {{ formatTime(policy.next_run_at) }}。</p>
      <p v-else-if="policy" class="muted">统一自动清理已关闭，各模块按各自的保留设置运行。</p>
      <p v-if="policy?.last_issue" role="status" class="warning">{{ scheduleIssueLabels[policy.last_issue] || '上一轮自动清理未启动。' }}</p>
      <p v-if="policyError" role="status" class="warning">暂时无法读取自动清理设置，页面会继续尝试。</p>
    </form>
    <div class="retention-workspace">
      <section class="retention-scope" aria-labelledby="retention-manual-title">
    <h4 id="retention-manual-title">手动清理</h4>
    <form class="retention-actions" @submit.prevent="previewCleanup">
      <label for="retention-hours">保留最近</label>
      <input id="retention-hours" v-model.number="hours" type="number" min="1" max="87600" step="1" required :disabled="busy" />
      <span>小时</span>
      <button class="btn" type="submit" :disabled="!validHours || busy || job?.state === 'running'">
        {{ action === 'preview' ? '正在扫描三处数据…' : '预览清理' }}
      </button>
    </form>
    <p v-if="error" role="alert" class="warning">{{ error }}</p>
      </section>
    <div v-if="preview" class="retention-preview">
      <p>保留自 <strong>{{ formatTime(preview.before_ms) }}</strong> 起的数据。预览有效至 {{ formatTime(preview.expires_at) }}。</p>
      <div class="retention-table">
        <table>
          <thead><tr><th scope="col">位置</th><th scope="col">预计清理</th><th scope="col">预计回收</th><th scope="col">过期受保护项</th></tr></thead>
          <tbody>
            <tr><th scope="row">数据库</th><td>{{ preview.database.candidates }} 项及其关联记录</td><td>—</td><td>{{ preview.database.protected }}</td></tr>
            <tr><th scope="row">本地文件</th><td>{{ preview.local.candidates }} 个</td><td>{{ bytes(preview.local.bytes) }}</td><td>{{ preview.local.protected }}</td></tr>
            <tr v-if="preview.rustfs_active"><th scope="row">RustFS</th><td>{{ preview.rustfs.candidates }} 个</td><td>{{ bytes(preview.rustfs.bytes) }}</td><td>{{ preview.rustfs.protected }}</td></tr>
            <tr v-else><th scope="row">RustFS</th><td colspan="3">当前未配置</td></tr>
          </tbody>
        </table>
      </div>
      <p v-if="preview.rustfs_active" class="muted">包含历史版本的 RustFS 对象会暂缓，避免删除当前版本后恢复旧文件。历史版本由存储端管理。</p>
      <label class="retention-confirm"><input v-model="confirmed" type="checkbox" :disabled="busy" /> 我确认删除本次预览中的过期数据，删除后无法撤销。</label>
      <button type="button" class="btn btn-danger" :disabled="busy || !confirmed || !hasCandidates || job?.state === 'running'" @click="startCleanup">确认清理</button>
    </div>
    </div>
    <div v-if="job" class="retention-job">
      <h4>{{ job.trigger === 'scheduled' ? '自动清理任务' : '手动清理任务' }} · {{ stateLabels[job.state] }}</h4>
      <p>保留最近 {{ job.retain_hours }} 小时，截止 {{ formatTime(job.before_ms) }}。</p>
      <p>已清理数据库 {{ job.database.deleted }} 项及其关联记录、本地文件 {{ job.local.deleted }} 个、RustFS 对象 {{ job.rustfs.deleted }} 个。待处理 {{ job.remaining }} 项，跳过 {{ job.skipped }} 项，失败 {{ job.failed }} 项。</p>
      <p v-if="job.state === 'running'" class="muted">关闭页面后任务仍会继续。</p>
      <p v-if="statusError" role="status" class="warning">暂时无法更新任务状态，页面会继续尝试。</p>
      <details v-if="job.issues?.length">
        <summary>查看部分失败和跳过项</summary>
        <ul><li v-for="issue in job.issues" :key="`${issue.area}/${issue.key}`">{{ areaLabels[issue.area] || issue.area }} · {{ issue.key }} · {{ reasonLabels[issue.reason] || issue.reason }}</li></ul>
      </details>
      <button v-if="canResume" class="btn" type="button" :disabled="busy" @click="resumeCleanup">继续原任务</button>
    </div>
    <p v-else-if="statusError" role="status" class="warning">暂时无法读取最近的清理任务。</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { api, type RetentionJob, type RetentionPolicy } from '../api/client'
import { formatBytes as bytes } from '../utils/format'

const hours = ref<number | string>(3)
const policy = ref<RetentionPolicy | null>(null)
const scheduledEnabled = ref(false)
const scheduledHours = ref<number | string>(3)
const policyError = ref(false)
const policyChanged = computed(() => Boolean(policy.value && (policy.value.enabled !== scheduledEnabled.value || policy.value.retain_hours !== scheduledHours.value)))
const preview = ref<RetentionJob | null>(null)
const job = ref<RetentionJob | null>(null)
const action = ref('')
const error = ref('')
const confirmed = ref(false)
const statusError = ref(false)
const busy = computed(() => Boolean(action.value))
const validRetentionHours = (value: number | string) => typeof value === 'number' && Number.isInteger(value) && value >= 1 && value <= 87600
const validHours = computed(() => validRetentionHours(hours.value))
const canResume = computed(() => ['failed', 'interrupted', 'completed_with_errors'].includes(job.value?.state || ''))
const hasCandidates = computed(() => Boolean(preview.value && (preview.value.database.candidates || preview.value.local.candidates || preview.value.rustfs.candidates)))
const stateLabels = { preview: '预览', running: '执行中', completed: '已完成', completed_with_errors: '有失败项', failed: '失败', interrupted: '已中断' }
const reasonLabels: Record<string, string> = { protected: '当前仍受保护', changed: '文件或对象已变化', protected_or_changed: '录像已变化或仍受保护', storage_error: '存储操作失败', already_missing: '文件或对象已不存在' }
const scheduleIssueLabels: Record<string, string> = { busy: '上一轮已有清理任务，已跳过该轮。', planning_failed: '上一轮未能生成候选清单，下轮将重新扫描。', start_failed: '上一轮未能启动，下轮将重试。' }
const areaLabels: Record<string, string> = { local: '本地', rustfs: 'RustFS', recording: '录像' }
const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium', timeZone: 'Asia/Shanghai', hour12: false })
const formatTime = (ms: number) => `${dateFormat.format(ms)}（北京时间）`

let poll: ReturnType<typeof setTimeout> | undefined
let reading: AbortController | undefined
let mounted = false

function clearPreview() {
  preview.value = null
  confirmed.value = false
}
watch(hours, clearPreview)

function applyPolicy(value: RetentionPolicy, syncDraft = false) {
  if (syncDraft || !policy.value || !policyChanged.value) {
    scheduledEnabled.value = value.enabled
    scheduledHours.value = value.retain_hours
  }
  policy.value = value
}

async function refreshJob(id?: string) {
  if (!mounted) return
  clearTimeout(poll)
  reading?.abort()
  const controller = new AbortController()
  reading = controller
  const [task, schedule] = await Promise.allSettled([
    id ? api.getRetention(id, controller.signal) : api.latestRetention(controller.signal),
    api.retentionPolicy(controller.signal),
  ])
  if (controller.signal.aborted || !mounted) return
  statusError.value = task.status === 'rejected'
  policyError.value = schedule.status === 'rejected'
  if (task.status === 'fulfilled') job.value = task.value
  if (schedule.status === 'fulfilled') applyPolicy(schedule.value)
  const runningID = job.value?.state === 'running' ? job.value.id : undefined
  const delay = runningID || statusError.value || policyError.value ? 2000 : 10000
  poll = setTimeout(() => { void refreshJob(runningID) }, delay)
}

async function savePolicy() {
  if (!policy.value || !policyChanged.value || !validRetentionHours(scheduledHours.value) || busy.value) return
  action.value = 'policy'
  error.value = ''
  clearTimeout(poll)
  reading?.abort()
  try {
    applyPolicy(await api.saveRetentionPolicy(scheduledEnabled.value, Number(scheduledHours.value)), true)
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '无法保存自动清理设置。'
  } finally {
    action.value = ''
    void refreshJob()
  }
}

async function previewCleanup() {
  if (!validHours.value || busy.value || job.value?.state === 'running') return
  action.value = 'preview'
  error.value = ''
  clearPreview()
  try {
    preview.value = await api.previewRetention(Number(hours.value))
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '无法预览清理。'
  } finally {
    action.value = ''
  }
}

async function startCleanup() {
  if (!preview.value || !confirmed.value || !hasCandidates.value || busy.value) return
  const id = preview.value.id
  if (Date.now() >= preview.value.expires_at) {
    clearPreview()
    error.value = '预览已过期，请重新预览。'
    return
  }
  await runCleanup(() => api.startRetention(id), 'start')
}

async function resumeCleanup() {
  if (!job.value || !canResume.value || busy.value) return
  const id = job.value.id
  await runCleanup(() => api.resumeRetention(id), 'resume')
}

async function runCleanup(execute: () => Promise<RetentionJob>, operation: string) {
  action.value = operation
  error.value = ''
  clearTimeout(poll)
  reading?.abort()
  try {
    job.value = await execute()
    clearPreview()
    void refreshJob(job.value.id)
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '清理请求未返回结果，请核对任务状态。'
    const submitted = preview.value?.id
    await refreshJob(operation === 'resume' ? job.value?.id : undefined)
    if (submitted && job.value?.id === submitted) clearPreview()
  } finally {
    action.value = ''
  }
}

onMounted(() => { mounted = true; void refreshJob() })
onUnmounted(() => { mounted = false; clearTimeout(poll); reading?.abort() })
</script>

<style scoped>
#retention-title { margin: 0 0 8px; font-size: 17px; }
h4 { margin: 0 0 10px; font-size: 15px; }
.retention-workspace { margin-top: 16px; }
.retention-actions input[type="number"] { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px; }
@media (min-width: 1150px) {
  .retention-workspace:has(.retention-preview) { display: grid; grid-template-columns: minmax(230px, 1fr) minmax(0, 2fr); gap: 18px; }
  .retention-workspace .retention-preview { margin-top: 0; padding-top: 0; border-top: 0; }
}
.retention-actions { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem; }
.retention-actions input { width: 7.5rem; }
.retention-policy, .retention-preview, .retention-job { border-top: 1px solid var(--border); margin-top: 1rem; padding-top: .75rem; }
.retention-table { overflow-x: auto; }
table { width: 100%; text-align: left; border-collapse: collapse; }
th, td { padding: .45rem .6rem; border-bottom: 1px solid var(--border); }
.retention-confirm { display: block; margin: .9rem 0; }
.warning { color: var(--danger); }
.retention-job li { overflow-wrap: anywhere; }
</style>
