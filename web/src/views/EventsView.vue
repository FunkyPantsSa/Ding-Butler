<template>
  <div class="card">
    <div class="top-bar">
      <h2 style="margin:0">事件时间线</h2>
      <div class="filters">
        <select v-model="streamFilter" class="select" @change="reload">
          <option value="">全部流</option>
          <option v-for="s in store.streams" :key="s.id" :value="s.id">{{ s.name }}</option>
        </select>
        <select v-model="typeFilter" class="select" @change="reload">
          <option value="">全部类型</option>
          <option value="fall">跌倒</option>
          <option value="illness">突发不适</option>
          <option value="intrusion">入侵</option>
          <option value="fire">火情</option>
          <option value="cry">哭声</option>
          <option value="child_danger">儿童危险</option>
          <option value="cat_zone">宠物禁区</option>
        </select>
        <input type="datetime-local" v-model="fromTime" class="select" @change="reload" />
        <input type="datetime-local" v-model="toTime" class="select" @change="reload" />
        <button class="btn" @click="reload">刷新</button>
        <button :class="['btn', confirmArmed ? 'btn-danger' : '']" @click="onClearClick">
          🗑 {{ confirmArmed ? '再次点击确认清空' : '清空全部事件' }}
        </button>
      </div>
    </div>

    <div v-if="clearMsg" class="muted" style="margin-bottom:10px">{{ clearMsg }}</div>

    <div v-if="!store.events.length" class="muted" style="padding:32px;text-align:center">
      暂无告警事件，可在「实时看护」页点击模拟触发或等待实时识别。
    </div>

    <div class="timeline">
      <div v-for="ev in store.events" :key="ev.id" class="ev-card">
        <div class="ev-head">
          <div class="ev-left">
            <span :class="['badge', `badge-${ev.severity}`]">{{ ev.severity }}</span>
            <strong>{{ ev.event_type }}</strong>
            <span class="muted">{{ ev.stream_id }} · {{ formatTime(ev.occurred_at) }}</span>
          </div>
          <div class="ev-actions">
            <RouterLink class="btn mini-btn" :to="{ path: '/playback', query: { stream_id: ev.stream_id, event_id: ev.id, time: String(ev.occurred_at) } }">回放事件</RouterLink>
            <button class="btn mini-btn" @click="inspectEvent(ev)">详情</button>
            <span class="badge badge-ok" v-if="ev.status === 'acked'">已确认</span>
            <span class="badge badge-low" v-else-if="ev.status === 'false_positive'">已标误报</span>
            <template v-else>
              <button class="btn" @click="mark(ev.id, 'acked')">确认</button>
              <button class="btn" @click="mark(ev.id, 'false_positive')">误报</button>
            </template>
          </div>
        </div>
        <div style="margin:8px 0">{{ ev.summary }}</div>
        <div v-if="ev.clip_status === 'pending' || ev.clip_status === 'processing'" class="muted">事件前后各 25 秒的片段正在生成，完成后会自动更新。</div>
        <div v-else-if="ev.clip_status === 'failed'" class="muted">事件片段暂未生成，可进入回放查看保留期内的录像。</div>
        <div v-if="ev.snapshot_url || ev.clip_url" class="media-row">
          <div v-if="ev.snapshot_url" class="snap-wrap">
            <img :src="ev.snapshot_url" alt="snapshot" class="thumb" @click="mediaModal = { url: ev.snapshot_url, title: ev.summary, bbox: ev.bbox, bbox_type: ev.bbox_type }" />
            <div v-if="ev.bbox" class="snap-box" :class="ev.bbox_type === 'PET' ? 'snap-pet' : 'snap-person'" :style="snapBoxStyle(ev)">
              <span>{{ ev.bbox_type === 'PET' ? '宠物' : '人员' }}</span>
            </div>
          </div>
          <button v-if="ev.clip_url" class="btn" @click="mediaModal = { url: ev.clip_url, title: '事件前后录像 - ' + ev.summary, isClip: true, mimeType: ev.clip_mime_type, streamId: ev.stream_id, startWallMs: ev.clip_start_wall_ms, endWallMs: ev.clip_end_wall_ms }">
            播放事件前后录像
          </button>
        </div>
      </div>
    </div>

    <div v-if="mediaModal" class="modal-mask" @click.self="mediaModal = null">
      <div class="modal-card">
        <div class="top-bar">
          <strong>{{ mediaModal.title }}</strong>
          <button class="btn" @click="mediaModal = null">关闭</button>
        </div>
        <MediaPreview :src="mediaModal.url" :is-clip="mediaModal.isClip" :mime-type="mediaModal.mimeType" :detection-stream-id="mediaModal.streamId" :start-wall-ms="mediaModal.startWallMs" :end-wall-ms="mediaModal.endWallMs">
          <div v-if="mediaModal.bbox" class="snap-box" :class="mediaModal.bbox_type === 'PET' ? 'snap-pet' : 'snap-person'" :style="snapBoxStyle(mediaModal)">
            <span>{{ mediaModal.bbox_type === 'PET' ? '宠物' : '人员' }}</span>
          </div>
        </MediaPreview>
      </div>
    </div>

    <div v-if="detailEv" class="modal-mask" @click.self="detailEv = null">
      <div class="modal-card">
        <div class="top-bar">
          <strong>事件详情 · {{ detailEv.id }}</strong>
          <button class="btn" @click="detailEv = null">关闭</button>
        </div>
        <pre class="detail-pre">{{ JSON.stringify(detailEv, null, 2) }}</pre>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { RouterLink } from 'vue-router'
