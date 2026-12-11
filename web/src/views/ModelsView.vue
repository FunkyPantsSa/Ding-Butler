<template>
  <div class="models-page">
    <header class="page-header">
      <div>
        <h2>模型管理</h2>
        <p class="muted">选择模型的推理设备，并管理服务器上的模型权重。</p>
      </div>
      <button class="btn" :disabled="loading" @click="load()">{{ loading ? '刷新中…' : '刷新状态' }}</button>
    </header>

    <div v-if="error" class="message error" role="alert">{{ error }}</div>
    <div v-if="feedback" class="message success" role="status">{{ feedback }}</div>
    <div v-if="!catalog && loading" class="card muted">正在读取 Analyzer 环境与模型清单…</div>
    <div v-else-if="!catalog" class="card empty-state">
      <p>暂时无法连接模型管理服务。</p>
      <button class="btn" @click="load()">重新连接</button>
    </div>

    <template v-if="catalog">
      <section v-if="deviceDraft" class="card device-panel" aria-labelledby="device-title">
        <div class="section-heading">
          <h3 id="device-title">推理设备</h3>
          <button class="btn btn-primary" :disabled="!devicesChanged || savingDevices || reloading || submitting || hasActiveJobs" @click="saveDevices">
            {{ savingDevices ? '正在保存…' : reloading ? '正在应用…' : '保存并应用' }}
          </button>
        </div>
        <div class="device-row">
          <label for="default-inference-device">默认设备</label>
          <select id="default-inference-device" v-model="deviceDraft.default_device" class="input" :disabled="savingDevices || reloading">
            <option value="auto">{{ catalog.environment.auto_device === 'gpu' ? '部署默认（Intel 核显）' : '部署默认（自动选择）' }}</option>
            <option value="cpu">CPU</option>
            <option value="gpu" :disabled="!catalog.environment.gpu_name">Intel 核显 GPU</option>
          </select>
        </div>
        <p class="muted hint">{{ catalog.environment.gpu_name || '当前 Analyzer 未检测到可用的 Intel 核显。' }} 每个模型可覆盖默认设备。解码后端单独配置，实际推理后端可在分析服务页查看。</p>
        <RouterLink :to="{ name: 'analysis-service', hash: '#analysis-runtime' }" class="device-link">查看实际后端和检测器开关 →</RouterLink>
      </section>

      <section class="card environment" aria-labelledby="environment-title">
        <div class="section-heading">
          <h3 id="environment-title">运行环境</h3>
          <span class="badge badge-low">Analyzer 服务器</span>
        </div>
        <div class="profile-row">
          <label for="model-profile">下载预设</label>
          <select id="model-profile" v-model="profile" class="input" :disabled="submitting" @change="load()">
            <option value="auto">自动选择（根据服务器系统）</option>
            <option v-for="preset in catalog.profiles" :key="preset.id" :value="preset.id">{{ preset.label }}</option>
          </select>
        </div>
        <details class="profile-details">
          <summary>推理后端与预设说明</summary>
        <dl class="environment-grid">
          <div><dt>操作系统 / 架构</dt><dd>{{ catalog.environment.system }} / {{ catalog.environment.architecture }}</dd></div>
          <div><dt>可用推理后端</dt><dd>{{ catalog.environment.providers.join(' · ') || '尚未检测到' }}</dd></div>
          <div class="directory"><dt>权重保存目录</dt><dd><code>{{ catalog.environment.model_dir }}</code></dd></div>
        </dl>
        <p class="muted hint">{{ selectedDescription }} 预设选择基于服务器，和浏览器所在电脑无关；切换预设不会改变服务器系统或推理后端。macOS 预设使用 FP32 权重；Linux / Windows 预设使用较小的 UINT8 量化姿态权重，量化可能影响识别精度，切换后请验证实际效果。需要全精度权重时，可选择「通用 · FP32」预设。</p>
        </details>
      </section>

      <div class="section-heading download-toolbar">
        <div>
          <h3>模型权重</h3>
          <p class="muted hint">{{ installedCount }} / {{ catalog.models.length }} 个模型文件已安装。下载完成并重载分析会话后生效。</p>
        </div>
        <button class="btn btn-primary" :disabled="loading || submitting || reloading || !missingModels.length" @click="downloadMissing">
          {{ submitting ? '正在提交…' : missingModels.length ? `下载缺失权重（${missingModels.length}）` : hasActiveJobs ? '下载任务进行中…' : '可下载权重已安装' }}
        </button>
      </div>

      <div class="model-grid" :aria-busy="loading">
        <article v-for="model in catalog.models" :key="model.id" class="card model-card">
          <div class="section-heading">
            <h4>{{ model.name }}</h4>
            <span :class="['badge', model.installed ? 'badge-ok' : model.downloadable ? 'badge-medium' : 'badge-low']">{{ model.installed ? '已安装' : model.downloadable ? '未安装' : '手动准备' }}</span>
          </div>
          <p class="description">{{ model.description }}</p>
          <div v-if="deviceDraft" class="device-row">
            <label :for="'inference-device-' + model.id">推理设备</label>
            <select :id="'inference-device-' + model.id" v-model="deviceDraft.model_devices[model.id]" class="input" :disabled="savingDevices || reloading">
              <option value="auto">跟随默认设备</option>
              <option value="cpu">CPU</option>
              <option value="gpu" :disabled="!catalog.environment.gpu_name">Intel 核显 GPU</option>
            </select>
          </div>
          <dl class="model-details">
            <div><dt>文件</dt><dd><code>{{ model.filename }}</code></dd></div>
            <div v-if="model.variant"><dt>目标版本</dt><dd>{{ model.variant }}</dd></div>
            <div v-if="model.installed_variant"><dt>已安装版本</dt><dd>{{ model.installed_variant }}</dd></div>
            <div v-if="model.installed || model.downloadable"><dt>{{ model.installed ? '本地大小' : '下载大小' }}</dt><dd>{{ formatBytes(model.installed ? model.size_bytes : model.download_size_bytes) }}</dd></div>
            <div v-if="model.license"><dt>许可</dt><dd>{{ model.license }}</dd></div>
          </dl>
          <details v-if="model.source || model.sha256" class="source-details">
            <summary>下载来源与校验</summary>
            <p v-if="model.source"><a v-if="safeSource(model.source)" :href="safeSource(model.source)" target="_blank" rel="noopener noreferrer">{{ model.source }}</a><span v-else>{{ model.source }}</span></p>
            <p v-if="model.sha256"><strong>SHA-256</strong><br /><code>{{ model.sha256 }}</code></p>
          </details>
          <p v-if="!model.downloadable" class="muted hint">{{ model.manual_reason || '此模型暂未提供兼容的公开下载源，请自行准备后放入模型目录。' }}</p>

          <div v-if="latestJob(model.id)" class="job-status" aria-live="polite">
            <div class="section-heading progress-heading">
              <span :class="{ 'job-error': latestJob(model.id)!.status === 'failed' }">{{ statusLabel(latestJob(model.id)!.status) }}</span>
              <span v-if="isActive(latestJob(model.id)!) && latestJob(model.id)!.total_bytes > 0">{{ percent(latestJob(model.id)!) }}%</span>
            </div>
            <progress v-if="isActive(latestJob(model.id)!)" :value="latestJob(model.id)!.total_bytes > 0 ? latestJob(model.id)!.downloaded_bytes : undefined" :max="latestJob(model.id)!.total_bytes || 1" :aria-label="model.name + '下载进度'" />
            <div v-if="isActive(latestJob(model.id)!)" class="muted hint">{{ formatBytes(latestJob(model.id)!.downloaded_bytes) }} / {{ formatBytes(latestJob(model.id)!.total_bytes) }}</div>
            <p v-if="latestJob(model.id)!.error" class="job-error hint">{{ latestJob(model.id)!.error }}</p>
          </div>

          <button v-if="model.downloadable" class="btn model-action" :class="{ 'btn-primary': !model.installed }" :disabled="loading || submitting || reloading || modelBusy(model.id)" @click="downloadModel(model)">
            {{ modelBusy(model.id) ? '下载任务进行中…' : model.installed ? (model.installed_variant && model.installed_variant !== model.variant ? '切换为所选权重' : '重新下载') : latestJob(model.id)?.status === 'failed' ? '重试下载' : '下载权重' }}
          </button>
        </article>
      </div>

      <section class="card reload-panel" aria-labelledby="reload-title">
        <div>
          <h3 id="reload-title">应用已安装权重</h3>
          <p class="muted hint">重载会短暂中断正在运行的分析会话，直播与录像继续运行。手动关闭分析的摄像头不会被开启。</p>
        </div>
        <button class="btn" :disabled="loading || savingDevices || reloading || submitting || hasActiveJobs || !installedCount" @click="reloadModels()">{{ reloading ? '正在重载…' : '重载分析会话' }}</button>
      </section>
      <p class="muted hint">权重下载到 Analyzer 服务器，不会保存到浏览器。模型已安装仅表示文件存在；实际识别能力还取决于模型加载、检测器开关与摄像头输入。</p>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { api, type AnalyzerModel, type AnalyzerModelDevices, type AnalyzerModelsResponse, type ModelDownloadJob, type ModelProfile } from '../api/client'

