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
          <option value="zone_enter">区域进入</option>
          <option value="zone_exit">区域离开</option>
          <option value="zone_dwell">区域驻留</option>
        </select>
        <TimeRangePreset label="事件快捷时间范围" @select-range="applyTimeRange" />
        <label class="date-filter"><span>开始时间</span><input type="datetime-local" v-model="fromTime" class="select" aria-label="开始时间" @change="reload" /></label>
        <label class="date-filter"><span>结束时间</span><input type="datetime-local" v-model="toTime" class="select" aria-label="结束时间" @change="reload" /></label>
        <button class="btn" :disabled="loading || clearing" @click="reload">刷新</button>
        <button :class="['btn', confirmArmed ? 'btn-danger' : '']" :disabled="clearing || Boolean(markingId)" @click="onClearClick">
          🗑 {{ confirmArmed ? '再次点击确认清空' : '清空全部事件' }}
        </button>
      </div>
    </div>

    <div v-if="clearMsg" class="muted" style="margin-bottom:10px">{{ clearMsg }}</div>

    <section class="event-stats" aria-label="当前筛选事件统计" :aria-busy="statsLoading">
      <div><span>事件总数</span><strong>{{ stats?.total ?? '—' }}</strong></div>
      <div><span>待处理</span><strong>{{ stats?.pending ?? '—' }}</strong></div>
      <div><span>已确认</span><strong>{{ stats?.acked ?? '—' }}</strong></div>
      <div><span>已标误报</span><strong>{{ stats?.false_positive ?? '—' }}</strong></div>
      <div><span>高风险</span><strong>{{ stats?.high ?? '—' }}</strong></div>
    </section>
    <p class="muted stats-caption">统计覆盖当前筛选条件下的全部事件，刷新时更新。</p>
    <p v-if="statsError" class="event-error" role="alert">{{ statsError }}</p>
    <div v-if="hasUpdates" class="event-update" role="status">
      <span>有新的事件，刷新后查看最新列表与统计。</span>
      <button class="btn mini-btn" :disabled="loading" @click="reload">查看最新事件</button>
    </div>
    <p v-if="loadError" class="event-error" role="alert">{{ loadError }}</p>
    <p v-if="actionError" class="event-error" role="alert">{{ actionError }}</p>
    <p v-if="detailLoading || mediaLoading" class="muted" role="status">正在加载事件详情…</p>
    <div v-if="loading" class="empty-state muted" role="status">正在加载事件…</div>
    <div v-else-if="!loadError && !events.length" class="empty-state muted">
      当前筛选条件下暂无告警事件。
    </div>

    <div class="timeline" :aria-busy="loading">
      <div v-for="ev in events" :key="ev.id" class="ev-card">
        <div class="ev-head">
          <div class="ev-left">
            <span :class="['badge', `badge-${ev.severity}`]">{{ ev.severity }}</span>
            <strong>{{ ev.event_type }}</strong>
            <span class="muted">{{ ev.stream_id }} · {{ formatTime(ev.occurred_at) }}</span>
          </div>
          <div class="ev-actions">
            <RouterLink class="btn mini-btn" :to="{ path: '/playback', query: { stream_id: ev.stream_id, event_id: ev.id, time: String(ev.occurred_at) } }">回放事件</RouterLink>
            <button class="btn mini-btn" :disabled="clearing" @click="inspectEvent(ev)">详情</button>
            <span class="badge badge-ok" v-if="ev.status === 'acked' || ev.status === 'confirmed'">已确认</span>
            <span class="badge badge-low" v-else-if="ev.status === 'false_positive'">已标误报</span>
            <template v-else>
              <button class="btn" :disabled="Boolean(markingId) || clearing" @click="mark(ev.id, 'acked')">确认</button>
              <button class="btn" :disabled="Boolean(markingId) || clearing" @click="mark(ev.id, 'false_positive')">误报</button>
            </template>
          </div>
        </div>
        <div style="margin:8px 0">{{ ev.summary }}</div>
        <div v-if="ev.clip_status === 'pending' || ev.clip_status === 'processing'" class="muted">事件前后各 25 秒的片段正在生成，完成后会自动更新。</div>
        <div v-else-if="ev.clip_status === 'failed'" class="muted">事件片段暂未生成，可进入回放查看保留期内的录像。</div>
        <div v-if="ev.snapshot_url || ev.clip_url" class="media-row">
          <div v-if="ev.snapshot_url" class="snap-wrap">
            <img :src="ev.snapshot_url" alt="snapshot" class="thumb" loading="lazy" decoding="async" @click="openMedia(ev, false)" />
            <div v-if="ev.bbox" class="snap-box" :class="bboxAppearance(ev.bbox_type).className" :style="snapBoxStyle(ev)">
              <span>{{ bboxAppearance(ev.bbox_type).label }}</span>
            </div>
          </div>
          <button v-if="ev.clip_url" class="btn" :disabled="clearing || mediaLoading" @click="openMedia(ev, true)">
            播放事件前后录像
          </button>
        </div>
      </div>
    </div>

    <nav class="event-pagination" aria-label="事件分页">
      <label class="page-size">每页
        <select v-model.number="pageSize" class="select" aria-label="每页事件数" :disabled="loading || clearing" @change="changePageSize">
          <option :value="20">20 条</option>
          <option :value="50">50 条</option>
          <option :value="100">100 条</option>
        </select>
      </label>
      <span class="muted" aria-live="polite">
        第 {{ page }}<template v-if="stats"> / {{ totalPages }}</template> 页
        <template v-if="stats"> · 共 {{ stats.total }} 条</template>
        <template v-if="events.length"> · 本页 {{ events.length }} 条</template>
      </span>
      <div class="page-actions">
        <button class="btn" :disabled="loading || clearing || page <= 1" @click="changePage(page - 1)">上一页</button>
        <button class="btn" :disabled="loading || clearing || !hasMore" @click="changePage(page + 1)">下一页</button>
      </div>
    </nav>

    <div v-if="mediaModal" class="modal-mask" @click.self="closeMedia">
      <div class="modal-card">
        <div class="top-bar">
          <strong>{{ mediaModal.title }}</strong>
          <button class="btn" @click="closeMedia">关闭</button>
        </div>
        <MediaPreview :key="mediaModal.key" :src="mediaModal.url" :is-clip="mediaModal.isClip" :mime-type="mediaModal.mimeType" :detection-stream-id="mediaModal.streamId" :start-wall-ms="mediaModal.startWallMs" :end-wall-ms="mediaModal.endWallMs">
          <div v-if="mediaModal.bbox" class="snap-box" :class="bboxAppearance(mediaModal.bbox_type).className" :style="snapBoxStyle(mediaModal)">
            <span>{{ bboxAppearance(mediaModal.bbox_type).label }}</span>
          </div>
        </MediaPreview>
      </div>
    </div>

    <div v-if="detailEv" class="modal-mask" @click.self="closeDetail">
      <div class="modal-card">
        <div class="top-bar">
          <strong>事件详情 · {{ detailEv.id }}</strong>
          <button class="btn" @click="closeDetail">关闭</button>
        </div>
        <section class="rule-evidence" aria-label="告警触发解释">
          <h3>触发规则与观测证据</h3>
          <template v-if="detailEv.rule_id">
            <p><strong>{{ detailEv.rule_name || detailEv.rule_id }}</strong> · 修订 {{ detailEv.rule_version }}</p>
            <dl v-if="detailEv.trigger_evidence">
              <template v-if="detailEv.trigger_evidence.capability"><dt>识别目标</dt><dd>{{ detailEv.trigger_evidence.capability }}{{ detailEv.trigger_evidence.species === 'cat' ? ' · 猫' : detailEv.trigger_evidence.species === 'dog' ? ' · 狗' : '' }}</dd></template>
              <template v-if="detailEv.trigger_evidence.zone_name || detailEv.trigger_evidence.zone_id"><dt>标定区域</dt><dd>{{ detailEv.trigger_evidence.zone_name || detailEv.trigger_evidence.zone_id }}</dd></template>
              <template v-if="detailEv.trigger_evidence.transition"><dt>确认事件</dt><dd>{{ transitionLabel(detailEv.trigger_evidence.transition) }}</dd></template>
              <template v-if="detailEv.trigger_evidence.entry_wall_ms"><dt>首次入区观测</dt><dd>{{ formatTime(detailEv.trigger_evidence.entry_wall_ms) }}</dd></template>
              <template v-if="detailEv.trigger_evidence.exit_confirmed_wall_ms || detailEv.trigger_evidence.exit_wall_ms"><dt>离开确认时间</dt><dd>{{ formatTime(detailEv.trigger_evidence.exit_confirmed_wall_ms || detailEv.trigger_evidence.exit_wall_ms || 0) }}</dd></template>
              <template v-if="detailEv.trigger_evidence.observed_duration_ms != null"><dt>估算停留时间</dt><dd>{{ formatDuration(detailEv.trigger_evidence.observed_duration_ms) }}<small class="muted">（基于检测采样，包含宽限内的短遮挡）</small></dd></template>
              <template v-if="detailEv.trigger_evidence.track_id"><dt>会话内目标</dt><dd>{{ detailEv.trigger_evidence.track_id }}<small class="muted">（仅在当前分析会话内有效）</small></dd></template>
              <template v-if="detailEv.trigger_evidence.detection_event_ids?.length"><dt>确认观测数</dt><dd>{{ detailEv.trigger_evidence.detection_event_ids.length }}</dd></template>
            </dl>
          </template>
          <p v-else class="muted">历史事件未记录规则版本。</p>
        </section>
        <details><summary>完整事件记录</summary><pre class="detail-pre">{{ JSON.stringify(detailEv, null, 2) }}</pre></details>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { api, type BusinessEvent, type EventStats } from '../api/client'
