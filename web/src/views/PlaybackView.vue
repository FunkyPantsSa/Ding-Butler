<template>
  <div class="card playback-page">
    <header class="top-bar">
      <h1 class="page-title">录像回放</h1>
      <label class="playback-setting"><input v-model="autoStart" type="checkbox" /> 自动开始播放</label>
    </header>
    <div class="playback-filters" aria-label="回放筛选">
      <div class="filter-field playback-cameras">
        <span>摄像头</span>
        <CameraPicker :cameras="store.streams" :selected-id="streamId" label="切换回放摄像头" @select="changeCamera" />
      </div>
      <TimeRangePreset label="回放时间" :default-minutes="defaultRangeMinutes"
        :selected-minutes="typeof rangeChoice === 'number' ? rangeChoice : null"
        :placeholder="rangeChoice === 'event' ? '事件前后各 2 分钟' : rangeChoice === 'custom' ? '自定义范围' : undefined"
        @select-range="applyPlaybackTimeRange" />
      <div class="filter-actions">
        <button type="button" class="btn" :aria-expanded="showCustomRange" aria-controls="playback-custom-range" @click="showCustomRange = !showCustomRange">自定义时间</button>
        <button type="button" class="btn" :disabled="loading" @click="refreshRange">{{ loading ? '加载中…' : '刷新' }}</button>
      </div>
      <div v-show="showCustomRange" id="playback-custom-range" class="custom-range">
        <label class="filter-field">开始时间
          <input v-model="fromTime" type="datetime-local" step="1" class="select" aria-label="开始时间" @change="applyCustomTimeRange" />
        </label>
        <label class="filter-field">结束时间
          <input v-model="toTime" type="datetime-local" step="1" class="select" aria-label="结束时间" @change="applyCustomTimeRange" />
        </label>
      </div>
      <p v-if="fromTime || toTime" class="applied-range muted" role="status">
        当前范围：{{ fromTime ? formatDateTime(timelineRange.start) : '不限开始时间' }} 至 {{ toTime ? formatDateTime(timelineRange.end) : '不限结束时间' }}
      </p>
    </div>
    <div v-if="loadError" class="playback-feedback">
      <p class="notice error" role="alert">{{ loadError }}</p>
      <details v-if="loadErrorDetail">
        <summary>错误详情</summary>
        <code>{{ loadErrorDetail }}</code>
      </details>
    </div>

    <section class="playback-workspace" aria-label="录像播放器与时间轴">
      <div class="playback-main">
        <div class="player">
          <div class="preview-box">
            <template v-if="activeSeg">
              <MediaPreview
                ref="preview"
                :src="activeSeg.media_url"
                :is-clip="!isImage(activeSeg)"
                :mime-type="activeSeg.mime_type"
                :start-at="startAt"
                :play-request="playRequest"
                :auto-start="playerAutoStart"
                seamless
                :next-src="nextVideoURL"
                :detection-stream-id="!isImage(activeSeg) ? activeSeg.stream_id : undefined"
                :start-wall-ms="activeSeg.codec === 'event-clip' ? selectedEvent?.clip_start_wall_ms : activeSeg.start_wall_ms"
                :end-wall-ms="activeSeg.codec === 'event-clip' ? selectedEvent?.clip_end_wall_ms : activeSeg.end_wall_ms"
                @ended="onVideoEnded"
                @timeupdate="onTimeUpdate"
                @error="onPlaybackError"
              >
                <div v-if="isImage(activeSeg) && selectedEvent?.id === activeSeg.segment_id && selectedEvent.bbox" class="snapshot-box" :class="selectedEvent.bbox_type === 'PET' ? 'snapshot-pet' : 'snapshot-person'" :style="snapshotBoxStyle(selectedEvent)">
                  <span>{{ selectedEvent.bbox_type === 'PET' ? '宠物' : '人员' }}</span>
                </div>
              </MediaPreview>
            </template>
            <div v-else class="empty-player muted" role="status">{{ playerStatus }}</div>
          </div>
          <div v-if="activeSeg || playbackMsg" class="player-status">
            <time v-if="activeSeg" class="muted">{{ formatDateTime(playheadMS || activeSeg.start_wall_ms) }}</time>
            <span v-if="activeSeg?.codec === 'event-clip' && !Number.isFinite(selectedEvent?.clip_start_wall_ms)" class="muted">已播放 {{ Math.floor(clipElapsed) }} 秒</span>
            <span v-if="playbackMsg" class="muted" role="status">{{ playbackMsg }}</span>
            <button v-if="hasMjpeg && activeSeg && isImage(activeSeg) && !selectedEvent" type="button" class="btn compact-btn" @click="toggleSlideshow">{{ slideshow ? '暂停查看' : '顺序查看' }}</button>
          </div>
        </div>
        <PlaybackTimeline
          :key="streamId"
          :events="chronologicalEvents"
          :segments="timelineSegments"
          :playhead-ms="playheadMS"
          :selected-event-id="selectedEvent?.id"
          :loading="loading"
          :range-start="timelineDisplayRange.start"
          :range-end="timelineDisplayRange.end"
          :selecting-range="pickingExportRange"
          :export-start="exportMarkerStart"
          :export-end="exportMarkerEnd"
          @select-event="playAlert"
          @seek="onTimelineSeek"
        />

        <aside class="alert-panel" aria-labelledby="playback-alert-title">
          <header class="alert-header"><h2 id="playback-alert-title">关联告警</h2><span class="alert-count">{{ streamEvents.length }}{{ alertsHasMore ? '+' : '' }}</span></header>
          <div ref="alertList" class="alert-list">
            <button
              v-for="event in alertsNewestFirst"
              :key="event.id"
              type="button"
              class="alert-row"
              :aria-pressed="selectedEvent?.id === event.id"
              :disabled="loading"
              :title="event.summary || event.event_type"
              @click="playAlert(event)"
            >
              <span class="alert-dot" :class="`severity-${event.severity}`" aria-hidden="true" />
              <span class="alert-name">{{ event.rule_name || event.event_type }}</span>
              <time>{{ formatAlertTime(event.occurred_at) }}</time>
              <span class="alert-play" aria-hidden="true">›</span>
            </button>
            <button v-if="alertsHasMore && !alertsLoading && !alertsError" type="button" class="btn compact-btn more-alerts" @click="loadOlderAlerts">加载更早告警</button>
            <p v-if="alertsLoading" class="alert-empty muted" role="status">正在加载告警…</p>
            <p v-else-if="alertsError" class="alert-empty error" role="alert">{{ alertsError }}</p>
            <p v-else-if="!streamEvents.length" class="alert-empty muted">所选时段暂无告警</p>
          </div>
          <div v-if="selectedEvent && (selectedEventRecorded || selectedEvent.clip_url)" class="alert-actions">
            <button v-if="selectedEventRecorded" type="button" class="btn compact-btn" @click="playAlert(selectedEvent, 25)">回看前 25 秒</button>
            <button v-if="selectedEvent.clip_url" type="button" class="btn compact-btn" @click="playAlert(selectedEvent, 0, true)">播放事件片段</button>
          </div>
        </aside>
      </div>

      <section class="export-panel" aria-label="拼接录像并下载">
        <div class="export-bar">
          <label v-if="activeSeg && !isImage(activeSeg)" class="playback-setting"><input v-model="continuous" type="checkbox" /> 连续播放</label>
          <button type="button" class="btn export-toggle" :aria-expanded="showExport" aria-controls="recording-export-form" :disabled="!showExport && (loading || !streamId)" @click="toggleExport">
            {{ showExport ? '收起拼接' : exporting ? '生成中…' : recordingExport ? '查看拼接结果' : '拼接录像' }}
          </button>
        </div>
        <form v-show="showExport" id="recording-export-form" ref="exportForm" class="export-form" @submit.prevent="exportCurrentRange">
          <div class="export-form-heading">
            <h2>拼接为 MP4</h2>
            <button v-if="exportableSegments.length" type="button" class="btn compact-btn" :aria-pressed="pickingExportRange" :disabled="exporting" @click="toggleExportPicking">{{ pickingExportRange ? '取消选取' : '在时间轴选取' }}</button>
          </div>
          <p v-if="pickingExportRange || exportPickMessage" class="range-guide" role="status">{{ exportPickMessage || (pickedExportStart === null ? '在时间轴点击起点' : '再点击终点') }}</p>
          <div class="export-fields">
            <label class="filter-field">开始时间
              <input v-model="exportFromTime" type="datetime-local" step="1" class="select" aria-label="拼接开始时间" :aria-invalid="Boolean(exportValidationMessage)" :disabled="exporting" required @input="cancelExportPicking" />
            </label>
            <label class="filter-field">结束时间
              <input v-model="exportToTime" type="datetime-local" step="1" class="select" aria-label="拼接结束时间" :aria-invalid="Boolean(exportValidationMessage)" :disabled="exporting" required @input="cancelExportPicking" />
            </label>
            <button type="submit" class="btn btn-primary" :disabled="!validExportRange || exporting || pickingExportRange">{{ exporting ? '正在生成 MP4…' : '生成 MP4' }}</button>
          </div>
          <p v-if="exportValidationMessage" class="notice error" role="status">{{ exportValidationMessage }}</p>
          <p v-else-if="validExportRange" class="export-duration muted">时长 {{ exportDuration }}</p>
          <p v-else-if="!pickingExportRange" class="export-duration muted">填写有连续录像的起止时间。</p>
          <p v-if="exportError" class="notice error" role="alert">{{ exportError }}</p>
          <div v-if="recordingExport" class="export-result" role="status">
            <div><strong>已保存到对象存储</strong><small class="muted">{{ recordingExport.filename }} · {{ formatBytes(recordingExport.size_bytes) }}</small></div>
            <a class="btn btn-primary" :href="recordingExport.download_url" target="_blank" rel="noopener noreferrer" :download="recordingExport.filename">下载 MP4</a>
            <span class="muted export-expiry">链接有效至 {{ formatDateTime(recordingExport.expires_at) }}</span>
          </div>
        </form>
      </section>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { api, type BusinessEvent, type RecordingExport, type RecordingSegment } from '../api/client'
