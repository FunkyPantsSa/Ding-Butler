<template>
  <div class="live-grid">
    <div class="card player-card">
      <div class="header-row">
        <div>
          <h2 style="margin:0">实时看护</h2>
          <span class="muted" v-if="active">
            {{ active.name }} ({{ active.id }}) · {{ streamModeLabel }}
            <span v-if="!active.enabled" class="badge badge-medium">已停用</span>
          </span>
        </div>
        <div class="row-gap">
          <button class="btn" :disabled="snapshotBusy || !active" @click="takeSnapshot">{{ snapshotBusy ? '抓拍中…' : '抓拍' }}</button>
          <details v-if="active" class="camera-tools">
            <summary>设备操作</summary>
            <div class="row-gap">
              <button class="btn" @click="openEdit">编辑摄像头</button>
              <button class="btn" @click="openAdd">添加摄像头</button>
              <button v-if="store.streams.length > 1" class="btn" @click="removeStream">删除摄像头</button>
            </div>
          </details>
          <button v-else class="btn btn-primary" @click="openAdd">添加摄像头</button>
        </div>
      </div>

      <div v-if="store.streams.length" class="camera-picker" role="group" aria-label="切换摄像头">
        <button v-for="stream in store.streams" :key="stream.id" type="button" :class="['camera-choice', { selected: stream.id === store.activeStreamId }]" :aria-pressed="stream.id === store.activeStreamId" @click="selectStream(stream.id)">
          <span>{{ stream.name }}</span><small>{{ stream.id }}</small>
        </button>
      </div>

      <div v-if="active?.calibration_stale" class="stale-banner">
        ⚠️ 检测到云台已转动，当前标定区域可能偏移，请前往 <RouterLink to="/calibration" style="text-decoration:underline">区域标定</RouterLink> 重新确认！
      </div>

      <div ref="videoBoxRef" class="video-box">
        <video
          v-if="mp4Src"
          v-show="videoReady"
          :key="`${active?.id}:video:${videoKey}`"
          ref="videoRef"
          :src="mp4Src"
          autoplay
          playsinline
          muted
          class="video-img"
          @loadedmetadata="onVideoLoaded"
          @loadeddata="onVideoLoaded"
          @playing="onVideoLoaded"
          @ended="onVideoEnded"
          @error="onVideoError"
        />
        <img
          v-if="!videoReady && frameUrl"
          :key="`${active?.id}:frame`"
          ref="frameRef"
          :src="frameUrl"
          alt="Live Stream"
          class="video-img"
          @load="onFrameLoaded"
          @error="onFrameError"
        />
        <div v-if="!videoReady && (!frameUrl || !imgLoaded)" class="video-loading" role="status">
          {{ liveError || (active?.internal_rtsp_url.startsWith('mock://') ? '正在加载测试画面…' : '正在连接摄像头，等待真实画面…') }}
        </div>
        <div v-if="showDetectionBoxes && (videoReady || imgLoaded) && boxes.length" class="det-overlay" :style="overlayStyle">
          <div v-for="d in boxes" :key="d.event_id" class="det-box" :class="'det-' + d.type.toLowerCase()" :style="boxStyle(d)">
            <span class="det-label">{{ detLabel(d) }}</span>
          </div>
        </div>
        <svg
          v-if="showCalibrationRegions && (videoReady || imgLoaded) && visibleCalibrationZones.length"
          class="zone-overlay"
          :style="overlayStyle"
          viewBox="0 0 1 1"
          preserveAspectRatio="none"
          aria-hidden="true"
        >
          <polygon
            v-for="zone in visibleCalibrationZones"
            :key="zone.id"
            :points="zone.points.map((point) => point.join(',')).join(' ')"
            :fill="zoneColor(zone.type, 0.18)"
            :stroke="zoneColor(zone.type, 0.95)"
            stroke-width="0.003"
          />
        </svg>
        <div v-if="showCalibrationRegions && calibrationZones.length > 1 && (videoReady || imgLoaded)" class="zone-controls" aria-label="标定区域显隐">
          <strong>显示区域</strong>
          <label v-for="zone in calibrationZones" :key="zone.id" class="zone-toggle">
            <input v-model="visibleCalibrationZoneIds[zone.id]" type="checkbox" />
            <span :style="{ '--zone-color': zoneColor(zone.type, 1) }">{{ zone.name }}</span>
          </label>
        </div>
      </div>
      <div class="preview-controls">
        <label class="box-toggle">
          <input v-model="showDetectionBoxes" type="checkbox" />
          显示检测框
        </label>
        <label class="box-toggle">
          <input v-model="showCalibrationRegions" type="checkbox" />
          显示标定区域
        </label>
        <span class="muted overlay-hint" role="status">{{ detectionOverlayHint }}</span>
        <span v-if="showCalibrationRegions" class="muted overlay-hint" role="status">{{ calibrationOverlayHint }}</span>
      </div>
      <div v-if="snapshotError" class="snapshot-error" role="alert">{{ snapshotError }}</div>
      <div v-if="webrtcNote" class="muted" style="font-size:12px;margin-top:6px">{{ webrtcNote }}</div>

      <div v-if="telemetry" class="telemetry-bar">
        <span>分析服务: <strong :class="telemetry.analyzer?.status === 'ok' ? 'ok-txt' : ''">{{ telemetry.analyzer?.status }}</strong></span>
        <span>分析状态: <strong :class="active?.analysis_active ? 'ok-txt' : 'stopped-txt'">{{ active?.analysis_active ? '运行中' : '已停止' }}</strong></span>
        <span>帧率: <strong>{{ telemetry.analyzer?.details?.decode_fps || '0' }} fps</strong></span>
        <span>已处理帧（会话启动以来）: <strong>{{ telemetry.analyzer?.details?.frames_processed || '0' }}</strong></span>
        <span>模型状态: <strong>{{ analyzerModelStatus }}</strong></span>
        <span>媒体模式: <strong>{{ telemetry.media?.details?.mode || '未知' }}</strong></span>
      </div>

      <details class="card stream-info-card">
        <summary>视频流详细信息</summary>
        <div class="top-bar">
          <div>
            <div class="muted info-caption">播放器与媒体链路实时采样，切换摄像头后自动刷新</div>
          </div>
          <RouterLink to="/settings/analysis-service" class="muted info-link">分析服务详情 →</RouterLink>
          <span :class="['badge', videoReady || imgLoaded ? 'badge-ok' : 'badge-low']">
            {{ videoReady ? '视频解码中' : imgLoaded ? 'JPEG 帧预览' : '等待画面' }}
          </span>
        </div>
        <div class="stream-info-grid">
          <div class="info-item"><span>画面分辨率</span><strong>{{ videoDimensions }}</strong></div>
          <div class="info-item"><span>显示比例</span><strong>{{ videoAspectRatio }}</strong></div>
          <div class="info-item"><span>播放协议 / 容器</span><strong>{{ playbackTransport }}</strong></div>
          <div class="info-item"><span>视频编码</span><strong>{{ videoCodec }}</strong></div>
          <div class="info-item"><span>视频解码方式</span><strong>{{ videoDecoder }}</strong></div>
          <div class="info-item"><span>播放器采样帧率</span><strong>{{ videoStats.fps ? `${videoStats.fps.toFixed(1)} fps` : '采样中' }}</strong></div>
          <div class="info-item"><span>丢帧 / 已解码帧</span><strong>{{ videoStats.dropped }} / {{ videoStats.total }}</strong></div>
          <div class="info-item"><span>缓冲时长</span><strong>{{ videoStats.bufferAhead ? `${videoStats.bufferAhead.toFixed(2)} 秒` : '—' }}</strong></div>
          <div class="info-item"><span>视频码率</span><strong>{{ videoStats.bitrateKbps ? `${videoStats.bitrateKbps.toLocaleString()} kbps` : '播放器未提供' }}</strong></div>
          <div class="info-item"><span>媒体连接</span><strong>{{ mediaConnection }}</strong></div>
          <div class="info-item"><span>播放器状态</span><strong>{{ playbackState }}</strong></div>
          <div class="info-item"><span>分析解码速度</span><strong>{{ analyzerDecodeFps }}</strong></div>
          <div class="info-item"><span>分析推理速度</span><strong>{{ analyzerInferenceFps }}</strong></div>
          <div class="info-item"><span>推理延迟 / 队列</span><strong>{{ analyzerLatency }}</strong></div>
          <div class="info-item"><span>分析帧已处理 / 丢弃</span><strong>{{ analyzerFrames }}</strong></div>
          <div class="info-item"><span>原始尺寸 → 送分析尺寸</span><strong>{{ analyzerResolution }}</strong></div>
          <div class="info-item"><span>输入帧率 / 目标帧率</span><strong>{{ analyzerInputFps }}</strong></div>
          <div class="info-item"><span>输入编码 / 解码后端</span><strong>{{ analyzerInputFormat }}</strong></div>
        </div>
        <details class="stream-advanced">
          <summary>查看高级诊断</summary>
          <div class="advanced-grid">
            <div><span class="muted">媒体源</span><code>{{ sourceLabel }}</code></div>
            <div><span class="muted">readyState / networkState</span><code>{{ videoReadyState }} / {{ videoNetworkState }}</code></div>
            <div><span class="muted">会话启动以来处理帧 / 已发事件</span><code>{{ telemetry?.analyzer?.details?.frames_processed || '0' }} / {{ telemetry?.analyzer?.details?.events_emitted || '0' }}</code></div>
            <div><span class="muted">模型状态</span><code>{{ modelState }}</code></div>
            <div><span class="muted">媒体服务能力</span><code>{{ mediaCapabilities }}</code></div>
            <div><span class="muted">当前播放位置</span><code>{{ videoStats.currentTime ? `${videoStats.currentTime.toFixed(1)} 秒` : '—' }}</code></div>
            <div><span class="muted">分析会话</span><code>{{ analyzerSession?.session_id || '未运行' }} · {{ analyzerSession?.status || '—' }}</code></div>
            <div><span class="muted">启用 / 已加载检测器</span><code>{{ detectorDetails }}</code></div>
            <div><span class="muted">分析画面年龄 / 合成回退</span><code>{{ analyzerFrameAge }} · {{ analyzerSession?.synthetic_fallback ? '是' : '否' }}</code></div>
            <div><span class="muted">最近检测 / 音频监听</span><code>{{ analyzerLastDetection }} · {{ analyzerSession?.audio_listener_active ? '运行中' : '未运行' }}</code></div>
            <div><span class="muted">分析模型版本</span><code>{{ analyzerSession?.model_version || '未知' }}</code></div>
          </div>
        </details>
      </details>

      <div v-if="snapPreview" class="modal-mask" v-escape-dismiss="() => { snapPreview = '' }" @click.self="snapPreview = ''">
        <div class="modal-card" role="dialog" aria-modal="true" aria-label="实时抓拍快照">
          <div class="header-row">
            <strong>实时抓拍快照</strong>
            <button class="btn" @click="snapPreview = ''">关闭</button>
          </div>
          <img :src="snapPreview" alt="snapshot" style="width:100%;border-radius:8px" />
        </div>
      </div>

      <div v-if="formOpen" class="modal-mask" v-escape-dismiss="() => { formOpen = false }" @click.self="formOpen = false">
        <div class="modal-card" role="dialog" aria-modal="true" aria-label="摄像头设置">
          <div class="header-row" style="margin-bottom:10px">
            <strong>{{ isEditing ? '编辑摄像头' : '接入新摄像头' }}</strong>
            <button class="btn" @click="formOpen = false">关闭</button>
          </div>
          <div class="add-box">
            <label class="field">
              <span class="muted">流 ID</span>
              <input v-model="streamForm.id" :disabled="isEditing" placeholder="如 cam2" class="input" />
            </label>
            <label class="field">
              <span class="muted">摄像头名称</span>
              <input v-model="streamForm.name" placeholder="如 客厅/阳台" class="input" />
            </label>
            <label class="field" style="grid-column:1 / -1">
              <span class="muted">视频源地址（rtsp://... / xiaomi://... / 本地视频路径 / mock://...）</span>
              <input v-model="streamForm.internal_rtsp_url" placeholder="rtsp://... 或 xiaomi://... 或 mock://cam2" class="input" />
            </label>
            <label class="field">
              <span class="muted">值守模式</span>
              <select v-model="streamForm.mode" class="select">
                <option value="home">在家照护</option>
                <option value="away">无人值守</option>
                <option value="pet">宠物模式</option>
                <option value="night">夜间加强</option>
              </select>
            </label>
            <label class="field" style="justify-content:flex-end">
              <span class="muted"><input type="checkbox" v-model="streamForm.enabled" /> 启用分析流</span>
            </label>
          </div>
          <div class="row-gap" style="margin-top:12px">
            <button class="btn btn-primary" @click="saveStream">{{ isEditing ? '保存修改' : '保存并启动' }}</button>
            <button class="btn" @click="scanLAN">{{ scanning ? '扫描中...' : '扫描局域网摄像头' }}</button>
            <button class="btn" @click="loadMiDevices">从米家账号导入</button>
          </div>
          <div v-if="discovered.length" class="disc-list" style="margin-top:10px">
            <span class="muted">局域网发现：</span>
            <button v-for="c in discovered" :key="c.ip" class="btn mini-btn" @click="pickDiscovered(c)">
              {{ c.ip }} ({{ c.vendor }})
            </button>
          </div>
          <div v-if="miDevices.length" class="disc-list" style="margin-top:10px">
            <span class="muted">米家云设备：</span>
            <button v-for="d in miDevices" :key="d.did" class="btn mini-btn" @click="pickMiDevice(d)">
              {{ d.name }} ({{ d.localip || d.model }})
            </button>
          </div>
          <div v-if="miHint" class="muted" style="font-size:12px;margin-top:8px">
            {{ miHint }} <RouterLink to="/settings" style="color:var(--accent);text-decoration:underline">去设置页查看</RouterLink>
          </div>
        </div>
      </div>
    </div>

    <div class="side-col">
      <div class="card">
        <h3>值守模式</h3>
        <div class="mode-grid">
          <button
            v-for="m in modes"
            :key="m.id"
            :class="['btn', active?.mode === m.id ? 'btn-primary' : '']"
            @click="switchMode(m.id)"
          >{{ m.label }}</button>
        </div>
      </div>

      <div class="card">
        <h3>云台控制 (ONVIF PTZ)</h3>
        <div class="ptz-pad">
          <div></div><button class="btn" @click="sendPTZ('up')">▲ 上</button><div></div>
          <button class="btn" @click="sendPTZ('left')">◀ 左</button>
          <button class="btn" @click="sendPTZ('home')">⌖ 归位</button>
          <button class="btn" @click="sendPTZ('right')">▶ 右</button>
          <div></div><button class="btn" @click="sendPTZ('down')">▼ 下</button><div></div>
        </div>
        <div class="row-gap" style="margin-top:8px">
          <template v-if="presets.length">
            <button
              v-for="p in presets"
              :key="p.preset_id"
              class="btn mini-btn"
              @click="gotoNamedPreset(p.preset_id)"
            >{{ p.name }}</button>
          </template>
          <template v-else>
            <button class="btn mini-btn" @click="sendPTZ('preset', 1)">预置位1</button>
            <button class="btn mini-btn" @click="sendPTZ('preset', 2)">预置位2</button>
          </template>
          <button class="btn mini-btn" @click="sendPTZ('stop')">停止</button>
          <RouterLink to="/cameras" class="muted" style="font-size:12px;margin-left:auto;text-decoration:underline">管理预置位 →</RouterLink>
        </div>
        <div v-if="ptzMsg" class="muted" style="margin-top:8px;font-size:12px">{{ ptzMsg }}</div>
      </div>

      <div class="card">
        <h3>智能分析</h3>
        <div class="row-gap">
          <span>分析状态: <strong :class="active?.analysis_active ? 'ok-txt' : 'stopped-txt'">{{ active?.analysis_active ? '运行中' : '已停止' }}</strong></span>
          <button v-if="active?.analysis_active" class="btn btn-danger" @click="toggleAnalysis(false)">⏹ 停止分析</button>
          <button v-else class="btn btn-primary" @click="toggleAnalysis(true)">▶ 开始分析</button>
        </div>
        <div class="muted" style="font-size:12px;margin-top:8px">停止后不再向分析服务送帧，直播画面不受影响</div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { api, type AnalyzerRuntimeStatus, type AnalyzerSessionStatus, type StreamPreset } from '../api/client'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const active = computed(() => store.activeStream)