import MediaPreview from '../components/MediaPreview.vue'
import TimeRangePreset from '../components/TimeRangePreset.vue'
import { useButlerStore } from '../stores/butler'

const store = useButlerStore()
const streamFilter = ref('')
const typeFilter = ref('')
const fromTime = ref('')
const toTime = ref('')
const events = ref<BusinessEvent[]>([])
const stats = ref<EventStats | null>(null)
const page = ref(1)
const pageSize = ref(20)
const hasMore = ref(false)
const totalPages = computed(() => Math.max(1, page.value + (hasMore.value ? 1 : 0), Math.ceil((stats.value?.total || 0) / pageSize.value)))
const loading = ref(false)
const statsLoading = ref(false)
const loadError = ref('')
const actionError = ref('')
const detailLoading = ref(false)
const mediaLoading = ref(false)
const statsError = ref('')
const hasUpdates = ref(false)
const clearing = ref(false)
const markingId = ref('')
const mediaModal = ref<{ key: number; eventId: string; url: string; title: string; isClip?: boolean; mimeType?: string; bbox?: BusinessEvent['bbox']; bbox_type?: string; streamId?: string; startWallMs?: number; endWallMs?: number } | null>(null)
const detailEv = ref<BusinessEvent | null>(null)
const confirmArmed = ref(false)
const clearMsg = ref('')
let confirmTimer: number | undefined
let clearMessageTimer: number | undefined
let requestController: AbortController | undefined
let requestSequence = 0
let detailController: AbortController | undefined
let detailSequence = 0
let mediaController: AbortController | undefined
let mediaSequence = 0
let disposed = false
let observedEvents = new Map(store.events.map((ev) => [ev.id, ev]))

