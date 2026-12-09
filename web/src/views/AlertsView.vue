<template>
  <div class="alerts-page" :aria-busy="loading">
    <header class="page-heading">
      <div>
        <h2>内置告警</h2>
        <p class="muted">先看启停与触发条件，按需展开参数。所有修改保存后生效。</p>
      </div>
      <span class="rule-total">{{ ruleDefinitions.length }} 类内置规则</span>
    </header>

    <div v-if="loading" class="card loading-state" role="status">正在读取告警配置…</div>
    <div v-else-if="loadError" class="message error-message" role="alert">
      <span>{{ loadError }}</span><button class="btn" @click="load">重新加载</button>
    </div>

    <template v-else>
      <div class="overview" aria-label="告警配置概览">
        <button v-for="item in overviewItems" :key="item.filter" class="overview-item" :class="[item.tone, { active: statusFilter === item.filter }]" :aria-pressed="statusFilter === item.filter" @click="toggleStatusFilter(item.filter)">
          <span class="overview-label"><i aria-hidden="true"></i>{{ item.label }}</span>
          <span class="overview-value">{{ item.count }}<small v-if="item.filter === 'enabled'"> / {{ ruleDefinitions.length }}</small></span>
          <span class="overview-hint">{{ item.hint }}<span aria-hidden="true">↗</span></span>
        </button>
      </div>

      <section class="rules-workspace" aria-label="内置告警规则列表">
        <div class="filter-panel">
          <div class="category-tabs" aria-label="按场景筛选">
            <button v-for="category in categories" :key="category.key" :class="{ active: activeCategory === category.key }" :aria-pressed="activeCategory === category.key" @click="activeCategory = category.key">
              {{ category.label }}<span>{{ categoryCount(category.key) }}</span>
            </button>
          </div>
          <div class="search-row">
            <label class="search-box">
              <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7"><circle cx="10.5" cy="10.5" r="6.5" /><path d="m16 16 4.5 4.5" /></svg>
              <input v-model="searchQuery" type="search" aria-label="搜索告警规则" placeholder="搜索规则名称、场景或触发条件" />
            </label>
            <select v-model="statusFilter" class="status-filter" aria-label="按规则状态筛选">
              <option value="all">全部状态</option>
              <option value="enabled">已启用</option>
              <option value="high">高等级已启用</option>
              <option value="disabled">已停用</option>
              <option value="modified">待保存</option>
            </select>
            <button v-if="hasFilters" class="text-button clear-filters" @click="resetFilters">重置筛选</button>
          </div>
        </div>

        <div class="selection-toolbar">
          <label class="select-all-label">
            <input type="checkbox" :checked="allRulesSelected" :indeterminate="hasPartialSelection" :disabled="saving || !visibleRules.length" @change="toggleSelectAll" />
            {{ selectedRuleKeys.length ? `已选 ${selectedRuleKeys.length} 项` : '选择当前结果' }}
          </label>
          <template v-if="selectedRuleKeys.length">
            <button class="btn compact-button" :disabled="saving" @click="setSelectedEnabled(true)">批量启用</button>
            <button class="btn compact-button" :disabled="saving" @click="setSelectedEnabled(false)">批量停用</button>
            <button class="text-button" :disabled="saving" @click="clearSelection">取消选择</button>
          </template>
          <span class="result-count muted" aria-live="polite">显示 {{ visibleRules.length }} / {{ ruleDefinitions.length }} 项</span>
        </div>

        <div v-if="!visibleRules.length" class="empty-state" role="status">
          <strong>{{ statusFilter === 'modified' && !changedRuleKeys.length ? '当前没有待保存的修改' : '没有符合条件的规则' }}</strong>
          <p class="muted">{{ statusFilter === 'modified' && !changedRuleKeys.length ? '调整规则后，可在这里集中检查修改。' : '试试其他关键词，或清除筛选查看全部规则。' }}</p>
          <button class="btn" @click="resetFilters">查看全部规则</button>
        </div>

        <div v-else class="rule-list">
          <div class="list-columns" aria-hidden="true"><span>告警规则</span><span>触发条件</span><span>告警等级</span><span>冷却时间</span><span>启停状态</span><span class="operation-heading">操作</span></div>
          <section v-for="group in visibleGroups" :key="group.key" class="rule-group" :aria-labelledby="`group-${group.key}`">
            <div class="group-heading"><h3 :id="`group-${group.key}`">{{ group.label }}</h3><span>{{ group.rules.length }} 项</span></div>
            <article v-for="rule in group.rules" :key="rule.key" class="rule-item" :class="{ 'is-disabled': !rules[rule.key].enabled, 'is-expanded': expandedRuleKey === rule.key, 'is-modified': isRuleChanged(rule.key) }">
              <div class="rule-row">
                <div class="rule-identity">
                  <input v-model="selectedRuleKeys" type="checkbox" :value="rule.key" :aria-label="`选择${rule.label}规则`" :disabled="saving" />
                  <div><h4>{{ rule.label }}</h4><span v-if="isRuleChanged(rule.key)" class="modified-label">待保存</span></div>
                </div>
                <p class="trigger-summary">{{ triggerSummary(rule) }}</p>
                <div class="severity-cell"><span class="mobile-label">等级</span><span :class="['badge', `badge-${rules[rule.key].severity}`]">{{ severityLabel(rules[rule.key].severity) }}</span></div>
                <div class="cooldown-cell"><span class="mobile-label">冷却</span><span>{{ formatDuration(rules[rule.key].cooldown_seconds) }}</span></div>
                <button class="rule-toggle" type="button" role="switch" :aria-checked="rules[rule.key].enabled" :aria-label="`${rule.label}规则`" :disabled="saving" @click="rules[rule.key].enabled = !rules[rule.key].enabled">
                  <span class="toggle-track" aria-hidden="true"><span></span></span>{{ rules[rule.key].enabled ? '已启用' : '已停用' }}
                </button>
                <button class="text-button configure-button" :aria-expanded="expandedRuleKey === rule.key" :aria-controls="`config-${rule.key}`" :aria-label="`${expandedRuleKey === rule.key ? '收起' : '配置'}${rule.label}参数`" @click="expandedRuleKey = expandedRuleKey === rule.key ? '' : rule.key">
                  {{ expandedRuleKey === rule.key ? '收起' : '配置' }}<span class="chevron" :class="{ rotated: expandedRuleKey === rule.key }" aria-hidden="true">⌄</span>
                </button>
              </div>
              <div v-if="expandedRuleKey === rule.key" :id="`config-${rule.key}`" class="rule-detail">
                <p class="rule-description">{{ rule.description }}</p>
                <p v-if="!rules[rule.key].enabled" class="disabled-hint">此规则已停用，启用后可调整参数。</p>
                <fieldset :disabled="saving || !rules[rule.key].enabled" class="rule-fields">
                  <legend class="sr-only">{{ rule.label }}参数</legend>
                  <label><span>告警等级</span><select v-model="rules[rule.key].severity"><option value="low">低</option><option value="medium">中</option><option value="high">高</option></select></label>
                  <label><span>冷却时间（秒）</span><input v-model.number="rules[rule.key].cooldown_seconds" type="number" min="1" max="86400" step="1" /><small>同类告警在同一摄像头的最短间隔</small></label>
                  <label v-for="param in rule.params" :key="param"><span>{{ paramDefinitions[param].label }}</span><input v-model.number="rules[rule.key][param]" type="number" :min="paramDefinitions[param].min" :max="paramDefinitions[param].max" :step="paramDefinitions[param].step || 1" /><small v-if="paramDefinitions[param].hint">{{ paramDefinitions[param].hint }}</small></label>
                </fieldset>
              </div>
            </article>
          </section>
        </div>
      </section>

      <details class="configuration-help">
        <summary>配置说明与关联设置</summary>
        <p>这里显示的是规则配置，实际触发还取决于模型、检测器、摄像头模式与区域标定。冷却时间按告警类型和摄像头分别计算；修改只影响新告警，已有记录会保留。</p>
        <div class="help-links"><RouterLink to="/calibration">区域标定 →</RouterLink><RouterLink to="/settings/analysis-service">全局置信度 →</RouterLink><RouterLink to="/models">模型管理 →</RouterLink></div>
      </details>

      <footer v-if="changedRuleKeys.length || saved || saveError" class="save-bar" :class="{ 'has-changes': changedRuleKeys.length }">
        <div class="save-status" aria-live="polite">
          <strong v-if="saveError" class="error-text" role="alert">{{ saveError }}</strong>
          <template v-else-if="changedRuleKeys.length"><strong><span class="pending-dot" aria-hidden="true"></span>{{ changedRuleKeys.length }} 项规则待保存</strong><span class="muted">当前修改尚未生效</span></template>
          <strong v-else-if="saved" class="success-text" role="status">配置已保存并生效</strong>
        </div>
        <div class="save-actions"><button v-if="changedRuleKeys.length" class="btn" :disabled="saving" @click="discardChanges">撤销修改</button><button class="btn btn-primary" :disabled="saving || !changedRuleKeys.length" @click="save">{{ saving ? '保存中…' : changedRuleKeys.length ? `保存配置（${changedRuleKeys.length}）` : '保存配置' }}</button></div>
      </footer>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, reactive, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { api, type AlertRuleConfig, type AlertSeverity } from '../api/client'

