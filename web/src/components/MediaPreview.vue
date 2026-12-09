<template>
  <div ref="stage" class="media-preview">
    <div class="media-stage">
      <div class="media-canvas" :style="canvasStyle">
        <template v-if="isClip && !imageFallback">
          <video
            v-for="(slot, index) in videoSlots"
            :key="slot.key"
            :ref="el => setVideo(index, el as HTMLVideoElement | null)"
            :src="slot.src || undefined"
            :class="['buffered-video', { 'is-visible': index === visibleSlot }]"
            :controls="!seamless && index === activeSlot"
            :aria-hidden="index !== visibleSlot"
            :tabindex="index === visibleSlot ? undefined : -1"
            muted
            playsinline
            preload="auto"
            :controlslist="nextSrc || detectionStreamId ? 'nofullscreen' : undefined"
            @loadedmetadata="onLoadedMetadata"
            @loadeddata="onFrameReady"
            @canplay="onFrameReady"
            @playing="onPlaying"
            @pause="onPause"
            @volumechange="onVolumeChange"
            @ratechange="onRateChange"
            @seeked="onFrameReady"
            @resize="updateVideoDimensions"
            @ended="onEnded"
            @timeupdate="onTimeUpdate"
            @seeking="onSeeking"
            @error="onVideoError"
          />
        </template>
        <img v-else :src="src" alt="媒体预览" @load="onImageLoad" @error="mediaError = true" />
        <DetectionOverlay
          v-if="detectionStreamId && startWallMs !== undefined && !imageFallback"
          v-show="mediaReady && !mediaError"
          :stream-id="detectionStreamId"
          :wall-time-ms="detectionWallTime"
        />
        <slot />
      </div>
    </div>
    <div v-if="seamless && isClip && !imageFallback" class="player-controls" aria-label="录像播放控制">
      <button class="btn" :disabled="mediaError" :aria-label="paused ? '播放录像' : '暂停录像'" @click="togglePlayback">{{ paused ? '播放' : '暂停' }}</button>
      <button class="btn" :aria-label="muted ? '开启声音' : '静音'" @click="toggleMute">{{ muted ? '开启声音' : '静音' }}</button>
      <label>倍速
        <select class="speed-select" :value="playbackRate" aria-label="播放倍速" @change="setPlaybackRate">
          <option v-for="rate in [0.5, 1, 1.5, 2]" :key="rate" :value="rate">{{ rate }}×</option>
        </select>
      </label>
      <button v-if="detectionStreamId && fullscreenSupported" class="btn fullscreen-btn" aria-label="全屏或退出全屏" @click="toggleFullscreen">全屏切换</button>
      <span v-if="!mediaReady && !mediaError" class="muted" role="status">正在加载录像…</span>
    </div>
    <div v-if="mediaError" class="muted">{{ isClip && !imageFallback ? '录像无法播放，请检查保留期限或视频编码。' : '快照加载失败，请刷新重试。' }}</div>
    <button v-else-if="autoplayBlocked" class="btn resume-btn" @click="play">点击继续播放</button>
    <div v-else-if="isClip && imageFallback" class="muted">此事件仅有快照记录。</div>
    <button v-if="detectionStreamId && fullscreenSupported && !(seamless && isClip && !imageFallback)" class="btn fullscreen-btn" @click="toggleFullscreen">全屏 / 退出全屏</button>
    <div v-if="fullscreenUnavailable" class="muted" role="status">浏览器暂未允许全屏，可在独立浏览器窗口中打开回放。</div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import DetectionOverlay from './DetectionOverlay.vue'

