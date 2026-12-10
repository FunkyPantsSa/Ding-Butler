<template>
  <div class="cams-page">
    <div class="card">
      <div class="top-bar">
        <div>
          <h1 class="page-title">摄像头管理</h1>
          <span class="muted">已接入 {{ store.streams.length }} 台摄像头</span>
        </div>
        <div class="row page-actions">
          <button class="btn btn-primary" @click="openAdd">+ 手动添加</button>
          <button class="btn" @click="openImport('xiaomi')">导入 / 导出</button>
          <button class="btn" @click="refreshAll">刷新</button>
        </div>
      </div>

      <p v-if="cameraError" class="err-banner" role="alert">{{ cameraError }}</p>
      <div v-if="banner" class="info-banner" role="status">{{ banner }}</div>

      <div v-if="!store.streams.length" class="muted" style="padding:36px;text-align:center">
        暂无摄像头配置，请点击右上角添加或导入。
      </div>

      <div v-if="store.streams.length" class="camera-workspace">
        <nav class="camera-index" aria-label="选择设备">
          <RouterLink v-for="cam in store.streams" :key="cam.id" :to="{ name: 'cameras', query: { stream_id: cam.id } }"
            :aria-current="selectedId === cam.id ? 'true' : undefined">
            <strong>{{ cam.name }}</strong><span class="muted">{{ cam.enabled ? cam.id : '已停用' }}</span>
          </RouterLink>
        </nav>
        <div class="cam-list">
        <article v-for="cam in store.streams" :key="cam.id" class="cam-card" :class="{ 'camera-selected': selectedId === cam.id }">
          <div class="cam-overview">
            <button class="cam-thumb" type="button" :aria-label="`查看${cam.name}看护画面`" @click="goLive(cam.id)">
              <img v-if="thumbs[cam.id]" :src="thumbs[cam.id]" :alt="`${cam.name}预览`" />
              <span v-else class="muted">点击查看画面</span>
            </button>

            <div class="cam-info">
              <div class="cam-title-row">
                <h2>{{ cam.name }}</h2>
                <span class="badge badge-low">{{ protocolTag(cam.internal_rtsp_url) }}</span>
                <span :class="['badge', cam.enabled ? 'badge-ok' : 'badge-medium']">{{ cam.enabled ? '已启用' : '已停用' }}</span>
                <span :class="['badge', cam.analysis_active ? 'badge-ok' : 'badge-low']">{{ cam.analysis_active ? '分析运行中' : '分析已停止' }}</span>
              </div>
              <div class="cam-meta muted">ID <code>{{ cam.id }}</code> · {{ modeLabel(cam.mode) }}</div>
              <div class="cam-summary">
                <span class="muted">{{ streamSummary(cam) }}</span>
                <span v-if="cam.calibration_stale" class="calibration-warning">标定待更新</span>
                <span v-else class="muted">标定 v{{ cam.calibration_version || 0 }}</span>
              </div>
            </div>

            <div class="cam-quick-actions">
              <button class="btn btn-primary mini-btn" @click="goLive(cam.id)">看护画面</button>
              <button class="btn mini-btn" :disabled="Boolean(cameraBusy)" @click="reconnect(cam.id)">{{ cameraBusy === cam.id ? '处理中…' : '重连流' }}</button>
            </div>
          </div>

          <details class="camera-settings" :open="cameraSettingsOpen[cam.id] === true" @toggle="setCameraSettingsOpen(cam.id, $event)">
            <summary>
              <span class="settings-summary-title"><strong>摄像头设置</strong><span class="muted">接入、云台与分析参数</span></span>
              <span class="settings-toggle-text">{{ cameraSettingsOpen[cam.id] ? '收起设置' : '展开设置' }} <span aria-hidden="true">{{ cameraSettingsOpen[cam.id] ? '−' : '+' }}</span></span>
            </summary>
            <div v-if="cameraSettingsOpen[cam.id] === true" class="camera-settings-content">
              <section class="connection-settings" :aria-label="`${cam.name}设备与连接`">
                <div class="settings-group-heading"><h3>设备与连接</h3><span class="muted">接入配置、值守模式与云台管理</span></div>
                <dl class="connection-details">
                  <div><dt>视频源</dt><dd><code>{{ sourceSummary(cam) }}</code></dd></div>
                  <div v-if="cam.mi_device_id"><dt>米家设备 DID</dt><dd><code>{{ cam.mi_device_id }}</code></dd></div>
                </dl>
                <div class="device-settings-row">
                  <label class="mode-field"><span>值守模式</span><select :value="cam.mode" class="select-sm" @change="changeMode(cam.id, ($event.target as HTMLSelectElement).value)">
                    <option value="home">在家照护</option><option value="away">无人值守</option><option value="pet">宠物模式</option><option value="night">夜间加强</option>
                  </select></label>
                  <button class="btn mini-btn" @click="toggleEnabled(cam)">{{ cam.enabled ? '停用摄像头' : '启用摄像头' }}</button>
                </div>
                <div class="device-actions">
                  <button class="btn mini-btn" @click="openEdit(cam)">重命名 / 接入配置</button>
                  <button class="btn mini-btn" @click="openPresets(cam)">预置位管理</button>
                  <button class="btn mini-btn" @click="goCalibrate(cam.id)">区域标定</button>
                  <button class="btn btn-danger mini-btn delete-camera" :disabled="Boolean(cameraBusy)" @click="removeCam(cam)">删除摄像头</button>
                </div>
              </section>
              <CameraAnalysisSettings :stream="cam" @changed="onCameraSettingsChanged" />
              <section v-if="isXiaomi(cam)" class="relay-settings-link">
                <div><h3>小米拉流与中转</h3><p class="muted">查看 go2rtc 转换详情，调整源流清晰度、镜头通道与 Hub 子设备。</p></div>
                <RouterLink :to="{ name: 'stream-relay', query: { stream_id: cam.id } }" class="btn mini-btn">打开中转设置 →</RouterLink>
              </section>
            </div>
          </details>
        </article>
        </div>
      </div>
    </div>

    <!-- 添加 / 重命名 / 配置弹窗 -->
    <div v-if="editModal" class="modal-mask" v-escape-dismiss="closeEdit" @click.self="closeEdit">
      <div class="modal-card" role="dialog" aria-modal="true" aria-label="摄像头配置">
        <div class="top-bar">
          <strong>{{ isEditing ? '重命名与配置摄像头' : '手动添加摄像头' }}</strong>
          <button class="btn" :disabled="savingCamera" @click="closeEdit">关闭</button>
        </div>
        <form novalidate @submit.prevent="saveEdit">
          <fieldset class="camera-form-fields" :disabled="savingCamera">
            <div class="form-grid">
              <label v-if="!isEditing" class="field">
                <span class="muted">接入方式</span>
                <select v-model="sourceMode" class="input">
                  <option value="hikvision">海康威视（IP、账号、密码）</option>
                  <option value="url">自定义视频源</option>
                </select>
              </label>
              <label class="field" :class="{ 'full-field': isEditing }">
                <span class="muted">摄像头名称{{ sourceMode === 'hikvision' && !isEditing ? '（可选）' : '' }}</span>
                <input v-model.trim="editForm.name" placeholder="如 客厅摄像头" class="input" :required="sourceMode === 'url' || isEditing" />
              </label>
              <template v-if="sourceMode === 'hikvision'">
                <label class="field full-field">
                  <span class="muted">相机 IP</span>
                  <input v-model.trim="hikvisionForm.ip" placeholder="填写相机的 IP 地址" class="input" spellcheck="false" required />
                </label>
                <label class="field">
                  <span class="muted">相机用户名</span>
                  <input v-model.trim="hikvisionForm.username" placeholder="如 admin" class="input" autocomplete="off" required />
                </label>
                <label class="field">
                  <span class="muted">相机密码</span>
                  <input v-model="hikvisionForm.password" type="password" class="input" autocomplete="new-password" required />
                </label>
              </template>
              <template v-else>
                <label class="field full-field">
                  <span class="muted">视频源地址（rtsp:// / xiaomi:// / 本地视频路径 / mock://）</span>
                  <input v-model="editForm.internal_rtsp_url" class="input" :required="!isEditing" />
                </label>
                <label class="field">
                  <span class="muted">米家设备 DID（可选）</span>
                  <input v-model="editForm.mi_device_id" placeholder="填写设备 DID" class="input" />
                </label>
              </template>
            </div>
            <details class="camera-form-advanced">
              <summary>高级设置</summary>
              <div class="form-grid">
                <template v-if="sourceMode === 'hikvision'">
                  <label class="field">
                    <span class="muted">RTSP 端口</span>
                    <input v-model.number="hikvisionForm.port" type="number" min="1" max="65535" step="1" class="input" />
                  </label>
                  <label class="field">
                    <span class="muted">通道</span>
                    <input v-model.number="hikvisionForm.channel" type="number" min="1" max="999" step="1" class="input" />
                  </label>
                  <label class="field">
                    <span class="muted">码流</span>
                    <select v-model="hikvisionForm.stream" class="input">
                      <option value="01">主码流</option>
                      <option value="02">子码流</option>
                    </select>
                  </label>
                </template>
                <label v-if="isEditing || sourceMode === 'url'" class="field">
                  <span class="muted">流 ID</span>
                  <input v-model.trim="editForm.id" :disabled="isEditing" class="input" required />
                </label>
                <label class="field">
                  <span class="muted">值守模式</span>
                  <select v-model="editForm.mode" class="input">
                    <option value="home">在家照护</option>
                    <option value="away">无人值守</option>
                    <option value="pet">宠物模式</option>
                    <option value="night">夜间加强</option>
                  </select>
                </label>
              </div>
            </details>
            <p v-if="editError" class="err-banner" role="alert">{{ editError }}</p>
            <div class="row camera-form-actions">
              <label class="muted" style="font-size:13px">
                <input type="checkbox" v-model="editForm.enabled" /> 启用摄像头
              </label>
              <button class="btn btn-primary" type="submit">{{ savingCamera ? '处理中…' : isEditing ? '保存配置' : '添加摄像头' }}</button>
            </div>
          </fieldset>
        </form>
      </div>
    </div>

    <!-- 导入中心弹窗（米家 / 局域网 / 批量 JSON） -->
    <div v-if="importModal" class="modal-mask" v-escape-dismiss="() => { importModal = false }" @click.self="importModal = false">
      <div class="modal-card modal-wide" role="dialog" aria-modal="true" aria-label="摄像头导入与配置备份">
        <div class="top-bar">
          <strong>摄像头导入与配置备份</strong>
          <button class="btn" @click="importModal = false">关闭</button>
        </div>
        <div class="row import-tabs" style="margin-bottom:14px">
          <button :class="['btn', importTab === 'xiaomi' ? 'btn-primary' : '']" @click="openImport('xiaomi')">米家账号导入</button>
          <button :class="['btn', importTab === 'lan' ? 'btn-primary' : '']" @click="openImport('lan')">局域网扫描</button>
          <button :class="['btn', importTab === 'batch' ? 'btn-primary' : '']" @click="openImport('batch')">批量 JSON 导入/导出</button>
        </div>

        <div v-if="importTab === 'xiaomi'">
          <div class="row" style="justify-content:space-between;margin-bottom:10px">
            <span class="muted" style="font-size:13px">
              {{ miCreds.configured ? `已登录账号 ${miCreds.user_id}` : '尚未登录小米账号' }}
            </span>
            <div class="row">
              <button class="btn mini-btn" @click="loadMiDevices">{{ miLoading ? '加载中...' : '刷新设备列表' }}</button>
              <RouterLink to="/settings" class="btn mini-btn">去登录 / 切换账号</RouterLink>
            </div>
          </div>
          <div v-if="miErr" class="err-banner">{{ miErr }}</div>
          <div class="sub-list">
            <div v-for="d in miDevices" :key="d.did" class="sub-item">
              <div>
                <strong>{{ d.name }}</strong>
                <span :class="['badge', d.isOnline ? 'badge-ok' : 'badge-low']" style="margin-left:6px">
                  {{ d.isOnline ? '在线' : '离线' }}
                </span>
                <div class="muted" style="font-size:12px">{{ d.model }} · {{ d.localip || '未知IP' }} · did={{ d.did }}</div>
              </div>
              <button
                class="btn mini-btn"
                :class="isImported(`mi_${d.did}`) ? '' : 'btn-primary'"
                @click="importMiOne(d)"
              >{{ isImported(`mi_${d.did}`) ? '重新同步' : '一键导入' }}</button>
            </div>
          </div>
        </div>

        <div v-if="importTab === 'lan'">
          <div class="row" style="justify-content:space-between;margin-bottom:10px">
            <span class="muted" style="font-size:13px">通过 miio UDP 与 ARP OUI 扫描局域网摄像设备</span>
            <button class="btn mini-btn" @click="scanLAN">{{ lanLoading ? '扫描中...' : '重新扫描' }}</button>
          </div>
          <div class="sub-list">
            <div v-for="c in lanDevices" :key="c.ip" class="sub-item">
              <div>
                <strong>{{ c.ip }}</strong> <span class="badge badge-low">{{ c.vendor }}</span>
                <div class="muted" style="font-size:12px">MAC: {{ c.mac || '-' }} · 来源: {{ c.source }}</div>
              </div>
              <button class="btn btn-primary mini-btn" @click="importLanOne(c)">填充并导入</button>
            </div>
            <div v-if="!lanLoading && !lanDevices.length" class="muted" style="font-size:13px">未发现新设备</div>
          </div>
        </div>

        <div v-if="importTab === 'batch'" class="batch-box">
          <div class="row" style="justify-content:space-between">
            <span class="muted" style="font-size:13px">导出或粘贴摄像头配置 JSON（含预置位）</span>
            <button class="btn mini-btn" @click="exportBackup">导出当前配置 JSON</button>
          </div>
          <p v-if="batchError" role="alert" class="batch-error">{{ batchError }}</p>
          <textarea aria-label="摄像头配置 JSON" v-model="batchJson" @input="batchError = ''" rows="9" class="textarea" placeholder='{"streams":[{"id":"cam2","name":"玄关","internal_rtsp_url":"mock://cam2","mode":"away"}]}'></textarea>
          <div class="row" style="justify-content:flex-end">
            <button class="btn btn-primary" :disabled="importingBatch || !batchJson.trim()" @click="runBatchImport">执行批量导入</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 预置位管理弹窗 -->
    <div v-if="presetCam" class="modal-mask" v-escape-dismiss="() => { presetCam = null }" @click.self="presetCam = null">
      <div class="modal-card modal-wide" role="dialog" aria-modal="true" aria-label="预置位管理">
        <div class="top-bar">
          <strong>预置位管理 · {{ presetCam.name }} ({{ presetCam.id }})</strong>
          <button class="btn" @click="presetCam = null">关闭</button>
        </div>

        <div class="preset-layout">
          <div>
            <div class="preset-preview">
              <img v-if="presetSnap" :src="presetSnap" alt="preset preview" style="width:100%;border-radius:8px;display:block" />
              <div v-else class="muted">加载画面中...</div>
            </div>
            <div v-if="isXiaomi(presetCam)" class="ptz-mini">
              <button class="btn mini-btn" @click="refreshPresetSnap">刷新画面</button>
              <button class="btn mini-btn" @click="goCalibrate(presetCam.id)">区域标定</button>
            </div>
            <div v-else class="ptz-mini">
              <button class="btn mini-btn" @click="presetPTZ('up')">▲ 上</button>
              <button class="btn mini-btn" @click="presetPTZ('left')">◀ 左</button>
              <button class="btn mini-btn" @click="presetPTZ('home')">⌖ 归位</button>
              <button class="btn mini-btn" @click="presetPTZ('right')">▶ 右</button>
              <button class="btn mini-btn" @click="presetPTZ('down')">▼ 下</button>
              <button class="btn mini-btn" @click="refreshPresetSnap">刷新画面</button>
            </div>
            <div v-if="presetMsg" class="muted" style="font-size:12px;margin-top:6px">{{ presetMsg }}</div>
          </div>

          <XiaomiPresetManager v-if="isXiaomi(presetCam)" :camera="presetCam" @pointing-changed="xiaomiPointingChanged" />
          <div v-else class="preset-right">
            <div class="preset-add">
              <input type="number" v-model.number="presetForm.preset_id" min="1" placeholder="编号" class="input" style="width:76px" />
              <input v-model="presetForm.name" placeholder="预置位名称（如 客厅全景）" class="input" style="flex:1" />
              <button class="btn btn-primary mini-btn" @click="savePreset">保存预置位</button>
            </div>
            <label class="muted" style="font-size:12px">
              <input type="checkbox" v-model="presetForm.capture_onvif" /> 同时向摄像头发送 ONVIF SetPreset 指令
            </label>

            <div class="sub-list" style="margin-top:8px">
              <div v-for="p in presets" :key="p.preset_id" class="sub-item">
                <div class="preset-name">
                  <span class="badge badge-low">#{{ p.preset_id }}</span>
                  <input
                    v-model="p.name"
                    class="rename-inline"
                    @blur="renamePreset(p)"
                    @keyup.enter="renamePreset(p)"
                  />
                </div>
                <div class="row">
                  <button class="btn mini-btn" @click="gotoPreset(p.preset_id)">转到</button>
                  <button class="btn mini-btn" @click="goCalibrate(presetCam!.id)">标定</button>
                  <button class="btn btn-danger mini-btn" @click="delPreset(p.preset_id)">删</button>
                </div>
              </div>
              <div v-if="!presets.length" class="muted" style="font-size:13px">暂无预置位，请先通过左侧云台调好角度后保存编号（如 1、2、3）。</div>
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { api, type StreamItem, type StreamPreset } from '../api/client'
import { useButlerStore } from '../stores/butler'
import CameraAnalysisSettings from '../components/CameraAnalysisSettings.vue'
import XiaomiPresetManager from '../components/XiaomiPresetManager.vue'