function onClearClick() {
  if (clearing.value || markingId.value) return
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
  if (clearing.value || markingId.value) return
  clearing.value = true
  if (clearMessageTimer) clearTimeout(clearMessageTimer)
  clearMessageTimer = undefined
  clearMsg.value = ''
  actionError.value = ''
  requestSequence++
  requestController?.abort()
  loading.value = statsLoading.value = false
  closeDetail()
  closeMedia()
  try {
    await api.clearEvents()
    if (disposed) return
    store.resetEvents()
    await reload()
    if (disposed) return
    clearMsg.value = '已清空全部事件数据'
    clearMessageTimer = window.setTimeout(() => (clearMsg.value = ''), 3000)
  } catch (e: any) {
    if (!disposed) actionError.value = e?.message || '清空事件失败'
  } finally {
    if (!disposed) clearing.value = false
  }
}

function filterParams() {
  const params: Record<string, string> = {}
  if (streamFilter.value) params.stream_id = streamFilter.value
  if (typeFilter.value) params.type = typeFilter.value
  const from = fromTime.value ? new Date(fromTime.value).getTime() : undefined
  const to = toTime.value ? new Date(toTime.value).getTime() : undefined
  if ((from !== undefined && !Number.isFinite(from)) || (to !== undefined && !Number.isFinite(to))) throw new Error('请选择有效的开始和结束时间。')
  if (from !== undefined && to !== undefined && from > to) throw new Error('开始时间不能晚于结束时间。')
  if (from !== undefined) params.from = String(from)
  if (to !== undefined) params.to = String(to)
  return params
}

