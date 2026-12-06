<template>
  <div class="card events-view">
    <header class="page-header">
      <h2>事件时间线</h2>

    </header>

    <section class="event-filters" aria-label="事件筛选">
      <div class="filter-grid">
        <label class="filter-field">
          <span>摄像头</span>
          <select v-model="streamFilter" class="select" @change="reload">
            <option value="">全部摄像头</option>
            <option v-for="camera in store.streams" :key="camera.id" :value="camera.id">{{ camera.name }}</option>
          </select>
        </label>
        <label class="filter-field">
          <span>事件类型</span>
          <select v-model="typeFilter" class="select" @change="reload">
            <option value="">全部类型</option>
            <option v-for="[type, label] in eventTypes" :key="type" :value="type">{{ label }}</option>
          </select>
        </label>
        <TimeRangePreset label="时间范围" @select-range="applyTimeRange" />
        <div class="filter-actions">
          <button type="button" class="btn" aria-label="自定义时间" :aria-expanded="showCustomRange" aria-controls="event-custom-range" @click="toggleCustomRange">自定义<span class="custom-label-suffix">时间</span></button>
          <button type="button" class="btn" :disabled="loading" @click="reload">刷新</button>
        </div>
      </div>
      <form v-show="showCustomRange" id="event-custom-range" class="custom-range" @submit.prevent="submitCustomRange">
        <label class="filter-field">
          <span>开始时间</span>
          <input v-model="draftFromTime" type="datetime-local" step="1" class="select" @input="rangeError = ''" />
        </label>
        <label class="filter-field">
          <span>结束时间</span>
          <input v-model="draftToTime" type="datetime-local" step="1" class="select" @input="rangeError = ''" />
        </label>
        <button type="submit" class="btn btn-primary">应用</button>
        <p v-if="rangeError" class="event-error" role="alert">{{ rangeError }}</p>
      </form>
      <div v-if="fromTime || toTime" class="active-time">
        <span>{{ timeRangeLabel }}</span>
        <button type="button" class="text-button" @click="applyTimeRange({ from: '', to: '' })">清除时间</button>
      </div>
    </section>

    <dl class="event-stats" aria-label="当前筛选事件统计" :aria-busy="statsLoading">
      <div><dt>事件总数</dt><dd>{{ stats?.total ?? '—' }}</dd></div>
      <div><dt>待处理</dt><dd>{{ stats?.pending ?? '—' }}</dd></div>
      <div><dt>已确认</dt><dd>{{ stats?.acked ?? '—' }}</dd></div>
      <div><dt>已标误报</dt><dd>{{ stats?.false_positive ?? '—' }}</dd></div>
      <div :class="['risk-stat', { 'risk-filter-active': highRiskOnly }]">
        <dt><button type="button" class="risk-filter" :aria-pressed="highRiskOnly" :title="highRiskOnly ? '取消高风险筛选' : '只看高风险事件'" @click="toggleHighRisk">高风险</button></dt>
        <dd>{{ stats?.high ?? '—' }}</dd>
      </div>
    </dl>

    <p v-if="statsError && statsError !== loadError" class="event-error" role="alert">{{ statsError }}</p>
    <div v-if="hasUpdates && page > 1" class="event-update" role="status">
      <span>有新的事件</span>
      <button type="button" class="btn" :disabled="loading" @click="reload">查看最新事件</button>
    </div>
    <p v-if="actionError" class="event-error" role="alert">{{ actionError }}</p>
    <p v-if="detailLoading || mediaLoading" class="action-status muted" role="status">{{ detailLoading ? '正在加载事件详情…' : '正在加载事件媒体…' }}</p>

    <section class="event-results" aria-label="告警记录">
      <div class="timeline" :aria-busy="loading">
        <p v-if="loadError" class="empty-state event-error" role="alert">{{ loadError }}</p>
        <p v-else-if="loading && !events.length" class="empty-state muted" role="status">正在加载事件…</p>
        <p v-else-if="!events.length" class="empty-state muted">{{ highRiskOnly ? '当前筛选条件下暂无高风险事件' : '当前筛选条件下暂无告警事件' }}</p>

        <article v-for="ev in events" :key="ev.id" :class="['ev-row', { 'has-snapshot': ev.snapshot_url && !failedSnapshots.has(ev.snapshot_url) }]">
          <button v-if="ev.snapshot_url && !failedSnapshots.has(ev.snapshot_url)" type="button" class="snapshot-button" aria-label="查看事件快照" :disabled="mediaLoading" @click="openMedia(ev, false)">
            <span class="snap-wrap">
              <img :key="ev.snapshot_url" :src="ev.snapshot_url" alt="" class="thumb" loading="lazy" decoding="async" @error="failedSnapshots.add(ev.snapshot_url)" />
              <span v-if="ev.bbox" class="snap-box" :class="bboxAppearance(ev.bbox_type).className" :style="snapBoxStyle(ev)" aria-hidden="true" />
            </span>
          </button>

          <div class="ev-content">
            <div class="ev-heading">
              <h3>{{ ev.rule_name || eventTypes.get(ev.event_type) || ev.event_type }}</h3>
              <span :class="['badge', `badge-${ev.severity}`]">{{ severityLabels[ev.severity] }}</span>
              <span v-if="ev.status === 'acked' || ev.status === 'confirmed'" class="badge badge-ok">已确认</span>
              <span v-else-if="ev.status === 'false_positive'" class="badge badge-low">已标误报</span>
            </div>
            <p v-if="ev.summary" class="ev-summary">{{ ev.summary }}</p>
            <p class="ev-meta muted">
              <span>{{ cameraNames.get(ev.stream_id) || ev.stream_id }}</span>
              <time>{{ formatTime(ev.occurred_at) }}</time>
              <span v-if="ev.snapshot_url ? failedSnapshots.has(ev.snapshot_url) : ev.event_type !== 'test_alert'" class="clip-status">{{ ev.snapshot_url ? '快照加载失败' : '暂无快照' }}</span>
              <span v-if="ev.clip_status === 'pending' || ev.clip_status === 'processing'" class="clip-status">片段生成中</span>
              <span v-else-if="ev.clip_status === 'failed'" class="clip-status">片段不可用</span>
            </p>
          </div>

          <div class="ev-actions">
            <div class="ev-action-group">
              <RouterLink class="btn ev-play" :to="{ path: '/playback', query: { stream_id: ev.stream_id, event_id: ev.id, time: String(ev.occurred_at) } }">定位录像</RouterLink>
              <button v-if="ev.clip_url" type="button" class="btn" aria-label="播放事件前后录像" :disabled="mediaLoading" @click="openMedia(ev, true)">片段</button>
              <button type="button" class="btn" @click="inspectEvent(ev)">详情</button>
            </div>
            <div v-if="!['acked', 'confirmed', 'false_positive'].includes(ev.status)" class="ev-action-group ev-review">
              <button type="button" class="btn" :disabled="Boolean(markingId)" @click="mark(ev.id, 'acked')">确认</button>
              <button type="button" class="btn" :disabled="Boolean(markingId)" @click="mark(ev.id, 'false_positive')">误报</button>
            </div>
          </div>
        </article>
      </div>

      <nav class="event-pagination" aria-label="事件分页">
        <label class="page-size">
          <span>每页</span>
          <select v-model.number="pageSize" class="select" aria-label="每页事件数" :disabled="loading" @change="changePageSize">
            <option :value="10">10 条</option>
            <option :value="20">20 条</option>
            <option :value="50">50 条</option>
            <option :value="100">100 条</option>
          </select>
        </label>
        <span class="page-count muted" aria-live="polite">
          第 {{ page }}<template v-if="stats"> / {{ totalPages }}</template> 页
        </span>
        <div class="page-actions">
          <button type="button" class="btn" :disabled="loading || page <= 1" @click="changePage(page - 1)">上一页</button>
          <button type="button" class="btn" :disabled="loading || !hasMore" @click="changePage(page + 1)">下一页</button>
        </div>
      </nav>
      <div class="maintenance-link"><RouterLink class="btn" to="/cleanup">历史数据清理</RouterLink></div>
    </section>

    <Teleport to="body">
      <div v-if="mediaModal" class="modal-mask" v-escape-dismiss="closeMedia" @click.self="closeMedia">
        <div class="modal-card" role="dialog" aria-modal="true" aria-label="事件媒体">
          <div class="modal-header">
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

      <div v-if="detailEv" class="modal-mask" v-escape-dismiss="closeDetail" @click.self="closeDetail">
        <div class="modal-card" role="dialog" aria-modal="true" aria-label="事件详情">
          <div class="modal-header">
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
    </Teleport>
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
const highRiskOnly = ref(false)
const eventTypes = new Map([
  ['fall', '跌倒'], ['illness', '突发不适'], ['intrusion', '入侵'], ['fire', '火情'], ['smoke', '烟雾'],
  ['cry', '哭声'], ['child_danger', '儿童危险'], ['cat_zone', '宠物禁区'], ['zone_enter', '区域进入'],
  ['zone_exit', '区域离开'], ['zone_dwell', '区域驻留'],
])
const severityLabels = { low: '低风险', medium: '中风险', high: '高风险' }
const cameraNames = computed(() => new Map(store.streams.map(camera => [camera.id, camera.name])))
const fromTime = ref('')
const toTime = ref('')
const showCustomRange = ref(false)
const draftFromTime = ref('')
const draftToTime = ref('')
const rangeError = ref('')
const timeRangeLabel = computed(() => {
  const from = fromTime.value ? formatTime(new Date(fromTime.value).getTime()) : ''
  const to = toTime.value ? formatTime(new Date(toTime.value).getTime()) : ''
  if (from && to) return `${from} 至 ${to}`
  return from ? `${from} 起` : `截至 ${to}`
})
const events = ref<BusinessEvent[]>([])
const failedSnapshots = ref(new Set<string>())
const stats = ref<EventStats | null>(null)
const page = ref(1)
const pageSize = ref(10)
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
const needsReconnectRefresh = ref(false)
const markingId = ref('')
const needsAutoRefresh = computed(() => !loading.value && !markingId.value
  && (needsReconnectRefresh.value || (page.value === 1 && hasUpdates.value)))
