<template>
  <label class="time-range-preset">
    <span>{{ label }}</span>
    <select class="select" :aria-label="label" :disabled="disabled"
      :value="selectedMinutes ?? (defaultLabel && !placeholder ? 'default' : '')" @change="applyRange">
      <option v-if="!defaultLabel || placeholder" value="" disabled>{{ placeholder ?? '选择快捷范围' }}</option>
      <option v-if="defaultLabel" value="default">{{ defaultLabel }}</option>
      <option v-for="[minutes, name] in ranges" :key="minutes" :value="minutes">
        {{ name }}{{ minutes === defaultMinutes ? '（默认）' : '' }}
      </option>
    </select>
  </label>
</template>

<script setup lang="ts">
import { recentTimeRange } from '../utils/format'

withDefaults(defineProps<{
  label: string
  disabled?: boolean
  selectedMinutes: number | null
  defaultMinutes?: number
  defaultLabel?: string
  placeholder?: string
}>(), { disabled: false })
const emit = defineEmits<{
  'select-range': [range: { from: string; to: string; minutes: number }]
  'reset-range': []
}>()

const ranges = [
  [15, '最近 15 分钟'], [30, '最近 30 分钟'], [60, '最近 1 小时'],
  [120, '最近 2 小时'], [240, '最近 4 小时'],
] as const

function applyRange(event: Event) {
  const select = event.currentTarget as HTMLSelectElement
  if (select.value === 'default') {
    emit('reset-range')
    return
  }
  const minutes = Number(select.value)
  if (!Number.isFinite(minutes) || minutes <= 0) return
  emit('select-range', { ...recentTimeRange(minutes), minutes })
}
</script>

<style scoped>
.time-range-preset { display: flex; flex-direction: column; gap: 6px; min-width: 0; font-size: 12px; color: var(--muted); }
.select { width: 100%; min-height: 40px; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
</style>
