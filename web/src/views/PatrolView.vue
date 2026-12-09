<template>
  <div class="patrol-page">
    <header class="page-header patrol-header page-toolbar">
      <h1 id="patrol-title" class="page-title">智能巡视</h1>
      <div v-if="cameras.length" class="page-actions">
        <CameraPicker :cameras="cameras" :selected-id="streamId" label="选择巡视摄像头" @select="select" />
        <RouterLink v-if="streamId" :to="{ name: 'live', query: { stream_id: streamId } }" class="btn">查看实时监控</RouterLink>
        <button class="btn btn-primary" type="button" :disabled="busy || loading || !saved || dirty" @click="start">立即巡视</button>
      </div>
    </header>
    <p v-if="!cameras.length && !loading && !error" class="card history-empty muted">暂无已启用的米家摄像头。</p>
    <p v-if="error" class="patrol-error" role="alert">{{ error }}</p>
    <section v-if="streamId" class="card patrol-card plan-card" aria-labelledby="patrol-plan-title">
      <header class="patrol-header">
        <div>
          <h2 id="patrol-plan-title">巡视计划</h2>
          <p v-if="loading" class="muted" role="status">正在读取巡视配置…</p>
          <p v-else-if="saved" class="muted">
            {{ saved.points.length }} 个巡视点位 · 看护位 {{ saved.home.name }} ·
            {{ saved.enabled ? `下次 ${clock(saved.next_at)}` : '定时关闭' }} · {{ comparisonLabel(saved.comparison_mode) }}
            <span v-if="dirty && !planOpen"> · 有未保存的修改</span>
          </p>
          <p v-else class="muted">尚未设置巡视点位和看护位。</p>
        </div>
        <button class="btn" type="button" :aria-expanded="planOpen" aria-controls="patrol-plan-editor"
          :disabled="loading" @click="togglePlan">{{ planOpen ? '收起设置' : saved ? '编辑计划' : '设置计划' }}</button>
      </header>
      <p v-if="notice" class="muted" role="status">{{ notice }}</p>
      <div v-if="planOpen && !loading" id="patrol-plan-editor">
          <p v-if="catalogue && !catalogue.can_goto" class="muted">{{ catalogue.message || '当前摄像头没有可用的预置位。' }}</p>
          <p v-if="saved?.provider_binding && catalogue?.binding && saved.provider_binding !== catalogue.binding" class="muted">
            预置位接入已变化。请核对点位，保存后重新确认视角。
          </p>
          <p v-if="presetError" class="muted">{{ presetError }}
            <button class="btn" type="button" @click="loadPresets(streamId)">重试</button>
          </p>
          <form @submit.prevent="save">
            <div class="plan-controls">
              <label><span>看护位</span>
                <select class="select" :value="available(draft.home) ? draft.home.token : ''" required @change="setHome(($event.target as HTMLSelectElement).value)">
                  <option v-if="!draft.home.token || available(draft.home)" value="">选择看护位</option>
                  <option v-if="draft.home.token && !available(draft.home)" value="">{{ draft.home.name }}（待重新绑定）</option>
                  <option v-for="p in catalogue?.presets || []" :key="p.token" :value="p.token">{{ p.name }}</option>
                </select>
              </label>
              <label><span>执行间隔（秒）</span><input v-model.number="draft.interval_seconds" class="input" type="number" min="60" max="604800" required /></label>
              <label><span>停稳等待（秒）</span><input v-model.number="draft.settle_seconds" class="input" type="number" min="1" max="15" required /></label>
              <label><span>对比依据</span>
                <select v-model="draft.comparison_mode" class="select">
                  <option value="latest">上一次有效照片</option>
                  <option value="fixed">固定标准图</option>
                </select>
              </label>
              <label class="enabled-check"><input v-model="draft.enabled" type="checkbox" /> 定时巡视</label>
            </div>
            <p class="muted">{{ draft.comparison_mode === 'fixed' ? '始终使用该点位首次确认的标准图。重新确认取景可更换标准图。' : '使用该点位最近一次视角已核验的有效照片。失败的轮次会跳过。' }}</p>
            <details v-if="draft.home.view_ref" class="watch-preview">
              <summary>已确认的看护位照片</summary>
              <PatrolPhoto :reference="draft.home.view_ref" description="已确认的看护位" />
              <button class="btn" type="button" @click="resetReference(draft.home)">重新确认看护位</button>
            </details>
            <div class="points-heading">
              <h3>巡视点位</h3>
              <button class="btn" type="button" :disabled="draft.points.length >= 12 || !catalogue?.can_goto" @click="addPoint">添加点位</button>
            </div>
            <ol class="point-list">
              <li v-for="(point, index) in draft.points" :key="point.key" class="point-card">
                <div class="point-row">
                  <label><span class="sr-only">第 {{ index + 1 }} 个预置位</span>
                    <select class="select" :value="available(point) ? point.token : ''" required @change="setPoint(index, ($event.target as HTMLSelectElement).value)">
                      <option v-if="!point.token || available(point)" value="">选择预置位</option>
                      <option v-if="point.token && !available(point)" value="">{{ point.name }}（待重新绑定）</option>
                      <option v-for="p in catalogue?.presets || []" :key="p.token" :value="p.token"
                        :disabled="draft.points.some(other => other !== point && other.token === p.token)">{{ p.name }}</option>
                    </select>
                  </label>
                  <label><span class="sr-only">模型复核问题</span>
                    <select v-model="point.question" class="select">
                      <option value="">关闭模型复核</option>
                      <option value="new_object">有新增物品吗</option>
                      <option value="removed_object">有物品消失吗</option>
                      <option value="door_changed">门的开合有变化吗</option>
                    </select>
                  </label>
                  <div class="row">
                    <button class="btn" type="button" :disabled="index === 0" :aria-label="`上移点位 ${index + 1}`" @click="movePoint(index, -1)">上移</button>
                    <button class="btn" type="button" :disabled="index === draft.points.length - 1" :aria-label="`下移点位 ${index + 1}`" @click="movePoint(index, 1)">下移</button>
                    <button class="btn" type="button" :aria-label="`移除点位 ${index + 1}`" @click="draft.points.splice(index, 1)">移除</button>
                  </div>
                </div>
                <details>
                  <summary>{{ point.region ? '已设置关注区域' : '关注区域 · 整幅画面' }}</summary>
                  <div class="roi-editor">
                    <div v-if="point.view_ref">
                      <PatrolPhoto :reference="point.view_ref" :description="`${point.name} 的关注区域`" :region="point.region"
                        editable @region="point.region = $event" />
                      <p class="muted">在照片上拖动框选关注区域。</p>
                    </div>
                    <p v-else class="muted">试跑并确认视角后，可以在照片上框选。</p>
                    <div class="row">
                      <button v-if="point.region" class="btn" type="button" @click="point.region = undefined">使用整幅画面</button>
                      <button v-if="point.view_ref" class="btn" type="button" @click="resetReference(point)">重新确认取景</button>
                    </div>
                  </div>
                </details>
              </li>
            </ol>
            <p v-if="!draft.points.length" class="muted">添加摄像头已有的预置位，并按巡视顺序排列。</p>
            <div class="row plan-actions">
              <button class="btn" type="submit" :disabled="busy || !draft.home.token || !draft.points.length">保存计划</button>
              <button v-if="saved?.enabled" class="btn" type="button" :disabled="busy" @click="disableSchedule">停用定时</button>
              <span v-if="saved && dirty" class="muted">保存编辑后可试跑。</span>
            </div>
          </form>
      </div>
    </section>

    <section v-if="streamId" class="card patrol-card history-card" aria-labelledby="patrol-history">
      <header class="patrol-header history-header">
        <h2 id="patrol-history">巡视记录</h2>
        <label><span class="sr-only">筛选巡视记录</span>
          <select v-model="filter" class="select" @change="changeFilter">
            <option value="">全部轮次</option><option value="changed">有变化</option>
            <option value="failed">有异常</option><option value="return_pending">归位待确认</option>
          </select>
        </label>
      </header>
      <p v-if="historyError" class="patrol-error" role="alert">{{ historyError }}</p>
      <p v-if="historyLoading && !history.length" class="history-empty muted" role="status">正在读取巡视记录…</p>
      <p v-else-if="!history.length && !historyError" class="history-empty muted">暂无符合条件的巡视记录。</p>
      <div v-if="history.length" class="history-layout">
        <div class="history-rail">
          <ol class="history-list" aria-label="巡视轮次">
            <li v-for="item in history" :key="item.run_id">
              <button class="history-item" type="button" :aria-pressed="selectedRunId === item.run_id"
                @click="chooseRun(item.run_id)">
                <span class="history-item-top">
                  <time :datetime="iso(item.created_at)">{{ shortClock(item.created_at) }}</time>
                  <span class="history-trigger">{{ item.trigger === 'manual' ? '手动' : '定时' }}</span>
                </span>
                <span class="history-outcome" :data-tone="outcome(item).tone">{{ outcome(item).text }}</span>
                <span class="history-return muted">
                  {{ returnLabel(item.return_state) }}<template v-if="counts(item).changed && counts(item).failed"> · {{ counts(item).failed }} 个点位有异常</template>
                </span>
              </button>
            </li>
          </ol>
          <button v-if="nextCursor" class="btn history-more" type="button" :disabled="historyLoading"
            @click="loadHistory(true)">加载更多</button>
        </div>

        <div ref="historyDetail" class="history-detail" tabindex="-1" aria-label="巡视轮次详情" :aria-busy="detailLoading">
          <p v-if="detailLoading && !run" class="history-empty muted" role="status">正在读取轮次详情…</p>
          <article v-else-if="run" class="run-detail">
            <header class="detail-header">
              <div>
                <time class="muted" :datetime="iso(run.created_at)">{{ clock(run.created_at) }}</time>
                <h3 aria-live="polite">{{ outcome(run).text }}</h3>
                <p v-if="run.phase === 'capturing' && run.current_ordinal >= 0" class="muted" aria-live="polite">
                  正在采集 {{ run.plan.points[run.current_ordinal]?.name }}
                </p>
                <p v-else-if="run.reason" class="muted">{{ label(run.reason) }}</p>
              </div>
              <button v-if="run.phase !== 'done'" class="btn" type="button" :disabled="busy || run.stop_requested || run.phase === 'returning'" @click="stop">
                {{ run.stop_requested ? '正在停止' : '停止并归位' }}
              </button>
            </header>
            <dl class="run-summary" aria-label="本轮结果">
              <div><dt>已拍摄</dt><dd>{{ counts(run).captured }} <small>/ {{ run.plan.points.length }} 个点位</small></dd></div>
              <div><dt>有变化</dt><dd :data-tone="counts(run).changed ? 'changed' : undefined">{{ counts(run).changed }} <small>个点位</small></dd></div>
              <div><dt>归位</dt><dd :data-tone="returnTone(run.return_state)">{{ returnLabel(run.return_state) }}</dd></div>
            </dl>
            <p v-if="run.calibration_state && run.calibration_state !== 'not_configured'" class="muted">{{ label(run.calibration_state) }}</p>
            <p v-if="analysisPending" class="muted" role="status">
              {{ counts(run).pending ? '图像对比仍在后台处理。' : '模型复核仍在后台处理。' }}
            </p>
            <div v-if="orderedPoints.length" class="point-tabs" role="group" aria-label="查看点位照片">
              <button v-for="point in orderedPoints" :key="point.ordinal" type="button" class="point-tab"
                :aria-pressed="selectedPoint?.ordinal === point.ordinal" @click="pointOrdinal = point.ordinal">
                <strong>{{ point.ordinal < 0 ? '看护位' : position(point)?.name }}</strong>
                <small :data-tone="pointTone(point)">{{ verdict(point) }}</small>
              </button>
            </div>
            <section v-if="selectedPoint" class="point-evidence" aria-labelledby="point-detail-title">
              <div class="detail-header">
                <div>
                  <h4 id="point-detail-title">{{ selectedPoint.ordinal < 0 ? '看护位照片' : (position(selectedPoint)?.name || '点位照片') }}</h4>
                  <p class="muted">
                    <span v-if="selectedPoint.ordinal < 0">{{ position(selectedPoint)?.name }} · </span>
                    {{ verdict(selectedPoint) }}
                    <span v-if="selectedPoint.reason && selectedPoint.reason !== 'position_unconfirmed'"> · {{ label(selectedPoint.reason) }}</span>
                    <span v-if="selectedPoint.reason === 'position_unconfirmed' && selectedPoint.comparison.reason"> · {{ label(selectedPoint.comparison.reason) }}</span>
                    <span v-if="selectedPoint.vision_state === 'changed'"> · 变化面积 {{ formatArea(selectedPoint.comparison.area_ratio) }}</span>
                  </p>
                </div>
                <button v-if="needsViewConfirmation(selectedPoint) && run.phase === 'done' && selectedPoint.image_ref && !selectedPoint.image_expired && run.reason !== 'manual_takeover'"
                  class="btn btn-primary" type="button" :disabled="busy || !currentReference(selectedPoint)" @click="confirmView(selectedPoint)">
                  {{ selectedPoint.vision_state === 'unclear' ? '确认并保存备用视角' : selectedPoint.ordinal === -1 ? '确认是看护位' : '确认视角并建立参考' }}
                </button>
              </div>
              <p v-if="selectedPoint.vision_state === 'awaiting_confirmation'" class="muted">核对照片与预置位的实际取景后再确认。</p>
              <p v-else-if="needsViewConfirmation(selectedPoint)" class="muted">照片已保存。只有确认两张照片确实是同一预置位时，才将本次照片保存为备用视角。固定标准图仍使用首次确认的照片。</p>
              <div v-if="selectedPhotos.length" class="evidence-grid" :class="{ 'evidence-pair': selectedPhotos.length > 1 }">
                <figure v-for="photo in selectedPhotos" :key="photo.side">
                  <figcaption>
                    <strong>{{ photo.title }}</strong>
                    <time v-if="photo.at" :datetime="iso(photo.at)">{{ clock(photo.at) }}</time>
                  </figcaption>
                  <PatrolPhoto :reference="photo.reference" :expired="photo.expired" :description="photo.title"
                    :boxes="photo.boxes" :zoom-label="selectedPhotos.length > 1 ? '放大对比' : '放大'" @open="openPhotos" />
                </figure>
              </div>
              <p v-if="showModel(selectedPoint)" class="muted">
                模型复核 · {{ modelLabel(selectedPoint) }}
                <span v-if="selectedPoint.model.runtime_ms"> · 推理 {{ (selectedPoint.model.runtime_ms / 1000).toFixed(1) }} 秒</span>
              </p>
            </section>
          </article>
          <p v-else class="history-empty muted">选择左侧轮次，查看点位和照片。</p>
        </div>
      </div>
    </section>
    <dialog ref="photoDialog" class="patrol-dialog" aria-labelledby="patrol-photo-title"
      @click.self="photoDialog?.close()" @close="photoPreview = undefined">
      <div v-if="photoPreview">
        <header class="patrol-header">
          <h2 id="patrol-photo-title">{{ photoPreview.title }}</h2>
          <button class="btn" type="button" autofocus @click="photoDialog?.close()">关闭</button>
        </header>
        <div class="evidence-grid" :class="{ 'evidence-pair': photoPreview.photos.length > 1 }">
          <figure v-for="photo in photoPreview.photos" :key="photo.side">
            <figcaption class="photo-caption">
              <div>
                <strong>{{ photo.title }}</strong>
                <time v-if="photo.at" :datetime="iso(photo.at)">{{ clock(photo.at) }}</time>
              </div>
              <a v-if="photo.reference && !photo.expired" :href="patrolAPI.image(photo.reference)"
                :aria-label="`打开原图 · ${photo.title}`" target="_blank" rel="noopener">打开原图</a>
            </figcaption>
            <PatrolPhoto :reference="photo.reference" :expired="photo.expired" :description="photo.title" :boxes="photo.boxes" />
          </figure>
        </div>
      </div>
    </dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref } from 'vue'