async function loadPage(target: number, refreshStats: boolean): Promise<void> {
  const sequence = ++requestSequence
  requestController?.abort()
  requestController = new AbortController()
  const signal = requestController.signal
  let params: Record<string, string>
  loadError.value = ''
  if (refreshStats) statsError.value = ''
  events.value = []
  hasMore.value = false
  try {
    params = filterParams()
  } catch (error: any) {
    loadError.value = error.message
    stats.value = null
    loading.value = statsLoading.value = false
    return
  }
  page.value = target
  loading.value = true
  statsLoading.value = refreshStats
  if (refreshStats) {
    stats.value = null
    hasUpdates.value = false
  }
  const current = () => !disposed && sequence === requestSequence
  const cachedAtRequest = new Map(store.events.map((ev) => [ev.id, ev]))
  const pageRequest = api.getEvents({ ...params, page: String(target), page_size: String(pageSize.value) }, signal)
    .then(result => {
      if (!current()) return
      const concurrentUpdates = new Map(store.events.filter((ev) => ev !== cachedAtRequest.get(ev.id)).map((ev) => [ev.id, ev]))
      events.value = (result.events || []).map((ev) => mergeEventUpdate(ev, concurrentUpdates.get(ev.id)))
      hasMore.value = Boolean(result.has_more)
    }).catch((error: any) => {
      if (current() && !signal.aborted) loadError.value = error?.message || '事件加载失败，请重试。'
    })
  const statsRequest = refreshStats ? api.getEventStats(params, signal)
    .then(result => { if (current()) stats.value = result })
    .catch((error: any) => {
      if (current() && !signal.aborted) statsError.value = error?.status === 404
        ? '当前服务未提供事件统计，请更新并重启 BFF 服务后刷新。'
        : error?.message || '事件统计加载失败，请刷新重试。'
    }) : Promise.resolve()
  await Promise.all([pageRequest, statsRequest])
  if (!current()) return
  loading.value = statsLoading.value = false
  const lastPage = Math.max(1, Math.ceil((stats.value?.total || 0) / pageSize.value))
  if (refreshStats && !loadError.value && stats.value && target > lastPage) return loadPage(lastPage, false)
}

function reload() {
  actionError.value = ''
  return loadPage(1, true)
}

function changePage(target: number) {
  if (loading.value || clearing.value || !Number.isInteger(target) || target < 1 || target === page.value) return
  if (target > page.value && !hasMore.value) return
  return loadPage(target, false)
}

function changePageSize() {
  return loadPage(1, false)
}

function applyTimeRange(range: { from: string; to: string }) {
  fromTime.value = range.from
  toTime.value = range.to
  return reload()
}

onMounted(reload)
watch(() => store.sseConnected, (connected, previous) => {
  // Reconnection can miss more events than the server's small replay buffer.
  if (connected && !previous && !disposed && !clearing.value) void loadPage(page.value, true)
})
onUnmounted(() => {
  disposed = true
  requestSequence++
  requestController?.abort()
  closeDetail()
  closeMedia()
  if (confirmTimer) clearTimeout(confirmTimer)
  if (clearMessageTimer) clearTimeout(clearMessageTimer)
})

