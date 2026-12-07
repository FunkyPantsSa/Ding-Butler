<template>
  <div class="rules-view">
    <header class="page-heading">
      <h2>自定义规则</h2>
      <div class="actions"><button class="btn" :disabled="loading || busy" @click="load">刷新</button><button class="btn btn-primary" :disabled="loading || !!loadError || busy || saving" @click="openNew()">＋ 新建规则</button></div>
    </header>
    <p v-if="loadError" class="error" role="alert">{{ loadError }}</p>
    <p v-if="actionError" class="error" role="alert">{{ actionError }}</p>
    <p v-if="message" class="success" role="status">{{ message }}</p>
    <details class="card templates"><summary>从常用场景新建</summary><div class="actions">
      <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openSofa">猫咪待在沙发</button>
<button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.entered')">猫进入区域</button><button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.exited')">猫离开与计时</button><button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.dwell_threshold')">区域连续驻留</button><button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('window.count_reached')">火焰窗口确认</button></div></details>
    <section>
      <div class="list-heading"><h3>我的规则</h3><label class="muted"><input v-model="enabledOnly" type="checkbox" /> 只显示已启用</label></div>
      <p v-if="loading" class="card muted" role="status">正在加载告警规则…</p>
      <p v-else-if="!visibleRules.length" class="card empty">{{ enabledOnly ? '没有已启用的自定义规则。' : '还没有自定义规则，点击「新建规则」或选择常用场景。' }}</p>
      <div class="rule-list"><article v-for="rule in visibleRules" :key="rule.id" class="card rule-card">
        <div class="list-heading"><div><h4>{{ rule.definition.name }}</h4><small class="muted">修订 {{ rule.revision }} · {{ streamNames(rule.definition.scope.stream_ids) }}</small></div><span :class="['badge', rule.definition.enabled ? (rule.runtime_status === 'available' || rule.runtime_status === 'active' ? 'badge-ok' : 'badge-medium') : 'badge-neutral']">{{ rule.definition.enabled ? statusLabel(rule.runtime_status) : '已停用' }}</span></div>
        <p>{{ rule.summary }}</p><p v-if="rule.reason" class="warning">{{ rule.reason }}</p>
        <div class="actions">
          <button class="btn" :disabled="busy || loading || saving" @click="openEdit(rule)">编辑</button>
          <button class="btn" :disabled="busy || loading || saving" @click="toggleRule(rule)">{{ rule.definition.enabled ? '停用' : '启用' }}</button>
          <details><summary>更多操作</summary><div class="actions">
            <button class="btn" :disabled="busy || loading || saving" @click="openSimulation(rule)">历史试运行</button>
            <button class="btn" :disabled="busy || loading || saving" @click="copyRule(rule)">复制</button>
            <button class="btn" :disabled="busy || loading || saving" @click="archiveTarget = rule">归档</button>
          </div></details>
        </div>
      </article></div>
    </section>
    <details class="card quiet-panel" @toggle="loadQuietWhenOpened">
      <summary>每日静默时段 <small class="muted">{{ quietSummary }}</small></summary>
      <form class="fields" @submit.prevent="saveQuiet">
        <label>全部摄像头<select class="input" v-model="quiet.mode" :disabled="!quietLoaded || quietBusy"><option value="off">关闭静默</option><option value="pause_analysis">暂停分析，继续录像</option><option value="mute_alerts">保留分析，仅暂停告警</option></select></label>
        <template v-if="quiet.mode !== 'off'"><label>开始（北京时间）<input class="input" :disabled="quietBusy" type="time" v-model="quiet.start" required /></label><label>结束（可跨午夜）<input class="input" :disabled="quietBusy" type="time" v-model="quiet.end" required /></label></template>
        <button class="btn" :disabled="!quietLoaded || quietBusy">保存静默设置</button>
      </form>
      <p v-if="quietMessage" role="status">{{ quietMessage }}</p>
    </details>
    <details class="card capability-panel"><summary>识别能力状态</summary><div class="capabilities"><div v-for="item in capabilities" :key="item.id"><strong>{{ item.label }}</strong><span>{{ statusLabel(item.status) }}</span><small v-if="item.reason">{{ item.reason }}</small></div></div></details>
    <details class="card builtin-list"><summary>内置规则与默认模板（{{ builtinRules.length }}）</summary><RouterLink class="btn" to="/alerts">管理内置告警参数</RouterLink><div v-for="rule in builtinRules" :key="rule.id" class="builtin-row"><div><strong>{{ rule.definition.name }}</strong><p class="muted">{{ rule.summary }}</p><small v-if="rule.reason" class="warning">{{ rule.reason }}</small></div><span class="badge badge-neutral">{{ rule.definition.enabled ? statusLabel(rule.runtime_status) : '已停用' }}</span><button class="btn" :disabled="busy || loading || saving" @click="toggleRule(rule)">{{ rule.definition.enabled ? '停用' : '启用' }}</button></div></details>

    <section v-if="editing" ref="editor" class="card rule-editor" tabindex="-1" aria-labelledby="rule-editor-title">
      <div class="list-heading"><h3 id="rule-editor-title" tabindex="-1">{{ editingId ? '编辑规则' : '新建规则' }}</h3><button class="btn" :disabled="saving" @click="closeEditor">关闭</button></div>
      <form @submit.prevent="saveRule">
        <fieldset :disabled="saving"><legend>观察什么</legend><div class="fields">
          <label for="rule-name">规则名称<input id="rule-name" v-model="draft.name" class="input" required maxlength="100" /></label>
          <label for="rule-stream">摄像头<select id="rule-stream" v-model="draft.streamId" class="input" required @change="changeStream"><option value="" disabled>请选择摄像头</option><option v-for="stream in streams" :key="stream.id" :value="stream.id">{{ stream.name || stream.id }}</option></select></label>
          <label for="rule-capability">识别能力<select id="rule-capability" v-model="draft.capability" class="input" @change="changeCapability"><option v-for="item in capabilities" :key="item.id" :value="item.id">{{ item.label }} · {{ statusLabel(item.status) }}</option></select></label>
          <label v-if="draft.capability === 'PET'" for="rule-species">宠物类别<select id="rule-species" v-model="draft.species" class="input"><option value="">猫与狗</option><option value="cat">仅猫</option><option value="dog">仅狗</option></select></label>
          <label for="rule-trigger">触发方式<select id="rule-trigger" v-model="draft.trigger" class="input"><option value="detection.match">检测匹配</option><option value="window.count_reached">窗口内累计命中</option><template v-if="selectedCapability?.supports.includes('zone_transition')"><option value="zone.entered">确认进入区域</option><option value="zone.exited">确认离开区域</option><option value="zone.dwell_threshold">区域连续驻留超时</option></template><option v-if="draft.capability === 'POSE'" value="attribute.threshold">姿态属性阈值</option></select></label>
          <label v-if="isZone || selectedCapability?.spatial" for="rule-zone">已标定区域<select id="rule-zone" v-model="draft.zoneId" class="input" :required="isZone || sofaPreset"><option value="">{{ isZone || sofaPreset ? '请选择区域' : '全部画面（不限定区域）' }}</option><option v-for="zone in selectedZones" :key="zone.id" :value="zone.id">{{ zone.name }}</option></select><small><RouterLink to="/calibration">前往区域标定</RouterLink></small></label>
          <template v-if="draft.trigger === 'attribute.threshold'"><label for="rule-attribute">属性<select id="rule-attribute" v-model="draft.attribute" class="input"><option value="lying_sec">躺卧时间（秒）</option><option value="still_sec">静止时间（秒）</option><option value="energy">动作能量（0–1）</option><option value="stgcn_prob">跌倒复核分数（0–1）</option></select></label><label for="rule-attribute-operator">比较方式<select id="rule-attribute-operator" v-model="draft.attributeOperator" class="input"><option value="gte">大于或等于</option><option value="gt">大于</option><option value="lte">小于或等于</option><option value="lt">小于</option><option value="eq">等于</option></select></label><label for="rule-attribute-value">属性阈值<input id="rule-attribute-value" v-model.number="draft.attributeValue" class="input" type="number" min="0" max="86400" step="any" /></label></template>
          </div><p v-if="sourceDefinition && sourceDefinition.scope.stream_ids.length > 1" class="muted">完整摄像头范围：{{ streamNames(sourceDefinition.scope.stream_ids) }}。选择另一摄像头后，范围将改为仅该摄像头。</p><p v-if="sourceDefinition?.scope.modes && sourceDefinition.scope.modes.length > 1" class="muted">当前规则包含多种模式：{{ sourceDefinition.scope.modes.join('、') }}。选择另一模式将替换这一范围。</p><p v-if="selectedCapability?.reason" class="warning">{{ selectedCapability.reason }}</p></fieldset>
        <fieldset v-if="draft.trigger==='window.count_reached' || draft.trigger==='zone.dwell_threshold'" :disabled="saving"><legend>何时提醒</legend><div class="fields">
          <label v-if="draft.trigger==='window.count_reached'" for="window-duration">滚动窗口（秒）<input id="window-duration" v-model.number="draft.windowSeconds" class="input" type="number" min="0.1" max="3600" step="0.001" /></label><label v-if="draft.trigger==='window.count_reached'" for="window-hits">最少命中次数<input id="window-hits" v-model.number="draft.minHits" class="input" type="number" min="1" max="1000" /></label>
          <label v-if="draft.trigger === 'zone.dwell_threshold'" for="dwell-duration">连续驻留阈值（秒）<input id="dwell-duration" v-model.number="draft.durationSeconds" class="input" type="number" min="0.1" max="86400" step="0.001" required /></label>
        </div></fieldset>
        <fieldset :disabled="saving"><legend>提醒方式</legend><div class="fields">
          <label for="rule-severity">告警等级<select id="rule-severity" v-model="draft.severity" class="input"><option value="low">低</option><option value="medium">中</option><option value="high">高</option></select></label>
          <label for="rule-cooldown">冷却时间（秒）<input id="rule-cooldown" v-model.number="draft.cooldownSeconds" class="input" type="number" min="0" max="86400" /><small class="muted">{{ draft.cooldownScope === 'rule_entity_session' ? '仅限同一跟踪目标，重新识别后单独计时。' : (draft.cooldownScope === 'once_per_visit' || (!draft.cooldownScope && isZone)) ? '每次区域访问单独计时。' : draft.cooldownScope === 'rule_zone' ? '同一区域共享冷却。' : '同一摄像头共享冷却，重新识别后仍有效。' }}</small><small v-if="draft.trigger === 'zone.dwell_threshold'" class="muted">冷却后，仍在区内的目标会在下一次有效观测时重新判断。</small></label>
          <label for="rule-enabled" class="checkbox-field"><input id="rule-enabled" v-model="draft.enabled" type="checkbox" /> 保存后启用</label>
        </div></fieldset>
        <details class="advanced"><summary>高级设置</summary><fieldset :disabled="saving"><legend>筛选、时段与重复提醒</legend><div class="fields">
          <label for="rule-description">说明（可选）<input id="rule-description" v-model="draft.description" class="input" maxlength="1000" /></label>
          <label for="rule-confidence-inherit" class="checkbox-field"><input id="rule-confidence-inherit" v-model="draft.inheritConfidence" type="checkbox" /> 继承全局置信度门槛</label>
          <label for="rule-confidence">最低置信度<input id="rule-confidence" v-model.number="draft.confidence" :disabled="draft.inheritConfidence" class="input" type="number" :min="confidenceFloor" max="1" step="any" /><small class="muted">不能低于全局接收门槛 {{ confidenceFloor }}</small></label>
          <label v-if="draft.capability === 'POSE'" for="rule-posture">姿态筛选<select id="rule-posture" v-model="draft.posture" class="input"><option value="">任意姿态</option><option value="stand">站立</option><option value="sit">坐姿</option><option value="lie">躺卧</option></select></label>
          <template v-if="draft.capability === 'PERSON' || draft.capability === 'POSE'"><label for="rule-is-child">儿童属性筛选<select id="rule-is-child" v-model="draft.isChild" class="input"><option value="">不限定</option><option value="true">检测器标记为儿童</option><option value="false">检测器标记为非儿童</option></select></label><label v-if="draft.capability === 'PERSON'" for="rule-moved">移动状态<select id="rule-moved" v-model="draft.moved" class="input"><option value="">不限定</option><option value="true">已检测到移动</option><option value="false">未检测到移动</option></select></label><label v-if="draft.capability === 'POSE'" for="rule-fall-candidate">跌倒候选<select id="rule-fall-candidate" v-model="draft.fallCandidate" class="input"><option value="">不限定</option><option value="true">存在跌倒候选</option><option value="false">无跌倒候选</option></select></label></template>
          <label v-if="isZone" for="inside-hits">进入连续确认次数<input id="inside-hits" v-model.number="draft.insideHits" class="input" type="number" min="1" max="20" /></label>
          <label v-if="isZone" for="outside-hits">离开连续确认次数<input id="outside-hits" v-model.number="draft.outsideHits" class="input" type="number" min="1" max="20" /></label>
          <label v-if="isZone" for="lost-grace">短遮挡宽限（秒）<input id="lost-grace" v-model.number="draft.graceSeconds" class="input" type="number" min="0.1" max="60" step="0.001" /></label>
          <label v-if="isZone" for="max-gap">连续观测最大间隔（秒）<input id="max-gap" v-model.number="draft.gapSeconds" class="input" type="number" min="0.1" max="60" step="0.001" /></label>
          <label v-if="draft.trigger === 'zone.dwell_threshold'" for="dwell-repeat">重复提醒间隔（秒）<input id="dwell-repeat" v-model.number="draft.repeatSeconds" class="input" type="number" min="0" max="86400" /><small class="muted">0 表示每次访问仅提醒一次。</small></label>
          <label v-if="draft.trigger==='window.count_reached'" for="window-trigger-mode">窗口触发方式<select id="window-trigger-mode" v-model="draft.windowTriggerMode" class="input"><option value="threshold_crossing">首次达标时触发</option><option value="every_hit">达标后每次命中均触发</option></select></label>
          <label v-if="draft.trigger==='window.count_reached'" for="window-count-scope">窗口计数范围<select id="window-count-scope" v-model="draft.windowCountScope" class="input"><option value="">{{ draft.windowTriggerMode === 'every_hit' ? '沿用原计数范围' : (windowTracksTargets ? '默认按同一目标' : '默认按同一摄像头') }}</option><option value="camera">同一摄像头</option><option v-if="windowTracksTargets" value="target">同一分析会话内的目标</option></select></label>
          <label for="rule-mode">摄像头模式<select id="rule-mode" v-model="draft.mode" class="input"><option value="">全部模式</option><option value="home">居家</option><option value="away">无人值守</option><option value="pet">宠物看护</option><option value="night">夜间</option></select></label>
          <label for="rule-schedule" class="checkbox-field"><input id="rule-schedule" v-model="draft.scheduleEnabled" type="checkbox" /> 限定每天生效时段</label><template v-if="draft.scheduleEnabled"><label for="schedule-timezone">时区<input id="schedule-timezone" v-model="draft.timezone" class="input" required maxlength="64" placeholder="Asia/Shanghai" /><small class="muted">默认 Asia/Shanghai 为北京时间。</small></label><label for="schedule-start">每天开始<input id="schedule-start" v-model="draft.scheduleStart" class="input" type="time" required /></label><label for="schedule-end">每天结束<input id="schedule-end" v-model="draft.scheduleEnd" class="input" type="time" required /><small class="muted">结束早于开始表示跨越午夜。</small></label></template>
          <label for="rule-event-type">事件类型（留空自动生成）<input id="rule-event-type" v-model="draft.eventType" class="input" maxlength="64" placeholder="例如 zone_enter" /></label>
          <label for="rule-cooldown-scope">冷却适用范围<select id="rule-cooldown-scope" v-model="draft.cooldownScope" class="input"><option value="">默认范围</option><option v-if="isZone" value="once_per_visit">每次区域访问</option><option value="rule_entity_session">同一会话内目标</option><option value="rule_camera">同一摄像头</option><option v-if="isZone" value="rule_zone">同一区域</option></select></label>
        </div></fieldset></details>
        <div v-if="validation" class="validation-box" aria-live="polite"><strong>{{ validation.valid ? '规则摘要' : '请检查以下字段' }}</strong><p v-if="validation.valid">{{ validation.summary }}</p><ul v-else class="error"><li v-for="error in validation.errors" :key="error.field"><a href="#rule-editor-title" @click.prevent="focusError(error.field)">{{ fieldLabel(error.field) }}：{{ error.message }}</a></li></ul><p v-if="validation.reason" class="warning">{{ validation.reason }}</p><p v-for="warning in validation.warnings || []" :key="warning" class="warning">{{ warning }}</p></div>
        <p v-if="saveError" class="error" role="alert">{{ saveError }}</p><p v-if="conflicted" class="warning">服务器上的规则已被修改。当前草稿已保留，请复制内容或重新加载最新版本后再保存。<button type="button" class="btn" :disabled="saving" @click="reloadEditing">载入最新修订</button></p>
        <div class="actions editor-actions"><button type="button" class="btn" :disabled="saving" @click="openDraftSimulation">试运行当前草稿</button><button type="button" class="btn" :disabled="saving || validating" @click="validateRule">{{ validating ? '校验中…' : '预览规则摘要' }}</button><button type="submit" class="btn btn-primary" :disabled="saving || validating || conflicted">{{ saving ? '保存中…' : '保存规则' }}</button><span class="muted">{{ editingId ? `基于修订 ${editingRevision} 保存` : '新规则仅影响保存后的观测' }}</span></div>
      </form>
    </section>
    <div v-if="archiveTarget" class="dialog-mask" v-escape-dismiss="cancelArchive" @click.self="cancelArchive"><section class="card dialog" role="dialog" aria-modal="true" aria-labelledby="archive-title"><h3 id="archive-title">归档「{{ archiveTarget.definition.name }}」</h3><p>停止后续评估并从规则列表移除，已有告警和触发证据继续保留。</p><div class="actions"><button class="btn" :disabled="busy" @click="cancelArchive">取消</button><button class="btn btn-danger" :disabled="busy" @click="archiveRule">确认归档</button></div></section></div>
    <section v-if="simulationRule || simulatingDraft" ref="simulationPanel" class="card simulation"><div class="list-heading"><h3>历史试运行 · {{ simulatingDraft ? (draft.name || '当前草稿') : simulationRule?.definition.name }}</h3><button class="btn" @click="closeSimulation">关闭</button></div><p class="muted">试运行按规则启用时的条件计算，无需保存或启用，也不产生告警。仅在现存正向观测上预估命中。缺帧、低分候选和已清理的数据无法恢复；结果不能代表完整回放或误报率。</p><form class="actions" @submit.prevent="runSimulation"><label for="simulate-from">开始时间<input id="simulate-from" v-model="simulationFrom" class="input" type="datetime-local" required /></label><label for="simulate-to">结束时间<input id="simulate-to" v-model="simulationTo" class="input" type="datetime-local" required /></label><button class="btn" :disabled="simulating">{{ simulating ? '试运行中…' : '运行（最多 1000 条观测）' }}</button></form><p v-if="simulationError" class="error" role="alert">{{ simulationError }}</p><template v-if="simulation"><p>已评估 {{ simulation.observation_count }} 条观测，预估 {{ simulation.matches?.length || 0 }} 次命中。</p><p v-if="simulation.truncated" class="warning">达到本次 1000 条观测上限，结果仅覆盖已读取部分；请缩小时间范围后重试。</p><p v-for="limitation in simulation.limitations || []" :key="limitation" class="warning">{{ limitation }}</p><div class="simulation-steps"><div v-for="(step, index) in simulation.steps || []" :key="index"><strong>{{ simulationReason(String(step.reason || step.result || '')) || step.event_id || `观测 ${index + 1}` }}</strong><span v-if="step.wall_time_ms" class="muted"> · {{ formatTime(Number(step.wall_time_ms)) }}</span><p v-if="step.summary || step.message">{{ step.summary || step.message }}</p></div></div></template></section>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { api, type StreamItem, type AlertSeverity } from '../api/client'