import CameraPicker from '../components/CameraPicker.vue'
import MediaPreview from '../components/MediaPreview.vue'
import PlaybackTimeline from '../components/PlaybackTimeline.vue'
import TimeRangePreset from '../components/TimeRangePreset.vue'
import { useButlerStore } from '../stores/butler'
import { formatLocalDateTime as formatDateTime, formatRecordingBytes as formatBytes, recentTimeRange, toLocalInput } from '../utils/format'

const store = useButlerStore()
const route = useRoute()
const streamId = ref(store.activeStreamId)
const cameraName = computed(() => store.streams?.find(camera => camera.id === streamId.value)?.name || '当前摄像头')
const fromTime = ref('')
const toTime = ref('')
const defaultRangeMinutes = 60
const rangeChoice = ref<number | 'event' | 'custom'>(defaultRangeMinutes)
const showCustomRange = ref(false)
const segments = ref<RecordingSegment[]>([])
const streamEvents = ref<BusinessEvent[]>([])
const chronologicalEvents = computed(() => [...streamEvents.value].sort((a, b) => a.occurred_at - b.occurred_at || a.id.localeCompare(b.id)))
const timelineRange = computed(() => ({ start: new Date(fromTime.value).getTime(), end: new Date(toTime.value).getTime() }))
const AUTO_START_KEY = 'ding-butler.playback.auto-start'
const activeSeg = ref<RecordingSegment | null>(null)
const selectedEvent = ref<BusinessEvent | null>(null)
const preview = ref<InstanceType<typeof MediaPreview> | null>(null)
const slideshow = ref(false)
const continuous = ref(true)
const autoStart = ref(readAutoStartPreference())
const deferAutoStart = ref(false)
const playerAutoStart = computed(() => autoStart.value && !deferAutoStart.value)
const recordingExport = ref<RecordingExport | null>(null)
const exportError = ref('')
const exporting = ref(false)
const exportFromTime = ref('')
const exportToTime = ref('')
const showExport = ref(false)
const exportForm = ref<HTMLFormElement | null>(null)
const pickingExportRange = ref(false)
const pickedExportStart = ref<number | null>(null)
const exportPickMessage = ref('')
const loadedRecordingRange = ref<{ streamId: string; start: number; end: number } | null>(null)
const exportStartMS = computed(() => new Date(exportFromTime.value).getTime())
const exportEndMS = computed(() => new Date(exportToTime.value).getTime())
const exportMarkerStart = computed(() => showExport.value ? (pickingExportRange.value ? pickedExportStart.value ?? undefined : exportStartMS.value) : undefined)
const exportMarkerEnd = computed(() => showExport.value && !pickingExportRange.value ? exportEndMS.value : undefined)
const exportRangeError = computed(() => {
  if (!streamId.value) return '请先选择摄像头。'
  if (!exportFromTime.value || !exportToTime.value) return '请填写拼接开始时间和结束时间。'
  const start = exportStartMS.value
  const end = exportEndMS.value
  if (!Number.isFinite(start) || !Number.isFinite(end) || start <= 0) return '请填写有效的拼接起止时间。'
  if (end <= start) return '拼接结束时间须晚于开始时间。'
  if (end - start > 24 * 60 * 60 * 1000) return '拼接时间范围不能超过 24 小时。'
  if (end > Date.now()) return '拼接结束时间不能晚于当前时间。'
  const loaded = loadedRecordingRange.value
  if (loaded?.streamId === streamId.value && start >= loaded.start && end <= loaded.end
    && !exportableRanges.value.some(range => range.start <= start && range.end >= end)) {
    return '所选时段缺少连续录像，请缩小范围。'
  }
  return ''
})
const validExportRange = computed(() => !exportRangeError.value)
const exportValidationMessage = computed(() => exportFromTime.value && exportToTime.value && !pickingExportRange.value ? exportRangeError.value : '')
const alertList = ref<HTMLDivElement | null>(null)
const alertsNewestFirst = computed(() => [...chronologicalEvents.value].reverse())
const alertsHasMore = ref(false)
const alertsLoading = ref(false)
const alertsError = ref('')
let alertPage = 0
let alertParams: Record<string, string> = {}
let loadController: AbortController | undefined
const exportDuration = computed(() => {
  const seconds = (exportEndMS.value - exportStartMS.value) / 1000
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor(seconds % 3600 / 60)
  return [hours ? `${hours} 小时` : '', minutes ? `${minutes} 分` : '', seconds % 60 ? `${seconds % 60} 秒` : ''].filter(Boolean).join(' ')
})
const loading = ref(false)
const loadError = ref('')
const loadErrorDetail = ref('')
const playerStatus = computed(() => {
  if (!streamId.value) return '请选择摄像头'
  if (loading.value) return `正在加载「${cameraName.value}」的录像…`
  if (loadError.value) return `「${cameraName.value}」的录像加载失败`
  if (selectedEvent.value) return '该告警暂无可播放的录像'
  return `「${cameraName.value}」在所选时段暂无录像`
})
const playbackMsg = ref('')
const startAt = ref(0)
const playRequest = ref(0)
const playheadMS = ref(0)
const clipElapsed = ref(0)
let slideshowTimer: number | undefined
let loadSequence = 0
let cameraSwitchTime: number | undefined
let exportSequence = 0
let routeSequence = 0
let routeController: AbortController | undefined
let mounted = false
let recoveringPlayback = false
let lastRecoverySegment = ''

