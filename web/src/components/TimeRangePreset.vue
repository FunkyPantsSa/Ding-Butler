<template>
  <label class="time-range-preset">
    <span>{{ label }}</span>
    <select class="select" :aria-label="label" :disabled="disabled" @change="applyRange">
      <option value="">选择快捷范围</option>
      <option value="15">最近 15 分钟</option>
      <option value="30">最近 30 分钟</option>
      <option value="60">最近 1 小时</option>
      <option value="120">最近 2 小时</option>
      <option value="240">最近 4 小时</option>
    </select>
  </label>
</template>

<script setup lang="ts">
withDefaults(defineProps<{ label: string; disabled?: boolean }>(), { disabled: false })
const emit = defineEmits<{
  'select-range': [range: { from: string; to: string }]
}>()

function toLocalInput(date: Date) {
  const p = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${p(date.getMonth() + 1)}-${p(date.getDate())}T${p(date.getHours())}:${p(date.getMinutes())}:${p(date.getSeconds())}`
}

function applyRange(event: Event) {
  const select = event.currentTarget as HTMLSelectElement
  const minutes = Number(select.value)
  select.value = ''
  if (!Number.isFinite(minutes) || minutes <= 0) return

  const end = new Date()
  end.setMilliseconds(0)
  const from = new Date(end.getTime() - minutes * 60 * 1000)
  emit('select-range', { from: toLocalInput(from), to: toLocalInput(end) })
}
</script>

<style scoped>
.time-range-preset { display: flex; flex-direction: column; gap: 6px; min-width: 0; font-size: 12px; color: var(--muted); }
.select { width: 100%; min-height: 40px; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
</style>