const router = useRouter()
const route = useRoute()
const selectedId = computed(() => store.streams.find(cam => cam.id === route.query.stream_id)?.id || store.streams[0]?.id)
const cameraBusy = ref('')
const cameraError = ref('')
let camerasMounted = true
let thumbnailSequence = 0
const store = useButlerStore()
const banner = ref('')
const thumbs = ref<Record<string, string>>({})
const cameraSettingsOpen = ref<Record<string, boolean>>({})

// Add/Edit modal
const editModal = ref(false)
const isEditing = ref(false)
const savingCamera = ref(false)
const editError = ref('')
const sourceMode = ref<'hikvision' | 'url'>('hikvision')
const editForm = ref({ id: '', name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true })
const defaultHikvision = { ip: '', username: '', password: '', port: 554, channel: 1, stream: '01' }
const hikvisionForm = ref({ ...defaultHikvision })

// Import modal
const importModal = ref(false)
const importTab = ref<'xiaomi' | 'lan' | 'batch'>('xiaomi')
const miCreds = ref<{ configured: boolean; user_id?: string }>({ configured: false })
const miDevices = ref<any[]>([])
const miLoading = ref(false)
const miErr = ref('')
const lanDevices = ref<any[]>([])
const lanLoading = ref(false)
const batchJson = ref('')
const batchError = ref('')
const importingBatch = ref(false)
let exportRevision = 0

