<template>
  <div class="processing-page">
    <h2 class="processing-title">媒体处理</h2>
    <section class="card processing-panel" aria-labelledby="recording-title">
      <header class="top-bar">
        <h3 id="recording-title">录像设置</h3>
        <button class="btn" type="button" :disabled="busy" @click="load">{{ busy ? '处理中…' : '刷新状态' }}</button>
      </header>
      <p v-if="error" class="processing-error" role="alert">{{ error }}</p>
      <p v-if="notice" class="processing-notice" role="status">{{ notice }}</p>
      <form v-if="status" @submit.prevent="save">
        <div class="processing-controls">
          <label for="recording-codec">录像编码
            <select id="recording-codec" v-model="mode" :disabled="busy" aria-describedby="recording-codec-help">
              <option value="original">保留视频原码</option>
              <option value="h264">优先保证 H.264 兼容</option>
            </select>
          </label>
          <label for="recording-duration">分段时长（秒）
            <input id="recording-duration" v-model.number="seconds" type="number" min="5" max="120" step="1" required :disabled="busy" aria-describedby="recording-duration-help" />
          </label>
        </div>
        <p id="recording-codec-help" class="muted">
          {{ mode === 'original'
            ? '视频直接封装为 MP4。H.265 回放需要浏览器支持该编码。已有 AAC 音轨可直接保留，其他音轨转成 AAC。'
            : '已有兼容的 H.264 视频可直接保留，其他视频由服务器转成 H.264，会增加算力开销。' }}
        </p>
        <p id="recording-duration-help" class="muted">默认 60 秒。原码分段跟随源关键帧，闭片后可回放。保存后正在录制的摄像头会短暂重连录像。</p>
        <p v-if="!status.ffmpeg_available" class="muted">FFmpeg 不可用时，go2rtc 录制沿用源编码。</p>
        <button type="submit" class="btn btn-primary" :disabled="busy || !dirty || !valid">保存录像设置</button>
      </form>
    </section>

    <template v-if="status">
      <section class="card processing-panel" aria-labelledby="tools-title">
        <h3 id="tools-title">媒体工具</h3>
        <dl class="processing-metrics">
          <div><dt>go2rtc</dt><dd>{{ status.relay_running ? '运行中' : '未运行' }}</dd></div>
          <div><dt>FFmpeg</dt><dd>{{ status.ffmpeg_available ? '可用' : '不可用' }}</dd></div>
          <div><dt>ffprobe</dt><dd>{{ status.ffprobe_available ? '可用' : status.ffmpeg_available ? '由 FFmpeg 探测' : '不可用' }}</dd></div>
          <div><dt>H.264 编码器</dt><dd>{{ status.h264_encoder || '不可用' }}</dd></div>
        </dl>
      </section>

      <section class="card processing-panel" aria-labelledby="workers-title">
        <h3 id="workers-title">录制进程</h3>
        <p v-if="!status.workers.length" class="muted">当前没有录制任务。</p>
        <div v-else class="processing-table">
          <table>
            <thead><tr><th>摄像头</th><th>状态</th><th>视频</th><th>音频</th><th>分段时长</th><th>最近闭片</th></tr></thead>
            <tbody>
              <tr v-for="worker in status.workers" :key="worker.stream_id">
                <th scope="row">{{ cameraName(worker.stream_id) }}</th>
                <td>{{ workerModes[worker.mode] || worker.mode }}</td>
                <td>{{ videoLabels[worker.video] || worker.video || '—' }}</td>
                <td>{{ audioLabels[worker.audio] || worker.audio || '—' }}</td>
                <td>{{ worker.segment_seconds }} 秒</td>
                <td>{{ worker.last_closed_ms ? dateFormat.format(worker.last_closed_ms) : '等待闭片' }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section class="card processing-panel" aria-labelledby="preview-title">
        <h3 id="preview-title">直播 JPEG 取帧</h3>
        <p class="muted">服务启动后累计的取帧结果。直播先取分析服务的真实帧，缺帧时再向中转抓取。</p>
        <dl class="processing-metrics">
          <div><dt>分析服务</dt><dd>{{ status.preview_frames.analyzer.toLocaleString() }}</dd></div>
          <div><dt>go2rtc 抓帧</dt><dd>{{ status.preview_frames.relay.toLocaleString() }}</dd></div>
          <div><dt>演示帧</dt><dd>{{ status.preview_frames.mock.toLocaleString() }}</dd></div>
          <div><dt>无可用帧</dt><dd>{{ status.preview_frames.unavailable.toLocaleString() }}</dd></div>
        </dl>
      </section>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { api, type RecordingProcessingSettings, type RecordingProcessingStatus } from '../api/client'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const status = ref<RecordingProcessingStatus | null>(null)
const seconds = ref<number | string>(60)
const mode = ref<RecordingProcessingSettings['video_mode']>('original')
const busy = ref(false)
const error = ref('')
const notice = ref('')
const dirty = computed(() => !!status.value && (seconds.value !== status.value.settings.segment_seconds || mode.value !== status.value.settings.video_mode))
const valid = computed(() => typeof seconds.value === 'number' && Number.isInteger(seconds.value) && seconds.value >= 5 && seconds.value <= 120)
const workerModes: Record<string, string> = { starting: '启动中', probing: '探测轨道', retrying: '正在重连', ffmpeg: 'FFmpeg 录制', go2rtc_mp4: 'go2rtc 录制', synthetic: '演示画面' }
const videoLabels: Record<string, string> = { 'copy-h264': 'H.264 原码', 'copy-hevc': 'H.265 原码', 'copy-mp4': '原码封装', copy: '原码封装', libx264: 'H.264 软件编码', h264_videotoolbox: 'H.264 硬件编码', jpeg: 'JPEG' }
const audioLabels: Record<string, string> = { 'copy-aac': 'AAC 原码', 'aac-if-present': '有音轨时输出 AAC', relay: '由中转封装' }
const dateFormat = new Intl.DateTimeFormat('zh-CN', { dateStyle: 'short', timeStyle: 'medium', timeZone: 'Asia/Shanghai' })

function cameraName(id: string) {
  return store.streams.find(camera => camera.id === id)?.name || id
}

function applyStatus(next: RecordingProcessingStatus, updateForm: boolean) {
  status.value = next
  if (updateForm) {
    seconds.value = next.settings.segment_seconds
    mode.value = next.settings.video_mode
  }
}

async function load() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    applyStatus(await api.getRecordingProcessing(), !dirty.value)
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '读取媒体处理状态失败'
  } finally {
    busy.value = false
  }
}