function readAutoStartPreference() {
  try { return window.localStorage?.getItem(AUTO_START_KEY) !== 'false' } catch { return true }
}
watch(autoStart, (enabled) => {
  try { window.localStorage?.setItem(AUTO_START_KEY, String(enabled)) } catch { /* Playback still works if browser storage is unavailable. */ }
})
watch([streamId, exportFromTime, exportToTime], () => {
  exportSequence++
  recordingExport.value = null
  exportError.value = ''
}, { flush: 'sync' })
watch(streamId, () => {
  exportFromTime.value = ''
  exportToTime.value = ''
  cancelExportPicking()
}, { flush: 'sync' })
watch(() => selectedEvent.value?.id, async (id) => {
  if (!id) return
  await nextTick()
  const list = alertList.value
  const row = list?.querySelector<HTMLButtonElement>('button[aria-pressed="true"]')
  if (!list || !row) return
  const offset = row.getBoundingClientRect().top - list.getBoundingClientRect().top
  if (offset < 0 || offset + row.offsetHeight > list.clientHeight) list.scrollTop += offset
})

function isImage(seg: RecordingSegment) { return seg.codec === 'mjpeg-mock' || Boolean(seg.mime_type?.startsWith('image/')) }
const hasMjpeg = computed(() => segments.value.some(isImage))

const chrono = computed(() => [...segments.value].sort((a, b) => a.start_wall_ms - b.start_wall_ms))
const exportableSegments = computed(() => chrono.value.filter(seg => seg.stream_id === streamId.value && !isImage(seg) && seg.codec !== 'event-clip'
  && Number.isFinite(seg.start_wall_ms) && Number.isFinite(seg.end_wall_ms) && seg.end_wall_ms > seg.start_wall_ms))