// Preset modal
const presetCam = ref<StreamItem | null>(null)
const presets = ref<StreamPreset[]>([])
const presetSnap = ref('')
const presetMsg = ref('')
const presetForm = ref({ preset_id: 1, name: '', capture_onvif: true })

function protocolTag(url: string) {
  if (url.startsWith('xiaomi://')) return 'Xiaomi'
  if (url.startsWith('mock://')) return 'Mock'
  if (url.startsWith('rtsp://')) return 'RTSP'
  return '视频文件'
}

function isXiaomi(cam: StreamItem) {
  return cam.internal_rtsp_url.startsWith('xiaomi://')
}

function modeLabel(mode: string) {
  return ({ home: '在家照护', away: '无人值守', pet: '宠物模式', night: '夜间加强' } as Record<string, string>)[mode] || mode
}

function sourceSummary(cam: StreamItem) {
  try {
    const source = new URL(cam.internal_rtsp_url)
    source.username = ''; source.password = ''; source.search = ''; source.hash = ''
    return source.toString()
  } catch { return cam.internal_rtsp_url }
}

function streamSummary(cam: StreamItem) {
  const resolution = cam.analysis_resolution && cam.analysis_resolution !== 'original' ? cam.analysis_resolution : '原始画质'
  const fps = cam.analysis_fps ? `${cam.analysis_fps} fps` : '系统帧率'
  if (!isXiaomi(cam)) return `分析 ${resolution} · ${fps}`
  try {
    const query = new URL(cam.internal_rtsp_url).searchParams
    const subtype = query.get('subtype') || ''
    const quality = ({ '': '设备默认', hd: '高清', sd: '标清', auto: '自动' } as Record<string, string>)[subtype] || `subtype ${subtype}`
    return `源流${quality} · 分析 ${resolution} · ${fps}`
  } catch {
    return `小米拉流 · 分析 ${resolution} · ${fps}`
  }
}

