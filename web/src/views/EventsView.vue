<template>
  <div class="card events-view" :class="{ 'has-event-detail': eventId }">
    <header v-if="eventId" class="detail-header">
      <RouterLink class="btn" to="/events" @click="backToEvents">‹ 返回事件列表</RouterLink>
      <h1 ref="detailHeading" class="page-title" tabindex="-1">{{ detailEv?.visit_group ? '停留汇总' : detailEv?.record_type === 'visit' ? '停留记录详情' : '事件详情' }}</h1>
    </header>
    <header class="page-header">
      <h1 class="page-title">事件时间线</h1>
    </header>

    <section class="event-filters" aria-label="事件筛选">
      <div class="filter-grid">
        <label class="filter-field">
          <span>摄像头</span>
          <select v-model="streamFilter" class="select" @change="changeCameraFilter">
            <option value="">全部摄像头</option>
            <option v-for="camera in store.streams" :key="camera.id" :value="camera.id">{{ camera.name }}</option>
          </select>
        </label>
        <label class="filter-field">
          <span>事件类型</span>
          <select v-model="typeFilter" class="select" @change="changeEventType">
            <option value="">全部类型</option>
            <option value="rule_visit">停留记录</option>
            <option v-for="[type, label] in eventTypes" :key="type" :value="type">{{ label }}</option>
          </select>
        </label>
        <TimeRangePreset label="时间范围" :selected-minutes="presetMinutes" default-label="不限时间（默认）"
          :placeholder="presetMinutes === null && (fromTime || toTime) ? '自定义范围' : undefined"
          @select-range="applyTimeRange" @reset-range="applyTimeRange({ from: '', to: '' })" />
        <div class="filter-actions">
          <button type="button" class="btn" aria-label="自定义时间" :aria-expanded="showCustomRange" aria-controls="event-custom-range" @click="toggleCustomRange">自定义<span class="custom-label-suffix">时间</span></button>
          <button type="button" class="btn" :disabled="loading" @click="refreshRange">刷新</button>
        </div>
      </div>
      <div v-if="visitsOnly && streamFilter" class="visit-filter">
        <label class="filter-field">停留区域
          <select v-model="zoneFilter" class="select" :disabled="zonesLoading" @change="reload">
            <option value="">全部区域</option>
            <option v-if="zoneFilter && !visitZones.some(zone => zone.id === zoneFilter)" :value="zoneFilter">历史区域 · {{ zoneFilter }}</option>
            <option v-for="zone in visitZones" :key="zone.id" :value="zone.id">{{ zone.name || zone.id }}</option>
          </select>
        </label>
        <p v-if="zonesLoading" class="muted" role="status">正在读取该摄像头的标定区域…</p>
        <button v-else-if="zonesError" class="btn" type="button" @click="loadVisitZones">区域读取失败，重试</button>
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
      <p v-if="fromTime || toTime" class="active-time" role="status">当前范围 {{ timeRangeLabel }}</p>
    </section>

    <dl class="event-stats" :class="{ 'stats-with-visits': showVisitCount, 'visit-stats': visitsOnly }" aria-label="当前筛选事件统计" :aria-busy="statsLoading">
      <div><dt>{{ visitsOnly ? '停留记录' : '告警数' }}</dt><dd>{{ stats ? visitsOnly ? (stats.visit_count ?? stats.total) : stats.total - (stats.visit_count || 0) : '—' }}</dd></div>
      <div v-if="showVisitCount"><dt>{{ stats?.timeline_count != null ? '停留组' : '停留记录' }}</dt><dd>{{ shownVisitCount ?? '—' }}</dd></div>
      <template v-if="!visitsOnly">
      <div class="pending-stat"><dt>待处理</dt><dd>{{ stats?.pending ?? '—' }}</dd></div>
      <div><dt>已确认</dt><dd>{{ stats?.acked ?? '—' }}</dd></div>
      <div><dt>已标误报</dt><dd>{{ stats?.false_positive ?? '—' }}</dd></div>
      <div :class="['risk-stat', { 'risk-filter-active': highRiskOnly }]">
        <dt><button type="button" class="risk-filter" :aria-pressed="highRiskOnly" :title="highRiskOnly ? '取消高风险筛选' : '只看高风险事件'" @click="toggleHighRisk">高风险</button></dt>
        <dd>{{ stats?.high ?? '—' }}</dd>
      </div>
      </template>
    </dl>

    <p v-if="statsError && statsError !== loadError" class="event-error" role="alert">{{ statsError }}</p>
    <div v-if="hasUpdates && page > 1" class="event-update" role="status">
      <span>有新的事件</span>
      <button type="button" class="btn" :disabled="loading" @click="reload">查看最新事件</button>
    </div>
    <section class="event-results" aria-label="告警记录" :aria-busy="loading">
      <p v-if="!eventId && loadError" class="empty-state event-error" role="alert">{{ loadError }}</p>
      <p v-else-if="!eventId && loading && !events.length" class="empty-state muted" role="status">正在加载事件…</p>
      <p v-else-if="!eventId && !events.length" class="empty-state muted">{{ highRiskOnly ? '当前筛选条件下暂无高风险事件' : '当前筛选条件下暂无事件' }}</p>

      <div v-if="events.length || eventId" class="event-layout">
        <ol v-if="events.length" class="timeline" aria-label="事件列表">
          <li v-for="ev in events" :key="ev.id">
            <RouterLink class="event-item" :id="'timeline-event-' + ev.id" :to="timelineEventLink(ev)" :data-selected="ev.id === selectedEvent?.id" aria-controls="event-preview">
              <span class="ev-heading">
                <strong>{{ eventTitle(ev) }}</strong>
                <span v-if="ev.record_type === 'visit'" class="badge badge-ok">{{ ev.visit_group && ev.visit_group.count > 1 ? `停留 · ${ev.visit_group.count} 段` : '停留记录' }}</span>
                <span v-else :class="['badge', `badge-${ev.severity}`]">{{ severityLabels[ev.severity] }}</span>
                <span v-if="ev.status === 'acked' || ev.status === 'confirmed'" class="badge badge-ok">已确认</span>
                <span v-else-if="ev.status === 'false_positive'" class="badge badge-low">已标误报</span>
              </span>
              <span class="ev-meta muted">
                <span :title="cameraNames.get(ev.stream_id) || ev.stream_id">{{ cameraNames.get(ev.stream_id) || ev.stream_id }}</span>
                <time :datetime="new Date(ev.occurred_at).toISOString()">{{ formatTime(ev.occurred_at) }}</time>
              </span>
            </RouterLink>
          </li>
        </ol>

        <section v-if="selectedEvent" id="event-preview" class="event-preview" tabindex="-1" aria-labelledby="event-preview-title">
          <div class="preview-main">
            <header class="preview-header">
              <h2 id="event-preview-title">{{ eventTitle(selectedEvent) }}</h2>
              <span v-if="selectedEvent.record_type === 'visit'" class="badge badge-ok">{{ selectedEvent.visit_group && selectedEvent.visit_group.count > 1 ? '停留汇总' : '停留记录' }}</span>
              <span v-else :class="['badge', `badge-${selectedEvent.severity}`]">{{ severityLabels[selectedEvent.severity] }}</span>
              <button v-if="eventId" type="button" class="btn" :disabled="detailLoading || Boolean(markingId)" @click="inspectEvent(eventId, true)">
                {{ detailLoading ? '刷新中…' : '刷新详情' }}
              </button>
              <button v-if="snapshotKey && !playingClip" type="button" class="btn" :disabled="snapshotState !== 'ready'" @click="openSnapshot(selectedEvent)">放大</button>
            </header>
            <div class="event-context">
              <span>{{ cameraNames.get(selectedEvent.stream_id) || selectedEvent.stream_id }}</span>
              <time :datetime="new Date(selectedEvent.occurred_at).toISOString()">{{ formatTime(selectedEvent.occurred_at) }}</time>
              <span v-if="reviewLabels[selectedEvent.status]" class="badge badge-ok">{{ reviewLabels[selectedEvent.status] }}</span>
            </div>
            <p v-if="eventSummary(selectedEvent)" class="event-summary">{{ eventSummary(selectedEvent) }}</p>
            <MediaPreview v-if="playingClip && selectedEvent.clip_url" :key="selectedEvent.id"
              :src="selectedEvent.clip_url" is-clip auto-start :mime-type="selectedEvent.clip_mime_type"
              :detection-stream-id="selectedEvent.stream_id" :start-wall-ms="selectedEvent.clip_start_wall_ms"
              :end-wall-ms="selectedEvent.clip_end_wall_ms" />
            <div v-else-if="snapshotKey" class="snapshot-frame" :class="{ 'snapshot-unavailable': snapshotState === 'error' }">
              <img v-show="snapshotState === 'ready'" :key="snapshotKey" ref="snapshotImage"
                :src="eventSnapshotURL(selectedEvent)" :alt="`${eventTitle(selectedEvent)}的${selectedEvent.record_type === 'visit' ? '录像预览' : '快照'}`"
                title="双击放大" decoding="async" @dblclick="openSnapshot(selectedEvent)"
                @load="updateSnapshotState($event, 'ready')" @error="updateSnapshotState($event, 'error')" />
              <p v-if="snapshotState === 'loading'" class="empty-state muted" role="status">正在加载快照…</p>
              <p v-else-if="snapshotState === 'error'" class="empty-state muted" role="status">{{ selectedEvent.record_type === 'visit' ? '这段录像预览暂不可用，可打开完整回放查看。' : '快照加载失败，请刷新重试。' }}</p>
            </div>
            <p v-else-if="selectedEvent.record_type !== 'visit'" class="clip-status">暂无快照</p>

            <div class="ev-actions">
              <div class="ev-action-group">
                <button v-if="eventId && selectedEvent.clip_url" type="button" class="btn btn-primary" @click="playingClip = !playingClip">{{ playingClip ? '返回触发快照' : '播放事件录像' }}</button>
                <RouterLink class="btn ev-play" :to="{ path: '/playback', query: { stream_id: selectedEvent.stream_id, event_id: selectedEvent.record_type === 'visit' ? undefined : selectedEvent.id, time: String(selectedEvent.visit_group?.start_ms ?? selectedEvent.occurred_at), continuous: '1' } }">在完整回放中定位</RouterLink>
                <RouterLink v-if="!eventId" class="btn" :to="timelineEventLink(selectedEvent)">查看详情</RouterLink>
                <span v-if="selectedEvent.clip_status === 'pending' || selectedEvent.clip_status === 'processing'" class="clip-status">片段生成中</span>
                <span v-else-if="selectedEvent.clip_status === 'failed'" class="clip-status">片段不可用</span>
                <span v-else-if="eventId && selectedEvent.record_type !== 'visit' && !selectedEvent.clip_url" class="clip-status">暂无事件片段</span>
              </div>
              <div v-if="selectedEvent.record_type !== 'visit' && !['acked', 'confirmed', 'false_positive'].includes(selectedEvent.status)" class="ev-action-group ev-review">
                <button type="button" class="btn" :disabled="Boolean(markingId)" @click="mark(selectedEvent.id, 'acked')">确认事件</button>
                <button type="button" class="btn" :disabled="Boolean(markingId)" @click="mark(selectedEvent.id, 'false_positive')">标记误报</button>
              </div>
            </div>
            <p v-if="actionError" class="action-status event-error" role="alert">{{ actionError }}</p>
          </div>

          <div v-if="eventId && detailEv" class="event-evidence">
            <section v-if="!detailEv.visit_group?.visits" class="rule-evidence" aria-label="告警触发解释">
              <h2>{{ detailEv.record_type === 'visit' ? '停留规则与观测证据' : '触发规则与观测证据' }}</h2>
              <template v-if="detailEv.rule_id">
                <p><strong>{{ detailEv.rule_name || detailEv.rule_id }}</strong> · 修订 {{ detailEv.rule_version }}</p>
                <dl v-if="detailEv.trigger_evidence">
                  <template v-if="detailEv.trigger_evidence.capability"><dt>识别目标</dt><dd>{{ capabilityName(detailEv.trigger_evidence.capability) }}{{ detailEv.trigger_evidence.species === 'cat' ? ' · 猫' : detailEv.trigger_evidence.species === 'dog' ? ' · 狗' : '' }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.zone_name || detailEv.trigger_evidence.zone_id"><dt>标定区域</dt><dd>{{ detailEv.trigger_evidence.zone_name || detailEv.trigger_evidence.zone_id }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.trigger"><dt>触发条件</dt><dd>{{ triggerLabel(detailEv.trigger_evidence.trigger) }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.transition"><dt>观测变化</dt><dd>{{ transitionLabel(detailEv.trigger_evidence.transition) }}</dd></template>
                  <template v-if="detailEv.record_type !== 'visit' && detailEv.trigger_evidence.entry_wall_ms"><dt>{{ detailEv.trigger_evidence.zone_id ? '首次区内观测' : '首次在场观测' }}</dt><dd>{{ formatTime(detailEv.trigger_evidence.entry_wall_ms) }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.exit_confirmed_wall_ms"><dt>离开确认时间</dt><dd>{{ formatTime(detailEv.trigger_evidence.exit_confirmed_wall_ms) }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.frame?.wall_time_ms"><dt>判定帧</dt><dd><RouterLink :to="playbackAt(detailEv.stream_id, detailEv.trigger_evidence.frame.wall_time_ms)">定位 {{ formatTime(detailEv.trigger_evidence.frame.wall_time_ms) }}</RouterLink></dd></template>
                  <template v-if="detailEv.record_type !== 'visit' && detailEv.trigger_evidence.observed_duration_ms != null"><dt>{{ detailEv.trigger_evidence.accumulation_window_ms ? '窗口累计停留' : '估算停留时间' }}</dt><dd>{{ formatDuration(detailEv.trigger_evidence.observed_duration_ms) }}<small class="muted">（基于检测采样，包含宽限内的短遮挡）</small></dd></template>
                  <template v-if="detailEv.trigger_evidence.track_id"><dt>会话内目标</dt><dd>{{ detailEv.trigger_evidence.track_id }}<small class="muted">（仅在当前分析会话内有效）</small></dd></template>
                  <template v-if="!detailEv.trigger_evidence.observation_counts && detailEv.trigger_evidence.detection_event_ids?.length"><dt>确认观测数</dt><dd>{{ detailEv.trigger_evidence.detection_event_ids.length }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.statistics_scope"><dt>统计范围</dt><dd>{{ detailEv.trigger_evidence.statistics_scope === 'overall' ? '按整体' : '按轨迹' }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.hit_count != null"><dt>窗口命中</dt><dd>{{ formatDuration(detailEv.trigger_evidence.window_ms || 0) }}内 {{ detailEv.trigger_evidence.hit_count }} {{ triggerCounts ? '帧' : '次' }}，门槛 {{ detailEv.trigger_evidence.min_hits }} {{ triggerCounts ? '帧' : '次' }}</dd></template>
                  <template v-if="detailEv.trigger_evidence.minimum_duration_ms"><dt>停留门槛</dt><dd>{{ formatDuration(detailEv.trigger_evidence.minimum_duration_ms) }}</dd></template>
                  <template v-if="triggerCounts"><dt>有效观测</dt><dd>{{ triggerCounts.frames }} 帧<template v-if="detailEv.trigger_evidence.capability === 'PET'"> · 猫标签 {{ triggerCounts.cat }} 次 · 狗标签 {{ triggerCounts.dog }} 次 · 未记录标签 {{ triggerCounts.unknown }} 次<small class="muted">（同一帧可能包含多个物种标签）</small></template></dd></template>
                  <template v-else-if="detailEv.trigger_evidence.capability === 'PET'"><dt>物种明细</dt><dd>当时未记录分类明细</dd></template>
                  <template v-if="detailEv.trigger_evidence.cooldown_seconds != null"><dt>冷却范围</dt><dd>{{ detailEv.trigger_evidence.cooldown_scope === 'rule_entity_session' ? '按轨迹' : '共享' }} · {{ detailEv.trigger_evidence.cooldown_seconds }} 秒</dd></template>
                  <template v-if="detailEv.trigger_evidence.stable_species || detailEv.trigger_evidence.capability === 'PET' && detailEv.trigger_evidence.statistics_scope === 'track'"><dt>确认物种</dt><dd>{{ speciesName(detailEv.trigger_evidence.stable_species) }}</dd></template>
                  <template v-if="detailEv.notification_delivery?.length"><dt>通知状态</dt><dd><span v-for="(delivery, index) in detailEv.notification_delivery" :key="index">{{ delivery.channel }} {{ deliveryLabel(delivery.status) }}　</span></dd></template>
                </dl>
              </template>
              <p v-else class="muted">历史事件未记录规则版本。</p>
            </section>
            <section v-if="visitDetail" class="rule-evidence">
              <h2>{{ detailEv.record_type === 'visit' ? '访问时间' : '关联访问与后续观测' }}</h2>
              <dl>
                <template v-if="visitDetail.entry_wall_ms"><dt>开始时间</dt><dd><RouterLink :to="playbackAt(detailEv.stream_id, visitDetail.entry_wall_ms)">{{ formatTime(visitDetail.entry_wall_ms) }}</RouterLink> · {{ visitStartLabel(visitDetail.start_reason) }}</dd></template>
                <template v-if="visitDetail.exit_wall_ms"><dt>结束时间</dt><dd><RouterLink :to="playbackAt(detailEv.stream_id, visitDetail.exit_wall_ms)">{{ formatTime(visitDetail.exit_wall_ms) }}</RouterLink> · {{ visitEndLabel(visitDetail.end_reason) }}</dd></template>
                <template v-else><dt>观察状态</dt><dd>访问进行中<template v-if="visitDetail.last_observed_wall_ms"> · 最后观测 {{ formatTime(visitDetail.last_observed_wall_ms) }}</template></dd></template>
                <template v-if="visitDetail.observed_duration_ms != null"><dt>停留时长</dt><dd>{{ formatDuration(visitDetail.observed_duration_ms) }}{{ visitDetail.short_occlusion ? '（含短暂遮挡）' : '' }}</dd></template>
                <template v-if="visitDetail.same_frame && visitDetail.same_frame_targets?.length"><dt>同帧观测</dt><dd><RouterLink :to="playbackAt(detailEv.stream_id, visitDetail.same_frame.wall_time_ms)">{{ formatTime(visitDetail.same_frame.wall_time_ms) }}</RouterLink> 同时看到 {{ visitDetail.same_frame_targets.length }} 个目标</dd></template>
                <template v-if="visitDetail.track_evidence_truncated"><dt>轨迹明细</dt><dd>本次访问的轨迹明细达到保存上限，观测计数仍包含所有有效帧。</dd></template>
                <template v-for="(track, id) in visitDetail.tracks" :key="id"><dt>轨迹 {{ id }}</dt><dd>{{ formatTime(track.first.wall_time_ms) }} 至 {{ formatTime(track.last.wall_time_ms) }}<template v-if="detailEv.trigger_evidence?.capability === 'PET'"> · {{ speciesName(track.target.stable_species) }} · 猫标签 {{ track.counts.cat }} 次 · 狗标签 {{ track.counts.dog }} 次</template></dd></template>
                <template v-for="decision in visitDetail.decisions?.filter(item => item.reason === 'cooldown_active' || item.reason === 'alerts_muted')" :key="decision.wall_time_ms"><dt>{{ decision.reason === 'cooldown_active' ? '冷却抑制' : '静默抑制' }}</dt><dd>{{ formatTime(decision.wall_time_ms) }}<template v-if="decision.cooldown_until_ms"> · 冷却至 {{ formatTime(decision.cooldown_until_ms) }}</template></dd></template>
              </dl>
            </section>
            <details v-if="detailEv.visit_group?.visits?.length" class="rule-evidence visit-segments">
              <summary>查看 {{ detailEv.visit_group.count }} 段停留</summary>
              <dl>
                <template v-for="visit in detailEv.visit_group.visits" :key="visit.id">
                  <dt><RouterLink :to="eventLink(visit.id)">{{ formatTime(visit.start_ms) }}</RouterLink></dt>
                  <dd>{{ visit.active ? '访问进行中' : formatVisitDuration(visit.end_ms - visit.start_ms) }}</dd>
                </template>
              </dl>
              <p v-if="detailEv.visit_group.visits.length < detailEv.visit_group.count" class="muted">这里展示最早 100 段，可在「停留记录」筛选中逐条查看。</p>
            </details>
            <details v-if="detailEv.trigger_evidence?.segments?.length || detailEv.suppressed_visits?.length" class="rule-evidence visit-segments">
              <summary>{{ detailEv.trigger_evidence?.segments?.length ? `查看 ${detailEv.trigger_evidence.segments.length} 段累计停留` : '查看冷却期间的访问' }}</summary>
              <dl>
                <template v-for="segment in detailEv.trigger_evidence?.segments" :key="segment.visit_id"><dt>累计片段</dt><dd><RouterLink :to="eventLink(segment.visit_id)">{{ formatTime(segment.start_ms) }} 至 {{ formatTime(segment.end_ms) }}</RouterLink> · {{ formatDuration(segment.duration_ms) }}</dd></template>
                <template v-for="visit in detailEv.suppressed_visits" :key="visit.id"><dt>冷却期间的访问</dt><dd><RouterLink :to="eventLink(visit.id)">{{ formatTime(visit.start_ms) }}</RouterLink></dd></template>
              </dl>
            </details>
            <details><summary>完整事件记录</summary><pre class="detail-pre">{{ JSON.stringify(detailEv, null, 2) }}</pre></details>
          </div>
          <section v-else-if="previewEvidence" class="event-evidence rule-evidence" aria-labelledby="preview-evidence-title">
            <h2 id="preview-evidence-title">触发依据</h2>
            <dl>
              <template v-if="previewEvidence.capability"><dt>识别目标</dt><dd>{{ capabilityName(previewEvidence.capability) }}</dd></template>
              <template v-if="previewEvidence.zone_name || previewEvidence.zone_id"><dt>标定区域</dt><dd>{{ previewEvidence.zone_name || previewEvidence.zone_id }}</dd></template>
              <template v-if="previewEvidence.trigger"><dt>触发条件</dt><dd>{{ triggerLabel(previewEvidence.trigger) }}</dd></template>
              <template v-if="previewEvidence.observed_duration_ms != null">
                <dt>{{ previewEvidence.accumulation_window_ms ? '累计停留' : '估算停留' }}</dt><dd>{{ formatDuration(previewEvidence.observed_duration_ms) }}</dd>
              </template>
            </dl>
          </section>
        </section>
        <section v-else-if="eventId" class="event-preview">
          <p v-if="detailLoading" role="status">正在加载事件详情…</p>
          <template v-else-if="actionError">
            <p class="event-error" role="alert">{{ actionError }}</p>
            <button type="button" class="btn" @click="loadRoutedEvent">重试加载</button>
          </template>
        </section>
      </div>

      <div class="event-footer">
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
        <RouterLink class="btn maintenance-link" to="/cleanup">历史数据清理</RouterLink>
      </div>
    </section>

    <Teleport to="body">
      <div v-if="enlargedSnapshot" class="modal-mask" v-escape-dismiss="closeSnapshot" @click.self="closeSnapshot">
        <div class="modal-card" role="dialog" aria-modal="true" aria-label="事件媒体">
          <div class="modal-header">
            <strong>{{ enlargedSnapshot.rule_name || eventTypeName(enlargedSnapshot.event_type) }} · 快照</strong>
            <button class="btn" @click="closeSnapshot">关闭</button>
          </div>
          <MediaPreview :key="enlargedSnapshot.id" :src="eventSnapshotURL(enlargedSnapshot)" />
        </div>
      </div>

    </Teleport>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { eventLink, mobileViewport } from '../router/navigation'
import { api, type BusinessEvent, type EventStats } from '../api/client'
import MediaPreview from '../components/MediaPreview.vue'
import TimeRangePreset from '../components/TimeRangePreset.vue'
import { useButlerStore } from '../stores/butler'
import { eventTypeName, eventTypes, severityLabels } from '../utils/eventLabels'
import { recentTimeRange } from '../utils/format'

const store = useButlerStore()
const route = useRoute()
const router = useRouter()

function eventTitle(event: BusinessEvent) {
  return event.rule_name?.trim() || eventTypeName(event.event_type)
}

function eventSummary(event: BusinessEvent) {
  const summary = event.summary?.trim()
  if (event.visit_group && event.visit_group.count > 1) {
    const group = event.visit_group
    return [summary, `${group.count} 段`, `合计 ${formatVisitDuration(group.duration_ms)}`].filter(Boolean).join(' · ')
  }
  return summary === eventTitle(event) ? '' : summary
}
const eventId = computed(() => typeof route.params.eventId === 'string' ? route.params.eventId : '')
const detailHeading = ref<HTMLElement | null>(null)
const playingClip = ref(false)
const detailEv = ref<BusinessEvent | null>(null)
const reviewLabels: Record<string, string> = { acked: '已确认', confirmed: '已确认', false_positive: '已标误报' }
const browsing = store.eventListBrowsing
const streamFilter = ref(browsing?.stream || '')
const typeFilter = ref(browsing?.type || '')
const visitsOnly = computed(() => typeFilter.value === 'rule_visit')
const highRiskOnly = ref(!visitsOnly.value && Boolean(browsing?.highRisk))
const showVisitCount = computed(() => !typeFilter.value && !highRiskOnly.value)
const zoneFilter = ref(browsing?.zone || '')
const visitZones = ref<{ id: string; name: string }[]>([])
const zonesLoading = ref(false)
const zonesError = ref(false)
let zonesController: AbortController | undefined
const cameraNames = computed(() => new Map(store.streams.map(camera => [camera.id, camera.name])))
const fromTime = ref(browsing?.from || '')
const toTime = ref(browsing?.to || '')
const presetMinutes = ref(browsing?.presetMinutes ?? null)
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
const selectedEventId = ref('')
const selectedEvent = computed(() => eventId.value
  ? (detailEv.value?.id === eventId.value ? detailEv.value : undefined)
  : events.value.find(ev => ev.id === selectedEventId.value))
const visitDetail = computed(() => detailEv.value?.record_type === 'visit' ? detailEv.value.trigger_evidence : detailEv.value?.visit)
const previewEvidence = computed(() => {
  const evidence = eventId.value ? undefined : selectedEvent.value?.trigger_evidence
  if (evidence && (evidence.capability || evidence.zone_name || evidence.zone_id || evidence.trigger || evidence.observed_duration_ms != null)) return evidence
})
const triggerCounts = computed(() => detailEv.value?.trigger_evidence?.observation_counts || detailEv.value?.trigger_evidence?.counts)
const snapshotImage = ref<HTMLImageElement | null>(null)
const snapshotAttempt = ref(0)
const snapshotKey = computed(() => {
  const ev = selectedEvent.value
  return ev?.snapshot_url ? JSON.stringify([ev.id, ev.snapshot_url, snapshotAttempt.value]) : ''
})
const snapshotState = ref<'loading' | 'ready' | 'error'>('loading')
watch([snapshotKey, playingClip], () => { snapshotState.value = 'loading' })
const stats = ref<EventStats | null>(null)
const shownVisitCount = computed(() => {
  const current = stats.value
  if (!current) return undefined
  const rawVisits = current.visit_count ?? 0
  return current.timeline_count == null ? rawVisits : Math.max(0, current.timeline_count - (current.total - rawVisits))
})
const page = ref(browsing?.page || 1)
const pageSize = ref(browsing?.pageSize || 10)
const hasMore = ref(false)
const totalPages = computed(() => Math.max(1, page.value + (hasMore.value ? 1 : 0), Math.ceil((stats.value?.timeline_count ?? stats.value?.total ?? 0) / pageSize.value)))
const loading = ref(false)
const statsLoading = ref(false)
const loadError = ref('')
const actionError = ref('')
const detailLoading = ref(false)
const statsError = ref('')
const hasUpdates = ref(false)
const needsReconnectRefresh = ref(false)
const markingId = ref('')
const needsAutoRefresh = computed(() => !loading.value && !markingId.value
  && (needsReconnectRefresh.value || (page.value === 1 && hasUpdates.value)))
const enlargedSnapshot = ref<BusinessEvent | null>(null)
let requestController: AbortController | undefined
let requestSequence = 0
let detailController: AbortController | undefined
let detailSequence = 0
let disposed = false
let refreshTimer: ReturnType<typeof setTimeout> | undefined
let observedEvents = new Map(store.events.map((ev) => [ev.id, ev]))

function backToEvents(event: MouseEvent) {
  if (!event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
    && router.options.history.state.back === '/events') {
    event.preventDefault()
    router.back()
  }
}

async function loadRoutedEvent() {
  const id = eventId.value
  closeSnapshot()
  closeDetail()
  playingClip.value = false
  actionError.value = ''
  if (!id) return
  if (events.value.some(ev => ev.id === id)) selectedEventId.value = id
  const request = inspectEvent(id)
  await nextTick()
  if (id === eventId.value && window.matchMedia(mobileViewport).matches) detailHeading.value?.focus({ preventScroll: true })
  await request
}

function updateSnapshotState(event: Event, state: 'ready' | 'error') {
  if (event.currentTarget === snapshotImage.value) snapshotState.value = state
}

function parseTimeRange(start: string, end: string) {
  const from = start ? new Date(start).getTime() : undefined
  const to = end ? new Date(end).getTime() : undefined
  if ((from !== undefined && !Number.isFinite(from)) || (to !== undefined && !Number.isFinite(to))) throw new Error('请选择有效的起止时间。')
  if (from !== undefined && to !== undefined && from > to) throw new Error('开始时间不能晚于结束时间。')
  return { from, to }
}

function changeCameraFilter() {
  zoneFilter.value = ''
  return reload()
}

function changeEventType() {
  if (visitsOnly.value) highRiskOnly.value = false
  else zoneFilter.value = ''
  return reload()
}

async function loadVisitZones() {
  zonesController?.abort()
  visitZones.value = []
  zonesLoading.value = zonesError.value = false
  if (!visitsOnly.value || !streamFilter.value) return
  const controller = new AbortController()
  zonesController = controller
  zonesLoading.value = true
  try {
    const result = await api.getCalibrations(controller.signal)
    if (controller.signal.aborted) return
    const item = result.items?.find(item => item.stream_id === streamFilter.value)
    const zones = Object.values(item?.calibration?.polygons || {}).flatMap(items => Array.isArray(items) ? items : [])
    visitZones.value = zones.filter(zone => zone && typeof zone.id === 'string' && zone.id)
  } catch {
    if (!controller.signal.aborted) zonesError.value = true
  } finally {
    if (!controller.signal.aborted) zonesLoading.value = false
  }
}
watch([visitsOnly, streamFilter], loadVisitZones, { immediate: true })

function timelineEventLink(event: BusinessEvent) {
  const link = eventLink(event.id)
  if (!event.visit_group || event.visit_group.count < 2) return link
  const { from, to } = filterParams()
  return { ...link, query: { from, to } }
}

function filterParams() {
  const params: Record<string, string> = { include_visits: 'true' }
  if (!typeFilter.value && !highRiskOnly.value) params.compact_visits = 'true'
  if (streamFilter.value) params.stream_id = streamFilter.value
  if (typeFilter.value) params.type = typeFilter.value
  if (visitsOnly.value && streamFilter.value && zoneFilter.value) params.zone_id = zoneFilter.value
  if (!visitsOnly.value && highRiskOnly.value) params.severity = 'high'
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
  store.eventListBrowsing = {
    stream: streamFilter.value, type: typeFilter.value, zone: zoneFilter.value, highRisk: highRiskOnly.value,
    from: fromTime.value, to: toTime.value, presetMinutes: presetMinutes.value, page: target, pageSize: pageSize.value,
  }
  loading.value = true
  statsLoading.value = refreshStats
  if (refreshStats) {
    if (!background) stats.value = null
    if (target === 1) hasUpdates.value = false
    needsReconnectRefresh.value = false
  }
  const cachedAtRequest = new Map(store.events.map((ev) => [ev.id, ev]))
  const pageRequest = api.getEvents({ ...params, page: String(target), page_size: String(pageSize.value) }, signal)
  const statsRequest = refreshStats ? api.getEventStats(params, signal) : Promise.resolve(stats.value)
  const [pageResult, statsResult] = await Promise.allSettled([pageRequest, statsRequest])
  if (disposed || sequence !== requestSequence) return

  if (pageResult.status === 'fulfilled') {
    const concurrentUpdates = new Map(store.events.filter((ev) => ev !== cachedAtRequest.get(ev.id)).map((ev) => [ev.id, ev]))
    const nextEvents = (pageResult.value.events || []).map((ev) => mergeEventUpdate(ev, concurrentUpdates.get(ev.id)))
    if (!nextEvents.some(ev => ev.id === selectedEventId.value)) selectedEventId.value = nextEvents[0]?.id ?? ''
    events.value = nextEvents
    hasMore.value = Boolean(pageResult.value.has_more)
  } else {
    loadError.value = pageResult.reason?.message || '事件加载失败，请重试。'
  }
  if (statsResult.status === 'fulfilled') {
    stats.value = statsResult.value
  } else {
    statsError.value = statsResult.reason?.status === 404
      ? '当前服务未提供事件统计，请更新并重启 BFF 服务后刷新。'
      : statsResult.reason?.message || '事件统计加载失败，请刷新重试。'
  }
  loading.value = statsLoading.value = false
  const lastPage = Math.max(1, Math.ceil((stats.value?.timeline_count ?? stats.value?.total ?? 0) / pageSize.value))
  if (refreshStats && !loadError.value && !statsError.value && stats.value && target > lastPage) return loadPage(lastPage, false)
}

function reload() {
  if (!eventId.value) actionError.value = ''
  return loadPage(1, true)
}

function refreshRange() {
  const minutes = presetMinutes.value
  if (minutes === null) return reload()
  return applyTimeRange({ ...recentTimeRange(minutes), minutes })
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

function applyTimeRange(range: { from: string; to: string; minutes?: number }) {
  showCustomRange.value = false
  rangeError.value = ''
  presetMinutes.value = range.minutes ?? null
  fromTime.value = range.from
  toTime.value = range.to
  return reload()
}

onMounted(() => {
  void loadRoutedEvent()
  return loadPage(page.value, true)
})
watch([eventId, () => route.query?.from, () => route.query?.to], ([id], [previous]) => {
  void loadRoutedEvent()
  if (!id && previous && window.matchMedia(mobileViewport).matches) {
    void nextTick(() => document.getElementById('timeline-event-' + previous)?.focus({ preventScroll: true }))
  }
})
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
  zonesController?.abort()
  clearTimeout(refreshTimer)
  requestSequence++
  requestController?.abort()
  closeDetail()
  closeSnapshot()
})

watch(() => store.events, (updates) => {
  let params: Record<string, string>
  try { params = filterParams() } catch { return }
  const changed = updates.filter((ev) => ev !== observedEvents.get(ev.id))
  const byID = new Map(changed.map((ev) => [ev.id, ev]))
  const visibleIDs = new Set(events.value.map((ev) => ev.id))
  events.value = events.value.map((ev) => mergeEventUpdate(ev, byID.get(ev.id)))
  if (detailEv.value && byID.has(detailEv.value.id)) {
    const { id, stream_id, occurred_at } = detailEv.value
    detailEv.value = { ...mergeEventUpdate(detailEv.value, byID.get(id)), id, stream_id, occurred_at }
  }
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

async function inspectEvent(id: string, keepCurrent = false) {
  if (keepCurrent) {
    snapshotAttempt.value++
    detailSequence++
    detailController?.abort()
  } else {
    closeSnapshot()
    closeDetail()
  }
  const sequence = detailSequence
  detailController = new AbortController()
  const signal = detailController.signal
  detailLoading.value = true
  actionError.value = ''
  const cached = store.events.find(ev => ev.id === id)
  try {
    const from = route.query?.from
    const to = route.query?.to
    const range = id.startsWith('vg_') ? {
      from: typeof from === 'string' ? from : '',
      to: typeof to === 'string' ? to : '',
    } : undefined
    const detail = await api.getEventDetail(id, signal, range)
    if (detail.id !== id) throw new Error('服务返回了其他事件，请重试。')
    if (!disposed && sequence === detailSequence) {
      const incoming = store.events.find(ev => ev.id === id)
      detailEv.value = { ...mergeEventUpdate(detail, incoming === cached ? undefined : incoming),
        id: detail.id, stream_id: detail.stream_id, occurred_at: detail.occurred_at }
    }
  } catch (error: any) {
    if (!disposed && sequence === detailSequence && !signal.aborted) {
      if (error?.status === 404) detailEv.value = null
      actionError.value = eventActionError(error, '事件详情加载失败，请重试。')
    }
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

function closeSnapshot() {
  enlargedSnapshot.value = null
}

function openSnapshot(ev: BusinessEvent) {
  if (ev.snapshot_url) enlargedSnapshot.value = ev
}

function eventActionError(error: any, fallback: string) {
  if (error?.status === 404) return '事件已被删除或清理，可以返回事件列表。'
  return error?.message || fallback
}

async function mark(id: string, status: string) {
  if (markingId.value) return
  markingId.value = id
  actionError.value = ''
  try {
    await api.updateEventStatus(id, status)
    if (!disposed) {
      // A clip SSE update may contain the old status; update the shared cache too.
      store.events = store.events.map(ev => ev.id === id ? { ...ev, status } : ev)
      if (detailEv.value?.id === id) detailEv.value = { ...detailEv.value, status }
      events.value = events.value.map(ev => ev.id === id ? { ...ev, status } : ev)
      await loadPage(page.value, true, true)
    }
  } catch (error: any) {
    if (!disposed && selectedEvent.value?.id === id) actionError.value = eventActionError(error, '事件状态更新失败，请重试。')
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
function playbackAt(streamId: string, ms: number) {
  return { name: 'playback', query: { stream_id: streamId, time: String(ms), continuous: '1' } }
}

function triggerLabel(trigger: string) {
  return ({
    'presence.started': '首次出现', 'zone.visit_recorded': '记录区域停留', 'presence.accumulated_dwell': '累计停留达标',
    'zone.dwell_threshold': '连续停留达标', 'zone.entered': '确认进入', 'zone.exited': '确认离开',
    'window.count_reached': '窗口命中达标', 'detection.match': '检测匹配',
  } as Record<string, string>)[trigger] || trigger
}

function transitionLabel(value: string) {
  return ({ entry: '确认进入', exit: '确认离开', baseline: '首次有效在场观测', entered: '确认进入', exited: '确认离开', dwell_threshold: '连续驻留超时', 'zone.entered': '确认进入', 'zone.exited': '确认离开', 'zone.dwell_threshold': '连续驻留超时' } as Record<string, string>)[value] || value
}

function capabilityName(value: string) {
  return ({
    PET: '宠物', PERSON: '人员', POSE: '人体姿态', FIRE: '明火', SMOKE: '烟雾',
    CRY: '哭声', SCREAM: '尖叫', AUDIO_ALARM: '报警器声音', GLASS_BREAK: '玻璃碎裂', PET_VOCAL: '宠物叫声',
  } as Record<string, string>)[value] || value
}

function speciesName(value?: string) {
  return value === 'cat' ? '猫' : value === 'dog' ? '狗' : '物种待确认'
}
function visitStartLabel(value?: string) {
  return value === 'observed_entry' ? '观测到进入' : value === 'resumed_inside' ? '恢复观察时已在场' : '首次看到时已在场'
}
function visitEndLabel(value?: string) {
  return value === 'confirmed_exit' ? '确认出区' : value === 'confirmed_empty' ? '确认空置' : value === 'confirmed_match_absent' ? '确认无匹配目标' : '观察中断'
}
function deliveryLabel(value: string) {
  return ({ sent: '已送达', pending: '待发送', failed: '发送失败' } as Record<string, string>)[value] || value
}

function formatVisitDuration(ms: number) {
  return ms < 60000 ? `${Math.round(ms / 100) / 10} 秒` : formatDuration(ms)
}

function eventSnapshotURL(event: BusinessEvent) {
  return event.record_type === 'visit' ? event.snapshot_url || '' : alertSnapshotURL(event.id)
}

function alertSnapshotURL(id: string) {
  return `/api/events/${encodeURIComponent(id)}/snapshot`
}
</script>

<style scoped>
.events-view { container: events / inline-size; }
.page-header, .modal-header { display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px 12px; }
.page-header { margin-bottom: 18px; }
.modal-header { margin-bottom: 12px; }
.modal-header strong { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.event-filters, .event-results { --control-height: 40px; }
.visit-filter { display: flex; align-items: end; gap: 8px; flex-wrap: wrap; margin-top: 8px; }
.visit-filter label { width: min(100%, 250px); }
.visit-filter p { margin: 0; font-size: 13px; }
.rule-evidence a { color: var(--accent); text-decoration: underline; }
.filter-grid, .custom-range { display: grid; align-items: end; gap: 8px; }
.filter-grid { grid-template-columns: repeat(2, minmax(0, 240px)) minmax(0, 270px) auto; justify-content: start; }
.custom-range { grid-template-columns: repeat(2, minmax(0, 255px)) auto; justify-content: start; max-width: 640px; margin-top: 8px; padding: 8px; border: 1px solid var(--border); border-radius: var(--radius-control); background: var(--panel-alt); }
.custom-range .event-error { grid-column: 1 / -1; margin: 0; }
.filter-field, .event-filters :deep(.time-range-preset) { display: flex; flex-direction: column; gap: 4px; min-width: 0; font-size: 12px; color: var(--muted); }
.select { min-width: 0; max-width: 100%; background: var(--bg); border: 1px solid var(--border); border-radius: var(--radius-control); padding: 6px 9px; }
.filter-field .select, .event-filters :deep(.time-range-preset .select) { width: 100%; min-height: var(--control-height); font-size: 14px; }
.filter-actions { display: flex; align-items: center; gap: 6px; }
.filter-actions .btn, .custom-range .btn { min-height: var(--control-height); padding: 5px 10px; white-space: nowrap; font-size: 13px; }
.filter-actions [aria-expanded="true"] { border-color: var(--accent); color: var(--accent); }
.active-time { margin: 6px 0 0; color: var(--muted); font-size: 12px; font-variant-numeric: tabular-nums; }
.event-stats { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 8px; max-width: 1220px; margin: 16px 0; }
.event-stats.stats-with-visits { grid-template-columns: repeat(6, minmax(0, 1fr)); }
.event-stats > div { display: flex; align-items: baseline; justify-content: space-between; flex-wrap: wrap; gap: 2px 8px; min-width: 0; padding: 10px 12px; border-radius: var(--radius-control); background: var(--panel-alt); }
.event-stats dt { color: var(--muted); font-size: 12px; }
.event-stats dd { margin: 0; font-size: 19px; font-weight: 650; line-height: 1.35; font-variant-numeric: tabular-nums; }
.event-stats .pending-stat dd { color: var(--warn); }
.event-stats.visit-stats { grid-template-columns: minmax(0, 1fr); width: min(100%, 280px); }
.event-stats.visit-stats > div { grid-column: auto; }
.event-stats .risk-stat { position: relative; }
.risk-stat dd { color: var(--danger); }
.risk-filter { padding: 0; border: 0; background: transparent; color: inherit; font: inherit; cursor: pointer; }
.risk-filter::after { content: ''; position: absolute; inset: 0; }
.risk-filter:focus-visible { outline: none; }
.risk-filter:focus-visible::after { outline: 2px solid var(--accent); outline-offset: -3px; }
.event-stats .risk-stat:hover, .event-stats .risk-filter-active { background: var(--danger-bg); }
.event-stats .risk-filter-active { box-shadow: inset 0 0 0 1px var(--danger); }
.risk-filter-active .risk-filter { color: var(--danger); }
.event-error { color: var(--danger); font-size: 13px; }
.action-status { margin: 0; font-size: 13px; }
.event-update { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px; margin-block: 8px; padding: 5px 9px; border: 1px solid var(--border); border-radius: 8px; background: var(--selected); font-size: 13px; }
.event-update .btn { padding: 4px 9px; min-height: 30px; font-size: 12px; }
.event-results { border: 1px solid var(--border); border-radius: var(--radius-card); background: var(--panel); }
.empty-state { margin: 0; padding: 18px 12px; text-align: center; font-size: 13px; }
.event-layout { display: grid; grid-template-columns: clamp(210px, 24%, 320px) minmax(0, 1fr); gap: 12px; align-items: start; padding: 12px; }
.timeline { min-width: 0; max-height: clamp(420px, 61svh, 760px); overflow: auto; list-style: none; margin: 0; padding: 4px; border: 1px solid var(--border); border-radius: var(--radius-inner); background: var(--panel); }
.timeline li + li { border-top: 1px solid var(--border); }
.event-item {
  display: grid; gap: 2px; min-width: 0; min-height: 44px; align-content: center; padding: 6px 10px; border-radius: var(--radius-control);
  color: inherit; touch-action: manipulation;
}
.visit-segments summary { cursor: pointer; }
.visit-segments[open] summary { margin-bottom: 8px; }
.event-item:hover, .event-item[data-selected="true"] { background: var(--selected); }
.event-item[data-selected="true"] .ev-heading strong { color: var(--accent); }
.event-item:focus-visible { outline-offset: -3px; }
.ev-heading { display: flex; align-items: center; flex-wrap: wrap; gap: 3px 6px; overflow-wrap: anywhere; }
.ev-heading strong { font-size: 14px; line-height: 1.3; }
.ev-heading .badge { padding: 1px 6px; font-size: 11px; white-space: nowrap; }
.ev-meta { display: flex; gap: 4px; min-width: 0; font-size: 12px; font-variant-numeric: tabular-nums; white-space: nowrap; }
.ev-meta > span { min-width: 0; overflow: hidden; text-overflow: ellipsis; }
.event-preview { display: grid; gap: 10px; min-width: 0; padding: 12px; border: 1px solid var(--border); border-radius: var(--radius-inner); background: var(--panel); scroll-margin-top: 12px; }
.preview-main, .event-evidence { display: grid; gap: 10px; min-width: 0; align-content: start; }
.event-evidence { align-self: start; }
.event-evidence.rule-evidence h2 { margin: 0; }
.event-preview:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.preview-header, .ev-actions, .ev-action-group { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; }
.ev-actions { justify-content: flex-start; gap: 6px 16px; }
.preview-header { min-height: 34px; }
.preview-header h2 { margin: 0; font-size: 17px; overflow-wrap: anywhere; }
.snapshot-frame { display: grid; place-items: center; aspect-ratio: 16 / 9; max-height: clamp(320px, 55svh, 780px); overflow: hidden; border-radius: var(--radius-control); background: var(--media-background); }
.snapshot-frame .muted { color: var(--media-text); }
.snapshot-frame .event-error { color: #FFA79D; }
.snapshot-frame.snapshot-unavailable { aspect-ratio: auto; min-height: 80px; background: var(--panel-alt); }
.snapshot-frame.snapshot-unavailable .muted { color: var(--muted); }
.snapshot-frame.snapshot-unavailable .event-error { color: var(--danger); }
.snapshot-frame img { display: block; width: 100%; height: 100%; min-height: 0; object-fit: contain; cursor: zoom-in; }
.clip-status { margin: 0; color: var(--muted); font-size: 12px; }
.event-preview .btn { display: inline-flex; align-items: center; justify-content: center; min-height: 34px; border-radius: 7px; padding: 3px 9px; font-size: 12px; white-space: nowrap; }
.ev-play { border-color: var(--border); background: var(--selected); color: var(--accent); }
.ev-review .btn { background: transparent; color: var(--muted); }
.event-footer { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 6px 12px; padding: 8px 10px; border-top: 1px solid var(--border); }
.event-pagination { display: flex; align-items: center; flex-wrap: wrap; gap: 5px 12px; font-size: 12px; }
.page-size, .page-actions { display: flex; align-items: center; gap: 5px; }
.page-size { color: var(--muted); }
.page-size .select, .page-actions .btn { min-height: 34px; padding: 3px 8px; font-size: 12px; white-space: nowrap; }
.page-count { font-variant-numeric: tabular-nums; }
.modal-mask {
  --modal-pad-top: max(12px, env(safe-area-inset-top, 0px));
  --modal-pad-bottom: max(12px, env(safe-area-inset-bottom, 0px));
  position: fixed; inset: 0; background: var(--modal-overlay); display: flex; align-items: center; justify-content: center; z-index: 120;
  padding: var(--modal-pad-top) max(12px, env(safe-area-inset-right, 0px)) var(--modal-pad-bottom) max(12px, env(safe-area-inset-left, 0px));
}
.modal-card { background: var(--panel); border: 1px solid var(--border); border-radius: 12px; padding: 16px; width: min(720px, 100%); min-width: 0; max-height: calc(100vh - var(--modal-pad-top) - var(--modal-pad-bottom)); max-height: calc(100dvh - var(--modal-pad-top) - var(--modal-pad-bottom)); overflow-y: auto; overscroll-behavior: contain; }
.detail-pre { background: var(--bg); padding: 12px; border-radius: 8px; font-size: 12px; overflow: auto; max-height: 60vh; white-space: pre-wrap; overflow-wrap: anywhere; }
.rule-evidence { padding: 14px; background: var(--panel-alt); border-radius: 8px; font-size: 13px; }
.rule-evidence h2 { margin: 0 0 10px; font-size: 15px; }
.rule-evidence dl { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 10px 16px; margin: 8px 0 0; }
.rule-evidence dt { color: var(--muted); }
.rule-evidence dd { margin: 0; overflow-wrap: anywhere; }
@container events (min-width: 1300px) {
  .event-preview:has(.event-evidence) { grid-template-columns: minmax(0, 3fr) minmax(270px, 2fr); gap: 16px; }
}
@container events (max-width: 640px) {
  .event-stats > div { display: grid; align-content: start; gap: 1px; padding: 6px 8px; }
}
@container events (max-width: 500px) {
  .event-filters, .event-results { --control-height: 44px; }
  .filter-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .filter-actions { flex-wrap: wrap; }
  .filter-actions .btn { flex: 1 1 auto; padding-inline: 8px; }
  .filter-field .select, .event-filters :deep(.time-range-preset .select) { font-size: 16px; }
  .custom-range { grid-template-columns: minmax(0, 1fr) auto; justify-content: stretch; }
  .custom-range .filter-field { grid-column: 1 / -1; }
  .custom-range .btn { grid-column: 2; }
  .event-stats { grid-template-columns: repeat(6, minmax(0, 1fr)); }
  .event-stats:not(.visit-stats) > div { grid-column: span 2; }
  .event-stats:not(.stats-with-visits, .visit-stats) > div:nth-last-child(-n + 2) { grid-column: span 3; }
  .event-layout { padding: 8px; gap: 8px; }
  .event-preview { padding: 8px; }
  .event-preview .btn, .page-size .select, .page-actions .btn { min-height: var(--control-height); }
  .event-preview .btn { min-width: 44px; font-size: 14px; }
}
@container events (max-width: 305px) {
  .custom-label-suffix { display: none; }
  .event-stats dd { font-size: 18px; line-height: 1.15; }
  .page-count { order: -1; flex-basis: 100%; }
}
@media (max-width: 760px), (orientation: landscape) and (max-height: 500px) and (pointer: coarse) {
  .event-layout { grid-template-columns: minmax(0, 1fr); }
  .timeline { max-height: none; }
  .events-view:not(.has-event-detail) .event-preview,
  .has-event-detail :is(.page-header, .event-filters, .event-stats, .event-update, .timeline, .event-pagination, .maintenance-link) { display: none; }
  .has-event-detail .event-results { border: 0; background: transparent; }
  .has-event-detail .event-layout { padding: 0; }
}
.detail-header { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; margin-bottom: 14px; }
.has-event-detail .page-header { display: none; }
.detail-header h1:focus { outline: none; }
.event-context { color: var(--muted); display: flex; gap: 6px 12px; flex-wrap: wrap; font-size: 13px; }
.event-summary { margin: 0; overflow-wrap: anywhere; }
.event-layout:has(.event-preview:only-child) { grid-template-columns: minmax(0, 1fr); }
@media (max-width: 640px) { .modal-card { padding: 12px; } }
@media (pointer: coarse) {
  .event-filters, .event-results { --control-height: 44px; }
  .event-preview .btn, .event-update .btn, .page-size .select, .page-actions .btn { min-height: var(--control-height, 44px); }
  .event-preview .btn { min-width: 44px; }
}
.maintenance-link { display: inline-flex; align-items: center; font-size: 13px; }
</style>
