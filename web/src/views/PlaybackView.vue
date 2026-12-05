<template>
  <div class="card playback-page">
    <div class="top-bar">
      <div>
        <h2 style="margin:0">录像回放</h2>
        <p class="muted playback-caption">选择摄像头与时间范围，查看录像和事件。</p>
      </div>
      <label class="playback-setting"><input v-model="autoStart" type="checkbox" /> 自动开始播放</label>
    </div>
    <div :class="['playback-filters', { 'show-custom-range': showCustomRange }]" aria-label="回放筛选">
      <label class="filter-field">
        <span>摄像头</span>
        <select v-model="streamId" class="select" aria-label="摄像头" @change="load()">
          <option v-for="s in store.streams" :key="s.id" :value="s.id">{{ s.name }}</option>
        </select>
      </label>
      <TimeRangePreset label="回放快捷时间范围" @select-range="applyPlaybackTimeRange" />
      <label class="filter-field custom-time-field" id="playback-from-field">
        <span>开始时间</span>
        <input type="datetime-local" step="1" v-model="fromTime" class="select" aria-label="开始时间" @change="load()" />
      </label>
      <label class="filter-field custom-time-field" id="playback-to-field">
        <span>结束时间</span>
        <input type="datetime-local" step="1" v-model="toTime" class="select" aria-label="结束时间" @change="load()" />
      </label>
      <div class="filter-actions">
        <button type="button" class="btn custom-range-toggle" :aria-expanded="showCustomRange" aria-controls="playback-from-field playback-to-field" @click="showCustomRange = !showCustomRange">{{ showCustomRange ? '收起时间' : '自定义时间' }}</button>
        <button class="btn" :disabled="loading" @click="load()">{{ loading ? '正在加载…' : '刷新录像' }}</button>
      </div>
    </div>
    <p v-if="Number.isFinite(timelineRange.start) && Number.isFinite(timelineRange.end)" class="playback-range muted">回放范围：{{ formatDateTime(timelineRange.start) }} — {{ formatDateTime(timelineRange.end) }}</p>
    <div v-if="loadError" class="notice" role="alert">{{ loadError }}</div>
    <div v-if="allMjpeg" class="notice muted">当前时间范围仅有图片记录，可点击「顺序查看」浏览。</div>

    <section class="playback-workspace" :style="{ '--playback-aspect': mediaAspect }" aria-label="录像播放器与时间轴">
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
            @dimensionschange="mediaAspect = $event.width / $event.height"
            @timeupdate="onTimeUpdate"
            @error="onPlaybackError"
          >
            <div v-if="isImage(activeSeg) && selectedEvent?.id === activeSeg.segment_id && selectedEvent.bbox" class="snapshot-box" :class="selectedEvent.bbox_type === 'PET' ? 'snapshot-pet' : 'snapshot-person'" :style="snapshotBoxStyle(selectedEvent)">
              <span>{{ selectedEvent.bbox_type === 'PET' ? '宠物' : '人员' }}</span>
            </div>
          </MediaPreview>
        </template>
        <div v-else class="empty muted">{{ loading ? '正在加载录像…' : '此时间范围内没有录像，可调整时间或选择事件查看已保存的片段。' }}</div>
      </div>
      <PlaybackTimeline
        v-if="streamEvents.length || timelineSegments.length"
        :key="streamId"
        :events="chronologicalEvents"
        :segments="timelineSegments"
        :playhead-ms="playheadMS"
        :selected-event-id="selectedEvent?.id"
        :range-start="timelineDisplayRange.start"
        :range-end="timelineDisplayRange.end"
        @select-event="jumpToEvent"
        @seek="seekFromTimeline"
      />
      <template v-if="activeSeg">
        <div class="preview-controls">
          <button class="btn" :disabled="activeIndex <= 0" @click="moveSegment(-1)">较早录像</button>
          <button class="btn" :disabled="activeIndex < 0 || activeIndex >= chrono.length - 1" @click="moveSegment(1)">较新录像</button>
          <label class="continuous-toggle"><input v-model="continuous" type="checkbox" /> 自动连续播放</label>
          <button v-if="hasMjpeg" class="btn" @click="toggleSlideshow">{{ slideshow ? '暂停查看' : '顺序查看' }}</button>
        </div>
        <div v-if="selectedEvent" class="preview-controls event-controls">
          <span>{{ selectedEvent.event_type }} · {{ formatTime(selectedEvent.occurred_at) }}</span>
          <button v-if="selectedEventRecorded" class="btn" @click="jumpToEvent(selectedEvent, 0)">跳到事件时刻</button>
          <button v-if="selectedEventRecorded" class="btn" @click="jumpToEvent(selectedEvent, 25)">查看前 25 秒</button>
          <button v-if="selectedEvent.clip_url" class="btn" @click="playEventClip(selectedEvent)">播放完整事件片段</button>
        </div>
        <div v-if="playbackMsg" class="notice muted" role="status">{{ playbackMsg }}</div>
        <div class="muted recording-time">
          <template v-if="activeSeg.codec === 'event-clip'">事件片段 · 已播放 {{ clipElapsed.toFixed(1) }} 秒</template>
          <template v-else>当前录像 · {{ formatDateTime(playheadMS || activeSeg.start_wall_ms) }}</template>
        </div>
      </template>
    </section>

    <section class="export-panel" aria-label="拼接录像并下载">
      <strong>拼接录像</strong>
      <p class="muted">将已保留录像合并为独立 MP4 保存到 RustFS / S3。需要已配置对象存储和 ffmpeg；所选区间必须有完整录像覆盖，中断不能超过 1 秒，最长 24 小时。</p>
      <p class="muted">摄像头：{{ exportStreamName }}。在下方单独设置拼接时间，时间按本机时区显示。</p>
      <form @submit.prevent="exportCurrentRange">
        <div class="export-fields">
          <label class="export-field">拼接开始时间
            <input v-model="exportFromTime" type="datetime-local" step="1" class="select" aria-label="拼接开始时间" aria-describedby="export-range-hint" :aria-invalid="Boolean(exportRangeError)" :disabled="exporting" required />
          </label>
          <label class="export-field">拼接结束时间
            <input v-model="exportToTime" type="datetime-local" step="1" class="select" aria-label="拼接结束时间" aria-describedby="export-range-hint" :aria-invalid="Boolean(exportRangeError)" :disabled="exporting" required />
          </label>
          <TimeRangePreset class="export-field" label="拼接快捷时间范围" :disabled="exporting" @select-range="applyExportTimeRange" />
          <button type="submit" class="btn" :disabled="!validExportRange || exporting">{{ exporting ? '正在拼接并上传…' : '拼接并保存到 RustFS' }}</button>
        </div>
        <div class="export-shortcuts">
          <button type="button" class="btn" :disabled="exporting || !fromTime || !toTime" @click="usePlaybackRange()">使用回放筛选时间</button>
          <button type="button" class="btn" :disabled="exporting || !canUseCurrentSegment" @click="useCurrentSegmentRange">使用当前录像段</button>
          <span v-if="validExportRange" class="muted">所选时长 {{ exportDuration }}</span>
        </div>
      </form>
      <p class="muted">快捷范围和按钮只填入时间；“回放筛选时间”来自页面顶部的开始、结束时间。</p>
      <p v-if="exportRangeMessage" class="export-range-message" role="status" aria-live="polite">{{ exportRangeMessage }}</p>
      <p id="export-range-hint" class="muted">{{ exportRangeError || '若提示录像不完整，请缩小范围，或使用当前录像段的时间。' }}</p>
      <p v-if="exportError" class="notice export-error" role="alert">{{ exportError }}</p>
      <div v-if="recordingExport" class="export-result" role="status">
        <span>{{ recordingExport.filename }} · {{ formatBytes(recordingExport.size_bytes) }} · {{ formatDateTime(recordingExport.start_wall_ms) }} – {{ formatDateTime(recordingExport.end_wall_ms) }}</span>
        <a class="btn" :href="recordingExport.download_url" target="_blank" rel="noopener noreferrer" :download="recordingExport.filename">下载拼接视频</a>
        <span class="muted">下载链接有效至 {{ formatDateTime(recordingExport.expires_at) }}；视频已单独保存在 RustFS / S3。</span>
      </div>
    </section>

    <RecordingManagementPanel :stream-id="streamId" :show-playback-link="false" @changed="load" />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { api, type BusinessEvent, type RecordingExport, type RecordingSegment } from '../api/client'