import CameraPicker from '../components/CameraPicker.vue'
import PatrolPhoto from '../components/PatrolPhoto.vue'
import { useButlerStore } from '../stores/butler'
import { xiaomiPresetsAPI, type XiaomiPresetResult } from '../api/xiaomiPresets'
import { patrolAPI, patrolLabels, type PatrolBox, type PatrolPlan, type PatrolPoint, type PatrolPosition, type PatrolRun, type PatrolRunSummary } from '../api/patrol'

type Draft = Omit<PatrolPlan, 'points'> & { points: (PatrolPosition & { key: number })[] }
type PhotoEvidence = {
  side: 'reference' | 'current'
  title: string
  reference?: string
  expired?: boolean
  at?: number
  boxes?: PatrolBox[]
}
const store = useButlerStore()
const cameras = computed(() => store.streams.filter(camera => camera.enabled && camera.internal_rtsp_url.startsWith('xiaomi://')))
const streamId = ref('')
const catalogue = ref<XiaomiPresetResult>()
const saved = ref<PatrolPlan | null>(null)
const draft = ref<Draft>(newDraft(null))
const run = ref<PatrolRun>()
const photoDialog = ref<HTMLDialogElement>()
const photoPreview = ref<{ title: string; photos: PhotoEvidence[] }>()
const history = ref<PatrolRun[]>([])
const selectedRunId = ref('')
const pointOrdinal = ref<number | null>(null)
const historyDetail = ref<HTMLElement>()
const historyLoading = ref(false)
const detailLoading = ref(false)
const planOpen = ref(false)
const filter = ref('')
const nextCursor = ref('')
const busy = ref(false)
const loading = ref(true)
const error = ref('')
const presetError = ref('')
const historyError = ref('')
const notice = ref('')
let disposed = false
let timer: ReturnType<typeof setTimeout> | undefined
let presetRequest: AbortController | undefined
let requestKey = ''
let selection = 0
let followLatest = true
let expandedHistory = false
let viewRequest = 0
let historyRequest = 0
let pointKey = 0