const exportableRanges = computed(() => {
  const ranges: { start: number; end: number }[] = []
  for (const seg of exportableSegments.value) {
    const last = ranges[ranges.length - 1]
    if (last && seg.start_wall_ms <= last.end + 1000) last.end = Math.max(last.end, seg.end_wall_ms)
    else ranges.push({ start: seg.start_wall_ms, end: seg.end_wall_ms })
  }
  return ranges
})
const activeClip = computed(() => {
  const seg = activeSeg.value
  return seg?.codec === 'event-clip' && Number.isFinite(seg.start_wall_ms) && Number.isFinite(seg.end_wall_ms) && seg.end_wall_ms > seg.start_wall_ms ? seg : null
})
const timelineSegments = computed(() => activeClip.value ? [...chrono.value, activeClip.value] : chrono.value)
const timelineDisplayRange = computed(() => ({
  start: activeClip.value ? Math.min(timelineRange.value.start, activeClip.value.start_wall_ms) : timelineRange.value.start,
  end: activeClip.value ? Math.max(timelineRange.value.end, activeClip.value.end_wall_ms) : timelineRange.value.end,
}))
const activeIndex = computed(() => chrono.value.findIndex((s) => s.segment_id === activeSeg.value?.segment_id))
const selectedEventRecorded = computed(() => {
  const event = selectedEvent.value
  return Boolean(event && chrono.value.some((s) => !isImage(s) && s.start_wall_ms <= event.occurred_at && event.occurred_at < s.end_wall_ms))
})
const nextVideoURL = computed(() => {
  if (!continuous.value || activeIndex.value < 0) return undefined
  const next = chrono.value[activeIndex.value + 1]
  return next && !isImage(next) ? next.media_url : undefined
})

function formatAlertTime(ms: number) {
  const date = new Date(ms)
  const time = date.toLocaleTimeString('zh-CN', { hour12: false })
  return date.toDateString() === new Date(timelineRange.value.end).toDateString() ? time : `${date.getMonth() + 1}/${date.getDate()} ${time}`
}
function setTimeRange(range: { from: string; to: string }) {
  fromTime.value = range.from
  toTime.value = range.to
}

function applyPlaybackTimeRange(range: { from: string; to: string; minutes: number }) {
  rangeChoice.value = range.minutes
  showCustomRange.value = false
  setTimeRange(range)
  void load()
}

function applyCustomTimeRange() {
  rangeChoice.value = 'custom'
  void load()
}

function refreshRange() {
  if (typeof rangeChoice.value === 'number') setTimeRange(recentTimeRange(rangeChoice.value))
  void load()
}

function changeCamera(camera: string) {
  if (camera === streamId.value) return
  // A manual switch supersedes an in-flight event link, including its autoplay.
  routeSequence++
  routeController?.abort()
  deferAutoStart.value = false
  const playbackTime = playheadMS.value || cameraSwitchTime
  streamId.value = camera
  void load(playbackTime, true)
}
function snapshotBoxStyle(event: BusinessEvent) {
  const box = event.bbox!
  const pct = (v: number) => `${Math.min(1, Math.max(0, v)) * 100}%`
  return { left: pct(box.x), top: pct(box.y), width: pct(box.w), height: pct(box.h) }
}

function selectSeg(seg: RecordingSegment | null, offsetSeconds = 0) {
  activeSeg.value = seg
  clipElapsed.value = 0
  const filterStart = new Date(fromTime.value).getTime()
  startAt.value = Math.max(0, offsetSeconds, seg && seg.codec !== 'event-clip' && Number.isFinite(filterStart) ? (filterStart - seg.start_wall_ms) / 1000 : 0)
  playheadMS.value = seg ? seg.start_wall_ms + startAt.value * 1000 : 0
  playRequest.value++
  scheduleSlideshow()
}

function onTimeUpdate(seconds: number) {
  if (activeSeg.value?.codec === 'event-clip') {
    clipElapsed.value = seconds
    const start = selectedEvent.value?.clip_start_wall_ms
    const end = selectedEvent.value?.clip_end_wall_ms
    if (start !== undefined && Number.isFinite(start)) {
      const time = start + seconds * 1000
      playheadMS.value = end !== undefined && Number.isFinite(end) ? Math.min(end, time) : time
    }
    return
  }
  if (activeSeg.value) {
    const end = new Date(toTime.value).getTime()
    const wallMS = Math.min(activeSeg.value.end_wall_ms, activeSeg.value.start_wall_ms + seconds * 1000)
    if (Number.isFinite(end) && wallMS >= end) {
      playheadMS.value = end
      preview.value?.pause()
      stopSlideshow()
      playbackMsg.value = '已播放到当前范围末尾'
    } else playheadMS.value = wallMS
  }
}

function moveSegment(direction: number) {
  const next = chrono.value[activeIndex.value + direction]
  if (!next) return
  const gap = activeSeg.value && direction > 0 ? next.start_wall_ms - activeSeg.value.end_wall_ms : 0
  selectedEvent.value = null
  playbackMsg.value = gap > 500 ? `已跳过 ${(gap / 1000).toFixed(1)} 秒无录像时段` : ''
  selectSeg(next)
}

function onVideoEnded() {
  if (!continuous.value) return
  const end = new Date(toTime.value).getTime()
  if (Number.isFinite(end) && playheadMS.value >= end) {
    playbackMsg.value = '已播放到当前范围末尾'
    return
  }
  if (activeIndex.value >= 0 && activeIndex.value < chrono.value.length - 1) moveSegment(1)
  else {
    stopSlideshow()
    playbackMsg.value = '已播放到当前范围末尾'
  }
}

async function onPlaybackError() {
  const failed = activeSeg.value
  if (!failed || recoveringPlayback) return
  if (isImage(failed) || failed.codec === 'event-clip' || lastRecoverySegment === failed.segment_id) {
    playbackMsg.value = failed.codec === 'hevc' ? '此段使用 HEVC 编码。可用支持 HEVC 的播放器查看，或在本页导出该时段的 H.264 文件。' : '此段录像无法播放，可选择其他时刻继续查看。'
    return
  }
  // Background consolidation can replace a short source while an old page is
  // still open. Resolve its wall time against the current recording index once.
  lastRecoverySegment = failed.segment_id
  recoveringPlayback = true
  const wallMS = playheadMS.value || failed.start_wall_ms
  const camera = streamId.value
  const expectedLoad = loadSequence + 1
  try {
    const wasPlaying = preview.value?.isPlaying() ?? playerAutoStart.value
    await load(wallMS)
    if (camera !== streamId.value || expectedLoad !== loadSequence) return
    if (activeSeg.value && activeSeg.value.start_wall_ms <= wallMS && wallMS < activeSeg.value.end_wall_ms) {
      lastRecoverySegment = activeSeg.value.segment_id
      playbackMsg.value = '录像索引已更新，已按原播放时刻重新定位。'
      await nextTick()
      if (wasPlaying && camera === streamId.value && expectedLoad === loadSequence) void preview.value?.play()
    } else playbackMsg.value = '原播放时刻的录像已不可用，请在时间线上选择其他录像。'
  } finally {
    recoveringPlayback = false
  }
}

