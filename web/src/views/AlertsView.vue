<template>
  <div class="alerts-page">
    <div class="page-heading">
      <div>
        <h2>告警规则配置</h2>
        <p class="muted">配置每类告警是否启用、告警等级、冷却时间，以及适用的检测窗口和触发条件。</p>
      </div>
      <button class="btn btn-primary" :disabled="loading || saving || !!loadError" @click="save">
        {{ saving ? '保存中…' : '保存告警配置' }}
      </button>
    </div>

    <div v-if="loadError" class="err-banner">{{ loadError }}</div>
    <div v-if="saveError" class="err-banner">{{ saveError }}</div>
    <div v-if="saved" class="saved-banner">告警配置已保存并生效。</div>

    <div class="muted note card">
      冷却时间按告警类型和摄像头分别生效。禁区、宠物区、卧室和卫生间等范围请在「智能配置」的「区域标定」页签设置。
      全局置信度阈值仍在「设置与状态」页面统一管理。
    </div>

    <div class="selection-toolbar card" aria-label="批量选择告警规则">
      <label class="select-all-label">
        <input
          type="checkbox"
          :checked="allRulesSelected"
          :indeterminate="hasPartialSelection"
          :disabled="loading || !!loadError"
          @change="toggleSelectAll"
        />
        全选
      </label>
      <span class="muted selection-count">已选择 {{ selectedRuleKeys.length }} / {{ ruleDefinitions.length }} 项</span>
      <div class="selection-actions">
        <button class="btn" :disabled="!selectedRuleKeys.length || loading || saving || !!loadError" @click="setSelectedEnabled(true)">
          批量启用
        </button>
        <button class="btn" :disabled="!selectedRuleKeys.length || loading || saving || !!loadError" @click="setSelectedEnabled(false)">
          批量停用
        </button>
        <button class="btn" :disabled="!selectedRuleKeys.length || loading" @click="clearSelection">
          清空选择
        </button>
      </div>
    </div>

    <div class="rule-grid">
      <article v-for="rule in ruleDefinitions" :key="rule.key" class="card rule-card">
        <div class="rule-title-row">
          <div class="rule-heading">
            <label class="rule-select-label" :aria-label="`选择${rule.label}规则`">
              <input v-model="selectedRuleKeys" type="checkbox" :value="rule.key" :disabled="loading || !!loadError" />
            </label>
            <div>
              <h2>{{ rule.label }}</h2>
              <p class="muted description">{{ rule.description }}</p>
            </div>
          </div>
          <label class="switch-label">
            <input v-model="rules[rule.key].enabled" type="checkbox" />
            {{ rules[rule.key].enabled ? '启用' : '停用' }}
          </label>
        </div>

        <div class="rule-fields">
          <label>
            <span>告警等级</span>
            <select v-model="rules[rule.key].severity" :disabled="!rules[rule.key].enabled">
              <option value="low">低</option>
              <option value="medium">中</option>
              <option value="high">高</option>
            </select>
          </label>
          <label>
            <span>冷却时间（秒）</span>
            <input v-model.number="rules[rule.key].cooldown_seconds" type="number" min="1" max="86400" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('window_seconds')">
            <span>检测窗口（秒）</span>
            <input v-model.number="rules[rule.key].window_seconds" type="number" min="1" max="3600" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('min_hits')">
            <span>窗口内最少命中次数</span>
            <input v-model.number="rules[rule.key].min_hits" type="number" min="1" max="1000" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('duration_seconds')">
            <span>持续时间（秒）</span>
            <input v-model.number="rules[rule.key].duration_seconds" type="number" min="1" max="86400" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('still_seconds')">
            <span>静止阈值（秒）</span>
            <input v-model.number="rules[rule.key].still_seconds" type="number" min="1" max="86400" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('lying_seconds')">
            <span>非休息区躺卧信号阈值（秒）</span>
            <input v-model.number="rules[rule.key].lying_seconds" type="number" min="1" max="86400" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('min_signals')">
            <span>异常信号数量</span>
            <input v-model.number="rules[rule.key].min_signals" type="number" min="1" max="6" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('energy_threshold')">
            <span>动作能量阈值（0–1）</span>
            <input v-model.number="rules[rule.key].energy_threshold" type="number" min="0" max="1" step="0.01" :disabled="!rules[rule.key].enabled" />
          </label>
          <label v-if="rule.params.includes('stgcn_threshold')">
            <span>跌倒复核阈值（0–1）</span>
            <input v-model.number="rules[rule.key].stgcn_threshold" type="number" min="0" max="1" step="0.01" :disabled="!rules[rule.key].enabled" />
          </label>
        </div>
      </article>
    </div>

    <div class="save-row">
      <button class="btn btn-primary" :disabled="loading || saving || !!loadError" @click="save">
        {{ saving ? '保存中…' : '保存告警配置' }}
      </button>
      <span class="muted">修改后影响新触发的告警，不会删除已有告警记录。</span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { api, type AlertRuleConfig, type AlertSeverity } from '../api/client'

