<template>
  <div class="cams-page">
    <div class="card">
      <div class="top-bar">
        <div>
          <h2 style="margin:0">摄像头管理</h2>
          <span class="muted">统一管理摄像头接入、导入导出、重命名、协议配置、云台预置位与标定状态</span>
        </div>
        <div class="row page-actions">
          <button class="btn btn-primary" @click="openAdd">+ 手动添加</button>
          <button class="btn" @click="openImport('xiaomi')">米家账号导入</button>
          <button class="btn" @click="openImport('lan')">局域网扫描</button>
          <button class="btn" @click="openImport('batch')">批量导入 / 导出</button>
          <button class="btn" @click="refreshAll">刷新</button>
        </div>
      </div>

      <div v-if="banner" class="info-banner">{{ banner }}</div>

      <div v-if="!store.streams.length" class="muted" style="padding:36px;text-align:center">
        暂无摄像头配置，请点击右上角添加或导入。
      </div>

      <div class="cam-list">
        <div v-for="cam in store.streams" :key="cam.id" class="cam-card">
          <div class="cam-thumb" @click="goLive(cam.id)">
            <img v-if="thumbs[cam.id]" :src="thumbs[cam.id]" alt="thumb" />
            <span v-else class="muted" style="font-size:12px">点击查看</span>
          </div>

          <div class="cam-info">
            <div class="row">
              <strong style="font-size:16px">{{ cam.name }}</strong>
              <span class="badge badge-low">{{ protocolTag(cam.internal_rtsp_url) }}</span>
              <span :class="['badge', cam.enabled ? 'badge-ok' : 'badge-medium']">
                {{ cam.enabled ? '运行中' : '已停用' }}
              </span>
              <span v-if="cam.calibration_stale" class="badge badge-medium">⚠️ 标定待更新</span>
              <span v-else class="badge badge-low">标定 v{{ cam.calibration_version || 0 }}</span>
            </div>
            <div class="muted url-line">ID: <code>{{ cam.id }}</code> · 源地址: <code>{{ cam.internal_rtsp_url }}</code></div>
            <div class="row" style="margin-top:8px">
              <label class="muted" style="font-size:12px">值守模式:</label>
              <select :value="cam.mode" class="select-sm" @change="changeMode(cam.id, ($event.target as HTMLSelectElement).value)">
                <option value="home">在家照护</option>
                <option value="away">无人值守</option>
                <option value="pet">宠物模式</option>
                <option value="night">夜间加强</option>
              </select>
              <button class="btn mini-btn" @click="toggleEnabled(cam)">
                {{ cam.enabled ? '停用' : '启用' }}
              </button>
            </div>
          </div>

          <div class="cam-actions">
            <button class="btn mini-btn" @click="openEdit(cam)">重命名 / 配置</button>
            <button class="btn mini-btn" @click="openPresets(cam)">预置位管理</button>
            <button class="btn mini-btn" @click="reconnect(cam.id)">重连流</button>
            <button class="btn mini-btn" @click="goCalibrate(cam.id)">区域标定</button>
            <button class="btn btn-primary mini-btn" @click="goLive(cam.id)">看护画面</button>
            <button class="btn btn-danger mini-btn" @click="removeCam(cam)">删除</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 添加 / 重命名 / 配置弹窗 -->
    <div v-if="editModal" class="modal-mask" @click.self="editModal = false">
      <div class="modal-card">
        <div class="top-bar">
          <strong>{{ isEditing ? '重命名与配置摄像头' : '手动添加摄像头' }}</strong>
          <button class="btn" @click="editModal = false">关闭</button>
        </div>
        <div class="form-grid">
          <label class="field">
            <span class="muted">流 ID</span>
            <input v-model="editForm.id" :disabled="isEditing" placeholder="如 cam_living" class="input" />
          </label>
          <label class="field">
            <span class="muted">摄像头名称</span>
            <input v-model="editForm.name" placeholder="如 客厅摄像头" class="input" />
          </label>
          <label class="field" style="grid-column:1 / -1">
            <span class="muted">视频源地址（rtsp:// / xiaomi:// / 本地视频路径 / mock://）</span>
            <input v-model="editForm.internal_rtsp_url" class="input" />
          </label>
          <label class="field">
            <span class="muted">米家设备 DID（可选）</span>
            <input v-model="editForm.mi_device_id" placeholder="填写设备 DID" class="input" />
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
        <div class="row" style="margin-top:14px;justify-content:space-between">
          <label class="muted" style="font-size:13px">
            <input type="checkbox" v-model="editForm.enabled" /> 启用分析流
          </label>
          <button class="btn btn-primary" @click="saveEdit">保存配置</button>
        </div>
      </div>
    </div>

    <!-- 导入中心弹窗（米家 / 局域网 / 批量 JSON） -->
    <div v-if="importModal" class="modal-mask" @click.self="importModal = false">
      <div class="modal-card modal-wide">
        <div class="top-bar">
          <strong>摄像头导入与配置备份</strong>
          <button class="btn" @click="importModal = false">关闭</button>
        </div>
        <div class="row import-tabs" style="margin-bottom:14px">
          <button :class="['btn', importTab === 'xiaomi' ? 'btn-primary' : '']" @click="importTab = 'xiaomi'; loadMiDevices()">米家账号导入</button>
          <button :class="['btn', importTab === 'lan' ? 'btn-primary' : '']" @click="importTab = 'lan'; scanLAN()">局域网扫描</button>
          <button :class="['btn', importTab === 'batch' ? 'btn-primary' : '']" @click="importTab = 'batch'">批量 JSON 导入/导出</button>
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
          <textarea v-model="batchJson" rows="9" class="textarea" placeholder='{"streams":[{"id":"cam2","name":"玄关","internal_rtsp_url":"mock://cam2","mode":"away"}]}'></textarea>
          <div class="row" style="justify-content:flex-end">
            <button class="btn btn-primary" @click="runBatchImport">执行批量导入</button>
          </div>
        </div>
      </div>
    </div>

    <!-- 预置位管理弹窗 -->
    <div v-if="presetCam" class="modal-mask" @click.self="presetCam = null">
      <div class="modal-card modal-wide">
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
            <div class="ptz-mini">
              <button class="btn mini-btn" @click="presetPTZ('up')">▲ 上</button>
              <button class="btn mini-btn" @click="presetPTZ('left')">◀ 左</button>
              <button class="btn mini-btn" @click="presetPTZ('home')">⌖ 归位</button>
              <button class="btn mini-btn" @click="presetPTZ('right')">▶ 右</button>
              <button class="btn mini-btn" @click="presetPTZ('down')">▼ 下</button>
              <button class="btn mini-btn" @click="refreshPresetSnap">刷新画面</button>
            </div>
            <div v-if="presetMsg" class="muted" style="font-size:12px;margin-top:6px">{{ presetMsg }}</div>
          </div>

          <div class="preset-right">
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
import { onMounted, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api, type StreamItem, type StreamPreset } from '../api/client'
import { useButlerStore } from '../stores/butler'