const props = withDefaults(defineProps<{
  src: string
  isClip?: boolean
  mimeType?: string
  startAt?: number
  playRequest?: number
  autoStart?: boolean
  seamless?: boolean
  nextSrc?: string
  detectionStreamId?: string
  startWallMs?: number
  endWallMs?: number
}>(), { startAt: 0, playRequest: 0, autoStart: true })
const emit = defineEmits<{ ended: []; timeupdate: [seconds: number]; error: []; dimensionschange: [dimensions: { width: number; height: number }] }>()
const video = ref<HTMLVideoElement | null>(null)
const videoSlots = ref([{ key: 0, src: '' }, { key: 1, src: '' }])
const activeSlot = ref(0)
const visibleSlot = ref(0)
const players: (HTMLVideoElement | null)[] = [null, null]
const stage = ref<HTMLDivElement | null>(null)
const mediaDimensions = ref<{ width: number; height: number } | null>(null)
const mediaReady = ref(false)
const elapsedSeconds = ref(props.startAt)
const fullscreenSupported = typeof document !== 'undefined' && Boolean(document.fullscreenEnabled)
const fullscreenUnavailable = ref(false)
const canvasStyle = computed(() => ({
  aspectRatio: mediaDimensions.value ? `${mediaDimensions.value.width} / ${mediaDimensions.value.height}` : '16 / 9',
  ...(mediaDimensions.value ? { maxWidth: `calc(var(--preview-media-height) * ${mediaDimensions.value.width / mediaDimensions.value.height})` } : {}),
}))
watch(mediaDimensions, dimensions => { if (dimensions) emit('dimensionschange', dimensions) })
const detectionWallTime = computed(() => {
  const wallTime = (props.startWallMs || 0) + elapsedSeconds.value * 1000
  return props.endWallMs !== undefined ? Math.min(wallTime, props.endWallMs) : wallTime
})
const imageFallback = ref(false)
const mediaError = ref(false)
const autoplayBlocked = ref(false)
const paused = ref(true)
const muted = ref(true)
const playbackRate = ref(1)
let sourceSequence = 0
let resumeOnReady = props.autoStart
let slotKey = 2
let cancelFrame: (() => void) | undefined

function setVideo(index: number, player: HTMLVideoElement | null) {
  players[index] = player
  if (index === activeSlot.value) video.value = player
}

function isCurrent(event?: Event) {
  return Boolean(video.value && (!event || event.currentTarget === video.value)
    && videoSlots.value[activeSlot.value].src === props.src)
}

function release(player: HTMLVideoElement | null) {
  if (!player) return
  player.pause()
  player.removeAttribute('src')
  player.load()
}

function setSource(index: number, src: string, retry = false) {
  if (!retry && videoSlots.value[index].src === src) return
  // A new key also keeps late events from a discarded request out of the player.
  const old = players[index]
  players[index] = null
  if (video.value === old) video.value = null
  videoSlots.value[index] = { key: slotKey++, src }
  release(old)
}

async function preloadNext() {
  const sequence = sourceSequence
  // Wait for the visible class to move before recycling the preceding frame.
  await nextTick()
  if (sequence !== sourceSequence || !props.isClip || imageFallback.value
    || !mediaReady.value || activeSlot.value !== visibleSlot.value) return
  setSource(1 - visibleSlot.value, props.nextSrc && props.nextSrc !== props.src ? props.nextSrc : '')
}

function stopFrameWait() {
  cancelFrame?.()
  cancelFrame = undefined
}

function onFrameReady(event?: Event, useAnimationFrame = false) {
  if (!isCurrent(event) || mediaReady.value || mediaError.value || cancelFrame) return
  const player = video.value!
  if (player.readyState < 2 || player.seeking) return
  const sequence = sourceSequence
  const reveal = () => {
    cancelFrame = undefined
    if (sequence !== sourceSequence || player !== video.value || player.seeking
      || player.readyState < 2 || mediaError.value) return
    visibleSlot.value = activeSlot.value
    mediaReady.value = true
    updateVideoDimensions()
    onTimeUpdate()
    void preloadNext()
  }
  // Metadata alone does not mean a frame has reached the compositor. Keep the
  // preceding video visible until the incoming video actually submits a frame.
  if (player.requestVideoFrameCallback && !useAnimationFrame && (resumeOnReady || !player.paused)) {
    const id = player.requestVideoFrameCallback(reveal)
    cancelFrame = () => player.cancelVideoFrameCallback(id)
  } else {
    let id = requestAnimationFrame(() => { id = requestAnimationFrame(reveal) })
    cancelFrame = () => cancelAnimationFrame(id)
  }
}