import { alertRulesAPI, type AlertCapability, type AlertRuleRecord, type RuleDefinition, type RuleTrigger, type RuleValidation, type RuleSimulation } from '../api/alertRules'

const sofaPreset = ref(false)
const quiet = reactive({ mode: 'off' as 'off' | 'mute_alerts' | 'pause_analysis', start: '23:00', end: '07:00' })
const quietLoaded = ref(false), quietBusy = ref(false), quietMessage = ref(''), quietSummary = ref('')
function describeQuiet() {
  return quiet.mode === 'off' ? '关闭' : `${quiet.start}–${quiet.end} · ${quiet.mode === 'pause_analysis' ? '暂停分析' : '暂停告警'}`
}
async function loadQuietWhenOpened(event: Event) {
  if (!(event.target as HTMLDetailsElement).open || quietBusy.value) return
  quietBusy.value = true
  quietLoaded.value = false
  try {
    const settings = await api.getSettings()
    Object.assign(quiet, settings.quiet_hours || {mode: 'off'})
    quietSummary.value = describeQuiet()
    quietLoaded.value = true
    quietMessage.value = ''
  } catch { quietMessage.value = '读取失败，请收起后重新打开。' }
  finally { quietBusy.value = false }
}
async function saveQuiet() {
  if (quietBusy.value || !quietLoaded.value) return
  if (quiet.mode !== 'off' && quiet.start === quiet.end) { quietMessage.value = '开始与结束时间必须不同。'; return }
  quietBusy.value = true
  try {
    await api.updateNotificationSettings({quiet_hours: {...quiet}})
    quietSummary.value = describeQuiet()
    quietMessage.value = '已保存，每天按北京时间执行。'
  } catch (error) { quietMessage.value = errorText(error, '保存失败') }
  finally { quietBusy.value = false }
}
const records = ref<AlertRuleRecord[]>([]), capabilities = ref<AlertCapability[]>([]), streams = ref<StreamItem[]>([])
const calibrations = ref<Record<string, any>>({}), confidenceFloor = ref(0.5)
const loading = ref(false), busy = ref(false), loadError = ref(''), actionError = ref(''), message = ref(''), enabledOnly = ref(false)
const sourceDefinition = ref<RuleDefinition | null>(null)
const editing = ref(false), editingId = ref(''), editingRevision = ref(0), editor = ref<HTMLElement | null>(null)
const saving = ref(false), validating = ref(false), validation = ref<RuleValidation | null>(null), saveError = ref(''), conflicted = ref(false)
const archiveTarget = ref<AlertRuleRecord | null>(null), simulationRule = ref<AlertRuleRecord | null>(null), simulation = ref<RuleSimulation | null>(null)
const simulating = ref(false), simulationError = ref(''), simulationFrom = ref(''), simulationTo = ref('')
const simulatingDraft = ref(false), simulationPanel = ref<HTMLElement | null>(null)
let active = true, loadSequence = 0, capabilitySequence = 0, draftRevision = 0, editorSequence = 0, simulationSequence = 0
const defaultZoneGapSeconds = 1.5
const initialDraft = () => ({ name: '', description: '', eventType: '', cooldownScope: '' as '' | RuleDefinition['then']['deduplication'], streamId: '', capability: 'PET', species: 'cat', trigger: 'zone.entered' as RuleTrigger, zoneId: '', insideHits: 2, outsideHits: 2, graceSeconds: defaultZoneGapSeconds, gapSeconds: defaultZoneGapSeconds, durationSeconds: 60, windowSeconds: 6, minHits: 2, windowTriggerMode: 'threshold_crossing' as 'threshold_crossing' | 'every_hit', windowCountScope: '' as '' | 'camera' | 'target', confidence: confidenceFloor.value, inheritConfidence: false, mode: '', moved: '', isChild: '', fallCandidate: '', attributeOperator: 'gte', scheduleEnabled: false, timezone: 'Asia/Shanghai', scheduleStart: '22:00', scheduleEnd: '07:00', posture: '', attribute: 'lying_sec', attributeValue: 30, severity: 'medium' as AlertSeverity, cooldownSeconds: 0, repeatSeconds: 0, enabled: true })
const draft = reactive(initialDraft())
const customRules = computed(() => records.value.filter(rule => !rule.builtin_key)), builtinRules = computed(() => records.value.filter(rule => rule.builtin_key))
const visibleRules = computed(() => customRules.value.filter(rule => !enabledOnly.value || rule.definition.enabled))
const selectedCapability = computed(() => capabilities.value.find(item => item.id === draft.capability))
const isZone = computed(() => draft.trigger.startsWith('zone.'))
const windowTracksTargets = computed(() => ['PERSON', 'PET', 'POSE'].includes(draft.capability))
const selectedZones = computed(() => Object.values(calibrations.value[draft.streamId]?.calibration?.polygons || {}).flatMap((zones: any) => Array.isArray(zones) ? zones.filter(zone => zone.id && zone.enabled !== false) : []))
const selectedStreamStale = computed(() => Boolean(calibrations.value[draft.streamId]?.stale))
watch(draft, () => { draftRevision++; validation.value = null; saveError.value = ''; if (simulatingDraft.value) { simulation.value = null; simulationError.value = '' } }, { deep: true, flush: 'sync' })
function statusLabel(status: string) { return ({ available: '可运行', partial: '部分摄像头可运行', active: '可运行', disabled: '已停用', model_missing: '模型未加载', source_unavailable: '数据源不可用', state_unavailable: '运行状态暂不可用', unsupported: '暂不支持', calibration_stale: '标定已过期', zone_missing: '区域不可用', unavailable: '暂停运行' } as Record<string, string>)[status] || '等待运行状态' }
function simulationReason(reason: string) { return ({ matched: '将产生告警', rule_disabled: '规则已停用', capability_unavailable: '识别能力不可用', confidence_below_threshold: '低于置信度门槛', outside_selected_zone: '目标位于区域外', transition_not_confirmed: '区域转换尚未确认', cooldown_active: '冷却时间内', calibration_stale: '标定已过期', no_track_geometry: '缺少跟踪信息或检测框', history_incomplete: '历史观测不完整', entity_mismatch: '目标类别或属性不匹配', capability_mismatch: '识别能力不匹配', attribute_mismatch: '属性条件未达到', mode_mismatch: '摄像头模式不匹配', schedule_mismatch: '未处于生效时段', baseline_initialized: '已建立目标位置基线', outside_scope: '不在所选摄像头范围', outside_schedule: '未处于生效时段', window_not_reached: '窗口内命中次数不足', window_already_reached: '本轮窗口已达标', condition_not_met: '触发条件未达到', attribute_below_threshold: '属性未达到阈值', attribute_missing: '观测缺少所需属性', duplicate_or_out_of_order: '重复或较旧观测已跳过', zone_unavailable: '区域或标定不可用', invalid_geometry: '检测框坐标无效', invalid_observation: '观测数据无效', invalid_schedule: '时区或时段配置无效' } as Record<string, string>)[reason] || reason }
function streamNames(ids: string[]) { return ids?.length ? ids.map(id => streams.value.find(stream => stream.id === id)?.name || id).join('、') : '全部摄像头' }
function formatTime(ms: number) { return new Date(ms).toLocaleString('zh-CN') }
function errorText(error: any, fallback: string) { return error?.message || fallback }
function fieldLabel(field: string) { return ({ name: '规则名称', 'scope.stream_ids': '摄像头', 'when.zone_id': '区域', 'when.confidence_threshold': '最低置信度', 'when.entity.capability': '识别能力', 'when.duration_ms': '连续驻留阈值', 'when.confirmation': '连续确认参数', 'then.cooldown_seconds': '冷却时间' } as Record<string, string>)[field] || field }
function focusError(field: string) { const id = field.startsWith('scope') ? 'rule-stream' : field.includes('zone_id') ? 'rule-zone' : field.includes('confidence') ? 'rule-confidence' : field === 'name' ? 'rule-name' : 'rule-editor-title'; const el = document.getElementById(id); const details = el?.closest('details'); if (details) details.open = true; el?.focus() }
async function load() {
  if (busy.value || saving.value) return
  const sequence = ++loadSequence; loading.value = true; loadError.value = ''
  try {
    const [rules, caps, cameras, zones] = await Promise.all([alertRulesAPI.list(), alertRulesAPI.capabilities(), api.getStreams(), api.getCalibrations()])
    if (!active || sequence !== loadSequence) return
    records.value = rules.rules || []; capabilities.value = caps.capabilities || []; confidenceFloor.value = caps.confidence_threshold
    streams.value = cameras.streams || []; calibrations.value = Object.fromEntries((zones.items || []).map(item => [item.stream_id, item]))
  } catch (error) { if (active && sequence === loadSequence) loadError.value = errorText(error, '规则加载失败') }
  finally { if (active && sequence === loadSequence) loading.value = false }
}
async function showEditor() { if (simulatingDraft.value) closeSimulation(); const sequence = ++editorSequence; editing.value = true; validating.value = false; saveError.value = ''; validation.value = null; conflicted.value = false; await nextTick(); if (!active || !editing.value || sequence !== editorSequence) return; editor.value?.scrollIntoView({ behavior: 'smooth', block: 'start' }); editor.value?.focus() }
function openNew(trigger: RuleTrigger = 'zone.entered') {
  if (saving.value || busy.value || loading.value) return
  sofaPreset.value = false
  editingId.value = ''; editingRevision.value = 0; sourceDefinition.value = null
  Object.assign(draft, initialDraft(), { trigger, streamId: streams.value[0]?.id || '', capability: trigger === 'window.count_reached' ? 'FIRE' : 'PET', name: ({ 'zone.entered': '猫咪进入区域', 'zone.exited': '猫咪离开区域', 'zone.dwell_threshold': '猫咪区域驻留超时', 'window.count_reached': '明火窗口确认' } as Record<string, string>)[trigger] || '新告警规则', severity: trigger === 'window.count_reached' ? 'high' : 'medium' })
  void showEditor(); void refreshCapabilities()
}
function openSofa() {
  openNew('window.count_reached')
  sofaPreset.value = true
  Object.assign(draft, { name: '猫咪待在沙发', capability: 'PET', severity: 'low', species: 'cat', windowSeconds: 20, minHits: 8, cooldownSeconds: 240, cooldownScope: 'rule_camera', windowCountScope: 'target', zoneId: selectedZones.value.find(zone => zone.name === '沙发')?.id || '' })
}
function openEdit(rule: AlertRuleRecord) {
  if (saving.value || busy.value || loading.value) return
  sofaPreset.value = false
  const definition = rule.definition, when = definition.when
  sourceDefinition.value = JSON.parse(JSON.stringify(definition))
  editingId.value = rule.id; editingRevision.value = rule.revision
  Object.assign(draft, initialDraft(), { name: definition.name, eventType: definition.then.event_type, cooldownScope: definition.then.deduplication, description: definition.description || '', enabled: definition.enabled, streamId: definition.scope.stream_ids?.[0] || '', trigger: when.event, capability: when.entity.capability, species: String(when.entity.attributes?.species || ''), posture: String(when.entity.attributes?.posture || ''), moved: String(when.entity.attributes?.moved || ''), isChild: String(when.entity.attributes?.is_child || ''), fallCandidate: String(when.entity.attributes?.fall_candidate || ''), attributeOperator: when.attribute?.operator || 'gte', zoneId: when.zone_id || '', insideHits: when.confirmation?.inside_hits || 2, outsideHits: when.confirmation?.outside_hits || 2, graceSeconds: when.confirmation ? when.confirmation.lost_grace_ms / 1000 : defaultZoneGapSeconds, gapSeconds: when.confirmation ? when.confirmation.max_observation_gap_ms / 1000 : defaultZoneGapSeconds, durationSeconds: (when.duration_ms || 60000) / 1000, windowSeconds: (when.window?.window_ms || 6000) / 1000, minHits: when.window?.min_hits || 2, windowTriggerMode: when.window ? (when.window.trigger_mode || 'every_hit') : 'threshold_crossing', windowCountScope: when.window?.count_scope || '', confidence: when.confidence_threshold || confidenceFloor.value, inheritConfidence: !when.confidence_threshold, mode: definition.scope.modes?.[0] || '', scheduleEnabled: !!definition.scope.schedule, timezone: definition.scope.schedule?.timezone || 'Asia/Shanghai', scheduleStart: definition.scope.schedule?.start || '22:00', scheduleEnd: definition.scope.schedule?.end || '07:00', attribute: when.attribute?.name || 'lying_sec', attributeValue: when.attribute?.value ?? 30, severity: definition.then.severity, cooldownSeconds: definition.then.cooldown_seconds, repeatSeconds: definition.then.repeat_every_seconds || 0 })
  void showEditor(); void refreshCapabilities()
}
function copyRule(rule: AlertRuleRecord) { if (saving.value || busy.value || loading.value) return; openEdit(rule); editingId.value = ''; editingRevision.value = 0; draft.name += '（副本）' }
function closeEditor() { if (!saving.value) { if (simulatingDraft.value) closeSimulation(); editing.value = false; editorSequence++; capabilitySequence++; validating.value = false; validation.value = null } }
function changeStream() { draft.zoneId = ''; void refreshCapabilities() }
function changeCapability() { if (!windowTracksTargets.value && draft.windowCountScope === 'target') draft.windowCountScope = 'camera'; if (!selectedCapability.value?.spatial) draft.zoneId = ''; if (!selectedCapability.value?.supports.includes('zone_transition') && (draft.cooldownScope === 'once_per_visit' || draft.cooldownScope === 'rule_zone')) draft.cooldownScope = '';  if (!selectedCapability.value?.supports.includes('zone_transition') && isZone.value) draft.trigger = 'detection.match'; if (draft.capability !== 'POSE' && draft.trigger === 'attribute.threshold') draft.trigger = 'detection.match' }
async function refreshCapabilities() {
  const stream = draft.streamId, sequence = ++capabilitySequence
  try { const response = await alertRulesAPI.capabilities(stream); if (active && sequence === capabilitySequence && stream === draft.streamId) { capabilities.value = response.capabilities || []; confidenceFloor.value = response.confidence_threshold; changeCapability() } }
  catch (error) { if (active && sequence === capabilitySequence) saveError.value = errorText(error, '能力状态加载失败') }
}
function buildDefinition(): RuleDefinition {
  const attributes: Record<string, string> = {}
  if (draft.capability === 'PET' && draft.species) attributes.species = draft.species
  if (draft.capability === 'POSE' && draft.posture) attributes.posture = draft.posture
  if ((draft.capability === 'PERSON' || draft.capability === 'POSE') && draft.moved) attributes.moved = draft.moved
  if ((draft.capability === 'PERSON' || draft.capability === 'POSE') && draft.isChild) attributes.is_child = draft.isChild
  if (draft.capability === 'POSE' && draft.fallCandidate) attributes.fall_candidate = draft.fallCandidate
  const definition: RuleDefinition = { schema_version: 1, name: draft.name.trim(), ...(draft.description.trim() ? { description: draft.description.trim() } : {}), enabled: draft.enabled, scope: { stream_ids: draft.streamId ? [draft.streamId] : [], ...(draft.mode ? { modes: [draft.mode] } : {}), ...(draft.scheduleEnabled ? { schedule: { start: draft.scheduleStart, end: draft.scheduleEnd, timezone: draft.timezone } } : {}) }, when: { event: draft.trigger, entity: { capability: draft.capability, ...(Object.keys(attributes).length ? { attributes } : {}) }, confidence_threshold: draft.inheritConfidence ? 0 : draft.confidence }, then: { event_type: draft.eventType.trim() || ({ 'zone.entered': 'zone_enter', 'zone.exited': 'zone_exit', 'zone.dwell_threshold': 'zone_dwell' } as Record<string, string>)[draft.trigger] || `custom_${draft.capability.toLowerCase()}`, severity: draft.severity, channels: 'inherit', deduplication: draft.cooldownScope || (isZone.value ? 'once_per_visit' : 'rule_camera'), cooldown_seconds: draft.cooldownSeconds } }
  if (draft.zoneId && selectedCapability.value?.spatial) definition.when.zone_id = draft.zoneId
  if (isZone.value) { definition.when.zone_id = draft.zoneId; definition.when.confirmation = { inside_hits: draft.insideHits, outside_hits: draft.outsideHits, lost_grace_ms: Math.round(draft.graceSeconds * 1000), max_observation_gap_ms: Math.round(draft.gapSeconds * 1000) } }
  if (draft.trigger === 'zone.dwell_threshold') { definition.when.duration_ms = Math.round(draft.durationSeconds * 1000); if (draft.repeatSeconds > 0) definition.then.repeat_every_seconds = draft.repeatSeconds }
  if (draft.trigger === 'window.count_reached') {
    const countScope = draft.windowCountScope || (draft.windowTriggerMode === 'threshold_crossing' ? (windowTracksTargets.value ? 'target' : 'camera') : '')
    definition.when.window = { window_ms: Math.round(draft.windowSeconds * 1000), min_hits: draft.minHits, trigger_mode: draft.windowTriggerMode, ...(countScope ? { count_scope: countScope } : {}) }
  }
  if (draft.trigger === 'attribute.threshold') definition.when.attribute = { name: draft.attribute, operator: draft.attributeOperator, value: draft.attributeValue }
  const originalScope = sourceDefinition.value?.scope
  if (originalScope?.stream_ids?.length && draft.streamId === originalScope.stream_ids[0]) definition.scope.stream_ids = [...originalScope.stream_ids]
  if (originalScope?.modes?.length && draft.mode === originalScope.modes[0]) definition.scope.modes = [...originalScope.modes]
  return definition
}
async function validateRule() {
  if (!active || !editing.value || validating.value || saving.value) return null
  validating.value = true; saveError.value = ''; const revision = draftRevision, sequence = editorSequence, definition = buildDefinition()
  const current = () => active && editing.value && sequence === editorSequence
  try { const result = await alertRulesAPI.validate(definition); if (!current() || revision !== draftRevision) return null; validation.value = result; return result }
  catch (error) { if (current() && revision === draftRevision) saveError.value = errorText(error, '规则校验失败'); return null }
  finally { if (current()) validating.value = false }
}
async function saveRule() {
  if (!active || !editing.value || saving.value || validating.value || conflicted.value) return
  const sequence = editorSequence, revision = draftRevision
  const result = await validateRule(); if (!result?.valid || !active || !editing.value || sequence !== editorSequence || revision !== draftRevision) return
  const definition = buildDefinition(); saving.value = true; saveError.value = ''
  try {
    const saved = editingId.value ? await alertRulesAPI.update(editingId.value, editingRevision.value, definition) : await alertRulesAPI.create(definition)
    if (!active) return
    records.value = [saved, ...records.value.filter(rule => rule.id !== saved.id)]; message.value = '规则已保存，新观测将使用当前修订。'
    if (revision === draftRevision) { if (simulatingDraft.value) closeSimulation(); editing.value = false }
  } catch (error: any) { if (active) { conflicted.value = error?.status === 409; saveError.value = errorText(error, '规则保存失败'); if (error?.errors?.length) validation.value = { valid: false, errors: error.errors, summary: '' } } }
  finally { if (active) saving.value = false }
}
async function reloadEditing() {
  if (!editingId.value || saving.value || !editing.value) return
  const id = editingId.value, revision = draftRevision, sequence = editorSequence
  try { const latest = await alertRulesAPI.get(id); if (active && editing.value && sequence === editorSequence && editingId.value === id && draftRevision === revision) openEdit(latest) }
  catch (error) { if (active && editing.value && sequence === editorSequence && editingId.value === id && draftRevision === revision) saveError.value = errorText(error, '最新修订加载失败') }
}
async function toggleRule(rule: AlertRuleRecord) {
  if (busy.value || loading.value || saving.value) return; busy.value = true; actionError.value = ''
  try { const saved = await alertRulesAPI.update(rule.id, rule.revision, { ...rule.definition, enabled: !rule.definition.enabled }); if (active) records.value = records.value.map(item => item.id === saved.id ? saved : item) }
  catch (error: any) { if (active) actionError.value = error?.status === 409 ? '规则已被修改，请刷新列表后重试。' : errorText(error, '启停规则失败') }
  finally { if (active) busy.value = false }
}
function cancelArchive() {
  if (!busy.value) archiveTarget.value = null
}