const frameUrl = ref('')
const mp4Src = ref('')
const imgLoaded = ref(false)
const videoReady = ref(false)
const videoKey = ref(0)
const webrtcNote = ref('')
const liveError = ref('')
const snapPreview = ref('')
const snapshotBusy = ref(false)
const snapshotError = ref('')
const webrtcActive = ref(false)
const videoRef = ref<HTMLVideoElement | null>(null)
const frameRef = ref<HTMLImageElement | null>(null)
const videoBoxRef = ref<HTMLElement | null>(null)
const previewSize = ref({ width: 0, height: 0 })
let previewObserver: ResizeObserver | undefined
const ptzMsg = ref('')
const presets = ref<StreamPreset[]>([])
const telemetry = ref<any>(null)
const analyzerRuntime = ref<AnalyzerRuntimeStatus | null>(null)
const videoStats = ref({ width: 0, height: 0, fps: 0, dropped: 0, total: 0, bufferAhead: 0, bitrateKbps: 0, currentTime: 0 })
const formOpen = ref(false)
const isEditing = ref(false)
const scanning = ref(false)
const discovered = ref<any[]>([])
const miDevices = ref<any[]>([])
const miHint = ref('')
const streamForm = ref({ id: '', name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true })
const boxes = ref<any[]>([])
const confidenceThreshold = ref(0.5)
const showDetectionBoxes = ref(readDetectionBoxPreference())
const showCalibrationRegions = ref(readCalibrationRegionPreference())
const calibration = ref<any>(null)
const calibrationZones = ref<any[]>([])
const visibleCalibrationZoneIds = ref<Record<string, boolean>>({})
const detectionError = ref('')
const detectionFrameStatus = ref<'waiting' | 'fresh' | 'stale'>('waiting')
let timer: number | undefined
let telemetryTimer: number | undefined
let detectionTimer: number | undefined
let frameTimer: number | undefined
let frameBase = '' // frame_url without cache-buster；轮询时拼 &_t=
let frameGeneration = 0
let frameInFlight = false
let frameController: AbortController | null = null
let frameTimeout: number | undefined
let frameObjectUrl = ''
let tokenController: AbortController | null = null
let tokenTimeout: number | undefined
let tokenRetryTimer: number | undefined
let videoLoadTimer: number | undefined
let videoExpiryTimer: number | undefined
let videoStreamId = ''
let pc: RTCPeerConnection | null = null
let lastStreamId = ''
let refreshSequence = 0
let detectionSequence = 0
let detectionController: AbortController | null = null
let detectionTimeout: number | undefined
let detectionExpiryTimer: number | undefined
let calibrationSequence = 0
let calibrationController: AbortController | null = null
let calibrationTimeout: number | undefined
let presetSequence = 0
let mounted = false

