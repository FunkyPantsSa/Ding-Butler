<template>
  <div class="live-grid">
    <div class="card player-card">
      <div class="header-row">
        <div>
          <h1 class="page-title">实时看护</h1>
          <span class="muted" v-if="active">
            {{ active.name }} ({{ active.id }}) · {{ streamModeLabel }}
            <span v-if="!active.enabled" class="badge badge-medium">已停用</span>
          </span>
        </div>
        <span v-if="active" :class="['badge', videoReady || imgLoaded || shownFrame ? 'badge-ok' : 'badge-medium']">
          {{ resumingLive || frameStale || (shownFrame && detectionFrameStatus === 'stale') ? '恢复中' : videoReady || imgLoaded || shownFrame ? '画面已连接' : '等待画面' }}
        </span>
      </div>

      <div v-if="active?.calibration_stale" class="stale-banner">
        ⚠️ 检测到云台已转动，当前标定区域可能偏移，请前往 <RouterLink to="/calibration" style="text-decoration:underline">区域标定</RouterLink> 重新确认！
      </div>

      <div v-show="active" ref="videoBoxRef" class="video-box">
        <canvas ref="heldFrameRef" v-show="holdingFrame && !videoReady && !imgLoaded" class="video-img held-frame" aria-hidden="true" />
        <video
          v-for="player in videoPlayers"
          :key="player.id"
          :ref="(element) => setVideoElement(player.id, element)"
          :src="player.src"
          autoplay
          playsinline
          muted
          class="video-img live-video"
          :class="{ 'live-video-pending': player.id !== videoPlayers[0]?.id || !videoReady }"
          :aria-hidden="player.id !== videoPlayers[0]?.id || !videoReady"
          @loadedmetadata="onVideoLoaded(player, $event)"
          @loadeddata="onVideoLoaded(player, $event)"
          @playing="onVideoLoaded(player, $event)"
          @ended="onVideoEnded(player, $event)"
          @error="onVideoError(player, $event)"
        />
        <canvas ref="jpegCanvasRef" v-show="!videoReady && (imgLoaded || shownFrame)" width="1920" height="1080"
          class="video-img live-video" role="img" :aria-label="shownFrame ? '同帧分析预览' : '实时帧预览'" />
        <img v-if="frameUrl" :key="frameUrl" :src="frameUrl" class="jpeg-decoder" alt="" hidden
          @load="onFrameLoaded($event)" @error="onFrameError($event)" />
        <template v-for="frame in analyzedFrames" :key="frame.id">
          <img v-if="frame.id !== shownFrameID" :src="frame.url" class="analyzed-jpeg-decoder" alt="" hidden
            @load="showAnalyzedFrame(frame, $event)" @error="discardAnalyzedFrame(frame)" />
        </template>
        <div v-if="!videoReady && !shownFrame && !imgLoaded" class="video-loading" role="status">
          {{ holdingFrame ? '正在恢复实时画面…' : liveError || (active?.internal_rtsp_url.startsWith('mock://') ? '正在加载测试画面…' : '正在连接摄像头，等待真实画面…') }}
          <span v-if="lastFrameAt" class="last-frame">上次收到画面 {{ frameTimeLabel }}</span>
        </div>
        <div v-else-if="resumingLive || (shownFrame && detectionFrameStatus === 'stale') || (imgLoaded && frameStale)" class="preview-recovering" role="status">
          画面暂未更新，正在恢复…<span v-if="lastFrameAt" class="last-frame">上次收到画面 {{ frameTimeLabel }}</span>
        </div>
        <div v-if="showDetectionBoxes && shownFrame && boxes.length" class="det-overlay" :style="overlayStyle">
          <div v-for="d in boxes" :key="d.event_id" class="det-box" :class="'det-' + d.type.toLowerCase()" :style="boxStyle(d)">
            <span class="det-label">{{ detLabel(d) }}</span>
          </div>
        </div>
        <svg
          v-if="showCalibrationRegions && (videoReady || imgLoaded || shownFrame) && visibleCalibrationZones.length"
          class="zone-overlay"
          :style="overlayStyle"
          viewBox="0 0 1 1"
          preserveAspectRatio="none"
          aria-hidden="true"
        >
          <polygon
            v-for="zone in visibleCalibrationZones"
            :key="zone.id"
            :points="zone.points.map((point: number[]) => point.join(',')).join(' ')"
            :fill="zoneColor(zone.type, 0.18)"
            :stroke="zoneColor(zone.type, 0.95)"
            stroke-width="0.003"
          />
        </svg>
        <div v-if="showCalibrationRegions && calibrationZones.length > 1 && (videoReady || imgLoaded || shownFrame)" class="zone-controls" aria-label="标定区域显隐">
          <strong>显示区域</strong>
          <label v-for="zone in calibrationZones" :key="zone.id" class="zone-toggle">
            <input v-model="visibleCalibrationZoneIds[zone.id]" type="checkbox" />
            <span :style="{ '--zone-color': zoneColor(zone.type, 1) }">{{ zone.name }}</span>
          </label>
        </div>
      </div>
      <div v-if="!active" class="live-empty">
        <p class="muted">{{ streamListError || '暂无摄像头，添加设备后可查看实时画面。' }}</p>
        <button v-if="streamListError" class="btn" @click="loadCameraList">重试加载</button>
        <button v-else class="btn btn-primary" @click="openAdd">添加摄像头</button>
      </div>
      <div v-if="active" class="live-actions">
        <CameraPicker class="live-camera-picker" :cameras="store.streams"
          :selected-id="store.activeStreamId" label="切换摄像头" @select="selectStream" />
        <button class="btn" :disabled="snapshotBusy" @click="takeSnapshot">{{ snapshotBusy ? '抓拍中…' : '抓拍' }}</button>
        <button v-if="canFullscreen" class="btn" @click="fullscreen">全屏</button>
        <details v-dismiss-action-menu class="camera-tools">
          <summary>设备操作</summary>
          <div class="row-gap">
            <button class="btn" @click="openEdit">编辑摄像头</button>
            <button class="btn" @click="openAdd">添加摄像头</button>
            <button v-if="store.streams.length > 1" class="btn" @click="removeStream">删除摄像头</button>
            <RouterLink class="btn" :to="{ name: 'stream-relay', query: { stream_id: active.id } }">中转诊断</RouterLink>
          </div>
        </details>
      </div>
      <div v-if="active" class="preview-controls">
        <label class="box-toggle">
          <input v-model="showDetectionBoxes" type="checkbox" />
          显示检测框
        </label>
        <label class="box-toggle">
          <input v-model="showCalibrationRegions" type="checkbox" />
          显示标定区域
        </label>
        <span v-if="showDetectionBoxes" class="muted overlay-hint" role="status">{{ detectionOverlayHint }}</span>
        <span v-if="showCalibrationRegions" class="muted overlay-hint" role="status">{{ calibrationOverlayHint }}</span>
      </div>
      <div v-if="snapshotError" class="snapshot-error" role="alert">{{ snapshotError }}</div>
      <div v-if="videoError && (!shownFrame || resumingLive)" class="playback-warning" role="status">
          {{ videoError }}{{ imgLoaded ? (frameStale ? ' 实时帧暂未更新。' : ' 当前使用实时帧预览。') : frameUnavailable ? ' 暂时也没有可用的实时帧，正在重试。' : ' 正在尝试实时帧预览。' }}
      </div>

      <details v-if="active" class="card stream-info-card">
        <summary>视频与分析诊断</summary>
        <div v-if="telemetry" class="telemetry-bar">
          <span>分析服务: <strong :class="telemetry.analyzer?.status === 'ok' ? 'ok-txt' : ''">{{ telemetry.analyzer?.status }}</strong></span>
          <span>分析状态: <strong :class="active?.analysis_active ? 'ok-txt' : 'stopped-txt'">{{ active?.analysis_active ? '运行中' : '已停止' }}</strong></span>
          <span>帧率: <strong>{{ telemetry.analyzer?.details?.decode_fps || '0' }} fps</strong></span>
          <span>已处理帧（会话启动以来）: <strong>{{ telemetry.analyzer?.details?.frames_processed || '0' }}</strong></span>
          <span>模型状态: <strong>{{ analyzerModelStatus }}</strong></span>
          <span>媒体模式: <strong>{{ telemetry.media?.details?.mode || '未知' }}</strong></span>
        </div>
        <div class="top-bar">
          <div>
            <div class="muted info-caption">播放器与媒体链路实时采样，切换摄像头后自动刷新</div>
          </div>
          <RouterLink to="/settings/analysis-service" class="muted info-link">分析服务详情 →</RouterLink>
          <span :class="['badge', videoReady || imgLoaded || shownFrame ? 'badge-ok' : 'badge-low']">
            {{ shownFrame ? '同帧分析预览' : videoReady ? '视频解码中' : imgLoaded ? 'JPEG 帧预览' : '等待画面' }}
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

    <aside class="live-sidebar" aria-label="摄像头控制与最近告警">
      <div v-if="active" class="card camera-controls">
        <section aria-labelledby="duty-mode-title">
          <h2 id="duty-mode-title">值守模式</h2>
          <div class="mode-grid">
            <button v-for="mode in modes" :key="mode.id" type="button" class="btn"
              :aria-pressed="active.mode === mode.id" :disabled="modeUpdating" @click="switchMode(mode.id)">{{ mode.label }}</button>
          </div>
          <p v-if="modeError" class="snapshot-error control-feedback" role="alert">{{ modeError }}</p>
        </section>

        <section v-if="active.internal_rtsp_url.startsWith('xiaomi://')" aria-label="小米摄像头预置位">
          <XiaomiPresetManager :camera="active" compact @pointing-changed="xiaomiPointingChanged" />
          <RouterLink class="control-link" :to="{ name: 'cameras', query: { stream_id: active.id } }">管理预置位</RouterLink>
        </section>
        <section v-else aria-labelledby="ptz-title">
          <header class="control-heading">
            <h2 id="ptz-title">云台控制 <small>ONVIF</small></h2>
            <button type="button" class="btn stop-motion" @click="sendPTZ('stop')">停止</button>
          </header>
          <div class="ptz-controls">
            <div class="ptz-pad" role="group" aria-label="云台方向">
              <button v-for="direction in ptzDirections" :key="direction.command" type="button" class="btn"
                :class="'ptz-' + direction.command" :aria-label="direction.label" :title="direction.label"
                @click="sendPTZ(direction.command)">
                <NavIcon :path="direction.icon" />
                <span v-if="direction.command === 'home'">归位</span>
              </button>
            </div>
            <div class="ptz-presets" role="group" aria-label="快速预置位">
              <div class="preset-buttons">
                <template v-if="presets.length">
                  <button v-for="preset in presets" :key="preset.preset_id" type="button" class="btn"
                    @click="gotoNamedPreset(preset.preset_id)">{{ preset.name }}</button>
                </template>
                <template v-else>
                  <button type="button" class="btn" @click="sendPTZ('preset', 1)">预置位 1</button>
                  <button type="button" class="btn" @click="sendPTZ('preset', 2)">预置位 2</button>
                </template>
              </div>
              <RouterLink class="control-link" :to="{ name: 'cameras', query: { stream_id: active.id } }">管理预置位</RouterLink>
            </div>
          </div>
          <p v-if="ptzMsg" class="control-feedback" :class="ptzFailed ? 'snapshot-error' : 'muted'" :role="ptzFailed ? 'alert' : 'status'">{{ ptzMsg }}</p>
        </section>

        <section aria-labelledby="live-analysis-title">
          <header class="control-heading">
            <h2 id="live-analysis-title">智能分析</h2>
            <span :class="['badge', active.analysis_active ? 'badge-ok' : 'analysis-stopped']" role="status">
              {{ analysisActionBusy ? '更新中…' : active.analysis_active ? '运行中' : '已停止' }}
            </span>
          </header>
          <div class="analysis-actions">
            <p class="muted">停止分析后，直播与录像继续。</p>
            <button type="button" :class="['btn', active.analysis_active ? '' : 'btn-primary']" :disabled="analysisActionBusy"
              @click="toggleAnalysis(!active.analysis_active)">{{ active.analysis_active ? '停止分析' : '开始分析' }}</button>
          </div>
          <p v-if="analysisActionError" class="snapshot-error control-feedback" role="alert">{{ analysisActionError }}</p>
        </section>
      </div>

      <section class="card live-alerts" aria-labelledby="live-alerts-title">
        <header><h2 id="live-alerts-title">最近告警</h2><RouterLink to="/events">全部事件 ›</RouterLink></header>
        <p v-if="recentAlertsLoading" class="muted" role="status">正在加载告警…</p>
        <p v-if="recentAlertsError" class="snapshot-error" role="alert">{{ recentAlertsError }}
          <button class="btn" @click="loadRecentAlerts">重试</button>
        </p>
        <p v-else-if="!recentAlertsLoading && !recentAlerts.length" class="muted">暂无告警事件</p>
        <ul v-if="recentAlerts.length">
          <li v-for="event in recentAlerts" :key="event.id">
            <RouterLink :to="eventLink(event.id)">
              <div><strong>{{ event.rule_name || eventTypeName(event.event_type) }}</strong>
                <span :class="['badge', `badge-${event.severity}`]">{{ severityLabels[event.severity] }}</span></div>
              <div class="alert-meta">
                <span class="muted">{{ store.streams.find(camera => camera.id === event.stream_id)?.name || event.stream_id }}</span>
                <time class="muted">{{ new Date(event.occurred_at).toLocaleString('zh-CN') }}</time>
              </div>
            </RouterLink>
          </li>
        </ul>
      </section>
    </aside>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, onUnmounted, ref, shallowReactive, watch, type ComponentPublicInstance } from 'vue'