async function play() {
  const player = video.value
  if (!player) return
  const sequence = sourceSequence
  try {
    await player.play()
    if (sequence === sourceSequence) {
      autoplayBlocked.value = false
      paused.value = false
    }
  } catch (error: any) {
    if (sequence === sourceSequence && error?.name !== 'AbortError') {
      autoplayBlocked.value = true
      paused.value = true
      // A paused video may already have decoded its only frame, so it will not
      // issue another video-frame callback until the user resumes playback.
      stopFrameWait()
      onFrameReady(undefined, true)
    }
  }
}

function togglePlayback() {
  if (!video.value) return
  if (video.value.paused || video.value.ended) void play()
  else pause()
}

function pause() {
  video.value?.pause()
  paused.value = true
}

function toggleMute() {
  if (!video.value) return
  muted.value = !video.value.muted
  video.value.muted = muted.value
}

function setPlaybackRate(event: Event) {
  const rate = Number((event.target as HTMLSelectElement).value)
  if (![0.5, 1, 1.5, 2].includes(rate) || !video.value) return
  playbackRate.value = rate
  video.value.playbackRate = rate
}

function onPause(event: Event) {
  if (isCurrent(event)) paused.value = true
}

function onVolumeChange(event: Event) {
  if (isCurrent(event)) muted.value = video.value!.muted
}

function onRateChange(event: Event) {
  if (isCurrent(event)) playbackRate.value = video.value!.playbackRate
}

function seek() {
  const player = video.value
  if (!player || player.readyState < 1) return
  // Historical recordings can be shorter than their wall-clock index.
  const end = Number.isFinite(player.duration) ? Math.max(0, player.duration - 0.05) : props.startAt
  const target = Math.min(Math.max(0, props.startAt), end)
  if (Math.abs(player.currentTime - target) > 0.001) player.currentTime = target
}

function onLoadedMetadata(event?: Event) {
  if (!isCurrent(event)) return
  if (!mediaDimensions.value) updateVideoDimensions()
  seek()
  onTimeUpdate()
  onFrameReady()
  if (resumeOnReady) void play()
}

function onTimeUpdate(event?: Event) {
  if (isCurrent(event)) {
    elapsedSeconds.value = video.value!.currentTime
    emit('timeupdate', elapsedSeconds.value)
  }
}

function updateVideoDimensions(event?: Event) {
  if (!isCurrent(event) || (mediaDimensions.value && !mediaReady.value)) return
  const player = video.value
  if (player?.videoWidth && player.videoHeight) mediaDimensions.value = { width: player.videoWidth, height: player.videoHeight }
}

function onPlaying(event: Event) {
  if (!isCurrent(event)) return
  autoplayBlocked.value = false
  paused.value = false
  onFrameReady(event)
}

function onSeeking(event: Event) {
  if (!isCurrent(event)) return
  stopFrameWait()
  mediaReady.value = false
  onTimeUpdate(event)
}

function onEnded(event: Event) {
  if (isCurrent(event) && mediaReady.value) {
    paused.value = true
    emit('ended')
  }
}

function onImageLoad(event: Event) {
  const image = event.target as HTMLImageElement
  if (image.naturalWidth && image.naturalHeight) mediaDimensions.value = { width: image.naturalWidth, height: image.naturalHeight }
  mediaReady.value = true
}

async function toggleFullscreen() {
  fullscreenUnavailable.value = false
  try {
    if (document.fullscreenElement === stage.value) await document.exitFullscreen()
    else await stage.value?.requestFullscreen()
  } catch { fullscreenUnavailable.value = true }
}

function onVideoError(event?: Event) {
  if (!isCurrent(event)) return
  stopFrameWait()
  mediaError.value = true
  emit('error')
}