const streamModeLabel = computed(() => (videoReady.value ? 'MP4 实时流' : '实时预览流'))
const detectionOverlayHint = computed(() => {
  if (!showDetectionBoxes.value) return '检测框已隐藏'
  if (!active.value) return '选择摄像头后查看检测框'
  if (detectionError.value) return detectionError.value
  if (!active.value.analysis_active) return '开始分析后可显示检测框'
  if (detectionFrameStatus.value === 'waiting') return '等待当前摄像头完成首帧分析…'
  if (detectionFrameStatus.value === 'stale') return '分析结果已过期，等待新画面；已隐藏旧框'
  const threshold = `${Math.round(confidenceThreshold.value * 100)}%`
  return boxes.value.length ? `${boxes.value.length} 个目标 · 置信度 ≥ ${threshold}` : `当前分析帧暂无置信度达到 ${threshold} 的目标`
})
const visibleCalibrationZones = computed(() => calibrationZones.value.filter((zone) => visibleCalibrationZoneIds.value[zone.id] !== false))
const calibrationOverlayHint = computed(() => {
  if (!showCalibrationRegions.value) return '标定区域已隐藏'
  if (!active.value) return '选择摄像头后查看标定区域'
  if (!calibration.value) return '正在加载标定区域…'
  if (!calibrationZones.value.length) return '当前摄像头暂无已保存的标定区域'
  const visible = visibleCalibrationZones.value.length
  return `${visible}/${calibrationZones.value.length} 个区域可见`
})
// Match object-fit: contain so boxes stay on the image when it has black bars.
const overlayStyle = computed(() => {
  const { width, height } = previewSize.value
  const sourceWidth = videoStats.value.width
  const sourceHeight = videoStats.value.height
  const scale = sourceWidth > 0 && sourceHeight > 0 ? Math.min(width / sourceWidth, height / sourceHeight) : 0
  const displayedWidth = sourceWidth * scale
  const displayedHeight = sourceHeight * scale
  return {
    left: `${(width - displayedWidth) / 2}px`, top: `${(height - displayedHeight) / 2}px`,
    width: `${displayedWidth}px`, height: `${displayedHeight}px`,
  }
})

function readDetectionBoxPreference() {
  try { return window.localStorage.getItem('ding-butler.live.show-detection-boxes') !== 'false' } catch { return true }
}

function readCalibrationRegionPreference() {
  try { return window.localStorage.getItem('ding-butler.live.show-calibration-regions') !== 'false' } catch { return true }
}

function measurePreview() {
  const element = videoBoxRef.value
  if (element) previewSize.value = { width: element.clientWidth, height: element.clientHeight }
}

const modes = [
  { id: 'home', label: '🏠 在家照护' },
  { id: 'away', label: '🛡️ 无人值守' },
  { id: 'pet', label: '🐾 宠物模式' },
  { id: 'night', label: '🌙 夜间加强' },
]

function closePC() {
  if (pc) {
    pc.close()
    pc = null
  }
  webrtcActive.value = false
}

function isCurrentVideo(event: Event) {
  return mounted && !!mp4Src.value && videoStreamId === store.activeStreamId
    && event.currentTarget === videoRef.value
}

function stopVideoPreview() {
  if (videoLoadTimer !== undefined) window.clearTimeout(videoLoadTimer)
  videoLoadTimer = undefined
  if (videoExpiryTimer !== undefined) window.clearTimeout(videoExpiryTimer)
  videoExpiryTimer = undefined
  const video = videoRef.value
  // Invalidate events before load() cancels the old request. Removing a video
  // element alone can leave its live MP4 connection streaming in Firefox.
  videoRef.value = null
  videoStreamId = ''
  mp4Src.value = ''
  videoReady.value = false
  videoKey.value++
  if (video) {
    video.pause()
    video.removeAttribute('src')
    video.load()
  }
}