const mediaModal = ref<{ key: number; eventId: string; url: string; title: string; isClip?: boolean; mimeType?: string; bbox?: BusinessEvent['bbox']; bbox_type?: string; streamId?: string; startWallMs?: number; endWallMs?: number } | null>(null)
const detailEv = ref<BusinessEvent | null>(null)
let requestController: AbortController | undefined
let requestSequence = 0
let detailController: AbortController | undefined
let detailSequence = 0
let mediaController: AbortController | undefined
let mediaSequence = 0
let disposed = false
let refreshTimer: ReturnType<typeof setTimeout> | undefined
let observedEvents = new Map(store.events.map((ev) => [ev.id, ev]))

function parseTimeRange(start: string, end: string) {
  const from = start ? new Date(start).getTime() : undefined
  const to = end ? new Date(end).getTime() : undefined
  if ((from !== undefined && !Number.isFinite(from)) || (to !== undefined && !Number.isFinite(to))) throw new Error('请选择有效的起止时间。')
  if (from !== undefined && to !== undefined && from > to) throw new Error('开始时间不能晚于结束时间。')
  return { from, to }
}

function filterParams() {
  const params: Record<string, string> = {}
  if (streamFilter.value) params.stream_id = streamFilter.value
  if (typeFilter.value) params.type = typeFilter.value
  if (highRiskOnly.value) params.severity = 'high'
  const { from, to } = parseTimeRange(fromTime.value, toTime.value)
  if (from !== undefined) params.from = String(from)
  if (to !== undefined) params.to = String(to)
  return params
}