watch(() => store.events, (updates) => {
  let params: Record<string, string>
  try { params = filterParams() } catch { return }
  const changed = updates.filter((ev) => ev !== observedEvents.get(ev.id))
  const byID = new Map(changed.map((ev) => [ev.id, ev]))
  const visibleIDs = new Set(events.value.map((ev) => ev.id))
  events.value = events.value.map((ev) => mergeEventUpdate(ev, byID.get(ev.id)))
  if (detailEv.value && byID.has(detailEv.value.id)) detailEv.value = mergeEventUpdate(detailEv.value, byID.get(detailEv.value.id))
  for (const ev of changed) {
    if (!observedEvents.has(ev.id) && !visibleIDs.has(ev.id)
      && ev.clip_status !== 'ready' && ev.clip_status !== 'failed'
      && (!params.stream_id || ev.stream_id === params.stream_id)
      && (!params.type || ev.event_type === params.type)
      && (!params.from || ev.occurred_at >= Number(params.from))
      && (!params.to || ev.occurred_at <= Number(params.to))) hasUpdates.value = true
  }
  observedEvents = new Map(updates.map((ev) => [ev.id, ev]))
}, { deep: true })

function mergeEventUpdate(previous: BusinessEvent, update?: BusinessEvent): BusinessEvent {
  if (!update) return previous
  const merged = { ...previous, ...update }
  if (['acked', 'confirmed', 'false_positive'].includes(previous.status)
    && (!update.status || ['open', 'pending'].includes(update.status))) merged.status = previous.status
  return merged
}

async function inspectEvent(ev: BusinessEvent) {
  closeDetail()
  const sequence = detailSequence
  detailController = new AbortController()
  const signal = detailController.signal
  detailLoading.value = true
  actionError.value = ''
  try {
    const detail = await api.getEventDetail(ev.id, signal)
    if (!disposed && sequence === detailSequence) detailEv.value = detail
  } catch (error: any) {
    if (!disposed && sequence === detailSequence && !signal.aborted) actionError.value = eventActionError(error, '事件详情加载失败，请重试。')
  } finally {
    if (!disposed && sequence === detailSequence) detailLoading.value = false
  }
}

function closeDetail() {
  detailSequence++
  detailController?.abort()
  detailController = undefined
  detailLoading.value = false
  detailEv.value = null
}

function closeMedia() {
  mediaSequence++
  mediaController?.abort()
  mediaController = undefined
  mediaLoading.value = false
  mediaModal.value = null
}

async function openMedia(ev: BusinessEvent, isClip: boolean) {
  if (clearing.value) return
  closeMedia()
  const sequence = mediaSequence
  mediaController = new AbortController()
  const signal = mediaController.signal
  mediaLoading.value = true
  actionError.value = ''
  try {
    const fresh = await api.getEventDetail(ev.id, signal)
    if (disposed || sequence !== mediaSequence) return
    events.value = events.value.map(item => item.id === fresh.id ? { ...item, ...fresh } : item)
    const url = isClip ? fresh.clip_url : fresh.snapshot_url
    if (!url) {
      actionError.value = isClip ? '事件片段尚未就绪或已清理，请刷新或进入回放查看录像。' : '事件快照已不可用，请刷新列表。'
      return
    }
    mediaModal.value = {
      key: sequence, eventId: fresh.id, url, title: isClip ? '事件前后录像 - ' + fresh.summary : fresh.summary,
      isClip, mimeType: fresh.clip_mime_type, bbox: isClip ? undefined : fresh.bbox, bbox_type: fresh.bbox_type,
      streamId: fresh.stream_id, startWallMs: fresh.clip_start_wall_ms, endWallMs: fresh.clip_end_wall_ms,
    }
  } catch (error: any) {
    if (!disposed && sequence === mediaSequence && !signal.aborted) actionError.value = eventActionError(error, '事件媒体加载失败，请重试。')
  } finally {
    if (!disposed && sequence === mediaSequence) mediaLoading.value = false
  }
}