const catalog = ref<AnalyzerModelsResponse | null>(null)
const profile = ref<ModelProfile>('auto')
const loading = ref(false)
const submitting = ref(false)
const reloading = ref(false)
const savingDevices = ref(false)
const deviceDraft = ref<AnalyzerModelDevices | null>(null)
const error = ref('')
const feedback = ref('')
const pendingModels = ref<string[]>([])
let generation = 0
let disposed = false
let pollTimer: ReturnType<typeof setTimeout> | undefined
let loadController: AbortController | undefined
const actionControllers = new Set<AbortController>()

const installedCount = computed(() => catalog.value?.models.filter(model => model.installed).length || 0)
const hasActiveJobs = computed(() => !!catalog.value?.jobs.some(isActive))
const missingModels = computed(() => catalog.value?.models.filter(model => model.downloadable && !model.installed && !modelBusy(model.id)) || [])
const selectedDescription = computed(() => catalog.value?.profiles.find(item => item.id === catalog.value?.selected_profile)?.description || '')
const devicesChanged = computed(() => {
  const saved = catalog.value?.devices
  const draft = deviceDraft.value
  if (!saved || !draft) return false
  return saved.default_device !== draft.default_device || catalog.value!.models.some(
    model => (saved.model_devices[model.id] || 'auto') !== (draft.model_devices[model.id] || 'auto'),
  )
})