function startVideoPreview(src: string, streamId: string, expiresAt: number) {
  if (!src) return
  videoStreamId = streamId
  mp4Src.value = src
  const key = videoKey.value
  videoLoadTimer = window.setTimeout(() => {
    videoLoadTimer = undefined
    if (!mounted || key !== videoKey.value || streamId !== store.activeStreamId || videoReady.value) return
    stopVideoPreview()
    frameTick()
    webrtcNote.value = '视频连接超时，已切换至实时帧预览。'
  }, 8000)
  if (Number.isFinite(expiresAt)) {
    // The MP4 connection uses the token it opened with. Renewing frame URLs
    // cannot extend that connection, so reconnect shortly before its deadline.
    const expiryTimer = window.setTimeout(() => {
      if (videoExpiryTimer !== expiryTimer) return
      videoExpiryTimer = undefined
      if (!mounted || key !== videoKey.value || streamId !== store.activeStreamId || mp4Src.value !== src) return
      void reloadVideo()
    }, Math.max(0, expiresAt - Date.now() - 1000))
    videoExpiryTimer = expiryTimer
  }
}

function onVideoLoaded(event: Event) {
  if (!isCurrentVideo(event)) return
  // Metadata only describes dimensions; it does not mean a frame can play.
  if (videoRef.value && videoRef.value.readyState >= 2 && videoRef.value.videoWidth > 0) {
    if (videoLoadTimer !== undefined) window.clearTimeout(videoLoadTimer)
    videoLoadTimer = undefined
    videoReady.value = true
    // JPEG is only a fallback: cancel its request and release its image once
    // MP4 has a decoded frame, while retaining the URL for a later fallback.
    stopFramePreview()
    webrtcNote.value = ''
    videoStats.value.width = videoRef.value.videoWidth
    videoStats.value.height = videoRef.value.videoHeight
    measurePreview()
    lastVideoTime = null
    videoStallCount = 0
  }
}

function updateVideoStats() {
  const video = videoRef.value
  if (!video || !videoReady.value) {
    if (!videoReady.value && frameRef.value?.naturalWidth) {
      videoStats.value.width = frameRef.value.naturalWidth
      videoStats.value.height = frameRef.value.naturalHeight
    }
    return
  }
  const quality = (video as HTMLVideoElement & { getVideoPlaybackQuality?: () => { droppedVideoFrames: number; totalVideoFrames: number } }).getVideoPlaybackQuality?.()
  const total = quality?.totalVideoFrames ?? (video as any).webkitDecodedFrameCount ?? 0
  const dropped = quality?.droppedVideoFrames ?? (video as any).webkitDroppedFrameCount ?? 0
  const now = performance.now()
  const elapsed = (now - previousQuality.time) / 1000
  const fps = previousQuality.time && elapsed > 0 ? Math.max(0, (total - previousQuality.total) / elapsed) : 0
  let bufferAhead = 0
  if (video.buffered.length) {
    const current = video.currentTime
    for (let i = 0; i < video.buffered.length; i++) {
      if (video.buffered.start(i) <= current && video.buffered.end(i) >= current) {
        bufferAhead = Math.max(0, video.buffered.end(i) - current)
        break
      }
    }
  }
  videoStats.value = {
    ...videoStats.value,
    width: video.videoWidth,
    height: video.videoHeight,
    fps,
    dropped,
    total,
    bufferAhead,
    currentTime: video.currentTime,
  }
  previousQuality = { time: now, total }
}

function onVideoError(event: Event) {
  if (!isCurrentVideo(event)) return
  stopVideoPreview()
  frameTick()
  webrtcNote.value = '浏览器暂不支持直接播放该视频编码（如 H.265），已自动切换至分析服务实时帧预览流。'
}

function onVideoEnded(event: Event) {
  if (isCurrentVideo(event)) void reloadVideo()
}

// 单帧轮询：必须等当前 JPEG 完成后再发下一次请求。
// 直接定时替换 <img src> 会取消尚未完成的请求，Firefox 会显示为
// NS_BINDING_ABORTED；网络稍慢时会一直没有一帧能完成。
function onFrameLoaded(event: Event) {
  if (mounted && !videoReady.value && event.currentTarget === frameRef.value && frameRef.value?.src === frameUrl.value) {
    imgLoaded.value = true
    videoStats.value.width = frameRef.value.naturalWidth
    videoStats.value.height = frameRef.value.naturalHeight
    measurePreview()
  }
}

function onFrameError() {
  // 失败后由下一次 frameTick 重试；不要在 error 回调里立即递归请求。
}

function frameTick() {
  if (!frameBase || frameInFlight || !mounted || videoReady.value) return

  const base = frameBase
  const streamId = store.activeStreamId
  const generation = frameGeneration
  const separator = base.includes('?') ? '&' : '?'
  const src = `${base}${separator}_t=${Date.now()}`
  const controller = new AbortController()
  frameController = controller
  frameInFlight = true
  const timeout = window.setTimeout(() => {
    if (frameController !== controller) return
    frameController = null
    frameInFlight = false
    frameTimeout = undefined
    controller.abort()
  }, 8000)
  frameTimeout = timeout

  void fetch(src, { cache: 'no-store', signal: controller.signal })
    .then((response) => {
      if (!response.ok) throw new Error(`Frame request failed: ${response.status}`)
      return response.blob()
    })
    .then((blob) => {
      // A response for the previous camera must never replace the new camera's frame.
      if (mounted && !videoReady.value && !controller.signal.aborted && generation === frameGeneration
        && base === frameBase && streamId === store.activeStreamId) {
        const nextUrl = URL.createObjectURL(blob)
        const previousUrl = frameObjectUrl
        frameObjectUrl = nextUrl
        frameUrl.value = nextUrl
        if (previousUrl) void nextTick(() => URL.revokeObjectURL(previousUrl))
      }
    })
    .catch(() => {
      // The next timer tick retries; aborted requests are expected on stream changes.
    })
    .finally(() => {
      window.clearTimeout(timeout)
      if (frameTimeout === timeout) frameTimeout = undefined
      if (frameController === controller) {
        frameController = null
        frameInFlight = false
      }
    })
}

function stopFramePreview() {
  frameGeneration++
  frameInFlight = false
  if (frameTimeout !== undefined) window.clearTimeout(frameTimeout)
  frameTimeout = undefined
  if (frameController) {
    frameController.abort()
    frameController = null
  }
  const previousUrl = frameObjectUrl
  frameObjectUrl = ''
  frameUrl.value = ''
  imgLoaded.value = false
  if (previousUrl) void nextTick(() => URL.revokeObjectURL(previousUrl))
}

function resetFramePreview() {
  stopFramePreview()
  frameBase = ''
}

// video 停滞自恢复：mp4 直播流中断（如 go2rtc 重启）时视频会停在最后一帧，
// 检测到播放进度 6 秒无推进就重新拉 token 重载 mp4。
let lastVideoTime: number | null = null
let videoStallCount = 0
let stallTimer: number | undefined
let metricsTimer: number | undefined
let previousQuality = { time: 0, total: 0 }