type ParamKey = 'window_seconds' | 'min_hits' | 'duration_seconds' | 'still_seconds' | 'lying_seconds' | 'min_signals' | 'energy_threshold' | 'stgcn_threshold'
type CategoryKey = 'all' | 'care' | 'zone' | 'environment' | 'pet'
type StatusFilter = 'all' | 'enabled' | 'high' | 'disabled' | 'modified'
interface RuleDefinition { key: string; label: string; category: Exclude<CategoryKey, 'all'>; description: string; summary: string; params: ParamKey[] }

const categories: { key: CategoryKey; label: string }[] = [
  { key: 'all', label: '全部规则' }, { key: 'care', label: '人身看护' }, { key: 'zone', label: '区域与入侵' },
  { key: 'environment', label: '火情与声音' }, { key: 'pet', label: '宠物看护' },
]
const ruleDefinitions: RuleDefinition[] = [
  { key: 'fall', label: '跌倒', category: 'care', description: '姿态模型识别到疑似跌倒；复核通过时产生跌倒告警。未提供复核分数时沿用姿态识别结果。', summary: '姿态识别到疑似跌倒', params: ['stgcn_threshold'] },
  { key: 'fall_suspect', label: '疑似跌倒', category: 'care', description: '跌倒复核分数大于 0 且低于「跌倒」规则的复核阈值时，产生疑似跌倒告警。', summary: '跌倒复核分数低于阈值', params: [] },
  { key: 'child_danger', label: '儿童靠近危险区', category: 'care', description: '识别到儿童进入已标定的危险区域。', summary: '儿童进入已标定危险区', params: [] },
  { key: 'illness', label: '疑似突发不适', category: 'care', description: '综合休息区外躺卧、静止、倒卧抖动、卫生间倒卧、近期跌倒及呼救声等信号，达到设定数量时触发。', summary: '多种异常信号综合判断', params: ['lying_seconds', 'still_seconds', 'min_signals', 'energy_threshold'] },
  { key: 'lying_long', label: '非休息区久卧', category: 'care', description: '识别到人员在休息区域外躺卧达到设定时长。', summary: '非休息区躺卧', params: ['duration_seconds'] },
  { key: 'inactive', label: '长时间无明显动作', category: 'care', description: '非夜间且不在休息区域时，静止达到设定时长。', summary: '非夜间、非休息区静止', params: ['duration_seconds'] },
  { key: 'intrusion_away', label: '无人值守移动人员', category: 'zone', description: '无人值守模式下，检测到移动人员时触发。', summary: '无人值守模式 · 检测到移动人员', params: [] },
  { key: 'intrusion', label: '人员进入危险区', category: 'zone', description: '非无人值守模式下，移动人员进入已标定危险区域时告警。', summary: '非无人值守 · 移动人员进入危险区', params: [] },
  { key: 'zone_dwell', label: '卫生间区域停留', category: 'zone', description: '卫生间检测窗口内累计达到最少命中次数；不是连续停留计时。', summary: '卫生间区域窗口累计命中', params: ['window_seconds', 'min_hits'] },
  { key: 'night_wander', label: '夜间离开卧室', category: 'zone', description: '夜间模式下检测到移动人员离开已标定卧室区域。', summary: '夜间模式 · 人员在已标定卧室外活动', params: [] },
  { key: 'fire', label: '明火', category: 'environment', description: '明火检测窗口内累计达到最少命中次数时触发。', summary: '明火窗口累计命中', params: ['window_seconds', 'min_hits'] },
  { key: 'smoke', label: '烟雾', category: 'environment', description: '烟雾检测窗口内累计达到最少命中次数时触发。', summary: '烟雾窗口累计命中', params: ['window_seconds', 'min_hits'] },
  { key: 'cry', label: '婴儿哭声', category: 'environment', description: '音频模型识别到婴儿哭声。', summary: '识别到婴儿哭声', params: [] },
  { key: 'scream', label: '呼救 / 尖叫', category: 'environment', description: '音频模型识别到呼救或尖叫声。', summary: '识别到呼救或尖叫声', params: [] },
  { key: 'audio_alarm', label: '报警器声音', category: 'environment', description: '音频模型识别到烟雾或火警报警器声。', summary: '识别到烟雾 / 火警报警器声', params: [] },
  { key: 'glass_break', label: '玻璃碎裂声', category: 'environment', description: '音频模型识别到玻璃碎裂声。', summary: '识别到玻璃碎裂声', params: [] },
  { key: 'cat_zone', label: '宠物进入区域', category: 'pet', description: '宠物进入已标定的宠物区域或危险区域。', summary: '宠物进入已标定宠物区或危险区', params: [] },
  { key: 'pet_distress', label: '宠物异常叫声', category: 'pet', description: '音频模型识别到宠物异常嘶叫或哀鸣。', summary: '识别到宠物异常嘶叫或哀鸣', params: [] },
]
const paramDefinitions: Record<ParamKey, { label: string; min: number; max: number; step?: number; hint?: string }> = {
  window_seconds: { label: '检测窗口（秒）', min: 1, max: 3600, hint: '在此时间窗口内累计检测次数' },
  min_hits: { label: '窗口内最少命中次数', min: 1, max: 1000, hint: '累计命中，不代表连续停留时长' },
  duration_seconds: { label: '持续时间（秒）', min: 1, max: 86400 },
  still_seconds: { label: '静止阈值（秒）', min: 1, max: 86400 },
  lying_seconds: { label: '非休息区躺卧信号阈值（秒）', min: 1, max: 86400 },
  min_signals: { label: '异常信号数量', min: 1, max: 6 },
  energy_threshold: { label: '动作能量阈值（0–1）', min: 0, max: 1, step: 0.01 },
  stgcn_threshold: { label: '跌倒复核阈值（0–1）', min: 0, max: 1, step: 0.01 },
}
const defaults: Record<string, AlertRuleConfig> = {
  fall: { enabled: true, severity: 'high', cooldown_seconds: 60, stgcn_threshold: 0.55 },
  fall_suspect: { enabled: true, severity: 'medium', cooldown_seconds: 60 },
  child_danger: { enabled: true, severity: 'high', cooldown_seconds: 60 },
  illness: { enabled: true, severity: 'high', cooldown_seconds: 300, lying_seconds: 60, still_seconds: 120, min_signals: 2, energy_threshold: 0.12 },
  lying_long: { enabled: true, severity: 'high', cooldown_seconds: 300, duration_seconds: 30 },
  inactive: { enabled: true, severity: 'medium', cooldown_seconds: 1800, duration_seconds: 5400 },
  intrusion_away: { enabled: true, severity: 'high', cooldown_seconds: 120 },
  intrusion: { enabled: true, severity: 'medium', cooldown_seconds: 120 },
  zone_dwell: { enabled: true, severity: 'high', cooldown_seconds: 300, window_seconds: 1200, min_hits: 60 },
  night_wander: { enabled: true, severity: 'medium', cooldown_seconds: 300 },
  cat_zone: { enabled: true, severity: 'low', cooldown_seconds: 120 },
  fire: { enabled: true, severity: 'high', cooldown_seconds: 30, window_seconds: 6, min_hits: 2 },
  smoke: { enabled: true, severity: 'medium', cooldown_seconds: 60, window_seconds: 6, min_hits: 2 },
  cry: { enabled: true, severity: 'medium', cooldown_seconds: 120 },
  scream: { enabled: true, severity: 'high', cooldown_seconds: 60 },
  audio_alarm: { enabled: true, severity: 'high', cooldown_seconds: 30 },
  glass_break: { enabled: true, severity: 'high', cooldown_seconds: 60 },
  pet_distress: { enabled: true, severity: 'low', cooldown_seconds: 300 },
}

