<template>
  <section class="cal-history" aria-label="标定版本历史">
    <div class="history-heading">
      <div>
        <h3>标定版本历史</h3>
        <p class="muted">查看此摄像头保存过的区域版本。历史版本仅供查阅。</p>
      </div>
      <button class="btn mini-btn" type="button" :disabled="loading || !streamId" @click="load">
        {{ loading ? '加载中…' : '刷新历史' }}
      </button>
    </div>

    <p v-if="loading && !items.length" class="muted" role="status">正在加载标定历史…</p>
    <p v-else-if="error" class="history-error" role="alert">{{ error }}</p>
    <p v-else-if="!streamId" class="muted">请先选择摄像头。</p>
    <p v-else-if="!items.length" class="muted">该摄像头还没有保存过标定版本。</p>
    <div v-else class="history-list">
      <details v-for="item in items" :key="item.id || item.version" class="history-item">
        <summary>
          <strong>版本 v{{ item.version }}</strong>
          <span class="muted">{{ formatTime(item.created_at) }}</span>
          <span class="muted">预置位 #{{ item.preset_id }}</span>
          <span class="muted">{{ item.resolution_w }} × {{ item.resolution_h }}</span>
        </summary>
        <div class="history-content">
          <div v-if="item.snapshot_url" class="history-canvas" :style="{ aspectRatio: `${item.resolution_w || 16} / ${item.resolution_h || 9}` }">
            <img :src="item.snapshot_url" alt="该版本保存时的摄像头底图" />
            <svg viewBox="0 0 1 1" preserveAspectRatio="none" aria-label="历史标定区域">
              <template v-for="(zones, key) in item.polygons || {}" :key="key">
                <polygon
                  v-for="(zone, index) in zones"
                  :key="`${key}-${index}`"
                  :points="points(zone.points)"
                  :fill="zoneColor(String(key), 0.2)"
                  :stroke="zoneColor(String(key), 0.95)"
                  stroke-width="0.005"
                />
              </template>
            </svg>
          </div>
          <p v-else class="muted">此版本没有保存底图。</p>
          <ul class="zone-summary">
            <li v-for="(zones, key) in item.polygons || {}" :key="key" v-show="zones.length">
              {{ zoneLabel(String(key)) }}：{{ zones.map((zone) => zone.name || '未命名区域').join('、') }}
            </li>
          </ul>
        </div>
      </details>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onUnmounted, ref, watch } from 'vue'
import { api, type CalibrationVersion } from '../api/client'

const props = defineProps<{ streamId: string; refreshKey?: number }>()
const items = ref<CalibrationVersion[]>([])
const loading = ref(false)
const error = ref('')
let requestSequence = 0
let mounted = true
let controller: AbortController | null = null

async function load() {
  if (!mounted) return
  const streamId = props.streamId
  const sequence = ++requestSequence
  controller?.abort()
  controller = null
  error.value = ''
  items.value = []
  if (!streamId) {
    loading.value = false
    return
  }
  loading.value = true
  controller = new AbortController()
  try {
    const response = await api.getStreamCalibrations(streamId, controller.signal)
    if (!mounted || sequence !== requestSequence || streamId !== props.streamId) return
    items.value = [...(response.items || [])].sort((a, b) => b.version - a.version)
  } catch {
    if (mounted && sequence === requestSequence && streamId === props.streamId) error.value = '加载标定历史失败，请重试。'
  } finally {
    if (mounted && sequence === requestSequence) loading.value = false
  }
}

watch(() => [props.streamId, props.refreshKey], () => { void load() }, { immediate: true })
onUnmounted(() => { mounted = false; requestSequence++; controller?.abort() })

function formatTime(value: number) {
  return value ? new Date(value).toLocaleString('zh-CN') : '时间未知'
}

function points(value?: number[][]) {
  return (value || []).map((point) => `${point[0]},${point[1]}`).join(' ')
}

function zoneLabel(key: string) {
  const defaults: Record<string, string> = { rest_zones: '休息区', danger_zones: '危险区', cat_zones: '宠物禁区', bathroom_zones: '卫生间', bedroom_zones: '卧室', entry_zones: '大门' }
  try {
    if (typeof window !== 'undefined') {
      const saved = JSON.parse(window.localStorage?.getItem('ding-butler.calibration.zone-types') || '[]')
      const configured = Array.isArray(saved) ? saved.find((item: any) => item?.key === key && typeof item.label === 'string') : null
      if (configured?.label.trim()) return configured.label.trim()
    }
  } catch { /* Use the built-in label when browser storage is unavailable. */ }
  return defaults[key] || key
}

function zoneColor(key: string, alpha: number) {
  const color = ({ danger_zones: '239, 68, 68', cat_zones: '245, 158, 11', bathroom_zones: '168, 85, 247', bedroom_zones: '56, 189, 248', entry_zones: '236, 72, 153' } as Record<string, string>)[key] || '34, 197, 94'
  return `rgba(${color}, ${alpha})`
}
</script>

<style scoped>
.cal-history { margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--border); }
.history-heading { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
.history-heading h3 { margin: 0 0 4px; }
.history-heading p { margin: 0 0 12px; }
.history-list { display: grid; gap: 8px; }
.history-item { border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px; background: var(--panel-alt); }
.history-item summary { display: flex; align-items: center; flex-wrap: wrap; gap: 10px; cursor: pointer; }
.history-item summary::before { content: '▸'; }
.history-item[open] summary::before { content: '▾'; }
.history-content { padding-top: 12px; }
.history-canvas { position: relative; max-width: 720px; background: #020617; border: 1px solid var(--border); border-radius: 8px; overflow: hidden; }
.history-canvas img { display: block; width: 100%; height: 100%; object-fit: contain; }
.history-canvas svg { position: absolute; inset: 0; width: 100%; height: 100%; }
.zone-summary { margin: 10px 0 0; padding-left: 20px; }
.history-error { color: var(--danger, #ef4444); }
</style>