const videoDimensions = computed(() => videoStats.value.width && videoStats.value.height ? `${videoStats.value.width} × ${videoStats.value.height}` : '等待元数据')
const videoAspectRatio = computed(() => videoStats.value.width && videoStats.value.height ? `${(videoStats.value.width / videoStats.value.height).toFixed(2)}:1` : '—')
const playbackTransport = computed(() => videoReady.value ? 'MP4 · HTTP' : imgLoaded.value ? 'JPEG · HTTP 轮询' : '—')
const videoCodec = computed(() => videoReady.value ? '浏览器未公开编码元数据' : imgLoaded.value ? 'JPEG' : '—')
const videoDecoder = computed(() => videoReady.value ? '浏览器原生解码（硬件/软件不可见）' : imgLoaded.value ? '浏览器 JPEG 解码' : '—')
const analyzerSession = computed<AnalyzerSessionStatus | undefined>(() => {
  const streamId = active.value?.id
  return streamId ? analyzerRuntime.value?.sessions?.[streamId] : undefined
})
const mediaConnection = computed(() => telemetry.value?.media?.status === 'ok' ? (telemetry.value?.media?.details?.mode || '在线') : '未连接')
const playbackState = computed(() => {
  const v = videoRef.value
  if (!v) return imgLoaded.value ? '帧预览中' : '未创建播放器'
  if (v.error) return `错误 ${v.error.code}`
  if (v.paused) return '已暂停'
  return videoReady.value ? '播放中' : '缓冲中'
})
const analyzerDecodeFps = computed(() => {
  const value = analyzerSession.value?.decode_fps ?? telemetry.value?.analyzer?.details?.decode_fps
  return value !== undefined && value !== '' ? `${value} fps` : '—'
})
const analyzerInferenceFps = computed(() => analyzerSession.value ? `${analyzerSession.value.inference_fps.toFixed(2)} fps` : '—')
const analyzerLatency = computed(() => {
  const session = analyzerSession.value
  return session ? `${session.infer_latency_ms.toFixed(1)} ms / ${session.queue_depth} / ${session.queue_capacity} 帧` : '—'
})
const analyzerFrames = computed(() => analyzerSession.value ? `${analyzerSession.value.frames_processed} / ${analyzerSession.value.frames_dropped}` : '—')
const analyzerResolution = computed(() => analyzerSession.value?.frame_width && analyzerSession.value.frame_height
  ? `${analyzerSession.value.frame_width} × ${analyzerSession.value.frame_height} → ${analyzerSession.value.analysis_width || analyzerSession.value.frame_width} × ${analyzerSession.value.analysis_height || analyzerSession.value.frame_height}`
  : '等待首帧')
const analyzerInputFps = computed(() => analyzerSession.value
  ? `${analyzerSession.value.input_fps > 0 ? `${analyzerSession.value.input_fps.toFixed(2)} fps` : '未上报'} / ${analyzerSession.value.target_fps} fps`
  : '—')
const analyzerInputFormat = computed(() => analyzerSession.value
  ? `${analyzerSession.value.input_codec || '编码未知'} / ${analyzerSession.value.decoder_backend || '后端未知'}`
  : '—')
const detectorDetails = computed(() => analyzerSession.value
  ? `${analyzerSession.value.enabled_detectors.join(', ') || '无'} / ${analyzerSession.value.loaded_detectors.join(', ') || '无'}`
  : '—')
const analyzerFrameAge = computed(() => analyzerSession.value?.last_frame_age_sec !== null && analyzerSession.value?.last_frame_age_sec !== undefined
  ? `${analyzerSession.value.last_frame_age_sec.toFixed(1)} 秒`
  : '无帧')
const analyzerLastDetection = computed(() => analyzerSession.value?.last_detection_at
  ? new Date(analyzerSession.value.last_detection_at * 1000).toLocaleString()
  : '尚无')
const sourceLabel = computed(() => {
  const source = videoRef.value?.currentSrc || mp4Src.value || frameBase
  if (!source) return '—'
  try {
    const url = new URL(source, window.location.origin)
    return `${url.protocol}//${url.host}${url.pathname}`
  } catch { return source.split('?')[0] }
})
const videoReadyState = computed(() => videoRef.value?.readyState ?? 0)
const videoNetworkState = computed(() => videoRef.value?.networkState ?? 0)
const modelState = computed(() => {
  if (analyzerSession.value) return analyzerSession.value.degraded ? '启用模型缺失' : '运行正常'
  const details = telemetry.value?.analyzer?.details || {}
  if (details.degraded === 'true') return '启用模型缺失'
  return details.degraded === 'false' ? '运行正常' : '未知'
})
const analyzerModelStatus = computed(() => modelState.value === '启用模型缺失' ? '降级运行' : modelState.value)
const mediaCapabilities = computed(() => {
  const details = telemetry.value?.media?.details || {}
  return `go2rtc:${details.has_go2rtc === 'true' ? '有' : '无'} · ffmpeg:${details.has_ffmpeg === 'true' ? '有' : '无'}`
})

function checkVideoStall() {
  const v = videoRef.value
  if (!v || !videoReady.value) return
  const t = v.currentTime
  if (lastVideoTime !== null && Math.abs(t - lastVideoTime) < 0.05) {
    videoStallCount++
    if (videoStallCount >= 3) {
      videoStallCount = 0
      void reloadVideo()
    }
  } else {
    videoStallCount = 0
  }
  lastVideoTime = t
}

async function reloadVideo() {
  stopVideoPreview()
  if (!store.activeStreamId) return
  await refreshToken()
  lastVideoTime = null
  videoStallCount = 0
}

function cancelTokenRequest() {
  if (tokenTimeout !== undefined) window.clearTimeout(tokenTimeout)
  tokenTimeout = undefined
  if (tokenRetryTimer !== undefined) window.clearTimeout(tokenRetryTimer)
  tokenRetryTimer = undefined
  tokenController?.abort()
  tokenController = null
}

function retryToken(sequence: number, streamId: string) {
  if (!mounted || sequence !== refreshSequence || store.activeStreamId !== streamId) return
  liveError.value = '直播连接失败，正在重试…'
  if (tokenRetryTimer !== undefined) return
  tokenRetryTimer = window.setTimeout(() => {
    tokenRetryTimer = undefined
    if (mounted && sequence === refreshSequence && store.activeStreamId === streamId) void refreshToken()
  }, 2000)
}

async function refreshToken() {
  const streamId = store.activeStreamId
  if (!mounted) return
  const sequence = ++refreshSequence
  cancelTokenRequest()
  if (!streamId) {
    lastStreamId = ''
    stopVideoPreview()
    boxes.value = []
    cancelDetectionRequest()
    cancelCalibrationRequest()
    calibration.value = null
    calibrationZones.value = []
    visibleCalibrationZoneIds.value = {}
    presets.value = []
    liveError.value = ''
    resetFramePreview()
    return
  }
  const switched = lastStreamId !== streamId
  lastStreamId = streamId
  if (switched) {
    videoStats.value = { width: 0, height: 0, fps: 0, dropped: 0, total: 0, bufferAhead: 0, bitrateKbps: 0, currentTime: 0 }
    previousQuality = { time: 0, total: 0 }
    webrtcNote.value = ''
    liveError.value = ''
    stopVideoPreview()
    boxes.value = []
    cancelDetectionRequest()
    cancelCalibrationRequest()
    calibration.value = null
    calibrationZones.value = []
    visibleCalibrationZoneIds.value = {}
    resetFramePreview()
    lastVideoTime = null
    videoStallCount = 0
    loadPresets()
    loadDetections()
    if (showCalibrationRegions.value) void loadCalibration()
  }
  closePC()
  // Detach the preceding media elements before mounting another camera's source.
  await nextTick()
  if (!mounted || sequence !== refreshSequence || store.activeStreamId !== streamId) return
  const controller = new AbortController()
  tokenController = controller
  const timeout = window.setTimeout(() => {
    if (tokenController !== controller) return
    tokenTimeout = undefined
    controller.abort()
    retryToken(sequence, streamId)
  }, 8000)
  tokenTimeout = timeout
  try {
    const res = await api.getLiveToken(streamId, controller.signal)
    // A slower token response from an earlier selection is stale.
    if (!mounted || controller.signal.aborted || sequence !== refreshSequence || store.activeStreamId !== streamId) return
    liveError.value = ''
    frameBase = res.frame_url
    frameTick()
    const stream = store.streams.find((item) => item.id === streamId)
    if (stream && !stream.internal_rtsp_url.startsWith('mock://')) {
      if (switched || !mp4Src.value) {
        startVideoPreview(res.mp4_url, streamId, res.expires_at)
      }
    }
  } catch {
    retryToken(sequence, streamId)
  } finally {
    window.clearTimeout(timeout)
    if (tokenTimeout === timeout) tokenTimeout = undefined
    if (tokenController === controller) tokenController = null
  }
}