watch(() => [props.src, props.isClip, props.mimeType, props.startAt, props.playRequest], async () => {
  const sequence = ++sourceSequence
  stopFrameWait()
  const previous = video.value
  // A manual start continues across segments even when initial autoplay is off.
  resumeOnReady = props.autoStart || Boolean(props.seamless && previous && (!previous.paused || previous.ended))
  previous?.pause()
  paused.value = !resumeOnReady
  imageFallback.value = Boolean(props.mimeType?.startsWith('image/'))
  mediaReady.value = false
  elapsedSeconds.value = props.startAt
  mediaError.value = false
  autoplayBlocked.value = false
  if (!props.isClip || imageFallback.value) {
    setSource(0, '')
    setSource(1, '')
    video.value = null
    mediaDimensions.value = null
    return
  }
  const cached = videoSlots.value.findIndex(slot => slot.src === props.src)
  activeSlot.value = cached >= 0 ? cached : (videoSlots.value[visibleSlot.value].src ? 1 - visibleSlot.value : visibleSlot.value)
  const target = activeSlot.value
  setSource(target, props.src, Boolean(players[target]?.error))
  video.value = players[target]
  await nextTick()
  if (sequence !== sourceSequence) return
  const player = video.value
  if (!player) return
  if (previous && previous !== player) {
    player.muted = previous.muted
    player.volume = previous.volume
    player.playbackRate = previous.playbackRate
  }
  muted.value = player.muted
  playbackRate.value = player.playbackRate
  // Promoting a preloaded element must not call load(): that clears its decoded
  // first frame and buffer, recreating the black flash at every segment boundary.
  if (player.readyState >= 1) onLoadedMetadata()
  else if (resumeOnReady) void play()
}, { immediate: true, flush: 'post' })

watch(() => props.nextSrc, () => { void preloadNext() }, { flush: 'post' })

watch(() => props.autoStart, enabled => {
  resumeOnReady = enabled
  if (enabled) void play()
  else {
    video.value?.pause()
    paused.value = true
    stopFrameWait()
    onFrameReady(undefined, true)
  }
})

onBeforeUnmount(() => {
  sourceSequence++
  stopFrameWait()
  players.forEach(release)
})

defineExpose({ play, pause, isPlaying: () => !paused.value })
</script>

<style scoped>
.media-preview { position: relative; min-width: 0; }
.media-stage { --preview-media-height: 65vh; display: flex; align-items: center; justify-content: center; background: var(--media-background); }
.media-preview:fullscreen { display: flex; flex-direction: column; justify-content: center; align-items: center; width: 100%; height: 100%; background: var(--media-background); padding: 12px; box-sizing: border-box; }
.media-preview:fullscreen .media-stage { --preview-media-height: calc(100vh - 100px); width: 100%; min-height: 0; }
.media-canvas { position: relative; width: 100%; min-width: 0; }
video, img { display: block; width: 100%; max-height: var(--preview-media-height, 65vh); object-fit: contain; border-radius: 8px; }
.buffered-video { position: absolute; inset: 0; height: 100%; background: var(--media-background); pointer-events: none; z-index: 0; }
.buffered-video.is-visible { position: relative; height: auto; pointer-events: auto; z-index: 1; }
.fullscreen-btn { margin-top: 8px; font-size: 12px; }
.resume-btn { margin-top: 8px; }
.player-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; margin-top: 10px; font-size: 13px; }
.player-controls label { display: flex; align-items: center; gap: 6px; }
.player-controls .fullscreen-btn { margin: 0 0 0 auto; }
@media (max-width: 640px) {
  .player-controls { gap: 6px; font-size: 12px; }
  .player-controls .btn { padding: 6px 8px; font-size: 12px; }
}
.player-controls .muted { margin-top: 0; }
.speed-select { color: inherit; background: var(--bg); border: 1px solid var(--border); border-radius: 6px; padding: 5px 8px; }
.muted { color: var(--muted); font-size: 12px; margin-top: 8px; }
</style>