import MediaPreview from '../components/MediaPreview.vue'
import PlaybackTimeline from '../components/PlaybackTimeline.vue'
import RecordingManagementPanel from '../components/RecordingManagementPanel.vue'
import TimeRangePreset from '../components/TimeRangePreset.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const route = useRoute()
const streamId = ref(store.activeStreamId || 'cam1')
const fromTime = ref('')
const toTime = ref('')
const showCustomRange = ref(false)
const segments = ref<RecordingSegment[]>([])
const streamEvents = ref<BusinessEvent[]>([])
const chronologicalEvents = computed(() => [...streamEvents.value].sort((a, b) => a.occurred_at - b.occurred_at || a.id.localeCompare(b.id)))
const timelineRange = computed(() => ({ start: new Date(fromTime.value).getTime(), end: new Date(toTime.value).getTime() }))
const AUTO_START_KEY = 'ding-butler.playback.auto-start'
const activeSeg = ref<RecordingSegment | null>(null)
const selectedEvent = ref<BusinessEvent | null>(null)
const preview = ref<InstanceType<typeof MediaPreview> | null>(null)
const mediaAspect = ref(16 / 9)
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
const exportRangeMessage = ref('')
const exportStreamName = computed(() => store.streams?.find((stream) => stream.id === streamId.value)?.name || streamId.value || '未选择')
const exportRangeError = computed(() => {
  if (!streamId.value) return '请先选择摄像头。'
  if (!exportFromTime.value || !exportToTime.value) return '请填写拼接开始时间和结束时间。'
  const start = new Date(exportFromTime.value).getTime()
  const end = new Date(exportToTime.value).getTime()
  if (!Number.isFinite(start) || !Number.isFinite(end) || start <= 0) return '请填写有效的拼接起止时间。'
  if (end <= start) return '拼接结束时间须晚于开始时间。'
  if (end - start > 24 * 60 * 60 * 1000) return '拼接时间范围不能超过 24 小时。'
  if (end > Date.now()) return '拼接结束时间不能晚于当前时间。'
  return ''
})
const validExportRange = computed(() => !exportRangeError.value)
const exportDuration = computed(() => {
  const seconds = (new Date(exportToTime.value).getTime() - new Date(exportFromTime.value).getTime()) / 1000
  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor(seconds % 3600 / 60)
  return [hours ? `${hours} 小时` : '', minutes ? `${minutes} 分` : '', seconds % 60 ? `${seconds % 60} 秒` : ''].filter(Boolean).join(' ')
})
const canUseCurrentSegment = computed(() => {
  const seg = activeSeg.value
  return Boolean(seg && seg.stream_id === streamId.value && !isImage(seg) && seg.codec !== 'event-clip'
    && Number.isFinite(seg.start_wall_ms) && Number.isFinite(seg.end_wall_ms) && seg.start_wall_ms > 0
    && Math.ceil(seg.start_wall_ms / 1000) < Math.floor(seg.end_wall_ms / 1000))
})
const loading = ref(false)
const loadError = ref('')
const playbackMsg = ref('')
const startAt = ref(0)
const playRequest = ref(0)
const playheadMS = ref(0)
const clipElapsed = ref(0)
let slideshowTimer: number | undefined
let loadSequence = 0
let exportSequence = 0
let routeSequence = 0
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
  exportRangeMessage.value = ''
  exporting.value = false
}, { flush: 'sync' })
watch([fromTime, toTime], () => { exportRangeMessage.value = '' }, { flush: 'sync' })