async function save() {
  if (busy.value || !dirty.value || !valid.value || typeof seconds.value !== 'number') return
  busy.value = true
  error.value = ''
  notice.value = ''
  try {
    applyStatus(await api.saveRecordingProcessing({ segment_seconds: seconds.value, video_mode: mode.value }), true)
    notice.value = '已保存，新分段使用当前设置。'
  } catch (cause) {
    error.value = cause instanceof Error ? cause.message : '保存录像设置失败'
  } finally {
    busy.value = false
  }
}

onMounted(() => { void load() })
</script>

<style scoped>
.processing-page { display: grid; gap: 16px; min-width: 0; }
.processing-panel { padding: 20px; min-width: 0; }
.top-bar { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.processing-title { margin: 0; }
.processing-panel h3 { font-size: 17px; margin: 0; }
p { font-size: 13px; line-height: 1.6; }
.muted { color: var(--muted); }
.processing-controls, .processing-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 12px 20px; margin-top: 14px; }
.processing-controls label { display: grid; gap: 6px; font-size: 13px; }
.processing-controls :is(select, input) { width: 100%; min-width: 0; }
.processing-metrics div { padding: 8px 0; border-top: 1px solid var(--border); }
dt { color: var(--muted); font-size: 13px; }
dd { margin: 5px 0 0; font-weight: 600; }
.processing-table { overflow-x: auto; margin-top: 14px; }
table { border-collapse: collapse; width: 100%; min-width: 580px; font-size: 13px; }
th, td { text-align: left; padding: 10px 8px; border-bottom: 1px solid var(--border); }
.processing-error { color: var(--danger); }
.processing-notice { color: var(--accent); }
</style>