function updateDeviceDraft(response: AnalyzerModelsResponse) {
  deviceDraft.value = response.devices ? {
    default_device: response.devices.default_device,
    model_devices: Object.fromEntries(response.models.map(model => [model.id, response.devices!.model_devices[model.id] || 'auto'])),
  } : null
}

function isActive(job: ModelDownloadJob) {
  return ['queued', 'downloading', 'verifying'].includes(job.status)
}

function latestJob(modelId: string) {
  return catalog.value?.jobs.filter(job => job.model_id === modelId)
    .reduce<ModelDownloadJob | undefined>((latest, job) => !latest || job.created_at >= latest.created_at ? job : latest, undefined)
}

function modelBusy(modelId: string) {
  return pendingModels.value.includes(modelId) || !!catalog.value?.jobs.some(job => job.model_id === modelId && isActive(job))
}

function messageOf(cause: unknown, fallback: string) {
  const message = cause instanceof Error ? cause.message : String(cause || '')
  try {
    const parsed = JSON.parse(message)
    return typeof parsed.error === 'string' ? parsed.error : message || fallback
  } catch {
    return message || fallback
  }
}

function schedulePoll() {
  clearTimeout(pollTimer)
  if (!disposed && hasActiveJobs.value) pollTimer = setTimeout(() => load(true), 1800)
}

async function load(silent = false) {
  if (disposed) return
  clearTimeout(pollTimer)
  loadController?.abort()
  const controller = new AbortController()
  loadController = controller
  const requestGeneration = ++generation
  if (!silent) loading.value = true
  try {
    const response = await api.getAnalyzerModels(profile.value, controller.signal)
    if (disposed || requestGeneration !== generation) return
    if (!devicesChanged.value && !savingDevices.value) updateDeviceDraft(response)
    catalog.value = response
    error.value = ''
  } catch (cause) {
    if (disposed || requestGeneration !== generation || controller.signal.aborted) return
    error.value = messageOf(cause, '读取模型状态失败，请检查 Analyzer 服务并重试。')
  } finally {
    if (!disposed && requestGeneration === generation) {
      loading.value = false
      schedulePoll()
    }
  }
}