async function loadPage(target: number, refreshStats: boolean, background = false): Promise<void> {
  const sequence = ++requestSequence
  requestController?.abort()
  requestController = new AbortController()
  const signal = requestController.signal
  let params: Record<string, string>
  loadError.value = ''
  if (refreshStats) statsError.value = ''
  if (!background) {
    events.value = []
    hasMore.value = false
  }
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
    if (!background) stats.value = null
    if (target === 1) hasUpdates.value = false
    needsReconnectRefresh.value = false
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
  if (refreshStats && !loadError.value && !statsError.value && stats.value && target > lastPage) return loadPage(lastPage, false)
}

function reload() {
  failedSnapshots.value.clear()
  actionError.value = ''
  return loadPage(1, true)
}

function toggleHighRisk() {
  highRiskOnly.value = !highRiskOnly.value
  return reload()
}

function changePage(target: number) {
  if (loading.value || !Number.isInteger(target) || target < 1 || target === page.value) return
  if (target > page.value && !hasMore.value) return
  return loadPage(target, target === 1 && hasUpdates.value)
}

function changePageSize() {
  return loadPage(1, hasUpdates.value)
}

function toggleCustomRange() {
  showCustomRange.value = !showCustomRange.value
  if (showCustomRange.value) {
    draftFromTime.value = fromTime.value
    draftToTime.value = toTime.value
    rangeError.value = ''
  }
}