function eventActionError(error: any, fallback: string) {
  if (error?.status === 404) return '事件已被删除或清理，请刷新事件列表。'
  return error?.message || fallback
}

async function mark(id: string, status: string) {
  if (markingId.value || clearing.value) return
  markingId.value = id
  actionError.value = ''
  const sequence = requestSequence
  try {
    await api.updateEventStatus(id, status)
    if (!disposed) {
      // A clip SSE update may contain the old status; update the shared cache too.
      store.events = store.events.map(ev => ev.id === id ? { ...ev, status } : ev)
      if (detailEv.value?.id === id) detailEv.value = { ...detailEv.value, status }
      if (sequence === requestSequence) await loadPage(page.value, true)
    }
  } catch (error: any) {
    if (!disposed && sequence === requestSequence) actionError.value = eventActionError(error, '事件状态更新失败，请重试。')
  } finally {
    if (!disposed) markingId.value = ''
  }
}

function formatTime(ms: number) {
  return new Date(ms).toLocaleString('zh-CN')
}

function formatDuration(ms: number) {
  const seconds = Math.max(0, Math.round(ms / 1000))
  return seconds < 60 ? `${seconds} 秒` : `${Math.floor(seconds / 60)} 分 ${seconds % 60} 秒`
}
function transitionLabel(value: string) {
  return ({ entered: '确认进入', exited: '确认离开', dwell_threshold: '连续驻留超时', 'zone.entered': '确认进入', 'zone.exited': '确认离开', 'zone.dwell_threshold': '连续驻留超时' } as Record<string, string>)[value] || value
}

function bboxAppearance(type?: string) {
  switch (type) {
    case 'PERSON':
    case 'POSE':
      return { label: '人员', className: 'snap-person' }
    case 'PET':
      return { label: '宠物', className: 'snap-pet' }
    case 'SMOKE':
      return { label: '烟雾', className: 'snap-smoke' }
    case 'FIRE':
      return { label: '明火', className: 'snap-fire' }
    default:
      return { label: type || '检测区域', className: 'snap-unknown' }
  }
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
.date-filter { display: flex; flex-direction: column; gap: 6px; min-width: 0; font-size: 12px; color: var(--muted); }
.date-filter .select { width: 100%; }
.event-stats { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 10px; }
.event-stats > div { display: flex; flex-direction: column; gap: 8px; padding: 14px; border: 1px solid var(--border); border-radius: 10px; background: var(--panel-alt); }
.event-stats span { color: var(--muted); font-size: 13px; }
.event-stats strong { font-size: 24px; overflow-wrap: anywhere; }
.stats-caption { margin: 8px 0 16px; }
.event-error { color: var(--danger, #f87171); font-size: 13px; }
.event-update { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 10px; margin: 12px 0; padding: 12px; border: 1px solid var(--border); border-radius: 8px; font-size: 13px; }
.empty-state { padding: 32px 12px; text-align: center; }
.event-pagination { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px; margin-top: 20px; padding-top: 16px; border-top: 1px solid var(--border); }
.page-size, .page-actions { display: flex; align-items: center; gap: 8px; }
.page-size { font-size: 13px; color: var(--muted); }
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
.snap-smoke { border-color: #c4b5fd; }
.snap-fire { border-color: #f87171; }
.snap-unknown { border-color: #94a3b8; }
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
.rule-evidence { margin: 16px 0; padding: 14px; background: var(--panel-alt); border-radius: 8px; font-size: 13px; }
.rule-evidence h3 { margin: 0 0 10px; font-size: 15px; }
.rule-evidence dl { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 10px 16px; }
.rule-evidence dt { color: var(--muted); }
.rule-evidence dd { margin: 0; overflow-wrap: anywhere; }
.muted { color: var(--muted); font-size: 13px; }
@media (max-width: 640px) {
  .event-stats { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .event-stats > div:last-child { grid-column: 1 / -1; }
  .event-pagination > .muted { order: 3; flex-basis: 100%; }
  .filters { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); width: 100%; }
  .filters .select { width: 100%; max-width: none; }
  .filters input, .filters .date-filter, .filters .btn:last-child { grid-column: 1 / -1; }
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