function isImage(seg: RecordingSegment) { return seg.codec === 'mjpeg-mock' || Boolean(seg.mime_type?.startsWith('image/')) }
const hasMjpeg = computed(() => segments.value.some(isImage))
const allMjpeg = computed(() => segments.value.length > 0 && segments.value.every(isImage))

const chrono = computed(() => [...segments.value].sort((a, b) => a.start_wall_ms - b.start_wall_ms))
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

function formatTime(ms: number) { return new Date(ms).toLocaleTimeString('zh-CN', { hour12: false }) }
function formatDateTime(ms: number) { return new Date(ms).toLocaleString('zh-CN', { hour12: false }) }
function formatBytes(bytes: number) {
  if (!Number.isFinite(bytes) || bytes < 0) return '—'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KB', 'MB', 'GB', 'TB']
  let value = bytes / 1024, unit = 0
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit++ }
  return `${value.toFixed(1)} ${units[unit]}`
}
function toLocalInput(d: Date) {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
}
function applyPlaybackTimeRange(range: { from: string; to: string }) {
  fromTime.value = range.from
  toTime.value = range.to
  void load()
}
function applyExportTimeRange(range: { from: string; to: string }) {
  exportFromTime.value = range.from
  exportToTime.value = range.to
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
    playbackMsg.value = '此段录像无法播放，可选择其他时刻继续查看。'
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

function usePlaybackRange(showMessage = true) {
  const unchanged = exportFromTime.value === fromTime.value && exportToTime.value === toTime.value
  exportFromTime.value = fromTime.value
  exportToTime.value = toTime.value
  if (showMessage) {
    exportError.value = ''
    exportRangeMessage.value = `${unchanged ? '当前拼接时间已与回放筛选一致' : '已填入回放筛选时间'}：${formatDateTime(new Date(exportFromTime.value).getTime())} – ${formatDateTime(new Date(exportToTime.value).getTime())}。确认后点击「拼接并保存到 RustFS」开始拼接。`
  }
}

function useCurrentSegmentRange() {
  const seg = activeSeg.value
  if (!seg || !canUseCurrentSegment.value) return
  // Keep second-precision inputs inside the segment's actual coverage.
  exportFromTime.value = toLocalInput(new Date(Math.ceil(seg.start_wall_ms / 1000) * 1000))
  exportToTime.value = toLocalInput(new Date(Math.floor(seg.end_wall_ms / 1000) * 1000))
  exportError.value = ''
  exportRangeMessage.value = `已填入当前录像段时间：${formatDateTime(new Date(exportFromTime.value).getTime())} – ${formatDateTime(new Date(exportToTime.value).getTime())}。确认后点击「拼接并保存到 RustFS」开始拼接。`
}

async function exportCurrentRange() {
  if (!validExportRange.value || exporting.value) return
  const sequence = ++exportSequence
  const body = {
    stream_id: streamId.value,
    start_wall_ms: new Date(exportFromTime.value).getTime(),
    end_wall_ms: new Date(exportToTime.value).getTime(),
  }
  exporting.value = true
  exportError.value = ''
  exportRangeMessage.value = ''
  recordingExport.value = null
  try {
    const result = await api.exportRecordings(body)
    if (!result?.download_url || !result.filename || !Number.isSafeInteger(result.expires_at) || !Number.isSafeInteger(result.size_bytes)) throw new Error('服务返回的拼接结果不完整')
    if (sequence === exportSequence) recordingExport.value = result
  } catch (error: any) {
    if (sequence === exportSequence) exportError.value = error?.message || '录像拼接失败，请检查对象存储、ffmpeg 和所选区间的录像覆盖。'
  } finally {
    if (sequence === exportSequence) exporting.value = false
  }
}

async function load(preferredWallMS?: number) {
  const sequence = ++loadSequence
  stopSlideshow()
  playbackMsg.value = ''
  loadError.value = ''
  loading.value = false
  selectedEvent.value = null
  const previousId = activeSeg.value?.stream_id === streamId.value ? activeSeg.value.segment_id : undefined
  activeSeg.value = null
  segments.value = []
  streamEvents.value = []
  if (!streamId.value) return
  const fromMS = fromTime.value ? new Date(fromTime.value).getTime() : undefined
  const toMS = toTime.value ? new Date(toTime.value).getTime() : undefined
  if ((fromMS !== undefined && !Number.isFinite(fromMS)) || (toMS !== undefined && !Number.isFinite(toMS)) || (fromMS !== undefined && toMS !== undefined && fromMS > toMS)) {
    loadError.value = '请选择有效的起止时间，结束时间应晚于开始时间。'
    return
  }
  loading.value = true
  try {
    const params: Record<string, string> = { stream_id: streamId.value }
    if (fromMS !== undefined) params.from = String(fromMS)
    if (toMS !== undefined) params.to = String(toMS)
    const [segRes, evRes] = await Promise.all([api.getSegments(streamId.value, fromMS, toMS), api.getEvents(params)])
    if (sequence !== loadSequence) return
    segments.value = segRes.segments || []
    streamEvents.value = evRes.events || []
    const preferredSeg = preferredWallMS === undefined ? null : chrono.value.find((seg) => !isImage(seg) && seg.start_wall_ms <= preferredWallMS && preferredWallMS < seg.end_wall_ms)
    const fallbackSeg = chrono.value.find((seg) => seg.segment_id === previousId) || chrono.value[chrono.value.length - 1] || null
    selectSeg(preferredSeg || fallbackSeg, preferredSeg && preferredWallMS !== undefined ? (preferredWallMS - preferredSeg.start_wall_ms) / 1000 : 0)
  } catch (error: any) {
    if (sequence === loadSequence) loadError.value = error?.message || '录像加载失败，请重试。'
  } finally {
    if (sequence === loadSequence) loading.value = false
  }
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

function seekToTime(wallMS: number) {
  const match = chrono.value.find((s) => s.start_wall_ms <= wallMS && wallMS < s.end_wall_ms)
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

function jumpToEvent(ev: BusinessEvent, preSeconds = 0) {
  stopSlideshow()
  selectedEvent.value = ev
  continuous.value = true
  playbackMsg.value = ''
  // Verify the event itself exists in the recording before choosing its lead-in;
  // otherwise an old event could land on an unrelated nearby recording.
  const matched = chrono.value.find((s) => s.start_wall_ms <= ev.occurred_at && ev.occurred_at < s.end_wall_ms)
  if (matched) {
    const target = ev.occurred_at - preSeconds * 1000
    if (!seekToTime(target)) {
      const firstAvailable = chrono.value.find((s) => s.start_wall_ms >= target && s.start_wall_ms <= ev.occurred_at) || matched
      selectSeg(firstAvailable, preSeconds === 0 ? (ev.occurred_at - firstAvailable.start_wall_ms) / 1000 : 0)
      if (preSeconds) playbackMsg.value = '事件前的部分录像不可用，已从可用录像开始播放。'
    }
  } else if (ev.clip_url || ev.snapshot_url) playEventClip(ev)
  else playbackMsg.value = (ev.clip_status === 'pending' || ev.clip_status === 'processing') ? '事件片段正在生成，完成后会自动更新。' : '此事件时刻没有可用录像，可能已过录像保留期。'
}

async function initializeFromRoute() {
  const sequence = ++routeSequence
  deferAutoStart.value = false
  const initialLoadSequence = loadSequence
  const query = route.query
  const id = typeof query.event_id === 'string' ? query.event_id : ''
  const queryTime = Number(query.time)
  let event: BusinessEvent | undefined
  if (id) {
    try { event = await api.getEventDetail(id) } catch { /* The time in the link still allows continuous playback. */ }
    if (sequence !== routeSequence || initialLoadSequence !== loadSequence) return
  }
  if (event?.stream_id) streamId.value = event.stream_id
  else if (typeof query.stream_id === 'string') streamId.value = query.stream_id
  const time = event?.occurred_at || (Number.isFinite(queryTime) && queryTime > 0 ? queryTime : undefined)
  fromTime.value = toLocalInput(new Date(time ? time - 2 * 60000 : Date.now() - 24 * 3600 * 1000))
  toTime.value = toLocalInput(new Date(time ? time + 2 * 60000 : Date.now()))
  usePlaybackRange(false)
  deferAutoStart.value = Boolean(time)
  const expectedLoadSequence = loadSequence + 1
  await load(time)
  if (sequence !== routeSequence || expectedLoadSequence !== loadSequence) {
    if (sequence === routeSequence) deferAutoStart.value = false
    return
  }
  if (event) {
    jumpToEvent(event)
  } else if (time) {
    if (!seekToTime(time)) playbackMsg.value = '所选事件时刻没有可用录像。'
  }
  deferAutoStart.value = false
}

onMounted(async () => { mounted = true; await initializeFromRoute() })
watch(() => route.fullPath, () => { if (mounted) void initializeFromRoute() })
watch(() => store.events, (events) => {
  const updates = new Map((events || []).map((event) => [event.id, event]))
  streamEvents.value = streamEvents.value.map((event) => ({ ...event, ...updates.get(event.id) }))
  if (selectedEvent.value) {
    const updated = updates.get(selectedEvent.value.id)
    if (!updated) return
    const wasReady = Boolean(selectedEvent.value.clip_url)
    selectedEvent.value = { ...selectedEvent.value, ...updated }
    if (!wasReady && updated.clip_url) playbackMsg.value = '事件片段已生成，可点击「播放完整事件片段」查看。'
  }
}, { deep: true })
onUnmounted(() => { mounted = false; routeSequence++; loadSequence++; exportSequence++; stopSlideshow() })
</script>

<style scoped>
.playback-page { container: playback / inline-size; }
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 18px; flex-wrap: wrap; gap: 12px; }
.top-bar > div { min-width: 0; }
.playback-caption { margin: 5px 0 0; font-size: 13px; }
.playback-filters { display: grid; grid-template-columns: minmax(120px, 1fr) minmax(140px, 1fr) repeat(2, minmax(210px, 1.25fr)) auto; align-items: end; gap: 12px; margin-bottom: 10px; }
.filter-actions { display: flex; gap: 8px; }
.custom-range-toggle { display: none; }
.playback-range { margin: 0 0 16px; font-size: 12px; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.filter-field { display: flex; flex-direction: column; gap: 6px; min-width: 0; font-size: 12px; color: var(--muted); }
.filter-field .select { width: 100%; min-height: 40px; }
.row { display: flex; gap: 8px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.playback-setting { display: flex; align-items: center; gap: 6px; font-size: 13px; white-space: nowrap; }
.select { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
.playback-workspace { width: 100%; max-width: min(1120px, calc(clamp(220px, 44vh, 560px) * var(--playback-aspect, 1.777778) + 26px)); margin-inline: auto; padding: 12px; background: #020617; border: 1px solid var(--border); border-radius: 10px; min-width: 0; }
.playback-workspace > .playback-timeline { margin: 12px 0 0; padding: 12px 0 0; border: 0; border-top: 1px solid var(--border); border-radius: 0; background: transparent; }
.export-panel { margin: 16px 0; padding: 14px; border: 1px solid var(--border); border-radius: 10px; }
.export-panel p { margin: 6px 0 10px; font-size: 13px; line-height: 1.6; }
.export-fields { display: flex; align-items: flex-end; gap: 12px; flex-wrap: wrap; }
.export-field { display: flex; flex: 0 1 280px; flex-direction: column; gap: 6px; min-width: 0; max-width: 100%; font-size: 13px; }
.export-field .select { width: 100%; min-height: 40px; }
.export-shortcuts, .export-result { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 10px; font-size: 13px; }
.export-error { color: #f87171; }
.export-range-message { color: var(--ok); }
.export-result { justify-content: flex-start; font-size: 13px; }
.preview-box { min-height: 180px; min-width: 0; overflow-wrap: anywhere; }
.preview-controls { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; margin-top: 10px; }
.snapshot-box { position: absolute; border: 2px solid #38bdf8; box-sizing: border-box; pointer-events: none; }
.snapshot-pet { border-color: #4ade80; }
.snapshot-box span { position: absolute; left: -2px; top: 0; background: #0284c7; color: white; padding: 1px 5px; font-size: 12px; }
.snapshot-pet span { background: #15803d; }
.continuous-toggle { display: flex; align-items: center; gap: 6px; font-size: 13px; }
.event-controls { padding-top: 10px; border-top: 1px solid var(--border); font-size: 13px; }
.notice { margin: 10px 0; font-size: 13px; }
.empty { padding: 48px 12px; text-align: center; }
.recording-time { margin-top: 10px; font-size: 13px; }
.muted { color: var(--muted); }
button:disabled { opacity: .45; cursor: default; }
@container playback (max-width: 850px) {
  .playback-filters { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .filter-actions { grid-column: 1 / -1; justify-content: flex-end; }
}
@container playback (max-width: 480px) {
  .playback-filters { gap: 10px; }
  .playback-filters:not(.show-custom-range) .custom-time-field { display: none; }
  .custom-time-field { grid-column: 1 / -1; }
  .filter-actions > .btn { flex: 1; }
  .custom-range-toggle { display: block; }
  .export-field { flex-basis: 100%; }
  .export-fields > .btn { width: 100%; }
}
@media (max-width: 640px) {
  .playback-workspace { padding: 8px; }
  .preview-controls { gap: 8px; }
  .continuous-toggle { min-height: 44px; }
  .export-field { flex-basis: 100%; }
  .export-fields > .btn { width: 100%; }
}
</style>