function setCameraSettingsOpen(id: string, event: Event) {
  cameraSettingsOpen.value[id] = (event.currentTarget as HTMLDetailsElement).open
}

async function onCameraSettingsChanged() {
  await refreshAll()
}

function isImported(id: string) {
  return store.streams.some((s) => s.id === id)
}

async function refreshThumbs() {
  const sequence = ++thumbnailSequence
  for (const camera of store.streams) {
    if (sequence !== thumbnailSequence) return
    if (!camera.enabled) continue
    try {
      const res = await api.getSnapshot(camera.id)
      if (sequence === thumbnailSequence) thumbs.value[camera.id] = res.snapshot_url
    } catch {
      if (sequence === thumbnailSequence) delete thumbs.value[camera.id]
    }
  }
}

async function refreshAll() {
  cameraError.value = ''
  try {
    await store.loadStreams()
    void refreshThumbs()
  } catch {
    cameraError.value = '摄像头列表加载失败，请重试。'
  }
}

function openAdd() {
  isEditing.value = false
  sourceMode.value = 'hikvision'
  hikvisionForm.value = { ...defaultHikvision }
  editError.value = ''
  const id = `cam_${crypto.getRandomValues(new Uint32Array(2)).join('_')}`
  editForm.value = { id, name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true }
  editModal.value = true
}