async function startDownload(models: AnalyzerModel[], force = false) {
  if (disposed || submitting.value || reloading.value || !models.length) return
  const selectedProfile = profile.value
  const controller = new AbortController()
  actionControllers.add(controller)
  submitting.value = true
  pendingModels.value = models.map(model => model.id)
  feedback.value = ''
  error.value = ''
  try {
    const response = await api.downloadAnalyzerModels(selectedProfile, pendingModels.value, force, controller.signal)
    if (disposed) return
    if (catalog.value) {
      const ids = new Set(response.jobs.map(job => job.id))
      catalog.value.jobs = [...catalog.value.jobs.filter(job => !ids.has(job.id)), ...response.jobs]
    }
    feedback.value = response.jobs.length
      ? '下载任务已提交。可以离开此页面，稍后回来查看进度。'
      : '所选权重已安装，无需重复下载。'
    await load(true)
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) {
      const message = messageOf(cause, '提交下载任务失败，请重试。')
      // Recover tasks accepted by the server if the response was lost.
      await load(true)
      if (!disposed) error.value = message
    }
  } finally {
    actionControllers.delete(controller)
    if (!disposed) {
      pendingModels.value = []
      submitting.value = false
      schedulePoll()
    }
  }
}

function downloadMissing() {
  return startDownload(missingModels.value)
}

function downloadModel(model: AnalyzerModel) {
  if (!model.downloadable || modelBusy(model.id)) return
  if (model.installed && !window.confirm(`将重新下载并替换服务器上的 ${model.filename}。当前文件会在新权重校验成功后替换，是否继续？`)) return
  return startDownload([model], model.installed)
}

async function saveDevices() {
  if (!deviceDraft.value || savingDevices.value || reloading.value || hasActiveJobs.value) return
  const controller = new AbortController()
  actionControllers.add(controller)
  savingDevices.value = true
  error.value = ''
  feedback.value = ''
  try {
    const saved = await api.saveAnalyzerModelDevices(deviceDraft.value, controller.signal)
    if (disposed || !catalog.value) return
    catalog.value.devices = saved
    updateDeviceDraft(catalog.value)
    await reloadModels(true)
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) error.value = messageOf(cause, '保存推理设备失败，请重试。')
  } finally {
    actionControllers.delete(controller)
    if (!disposed) savingDevices.value = false
  }
}

async function reloadModels(devicesSaved = false) {
  if (disposed || reloading.value || submitting.value || hasActiveJobs.value) return
  const controller = new AbortController()
  actionControllers.add(controller)
  reloading.value = true
  error.value = ''
  feedback.value = ''
  try {
    const response = await api.reloadAnalyzerModels(controller.signal)
    if (disposed) return
    if (!response.ok || response.failed.length) {
      error.value = `${devicesSaved ? '推理设备已保存。' : ''}部分分析会话重载失败：${response.failed.map(item => `${item.stream_id}：${item.error}`).join('；') || '请检查 Analyzer 服务状态。'}`
    } else {
      feedback.value = (devicesSaved ? '推理设备已保存。' : '') + (response.reloaded ? `已重载 ${response.reloaded} 个分析会话。` : '当前没有正在运行的分析会话，下次开启分析时生效。')
    }
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) error.value = (devicesSaved ? '推理设备已保存。' : '') + messageOf(cause, '重载失败，请检查服务状态后重试。')
  } finally {
    actionControllers.delete(controller)
    if (!disposed) reloading.value = false
  }
}

function formatBytes(value: number) {
  if (!Number.isFinite(value) || value < 0) return '未知'
  if (!value) return '0 B'
  if (value < 1024) return `${value} B`
  const units = ['KiB', 'MiB', 'GiB']
  let size = value / 1024
  let unit = 0
  while (size >= 1024 && unit < units.length - 1) { size /= 1024; unit++ }
  return `${size.toFixed(1)} ${units[unit]}`
}