function blank() { return { provider: '', token: '', name: '', question: '' } }
function newDraft(plan: PatrolPlan | null): Draft {
  return plan ? { ...plan, comparison_mode: plan.comparison_mode || 'latest', home: {...plan.home}, points: plan.points.map(point => ({...point, question: point.question || '', key: ++pointKey})) }
    : { revision: 0, enabled: false, interval_seconds: 900, settle_seconds: 3, comparison_mode: 'latest', next_at: 0, home: blank(), points: [] }
}
function planBody(): PatrolPlan {
  return { ...draft.value, points: draft.value.points.map(({key, ...rest}) => rest) }
}
const dirty = computed(() => {
  if (!saved.value) return true
  const normalized = (plan: PatrolPlan) => [
    plan.enabled, plan.interval_seconds, plan.settle_seconds, plan.comparison_mode || 'latest',
    ...[plan.home, ...plan.points].map(p => [p.token, p.provider, p.question || '', p.region ?? null, !!p.reset_reference]),
  ]
  return JSON.stringify(normalized(planBody())) !== JSON.stringify(normalized(saved.value))
})
const orderedPoints = computed(() => [...(run.value?.points || [])].sort((a, b) => (a.ordinal < 0 ? 99 : a.ordinal) - (b.ordinal < 0 ? 99 : b.ordinal)))
const selectedPoint = computed(() => {
  const points = orderedPoints.value
  return points.find(point => point.ordinal === pointOrdinal.value)
    ?? points.find(point => point.vision_state === 'changed')
    ?? points.find(point => point.vision_state === 'awaiting_confirmation')
    ?? points.find(point => point.capture_state === 'failed')
    ?? points[0]
})
const emptySummary: PatrolRunSummary = {
  captured: 0, changed: 0, unchanged: 0, references: 0, failed: 0, skipped: 0,
  awaiting_confirmation: 0, pending: 0, review_pending: 0,
}
function counts(item: PatrolRun): PatrolRunSummary {
  return item.summary ?? emptySummary
}
const analysisPending = computed(() => run.value?.phase === 'done' && (
  counts(run.value).pending > 0 || counts(run.value).review_pending > 0 ||
  orderedPoints.value.some(point => point.vision_state === 'pending' || point.model_state === 'pending')
))
const label = (value: string) => patrolLabels[value] || value
function returnLabel(value: string) {
  if (value === 'pending') return '尚未归位'
  if (value === 'verified') return '已归位'
  if (value === 'confirmed_by_user') return '已确认归位'
  if (value === 'awaiting_confirmation') return '归位待确认'
  return label(value)
}
function returnTone(value: string) {
  if (value === 'verified' || value === 'confirmed_by_user') return 'clear'
  if (value === 'unconfirmed' || value === 'awaiting_confirmation' || value === 'manual_override') return 'attention'
  return undefined
}
function outcome(item: PatrolRun) {
  const summary = counts(item)
  if (item.phase !== 'done') return { text: label(item.phase), tone: 'pending' }
  if (summary.changed) return { text: `${summary.changed} 个点位有变化`, tone: 'changed' }
  if (summary.failed) return { text: `${summary.failed} 个点位有异常`, tone: 'attention' }
  if (summary.pending) return { text: '正在对比照片', tone: 'pending' }
  if (summary.awaiting_confirmation) return { text: '待确认参考图', tone: 'attention' }
  if (summary.references) return { text: '已建立参考图', tone: 'clear' }
  if (summary.unchanged) return { text: '无明显变化', tone: 'clear' }
  return { text: item.reason ? label(item.reason) : label(item.phase), tone: '' }
}
const clock = (value?: number) => value ? new Date(value).toLocaleString('zh-CN', { hour12: false }) : '—'
const shortClock = (value: number) => new Date(value).toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
const iso = (value?: number) => value ? new Date(value).toISOString() : undefined
const comparisonLabel = (mode?: string) => mode === 'fixed' ? '固定标准图' : '上一次有效照片'
const selectedPhotos = computed<PhotoEvidence[]>(() => {
  const point = selectedPoint.value
  if (!point || !(point.previous_ref || point.image_ref)) return []
  const photos: PhotoEvidence[] = []
  if (point.previous_ref) {
    photos.push({
      side: 'reference',
      title: point.reason === 'position_unconfirmed' ? '视角核验底图' : comparisonLabel(run.value?.plan.comparison_mode),
      reference: point.previous_ref,
      expired: point.previous_expired,
      at: point.previous_at,
      boxes: point.comparison.previous_boxes,
    })
  }
  photos.push({
    side: 'current',
    title: point.vision_state === 'reference' ? '已建立的参考图' : '本次照片',
    reference: point.image_ref,
    expired: point.image_expired,
    at: point.frame.captured_at,
    boxes: point.comparison.boxes,
  })
  return photos
})
async function openPhotos() {
  const point = selectedPoint.value
  const photos = selectedPhotos.value
  if (!point || !photos.length || photoDialog.value?.open) return
  const name = point.ordinal < 0 ? '看护位' : position(point)?.name
  const title = photos.length > 1 ? '照片对比' : '巡视照片'
  photoPreview.value = { title: name ? `${name} · ${title}` : title, photos }
  await nextTick()
  photoDialog.value?.showModal()
}
const formatArea = (ratio: number) => ratio > 0 && ratio < .001 ? '< 0.1%' : `${(ratio * 100).toFixed(1)}%`
const message = (cause: unknown) => cause instanceof Error ? cause.message : '请求失败，请重试。'
const position = (point: PatrolPoint) => point.ordinal < 0 ? run.value?.plan.home : run.value?.plan.points[point.ordinal]
function currentReference(point: PatrolPoint) {
  const version = position(point)?.reference_version
  return version && (point.ordinal < 0 ? saved.value?.home.reference_version === version
    : saved.value?.points.some(p => p.reference_version === version))
}
function verdict(point: PatrolPoint) {
  if (point.reason === 'position_unconfirmed' && point.vision_state !== 'awaiting_confirmation') {
    return point.capture_state === 'captured' ? '已拍摄 · 视角待核验' : label(point.reason)
  }
  if (point.capture_state === 'failed') return '拍摄失败'
  return ['pending', 'failed', 'skipped'].includes(point.capture_state)
    ? label(point.capture_state) : label(point.vision_state)
}
function needsViewConfirmation(point: PatrolPoint) {
  return point.vision_state === 'awaiting_confirmation' ||
    (point.vision_state === 'unclear' && point.reason === 'position_unconfirmed' &&
      ['infrared_switch', 'alignment_failed'].includes(point.comparison.reason || ''))
}
function pointTone(point: PatrolPoint) {
  if (point.vision_state === 'changed') return 'changed'
  if (point.vision_state === 'unchanged' || point.vision_state === 'reference' || point.vision_state === 'verified') return 'clear'
  if (['failed', 'unclear', 'awaiting_confirmation'].includes(point.vision_state) || point.capture_state === 'failed') return 'attention'
  return undefined
}
function modelLabel(point: PatrolPoint) {
  if (point.model_state !== 'done') return point.model.reason ? label(point.model.reason) : label(point.model_state)
  if (point.model.answer === 'unclear') return '无法判断'
  const name = position(point)?.question === 'removed_object' ? '物品消失' : position(point)?.question === 'door_changed' ? '门的开合变化' : '新增物品'
  return point.model.answer === 'yes' ? `疑似${name}` : `未确认${name}`
}
function showModel(point: PatrolPoint) {
  return point.model_state !== 'off' && !(point.model_state === 'skipped' && ['no_change', 'no_reference'].includes(point.model.reason ?? ''))
}
function available(point: PatrolPosition) {
  return point.provider === catalogue.value?.provider && catalogue.value?.presets.some(p => p.token === point.token)
}
function fromToken(token: string): PatrolPosition {
  const entry = catalogue.value?.presets.find(p => p.token === token)
  return entry ? { provider: catalogue.value!.provider, token, name: entry.name, question: '' } : blank()
}
function setHome(token: string) { draft.value.home = fromToken(token) }
function setPoint(index: number, token: string) {
  draft.value.points[index] = { ...fromToken(token), key: draft.value.points[index].key }
}
function addPoint() { draft.value.points.push({...blank(), key: ++pointKey}) }
function movePoint(index: number, delta: number) {
  const [point] = draft.value.points.splice(index, 1)
  draft.value.points.splice(index + delta, 0, point)
}
function resetReference(point: PatrolPosition) {
  point.reset_reference = true
  point.view_ref = undefined
}
async function loadPresets(id: string) {
  presetRequest?.abort()
  const controller = new AbortController()
  presetRequest = controller
  presetError.value = ''
  try {
    const result = await xiaomiPresetsAPI.list(id, controller.signal)
    if (!controller.signal.aborted && id === streamId.value) catalogue.value = result
  } catch (cause) {
    if (!controller.signal.aborted && id === streamId.value) presetError.value = message(cause)
  }
}
async function select(id: string) {
  if (id === streamId.value || busy.value) return
  streamId.value = id
  const current = ++selection
  ++viewRequest
  followLatest = true
  expandedHistory = false
  requestKey = ''
  loading.value = true
  error.value = ''
  notice.value = ''
  catalogue.value = undefined
  history.value = []
  selectedRunId.value = ''
  pointOrdinal.value = null
  planOpen.value = false
  detailLoading.value = false
  nextCursor.value = ''
  run.value = undefined
  saved.value = null
  draft.value = newDraft(null)
  filter.value = ''
  presetRequest?.abort()
  presetError.value = ''
  void loadHistory(false, true)
  try {
    const response = await patrolAPI.plan(id)
    if (current !== selection || disposed) return
    saved.value = response.plan
    draft.value = newDraft(response.plan)
    if (!response.plan) {
      planOpen.value = true
      void loadPresets(id)
    }
  } catch (cause) {
    if (current === selection && !disposed) error.value = message(cause)
  } finally {
    if (current === selection && !disposed) loading.value = false
  }
}
function togglePlan() {
  planOpen.value = !planOpen.value
  if (planOpen.value && !catalogue.value) void loadPresets(streamId.value)
}
function changeFilter() {
  ++viewRequest
  history.value = []
  nextCursor.value = ''
  run.value = undefined
  selectedRunId.value = ''
  pointOrdinal.value = null
  detailLoading.value = false
  followLatest = !filter.value
  void loadHistory(false, true)
}
async function loadHistory(append: boolean, follow = false) {
  if (append && (!nextCursor.value || historyLoading.value)) return
  expandedHistory = append
  const id = streamId.value
  const current = ++historyRequest
  historyLoading.value = true
  try {
    const result = await patrolAPI.history(id, filter.value, append ? nextCursor.value : '')
    if (disposed || id !== streamId.value || current !== historyRequest) return
    historyError.value = ''
    history.value = append ? [...history.value, ...result.runs] : result.runs
    nextCursor.value = result.next_cursor
    const latest = result.runs[0]
    if (follow && latest && selectedRunId.value !== latest.run_id && (followLatest || !selectedRunId.value)) {
      await openRun(latest.run_id)
    }
  } catch (cause) {
    if (!disposed && id === streamId.value && current === historyRequest) historyError.value = message(cause)
  } finally {
    if (!disposed && current === historyRequest) historyLoading.value = false
  }
}
function setRun(detail: PatrolRun) {
  run.value = detail
  const row = history.value.find(item => item.run_id === detail.run_id)
  if (row) {
    Object.assign(row, {
      phase: detail.phase, reason: detail.reason, return_state: detail.return_state,
      summary: detail.summary,
    })
  }
}
async function openRun(runId: string) {
  const current = ++viewRequest
  const id = streamId.value
  if (selectedRunId.value !== runId) {
    run.value = undefined
    pointOrdinal.value = null
    selectedRunId.value = runId
  }
  if (!run.value) detailLoading.value = true
  try {
    const detail = await patrolAPI.detail(id, runId)
    if (!disposed && viewRequest === current && streamId.value === id) setRun(detail)
  } catch (cause) {
    if (!disposed && viewRequest === current && streamId.value === id) {
      historyError.value = message(cause)
      if (!run.value) selectedRunId.value = ''
    }
  } finally {
    if (!disposed && viewRequest === current) detailLoading.value = false
  }
}
async function chooseRun(runId: string) {
  if (busy.value) return
  followLatest = false
  await openRun(runId)
  if (selectedRunId.value !== runId) return
  await nextTick()
  if (matchMedia('(max-width: 960px)').matches) historyDetail.value?.focus()
}
async function action(work: () => Promise<void>, panel = 'plan') {
  if (busy.value) return
  busy.value = true
  if (panel === 'plan') error.value = ''
  else historyError.value = ''
  notice.value = ''
  try { await work() }
  catch (cause) {
    if (panel === 'plan') error.value = message(cause)
    else historyError.value = message(cause)
  } finally { busy.value = false }
}
function save() {
  return action(async () => {
    const body = planBody()
    const result = await patrolAPI.save(streamId.value, body)
    requestKey = ''
    saved.value = result.plan
    draft.value = newDraft(result.plan)
    notice.value = '计划已保存。'
  })
}
function disableSchedule() {
  return action(async () => {
    if (!saved.value) return
    const result = await patrolAPI.save(streamId.value, { ...saved.value, enabled: false })
    saved.value = result.plan
    draft.value = newDraft(result.plan)
    notice.value = '已停用定时巡视。'
  })
}
function start() {
  return action(async () => {
    if (!requestKey) requestKey = Array.from(crypto.getRandomValues(new Uint8Array(16)), v => v.toString(16).padStart(2, '0')).join('')
    const result = await patrolAPI.run(streamId.value, requestKey)
    requestKey = ''
    filter.value = ''
    followLatest = true
    await openRun(result.run_id)
    await loadHistory(false)
  })
}
function stop() {
  if (!run.value) return
  const id = run.value.run_id
  return action(async () => {
    ++viewRequest
    setRun(await patrolAPI.stop(streamId.value, id))
  }, 'history')
}
function confirmView(point: PatrolPoint) {
  if (!run.value) return
  const id = run.value.run_id
  return action(async () => {
    ++viewRequest
    setRun(await patrolAPI.confirm(streamId.value, id, point.ordinal))
    const current = await patrolAPI.plan(streamId.value)
    if (!dirty.value) draft.value = newDraft(current.plan)
    saved.value = current.plan
  }, 'history')
}
let pollCount = 0
async function poll() {
  if (disposed) return
  if (streamId.value && !busy.value && !loading.value) {
    if (run.value && (run.value.phase !== 'done' || analysisPending.value)) await openRun(run.value.run_id)
    if (++pollCount % 3 === 0) {
      if (!expandedHistory && !historyLoading.value) await loadHistory(false, followLatest && !filter.value)
      const id = streamId.value
      try {
        const response = await patrolAPI.plan(id)
        if (!disposed && streamId.value === id && !busy.value && response.plan && saved.value?.revision === response.plan.revision) {
          saved.value.next_at = response.plan.next_at
        }
      } catch { /* A later poll refreshes the schedule. */ }
    }
  }
  if (!disposed) timer = setTimeout(poll, 2000)
}
onMounted(async () => {
  try {
    await store.loadStreams()
    if (!disposed && cameras.value[0]) await select(cameras.value[0].id)
  } catch (cause) {
    if (!disposed) error.value = message(cause)
  } finally {
    if (!disposed) {
      loading.value = false
      timer = setTimeout(poll, 2000)
    }
  }
})
onUnmounted(() => {
  disposed = true
  presetRequest?.abort()
  clearTimeout(timer)
})
</script>