const rules = reactive<Record<string, AlertRuleConfig>>(structuredClone(defaults))
const baseline = ref<Record<string, AlertRuleConfig>>(structuredClone(defaults))
const selectedRuleKeys = ref<string[]>([])
const searchQuery = ref('')
const activeCategory = ref<CategoryKey>('all')
const statusFilter = ref<StatusFilter>('all')
const expandedRuleKey = ref('')
const loading = ref(true)
const saving = ref(false)
const saved = ref(false)
const loadError = ref('')
const saveError = ref('')
const changedRuleKeys = computed(() => ruleDefinitions.filter(rule => isRuleChanged(rule.key)).map(rule => rule.key))
const enabledCount = computed(() => ruleDefinitions.filter(rule => rules[rule.key].enabled).length)
const highCount = computed(() => ruleDefinitions.filter(rule => rules[rule.key].enabled && rules[rule.key].severity === 'high').length)
const overviewItems = computed(() => [
  { filter: 'enabled' as const, label: '已启用', count: enabledCount.value, hint: '查看已启用规则', tone: 'tone-enabled' },
  { filter: 'high' as const, label: '高等级已启用', count: highCount.value, hint: '优先检查重点规则', tone: 'tone-high' },
  { filter: 'disabled' as const, label: '已停用', count: ruleDefinitions.length - enabledCount.value, hint: '查看关闭的规则', tone: 'tone-disabled' },
  { filter: 'modified' as const, label: '待保存', count: changedRuleKeys.value.length, hint: '集中检查本次修改', tone: 'tone-modified' },
])
const hasFilters = computed(() => !!searchQuery.value || activeCategory.value !== 'all' || statusFilter.value !== 'all')
const visibleRules = computed(() => {
  const query = searchQuery.value.trim().toLowerCase()
  return ruleDefinitions.filter(rule => {
    const cfg = rules[rule.key]
    if (activeCategory.value !== 'all' && rule.category !== activeCategory.value) return false
    if (statusFilter.value === 'enabled' && !cfg.enabled) return false
    if (statusFilter.value === 'disabled' && cfg.enabled) return false
    if (statusFilter.value === 'high' && (!cfg.enabled || cfg.severity !== 'high')) return false
    if (statusFilter.value === 'modified' && !isRuleChanged(rule.key)) return false
    const category = categories.find(item => item.key === rule.category)?.label || ''
    return !query || `${rule.label} ${rule.description} ${triggerSummary(rule)} ${category}`.toLowerCase().includes(query)
  })
})
const visibleGroups = computed(() => categories.filter(category => category.key !== 'all').map(category => ({ ...category, rules: visibleRules.value.filter(rule => rule.category === category.key) })).filter(group => group.rules.length))
const allRulesSelected = computed(() => visibleRules.value.length > 0 && visibleRules.value.every(rule => selectedRuleKeys.value.includes(rule.key)))
const hasPartialSelection = computed(() => selectedRuleKeys.value.length > 0 && !allRulesSelected.value)
watch([searchQuery, activeCategory, statusFilter], clearSelection, { flush: 'sync' })
watch(visibleRules, visible => { selectedRuleKeys.value = selectedRuleKeys.value.filter(key => visible.some(rule => rule.key === key)) }, { flush: 'sync' })
watch(rules, () => { saveError.value = ''; saved.value = false }, { deep: true, flush: 'sync' })