type ParamKey = 'window_seconds' | 'min_hits' | 'duration_seconds' | 'still_seconds' | 'lying_seconds' | 'min_signals' | 'energy_threshold' | 'stgcn_threshold'
interface RuleDefinition { key: string; label: string; description: string; params: ParamKey[] }

const ruleDefinitions: RuleDefinition[] = [
  { key: 'fall', label: '跌倒', description: '姿态模型识别到疑似跌倒；复核通过时为普通跌倒告警。', params: ['stgcn_threshold'] },
  { key: 'fall_suspect', label: '疑似跌倒', description: '跌倒复核分数低于复核阈值时产生中等级疑似告警。', params: [] },
  { key: 'child_danger', label: '儿童靠近危险区', description: '识别到儿童进入已标定的危险区域。', params: [] },
  { key: 'illness', label: '疑似突发不适', description: '多个姿态、静止、区域或近期告警信号达到设定数量时触发。', params: ['lying_seconds', 'still_seconds', 'min_signals', 'energy_threshold'] },
  { key: 'lying_long', label: '非休息区久卧', description: '识别到人员在休息区域外躺卧达到设定时长。', params: ['duration_seconds'] },
  { key: 'inactive', label: '长时间无明显动作', description: '非夜间且不在休息区域时，静止达到设定时长。', params: ['duration_seconds'] },
  { key: 'intrusion_away', label: '无人值守移动人员', description: '无人值守模式下，只要检测到移动人员就产生高等级入侵告警。', params: [] },
  { key: 'intrusion', label: '人员进入危险区', description: '非无人值守模式下，移动人员进入已标定危险区域时告警。', params: [] },
  { key: 'zone_dwell', label: '卫生间区域停留', description: '卫生间检测窗口内累计达到最少命中次数；不是连续停留计时。', params: ['window_seconds', 'min_hits'] },
  { key: 'night_wander', label: '夜间离开卧室', description: '夜间模式下检测到移动人员离开已标定卧室区域。', params: [] },
  { key: 'cat_zone', label: '宠物进入区域', description: '宠物进入已标定的宠物区域或危险区域。', params: [] },
  { key: 'fire', label: '明火', description: '检测窗口内累计达到最少命中次数。', params: ['window_seconds', 'min_hits'] },
  { key: 'smoke', label: '烟雾', description: '检测窗口内累计达到最少命中次数。', params: ['window_seconds', 'min_hits'] },
  { key: 'cry', label: '婴儿哭声', description: '音频模型识别到婴儿哭声。', params: [] },
  { key: 'scream', label: '呼救 / 尖叫', description: '音频模型识别到呼救或尖叫声。', params: [] },
  { key: 'audio_alarm', label: '报警器声音', description: '音频模型识别到烟雾或火警报警器声。', params: [] },
  { key: 'glass_break', label: '玻璃碎裂声', description: '音频模型识别到玻璃碎裂声。', params: [] },
  { key: 'pet_distress', label: '宠物异常叫声', description: '音频模型识别到宠物异常嘶叫或哀鸣。', params: [] },
]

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
const selectedRuleKeys = ref<string[]>([])
const loading = ref(false)
const saving = ref(false)
const saved = ref(false)
const loadError = ref('')
const saveError = ref('')
const allRulesSelected = computed(() => selectedRuleKeys.value.length === ruleDefinitions.length)
const hasPartialSelection = computed(() => selectedRuleKeys.value.length > 0 && !allRulesSelected.value)

function toggleSelectAll(event: Event) {
  const checked = (event.target as HTMLInputElement).checked
  selectedRuleKeys.value = checked ? ruleDefinitions.map((rule) => rule.key) : []
}

function clearSelection() {
  selectedRuleKeys.value = []
}

function setSelectedEnabled(enabled: boolean) {
  for (const key of selectedRuleKeys.value) {
    rules[key].enabled = enabled
  }
  saved.value = false
  saveError.value = ''
}