import { eventLink } from '../router/navigation'
import { eventTypeName, severityLabels } from '../utils/eventLabels'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { api, type AnalyzerRuntimeStatus, type AnalyzerSessionStatus, type DetectionEvent, type StreamPreset } from '../api/client'
import CameraPicker from '../components/CameraPicker.vue'
import NavIcon from '../components/NavIcon.vue'
import XiaomiPresetManager from '../components/XiaomiPresetManager.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const route = useRoute()
const router = useRouter()
const active = computed(() => store.activeStream)
const streamListError = ref('')
const lastFrameAt = ref(0)
const frameTimeLabel = computed(() => new Date(lastFrameAt.value).toLocaleTimeString('zh-CN', { hour12: false }))
const recentAlerts = computed(() => store.events.slice(0, 6))
const recentAlertsLoading = ref(false)
const recentAlertsError = ref('')
const canFullscreen = typeof document !== 'undefined' && document.fullscreenEnabled

async function loadRecentAlerts() {
  if (recentAlertsLoading.value) return
  recentAlertsLoading.value = true
  recentAlertsError.value = ''
  try { await store.loadEvents({ page_size: '6' }) }
  catch { if (mounted) recentAlertsError.value = '无法加载最近告警。' }
  finally { recentAlertsLoading.value = false }
}