<style scoped>
.patrol-dialog {
  width: min(1680px, calc(100% - 24px)); max-height: calc(100dvh - 24px);
  box-sizing: border-box; padding: clamp(10px, 2vw, 20px);
  border: 1px solid var(--border); border-radius: 10px; background: var(--panel); color: var(--text);
}
.patrol-dialog::backdrop { background: #000b; }
.patrol-dialog .patrol-header { flex-wrap: wrap; gap: 10px; margin-bottom: 10px; }
.patrol-dialog h2 { margin: 0 auto 0 0; font-size: 18px; }
.patrol-dialog .evidence-grid { gap: 12px; }
.patrol-dialog .evidence-grid:not(.evidence-pair) { max-width: 1100px; margin-inline: auto; }
.photo-caption { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: baseline; gap: 4px 10px; }
.photo-caption time { display: block; }
.photo-caption a { font-size: .85rem; }
.patrol-page { display: grid; gap: 16px; }
.patrol-card { padding: clamp(14px, 2vw, 24px); min-width: 0; }
.page-toolbar { margin: 0; }
.patrol-header, .points-heading, .detail-header, .page-actions {
  display: flex; gap: 12px; align-items: center; justify-content: space-between; flex-wrap: wrap;
}
.page-actions { justify-content: flex-start; }
.patrol-card :is(h2,h3,h4,p) { margin: 0; }
.plan-card h2, .history-header h2 { font-size: 1.15rem; }
.plan-card p, .detail-header p, .point-evidence > p { margin-top: 5px; }
.plan-controls, .point-row { display: flex; align-items: end; flex-wrap: wrap; gap: 12px; }
.plan-controls { margin: 16px 0; }
.plan-controls label:not(.enabled-check) { display: grid; gap: 4px; }
.plan-controls input[type=number] { width: 110px; }
.select, .input {
  min-height: 40px; border: 1px solid var(--border); border-radius: 8px;
  background: var(--panel-alt); padding: 6px 10px;
}
.sr-only {
  position: absolute; width: 1px; height: 1px; padding: 0; overflow: hidden;
  white-space: nowrap; clip-path: inset(50%);
}
.enabled-check, .plan-actions { min-height: 36px; align-items: center; }
.watch-preview, .roi-editor { max-width: 620px; }
.watch-preview .btn, .roi-editor .row { margin-top: 8px; }
.points-heading { margin-top: 14px; }
.point-list { display: grid; gap: 8px; margin: 8px 0 14px; padding-left: 24px; }
.point-card { border: 1px solid var(--border); border-radius: 8px; padding: 12px; }
details { margin: 8px 0; }
details summary { cursor: pointer; }
details[open] summary { margin-bottom: 8px; }

.history-card { --patrol-changed: var(--warn); --patrol-attention: var(--danger); --patrol-clear: var(--ok); --patrol-pending: var(--accent); }
.history-header { margin-bottom: 14px; }
.history-layout { display: grid; grid-template-columns: minmax(190px, 245px) minmax(0, 1fr); gap: 16px; align-items: start; }
.history-rail { display: grid; min-width: 0; gap: 8px; }
.history-list { display: grid; gap: 6px; list-style: none; padding: 0 4px 0 0; margin: 0; max-height: 540px; overflow: auto; }
.history-item {
  display: grid; gap: 4px; width: 100%; min-width: 0; padding: 10px 12px; text-align: left;
  border: 1px solid var(--border); border-radius: 8px; background: var(--panel); color: inherit; cursor: pointer;
}
.history-item:hover, .point-tab:hover { border-color: var(--accent); }
.history-item[aria-pressed=true] { border-color: var(--accent); background: var(--selected); box-shadow: inset 3px 0 var(--accent); }
.history-item-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; font-size: .84rem; }
.history-item-top time { font-variant-numeric: tabular-nums; }
.history-trigger, .history-return { font-size: .76rem; color: var(--muted); }
.history-outcome { font-size: .9rem; font-weight: 650; }
.history-more { justify-self: start; }
.history-empty { padding: 12px; }
.history-detail { min-width: 0; scroll-margin-top: 14px; }
.history-detail:focus-visible { outline: 2px solid var(--accent); outline-offset: 4px; border-radius: 8px; }
.run-detail { display: grid; gap: 12px; min-width: 0; }
.detail-header { align-items: start; }
.detail-header time { display: block; margin: 0 0 3px; font-size: .84rem; }
.detail-header h3 { font-size: clamp(1.1rem, 2vw, 1.4rem); }
.run-summary {
  display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); margin: 0;
  background: var(--panel); border: 1px solid var(--border); border-radius: 8px;
}
.run-summary > div { padding: 9px 12px; min-width: 0; }
.run-summary > div + div { border-left: 1px solid var(--border); }
.run-summary dt { color: var(--muted); font-size: .79rem; }
.run-summary dd { margin: 3px 0 0; font-weight: 700; overflow-wrap: anywhere; }
.run-summary dd small { font-size: .74rem; font-weight: 400; color: var(--muted); }
[data-tone='changed'] { color: var(--patrol-changed); }
[data-tone='attention'] { color: var(--patrol-attention); }
[data-tone='clear'] { color: var(--patrol-clear); }
[data-tone='pending'] { color: var(--patrol-pending); }