function openEdit(cam: StreamItem) {
  const hikvision = cam.mi_device_id ? undefined : parseHikvisionSource(cam.internal_rtsp_url)
  isEditing.value = true
  sourceMode.value = hikvision ? 'hikvision' : 'url'
  hikvisionForm.value = hikvision || { ...defaultHikvision }
  editError.value = ''
  editForm.value = {
    id: cam.id,
    name: cam.name,
    internal_rtsp_url: cam.internal_rtsp_url,
    mi_device_id: cam.mi_device_id || '',
    mode: cam.mode,
    enabled: cam.enabled,
  }
  editModal.value = true
}

function closeEdit() {
  if (savingCamera.value) return
  editModal.value = false
  hikvisionForm.value = { ...defaultHikvision }
  editForm.value.internal_rtsp_url = ''
}

function cameraIP(input: string) {
  if (/^(?:0|[1-9]\d{0,2})(?:\.(?:0|[1-9]\d{0,2})){3}$/.test(input)) {
    return input.split('.').every(part => Number(part) <= 255) ? input : ''
  }
  if (!input.includes(':') || !/^(?:\[[\da-f:.]+\]|[\da-f:.]+)$/i.test(input)) return ''
  try {
    return new URL(`http://${input.startsWith('[') ? input : `[${input}]`}`).hostname
  } catch { return '' }
}

function parseHikvisionSource(source: string) {
  try {
    const url = new URL(source)
    const channel = url.pathname.match(/^\/Streaming\/channels\/([1-9]\d{0,2})(01|02)$/i)
    const ip = cameraIP(url.hostname)
    if (url.protocol !== 'rtsp:' || !channel || !ip || !url.username || !url.password || url.search || url.hash) return
    return {
      ip,
      username: decodeURIComponent(url.username),
      password: decodeURIComponent(url.password),
      port: url.port ? Number(url.port) : defaultHikvision.port,
      channel: Number(channel[1]),
      stream: channel[2],
    }
  } catch { return undefined }
}

function hikvisionSource() {
  const { ip, username, password, port, channel, stream } = hikvisionForm.value
  const host = cameraIP(ip)
  if (!host) throw new Error('请输入有效的相机 IP 地址。')
  if (!username.trim() || !password) throw new Error('请输入相机用户名和密码。')
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('RTSP 端口必须是 1–65535 的整数。')
  if (!Number.isInteger(channel) || channel < 1 || channel > 999) throw new Error('通道必须是 1–999 的整数。')
  const credentials = `${encodeURIComponent(username)}:${encodeURIComponent(password)}`
  return `rtsp://${credentials}@${host}:${port}/Streaming/channels/${channel}${stream}`
}

async function cameraFrameAvailable(id: string) {
  try {
    const signal = AbortSignal.timeout(8000)
    const { frame_url } = await api.getLiveToken(id, signal)
    if (!frame_url) return false
    const response = await fetch(frame_url, { cache: 'no-store', signal })
    await response.body?.cancel()
    return response.ok && (response.headers.get('Content-Type') || '').startsWith('image/jpeg')
  } catch { return false }
}

async function saveEdit() {
  if (savingCamera.value) return
  editError.value = ''
  const editing = isEditing.value
  const hikvision = sourceMode.value === 'hikvision'
  const form = { ...editForm.value }
  if (!/^[a-zA-Z0-9_-]{1,128}$/.test(form.id)) {
    editError.value = '流 ID 必须为 1–128 位字母、数字、下划线或连字符。'
    return
  }
  if (!editing && isImported(form.id)) {
    editError.value = '该流 ID 已存在，请修改流 ID。'
    return
  }
  if (hikvision) {
    try {
      const previous = parseHikvisionSource(form.internal_rtsp_url)
      if (JSON.stringify(previous) !== JSON.stringify(hikvisionForm.value)) {
        form.internal_rtsp_url = hikvisionSource()
      }
    } catch (error) {
      editError.value = error instanceof Error ? error.message : '相机接入参数无效。'
      return
    }
    if (!editing && !form.name) form.name = `海康摄像头 ${hikvisionForm.value.ip}`
  }
  if (!form.name) {
    editError.value = '请填写摄像头名称。'
    return
  }
  if (!editing && !form.internal_rtsp_url.trim()) {
    editError.value = '请填写视频源地址。'
    return
  }
  savingCamera.value = true
  banner.value = ''
  try {
    if (editing) await api.updateStream(form.id, form)
    else await api.createStream(form)
    if (!editing && hikvision && form.enabled) {
      const available = await cameraFrameAvailable(form.id)
      banner.value = available
        ? `已添加摄像头「${form.name}」，已获取画面。`
        : `已保存摄像头「${form.name}」，暂未收到画面。请核对相机 IP、账号密码和 RTSP 端口，然后重连流。`
    } else {
      banner.value = `已${editing ? '更新' : '添加'}摄像头「${form.name}」`
    }
  } catch {
    editError.value = '保存摄像头失败，请重试。'
    return
  } finally {
    savingCamera.value = false
  }
  if (!camerasMounted) return
  closeEdit()
  await refreshAll()
  if (camerasMounted && !editing) void router.push({ name: 'cameras', query: { stream_id: form.id } })
}

async function changeMode(id: string, mode: string) {
  await api.setMode(id, mode)
  await store.loadStreams()
}

async function toggleEnabled(cam: StreamItem) {
  await api.updateStream(cam.id, { enabled: !cam.enabled })
  await store.loadStreams()
}