function seedExportRange() {
  const ranges = exportableRanges.value
  const range = ranges.find(item => item.start <= playheadMS.value && item.end >= playheadMS.value) || ranges[ranges.length - 1]
  if (!range) return
  const min = Number.isFinite(timelineRange.value.start) ? timelineRange.value.start : range.start
  const max = Number.isFinite(timelineRange.value.end) ? timelineRange.value.end : Date.now()
  const end = Math.floor(Math.min(range.end, max, Date.now()) / 1000) * 1000
  const start = Math.ceil(Math.max(range.start, min, end - 86_400_000) / 1000) * 1000
  if (end > start) setExportTimes(start, end)
}

function setExportTimes(start: number, end: number) {
  exportFromTime.value = toLocalInput(new Date(start))
  exportToTime.value = toLocalInput(new Date(end))
}

async function toggleExport() {
  showExport.value = !showExport.value
  if (!showExport.value) {
    cancelExportPicking()
    return
  }
  if (!exporting.value && !exportFromTime.value && !exportToTime.value) seedExportRange()
  await nextTick()
  if (showExport.value) exportForm.value?.scrollIntoView({ block: 'nearest' })
}

function cancelExportPicking() {
  pickingExportRange.value = false
  pickedExportStart.value = null
  exportPickMessage.value = ''
}

function toggleExportPicking() {
  if (exporting.value || loading.value) return
  if (pickingExportRange.value) {
    cancelExportPicking()
    return
  }
  preview.value?.pause()
  stopSlideshow()
  exportPickMessage.value = ''
  pickingExportRange.value = true
}

function onTimelineSeek(time: number) {
  if (!pickingExportRange.value) {
    seekFromTimeline(time)
    return
  }
  if (!exportableSegments.value.some(seg => seg.start_wall_ms <= time && time <= seg.end_wall_ms)) {
    exportPickMessage.value = '请在绿色录像条上选取。'
    return
  }
  exportPickMessage.value = ''
  const first = pickedExportStart.value
  if (first === null) {
    pickedExportStart.value = time
    return
  }
  const start = Math.ceil(Math.min(first, time) / 1000) * 1000
  const end = Math.floor(Math.max(first, time) / 1000) * 1000
  if (end <= start) {
    exportPickMessage.value = '请选择相距至少一秒的起止时间。'
    return
  }
  setExportTimes(start, end)
  cancelExportPicking()
}

async function exportCurrentRange() {
  if (!validExportRange.value || exporting.value || pickingExportRange.value) return
  const sequence = ++exportSequence
  const body = {
    stream_id: streamId.value,
    start_wall_ms: exportStartMS.value,
    end_wall_ms: exportEndMS.value,
  }
  exporting.value = true
  exportError.value = ''
  recordingExport.value = null
  try {
    const result = await api.exportRecordings(body)
    if (!result?.download_url || !result.filename || !Number.isSafeInteger(result.expires_at) || !Number.isSafeInteger(result.size_bytes)) throw new Error('服务返回的拼接结果不完整')
    if (sequence === exportSequence) recordingExport.value = result
  } catch (error: any) {
    if (sequence === exportSequence) exportError.value = error?.message || '生成 MP4 失败，请重试。'
  } finally {
    // A selection edit invalidates the result, not the server-side POST. Keep
    // the lock until this request settles so it cannot be duplicated.
    exporting.value = false
  }
}

async function loadOlderAlerts() {
  if (alertsLoading.value || !alertsHasMore.value || !loadController) return
  await loadAlertPage(loadSequence, alertPage + 1, loadController.signal)
}

async function loadAlertPage(sequence: number, page: number, signal: AbortSignal) {
  alertsLoading.value = true
  alertsError.value = ''
  const params = alertParams
  try {
    const result = await api.getEvents({ ...params, page: String(page), page_size: '100' }, signal)
    if (sequence !== loadSequence) return
    mergeAlertPage(result.events || [])
    alertPage = page
    alertsHasMore.value = Boolean(result.has_more)
  } catch {
    if (sequence === loadSequence) alertsError.value = '告警加载失败，请刷新重试。'
  } finally {
    if (sequence === loadSequence) alertsLoading.value = false
  }
}

function mergeAlertPage(events: BusinessEvent[]) {
  const existing = new Map(streamEvents.value.map(event => [event.id, event]))
  for (const event of events) existing.set(event.id, event)
  streamEvents.value = [...existing.values()]
}