function selectStream(streamId: string) {
  if (streamId === store.activeStreamId || !store.streams.some(stream => stream.id === streamId)) return
  store.activeStreamId = streamId
}

async function takeSnapshot() {
  if (!active.value || snapshotBusy.value) return
  snapshotBusy.value = true
  snapshotError.value = ''
  try {
    const res = await api.getSnapshot(active.value.id)
    snapPreview.value = res.snapshot_url
  } catch {
    snapshotError.value = '抓拍失败：当前没有可用的清晰画面，请稍后重试。'
  } finally {
    snapshotBusy.value = false
  }
}

function openAdd() {
  isEditing.value = false
  formOpen.value = true
  streamForm.value = { id: '', name: '', internal_rtsp_url: '', mi_device_id: '', mode: 'home', enabled: true }
}

function openEdit() {
  if (!active.value) return
  isEditing.value = true
  formOpen.value = true
  streamForm.value = {
    id: active.value.id,
    name: active.value.name,
    internal_rtsp_url: active.value.internal_rtsp_url,
    mi_device_id: active.value.mi_device_id || '',
    mode: active.value.mode,
    enabled: active.value.enabled,
  }
}

async function saveStream() {
  if (!streamForm.value.id || !streamForm.value.name) return
  if (isEditing.value) {
    await api.updateStream(streamForm.value.id, streamForm.value)
  } else {
    await api.createStream(streamForm.value)
  }
  formOpen.value = false
  await store.loadStreams()
  store.activeStreamId = streamForm.value.id
  await refreshToken()
}

async function onStreamSourceChanged() {
  const stream = store.activeStreamId
  try {
    await store.loadStreams()
    if (!mounted || store.activeStreamId !== stream) return
    lastStreamId = ''
    await refreshToken()
    await loadTelemetry()
  } catch {
    if (mounted && store.activeStreamId === stream) liveError.value = '清晰度配置更新后刷新失败，请重新连接摄像头。'
  }
}

async function switchMode(mode: string) {
  if (!active.value) return
  await api.setMode(active.value.id, mode)
  await store.loadStreams()
}

async function sendPTZ(cmd: string, presetId = 0) {
  if (!active.value) return
  const res = await api.ptz(active.value.id, cmd, presetId)
  ptzMsg.value = res.message
  await store.loadStreams()
}

async function loadPresets() {
  const stream = store.activeStreamId
  const sequence = ++presetSequence
  presets.value = []
  if (!stream) return
  try {
    const res = await api.getPresets(stream)
    if (!mounted || sequence !== presetSequence || store.activeStreamId !== stream) return
    presets.value = res.presets || []
  } catch {
    if (sequence === presetSequence && store.activeStreamId === stream) presets.value = []
  }
}

async function gotoNamedPreset(pid: number) {
  if (!active.value) return
  const res = await api.gotoPreset(active.value.id, pid)
  ptzMsg.value = res.message
  await store.loadStreams()
}

async function toggleAnalysis(enabled: boolean) {
  if (!active.value) return
  await api.setAnalysis(active.value.id, enabled)
  await store.loadStreams()
  await loadTelemetry()
}

async function loadDetections() {
  const stream = active.value?.id
  if (!showDetectionBoxes.value || !stream) {
    cancelDetectionRequest()
    boxes.value = []
    detectionError.value = ''
    return
  }
  if (detectionController) return
  const sequence = ++detectionSequence
  const controller = new AbortController()
  detectionController = controller
  detectionTimeout = window.setTimeout(() => controller.abort(), 5000)
  try {
    const res = await api.getLiveDetections(stream, controller.signal)
    if (!mounted || sequence !== detectionSequence || active.value?.id !== stream || !showDetectionBoxes.value) return
    if (res.stream_id !== stream) throw new Error('检测结果与当前摄像头不匹配')
    detectionError.value = ''
    if (active.value) active.value.analysis_active = res.analysis_active
    const threshold = Number(res.confidence_threshold)
    if (Number.isFinite(threshold) && threshold >= 0 && threshold <= 1) {
      confidenceThreshold.value = threshold
    }
    if (detectionExpiryTimer !== undefined) window.clearTimeout(detectionExpiryTimer)
    detectionExpiryTimer = undefined
    const age = res.frame_age_ms
    detectionFrameStatus.value = age === null || !Number.isFinite(age) ? 'waiting' : age < 0 || age >= 3000 ? 'stale' : 'fresh'
    boxes.value = !res.analysis_active || age === null || !Number.isFinite(age) || age < 0 || age >= 3000 ? [] : selectDetectionBoxes(res.detections || [])
    if (boxes.value.length) {
      const expiryTimer = window.setTimeout(() => {
        if (detectionExpiryTimer !== expiryTimer) return
        detectionExpiryTimer = undefined
        boxes.value = []
        detectionFrameStatus.value = 'stale'
      }, Math.max(0, 3000 - Number(age)))
      detectionExpiryTimer = expiryTimer
    }
  } catch {
    if (mounted && sequence === detectionSequence && active.value?.id === stream) {
      boxes.value = []
      detectionError.value = '检测结果暂不可用，正在重试…'
    }
  } finally {
    if (detectionController === controller) {
      if (detectionTimeout !== undefined) window.clearTimeout(detectionTimeout)
      detectionTimeout = undefined
      detectionController = null
    }
  }
}

const calibrationZoneTypes = ['rest_zones', 'danger_zones', 'cat_zones', 'bathroom_zones', 'bedroom_zones', 'entry_zones']
const calibrationZoneLabels: Record<string, string> = {
  rest_zones: '休息区',
  danger_zones: '危险区',
  cat_zones: '宠物禁区',
  bathroom_zones: '卫生间',
  bedroom_zones: '卧室',
  entry_zones: '大门',
}

function zoneColor(type: string, alpha: number) {
  if (type === 'danger_zones') return `rgba(239, 68, 68, ${alpha})`
  if (type === 'cat_zones') return `rgba(245, 158, 11, ${alpha})`
  if (type === 'bathroom_zones') return `rgba(168, 85, 247, ${alpha})`
  if (type === 'bedroom_zones') return `rgba(56, 189, 248, ${alpha})`
  if (type === 'entry_zones') return `rgba(236, 72, 153, ${alpha})`
  return `rgba(34, 197, 94, ${alpha})`
}

function normalizeCalibrationZones(value: any) {
  const zones: any[] = []
  const types = [...calibrationZoneTypes, ...Object.keys(value?.polygons || {}).filter((key: string) => !calibrationZoneTypes.includes(key))]
  for (const type of types) {
    const source = Array.isArray(value?.polygons?.[type]) ? value.polygons[type] : []
    source.forEach((zone: any, index: number) => {
      const points = Array.isArray(zone?.points)
        ? zone.points
          .filter((point: any) => Array.isArray(point) && point.length >= 2)
          .map((point: any) => [Number(point[0]), Number(point[1])])
          .filter((point: number[]) => point.every((item) => Number.isFinite(item) && item >= 0 && item <= 1))
        : []
      if (points.length < 3) return
      zones.push({
        id: `${type}:${index}`,
        type,
        name: String(zone?.name || `${calibrationZoneLabels[type] || type} ${index + 1}`),
        points,
      })
    })
  }
  return zones
}