async function reconnect(id: string) {
  if (cameraBusy.value) return
  cameraBusy.value = id
  banner.value = ''
  cameraError.value = ''
  try {
    await api.reconnectStream(id)
    banner.value = `已触发 ${id} 重新拉流与重建分析会话`
    await refreshAll()
  } catch {
    cameraError.value = `重连 ${id} 失败，请检查摄像头连接后重试。`
  } finally { cameraBusy.value = '' }
}

async function removeCam(cam: StreamItem) {
  if (cameraBusy.value || !window.confirm(`删除摄像头「${cam.name}」并停止这台设备的看护？`)) return
  cameraBusy.value = cam.id
  banner.value = ''
  cameraError.value = ''
  try {
    await api.deleteStream(cam.id)
    banner.value = `已删除摄像头「${cam.name}」`
    await refreshAll()
  } catch {
    cameraError.value = `无法删除摄像头「${cam.name}」，请重试。`
  } finally { cameraBusy.value = '' }
}

function goLive(id: string) {
  router.push({ name: 'live', query: { stream_id: id } })
}

function goCalibrate(id: string) {
  router.push({ name: 'calibration', query: { stream_id: id } })
}

async function openImport(tab: 'xiaomi' | 'lan' | 'batch') {
  exportRevision++
  batchError.value = ''
  importTab.value = tab
  importModal.value = true
  if (tab === 'xiaomi') await loadMiDevices()
  if (tab === 'lan') await scanLAN()
  if (tab === 'batch' && !batchJson.value) await exportBackup()
}

async function loadMiDevices() {
  miLoading.value = true
  miErr.value = ''
  try {
    miCreds.value = await api.getMiCreds()
    if (!miCreds.value.configured) {
      miDevices.value = []
      return
    }
    const res = await api.miDevices()
    miDevices.value = res.devices || []
    if (!miDevices.value.length && res.error) miErr.value = res.error
  } catch (e: any) {
    miErr.value = e?.message || '查询失败'
  } finally {
    miLoading.value = false
  }
}

async function importMiOne(d: any) {
  const uid = miCreds.value.user_id || ''
  const id = `mi_${d.did}`
  await api.createStream({
    id,
    name: d.name || d.model,
    mi_device_id: d.did,
    internal_rtsp_url: `xiaomi://${uid}:cn@${d.localip}?did=${encodeURIComponent(d.did)}&model=${encodeURIComponent(d.model)}`,
    mode: 'home',
    enabled: true,
  })
  banner.value = `已导入米家摄像头「${d.name || d.did}」`
  await refreshAll()
}

async function scanLAN() {
  lanLoading.value = true
  try {
    const res = await api.discoverCameras()
    lanDevices.value = res.cameras || []
  } finally {
    lanLoading.value = false
  }
}

function importLanOne(c: any) {
  importModal.value = false
  isEditing.value = false
  editForm.value = {
    id: c.device_id ? `cam_${c.device_id}` : `cam_${c.ip.replaceAll('.', '_')}`,
    name: `局域网摄像头 (${c.ip})`,
    internal_rtsp_url: `rtsp://${c.ip}/live/ch00_0`,
    mi_device_id: c.device_id || '',
    mode: 'home',
    enabled: true,
  }
  editModal.value = true
}

async function exportBackup() {
  const draft = batchJson.value
  const revision = ++exportRevision
  batchError.value = ''
  try {
    const data = await api.exportStreams()
    if (revision === exportRevision && batchJson.value === draft && importModal.value) {
      batchJson.value = JSON.stringify(data, null, 2)
    }
  } catch {
    if (revision === exportRevision) batchError.value = '读取配置失败，请重试。'
  }
}

async function runBatchImport() {
  if (importingBatch.value) return
  batchError.value = ''
  let streams
  try {
    const parsed = JSON.parse(batchJson.value)
    streams = Array.isArray(parsed) ? parsed : parsed?.streams
  } catch {
    batchError.value = 'JSON 格式有误，请检查括号、引号和逗号。'
    return
  }
  if (!Array.isArray(streams) || !streams.length) {
    batchError.value = '请提供至少一台摄像头的配置。'
    return
  }
  importingBatch.value = true
  try {
    const res = await api.importStreams(streams)
    importModal.value = false
    banner.value = `批量导入成功：共处理 ${res.imported} 路摄像头`
    await refreshAll()
  } catch {
    batchError.value = '导入失败，请检查配置和服务连接后重试。'
  } finally {
    importingBatch.value = false
  }
}

// Presets
async function openPresets(cam: StreamItem) {
  presetCam.value = cam
  presetMsg.value = ''
  presetSnap.value = ''
  if (!isXiaomi(cam)) {
    presets.value = []
    const res = await api.getPresets(cam.id)
    if (presetCam.value !== cam) return
    presets.value = res.presets || []
    const nextId = presets.value.reduce((m, p) => Math.max(m, p.preset_id), 0) + 1
    presetForm.value = { preset_id: nextId, name: `预置位 ${nextId}`, capture_onvif: true }
  }
  await refreshPresetSnap()
}

async function refreshPresetSnap() {
  const camera = presetCam.value
  if (!camera) return
  try {
    const s = await api.getSnapshot(camera.id)
    if (presetCam.value === camera) presetSnap.value = s.snapshot_url
  } catch {}
}

function xiaomiPointingChanged() {
  const camera = presetCam.value
  if (!camera) return
  camera.calibration_stale = true
  void store.loadStreams()
  setTimeout(() => {
    if (presetCam.value === camera) void refreshPresetSnap()
  }, 900)
}

async function presetPTZ(cmd: string) {
  if (!presetCam.value) return
  const res = await api.ptz(presetCam.value.id, cmd)
  presetMsg.value = res.message
  setTimeout(refreshPresetSnap, 700)
}