async function load(preferredWallMS?: number, switchingCamera = false) {
  const sequence = ++loadSequence
  cameraSwitchTime = switchingCamera ? preferredWallMS : undefined
  loadController?.abort()
  alertsLoading.value = false
  alertsHasMore.value = false
  alertsError.value = ''
  stopSlideshow()
  cancelExportPicking()
  playbackMsg.value = ''
  loadError.value = ''
  loadErrorDetail.value = ''
  loading.value = false
  selectedEvent.value = null
  loadedRecordingRange.value = null
  const previousId = activeSeg.value?.stream_id === streamId.value ? activeSeg.value.segment_id : undefined
  activeSeg.value = null
  playheadMS.value = 0
  segments.value = []
  streamEvents.value = []
  if (!streamId.value) return
  const fromMS = fromTime.value ? timelineRange.value.start : undefined
  const toMS = toTime.value ? timelineRange.value.end : undefined
  if ((fromMS !== undefined && !Number.isFinite(fromMS)) || (toMS !== undefined && !Number.isFinite(toMS)) || (fromMS !== undefined && toMS !== undefined && fromMS >= toMS)) {
    loadError.value = '请选择有效的起止时间，结束时间应晚于开始时间。'
    return
  }
  const camera = streamId.value
  const params: Record<string, string> = { stream_id: camera }
  if (fromMS !== undefined) params.from = String(fromMS)
  if (toMS !== undefined) params.to = String(toMS)
  alertParams = params
  loadController = new AbortController()
  const signal = loadController.signal
  const alerts = loadAlertPage(sequence, 1, signal)
  loading.value = true
  try {
    const segRes = await api.getSegments(camera, fromMS, toMS, signal)
    if (sequence !== loadSequence) return
    segments.value = segRes.segments || []
    loadedRecordingRange.value = { streamId: camera, start: fromMS ?? -Infinity, end: toMS ?? Infinity }
    if (!selectedEvent.value) {
      const preferredSeg = preferredWallMS === undefined ? undefined : chrono.value.find((seg) =>
        (switchingCamera || !isImage(seg)) && seg.start_wall_ms <= preferredWallMS && preferredWallMS < seg.end_wall_ms)
      const latest = chrono.value[chrono.value.length - 1] ?? null
      if (preferredSeg && preferredWallMS !== undefined) {
        selectSeg(preferredSeg, (preferredWallMS - preferredSeg.start_wall_ms) / 1000)
      } else if (switchingCamera && preferredWallMS !== undefined && latest) {
        const next = chrono.value.find(seg => seg.start_wall_ms >= preferredWallMS)
        selectSeg(next ?? latest)
        playbackMsg.value = next ? '该摄像头在原播放时刻无录像，已定位到下一段。' : '该摄像头在原播放时刻无录像，已定位到最后一段。'
      } else {
        selectSeg(chrono.value.find(seg => seg.segment_id === previousId) ?? latest)
      }
    }
    if (showExport.value && !exporting.value && !exportFromTime.value && !exportToTime.value) seedExportRange()
  } catch (error) {
    if (sequence === loadSequence) {
      loadError.value = '录像加载失败，请点击「刷新」重试。'
      loadErrorDetail.value = error instanceof Error ? error.message : ''
    }
  } finally {
    if (sequence === loadSequence) loading.value = false
  }
  await alerts
}

function toggleSlideshow() {
  if (slideshow.value) stopSlideshow()
  else { slideshow.value = true; continuous.value = true; scheduleSlideshow() }
}
function stopSlideshow() {
  slideshow.value = false
  if (slideshowTimer !== undefined) { clearTimeout(slideshowTimer); slideshowTimer = undefined }
}
function scheduleSlideshow() {
  if (slideshowTimer !== undefined) { clearTimeout(slideshowTimer); slideshowTimer = undefined }
  if (slideshow.value && activeSeg.value && isImage(activeSeg.value)) slideshowTimer = window.setTimeout(onVideoEnded, 1200)
}

function seekToTime(wallMS: number, videoOnly = false) {
  const match = chrono.value.find((s) => (!videoOnly || !isImage(s)) && s.start_wall_ms <= wallMS && wallMS < s.end_wall_ms)
  if (match) { selectSeg(match, (wallMS - match.start_wall_ms) / 1000); return true }
  return false
}
function seekFromTimeline(wallMS: number) {
  const clip = activeClip.value
  if (Number.isFinite(wallMS) && clip && clip.start_wall_ms <= wallMS && wallMS < clip.end_wall_ms) {
    selectSeg(clip, (wallMS - clip.start_wall_ms) / 1000)
    playbackMsg.value = '正在播放已保存的事件片段'
    return
  }
  if (!chrono.value.length || !Number.isFinite(wallMS)) {
    playbackMsg.value = '此时段没有原始录像，请点击事件查看已保存的片段。'
    return
  }
  selectedEvent.value = null
  playbackMsg.value = ''
  if (seekToTime(wallMS)) return
  const next = chrono.value.find((s) => s.start_wall_ms >= wallMS)
  if (next) { selectSeg(next); playbackMsg.value = '所选时刻没有录像，已定位到下一段录像。' }
  else { selectSeg(chrono.value[chrono.value.length - 1]); playbackMsg.value = '已定位到最后一段录像。' }
}

function playEventClip(ev: BusinessEvent) {
  if (!ev.clip_url && !ev.snapshot_url) return
  stopSlideshow()
  selectedEvent.value = ev
  playbackMsg.value = ev.clip_url ? '正在播放已保存的事件片段' : (ev.clip_status === 'pending' || ev.clip_status === 'processing') ? '事件片段正在生成，先显示事件快照。' : '此事件仅有快照，原始录像可能已过保留期。'
  selectSeg({
    segment_id: ev.id, stream_id: ev.stream_id,
    start_wall_ms: ev.clip_start_wall_ms ?? ev.occurred_at,
    end_wall_ms: ev.clip_end_wall_ms ?? ev.occurred_at,
    codec: ev.clip_url ? 'event-clip' : 'mjpeg-mock', mime_type: ev.clip_mime_type,
    media_url: ev.clip_url || ev.snapshot_url!,
  }, ev.clip_start_wall_ms ? Math.max(0, (ev.occurred_at - ev.clip_start_wall_ms) / 1000) : 0)
}