async function fullscreen() {
  try { await videoBoxRef.value?.requestFullscreen() }
  catch { snapshotError.value = '当前无法进入全屏。' }
}
const frameUrl = ref('')
const imgLoaded = ref(false)
const frameStale = ref(false)
const jpegCanvasRef = ref<HTMLCanvasElement | null>(null)
type LiveVideo = { id: number; src: string; streamId: string; expiresAt: number }
const videoPlayers = ref<LiveVideo[]>([])
const videoElements = shallowReactive(new Map<number, HTMLVideoElement>())
const videoRef = computed(() => videoElements.get(videoPlayers.value[0]?.id) ?? null)
let nextVideoID = 0
const frameUnavailable = ref(false)
const videoReady = ref(false)
const videoError = ref('')
const liveError = ref('')
const snapPreview = ref('')
const snapshotBusy = ref(false)
const snapshotError = ref('')
const analysisActionBusy = ref(false)
const analysisActionError = ref('')
const heldFrameRef = ref<HTMLCanvasElement | null>(null)
const holdingFrame = ref(false)
let heldFrameTimer: number | undefined
const videoBoxRef = ref<HTMLElement | null>(null)
const previewSize = ref({ width: 0, height: 0 })
let previewObserver: ResizeObserver | undefined
const ptzMsg = ref('')
const ptzFailed = ref(false)
let ptzSequence = 0
const modeUpdating = ref(false)
const modeError = ref('')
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
type AnalyzedFrame = { id: string; streamId: string; url: string; boxes: DetectionEvent[]; expiresAt: number }
const analyzedFrames = ref<AnalyzedFrame[]>([])
const shownFrameID = ref('')
const shownFrame = computed(() => analyzedFrames.value.find(frame => frame.id === shownFrameID.value))
const pendingAnalyzedFrame = computed(() => analyzedFrames.value.find(frame => frame.id !== shownFrameID.value))
const resumingLive = ref(false)
const boxes = computed(() => detectionFrameStatus.value === 'fresh' && !resumingLive.value ? shownFrame.value?.boxes ?? [] : [])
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
let frameDecodeTimer: number | undefined
let frameStaleTimer: number | undefined
let tokenController: AbortController | null = null
let tokenTimeout: number | undefined
let tokenRetryTimer: number | undefined
let videoLoadTimer: number | undefined
let videoExpiryTimer: number | undefined
let lastStreamId = ''
let refreshSequence = 0
let detectionSequence = 0
let detectionController: AbortController | null = null
let detectionTimeout: number | undefined
let detectionExpiryTimer: number | undefined
let detectionFallbackTimer: number | undefined
let awaitingAnalysisRecovery = false
let recoveryFrameID = ''
let nextDetectionCheck = 0
let calibrationSequence = 0
let calibrationController: AbortController | null = null
let calibrationTimeout: number | undefined
let presetSequence = 0
let mounted = false

const streamModeLabel = computed(() => shownFrame.value ? '同帧分析预览' : videoReady.value ? 'MP4 实时流' : '实时预览流')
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
  try { return window.localStorage.getItem('ding-butler.live.show-detection-boxes') === 'true' } catch { return false }
}

function readCalibrationRegionPreference() {
  try { return window.localStorage.getItem('ding-butler.live.show-calibration-regions') !== 'false' } catch { return true }
}

function measurePreview() {
  const element = videoBoxRef.value
  if (element) previewSize.value = { width: element.clientWidth, height: element.clientHeight }
}

const modes = [
  { id: 'home', label: '在家照护' },
  { id: 'away', label: '无人值守' },
  { id: 'pet', label: '宠物模式' },
  { id: 'night', label: '夜间加强' },
]

const ptzDirections = [
  { command: 'up', label: '向上', icon: 'm6 15 6-6 6 6' },
  { command: 'left', label: '向左', icon: 'm15 6-6 6 6 6' },
  { command: 'home', label: '归位', icon: 'M18 12a6 6 0 1 1-12 0 6 6 0 0 1 12 0ZM12 3v4m0 10v4M3 12h4m10 0h4' },
  { command: 'right', label: '向右', icon: 'm9 6 6 6-6 6' },
  { command: 'down', label: '向下', icon: 'm6 9 6 6 6-6' },
]

function setVideoElement(id: number, element: Element | ComponentPublicInstance | null) {
  if (element) videoElements.set(id, element as HTMLVideoElement)
  else videoElements.delete(id)
}

function isCurrentVideo(player: LiveVideo, event: Event) {
  return mounted && player.streamId === store.activeStreamId && videoPlayers.value.some(item => item.id === player.id)
    && event.currentTarget === videoElements.get(player.id)
}

function clearHeldFrame() {
  if (heldFrameTimer !== undefined) window.clearTimeout(heldFrameTimer)
  heldFrameTimer = undefined
  holdingFrame.value = false
  if (heldFrameRef.value) heldFrameRef.value.width = 0
}

function holdCurrentFrame() {
  const video = videoRef.value
  const canvas = heldFrameRef.value
  if (!video || !canvas || !videoReady.value || videoPlayers.value[0]?.streamId !== store.activeStreamId ||
    video.readyState < 2 || !video.videoWidth || !video.videoHeight) return
  clearHeldFrame()
  const scale = Math.min(1, 1280 / video.videoWidth, 720 / video.videoHeight)
  canvas.width = Math.max(1, Math.round(video.videoWidth * scale))
  canvas.height = Math.max(1, Math.round(video.videoHeight * scale))
  try {
    const drawing = canvas.getContext('2d')
    if (!drawing) return
    drawing.drawImage(video, 0, 0, canvas.width, canvas.height)
    holdingFrame.value = true
    heldFrameTimer = window.setTimeout(clearHeldFrame, 8000)
  } catch {
    clearHeldFrame()
  }
}

function clearVideoLoadTimer() {
  if (videoLoadTimer !== undefined) window.clearTimeout(videoLoadTimer)
  videoLoadTimer = undefined
}

function clearVideoExpiryTimer() {
  if (videoExpiryTimer !== undefined) window.clearTimeout(videoExpiryTimer)
  videoExpiryTimer = undefined
}

function removeVideoPlayer(id: number) {
  const video = videoElements.get(id)
  // Invalidate events before load() cancels the old request. Removing a video
  // element alone can leave its live MP4 connection streaming in Firefox.
  videoPlayers.value = videoPlayers.value.filter(player => player.id !== id)
  videoElements.delete(id)
  if (video) {
    video.pause()
    video.removeAttribute('src')
    video.load()
  }
}

function stopVideoPreview() {
  clearVideoLoadTimer()
  clearVideoExpiryTimer()
  videoReady.value = false
  for (const player of videoPlayers.value) removeVideoPlayer(player.id)
}