async function archiveRule() {
  if (!archiveTarget.value || busy.value || loading.value || saving.value) return
  const rule = archiveTarget.value; busy.value = true; actionError.value = ''
  try { await alertRulesAPI.archive(rule.id, rule.revision); if (active) { records.value = records.value.filter(item => item.id !== rule.id); archiveTarget.value = null; if (editingId.value === rule.id) closeEditor(); if (simulationRule.value?.id === rule.id) closeSimulation(); message.value = '规则已归档，历史告警已保留。' } }
  catch (error: any) { if (active) { archiveTarget.value = null; actionError.value = error?.status === 409 ? '规则已被修改，请刷新列表后重试。' : errorText(error, '归档失败') } }
  finally { if (active) busy.value = false }
}
function localDate(ms: number) { const date = new Date(ms); return new Date(ms - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16) }
function closeSimulation() {
  simulationSequence++
  simulationRule.value = null
  simulatingDraft.value = false
  simulating.value = false
  simulation.value = null
  simulationError.value = ''
}
function initSimulationRange() {
  simulationTo.value = localDate(Date.now())
  simulationFrom.value = localDate(Date.now() - 3600000)
}
function openSimulation(rule: AlertRuleRecord) {
  closeSimulation()
  simulationRule.value = rule
  initSimulationRange()
}
async function openDraftSimulation() {
  closeSimulation()
  simulatingDraft.value = true
  initSimulationRange()
  await nextTick()
  simulationPanel.value?.scrollIntoView({ block: 'start' })
}
async function runSimulation() {
  if ((!simulationRule.value && !simulatingDraft.value) || simulating.value) return
  const from = new Date(simulationFrom.value).getTime(), to = new Date(simulationTo.value).getTime()
  if (!Number.isFinite(from) || !Number.isFinite(to) || from >= to || to - from > 86400000) { simulationError.value = '请选择有效时间范围，单次最多 24 小时。'; return }
  const sequence = ++simulationSequence, revision = draftRevision, isDraft = simulatingDraft.value
  const current = () => active && sequence === simulationSequence && (!isDraft || revision === draftRevision)
  simulating.value = true
  simulationError.value = ''
  simulation.value = null
  try {
    const result = isDraft ? await alertRulesAPI.simulateDraft(buildDefinition(), from, to) : await alertRulesAPI.simulate(simulationRule.value!.id, from, to)
    if (current()) simulation.value = result
  } catch (error: any) {
    if (current()) {
      simulationError.value = errorText(error, '试运行失败')
      if (isDraft && error?.errors?.length) validation.value = { valid: false, errors: error.errors, summary: '' }
    }
  } finally {
    if (active && sequence === simulationSequence) simulating.value = false
  }
}
onMounted(load)
onUnmounted(() => { active = false; loadSequence++; capabilitySequence++ })
</script>

