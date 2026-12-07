<template>
  <section class="xiaomi-presets" aria-label="米家摄像头预置位">
    <div class="preset-toolbar">
      <h3>{{ ready?.provider === 'onvif' ? '设备预置位' : '常看位置' }}</h3>
      <button class="btn mini-btn" type="button" :disabled="busy || !camera.enabled" @click="refresh()">刷新列表</button>
    </div>

    <p v-if="!camera.enabled" class="muted">启用摄像头后可管理预置位。</p>
    <p v-else-if="readBusy && !ready" class="muted" role="status">正在读取设备预置位…</p>
    <p v-else-if="readError" class="muted" role="status">{{ readError }}</p>

    <template v-if="ready">
      <div v-if="ready.can_move" class="preset-actions" aria-label="云台控制">
        <button v-for="direction in directions" :key="direction.command" class="btn mini-btn"
          :disabled="busy" @click="apply(direction.command)">{{ direction.label }}</button>
      </div>

      <form v-if="!compact && ready.can_save" class="preset-form" @submit.prevent="apply('save', '', newName)">
        <label class="sr-only" :for="`preset-name-${camera.id}`">预置位名称</label>
        <input :id="`preset-name-${camera.id}`" v-model.trim="newName" class="input" maxlength="32"
          :disabled="busy" placeholder="预置位名称" required />
        <button class="btn btn-primary mini-btn" type="submit" :disabled="busy || !newName">保存当前位置</button>
      </form>
      <p v-if="!compact && ready.provider === 'xiaomi_miot' && !ready.can_save" class="muted">
        在米家 App 新增常看位置后，点击「刷新列表」。
      </p>

      <div v-if="compact" class="preset-actions">
        <button v-for="position in ready.presets" :key="position.token" class="btn mini-btn"
          :disabled="busy || !ready.can_goto" @click="apply('goto', position.token)">{{ position.name }}</button>
      </div>
      <ul v-else-if="ready.presets.length" class="preset-list">
        <li v-for="position in ready.presets" :key="position.token">
          <form v-if="editing === position.token" class="preset-form" @submit.prevent="apply('rename', position.token, editName)">
            <input v-model.trim="editName" aria-label="新的预置位名称" class="input" maxlength="32" :disabled="busy" required />
            <button class="btn btn-primary mini-btn" type="submit" :disabled="busy || !editName">保存名称</button>
            <button class="btn mini-btn" type="button" :disabled="busy" @click="editing = ''">取消</button>
          </form>
          <template v-else-if="removing === position.token">
            <span class="preset-name">从{{ ready.provider === 'xiaomi_miot' ? '米家' : '设备' }}删除「{{ position.name }}」？</span>
            <div class="preset-actions">
              <button class="btn btn-danger mini-btn" :disabled="busy" @click="apply('remove', position.token)">确认删除</button>
              <button class="btn mini-btn" :disabled="busy" @click="removing = ''">取消</button>
            </div>
          </template>
          <template v-else>
            <span class="preset-name">{{ position.name }}</span>
            <div class="preset-actions">
              <button v-if="ready.can_goto" class="btn mini-btn" :disabled="busy" @click="apply('goto', position.token)">转到</button>
              <button v-if="ready.can_rename" class="btn mini-btn" :disabled="busy" @click="edit(position)">重命名</button>
              <button v-if="ready.can_remove" class="btn mini-btn" :disabled="busy" @click="confirmRemove(position.token)">删除</button>
            </div>
          </template>
        </li>
      </ul>
      <p v-if="!ready.presets.length" class="muted">暂无已保存的预置位。</p>
    </template>

    <p v-if="actionNote" :class="actionError ? 'preset-error' : 'muted'" :role="actionError ? 'alert' : 'status'">{{ actionNote }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { StreamItem } from '../api/client'
import { xiaomiPresetsAPI, type XiaomiPreset, type XiaomiPresetCommand, type XiaomiPresetResult } from '../api/xiaomiPresets'

const props = defineProps<{ camera: StreamItem; compact?: boolean }>()
const emit = defineEmits<{ pointingChanged: [] }>()
const ready = ref<XiaomiPresetResult>()
const newName = ref('')
const editing = ref('')
const editName = ref('')
const removing = ref('')
const readBusy = ref(false)
const actionBusy = ref(false)
const busy = computed(() => readBusy.value || actionBusy.value)
const readError = ref('')
const actionError = ref(false)
const actionNote = ref('')
const directions = [
  { command: 'left', label: '左' },
  { command: 'up', label: '上' },
  { command: 'down', label: '下' },
  { command: 'right', label: '右' },
  { command: 'stop', label: '停止' },
] as const
let generation = 0
let readController: AbortController | undefined

function safeError(error: unknown, fallback: string) {
  const response = error as { message?: string; code?: string }
  return response?.code && response.message ? response.message : fallback
}

async function refresh() {
  if (!props.camera.enabled) return
  readController?.abort()
  const controller = new AbortController()
  const current = generation
  readController = controller
  readError.value = ''
  readBusy.value = true
  try {
    const result = await xiaomiPresetsAPI.list(props.camera.id, controller.signal)
    if (current !== generation || readController !== controller) return
    ready.value = result.reason === 'ready' ? result : undefined
    if (!ready.value) readError.value = result.message || '当前无法读取设备预置位。'
  } catch (error) {
    if (current !== generation || controller.signal.aborted) return
    ready.value = undefined
    readError.value = safeError(error, '暂时无法载入预置位，请稍后刷新。')
  } finally {
    if (readController === controller) {
      readController = undefined
      readBusy.value = false
    }
  }
}

function edit(position: XiaomiPreset) {
  removing.value = ''
  editing.value = position.token
  editName.value = position.name
}

function confirmRemove(token: string) {
  editing.value = ''
  removing.value = token
}

async function apply(command: XiaomiPresetCommand, token = '', name = '') {
  const previous = ready.value
  const revision = previous?.revision
  if (!previous || !revision || busy.value) return
  const current = generation
  actionBusy.value = true
  actionNote.value = ''
  actionError.value = false
  try {
    const result = await xiaomiPresetsAPI.apply(props.camera.id, { command, revision, token: token || undefined, name: name || undefined })
    if (current !== generation) return
    if (result.calibration_stale) emit('pointingChanged')
    actionError.value = result.reason !== 'accepted'
    if (actionError.value) {
      actionNote.value = result.message || '设备未确认操作结果。'
      if (result.reason === 'configuration_changed' || result.reason === 'position_missing' || result.reason === 'action_unconfirmed') {
        editing.value = ''
        removing.value = ''
        await refresh()
      }
      return
    }
    if (command === 'goto' || directions.some(direction => direction.command === command)) {
      actionNote.value = command === 'stop' ? '停止指令已发送。' : '转动指令已发送，请在画面中确认。'
      return
    }
    editing.value = ''
    removing.value = ''
    if (command === 'save') newName.value = ''
    await refresh()
    if (current !== generation) return
    const positions = ready.value?.presets
    const position = positions?.find(item => item.token === token)
    const verified = positions && {
      save: positions.some(item => item.name === name && !previous.presets.some(old => old.token === item.token)),
      rename: position?.name === name,
      remove: !position,
    }[command as 'save' | 'rename' | 'remove']
    actionNote.value = verified
      ? { save: '已保存当前位置。', rename: '名称已更新。', remove: '已删除预置位。' }[command as 'save' | 'rename' | 'remove']
      : '设备已接受指令，列表还未确认变化。请稍后刷新查看。'
  } catch (error) {
    if (current !== generation) return
    const moves = command === 'goto' || directions.some(direction => direction.command === command)
    if (moves) emit('pointingChanged')
    actionError.value = true
    actionNote.value = safeError(error, '请求未能确认，请先检查画面或刷新列表。')
  } finally {
    if (current === generation) actionBusy.value = false
  }
}

watch(() => [props.camera.id, props.camera.internal_rtsp_url, props.camera.enabled] as const, () => {
  generation++
  readController?.abort()
  readController = undefined
  ready.value = undefined
  actionBusy.value = false
  readBusy.value = false
  readError.value = ''
  actionNote.value = ''
  newName.value = ''
  editing.value = ''
  removing.value = ''
  void refresh()
}, { immediate: true })
onBeforeUnmount(() => {
  generation++
  readController?.abort()
})
</script>

<style scoped>
.xiaomi-presets { min-width: 0; display: grid; align-content: start; gap: 8px; }
.preset-toolbar, .preset-list li { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.preset-toolbar h3, p { margin: 0; }
.preset-toolbar h3 { font-size: 1rem; }
.preset-list { list-style: none; padding: 0; margin: 0; display: grid; gap: 8px; }
.preset-list li { border-top: 1px solid var(--border); padding-top: 8px; flex-wrap: wrap; }
.preset-name { overflow-wrap: anywhere; min-width: 0; flex: 1; }
.preset-actions, .preset-form { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; min-width: 0; }
.preset-form { width: 100%; }
.preset-form input { flex: 1 1 130px; min-width: 0; }
.preset-error { color: var(--danger); }
</style>