function startVideoPreview(src: string, streamId: string, expiresAt: number) {
  if (!src || videoPlayers.value.length >= 2) return
  const player = { id: ++nextVideoID, src, streamId, expiresAt }
  videoPlayers.value = [...videoPlayers.value, player]
  videoLoadTimer = window.setTimeout(() => {
    if (!mounted || streamId !== store.activeStreamId || !videoPlayers.value.some(item => item.id === player.id)) return
    failVideo(player, '视频连接超时。')
  }, 8000)
}

function onVideoLoaded(player: LiveVideo, event: Event) {
  if (!isCurrentVideo(player, event)) return
  const video = event.currentTarget as HTMLVideoElement
  if (video.readyState < 2 || !video.videoWidth || (videoReady.value && videoPlayers.value[0]?.id === player.id)) return
  clearVideoLoadTimer()
  clearVideoExpiryTimer()
  // Keep the old player until the replacement has a decoded frame. Keyed
  // rendering keeps the replacement element and its buffered data on promotion.
  const previous = videoPlayers.value[0]
  if (previous && previous.id !== player.id) removeVideoPlayer(previous.id)
  videoReady.value = true
  lastFrameAt.value = Date.now()
  if (resumingLive.value) clearAnalyzedPreview()
  clearHeldFrame()
  stopFramePreview()
  videoError.value = ''
  videoStats.value.width = video.videoWidth
  videoStats.value.height = video.videoHeight
  measurePreview()
  previousQuality = { time: 0, total: 0 }
  lastVideoTime = null
  videoStallCount = 0
  if (Number.isFinite(player.expiresAt)) {
    const expiryTimer = window.setTimeout(() => {
      if (videoExpiryTimer !== expiryTimer) return
      videoExpiryTimer = undefined
      if (mounted && player.streamId === store.activeStreamId && videoPlayers.value[0]?.id === player.id) {
        void refreshToken(true)
      }
    }, Math.max(0, player.expiresAt - Date.now() - 5000))
    videoExpiryTimer = expiryTimer
  }
}