<style scoped>
.rules-view { display: grid; gap: 20px; min-width: 0; }
h2, h3, p { margin: 0; } h3 { font-size: 16px; } p { line-height: 1.7; } .muted { color: var(--muted); font-size: 13px; } small { font-size: 12px; }
.rule-card h4 { margin: 0; font-size: 15px; }
.page-heading, .list-heading, .actions, .templates { display: flex; gap: 12px; align-items: center; justify-content: space-between; flex-wrap: wrap; min-width: 0; }
.quiet-panel form, .templates .actions {margin-top:16px} summary {cursor:pointer} .advanced {margin-top:20px} .quiet-panel small {margin-left:8px}
.page-heading p { margin-top: 6px; } .actions { justify-content: flex-start; gap: 8px; } .actions > * { min-width: 0; max-width: 100%; }
.rule-overview { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px; } .rule-overview .card { display: grid; gap: 6px; } .rule-overview strong { font-size: 28px; font-variant-numeric: tabular-nums; }
.capability-panel summary, .builtin-list summary { cursor: pointer; font-weight: 600; } details > p { margin: 12px 0; } .capabilities { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; } .capabilities > div { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 10px; border: 1px solid var(--border); border-radius: 8px; } .capabilities small { flex-basis: 100%; }
.templates { display:block; background: linear-gradient(120deg, rgba(59,130,246,.08), var(--panel)); } .templates p { margin-top: 6px; } .list-heading { margin-bottom: 12px; } .list-heading > div { min-width: 0; } .rule-list { display: grid; gap: 12px; } .rule-card { display: grid; gap: 12px; overflow-wrap: anywhere; } .rule-card .list-heading { margin: 0; } .rule-card .actions { padding-top: 4px; }
.badge-neutral { background: var(--panel-alt); color: var(--muted); } .error { color: #fca5a5; font-size: 13px; } .success { color: #86efac; font-size: 13px; } .warning { color: #fcd34d; font-size: 13px; } .empty { color: var(--muted); text-align: center; padding: 30px 16px; }
.builtin-row { display: flex; align-items: center; gap: 12px; padding: 14px 0; border-bottom: 1px solid var(--border); } .builtin-row > div { flex: 1; min-width: 0; } .builtin-list > .btn { margin-top: 6px; }
.rule-editor { scroll-margin-top: 20px; } fieldset { border: 0; border-top: 1px solid var(--border); min-width: 0; margin: 18px 0 0; padding: 16px 0 0; } legend { font-size: 14px; font-weight: 600; padding-right: 12px; } .fields { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 16px; } label { font-size: 13px; } .fields label, .simulation label { display: flex; flex-direction: column; gap: 7px; min-width: 0; } .input { width: 100%; min-width: 0; min-height: 40px; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px 10px; } .fields .checkbox-field { flex-direction: row; align-items: center; padding-top: 24px; } fieldset > p { margin-top: 14px; } input[type='checkbox'] { accent-color: var(--accent); } .validation-box { margin-top: 20px; padding: 16px; background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; } .validation-box p { margin-top: 8px; } .editor-actions { margin-top: 20px; }
.dialog-mask { position: fixed; inset: 0; z-index: 120; display: grid; place-items: center; padding: 20px; background: rgba(0,0,0,.7); } .dialog { width: min(100%, 500px); display: grid; gap: 16px; } .simulation { display: grid; gap: 14px; } .simulation-steps { max-height: 400px; overflow-y: auto; } .simulation-steps > div { padding: 10px 0; border-bottom: 1px solid var(--border); font-size: 13px; } .btn:disabled { opacity: .5; cursor: default; }
@media (max-width: 950px) { .fields, .capabilities { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 640px) { .rules-view { gap: 14px; } .rule-overview { gap: 8px; } .rule-overview .card { padding: 12px; } .rule-overview strong { font-size: 22px; } .rule-overview small { line-height: 1.5; } .fields, .capabilities { grid-template-columns: minmax(0, 1fr); } .page-heading > .actions, .templates > .actions { width: 100%; } .rule-card .actions .btn { flex: 1 1 80px; } .builtin-row { flex-wrap: wrap; } .builtin-row > div { flex-basis: 100%; } .fields .checkbox-field { padding-top: 0; } .simulation form label { width: 100%; } }
.rule-list { grid-template-columns: repeat(auto-fit,minmax(min(100%,340px),1fr)); align-items: start; }
</style>