async function savePreset() {
  if (!presetCam.value || !presetForm.value.name) return
  const res = await api.upsertPreset(
    presetCam.value.id,
    presetForm.value.preset_id,
    presetForm.value.name,
    presetForm.value.capture_onvif,
  )
  presets.value = res.presets || []
  const nextId = presets.value.reduce((m, p) => Math.max(m, p.preset_id), 0) + 1
  presetForm.value = { preset_id: nextId, name: `预置位 ${nextId}`, capture_onvif: true }
  presetMsg.value = '预置位已保存'
}

async function renamePreset(p: StreamPreset) {
  if (!presetCam.value || !p.name.trim()) return
  await api.upsertPreset(presetCam.value.id, p.preset_id, p.name.trim(), false)
  presetMsg.value = `预置位 #${p.preset_id} 已重命名为「${p.name}」`
}

async function gotoPreset(pid: number) {
  if (!presetCam.value) return
  const res = await api.gotoPreset(presetCam.value.id, pid)
  presetMsg.value = res.message
  await store.loadStreams()
  setTimeout(refreshPresetSnap, 900)
}

async function delPreset(pid: number) {
  if (!presetCam.value) return
  const res = await api.deletePreset(presetCam.value.id, pid)
  presets.value = res.presets || []
}

onMounted(refreshAll)
onUnmounted(() => {
  camerasMounted = false
  thumbnailSequence++
})
</script>