async function loadCalibration() {
  const stream = active.value?.id
  if (!showCalibrationRegions.value || !stream) {
    cancelCalibrationRequest()
    calibration.value = null
    calibrationZones.value = []
    visibleCalibrationZoneIds.value = {}
    return
  }
  const sequence = ++calibrationSequence
  calibrationController?.abort()
  const controller = new AbortController()
  calibrationController = controller
  if (calibrationTimeout !== undefined) window.clearTimeout(calibrationTimeout)
  calibrationTimeout = window.setTimeout(() => controller.abort(), 5000)
  try {
    const result = await api.getCalibration(stream, controller.signal)
    if (!mounted || controller.signal.aborted || sequence !== calibrationSequence || active.value?.id !== stream || !showCalibrationRegions.value) return
    calibration.value = result
    const zones = normalizeCalibrationZones(result)
    calibrationZones.value = zones
    visibleCalibrationZoneIds.value = Object.fromEntries(zones.map((zone) => [zone.id, true]))
    const width = Number(result?.resolution_w)
    const height = Number(result?.resolution_h)
    if (width > 0 && height > 0 && (!videoStats.value.width || !videoStats.value.height)) {
      videoStats.value.width = width
      videoStats.value.height = height
    }
  } catch {
    if (mounted && sequence === calibrationSequence && active.value?.id === stream) {
      calibration.value = null
      calibrationZones.value = []
      visibleCalibrationZoneIds.value = {}
    }
  } finally {
    if (calibrationController === controller) {
      if (calibrationTimeout !== undefined) window.clearTimeout(calibrationTimeout)
      calibrationTimeout = undefined
      calibrationController = null
    }
  }
}

function cancelCalibrationRequest() {
  calibrationSequence++
  calibrationController?.abort()
  calibrationController = null
  if (calibrationTimeout !== undefined) window.clearTimeout(calibrationTimeout)
  calibrationTimeout = undefined
}

function cancelDetectionRequest() {
  detectionSequence++
  detectionController?.abort()
  detectionController = null
  if (detectionTimeout !== undefined) window.clearTimeout(detectionTimeout)
  if (detectionExpiryTimer !== undefined) window.clearTimeout(detectionExpiryTimer)
  detectionTimeout = undefined
  detectionExpiryTimer = undefined
  detectionError.value = ''
  detectionFrameStatus.value = 'waiting'
}

function selectDetectionBoxes(detections: any[]) {
  const tracks = new Set<string>()
  return [...detections].sort((a, b) => Number(b.wall_time_ms || 0) - Number(a.wall_time_ms || 0)).filter((d) => {
    const box = d.bbox
    if (!box || !['PERSON', 'PET', 'FIRE', 'SMOKE'].includes(d.type) || !Number.isFinite(Number(d.confidence)) || Number(d.confidence) < confidenceThreshold.value || Number(d.confidence) > 1) return false
    if (![box.x, box.y, box.w, box.h].every(Number.isFinite) || box.w <= 0 || box.h <= 0 || box.x >= 1 || box.y >= 1 || box.x + box.w <= 0 || box.y + box.h <= 0) return false
    const key = d.track_id ? `${d.type}:${d.track_id}` : d.event_id
    if (tracks.has(key)) return false
    tracks.add(key)
    return true
  })
}

function boxStyle(d: any) {
  const left = Math.max(0, d.bbox.x)
  const top = Math.max(0, d.bbox.y)
  return {
    left: pct(left),
    top: pct(top),
    width: pct(Math.min(1, d.bbox.x + d.bbox.w) - left),
    height: pct(Math.min(1, d.bbox.y + d.bbox.h) - top),
  }
}

function pct(v: number) {
  return Math.min(100, Math.max(0, v * 100)) + '%'
}

function detLabel(d: any) {
  const names: Record<string, string> = { PERSON: '人员', PET: '宠物', FIRE: '火焰', SMOKE: '烟雾' }
  return (names[d.type] || d.type) + ' ' + Math.round((d.confidence || 0) * 100) + '%'
}

async function scanLAN() {
  scanning.value = true
  try {
    const res = await api.discoverCameras()
    discovered.value = res.cameras || []
  } finally {
    scanning.value = false
  }
}

async function loadMiDevices() {
  miHint.value = ''
  try {
    const creds = await api.getMiCreds()
    if (!creds.configured) {
      miHint.value = '尚未登录小米账号。'
      return
    }
    const res = await api.miDevices()
    miDevices.value = res.devices || []
    if (!miDevices.value.length) {
      miHint.value = '未查询到米家设备或凭据已过期。'
    }
  } catch {
    miHint.value = '查询米家设备失败，请先登录小米账号。'
  }
}

function pickDiscovered(c: any) {
  streamForm.value.id = c.device_id ? `cam_${c.device_id}` : `cam_${c.ip.replaceAll('.', '_')}`
  streamForm.value.name = `小米摄像头 (${c.ip})`
  streamForm.value.internal_rtsp_url = `rtsp://${c.ip}/live/ch00_0`
}

async function pickMiDevice(d: any) {
  const creds = await api.getMiCreds()
  const uid = creds.user_id || 'YOUR_USER_ID'
  streamForm.value.id = `mi_${d.did}`
  streamForm.value.name = d.name || d.model
  streamForm.value.mi_device_id = d.did
  streamForm.value.internal_rtsp_url = `xiaomi://${uid}:cn@${d.localip}?did=${d.did}&model=${d.model}`
}

async function removeStream() {
  if (!active.value) return
  await api.deleteStream(active.value.id)
  await store.loadStreams()
  await refreshToken()
}

async function loadTelemetry() {
  const [system, analyzer] = await Promise.allSettled([api.getSystemStatus(), api.getAnalyzerStatus()])
  if (system.status === 'fulfilled') telemetry.value = system.value
  if (analyzer.status === 'fulfilled') analyzerRuntime.value = analyzer.value
}

onMounted(async () => {
  mounted = true
  measurePreview()
  if (typeof ResizeObserver !== 'undefined' && videoBoxRef.value) {
    previewObserver = new ResizeObserver(measurePreview)
    previewObserver.observe(videoBoxRef.value)
  }
  timer = window.setInterval(refreshToken, 45000)
  telemetryTimer = window.setInterval(loadTelemetry, 5000)
  detectionTimer = window.setInterval(loadDetections, 500)
  frameTimer = window.setInterval(frameTick, 900)
  stallTimer = window.setInterval(checkVideoStall, 2000)
  metricsTimer = window.setInterval(updateVideoStats, 1000)
  await store.loadStreams()
  if (!mounted) return
  await refreshToken()
  if (!mounted) return
  await loadTelemetry()
  loadDetections()
})

watch(() => store.activeStreamId, () => { void refreshToken() }, { flush: 'sync' })
watch(showDetectionBoxes, (visible) => {
  try { window.localStorage.setItem('ding-butler.live.show-detection-boxes', String(visible)) } catch { /* Storage may be disabled. */ }
  cancelDetectionRequest()
  boxes.value = []
  detectionError.value = ''
  if (visible) void loadDetections()
})
watch(showCalibrationRegions, (visible) => {
  try { window.localStorage.setItem('ding-butler.live.show-calibration-regions', String(visible)) } catch { /* Storage may be disabled. */ }
  if (!visible) {
    cancelCalibrationRequest()
  } else if (!calibration.value) {
    void loadCalibration()
  }
})

// Vue clears template refs before onUnmounted; release media while it still exists.
onBeforeUnmount(stopVideoPreview)

onUnmounted(() => {
  mounted = false
  previewObserver?.disconnect()
  refreshSequence++
  cancelDetectionRequest()
  cancelCalibrationRequest()
  cancelTokenRequest()
  if (timer) clearInterval(timer)
  if (telemetryTimer) clearInterval(telemetryTimer)
  if (detectionTimer) clearInterval(detectionTimer)
  if (frameTimer) clearInterval(frameTimer)
  if (stallTimer) clearInterval(stallTimer)
  if (metricsTimer) clearInterval(metricsTimer)
  resetFramePreview()
  closePC()
})
</script>