function jumpToEvent(ev: BusinessEvent, preSeconds = 0, continuousOnly = false) {
  stopSlideshow()
  selectedEvent.value = ev
  continuous.value = true
  playbackMsg.value = ''
  // Verify the event itself exists in the recording before choosing its lead-in;
  // otherwise an old event could land on an unrelated nearby recording.
  const matched = chrono.value.find((s) => !isImage(s) && s.start_wall_ms <= ev.occurred_at && ev.occurred_at < s.end_wall_ms)
  if (matched) {
    const target = ev.occurred_at - preSeconds * 1000
    if (!seekToTime(target, true)) {
      const firstAvailable = chrono.value.find((s) => !isImage(s) && s.start_wall_ms >= target && s.start_wall_ms <= ev.occurred_at) || matched
      selectSeg(firstAvailable, preSeconds === 0 ? (ev.occurred_at - firstAvailable.start_wall_ms) / 1000 : 0)
      if (preSeconds) playbackMsg.value = '事件前的部分录像不可用，已从可用录像开始播放。'
    }
  } else if (!continuousOnly && (ev.clip_url || ev.snapshot_url)) playEventClip(ev)
  else {
    selectSeg(null)
    playbackMsg.value = (!continuousOnly && (ev.clip_status === 'pending' || ev.clip_status === 'processing')) ? '事件片段正在生成' : '该时刻暂无已完成的录像。若告警刚发生，请稍后刷新。'
  }
}

function playAlert(event: BusinessEvent, preSeconds = 0, useClip = false) {
  if (useClip) playEventClip(event)
  else jumpToEvent(event, preSeconds)
  return playSelectedVideo()
}

async function playSelectedVideo() {
  const request = playRequest.value
  await nextTick()
  if (request === playRequest.value && activeSeg.value && !isImage(activeSeg.value)) void preview.value?.play()
}

function setInitialTimeRange(time?: number) {
  rangeChoice.value = time ? 'event' : defaultRangeMinutes
  showCustomRange.value = false
  setTimeRange(time ? {
    from: toLocalInput(new Date(time - 2 * 60_000)),
    to: toLocalInput(new Date(time + 2 * 60_000)),
  } : recentTimeRange(defaultRangeMinutes))
}

async function initializeFromRoute() {
  const sequence = ++routeSequence
  routeController?.abort()
  routeController = new AbortController()
  const signal = routeController.signal
  deferAutoStart.value = false
  const initialLoadSequence = loadSequence
  const query = route.query
  const id = typeof query.event_id === 'string' ? query.event_id : ''
  const queryTime = Number(query.time)
  const linkedTime = Number.isFinite(queryTime) && queryTime > 0 ? queryTime : undefined
  setInitialTimeRange(linkedTime)
  const playOnOpen = query.autoplay === '1'
  let event: BusinessEvent | undefined
  if (id) {
    try {
      const detail = await api.getEventDetail(id, signal)
      if (detail.id === id) event = detail
    } catch { /* An older link can still locate continuous video by camera and time. */ }
    if (sequence !== routeSequence || initialLoadSequence !== loadSequence) return
  }
  if (event?.stream_id) streamId.value = event.stream_id
  else if (typeof query.stream_id === 'string') streamId.value = query.stream_id
  if (store.streams && !store.streams.some(camera => camera.id === streamId.value)) {
    const invalidTarget = Boolean(event?.stream_id || query.stream_id)
    if (invalidTarget) {
      streamId.value = ''
      await load()
      if (sequence === routeSequence) loadError.value = '链接中的摄像头已不可用，请选择其他摄像头。'
      return
    }
    streamId.value = store.activeStreamId
  }
  const time = event?.occurred_at || linkedTime
  if (time !== linkedTime) setInitialTimeRange(time)
  deferAutoStart.value = Boolean(time)
  const expectedLoadSequence = loadSequence + 1
  await load(time)
  if (sequence !== routeSequence || expectedLoadSequence !== loadSequence) {
    if (sequence === routeSequence) deferAutoStart.value = false
    return
  }
  if (event) {
    if (!streamEvents.value.some(item => item.id === event.id)) mergeAlertPage([event])
    jumpToEvent(event, 0, query.continuous === '1')
  } else if (time && !seekToTime(time, playOnOpen)) {
    selectSeg(null)
    playbackMsg.value = '所选事件时刻没有可用录像。'
  }
  deferAutoStart.value = false
  // A link labeled “播放录像” is an explicit play action even if passive autoplay is off.
  if (playOnOpen && time && !autoStart.value) await playSelectedVideo()
}

onMounted(async () => { mounted = true; await initializeFromRoute() })
watch([() => route.query.event_id, () => route.query.stream_id, () => route.query.time, () => route.query.autoplay, () => route.query.continuous],
  () => { if (mounted) void initializeFromRoute() })
watch(() => store.events, (events) => {
  const updates = new Map((events || []).map((event) => [event.id, event]))
  streamEvents.value = streamEvents.value.map((event) => ({ ...event, ...updates.get(event.id) }))
  if (selectedEvent.value) {
    const updated = updates.get(selectedEvent.value.id)
    if (!updated) return
    const wasReady = Boolean(selectedEvent.value.clip_url)
    selectedEvent.value = { ...selectedEvent.value, ...updated }
    if (!wasReady && updated.clip_url) playbackMsg.value = '事件片段已生成'
  }
}, { deep: true })
onUnmounted(() => { mounted = false; routeSequence++; routeController?.abort(); loadSequence++; exportSequence++; loadController?.abort(); stopSlideshow() })
</script>

