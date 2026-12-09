<template>
  <div v-if="reference && !expired && !broken" class="patrol-photo" :class="{ editable }"
    @pointerdown="start" @pointermove="move" @pointerup="end" @pointercancel="cancel">
    <img :src="patrolAPI.image(reference)" :alt="description" draggable="false" @error="broken = true"
      @load="ready = true" />
    <span v-for="(box, i) in boxes" :key="i" class="change-box" :style="geometry(box)" aria-hidden="true" />
    <span v-if="preview || region" class="region-box" :style="geometry((preview || region)!)" aria-hidden="true" />
    <button v-if="zoomLabel && !editable && ready" class="photo-open" type="button" aria-haspopup="dialog"
      :aria-label="`${zoomLabel} · ${description}`" @click="emit('open')">{{ zoomLabel }}</button>
  </div>
  <div v-else class="photo-placeholder">{{ expired ? '图片已过期' : broken ? '图片暂不可用' : '暂无图片' }}</div>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { patrolAPI, type PatrolBox } from '../api/patrol'

const props = defineProps<{
  reference?: string
  expired?: boolean
  description: string
  boxes?: PatrolBox[]
  region?: PatrolBox
  editable?: boolean
  zoomLabel?: string
}>()
const emit = defineEmits<{ region: [box: PatrolBox]; open: [] }>()
const broken = ref(false)
const ready = ref(false)
const preview = ref<PatrolBox>()
let origin: {x: number; y: number; pointer: number} | undefined

watch(() => props.reference, () => {
  broken.value = false
  ready.value = false
  cancel()
})
const geometry = (box: PatrolBox) => ({
  left: `${box.x * 100}%`, top: `${box.y * 100}%`, width: `${box.w * 100}%`, height: `${box.h * 100}%`,
})
const clamp = (x: number) => Math.min(1, Math.max(0, x))
function point(event: PointerEvent) {
  const bounds = (event.currentTarget as HTMLElement).getBoundingClientRect()
  return { x: clamp((event.clientX - bounds.left) / bounds.width), y: clamp((event.clientY - bounds.top) / bounds.height) }
}
function start(event: PointerEvent) {
  if (!props.editable || !ready.value || event.button !== 0) return
  origin = { ...point(event), pointer: event.pointerId }
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}
function move(event: PointerEvent) {
  if (!origin || origin.pointer !== event.pointerId) return
  const next = point(event)
  preview.value = { x: Math.min(next.x, origin.x), y: Math.min(next.y, origin.y), w: Math.abs(next.x - origin.x), h: Math.abs(next.y - origin.y) }
}
function end(event: PointerEvent) {
  if (origin?.pointer !== event.pointerId) return
  move(event)
  const box = preview.value
  cancel()
  if (box && box.w >= .02 && box.h >= .02) emit('region', box)
}
function cancel() {
  origin = undefined
  preview.value = undefined
}
</script>

<style scoped>
.patrol-photo { position: relative; overflow: hidden; border-radius: 8px; background: var(--panel, var(--bg)); }
img { display: block; width: 100%; }
.editable { cursor: crosshair; touch-action: none; user-select: none; }
.change-box, .region-box { position: absolute; pointer-events: none; box-sizing: border-box; }
.change-box { border: 2px solid var(--warn); background: #ffb95725; }
.region-box { border: 2px solid var(--accent); background: #38bdf820; }
.photo-open { position: absolute; inset: 0; display: grid; align-items: end; justify-items: end; padding: 8px; background: transparent; border: 0; color: white; text-shadow: 0 1px 4px black; cursor: zoom-in; }
.photo-open:focus-visible { outline: 2px solid var(--accent); outline-offset: -3px; }
.photo-placeholder { min-height: 90px; display: grid; place-items: center; opacity: .68; border: 1px dashed var(--border); border-radius: 8px; }
</style>