const router = useRouter()
const store = useButlerStore()
const banner = ref('')
const thumbs = ref<Record<string, string>>({})

// Add/Edit modal
const editModal = ref(false)
const isEditing = ref(false)
const editForm = ref({ id: '', name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true })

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

function isImported(id: string) {
  return store.streams.some((s) => s.id === id)
}

async function refreshThumbs() {
  for (const s of store.streams) {
    try {
      const res = await api.getSnapshot(s.id)
      thumbs.value[s.id] = res.snapshot_url
    } catch {}
  }
}

async function refreshAll() {
  await store.loadStreams()
  refreshThumbs()
}

function openAdd() {
  isEditing.value = false
  editForm.value = { id: '', name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true }
  editModal.value = true
}

function openEdit(cam: StreamItem) {
  isEditing.value = true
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

async function saveEdit() {
  if (!editForm.value.id || !editForm.value.name) return
  if (isEditing.value) {
    await api.updateStream(editForm.value.id, editForm.value)
    banner.value = `已更新摄像头「${editForm.value.name}」`
  } else {
    await api.createStream(editForm.value)
    banner.value = `已添加摄像头「${editForm.value.name}」`
  }
  editModal.value = false
  await refreshAll()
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
  await api.reconnectStream(id)
  banner.value = `已触发 ${id} 重新拉流与重建分析会话`
  await refreshAll()
}

async function removeCam(cam: StreamItem) {
  await api.deleteStream(cam.id)
  banner.value = `已删除摄像头「${cam.name}」`
  await refreshAll()
}

function goLive(id: string) {
  store.activeStreamId = id
  router.push('/')
}

function goCalibrate(id: string) {
  store.activeStreamId = id
  router.push('/calibration')
}

async function openImport(tab: 'xiaomi' | 'lan' | 'batch') {
  importTab.value = tab
  importModal.value = true
  if (tab === 'xiaomi') await loadMiDevices()
  if (tab === 'lan') await scanLAN()
  if (tab === 'batch') await exportBackup()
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
    internal_rtsp_url: `xiaomi://${uid}:cn@${d.localip}?did=${d.did}&model=${d.model}&subtype=2`,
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
  const data = await api.exportStreams()
  batchJson.value = JSON.stringify(data, null, 2)
}

async function runBatchImport() {
  const parsed = JSON.parse(batchJson.value)
  const list = Array.isArray(parsed) ? parsed : parsed.streams || []
  const res = await api.importStreams(list)
  importModal.value = false
  banner.value = `批量导入成功：共处理 ${res.imported} 路摄像头`
  await refreshAll()
}

// Presets
async function openPresets(cam: StreamItem) {
  presetCam.value = cam
  presetMsg.value = ''
  const res = await api.getPresets(cam.id)
  presets.value = res.presets || []
  const nextId = presets.value.reduce((m, p) => Math.max(m, p.preset_id), 0) + 1
  presetForm.value = { preset_id: nextId, name: `预置位 ${nextId}`, capture_onvif: true }
  await refreshPresetSnap()
}

async function refreshPresetSnap() {
  if (!presetCam.value) return
  try {
    const s = await api.getSnapshot(presetCam.value.id)
    presetSnap.value = s.snapshot_url
  } catch {}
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
</script>

<style scoped>
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 14px; gap: 8px; flex-wrap: wrap; }
.row { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.info-banner { background: rgba(56,189,248,.12); border: 1px solid var(--accent); padding: 8px 12px; border-radius: 8px; margin-bottom: 12px; font-size: 13px; }
.err-banner { background: rgba(239,68,68,.15); border: 1px solid var(--danger); color: #fca5a5; border-radius: 8px; padding: 8px 10px; font-size: 12px; margin-bottom: 8px; }
.cams-page { min-width: 0; }
.cams-page > .card { container: cameras / inline-size; }
.top-bar > div, .top-bar > strong, .row > strong { min-width: 0; overflow-wrap: anywhere; }
.info-banner, .err-banner, .sub-item, .preset-right, .preset-layout { overflow-wrap: anywhere; }
.cam-list { display: flex; flex-direction: column; gap: 12px; }
.cam-card {
  display: grid; grid-template-columns: 150px minmax(0, 1fr) auto; gap: 14px; align-items: center;
  background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; padding: 12px;
}
.cam-thumb {
  width: 150px; height: 84px; background: #020617; border-radius: 8px; overflow: hidden;
  display: flex; align-items: center; justify-content: center; cursor: pointer; border: 1px solid var(--border);
}
.cam-thumb img { width: 100%; height: 100%; object-fit: cover; }
.cam-info { min-width: 0; }
.url-line { font-size: 12px; margin-top: 6px; word-break: break-all; }
.cam-actions { display: flex; gap: 6px; flex-wrap: wrap; max-width: 280px; justify-content: flex-end; }
.select-sm, .input, .textarea {
  background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px;
}
.input, .textarea { width: 100%; min-width: 0; max-width: 100%; }
.select-sm { min-width: 0; max-width: 100%; }
.textarea { font-family: ui-monospace, monospace; font-size: 12px; resize: vertical; }
.mini-btn { font-size: 12px; padding: 5px 10px; }
.form-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.field { min-width: 0; overflow-wrap: anywhere; display: flex; flex-direction: column; gap: 4px; font-size: 12px; }
.sub-list { display: flex; flex-direction: column; gap: 8px; max-height: 320px; overflow-y: auto; }
.sub-item > div { min-width: 0; }
.sub-item { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: center; gap: 8px; background: var(--panel-alt); padding: 8px 10px; border-radius: 8px; border: 1px solid var(--border); }
.batch-box { display: flex; flex-direction: column; gap: 10px; }
.preset-layout { display: grid; grid-template-columns: minmax(0, 280px) minmax(0, 1fr); gap: 16px; }
.preset-layout > div { min-width: 0; }
.preset-preview { background: #020617; border-radius: 8px; min-height: 158px; display: flex; align-items: center; justify-content: center; overflow: hidden; border: 1px solid var(--border); }
.ptz-mini { display: grid; grid-template-columns: repeat(3, 1fr); gap: 6px; margin-top: 8px; }
.preset-right { display: flex; flex-direction: column; gap: 8px; min-width: 0; }
.preset-add { display: grid; grid-template-columns: 76px minmax(0, 1fr); gap: 8px; align-items: center; }
.preset-add > button { grid-column: 1 / -1; }
.preset-name { display: flex; align-items: center; flex: 1 1 160px; min-width: 0; }
.rename-inline { background: transparent; border: 1px solid transparent; border-radius: 6px; padding: 3px 6px; margin-left: 6px; width: 100%; min-width: 0; }
.rename-inline:focus { background: var(--bg); border-color: var(--accent); outline: none; }
.modal-mask { position: fixed; inset: 0; background: rgba(0,0,0,.72); display: flex; align-items: center; justify-content: center; padding: max(12px, env(safe-area-inset-top)) max(12px, env(safe-area-inset-right)) max(12px, env(safe-area-inset-bottom)) max(12px, env(safe-area-inset-left)); z-index: 120; overflow-y: auto; overscroll-behavior: contain; }
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: 12px; padding: 18px; width: 640px; min-width: 0; max-width: 100%; max-height: calc(100vh - 24px); max-height: calc(100dvh - max(12px, env(safe-area-inset-top)) - max(12px, env(safe-area-inset-bottom))); overflow-y: auto; overscroll-behavior: contain; }
.modal-wide { width: 780px; }
.modal-card > .top-bar > strong { flex: 1; }
.muted { color: var(--muted); }
@container cameras (max-width: 900px) {
  .cam-card { grid-template-columns: 150px minmax(0, 1fr); align-items: start; }
  .cam-actions { grid-column: 1 / -1; max-width: none; justify-content: flex-start; }
}
@container cameras (max-width: 520px) {
  .cam-card { grid-template-columns: minmax(0, 1fr); gap: 12px; }
  .cam-thumb { width: 100%; height: auto; aspect-ratio: 16 / 9; }
  .cam-actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .cam-actions .btn { min-width: 0; white-space: normal; }
  .page-actions { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); width: 100%; }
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
</style>