<style scoped>
.live-grid { display: grid; grid-template-columns: minmax(0, 1fr) 310px; gap: 20px; align-items: start; }
.player-card { min-width: 0; overflow-wrap: anywhere; }
.header-row { display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; gap: 8px; flex-wrap: wrap; }
.header-row > div { min-width: 0; max-width: 100%; }
.row-gap { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; min-width: 0; }
.select, .input {
  background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; width: 100%; min-width: 0; max-width: 100%;
}
.header-row .select { width: auto; max-width: min(240px, 100%); }
.camera-picker { display: flex; gap: 8px; overflow-x: auto; padding-bottom: 12px; }
.camera-choice { display: grid; gap: 2px; flex: 0 0 auto; padding: 8px 14px; border: 1px solid var(--border); border-radius: 8px; background: var(--bg); cursor: pointer; text-align: left; }
.camera-choice small { color: var(--muted); font-size: 11px; }
.camera-choice.selected { border-color: var(--accent); background: var(--panel-alt); }
.camera-choice.selected > span { color: var(--accent); }
.video-box {
  position: relative; background: #020617; border-radius: 10px; overflow: hidden; aspect-ratio: 16 / 9;
  display: flex; align-items: center; justify-content: center; border: 1px solid var(--border);
}
.video-img { width: 100%; height: 100%; object-fit: contain; display: block; }
.snapshot-error { margin-top: 8px; color: var(--danger); font-size: 13px; }
.video-loading { position: absolute; color: var(--muted); font-size: 13px; padding: 12px; text-align: center; }
.preview-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 16px; margin-top: 10px; font-size: 13px; }
.box-toggle { display: inline-flex; align-items: center; gap: 6px; cursor: pointer; flex-shrink: 0; }
.box-toggle input { width: 16px; height: 16px; accent-color: var(--accent); }
.overlay-hint { font-size: 12px; }
.det-overlay { position: absolute; pointer-events: none; z-index: 5; }
.zone-overlay { position: absolute; pointer-events: none; z-index: 4; overflow: visible; }
.zone-controls {
  position: absolute; right: 10px; bottom: 10px; z-index: 8; display: flex; flex-direction: column; gap: 5px;
  max-width: min(240px, calc(100% - 20px)); padding: 8px 10px; border: 1px solid rgba(255,255,255,.2);
  border-radius: 8px; background: rgba(2, 6, 23, .82); color: #fff; font-size: 12px; backdrop-filter: blur(4px);
  max-height: 50%; overflow-y: auto; pointer-events: auto; box-shadow: 0 4px 16px rgba(0,0,0,.24);
}
.zone-toggle { display: flex; align-items: center; gap: 6px; min-width: 0; cursor: pointer; }
.zone-toggle input { width: 14px; height: 14px; flex: 0 0 auto; accent-color: var(--zone-color, var(--accent)); }
.zone-toggle span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.zone-toggle span::before { content: ''; display: inline-block; width: 7px; height: 7px; margin: 0 5px 1px 0; border-radius: 50%; background: var(--zone-color, var(--accent)); }
.det-box { position: absolute; border: 2px solid; border-radius: 4px; box-sizing: border-box; }
.det-box.det-pet { border-color: #f59e0b; }
.det-box.det-person { border-color: #38bdf8; }
.det-box.det-fire { border-color: #ef4444; }
.det-box.det-smoke { border-color: #c4b5fd; }
.det-label { position: absolute; top: 0; left: 0; background: rgba(0,0,0,.6); color: #fff; font-size: 11px; padding: 1px 6px; border-radius: 2px; white-space: nowrap; }
.telemetry-bar {
  display: flex; gap: 16px; flex-wrap: wrap; margin-top: 10px; padding: 8px 12px;
  background: var(--panel-alt); border-radius: 8px; font-size: 12px; color: var(--muted);
}
.telemetry-bar strong { color: var(--text); }
.stream-info-card { margin-top: 14px; padding: 14px; background: var(--panel-alt); }
.info-caption { margin-top: 4px; font-size: 12px; }
.info-link { flex-shrink: 0; font-size: 12px; text-decoration: underline; }
.stream-info-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 8px; }
.info-item { display: flex; flex-direction: column; gap: 5px; min-width: 0; padding: 10px; border: 1px solid var(--border); border-radius: 8px; background: var(--panel); }
.info-item > span { color: var(--muted); font-size: 11px; }
.info-item > strong { font-size: 13px; overflow-wrap: anywhere; }
.stream-advanced { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--border); }
.stream-advanced summary { cursor: pointer; color: var(--muted); font-size: 12px; }
.advanced-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; margin-top: 10px; }
.advanced-grid > div { display: flex; flex-direction: column; gap: 4px; min-width: 0; font-size: 11px; }
.advanced-grid code { overflow-wrap: anywhere; color: var(--text); }
.ok-txt { color: var(--ok) !important; }
.stopped-txt { color: var(--warn) !important; }
.stale-banner {
  background: rgba(245,158,11,.15); border: 1px solid var(--warn); color: #fde68a;
  padding: 10px 12px; border-radius: 8px; margin-bottom: 12px; font-size: 13px;
}
.side-col { display: flex; flex-direction: column; gap: 16px; min-width: 0; }
.side-col > .card { min-width: 0; overflow-wrap: anywhere; }
.mode-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
.ptz-pad { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
.mode-grid .btn, .ptz-pad .btn { min-width: 0; padding-inline: 8px; white-space: normal; }
.add-box { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; min-width: 0; }
.disc-list { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.disc-list .btn { max-width: 100%; white-space: normal; overflow-wrap: anywhere; }
.mini-btn { font-size: 12px; padding: 4px 10px; }
.modal-mask {
  --modal-pad-top: max(12px, env(safe-area-inset-top, 0px));
  --modal-pad-bottom: max(12px, env(safe-area-inset-bottom, 0px));
  position: fixed; inset: 0; background: rgba(0,0,0,.72); display: flex; align-items: center; justify-content: center; z-index: 120;
  padding: var(--modal-pad-top) max(12px, env(safe-area-inset-right, 0px)) var(--modal-pad-bottom) max(12px, env(safe-area-inset-left, 0px));
}
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: 12px; padding: 18px; width: min(680px, 100%); min-width: 0; max-height: calc(100vh - var(--modal-pad-top) - var(--modal-pad-bottom)); max-height: calc(100dvh - var(--modal-pad-top) - var(--modal-pad-bottom)); overflow-y: auto; overscroll-behavior: contain; }
.modal-card img { display: block; max-height: 70vh; object-fit: contain; }
.muted { color: var(--muted); }
h3 { margin: 0 0 12px 0; font-size: 15px; }
@media (max-width: 1200px) {
  .live-grid { grid-template-columns: minmax(0, 1fr); }
  .side-col { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .side-col > .card:last-child { grid-column: 1 / -1; }
}
@media (max-width: 640px) {
  .live-grid { gap: 12px; }
  .header-row { align-items: flex-start; }
  .header-row > .row-gap { width: 100%; }
  .header-row .select { width: 100%; max-width: none; flex-basis: 100%; }
  .side-col, .add-box { grid-template-columns: minmax(0, 1fr); }
  .side-col { gap: 12px; }
  .telemetry-bar { gap: 8px 12px; }
  .stream-info-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .modal-card { padding: 14px; }
  .modal-card > .row-gap .btn { flex: 1 1 140px; white-space: normal; }
}
@media (max-width: 380px) {
  .stream-info-grid, .advanced-grid { grid-template-columns: minmax(0, 1fr); }
}
summary { cursor: pointer; }
.stream-info-card > summary { font-weight: 600; }
.stream-info-card[open] > summary { margin-bottom: 12px; }
.camera-tools { position: relative; }
.camera-tools summary { padding: 9px 12px; border: 1px solid var(--border); border-radius: 8px; font-size: 14px; }
.camera-tools[open] > div { position: absolute; top: calc(100% + 4px); right: 0; min-width: 140px; z-index: 5; padding: 6px; background: var(--panel); border: 1px solid var(--border); border-radius: 8px; display: grid; }
.camera-tools .btn { text-align: left; }
@media (max-width: 640px) { .camera-tools summary { min-height: 44px; } }
</style>