function updateVideoStats() {
  const video = videoRef.value
  if (!video || !videoReady.value) return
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
  if (video.currentTime !== videoStats.value.currentTime && video.readyState >= 2) lastFrameAt.value = Date.now()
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

function failVideo(player: LiveVideo, message: string) {
  if (videoPlayers.value[videoPlayers.value.length - 1]?.id === player.id) clearVideoLoadTimer()
  const primary = videoPlayers.value[0]?.id === player.id
  const wasPlaying = primary && videoReady.value
  if (primary) {
    holdCurrentFrame()
    clearVideoExpiryTimer()
    videoReady.value = false
  }
  removeVideoPlayer(player.id)
  if (!primary) return
  videoError.value = message
  frameTick()
  if (wasPlaying && !videoPlayers.value.length && !tokenController) {
    retryToken(refreshSequence, player.streamId, false)
  }
}

function onVideoError(player: LiveVideo, event: Event) {
  if (!isCurrentVideo(player, event)) return
  const code = (event.currentTarget as HTMLVideoElement).error?.code
  const message = code === 3 || code === 4
    ? '浏览器无法播放此视频，可能是编码不受支持或视频流不可用。'
    : '直播视频连接中断。'
  failVideo(player, message)
}

function onVideoEnded(player: LiveVideo, event: Event) {
  if (!isCurrentVideo(player, event)) return
  if (videoPlayers.value[0]?.id === player.id) void reloadVideo()
  else failVideo(player, '直播视频连接中断。')
}

// Keep the same backing store during refresh. Paint the new frame before
// touching the letterbox so a failed draw leaves all previous pixels intact.
function paintJPEG(image: HTMLImageElement): boolean {
  const canvas = jpegCanvasRef.value
  const drawing = canvas?.getContext('2d')
  if (!canvas || !drawing || !image.naturalWidth || !image.naturalHeight) return false
  const scale = Math.min(canvas.width / image.naturalWidth, canvas.height / image.naturalHeight)
  const width = Math.max(1, Math.round(image.naturalWidth * scale))
  const height = Math.max(1, Math.round(image.naturalHeight * scale))
  const left = Math.floor((canvas.width - width) / 2)
  const top = Math.floor((canvas.height - height) / 2)
  try {
    drawing.drawImage(image, left, top, width, height)
  } catch {
    return false
  }
  drawing.fillStyle = '#020617'
  if (width < canvas.width) {
    drawing.fillRect(0, 0, left, canvas.height)
    drawing.fillRect(left + width, 0, canvas.width - left - width, canvas.height)
  }
  if (height < canvas.height) {
    drawing.fillRect(0, 0, canvas.width, top)
    drawing.fillRect(0, top + height, canvas.width, canvas.height - top - height)
  }
  return true
}

function onFrameLoaded(event: Event) {
  const image = event.currentTarget as HTMLImageElement
  const url = image.src
  if (!mounted || videoReady.value || url !== frameUrl.value) return
  if (!paintJPEG(image)) {
    discardPendingFrame(url)
    return
  }
  clearFrameDecodeTimer()
  frameUrl.value = ''
  void nextTick(() => URL.revokeObjectURL(url))
  imgLoaded.value = true
  lastFrameAt.value = Date.now()
  frameStale.value = false
  if (frameStaleTimer !== undefined) window.clearTimeout(frameStaleTimer)
  frameStaleTimer = window.setTimeout(() => {
    frameStaleTimer = undefined
    frameStale.value = true
  }, 3500)
  if (resumingLive.value) clearAnalyzedPreview()
  frameUnavailable.value = false
  clearHeldFrame()
  videoStats.value.width = image.naturalWidth
  videoStats.value.height = image.naturalHeight
  measurePreview()
}

function clearFrameDecodeTimer() {
  if (frameDecodeTimer !== undefined) window.clearTimeout(frameDecodeTimer)
  frameDecodeTimer = undefined
}

function discardPendingFrame(url: string) {
  if (!url || url !== frameUrl.value) return
  clearFrameDecodeTimer()
  frameUrl.value = ''
  frameUnavailable.value = true
  void nextTick(() => URL.revokeObjectURL(url))
}

function onFrameError(event: Event) {
  discardPendingFrame((event.currentTarget as HTMLImageElement).src)
}

function frameTick() {
  if (!frameBase || frameInFlight || !mounted || videoReady.value || (shownFrame.value && !resumingLive.value) || frameUrl.value) return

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
    frameUnavailable.value = true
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
        frameUrl.value = nextUrl
        frameDecodeTimer = window.setTimeout(() => discardPendingFrame(nextUrl), 3000)
      }
    })
    .catch(() => {
      if (mounted && !videoReady.value && !controller.signal.aborted && generation === frameGeneration && streamId === store.activeStreamId) {
        frameUnavailable.value = true
      }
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
  clearFrameDecodeTimer()
  if (frameStaleTimer !== undefined) window.clearTimeout(frameStaleTimer)
  frameStaleTimer = undefined
  if (frameTimeout !== undefined) window.clearTimeout(frameTimeout)
  frameTimeout = undefined
  if (frameController) {
    frameController.abort()
    frameController = null
  }
  const pending = frameUrl.value
  frameUrl.value = ''
  imgLoaded.value = false
  frameStale.value = false
  frameUnavailable.value = false
  if (pending) void nextTick(() => URL.revokeObjectURL(pending))
}

function resetFramePreview() {
  clearHeldFrame()
  stopFramePreview()
  const canvas = jpegCanvasRef.value
  canvas?.getContext('2d')?.clearRect(0, 0, canvas.width, canvas.height)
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
const playbackTransport = computed(() => videoReady.value ? 'MP4 · HTTP' : imgLoaded.value || shownFrame.value ? 'JPEG · HTTP 轮询' : '—')
const videoCodec = computed(() => videoReady.value ? '浏览器未公开编码元数据' : imgLoaded.value || shownFrame.value ? 'JPEG' : '—')
const videoDecoder = computed(() => videoReady.value ? '浏览器原生解码（硬件/软件不可见）' : imgLoaded.value || shownFrame.value ? '浏览器 JPEG 解码' : '—')
const analyzerSession = computed<AnalyzerSessionStatus | undefined>(() => {
  const streamId = active.value?.id
  return streamId ? analyzerRuntime.value?.sessions?.[streamId] : undefined
})
const mediaConnection = computed(() => telemetry.value?.media?.status === 'ok' ? (telemetry.value?.media?.details?.mode || '在线') : '未连接')
const playbackState = computed(() => {
  const v = videoRef.value
  if (!v) return imgLoaded.value || shownFrame.value ? '帧预览中' : '未创建播放器'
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
  const source = videoRef.value?.currentSrc || videoPlayers.value[0]?.src || frameBase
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
  holdCurrentFrame()
  if (videoPlayers.value.length > 1) {
    // The old connection ended while the replacement was still buffering.
    // Preserve the replacement and show the held frame until it catches up.
    clearVideoExpiryTimer()
    videoReady.value = false
    removeVideoPlayer(videoPlayers.value[0].id)
    frameTick()
    return
  }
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

function retryToken(sequence: number, streamId: string, warmVideo: boolean) {
  if (!mounted || sequence !== refreshSequence || store.activeStreamId !== streamId) return
  liveError.value = '直播连接失败，正在重试…'
  if (tokenRetryTimer !== undefined) return
  tokenRetryTimer = window.setTimeout(() => {
    tokenRetryTimer = undefined
    if (mounted && sequence === refreshSequence && store.activeStreamId === streamId) void refreshToken(warmVideo)
  }, 2000)
}

async function refreshToken(warmVideo = false) {
  const streamId = store.activeStreamId
  if (!mounted) return
  const sequence = ++refreshSequence
  cancelTokenRequest()
  if (!streamId) {
    lastStreamId = ''
    stopVideoPreview()
    cancelDetectionRequest()
    cancelCalibrationRequest()
    calibration.value = null
    calibrationZones.value = []
    visibleCalibrationZoneIds.value = {}
    presets.value = []
    videoError.value = ''
    liveError.value = ''
    resetFramePreview()
    return
  }
  const switched = lastStreamId !== streamId
  lastStreamId = streamId
  if (switched) {
    lastFrameAt.value = 0
    snapshotError.value = ''
    analysisActionError.value = ''
    modeError.value = ''
    ptzMsg.value = ''
    ptzSequence++
    videoStats.value = { width: 0, height: 0, fps: 0, dropped: 0, total: 0, bufferAhead: 0, bitrateKbps: 0, currentTime: 0 }
    previousQuality = { time: 0, total: 0 }
    videoError.value = ''
    liveError.value = ''
    stopVideoPreview()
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
  // Detach the preceding media elements before mounting another camera's source.
  await nextTick()
  if (!mounted || sequence !== refreshSequence || store.activeStreamId !== streamId) return
  const controller = new AbortController()
  tokenController = controller
  const timeout = window.setTimeout(() => {
    if (tokenController !== controller) return
    tokenTimeout = undefined
    controller.abort()
    retryToken(sequence, streamId, warmVideo)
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
    if (stream && (!shownFrame.value || resumingLive.value) && !stream.internal_rtsp_url.startsWith('mock://') && (!videoPlayers.value.length || warmVideo && videoReady.value)) {
      if (res.mp4_url) startVideoPreview(res.mp4_url, streamId, res.expires_at)
      else if (!videoReady.value) videoError.value = '直播视频流暂不可用。'
    }
  } catch {
    retryToken(sequence, streamId, warmVideo)
  } finally {
    window.clearTimeout(timeout)
    if (tokenTimeout === timeout) tokenTimeout = undefined
    if (tokenController === controller) tokenController = null
  }
}

function selectStream(streamId: string) {
  store.rememberStream(streamId)
  if (route.query.stream_id && route.query.stream_id !== streamId) {
    const { stream_id, ...query } = route.query
    void router.replace({ name: 'live', query, hash: route.hash })
  }
}

function applyLinkedStream() {
  const id = typeof route.query.stream_id === 'string' ? route.query.stream_id : ''
  if (store.streams.some(stream => stream.id === id)) {
    store.activeStreamId = id
  } else {
    store.activeStreamId = store.streams.find(stream => stream.id === store.preferredStreamId)?.id
      || store.streams.find(stream => stream.enabled)?.id || store.streams[0]?.id || ''
  }
}

async function loadCameraList() {
  streamListError.value = ''
  try { await store.loadStreams() }
  catch { if (mounted) streamListError.value = '无法读取摄像头列表，请检查连接。' }
  if (mounted) applyLinkedStream()
}

async function takeSnapshot() {
  if (!active.value || snapshotBusy.value) return
  snapshotBusy.value = true
  snapshotError.value = ''
  const streamId = active.value.id
  try {
    const res = await api.getSnapshot(streamId)
    if (mounted && store.activeStreamId === streamId) snapPreview.value = res.snapshot_url
  } catch {
    if (mounted && store.activeStreamId === streamId) snapshotError.value = '抓拍失败：当前没有可用的清晰画面，请稍后重试。'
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
  if (!active.value || active.value.mode === mode || modeUpdating.value) return
  const id = active.value.id
  modeUpdating.value = true
  modeError.value = ''
  try {
    await api.setMode(id, mode)
    await store.loadStreams()
  } catch {
    if (active.value?.id === id) modeError.value = '无法更新值守模式，请重试。'
  } finally {
    modeUpdating.value = false
  }
}

async function runPTZ(action: (id: string) => Promise<{ ok: boolean; message: string }>) {
  if (!active.value) return
  const id = active.value.id
  const sequence = ++ptzSequence
  const isCurrent = () => mounted && sequence === ptzSequence && active.value?.id === id
  ptzMsg.value = ''
  try {
    const result = await action(id)
    if (isCurrent()) {
      ptzFailed.value = !result.ok
      ptzMsg.value = result.message
    }
  } catch {
    if (isCurrent()) {
      ptzFailed.value = true
      ptzMsg.value = '云台操作失败，请检查摄像头连接后重试。'
    }
    return
  }
  if (!mounted) return
  try { await store.loadStreams() }
  catch {
    if (isCurrent()) {
      ptzFailed.value = true
      ptzMsg.value = ptzMsg.value ? `${ptzMsg.value} · 摄像头状态刷新失败` : '摄像头状态刷新失败'
    }
  }
}

function sendPTZ(cmd: string, presetId = 0) {
  return runPTZ(id => api.ptz(id, cmd, presetId))
}

async function loadPresets() {
  const stream = store.activeStreamId
  const sequence = ++presetSequence
  presets.value = []
  if (!stream || active.value?.internal_rtsp_url.startsWith('xiaomi://')) return
  try {
    const res = await api.getPresets(stream)
    if (!mounted || sequence !== presetSequence || store.activeStreamId !== stream) return
    presets.value = res.presets || []
  } catch {
    if (sequence === presetSequence && store.activeStreamId === stream) presets.value = []
  }
}

function xiaomiPointingChanged() {
  if (active.value) active.value.calibration_stale = true
  void store.loadStreams()
}

function gotoNamedPreset(pid: number) {
  return runPTZ(id => api.gotoPreset(id, pid))
}

async function toggleAnalysis(enabled: boolean) {
  if (!active.value || analysisActionBusy.value) return
  const id = active.value.id
  analysisActionBusy.value = true
  analysisActionError.value = ''
  try {
    const result = await api.setAnalysis(id, enabled)
    if (active.value?.id === id) {
      active.value.analysis_active = result.analysis_active
      cancelDetectionRequest(true)
      if (enabled) void loadDetections()
    }
  } catch (error) {
    if (active.value?.id === id) analysisActionError.value = error instanceof Error ? error.message : '分析状态更新失败'
  } finally {
    await Promise.allSettled([store.loadStreams(), loadTelemetry()])
    if (active.value?.id === id && !active.value.analysis_active) cancelDetectionRequest(true)
    analysisActionBusy.value = false
  }
}

function clearAnalyzedFallbackTimer() {
  if (detectionFallbackTimer !== undefined) window.clearTimeout(detectionFallbackTimer)
  detectionFallbackTimer = undefined
}

function clearAnalyzedPreview() {
  shownFrameID.value = ''
  analyzedFrames.value = []
  resumingLive.value = false
  if (detectionExpiryTimer !== undefined) window.clearTimeout(detectionExpiryTimer)
  detectionExpiryTimer = undefined
  clearAnalyzedFallbackTimer()
}

function resumeLivePreview() {
  if (!mounted || !shownFrame.value || resumingLive.value) return
  resumingLive.value = true
  clearAnalyzedFallbackTimer()
  frameTick()
  if (!tokenController) void refreshToken()
}

function markAnalyzedPreviewStale() {
  detectionFrameStatus.value = 'stale'
  if (!shownFrame.value || resumingLive.value || detectionFallbackTimer !== undefined) return
  // Keep the displayed image through brief gaps. After a sustained gap,
  // prepare the replacement while the old frame is still on screen.
  detectionFallbackTimer = window.setTimeout(() => {
    detectionFallbackTimer = undefined
    awaitingAnalysisRecovery = true
    recoveryFrameID = ''
    resumeLivePreview()
  }, 1500)
}

function showAnalyzedFrame(frame: AnalyzedFrame, event: Event) {
  const img = event.currentTarget as HTMLImageElement
  if (!mounted || !showDetectionBoxes.value || frame !== pendingAnalyzedFrame.value ||
    frame.streamId !== active.value?.id || frame.url !== img.src) return
  if (frame.expiresAt <= Date.now()) {
    discardAnalyzedFrame(frame)
    return
  }
  if (!paintJPEG(img)) {
    discardAnalyzedFrame(frame)
    return
  }
  const first = !shownFrame.value || resumingLive.value
  shownFrameID.value = frame.id
  lastFrameAt.value = Date.now()
  analyzedFrames.value = [frame]
  clearAnalyzedFallbackTimer()
  resumingLive.value = false
  awaitingAnalysisRecovery = false
  recoveryFrameID = ''
  if (first) {
    stopVideoPreview()
    stopFramePreview()
    clearHeldFrame()
  }
  if (first || videoStats.value.width !== img.naturalWidth || videoStats.value.height !== img.naturalHeight) {
    videoStats.value.width = img.naturalWidth
    videoStats.value.height = img.naturalHeight
    measurePreview()
  }
  detectionFrameStatus.value = 'fresh'
  if (detectionExpiryTimer !== undefined) window.clearTimeout(detectionExpiryTimer)
  detectionExpiryTimer = window.setTimeout(() => {
    if (shownFrameID.value !== frame.id) return
    markAnalyzedPreviewStale()
  }, frame.expiresAt - Date.now())
}

function discardAnalyzedFrame(frame: AnalyzedFrame) {
  if (shownFrameID.value === frame.id) markAnalyzedPreviewStale()
  else analyzedFrames.value = analyzedFrames.value.filter(item => item.id !== frame.id)
}

async function loadDetections() {
  const stream = active.value?.id
  if (!showDetectionBoxes.value || !stream || detectionController || Date.now() < nextDetectionCheck ||
    (typeof document !== 'undefined' && document.visibilityState === 'hidden')) return
  const requestedAt = Date.now()
  const pending = pendingAnalyzedFrame.value
  if (pending && pending.expiresAt > requestedAt) return
  if (pending) discardAnalyzedFrame(pending)
  const sequence = ++detectionSequence
  const controller = new AbortController()
  detectionController = controller
  detectionTimeout = window.setTimeout(() => controller.abort(), 5000)
  try {
    const res = await api.getLiveDetections(stream, controller.signal, recoveryFrameID || shownFrameID.value)
    if (!mounted || sequence !== detectionSequence || active.value?.id !== stream || !showDetectionBoxes.value) return
    if (res.stream_id !== stream) throw new Error('检测结果与当前摄像头不匹配')
    detectionError.value = ''
    if (active.value) active.value.analysis_active = res.analysis_active
    const threshold = Number(res.confidence_threshold)
    if (Number.isFinite(threshold) && threshold >= 0 && threshold <= 1) {
      confidenceThreshold.value = threshold
    }
    const age = res.frame_age_ms
    if (!res.analysis_active) {
      recoveryFrameID = ''
      detectionFrameStatus.value = 'waiting'
      resumeLivePreview()
      nextDetectionCheck = Date.now() + 3000
    } else if (!res.frame_id || age === null || !Number.isFinite(age) || age < 0 || age >= 3000) {
      recoveryFrameID = ''
      if (shownFrame.value || (age !== null && age >= 3000)) markAnalyzedPreviewStale()
      nextDetectionCheck = Date.now() + 500
    } else if (res.jpeg && res.frame_id !== shownFrameID.value && requestedAt + 3000 - age > Date.now()) {
      if (awaitingAnalysisRecovery && (!recoveryFrameID || recoveryFrameID === res.frame_id)) {
        recoveryFrameID = res.frame_id
        return
      }
      const frame = {
        id: res.frame_id, streamId: stream, url: `data:image/jpeg;base64,${res.jpeg}`,
        boxes: selectDetectionBoxes(res.detections), expiresAt: requestedAt + 3000 - age,
      }
      analyzedFrames.value = shownFrame.value ? [shownFrame.value, frame] : [frame]
    }
  } catch {
    if (mounted && sequence === detectionSequence && active.value?.id === stream) {
      recoveryFrameID = ''
      detectionError.value = '检测结果暂不可用，正在重试…'
      nextDetectionCheck = Date.now() + 1000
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

function cancelDetectionRequest(resumeVideo = false) {
  detectionSequence++
  detectionController?.abort()
  detectionController = null
  if (detectionTimeout !== undefined) window.clearTimeout(detectionTimeout)
  detectionTimeout = undefined
  if (resumeVideo && shownFrame.value) {
    analyzedFrames.value = [shownFrame.value]
    resumeLivePreview()
  } else {
    clearAnalyzedPreview()
  }
  awaitingAnalysisRecovery = false
  recoveryFrameID = ''
  nextDetectionCheck = 0
  detectionError.value = ''
  detectionFrameStatus.value = 'waiting'
}

function selectDetectionBoxes(detections: DetectionEvent[]) {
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
  timer = window.setInterval(() => {
    if (!tokenController) void refreshToken()
  }, 45000)
  telemetryTimer = window.setInterval(loadTelemetry, 5000)
  detectionTimer = window.setInterval(loadDetections, 250)
  frameTimer = window.setInterval(frameTick, 900)
  stallTimer = window.setInterval(checkVideoStall, 2000)
  metricsTimer = window.setInterval(updateVideoStats, 1000)
  void loadRecentAlerts()
  if (!store.streamsLoaded) await loadCameraList()
  if (!mounted) return
  // The watcher handles a linked camera change. Only start here when the target stays the same.
  const initial = store.activeStreamId
  applyLinkedStream()
  if (initial === store.activeStreamId && !tokenController) await refreshToken()
  if (!mounted) return
  await loadTelemetry()
  loadDetections()
})

watch(() => store.activeStreamId, () => { void refreshToken() }, { flush: 'sync' })
watch(() => route.query.stream_id, applyLinkedStream)
watch(() => store.sseConnected, (connected, previous) => {
  if (connected && !previous && mounted) void loadRecentAlerts()
})
watch(showDetectionBoxes, (visible) => {
  try { window.localStorage.setItem('ding-butler.live.show-detection-boxes', String(visible)) } catch { /* Storage may be disabled. */ }
  cancelDetectionRequest(!visible)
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
})
</script>

<style scoped>
.live-grid { display: grid; gap: clamp(22px, 3vw, 36px); max-width: 1320px; margin-inline: auto; }
.card.player-card {
  display: grid; grid-template-columns: minmax(0, 1fr); min-width: 0; padding: 0; border: 0;
  background: transparent; box-shadow: none; overflow-wrap: anywhere;
}
.player-card > * { grid-column: 1 / -1; min-width: 0; }
.player-card::before {
  content: ''; grid-area: 1 / 1 / 3 / -1; border-radius: 28px; pointer-events: none;
  background: var(--hero);
}
.player-card > .header-row {
  grid-area: 1 / 1 / 2 / -1; position: relative; margin: 0; padding: 24px 20px 16px; gap: 12px;
}
.player-card > .header-row .page-title { margin-bottom: 6px; font-size: clamp(28px, 3.2vw, 42px); }
.player-card > .header-row .muted { color: var(--text); overflow-wrap: anywhere; }
.player-card > .header-row::after {
  content: ""; pointer-events: none; align-self: center;
  width: min(100%, 212px); height: clamp(90px, 10vw, 140px);
  background: url("/kitten.webp") center bottom / contain no-repeat;
}
.player-card > .header-row .badge { align-self: flex-start; padding: 5px 10px; }
.player-card > .video-box, .live-empty { grid-area: 2 / 1 / 3 / -1; }
.header-row { display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; gap: 8px; flex-wrap: wrap; }
.header-row > div { min-width: 0; max-width: 100%; }
.row-gap { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; min-width: 0; }
.select, .input {
  background: var(--bg); border: 1px solid var(--border); border-radius: var(--radius-control); padding: 6px 10px; width: 100%; min-width: 0; max-width: 100%;
}
.header-row .select { width: auto; max-width: min(240px, 100%); }
.live-actions { display: flex; flex-wrap: wrap; gap: 10px; align-items: start; margin-top: 18px; }
.live-actions > * { flex: 1 1 130px; min-width: 0; }
.live-actions > .btn, .camera-tools summary, .live-camera-picker :deep(:is(.camera-choice, .camera-trigger)) {
  min-height: 48px; padding: 10px 12px; border-radius: 999px; font-size: 14px; font-weight: 600;
}
.live-actions > .btn, .camera-tools summary { background: var(--panel); border-color: var(--border); }
.live-actions > .btn:first-of-type { background: var(--ice); border-color: transparent; color: var(--ink); }
.live-actions > .btn:hover:not(:disabled), .camera-tools summary:hover { border-color: var(--accent); }
.live-camera-picker :deep(.camera-choice) { flex: 1 1 0; }
.live-camera-picker :deep(.camera-trigger) { max-width: none; }
.live-sidebar { display: grid; gap: clamp(16px, 2vw, 24px); min-width: 0; align-items: start; }
.live-alerts header, .live-alerts li a > div, .control-heading {
  display: flex; align-items: center; flex-wrap: wrap; gap: 4px 10px; justify-content: space-between;
}
.live-alerts h2, .camera-controls h2 { margin: 0; font-size: 20px; }
.live-alerts { padding: clamp(18px, 2vw, 24px); }
.live-alerts header a { color: var(--accent); font-size: 14px; font-weight: 600; }
.live-alerts ul { list-style: none; padding: 0; margin: 10px 0 0; }
.live-alerts li a { display: grid; gap: 3px; padding: 10px 0; border-top: 1px solid var(--border); }
.live-alerts .alert-meta { justify-content: flex-start; font-size: 12px; }
.live-alerts li a:hover { color: var(--accent); }
.live-empty { position: relative; padding: 0 20px 24px; }
.video-box:fullscreen { background: var(--media-background); border: 0; border-radius: 0; margin: 0; max-height: none; width: 100%; }

.video-box {
  position: relative; width: auto; margin: 0 12px 12px; background: var(--media-background); border-radius: 20px; overflow: hidden; aspect-ratio: 16 / 9;
  display: flex; align-items: center; justify-content: center; border: 1px solid var(--border);
}
.video-img { width: 100%; height: 100%; object-fit: contain; display: block; }
.live-video { position: absolute; inset: 0; }
.live-video-pending { opacity: 0; pointer-events: none; }
.held-frame { position: absolute; inset: 0; }
.snapshot-error { margin-top: 8px; color: var(--danger); font-size: 13px; }
.playback-warning { margin-top: 8px; color: var(--warn); font-size: 13px; }
.video-loading { position: absolute; color: var(--media-text); font-size: 14px; padding: 12px; text-align: center; }
.last-frame { display: block; }
.preview-recovering { position: absolute; left: 10px; bottom: 10px; z-index: 6; padding: 4px 8px; border-radius: 6px; background: #020617cc; color: #fff; font-size: 12px; }
.preview-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 16px; margin-top: 14px; padding: 10px 14px; border-radius: 18px; background: var(--panel-alt); font-size: 13px; }
.box-toggle { display: inline-flex; align-items: center; min-height: 32px; gap: 6px; cursor: pointer; }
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
.det-box.det-pet { border-color: var(--warn); }
.det-box.det-person { border-color: var(--accent); }
.det-box.det-fire { border-color: var(--danger); }
.det-box.det-smoke { border-color: #c4b5fd; }
.det-label { position: absolute; top: 0; left: 0; background: rgba(0,0,0,.6); color: #fff; font-size: 11px; padding: 1px 6px; border-radius: 2px; white-space: nowrap; }
.telemetry-bar {
  display: flex; gap: 16px; flex-wrap: wrap; margin-top: 10px; padding: 8px 12px;
  background: var(--panel-alt); border-radius: var(--radius-control); font-size: 12px; color: var(--muted);
}
.telemetry-bar strong { color: var(--text); }
.card.stream-info-card { margin-top: 10px; padding: 0 14px; border: 0; background: transparent; box-shadow: none; }
.card.stream-info-card[open] { padding-block-end: 14px; background: var(--panel); }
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
  background: var(--warn-bg); color: var(--warn);
  padding: 10px 12px; border-radius: var(--radius-control); margin-top: 12px; font-size: 13px;
}
.card.camera-controls { display: contents; }
.camera-controls > section {
  min-width: 0; padding: clamp(18px, 2vw, 24px); background: var(--panel); border: 1px solid var(--border);
  border-radius: var(--radius-card); overflow-wrap: anywhere;
}
.camera-controls .btn { min-height: 44px; font-size: 13px; }
.mode-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; margin-top: 16px; }
.mode-grid .btn { min-width: 0; min-height: 62px; padding-inline: 4px; border-radius: 20px; }
.mode-grid .btn:nth-child(2) { background: var(--mode-away); }
.mode-grid .btn:nth-child(3) { background: var(--mode-pet); }
.mode-grid .btn:nth-child(4) { background: var(--mode-night); }
.mode-grid .btn[aria-pressed="true"] { border-color: transparent; background: var(--primary); color: var(--on-accent); font-weight: 600; }
.control-heading small { color: var(--muted); font-size: 11px; font-weight: 500; margin-left: 3px; }
.ptz-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 10px 14px; margin-top: 8px; }
.ptz-pad {
  display: grid; grid-template-areas: ". up ." "left home right" ". down .";
  grid-template-columns: repeat(3, 44px); grid-auto-rows: 44px; gap: 4px;
}
.ptz-pad .btn { display: grid; align-content: center; justify-items: center; padding: 0; border-radius: 50%; }
.ptz-up { grid-area: up; }
.ptz-left { grid-area: left; }
.ptz-right { grid-area: right; }
.ptz-down { grid-area: down; }
.ptz-home { grid-area: home; background: var(--selected); color: var(--accent); }
.ptz-home svg { width: 16px; height: 16px; }
.ptz-home span { font-size: 10px; }
.stop-motion { background: var(--panel); color: var(--muted); }
.ptz-presets { flex: 1 1 96px; min-width: 0; display: grid; gap: 4px; }
.preset-buttons { display: grid; gap: 4px; max-height: 136px; overflow-y: auto; padding: 3px; scrollbar-width: thin; }
.preset-buttons .btn { min-width: 0; padding: 5px 8px; overflow-wrap: anywhere; }
.control-link { display: inline-flex; align-items: center; justify-self: start; min-height: 36px; color: var(--accent); font-size: 13px; }
.control-link:hover { text-decoration: underline; }
.analysis-stopped { background: var(--panel-alt); color: var(--muted); }
.analysis-actions { display: grid; gap: 12px; margin-top: 12px; }
.analysis-actions .btn { min-height: 48px; }
.analysis-actions p, .control-feedback { margin: 0; font-size: 12px; }
.control-feedback { margin-top: 6px; }
.add-box { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; min-width: 0; }
.disc-list { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.disc-list .btn { max-width: 100%; white-space: normal; overflow-wrap: anywhere; }
.mini-btn { font-size: 12px; padding: 4px 10px; }
.modal-mask {
  --modal-pad-top: max(12px, env(safe-area-inset-top, 0px));
  --modal-pad-bottom: max(12px, env(safe-area-inset-bottom, 0px));
  position: fixed; inset: 0; background: var(--modal-overlay); display: flex; align-items: center; justify-content: center; z-index: 120;
  padding: var(--modal-pad-top) max(12px, env(safe-area-inset-right, 0px)) var(--modal-pad-bottom) max(12px, env(safe-area-inset-left, 0px));
}
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: var(--radius-card); padding: 20px; width: min(680px, 100%); min-width: 0; max-height: calc(100vh - var(--modal-pad-top) - var(--modal-pad-bottom)); max-height: calc(100dvh - var(--modal-pad-top) - var(--modal-pad-bottom)); overflow-y: auto; overscroll-behavior: contain; }
.modal-card img { display: block; max-height: 70vh; object-fit: contain; }
.muted { color: var(--muted); }
@media (max-width: 899px) {
  .player-card > .header-row { padding-right: clamp(102px, 26vw, 168px); }
  .player-card > .header-row::after { position: absolute; right: 4px; bottom: -1px; width: clamp(96px, 26vw, 160px); height: 94%; }
}
@media (min-width: 900px) {
  .card.player-card { grid-template-columns: minmax(220px, 1fr) minmax(0, 2.55fr); }
  .player-card::before { grid-row: 1; border-radius: 32px; }
  .player-card > .header-row {
    grid-column: 1; flex-direction: column; flex-wrap: nowrap; align-items: flex-start; justify-content: center;
    padding: clamp(24px, 2.4vw, 36px) clamp(18px, 2vw, 32px) 0;
  }
  .player-card > .header-row::after {
    margin-top: auto; width: 100%; height: clamp(130px, 14vw, 188px);
    background: url("/kitten.webp") center bottom -3px / 89% auto no-repeat,
      url("/paw-marks.svg") center bottom / contain no-repeat;
  }
  .player-card > .video-box { grid-area: 1 / 2 / 2 / 3; margin: 16px 16px 16px 0; border-radius: 23px; }
  .player-card:has(> .live-empty)::before { grid-row: 1 / 3; }
  .video-box:fullscreen { margin: 0; border-radius: 0; }
}
@media (min-width: 650px) {
  .live-sidebar { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .live-sidebar:not(:has(.camera-controls)) .live-alerts { grid-column: 1 / -1; }
}
@media (max-width: 640px) {
  .header-row { align-items: flex-start; }
  .header-row > .row-gap { width: 100%; }
  .header-row .select { width: 100%; max-width: none; flex-basis: 100%; }
  .add-box { grid-template-columns: minmax(0, 1fr); }
  .telemetry-bar { gap: 8px 12px; }
  .stream-info-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .modal-card { padding: 14px; }
  .modal-card > .row-gap .btn { flex: 1 1 140px; white-space: normal; }
}
@media (max-width: 380px) {
  .stream-info-grid, .advanced-grid { grid-template-columns: minmax(0, 1fr); }
}
@media (390px <= width <= 640px), (min-width: 760px) {
  .mode-grid { grid-template-columns: repeat(4, minmax(0, 1fr)); }
}
summary { cursor: pointer; }
.stream-info-card > summary { padding-block: 10px; font-weight: 600; color: var(--muted); }
.stream-info-card[open] > summary { margin-bottom: 12px; }
.camera-tools { position: relative; }
.camera-tools summary { align-content: center; border: 1px solid var(--border); text-align: center; list-style-position: inside; }
.camera-tools[open] > div { position: absolute; top: calc(100% + 4px); right: 0; min-width: 140px; z-index: 5; padding: 6px; background: var(--panel); border: 1px solid var(--border); border-radius: var(--radius-inner); box-shadow: var(--shadow-popover); display: grid; }
.camera-tools .btn { text-align: left; }
</style>