import { api, type BusinessEvent } from '../api/client'
import MediaPreview from '../components/MediaPreview.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const streamFilter = ref('')
const typeFilter = ref('')
const fromTime = ref('')
const toTime = ref('')
const mediaModal = ref<{ url: string; title: string; isClip?: boolean; mimeType?: string; bbox?: BusinessEvent['bbox']; bbox_type?: string; streamId?: string; startWallMs?: number; endWallMs?: number } | null>(null)
const detailEv = ref<BusinessEvent | null>(null)
const confirmArmed = ref(false)
const clearMsg = ref('')
let confirmTimer: number | undefined

function onClearClick() {
  if (!confirmArmed.value) {
    // 第一次点击：进入二次确认状态，5 秒后自动复位
    confirmArmed.value = true
    confirmTimer = window.setTimeout(() => {
      confirmArmed.value = false
      confirmTimer = undefined
    }, 5000)
    return
  }
  // 第二次点击：真正清空
  if (confirmTimer) {
    clearTimeout(confirmTimer)
    confirmTimer = undefined
  }
  confirmArmed.value = false
  doClear()
}

async function doClear() {
  try {
    await api.clearEvents()
    await reload()
    clearMsg.value = '已清空全部事件数据'
    setTimeout(() => (clearMsg.value = ''), 3000)
  } catch (e: any) {
    alert(e?.message || '清空事件失败')
  }
}

function reload() {
  const params: Record<string, string> = {}
  if (streamFilter.value) params.stream_id = streamFilter.value
  if (typeFilter.value) params.type = typeFilter.value
  if (fromTime.value) params.from = String(new Date(fromTime.value).getTime())
  if (toTime.value) params.to = String(new Date(toTime.value).getTime())
  return store.loadEvents(params)
}

onMounted(reload)
onUnmounted(() => {
  if (confirmTimer) clearTimeout(confirmTimer)
})

async function inspectEvent(ev: BusinessEvent) {
  try {
    detailEv.value = await api.getEventDetail(ev.id)
  } catch {
    detailEv.value = ev
  }
}

async function mark(id: string, status: string) {
  await api.updateEventStatus(id, status)
  reload()
}

function formatTime(ms: number) {
  return new Date(ms).toLocaleString('zh-CN')
}

function pct(v: number) {
  return Math.min(100, Math.max(0, v * 100)) + '%'
}

function snapBoxStyle(ev: { bbox?: BusinessEvent['bbox'] }) {
  const b = ev.bbox || { x: 0, y: 0, w: 1, h: 1 }
  return {
    left: pct(b.x),
    top: pct(b.y),
    width: pct(b.w),
    height: pct(b.h),
  }
}
</script>

<style scoped>
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 16px; flex-wrap: wrap; gap: 8px; }
.top-bar > strong { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.filters { display: flex; gap: 8px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.select { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 10px; min-width: 0; max-width: 100%; }
.filters select { max-width: 220px; }
.timeline { display: flex; flex-direction: column; gap: 12px; }
.ev-card { background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; padding: 14px; min-width: 0; overflow-wrap: anywhere; }
.ev-head { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.ev-left, .ev-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; min-width: 0; max-width: 100%; }
.media-row { display: flex; align-items: center; gap: 12px; margin-top: 8px; flex-wrap: wrap; }
.thumb { display: block; width: 160px; max-width: 100%; border-radius: 6px; border: 1px solid var(--border); cursor: pointer; }
.snap-wrap { position: relative; display: inline-block; max-width: 100%; }
.snap-box { position: absolute; border: 2px solid; box-sizing: border-box; }
.snap-pet { border-color: #f59e0b; }
.snap-person { border-color: #38bdf8; }
.snap-box span { position: absolute; top: -18px; left: -2px; background: rgba(0,0,0,.6); color: #fff; font-size: 11px; padding: 1px 6px; border-radius: 4px; white-space: nowrap; }
.mini-btn { font-size: 12px; padding: 4px 10px; }
.modal-mask {
  --modal-pad-top: max(12px, env(safe-area-inset-top, 0px));
  --modal-pad-bottom: max(12px, env(safe-area-inset-bottom, 0px));
  position: fixed; inset: 0; background: rgba(0,0,0,.72); display: flex; align-items: center; justify-content: center; z-index: 120;
  padding: var(--modal-pad-top) max(12px, env(safe-area-inset-right, 0px)) var(--modal-pad-bottom) max(12px, env(safe-area-inset-left, 0px));
}
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: 12px; padding: 16px; width: min(720px, 100%); min-width: 0; max-height: calc(100vh - var(--modal-pad-top) - var(--modal-pad-bottom)); max-height: calc(100dvh - var(--modal-pad-top) - var(--modal-pad-bottom)); overflow-y: auto; overscroll-behavior: contain; }
.modal-card .snap-wrap img { display: block; }
.detail-pre { background: #020617; padding: 12px; border-radius: 8px; font-size: 12px; overflow: auto; max-height: 60vh; white-space: pre-wrap; overflow-wrap: anywhere; }
.muted { color: var(--muted); font-size: 13px; }
@media (max-width: 640px) {
  .filters { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); width: 100%; }
  .filters .select { width: 100%; max-width: none; }
  .filters input, .filters .btn:last-child { grid-column: 1 / -1; }
  .filters .btn { white-space: normal; }
  .ev-card { padding: 12px; }
  .ev-left > .muted { flex-basis: 100%; }
  .ev-actions { width: 100%; }
  .media-row { align-items: flex-start; }
  .media-row > .snap-wrap { width: 100%; max-width: 360px; }
  .media-row .thumb { width: 100%; }
  .modal-card { padding: 12px; }
}
</style>