function submitCustomRange() {
  try {
    parseTimeRange(draftFromTime.value, draftToTime.value)
  } catch (error) {
    rangeError.value = (error as Error).message
    return
  }
  return applyTimeRange({ from: draftFromTime.value, to: draftToTime.value })
}

function applyTimeRange(range: { from: string; to: string }) {
  showCustomRange.value = false
  rangeError.value = ''
  fromTime.value = range.from
  toTime.value = range.to
  return reload()
}

onMounted(reload)
watch(() => store.sseConnected, (connected, previous) => {
  // Reconnection can miss more events than the server's small replay buffer.
  if (connected && !previous) needsReconnectRefresh.value = true
})
watch(needsAutoRefresh, needed => {
  if (!needed || refreshTimer !== undefined) return
  refreshTimer = setTimeout(() => {
    refreshTimer = undefined
    if (!disposed && needsAutoRefresh.value) void loadPage(page.value, true, true)
  }, 250)
})
onUnmounted(() => {
  disposed = true
  clearTimeout(refreshTimer)
  requestSequence++
  requestController?.abort()
  closeDetail()
  closeMedia()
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
    if (!observedEvents.has(ev.id) && (!visibleIDs.has(ev.id) || loading.value)
      && (!params.stream_id || ev.stream_id === params.stream_id)
      && (!params.type || ev.event_type === params.type)
      && (!params.severity || ev.severity === params.severity)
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
  closeMedia()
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
  closeDetail()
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
  if (markingId.value) return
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
.events-view { container: events / inline-size; }
.page-header, .modal-header { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.page-header { margin-bottom: 12px; }
.page-header h2 { margin: 0; }
.page-header .btn { padding-inline: 10px; color: var(--muted); background: transparent; font-size: 12px; }
.modal-header { margin-bottom: 12px; }
.modal-header strong { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.event-filters, .event-results { --control-height: 40px; }
.filter-grid, .custom-range { display: grid; align-items: end; gap: 8px; }
.filter-grid { grid-template-columns: repeat(2, minmax(0, 1fr)) minmax(0, 1.15fr) auto; }
.custom-range { grid-template-columns: repeat(2, minmax(0, 1fr)) auto; margin-top: 8px; padding: 8px; border: 1px solid var(--border); border-radius: 8px; background: var(--bg); }
.custom-range .event-error { grid-column: 1 / -1; margin: 0; }
.filter-field, .event-filters :deep(.time-range-preset) { display: flex; flex-direction: column; gap: 4px; min-width: 0; font-size: 12px; color: var(--muted); }
.select { min-width: 0; max-width: 100%; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 6px 9px; }
.filter-field .select, .event-filters :deep(.time-range-preset .select) { width: 100%; min-height: var(--control-height); font-size: 14px; }
.filter-actions { display: flex; align-items: center; gap: 6px; }
.filter-actions .btn, .custom-range .btn { min-height: var(--control-height); padding: 5px 10px; white-space: nowrap; font-size: 13px; }
.filter-actions [aria-expanded="true"] { border-color: var(--accent); color: #bae6fd; }
.active-time { display: flex; align-items: center; flex-wrap: wrap; gap: 2px 8px; margin-top: 6px; color: var(--muted); font-size: 12px; font-variant-numeric: tabular-nums; }
.text-button { padding: 4px 5px; border: 0; background: transparent; color: #7dd3fc; font-size: inherit; cursor: pointer; }
.text-button:hover { text-decoration: underline; }
.event-stats { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 1px; overflow: hidden; margin: 12px 0; border: 1px solid var(--border); border-radius: 9px; background: var(--border); }
.event-stats > div { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 2px 8px; min-width: 0; padding: 8px 10px; background: #142138; }
.event-stats dt { color: var(--muted); font-size: 12px; }
.event-stats dd { margin: 0; font-size: 19px; font-weight: 650; line-height: 1.35; font-variant-numeric: tabular-nums; }
.event-stats > div:nth-child(2) dd { color: #fcd34d; }
.event-stats .risk-stat { position: relative; }
.risk-stat dd { color: #fca5a5; }
.risk-filter { padding: 0; border: 0; background: transparent; color: inherit; font: inherit; cursor: pointer; }
.risk-filter::after { content: ''; position: absolute; inset: 0; }
.risk-filter:focus-visible { outline: none; }
.risk-filter:focus-visible::after { outline: 2px solid var(--accent); outline-offset: -3px; }
.event-stats .risk-stat:hover, .event-stats .risk-filter-active { background: #2a2236; }
.event-stats .risk-filter-active { box-shadow: inset 0 0 0 1px #fca5a5; }
.risk-filter-active .risk-filter { color: #fca5a5; }
.event-error { color: #fca5a5; font-size: 13px; }
.action-status { margin: 8px 0; font-size: 13px; }
.event-update { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px; margin-block: 8px; padding: 5px 9px; border: 1px solid var(--border); border-radius: 8px; background: #13263b; font-size: 13px; }
.event-update .btn { padding: 4px 9px; min-height: 30px; font-size: 12px; }
.event-results { border: 1px solid var(--border); border-radius: 10px; background: #0e192c; }
.empty-state { margin: 0; padding: 18px 12px; text-align: center; font-size: 13px; }
.ev-row { --thumb-width: 120px; --thumb-height: 68px; display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 7px 12px; padding: 9px 10px; min-width: 0; }
.ev-row + .ev-row { border-top: 1px solid var(--border); }
.ev-row:focus-within, .ev-row:hover { background: #132139; }
.ev-row.has-snapshot { grid-template-columns: var(--thumb-width) minmax(0, 1fr) auto; }
.ev-content { min-width: 0; }
.ev-heading { display: flex; align-items: center; flex-wrap: wrap; gap: 3px 6px; }
.ev-heading h3 { margin: 0; font-size: 15px; line-height: 1.3; }
.ev-heading .badge { padding: 1px 6px; font-size: 11px; white-space: nowrap; }
.ev-summary { margin: 4px 0 0; font-size: 13px; overflow-wrap: anywhere; }
.ev-meta { display: flex; flex-wrap: wrap; gap: 1px 9px; margin: 4px 0 0; font-size: 12px; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.clip-status { color: #cbd5e1; }
.ev-actions, .ev-action-group { display: flex; align-items: center; gap: 4px; }
.ev-actions { flex-direction: column; align-items: flex-end; }
.ev-action-group .btn { display: inline-flex; align-items: center; justify-content: center; min-height: 30px; border-radius: 7px; padding: 2px 8px; font-size: 12px; white-space: nowrap; }
.ev-play { border-color: #2b5470; background: #132c44; color: #bae6fd; }
.ev-review .btn { background: transparent; color: var(--muted); }
.snapshot-button { display: grid; place-items: center; width: 100%; height: var(--thumb-height); padding: 0; border: 0; border-radius: 6px; background: #070e1c; cursor: pointer; }
.snapshot-button:hover { box-shadow: 0 0 0 1px var(--accent); }
.snapshot-button:disabled { cursor: wait; }
.snap-wrap { position: relative; display: inline-block; max-width: 100%; }
.thumb { display: block; width: auto; height: auto; max-width: var(--thumb-width); max-height: var(--thumb-height); border-radius: 5px; }
.event-pagination { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 5px 8px; padding: 8px 10px; border-top: 1px solid var(--border); font-size: 12px; }
.page-size, .page-actions { display: flex; align-items: center; gap: 5px; }
.page-size { color: var(--muted); }
.page-size .select, .page-actions .btn { min-height: 34px; padding: 3px 8px; font-size: 12px; white-space: nowrap; }
.page-count { font-variant-numeric: tabular-nums; }
.snap-box { position: absolute; border: 2px solid; box-sizing: border-box; }
.snap-pet { border-color: #f59e0b; }
.snap-person { border-color: #38bdf8; }
.snap-smoke { border-color: #c4b5fd; }
.snap-fire { border-color: #f87171; }
.snap-unknown { border-color: #94a3b8; }
.snap-box > span { position: absolute; top: -18px; left: -2px; background: rgba(0,0,0,.6); color: #fff; font-size: 11px; padding: 1px 6px; border-radius: 4px; white-space: nowrap; }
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
@container events (max-width: 640px) {
  .event-stats > div { display: grid; align-content: start; gap: 1px; padding: 6px 8px; }
  .ev-row.has-snapshot { --thumb-width: 100px; --thumb-height: 57px; grid-template-columns: var(--thumb-width) minmax(0, 1fr); }
  .ev-row { grid-template-columns: minmax(0, 1fr); }
  .ev-actions { grid-column: 1 / -1; flex-direction: row; justify-content: space-between; align-items: center; flex-wrap: wrap; }
}
@container events (max-width: 500px) {
  .event-filters, .event-results { --control-height: 44px; }
  .filter-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .filter-actions { flex-wrap: wrap; }
  .filter-actions .btn { flex: 1 1 auto; padding-inline: 8px; }
  .filter-field .select, .event-filters :deep(.time-range-preset .select) { font-size: 16px; }
  .custom-range { grid-template-columns: minmax(0, 1fr) auto; }
  .custom-range .filter-field { grid-column: 1 / -1; }
  .custom-range .btn { grid-column: 2; }
  .event-stats { grid-template-columns: repeat(6, minmax(0, 1fr)); }
  .event-stats > div { grid-column: span 2; }
  .event-stats > div:nth-last-child(-n + 2) { grid-column: span 3; }
  .ev-row.has-snapshot { --thumb-width: 82px; --thumb-height: 51px; }
  .ev-row { padding: 8px; gap: 6px 8px; }
  .ev-actions, .ev-action-group { gap: 3px; }
  .ev-action-group .btn, .page-size .select, .page-actions .btn { min-height: var(--control-height); }
  .ev-action-group .btn { min-width: 44px; }
}
@container events (max-width: 305px) {
  .custom-label-suffix { display: none; }
  .event-stats dd { font-size: 18px; line-height: 1.15; }
  .ev-row.has-snapshot { --thumb-width: 68px; --thumb-height: 44px; }
  .ev-heading h3 { font-size: 14px; }
  .ev-meta { column-gap: 6px; font-size: 11px; }
  .page-count { order: -1; flex-basis: 100%; }
}
@media (max-width: 640px) { .modal-card { padding: 12px; } }
@media (pointer: coarse) {
  .event-filters, .event-results { --control-height: 44px; }
  .ev-action-group .btn, .event-update .btn, .page-size .select, .page-actions .btn { min-height: var(--control-height, 44px); }
  .ev-action-group .btn { min-width: 44px; }
  .text-button { min-height: 34px; }
}
.maintenance-link { display: flex; justify-content: flex-end; margin-top: 12px; font-size: 13px; }
</style>