async function load() {
  loading.value = true
  loadError.value = ''
  try {
    const response = await api.getAlertSettings()
    const received = response?.rules && typeof response.rules === 'object' ? response.rules : {}
    for (const [key, value] of Object.entries(received)) {
      if (value && typeof value === 'object') {
        rules[key] = { ...(defaults[key] || { enabled: true, severity: 'medium' as AlertSeverity, cooldown_seconds: 60 }), ...value }
      }
    }
    // Defaults also fill in rules or optional fields absent from older saved configurations.
    for (const [key, value] of Object.entries(defaults)) {
      rules[key] = { ...value, ...(received[key] || {}) }
    }
  } catch (error: any) {
    loadError.value = error?.message || '告警配置读取失败，请检查服务连接后重试。'
  } finally {
    loading.value = false
  }
}

function validate(): string {
  for (const rule of ruleDefinitions) {
    const cfg = rules[rule.key]
    if (!Number.isFinite(cfg.cooldown_seconds) || cfg.cooldown_seconds < 1 || cfg.cooldown_seconds > 86400) {
      return `${rule.label}的冷却时间需为 1–86400 秒。`
    }
    for (const param of rule.params) {
      const value = cfg[param]
      if (typeof value !== 'number' || !Number.isFinite(value)) return `${rule.label}的配置项不能为空。`
      if ((param === 'window_seconds' && (value < 1 || value > 3600)) ||
          (param === 'min_hits' && (value < 1 || value > 1000)) ||
          (param === 'duration_seconds' && (value < 1 || value > 86400)) ||
          ((param === 'still_seconds' || param === 'lying_seconds') && (value < 1 || value > 86400)) ||
          (param === 'min_signals' && (value < 1 || value > 6)) ||
          ((param === 'energy_threshold' || param === 'stgcn_threshold') && (value < 0 || value > 1))) {
        return `${rule.label}的${paramLabel(param)}超出允许范围。`
      }
    }
  }
  return ''
}

function paramLabel(param: ParamKey): string {
  const labels: Record<ParamKey, string> = {
    window_seconds: '检测窗口', min_hits: '最少命中次数', duration_seconds: '持续时间',
    still_seconds: '静止阈值', lying_seconds: '躺卧阈值', min_signals: '异常信号数量', energy_threshold: '动作能量阈值', stgcn_threshold: '跌倒复核阈值',
  }
  return labels[param]
}

async function save() {
  saved.value = false
  saveError.value = validate()
  if (saveError.value) return
  saving.value = true
  try {
    await api.putAlertSettings({ rules: JSON.parse(JSON.stringify(rules)) })
    saved.value = true
    saveError.value = ''
  } catch (error: any) {
    saveError.value = error?.message || '告警配置保存失败。'
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<style scoped>
.alerts-page { display: flex; flex-direction: column; gap: 16px; min-width: 0; }
.page-heading { display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; }
.page-heading h2 { margin: 0; font-size: clamp(22px, 3vw, 30px); }
.page-heading p { margin: 6px 0 0; }
.note { line-height: 1.7; }
.selection-toolbar { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; }
.select-all-label, .rule-select-label { display: inline-flex; align-items: center; gap: 7px; cursor: pointer; }
.selection-count { font-size: 13px; }
.selection-actions { display: flex; align-items: center; gap: 8px; margin-left: auto; flex-wrap: wrap; }
.rule-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
.rule-card { display: flex; flex-direction: column; gap: 16px; }
.rule-title-row { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; }
.rule-heading { display: flex; align-items: flex-start; gap: 10px; min-width: 0; }
.rule-select-label { padding-top: 3px; }
.rule-title-row h2 { margin: 0; font-size: 18px; }
.description { margin: 5px 0 0; font-size: 13px; }
.switch-label { white-space: nowrap; display: flex; align-items: center; gap: 6px; font-size: 13px; }
.rule-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px; }
.rule-fields label { display: flex; flex-direction: column; gap: 5px; font-size: 13px; }
.rule-fields input, .rule-fields select { width: 100%; background: var(--panel-alt); border: 1px solid var(--border); border-radius: 7px; padding: 8px 10px; }
.rule-fields :disabled { opacity: .55; }
.save-row { display: flex; align-items: center; gap: 14px; flex-wrap: wrap; }
.saved-banner { color: #86efac; background: rgba(34,197,94,.12); border: 1px solid rgba(34,197,94,.3); border-radius: 8px; padding: 10px 12px; }
.alert-config-link { color: var(--accent); text-decoration: underline; font-size: 13px; }
@media (max-width: 850px) { .rule-grid { grid-template-columns: 1fr; } }
@media (max-width: 560px) { .page-heading { flex-direction: column; } .rule-fields { grid-template-columns: 1fr; } .selection-actions { width: 100%; margin-left: 0; } }
</style>
