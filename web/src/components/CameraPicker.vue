<template>
  <div class="camera-picker">
    <div v-if="showShortcuts" class="camera-shortcuts" role="group" :aria-label="label">
      <button v-for="camera in cameras" :key="camera.id" type="button" class="btn camera-choice"
        :aria-pressed="selectedId === camera.id" :title="camera.name" @click="choose(camera.id)">
        <span>{{ camera.name }}</span>
      </button>
    </div>
    <template v-else-if="useDialog">
      <button type="button" class="btn camera-trigger" aria-haspopup="dialog" :aria-controls="dialogId"
        :aria-expanded="open" @click="showPicker">
        <span class="current-name" :title="currentName">{{ currentName }}</span>
        <span v-if="selectedCamera" class="muted">切换</span>
        <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.5"
          stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="m4 6 4 4 4-4" /></svg>
      </button>
      <dialog :id="dialogId" ref="dialog" class="camera-dialog" :aria-labelledby="headingId"
        @click.self="closePicker" @close="resetPicker">
        <div class="dialog-content">
          <header class="dialog-heading">
            <h2 :id="headingId">{{ label }}</h2>
            <button type="button" class="btn" autofocus @click="closePicker">关闭</button>
          </header>
          <input v-model="query" type="search" class="camera-search" aria-label="搜索摄像头"
            placeholder="输入名称或设备 ID" @keydown.enter="chooseOnlyResult" />
          <div v-if="open" class="camera-list">
            <p v-if="!matches.length" class="muted" role="status">没有匹配的摄像头</p>
            <button v-for="camera in matches" :key="camera.id" type="button" class="btn camera-result"
              :aria-pressed="selectedId === camera.id" @click="choose(camera.id)">
              <span class="result-label"><strong>{{ camera.name }}</strong><small>{{ camera.id }}</small></span>
              <span v-if="selectedId === camera.id" class="selection-mark" aria-hidden="true">✓</span>
            </button>
          </div>
        </div>
      </dialog>
    </template>
    <span v-else class="muted">暂无摄像头</span>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, useId, watch } from 'vue'

const props = defineProps<{
  cameras: readonly { id: string; name: string }[]
  selectedId: string | undefined
  label: string
}>()
const emit = defineEmits<{ select: [id: string] }>()
const dialogId = useId()
const headingId = `${dialogId}-heading`
const dialog = ref<HTMLDialogElement | null>(null)
const open = ref(false)
const query = ref('')
const selectedCamera = computed(() => props.cameras.find(camera => camera.id === props.selectedId))
const currentName = computed(() => {
  const camera = selectedCamera.value
  if (!camera) return '选择摄像头'
  return props.cameras.some(item => item.id !== camera.id && item.name === camera.name)
    ? `${camera.name} · ${camera.id}` : camera.name
})
const showShortcuts = computed(() => {
  const cameras = props.cameras
  if (cameras.length === 1) return true
  if (cameras.length === 0 || cameras.length > 3) return false
  const names = cameras.map(camera => camera.name.trim().toLowerCase())
  return names.every(name => name.length <= (cameras.length === 3 ? 5 : 7)) && new Set(names).size === names.length
})
const useDialog = computed(() => props.cameras.length > 0 && !showShortcuts.value)
watch(useDialog, visible => { if (!visible) resetPicker() })
const matches = computed(() => {
  const search = query.value.trim().toLowerCase()
  return props.cameras.filter(camera => camera.name.toLowerCase().includes(search) || camera.id.toLowerCase().includes(search))
})

function showPicker() {
  if (!dialog.value || open.value) return
  dialog.value.showModal()
  open.value = true
}

function closePicker() {
  dialog.value?.close()
}

function resetPicker() {
  open.value = false
  query.value = ''
}

function choose(id: string) {
  if (id !== props.selectedId) emit('select', id)
  if (open.value) closePicker()
}

function chooseOnlyResult(event: KeyboardEvent) {
  if (event.isComposing) return
  event.preventDefault()
  if (matches.value.length === 1) choose(matches.value[0].id)
}
</script>

<style scoped>
.camera-picker { min-width: 0; max-width: 100%; }
.camera-shortcuts { display: flex; gap: 6px; }
.camera-choice, .camera-trigger, .camera-result { min-width: 0; background: var(--panel-alt); }
.camera-choice, .camera-trigger { border-radius: 999px; }
.camera-choice { flex: 0 1 auto; padding-inline: clamp(6px, 1.5vw, 14px); }
.camera-choice > span, .current-name { display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.camera-choice[aria-pressed="true"], .camera-result[aria-pressed="true"] {
  color: var(--accent); border-color: transparent; background: var(--selected); font-weight: 700;
}
.camera-trigger { display: flex; align-items: center; gap: 8px; width: 100%; max-width: 280px; text-align: left; }
.camera-trigger .muted { margin-inline-start: auto; }
.camera-trigger :is(.muted, svg) { flex: none; }
.camera-dialog {
  width: min(calc(100% - 24px), 420px); max-width: none; max-height: none; padding: 0; overflow: hidden;
  color: var(--text); background: var(--panel); border: 1px solid var(--border); border-radius: var(--radius-card);
  box-shadow: var(--shadow-popover);
}
.camera-dialog::backdrop { background: var(--modal-overlay); }
.dialog-content {
  display: flex; flex-direction: column; gap: 12px; padding: 16px;
  max-height: min(520px, calc(100dvh - 24px));
}
.dialog-heading { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
.dialog-heading h2 { margin: 0; font-size: 17px; }
.camera-search {
  flex: none; width: 100%; padding: 8px 12px; min-height: 42px; border-radius: var(--radius-control);
  border: 1px solid var(--border); background: var(--bg); font-size: 16px;
}
.camera-list { display: flex; flex-direction: column; gap: 6px; min-height: 0; overflow-y: auto; overscroll-behavior: contain; padding: 4px; }
.camera-result { display: flex; align-items: center; justify-content: space-between; gap: 10px; padding: 8px 12px; text-align: left; line-height: 1.35; }
.result-label { display: grid; gap: 3px; min-width: 0; overflow-wrap: anywhere; }
.result-label small { color: var(--muted); }
.selection-mark { flex: none; }
@media (max-width: 640px) {
  .camera-dialog { width: 100%; margin: auto 0 0; border-radius: var(--radius-card) var(--radius-card) 0 0; }
  .dialog-content { padding-bottom: max(16px, env(safe-area-inset-bottom)); max-height: min(520px, 80dvh); }
}
</style>