function safeSource(value: string) {
  try { const url = new URL(value); return url.protocol === 'https:' ? url.href : undefined } catch { return undefined }
}

function percent(job: ModelDownloadJob) {
  return Math.min(100, Math.max(0, Math.floor(job.downloaded_bytes / job.total_bytes * 100)))
}

function statusLabel(status: ModelDownloadJob['status']) {
  return { queued: '排队中', downloading: '正在下载', verifying: '正在校验权重', completed: '下载完成，请重载分析会话', failed: '下载失败，可重试' }[status]
}

onMounted(() => load())
onUnmounted(() => {
  disposed = true
  generation++
  clearTimeout(pollTimer)
  loadController?.abort()
  actionControllers.forEach(controller => controller.abort())
})
</script>

<style scoped>
.models-page { display: flex; flex-direction: column; gap: 20px; max-width: 1320px; }
h2, h3, p { margin: 0; }
h3 { font-size: 17px; }
.page-header, .section-heading, .reload-panel { display: flex; align-items: center; justify-content: space-between; gap: 14px; flex-wrap: wrap; }
.page-header p { margin-top: 5px; font-size: 13px; }
.muted, dt { color: var(--muted); }
.hint { font-size: 12px; line-height: 1.7; }
.message { padding: 12px 14px; border-radius: 8px; font-size: 13px; overflow-wrap: anywhere; }
.error { background: rgba(239,68,68,.12); border: 1px solid var(--danger); color: var(--danger); }
.success { background: rgba(34,197,94,.1); border: 1px solid var(--ok); color: var(--ok); }
.environment-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 14px 24px; margin: 16px 0; font-size: 13px; }
.environment-grid dt { font-size: 12px; margin-bottom: 4px; }
dd { margin: 0; overflow-wrap: anywhere; }
.directory { grid-column: 1 / -1; }
.profile-row { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; margin-bottom: 8px; font-size: 13px; }
.device-panel { display: flex; flex-direction: column; gap: 12px; }
.device-row { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; font-size: 13px; }
.device-link { align-self: flex-start; color: var(--accent); font-size: 13px; }
.input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px 12px; min-width: 0; max-width: 100%; }
.download-toolbar h3 { margin-bottom: 4px; }
.model-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; }
.model-card { display: flex; flex-direction: column; align-items: stretch; gap: 12px; }
.model-card .section-heading { align-items: flex-start; }
.model-card h4 { flex: 1 1 170px; margin: 0; font-size: 15px; }
.description { font-size: 13px; }
.model-details { display: flex; flex-direction: column; gap: 6px; font-size: 12px; margin: 0; }
.model-details > div { display: grid; grid-template-columns: 80px minmax(0, 1fr); gap: 8px; }
.source-details { font-size: 12px; color: var(--muted); }
.source-details summary { cursor: pointer; }
.source-details p { margin-top: 8px; overflow-wrap: anywhere; }
.source-details a { color: var(--accent); text-decoration: underline; }
.job-status { display: flex; flex-direction: column; gap: 5px; padding: 10px 12px; border-radius: 8px; background: var(--bg); }
.progress-heading { font-size: 12px; }
progress { width: 100%; height: 9px; accent-color: var(--accent); }
.job-error { color: var(--danger); }
.model-action { align-self: flex-start; margin-top: auto; }
.reload-panel { align-items: flex-start; }
.reload-panel > div { flex: 1 1 260px; }
.reload-panel p { margin-top: 5px; }
.empty-state { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.btn:disabled { opacity: .55; cursor: not-allowed; }
@media (max-width: 900px) { .model-grid { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 540px) {
  .environment-grid { grid-template-columns: minmax(0, 1fr); }
  .models-page { gap: 16px; }
  .profile-row { align-items: stretch; flex-direction: column; }
  .download-toolbar { align-items: flex-start; }
  .download-toolbar .btn, .reload-panel .btn { width: 100%; }
}
.profile-details { margin-top: 12px; } .profile-details summary { cursor: pointer; color: var(--muted); }
</style>