.point-tabs { display: flex; gap: 6px; flex-wrap: wrap; }
.point-tab {
  display: grid; justify-items: start; gap: 3px; padding: 7px 10px; text-align: left;
  border: 1px solid var(--border); border-radius: 7px; color: inherit; background: var(--panel); cursor: pointer;
}
.point-tab[aria-pressed=true] { background: var(--selected); border-color: var(--accent); }
.point-tab small { font-size: .74rem; }
.point-tab small:not([data-tone]) { color: var(--muted); }
.point-evidence { display: grid; gap: 8px; padding: 12px; border: 1px solid var(--border); border-radius: 8px; min-width: 0; }
.evidence-grid { display: grid; grid-template-columns: minmax(0, 1fr); align-items: start; gap: 10px; }
.evidence-grid:not(.evidence-pair) { max-width: 690px; }
.evidence-pair { grid-template-columns: repeat(2, minmax(0, 1fr)); }
figure { display: grid; gap: 5px; margin: 0; min-width: 0; }
figcaption { display: grid; gap: 2px; }
figcaption time { color: var(--muted); font-size: .78rem; }
.patrol-error { color: var(--danger); }
@media (max-width: 960px) {
  .history-layout { grid-template-columns: minmax(0, 1fr); }
  .history-list { max-height: 220px; }
  .history-detail { border-top: 1px solid var(--border); padding-top: 12px; }
}
@media (max-width: 540px) {
  .evidence-pair { grid-template-columns: minmax(0, 1fr); }
  .run-summary > div { padding: 7px; }
  .run-summary dd small { display: block; }
}
</style>