<style scoped>
.playback-page { container: playback / inline-size; }
.top-bar { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; margin-bottom: 18px; }
.playback-filters { display: flex; flex-wrap: wrap; align-items: end; gap: 10px; margin-bottom: 14px; }
.playback-filters > .filter-field, .playback-filters > .time-range-preset { flex: 0 1 184px; }
.applied-range { flex-basis: 100%; margin: 0; font-size: 12px; font-variant-numeric: tabular-nums; }
.filter-actions { display: flex; gap: 6px; }
.custom-range { display: flex; flex-wrap: wrap; gap: 10px; flex-basis: 100%; }
.filter-field { display: flex; flex-direction: column; gap: 5px; min-width: 0; font-size: 12px; color: var(--muted); }
.filter-field .select { width: 100%; min-height: 40px; }
.playback-filters > .playback-cameras { flex: 0 1 auto; max-width: 100%; }
.playback-setting { display: flex; align-items: center; gap: 6px; font-size: 12px; color: var(--muted); }
.playback-setting input { margin: 0; accent-color: var(--accent); }
.select { background: var(--bg); border: 1px solid var(--border); border-radius: var(--radius-control); padding: 6px 10px; }
.playback-workspace { overflow: hidden; border: 1px solid var(--border); border-radius: var(--radius-card); background: var(--panel); }
.playback-main { display: grid; grid-template-columns: minmax(0, 1fr) clamp(210px, 27%, 400px); border-bottom: 1px solid var(--border); }
.player { min-width: 0; padding: 10px 12px; background: var(--panel); }
.preview-box { min-width: 0; }
.preview-box :deep(.media-stage) { --preview-media-height: clamp(170px, 39vh, 520px); border-radius: var(--radius-inner); }
.preview-box :deep(.media-preview:fullscreen .media-stage) { --preview-media-height: calc(100vh - 100px); }
.preview-box :deep(.player-controls .btn) { min-height: 34px; padding-block: 5px; }
.empty-player {
  display: grid; min-height: clamp(98px, 15svh, 160px); place-items: center; padding: 12px;
  text-align: center; font-size: 13px; border-radius: var(--radius-inner); background: var(--panel-alt);
}
.playback-feedback { display: grid; justify-items: start; gap: 4px; margin-bottom: 12px; }
.playback-feedback .notice { margin: 0; }
.playback-feedback details { max-width: 100%; color: var(--muted); font-size: 12px; overflow-wrap: anywhere; }
.player-status { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 12px; min-height: 25px; margin-top: 6px; font-size: 12px; }
.player-status time { font-variant-numeric: tabular-nums; }
.alert-panel { display: flex; flex-direction: column; min-width: 0; min-height: 0; border-left: 1px solid var(--border); }
.alert-header, .alert-actions { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; padding: 11px 12px; }
.alert-header { justify-content: space-between; border-bottom: 1px solid var(--border); }
.alert-header h2, .export-form-heading h2 { margin: 0; font-size: 14px; }
.alert-count { min-width: 23px; padding: 2px 8px; border-radius: 999px; background: var(--selected); color: var(--muted); font-size: 11px; text-align: center; }
.alert-list { flex: 1 1 0; min-height: 100px; padding: 6px; overflow: auto; overscroll-behavior: contain; scrollbar-width: thin; }
.alert-row { display: grid; grid-template-columns: 7px minmax(0, 1fr) auto 8px; align-items: center; gap: 7px; width: 100%; min-height: 39px; padding: 6px; border: 1px solid transparent; border-radius: var(--radius-control); background: transparent; text-align: left; font-size: 12px; cursor: pointer; }
.alert-row:disabled { cursor: wait; opacity: .6; }
.alert-row:hover:not(:disabled), .alert-row[aria-pressed="true"] { background: var(--selected); }
.alert-row[aria-pressed="true"] { border-color: var(--border); }
.alert-row:focus-visible { outline-offset: -2px; }
.alert-row time { color: var(--muted); font-size: 11px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.alert-dot { width: 6px; height: 6px; border-radius: 1px; transform: rotate(45deg); background: var(--warn); }
.alert-dot.severity-high { background: var(--danger); }
.alert-dot.severity-low { background: var(--accent); }
.alert-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.alert-play { color: var(--accent); font-size: 16px; }
.alert-actions { border-top: 1px solid var(--border); }
.alert-empty { margin: 8px 6px; font-size: 12px; }
.more-alerts { margin: 4px 0 0; width: 100%; }
.export-panel { border-top: 1px solid var(--border); }
.export-bar, .export-form-heading { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 7px; }
.export-bar { padding: 8px 16px; }
.export-toggle { margin-left: auto; min-height: 34px; padding-block: 4px; font-size: 12px; }
.export-form { margin: 0 16px 14px; padding: 12px; border: 1px solid var(--border); border-radius: 9px; background: var(--panel); }
.export-fields { display: flex; flex-wrap: wrap; align-items: end; gap: 9px; margin-top: 9px; }
.export-fields .filter-field { flex: 0 1 222px; }
.export-duration, .range-guide { margin: 8px 0 0; font-size: 12px; }
.range-guide { color: var(--accent); }
.export-result { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 12px; margin-top: 12px; padding: 10px; border: 1px solid #2b5c4e; border-radius: 8px; background: var(--selected); font-size: 13px; }
.export-result strong { color: var(--ok); }
.export-result small { display: block; }
.export-expiry { font-size: 11px; }
.compact-btn { min-height: 30px; border-radius: 7px; padding: 4px 9px; font-size: 12px; }
.notice { margin: 8px 0; font-size: 12px; }
.error { color: var(--danger); }
.snapshot-box { position: absolute; border: 2px solid var(--accent); box-sizing: border-box; pointer-events: none; }
.snapshot-pet { border-color: var(--ok); }
.snapshot-box span { position: absolute; left: -2px; top: 0; background: var(--accent); color: white; padding: 1px 5px; font-size: 12px; }
.snapshot-pet span { background: #15803d; }
/* Keep seeking next to the picture even when the alert list grows. */
.playback-main { grid-template-areas: "player alerts" "timeline alerts"; }
.playback-main > .player { grid-area: player; }
.playback-main > .alert-panel { grid-area: alerts; }
.playback-main > :deep(.playback-timeline) { grid-area: timeline; }

@container playback (max-width: 760px) {
  .playback-main { grid-template-columns: minmax(0, 1fr); grid-template-areas: "player" "timeline" "alerts"; }
  .alert-panel { border-left: 0; border-top: 1px solid var(--border); }
  .alert-list { flex-basis: auto; min-height: 0; max-height: 154px; }
  .alert-header, .alert-actions { padding-block: 8px; }
  .playback-filters > .filter-field, .playback-filters > .time-range-preset { flex: 1 1 130px; }
  .playback-filters > .playback-cameras { flex-basis: 100%; }
}
@container playback (max-width: 410px) {
  .export-fields .filter-field, .export-fields > .btn, .custom-range > .filter-field { flex: 1 1 100%; }
}
@media (pointer: coarse) {
  .compact-btn, .alert-row { min-height: 44px; }
}
</style>