function isRuleChanged(key: string) { return JSON.stringify(rules[key]) !== JSON.stringify(baseline.value[key]) }
function categoryCount(key: CategoryKey) { return ruleDefinitions.filter(rule => key === 'all' || rule.category === key).length }
function severityLabel(severity: AlertSeverity) { return ({ high: '高', medium: '中', low: '低' })[severity] }
function formatDuration(seconds?: number): string {
  if (typeof seconds !== 'number' || !Number.isFinite(seconds)) return '待填写'
  if (seconds >= 3600 && seconds % 3600 === 0) return `${seconds / 3600} 小时`
  if (seconds >= 60 && seconds % 60 === 0) return `${seconds / 60} 分钟`
  return `${seconds} 秒`
}
function triggerSummary(rule: RuleDefinition): string {
  const cfg = rules[rule.key]
  if (rule.params.includes('window_seconds')) return `${formatDuration(cfg.window_seconds)}内累计 ${cfg.min_hits ?? '—'} 次${rule.key === 'zone_dwell' ? ' · 卫生间' : ''}`
  if (rule.params.includes('duration_seconds')) return `${rule.summary} ≥ ${formatDuration(cfg.duration_seconds)}`
  if (rule.key === 'illness') return `满足 ${cfg.min_signals ?? '—'} 项异常信号`
  if (rule.key === 'fall') return `姿态识别 · 复核阈值 ${typeof cfg.stgcn_threshold === 'number' ? `${Math.round(cfg.stgcn_threshold * 100)}%` : '待填写'}`
  return rule.summary
}
function toggleStatusFilter(filter: StatusFilter) {
  const next = statusFilter.value === filter ? 'all' : filter
  resetFilters()
  statusFilter.value = next
}
function resetFilters() { searchQuery.value = ''; activeCategory.value = 'all'; statusFilter.value = 'all' }
function clearSelection() { selectedRuleKeys.value = [] }
function toggleSelectAll(event: Event) { selectedRuleKeys.value = (event.target as HTMLInputElement).checked ? visibleRules.value.map(rule => rule.key) : [] }
function setSelectedEnabled(enabled: boolean) {
  if (saving.value) return
  const keys = selectedRuleKeys.value.filter(key => visibleRules.value.some(rule => rule.key === key))
  for (const key of keys) rules[key].enabled = enabled
}
function discardChanges() {
  if (saving.value) return
  for (const [key, value] of Object.entries(baseline.value)) rules[key] = JSON.parse(JSON.stringify(value))
  saveError.value = ''
  saved.value = false
}
async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const response = await api.getAlertSettings()
    const received = response?.rules && typeof response.rules === 'object' ? response.rules : {}
    for (const [key, value] of Object.entries(received)) {
      if (value && typeof value === 'object') rules[key] = { ...(defaults[key] || { enabled: true, severity: 'medium' as AlertSeverity, cooldown_seconds: 60 }), ...value }
    }
    // Defaults fill in rules and optional fields absent from older configurations.
    for (const [key, value] of Object.entries(defaults)) rules[key] = { ...value, ...(received[key] || {}) }
    baseline.value = JSON.parse(JSON.stringify(rules))
    saved.value = false
  } catch (error: any) {
    loadError.value = error?.message || '告警配置读取失败，请检查服务连接后重试。'
  } finally {
    loading.value = false
  }
}
function validate(): { key: string; message: string } | null {
  for (const rule of ruleDefinitions) {
    const cfg = rules[rule.key]
    if (!Number.isInteger(cfg.cooldown_seconds) || cfg.cooldown_seconds < 1 || cfg.cooldown_seconds > 86400) return { key: rule.key, message: `${rule.label}的冷却时间需为 1–86400 的整数秒。` }
    for (const param of rule.params) {
      const value = cfg[param]
      const spec = paramDefinitions[param]
      if (typeof value !== 'number' || !Number.isFinite(value)) return { key: rule.key, message: `${rule.label}的${spec.label}不能为空。` }
      if (value < spec.min || value > spec.max || (!spec.step && !Number.isInteger(value))) return { key: rule.key, message: `${rule.label}的${spec.label}需为 ${spec.min}–${spec.max}${spec.step ? '' : ' 的整数'}。` }
    }
  }
  return null
}
async function save() {
  if (loading.value || saving.value || loadError.value || !changedRuleKeys.value.length) return
  saved.value = false
  const invalid = validate()
  if (invalid) {
    resetFilters()
    expandedRuleKey.value = invalid.key
    saveError.value = invalid.message
    await nextTick()
    if (typeof document !== 'undefined') {
      const detail = document.getElementById(`config-${invalid.key}`)
      detail?.scrollIntoView({ block: 'center' })
      detail?.querySelector<HTMLInputElement>('input:invalid, select:invalid')?.focus({ preventScroll: true })
    }
    return
  }
  saveError.value = ''
  saving.value = true
  const payload = JSON.parse(JSON.stringify(rules))
  try {
    await api.putAlertSettings({ rules: payload })
    baseline.value = payload
    saved.value = true
  } catch (error: any) {
    saveError.value = error?.message || '告警配置保存失败，请重试。'
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.alerts-page { display: flex; flex-direction: column; gap: 20px; min-width: 0; --rule-columns: minmax(190px, 1.25fr) minmax(200px, 1.6fr) 76px 84px 102px 64px; }
.page-heading { display: flex; justify-content: space-between; align-items: center; gap: 16px; }
.page-heading h2 { margin: 0; font-size: 23px; }
.page-heading p { margin: 5px 0 0; font-size: 13px; }
.rule-total { flex-shrink: 0; font-size: 12px; color: var(--muted); border: 1px solid var(--border); padding: 5px 10px; border-radius: 6px; }
.overview { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
.overview-item { text-align: left; border: 1px solid var(--border); border-radius: 10px; background: var(--panel); padding: 15px 18px 12px; cursor: pointer; min-width: 0; --tone: var(--muted); }
.overview-item:hover, .overview-item.active { border-color: var(--tone); background: var(--panel-alt); }
.tone-enabled { --tone: var(--ok); }.tone-high { --tone: var(--danger); }.tone-modified { --tone: var(--warn); }
.overview-label { display: flex; align-items: center; gap: 7px; font-size: 12px; color: var(--muted); }
.overview-label i { width: 6px; height: 6px; border-radius: 50%; background: var(--tone); }
.overview-value { display: block; margin: 5px 0 8px; font-size: 29px; font-weight: 650; line-height: 1.25; font-variant-numeric: tabular-nums; }
.tone-high .overview-value { color: var(--danger); }.overview-value small { font-size: 14px; font-weight: 400; color: var(--muted); }
.overview-hint { display: flex; justify-content: space-between; align-items: center; gap: 6px; font-size: 11px; color: var(--muted); }
.overview-hint > span { color: var(--tone); }
.rules-workspace { border: 1px solid var(--border); border-radius: 12px; overflow: hidden; background: var(--panel); }
.filter-panel { padding: 0 18px 16px; }
.category-tabs { display: flex; gap: 22px; border-bottom: 1px solid var(--border); margin-bottom: 16px; }
.category-tabs button { position: relative; border: 0; background: none; padding: 16px 0 13px; display: inline-flex; align-items: center; gap: 7px; font-size: 13px; color: var(--muted); cursor: pointer; white-space: nowrap; }
.category-tabs button.active { color: var(--accent); font-weight: 600; }
.category-tabs button.active::after { content: ''; position: absolute; bottom: -1px; left: 0; right: 0; height: 2px; background: var(--accent); }
.category-tabs button > span { font-size: 11px; padding: 0 5px; border-radius: 4px; background: var(--panel-alt); font-variant-numeric: tabular-nums; }
.search-row { display: flex; align-items: center; gap: 10px; }
.search-box { display: flex; align-items: center; gap: 9px; border: 1px solid var(--border); border-radius: 7px; padding: 0 11px; background: var(--bg); flex: 1; max-width: 430px; min-width: 0; }
.search-box:focus-within { border-color: var(--accent); }
.search-box svg { width: 17px; height: 17px; flex-shrink: 0; color: var(--muted); }
.search-box input { background: transparent; border: 0; width: 100%; min-height: 38px; font-size: 13px; outline: none; }
.search-box input::placeholder { color: var(--muted); }
.status-filter { border: 1px solid var(--border); border-radius: 7px; background: var(--bg); padding: 8px 10px; min-height: 40px; font-size: 13px; }
.text-button { background: none; border: 0; color: var(--accent); cursor: pointer; padding: 5px 0; font-size: 12px; }
.text-button:disabled { opacity: .5; cursor: default; }
.clear-filters { margin-left: auto; white-space: nowrap; }
.selection-toolbar { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; min-height: 48px; padding: 8px 18px; border-top: 1px solid var(--border); font-size: 12px; }
.select-all-label { display: inline-flex; align-items: center; gap: 10px; cursor: pointer; }
.alerts-page input[type="checkbox"] { accent-color: var(--accent); width: 15px; height: 15px; margin: 0; flex-shrink: 0; cursor: pointer; }
.compact-button { min-height: 30px; padding: 4px 10px; font-size: 12px; border-radius: 5px; }
.result-count { margin-left: auto; }
.list-columns, .rule-row { display: grid; grid-template-columns: var(--rule-columns); align-items: center; column-gap: 14px; }
.list-columns { padding: 10px 18px; background: var(--panel-alt); font-size: 11px; color: var(--muted); border-top: 1px solid var(--border); }
.list-columns > :first-child { padding-left: 25px; }.operation-heading { text-align: right; }
.group-heading { display: flex; align-items: center; gap: 8px; padding: 10px 18px; background: rgba(11, 17, 32, .48); border-top: 1px solid var(--border); }
.group-heading h3 { margin: 0; font-size: 12px; font-weight: 600; }
.group-heading > span { color: var(--muted); font-size: 11px; }
.rule-row { padding: 14px 18px; min-height: 65px; }
.rule-item + .rule-item { border-top: 1px solid var(--border); }
.rule-item:hover { background: rgba(27, 39, 66, .35); }
.rule-item.is-expanded { background: rgba(27, 39, 66, .4); }
.rule-item.is-modified { box-shadow: inset 2px 0 var(--warn); }
.rule-identity { display: flex; align-items: center; gap: 10px; min-width: 0; }
.rule-identity h4 { margin: 0; font-size: 13px; font-weight: 600; line-height: 1.5; }
.modified-label { font-size: 10px; color: var(--warn); }
.trigger-summary { margin: 0; font-size: 12px; color: var(--muted); line-height: 1.6; }
.severity-cell .badge { min-width: 30px; text-align: center; padding: 2px 8px; }
.cooldown-cell { font-size: 12px; font-variant-numeric: tabular-nums; }
.rule-toggle { display: inline-flex; align-items: center; gap: 7px; font-size: 11px; border: 0; background: none; padding: 7px 0; cursor: pointer; color: var(--muted); white-space: nowrap; }
.rule-toggle[aria-checked="true"] { color: var(--ok); }
.rule-toggle:disabled { opacity: .5; cursor: default; }
.toggle-track { width: 28px; height: 16px; padding: 2px; border-radius: 20px; background: var(--border); flex-shrink: 0; }
.toggle-track > span { display: block; width: 12px; height: 12px; border-radius: 50%; background: var(--text); transition: transform .15s; }
.rule-toggle[aria-checked="true"] .toggle-track { background: #15803d; }
.rule-toggle[aria-checked="true"] .toggle-track > span { transform: translateX(12px); }
.configure-button { display: inline-flex; align-items: center; justify-content: flex-end; gap: 7px; min-height: 32px; }
.chevron { display: inline-block; font-size: 17px; line-height: 1; }.chevron.rotated { transform: rotate(180deg); }
.is-disabled .rule-identity h4, .is-disabled .trigger-summary, .is-disabled .severity-cell, .is-disabled .cooldown-cell { opacity: .55; }
.rule-detail { padding: 0 18px 20px 43px; }
.rule-description { margin: 0 0 16px; color: var(--muted); font-size: 12px; line-height: 1.7; }
.disabled-hint { color: var(--warn); font-size: 12px; margin: 0 0 12px; }
.rule-fields { border: 0; padding: 0; margin: 0; min-width: 0; display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 16px; }
.rule-fields label { display: flex; flex-direction: column; align-self: start; gap: 6px; font-size: 12px; }
.rule-fields input, .rule-fields select { width: 100%; background: var(--bg); border: 1px solid var(--border); border-radius: 6px; padding: 8px 10px; min-height: 38px; font-size: 13px; }
.rule-fields small { font-size: 11px; color: var(--muted); }
.rule-fields:disabled { opacity: .5; }
.configuration-help { padding: 0 2px; font-size: 12px; color: var(--muted); line-height: 1.8; }
.configuration-help summary { cursor: pointer; width: fit-content; }
.configuration-help p { margin: 10px 0; max-width: 110ch; }
.help-links { display: flex; flex-wrap: wrap; gap: 22px; }.help-links a { color: var(--accent); }
.save-bar { position: sticky; bottom: 12px; z-index: 5; display: flex; align-items: center; justify-content: space-between; gap: 16px; background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 13px 18px; box-shadow: 0 6px 24px rgba(0, 0, 0, .25); }
.save-bar.has-changes { border-color: #8a702e; }
.save-status { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 12px; font-size: 12px; min-width: 0; }
.save-status strong { font-weight: 500; }.save-status strong:has(.pending-dot) { color: var(--warn); }
.pending-dot { display: inline-block; width: 6px; height: 6px; border-radius: 50%; background: var(--warn); margin-right: 7px; vertical-align: middle; }
.save-actions { display: flex; gap: 8px; flex-shrink: 0; }.save-actions .btn { font-size: 13px; }
.success-text { color: var(--ok); }.error-text { color: var(--danger); }
.message { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 14px 16px; border-radius: 8px; font-size: 13px; }
.error-message { color: var(--danger); border: 1px solid rgba(239,68,68,.35); background: rgba(239,68,68,.1); }
.loading-state { padding: 48px 20px; text-align: center; color: var(--muted); font-size: 13px; }
.empty-state { padding: 48px 18px; text-align: center; border-top: 1px solid var(--border); }.empty-state strong { font-size: 14px; }.empty-state p { font-size: 12px; margin: 8px 0 18px; }
.mobile-label { display: none; }
.sr-only { position: absolute; width: 1px; height: 1px; padding: 0; margin: -1px; overflow: hidden; clip: rect(0,0,0,0); white-space: nowrap; border: 0; }
@media (min-width: 1101px) and (max-width: 1279px), (min-width: 761px) and (max-width: 950px) {
  .alerts-page { --rule-columns: minmax(165px, 1.1fr) minmax(150px, 1.3fr) 48px 64px 90px 48px; }
  .list-columns, .rule-row { column-gap: 10px; }
  .rule-toggle { gap: 5px; }
}
@media (max-width: 760px) {
  .alerts-page { gap: 16px; }.page-heading { align-items: flex-start; }.page-heading h2 { font-size: 21px; }.rule-total { display: none; }
  .overview { gap: 8px; }.overview-item { padding: 10px 8px; }.overview-label { font-size: 11px; min-height: 32px; align-items: flex-start; gap: 4px; }.overview-label i { margin-top: 5px; flex-shrink: 0; }.overview-value { font-size: 24px; margin: 3px 0 0; }.overview-value small { font-size: 11px; }.overview-hint { display: none; }
  .filter-panel { padding: 0 12px 12px; }.category-tabs { gap: 8px 16px; flex-wrap: wrap; margin-bottom: 12px; padding-bottom: 2px; }.category-tabs button { padding: 12px 0 9px; font-size: 12px; }
  .search-row { flex-wrap: wrap; gap: 8px; }.search-box { max-width: none; flex-basis: 100%; }.status-filter { flex: 1; }.clear-filters { padding-inline: 8px; }
  .selection-toolbar { padding: 10px 12px; gap: 10px; }.compact-button { min-height: 34px; }.result-count { font-size: 11px; }
  .list-columns { display: none; }.group-heading { padding: 10px 12px; }
  .rule-row { grid-template-columns: minmax(0, 1fr) auto auto; column-gap: 12px; row-gap: 11px; padding: 14px 12px; }
  .rule-identity { grid-column: 1 / 3; grid-row: 1; }.rule-identity h4 { font-size: 14px; }.rule-toggle { grid-column: 3; grid-row: 1; min-height: 32px; }
  .trigger-summary { grid-column: 1 / -1; grid-row: 2; padding-left: 25px; }
  .severity-cell { grid-column: 1; grid-row: 3; padding-left: 25px; }.cooldown-cell { grid-column: 2; grid-row: 3; }.configure-button { grid-column: 3; grid-row: 3; }
  .mobile-label { display: inline; font-size: 11px; color: var(--muted); margin-right: 7px; }
  .rule-detail { padding: 0 12px 18px 37px; }.rule-fields { grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }.rule-fields input, .rule-fields select { font-size: 16px; }
  .save-bar { bottom: max(8px, env(safe-area-inset-bottom)); padding: 12px; flex-wrap: wrap; gap: 10px; }.save-status { width: 100%; }.save-actions { width: 100%; }.save-actions .btn-primary { flex: 1; }
}
@media (max-width: 420px) {
  .overview-hint { font-size: 10px; }.category-tabs { gap: 0 14px; }.rule-row { column-gap: 8px; }.mobile-label { margin-right: 5px; }.cooldown-cell { font-size: 11px; }.rule-fields { grid-template-columns: minmax(0, 1fr); }
}
@media (prefers-reduced-motion: reduce) { .toggle-track > span { transition: none; } }
@media (max-width: 640px) {
  .category-tabs { display: flex; flex-wrap: wrap; gap: 4px; }
  .category-tabs button { flex: 1 1 auto; min-height: 44px; }
  .overview .overview-hint { display: none; }
}
</style>