<style scoped>
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 14px; gap: 8px; flex-wrap: wrap; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.info-banner { background: color-mix(in srgb, var(--accent) 12%, transparent); border: 1px solid var(--accent); padding: 8px 12px; border-radius: 8px; margin-bottom: 12px; font-size: 13px; }
.err-banner { background: rgba(239,68,68,.15); border: 1px solid var(--danger); color: var(--danger); border-radius: 8px; padding: 8px 10px; font-size: 12px; margin-bottom: 8px; }
.cams-page { min-width: 0; }
.cams-page > .card { container: cameras / inline-size; }
.top-bar > div, .top-bar > strong, .row > strong { min-width: 0; overflow-wrap: anywhere; }
.info-banner, .err-banner, .sub-item, .preset-right, .preset-layout { overflow-wrap: anywhere; }
.camera-index { display: none; }
@container cameras (min-width: 840px) {
  .camera-workspace { display: grid; grid-template-columns: minmax(180px, 1fr) minmax(0, 3fr); gap: 14px; align-items: start; }
  .camera-index { display: grid; gap: 4px; }
  .camera-index a { display: grid; gap: 2px; padding: 10px; border: 1px solid var(--border); border-radius: 8px; overflow-wrap: anywhere; }
  .camera-index a[aria-current], .camera-index a:hover { background: var(--selected); color: var(--accent); }
  .cam-card:not(.camera-selected) { display: none; }
  .cam-overview { grid-template-columns: 150px minmax(0, 1fr); }
  .cam-quick-actions { grid-column: 1 / -1; max-width: none; }
}
.cam-list { display: flex; flex-direction: column; gap: 12px; }
.cam-card { min-width: 0; background: var(--panel-alt); border: 1px solid var(--border); border-radius: 12px; padding: 16px; }
.cam-overview { display: grid; grid-template-columns: 150px minmax(0, 1fr) auto; gap: 18px; align-items: center; }
.cam-thumb {
  width: 150px; height: 84px; padding: 0; background: var(--media-background); border-radius: 8px; overflow: hidden;
  display: flex; align-items: center; justify-content: center; cursor: pointer; border: 1px solid var(--border); font-size: 12px;
}
.cam-thumb img { width: 100%; height: 100%; object-fit: cover; }
.cam-info { min-width: 0; }
.cam-title-row, .cam-summary, .cam-quick-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 7px; }
.cam-title-row h2 { margin: 0 5px 0 0; font-size: 17px; min-width: 0; }
.cam-meta { margin-top: 6px; font-size: 12px; overflow-wrap: anywhere; }
.cam-summary { margin-top: 8px; gap: 5px 16px; font-size: 12px; }
.calibration-warning { color: var(--warn); }
.cam-quick-actions { justify-content: flex-end; max-width: 200px; }
.camera-settings { min-width: 0; margin-top: 16px; border-top: 1px solid var(--border); }
.camera-settings > summary { display: flex; align-items: center; justify-content: space-between; gap: 12px; cursor: pointer; padding: 12px 0 0; list-style: none; }
.camera-settings > summary::-webkit-details-marker { display: none; }
.settings-summary-title { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; font-size: 13px; }
.settings-summary-title .muted { font-size: 12px; }
.settings-toggle-text { display: flex; align-items: center; gap: 10px; color: var(--accent); font-size: 12px; white-space: nowrap; }
.camera-settings-content { display: grid; gap: 14px; margin-top: 16px; }
.connection-settings, .relay-settings-link { min-width: 0; padding: 16px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; }
.settings-group-heading { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px 14px; }
.settings-group-heading h3, .relay-settings-link h3 { margin: 0; font-size: 15px; }
.settings-group-heading .muted, .relay-settings-link p { font-size: 12px; }
.connection-details { display: grid; gap: 10px; margin: 14px 0; font-size: 12px; }
.connection-details > div { display: grid; grid-template-columns: 100px minmax(0, 1fr); gap: 10px; }
.connection-details dt { color: var(--muted); }
.connection-details dd { margin: 0; overflow-wrap: anywhere; }
.device-settings-row, .mode-field, .device-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; }
.mode-field { color: var(--muted); font-size: 12px; }
.device-settings-row { margin: 16px 0; }
.device-actions { padding-top: 14px; border-top: 1px solid var(--border); }
.delete-camera { margin-left: auto; }
.relay-settings-link { display: flex; align-items: center; justify-content: space-between; gap: 16px; flex-wrap: wrap; }
.relay-settings-link > div { flex: 1 1 260px; min-width: 0; }
.relay-settings-link p { margin: 5px 0 0; line-height: 1.6; }
.select-sm, .input, .textarea {
  background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px;
}
.input, .textarea { width: 100%; min-width: 0; max-width: 100%; }
.select-sm { min-width: 0; max-width: 100%; }
.textarea { font-family: ui-monospace, monospace; font-size: 12px; resize: vertical; }
.mini-btn { font-size: 12px; padding: 5px 10px; }
.form-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.field { min-width: 0; overflow-wrap: anywhere; display: flex; flex-direction: column; gap: 4px; font-size: 12px; }
.full-field { grid-column: 1 / -1; }
.camera-form-fields { border: 0; padding: 0; margin: 0; min-width: 0; }
.camera-form-advanced { margin-top: 14px; }
.camera-form-advanced > summary { cursor: pointer; color: var(--muted); font-size: 13px; }
.camera-form-advanced > .form-grid { margin-top: 10px; }
.camera-form-actions { margin-top: 14px; justify-content: space-between; }
.sub-list { display: flex; flex-direction: column; gap: 8px; max-height: 320px; overflow-y: auto; }
.sub-item > div { min-width: 0; }
.sub-item { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; background: var(--panel-alt); padding: 8px 10px; border-radius: 8px; border: 1px solid var(--border); }
.batch-box { display: flex; flex-direction: column; gap: 10px; }
.preset-layout { display: grid; grid-template-columns: minmax(0, 280px) minmax(0, 1fr); gap: 16px; }
.preset-layout > div { min-width: 0; }
.preset-preview { background: var(--media-background); border-radius: 8px; min-height: 158px; display: flex; align-items: center; justify-content: center; overflow: hidden; border: 1px solid var(--border); }
.ptz-mini { display: grid; grid-template-columns: repeat(3, 1fr); gap: 6px; margin-top: 8px; }
.preset-right { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
.preset-add { display: grid; grid-template-columns: 76px minmax(0, 1fr); gap: 8px; align-items: center; }
.preset-add > button { grid-column: 1 / -1; }
.preset-name { display: flex; align-items: center; flex: 1 1 160px; min-width: 0; }
.rename-inline { background: transparent; border: 1px solid transparent; border-radius: 6px; padding: 3px 6px; margin-left: 6px; width: 100%; min-width: 0; }
.rename-inline:focus { background: var(--bg); border-color: var(--accent); outline: none; }
.modal-mask { position: fixed; inset: 0; background: var(--modal-overlay); display: flex; align-items: center; justify-content: center; padding: max(12px, env(safe-area-inset-top)) max(12px, env(safe-area-inset-right)) max(12px, env(safe-area-inset-bottom)) max(12px, env(safe-area-inset-left)); z-index: 120; overflow-y: auto; overscroll-behavior: contain; }
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: 12px; padding: 18px; width: 640px; min-width: 0; max-width: 100%; max-height: calc(100vh - 24px); max-height: calc(100dvh - max(12px, env(safe-area-inset-top)) - max(12px, env(safe-area-inset-bottom))); overflow-y: auto; overscroll-behavior: contain; }
.modal-wide { width: 780px; }
.modal-card > .top-bar > strong { flex: 1; }
.muted { color: var(--muted); }
@container cameras (max-width: 900px) {
  .cam-overview { grid-template-columns: 130px minmax(0, 1fr); align-items: start; gap: 14px; }
  .cam-thumb { width: 130px; height: 74px; }
  .cam-quick-actions { grid-column: 2; max-width: none; justify-content: flex-start; }
}
@container cameras (max-width: 520px) {
  .cam-card { padding: 12px; }
  .cam-overview { grid-template-columns: minmax(0, 1fr); gap: 12px; }
  .cam-thumb { width: 100%; height: auto; aspect-ratio: 16 / 9; }
  .cam-quick-actions { grid-column: auto; display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .cam-quick-actions .btn { min-width: 0; white-space: normal; }
  .settings-summary-title { gap: 3px; }
  .settings-summary-title > .muted { flex-basis: 100%; font-size: 11px; }
  .connection-settings, .relay-settings-link { padding: 12px; }
  .connection-details > div { grid-template-columns: minmax(0, 1fr); gap: 3px; }
  .device-actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .device-actions .btn { min-width: 0; }
  .delete-camera { margin-left: 0; }
  .relay-settings-link > .btn { width: 100%; }
  .page-actions { display: flex; flex-wrap: wrap; width: 100%; }
  .page-actions .btn { min-width: 0; white-space: normal; }
}
@media (max-width: 760px) {
  .preset-layout { grid-template-columns: minmax(0, 1fr); }
  .preset-preview { aspect-ratio: 16 / 9; min-height: 0; }
  .preset-preview img { height: 100%; object-fit: contain; }
  .modal-card { padding: 14px; }
  .btn, .select-sm { min-height: 44px; }
  .input, .textarea { font-size: 16px; }
  .rename-inline { font-size: 16px; min-height: 44px; }
}
@media (max-width: 560px) {
  .form-grid { grid-template-columns: minmax(0, 1fr); }
  .import-tabs { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .import-tabs .btn { min-width: 0; padding-inline: 6px; white-space: normal; }
  .import-tabs .btn:last-child { grid-column: 1 / -1; }
  .sub-list { max-height: min(320px, 50dvh); }
  .sub-item > div:first-child { flex: 1 1 100%; }
  .sub-item > .row { width: 100%; }
  .sub-item > .row .btn { flex: 1; }
}
.batch-error { color: var(--danger); margin: 0; font-size: 13px; }
</style>
