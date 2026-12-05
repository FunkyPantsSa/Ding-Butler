<template>
  <div class="media-preview">
    <div ref="stage" class="media-stage">
      <div class="media-canvas" :style="canvasStyle">
        <video
          v-if="isClip && !imageFallback"
          ref="video"
          :src="src"
          controls
          autoplay
          muted
          playsinline
          preload="auto"
          :controlslist="detectionStreamId ? 'nofullscreen' : undefined"
          @loadedmetadata="onLoadedMetadata"
          @resize="updateVideoDimensions"
          @ended="$emit('ended')"
          @timeupdate="onTimeUpdate"
          @seeking="onTimeUpdate"
          @error="onVideoError"
          @play="autoplayBlocked = false"
        />
        <img v-else :src="src" alt="media preview" @load="onImageLoad" @error="mediaError = true" />
        <DetectionOverlay
          v-if="detectionStreamId && startWallMs !== undefined && !imageFallback"
          v-show="mediaReady && !mediaError"
          :stream-id="detectionStreamId"
          :wall-time-ms="detectionWallTime"
        />
        <slot />
      </div>
    </div>
    <video v-if="nextSrc && isClip && !imageFallback" :src="nextSrc" preload="auto" muted class="preload-video" aria-hidden="true" />
    <div v-if="mediaError" class="muted">无法播放此媒体，请检查录像是否仍在保留期内或浏览器是否支持该视频编码。</div>
    <button v-else-if="autoplayBlocked" class="btn resume-btn" @click="play">点击继续播放</button>
    <div v-else-if="isClip && imageFallback" class="muted">此事件仅有快照记录。</div>
    <button v-if="detectionStreamId && fullscreenSupported" class="btn fullscreen-btn" @click="toggleFullscreen">全屏 / 退出全屏</button>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import DetectionOverlay from './DetectionOverlay.vue'

const props = withDefaults(defineProps<{
  src: string
  isClip?: boolean
  mimeType?: string
  startAt?: number
  playRequest?: number
  nextSrc?: string
  detectionStreamId?: string
  startWallMs?: number
  endWallMs?: number
}>(), { startAt: 0, playRequest: 0 })
const emit = defineEmits<{ ended: []; timeupdate: [seconds: number]; error: [] }>()
const video = ref<HTMLVideoElement | null>(null)
const stage = ref<HTMLDivElement | null>(null)
const mediaDimensions = ref<{ width: number; height: number } | null>(null)
const mediaReady = ref(false)
const elapsedSeconds = ref(props.startAt)
const fullscreenSupported = typeof document !== 'undefined' && Boolean(document.fullscreenEnabled)
const canvasStyle = computed(() => mediaDimensions.value ? {
  maxWidth: `calc(var(--preview-media-height) * ${mediaDimensions.value.width / mediaDimensions.value.height})`,
} : {})
const detectionWallTime = computed(() => {
  const wallTime = (props.startWallMs || 0) + elapsedSeconds.value * 1000
  return props.endWallMs !== undefined ? Math.min(wallTime, props.endWallMs) : wallTime
})
const imageFallback = ref(false)
const mediaError = ref(false)
const autoplayBlocked = ref(false)
let sourceSequence = 0

async function play() {
  const player = video.value
  if (!player) return
  const sequence = sourceSequence
  try {
    await player.play()
    if (sequence === sourceSequence) autoplayBlocked.value = false
  } catch (error: any) {
    if (sequence === sourceSequence && error?.name !== 'AbortError') autoplayBlocked.value = true
  }
}

function seek() {
  const player = video.value
  if (!player || player.readyState < 1) return
  // Historical recordings can be shorter than their wall-clock index.
  const end = Number.isFinite(player.duration) ? Math.max(0, player.duration - 0.05) : props.startAt
  player.currentTime = Math.min(Math.max(0, props.startAt), end)
}

function onLoadedMetadata() {
  updateVideoDimensions()
  mediaReady.value = true
  seek()
  onTimeUpdate()
  void play()
}

function onTimeUpdate() {
  if (video.value) {
    elapsedSeconds.value = video.value.currentTime
    emit('timeupdate', elapsedSeconds.value)
  }
}

function updateVideoDimensions() {
  const player = video.value
  if (player?.videoWidth && player.videoHeight) mediaDimensions.value = { width: player.videoWidth, height: player.videoHeight }
}

function onImageLoad(event: Event) {
  const image = event.target as HTMLImageElement
  if (image.naturalWidth && image.naturalHeight) mediaDimensions.value = { width: image.naturalWidth, height: image.naturalHeight }
  mediaReady.value = true
}

async function toggleFullscreen() {
  if (document.fullscreenElement === stage.value) await document.exitFullscreen()
  else await stage.value?.requestFullscreen()
}

function onVideoError() {
  mediaError.value = true
  emit('error')
}

watch(() => [props.src, props.isClip, props.mimeType], async () => {
  const sequence = ++sourceSequence
  imageFallback.value = Boolean(props.mimeType?.startsWith('image/'))
  mediaReady.value = false
  mediaDimensions.value = null
  elapsedSeconds.value = props.startAt
  mediaError.value = false
  autoplayBlocked.value = false
  await nextTick()
  if (sequence !== sourceSequence || !props.isClip || imageFallback.value) return
  // Keep one video element so the browser retains playback permission, volume,
  // and speed when moving to the next recording.
  video.value?.load()
}, { immediate: true, flush: 'post' })

watch(() => [props.startAt, props.playRequest], async () => {
  elapsedSeconds.value = props.startAt
  await nextTick()
  seek()
  onTimeUpdate()
  await play()
}, { flush: 'post' })

defineExpose({ play })
</script>

<style scoped>
.media-preview { position: relative; min-width: 0; }
.media-stage { --preview-media-height: 65vh; display: flex; align-items: center; justify-content: center; background: #020617; }
.media-stage:fullscreen { --preview-media-height: 100vh; width: 100%; height: 100%; }
.media-canvas { position: relative; width: 100%; min-width: 0; }
video, img { display: block; width: 100%; max-height: var(--preview-media-height, 65vh); object-fit: contain; border-radius: 8px; }
.preload-video { display: none; }
.fullscreen-btn { margin-top: 8px; font-size: 12px; }
.resume-btn { margin-top: 8px; }
.muted { color: var(--muted); font-size: 12px; margin-top: 8px; }
</style>
