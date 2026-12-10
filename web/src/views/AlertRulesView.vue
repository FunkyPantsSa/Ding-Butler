<template>
  <div class="rules-view" :class="{ 'editor-open': editing }">
    <div class="rules-library">
    <header class="page-heading">
      <h2>自定义规则</h2>
      <div class="actions"><button class="btn" :disabled="loading || busy" @click="load">刷新</button><button class="btn btn-primary" :disabled="loading || !!loadError || busy || saving" @click="openNew()">＋ 新建规则</button></div>
    </header>
    <p v-if="loadError" class="error" role="alert">{{ loadError }}</p>
    <p v-if="actionError" class="error" role="alert">{{ actionError }}</p>
    <p v-if="message" class="success" role="status">{{ message }}</p>
    <div v-if="frameRulesAvailable" class="rule-presets">
      <button class="btn preset" :disabled="loading || busy || saving" @click="openNew('zone.visit_recorded', 'PET', '记录宠物停留')">
        <strong>记录区域停留</strong><span>记录每次停留的起止与时长</span>
      </button>
      <button class="btn preset" :disabled="loading || busy || saving" @click="openNew('presence.started', 'PERSON', '人员出现')">
        <strong>人员出现提醒</strong><span>每次出现时提醒一次</span>
      </button>
    </div>
    <details class="card templates"><summary>从常用场景新建</summary>
      <div class="actions">
        <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openSofa">猫咪待在沙发</button>
        <button v-if="frameRulesAvailable" class="btn" :disabled="loading || busy || saving" @click="openNew('presence.accumulated_dwell', 'PET', '宠物累计停留')">累计停留提醒</button>
        <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.entered')">猫进入区域</button>
        <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.exited')">猫离开与计时</button>
        <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('zone.dwell_threshold')">连续停留提醒</button>
        <button class="btn" :disabled="loading || !!loadError || busy || saving" @click="openNew('window.count_reached')">火焰窗口确认</button>
      </div>
    </details>
    <section>
      <div class="list-heading"><h3>我的规则</h3><label class="muted"><input v-model="enabledOnly" type="checkbox" /> 只显示已启用</label></div>
      <p v-if="loading" class="card muted" role="status">正在加载告警规则…</p>
      <p v-else-if="!visibleRules.length" class="card empty">{{ enabledOnly ? '没有已启用的自定义规则。' : '还没有自定义规则，点击「新建规则」或选择常用场景。' }}</p>
      <div class="rule-list"><article v-for="rule in visibleRules" :key="rule.id" class="card rule-card">
        <div class="list-heading"><div><h4>{{ rule.definition.name }}</h4><small class="muted">{{ triggerNames[rule.definition.when.event] }} · {{ streamNames(rule.definition.scope.stream_ids) }} · 修订 {{ rule.revision }}</small></div><span :class="['badge', rule.definition.enabled ? (rule.runtime_status === 'available' || rule.runtime_status === 'active' ? 'badge-ok' : 'badge-medium') : 'badge-neutral']">{{ rule.definition.enabled ? statusLabel(rule.runtime_status) : '已停用' }}</span></div>
        <p>{{ rule.summary }}</p><p v-if="rule.reason" class="warning">{{ rule.reason }}</p>
        <div class="actions">
          <button class="btn" :disabled="busy || loading || saving" @click="openEdit(rule)">编辑</button>
          <button class="btn" :disabled="busy || loading || saving" @click="toggleRule(rule)">{{ rule.definition.enabled ? '停用' : '启用' }}</button>
          <details v-dismiss-action-menu><summary>更多操作</summary><div class="actions">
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
    <details class="card capability-panel"><summary>识别能力状态</summary><div class="capabilities"><div v-for="item in capabilities" :key="item.id"><strong>{{ item.label }}</strong><span>{{ statusLabel(item.status, '可用') }}</span><small v-if="item.reason">{{ item.reason }}</small></div></div></details>
    <details class="card builtin-list"><summary>内置规则与默认模板（{{ builtinRules.length }}）</summary><RouterLink class="btn" to="/alerts">管理内置告警参数</RouterLink><div v-for="rule in builtinRules" :key="rule.id" class="builtin-row"><div><strong>{{ rule.definition.name }}</strong><p class="muted">{{ rule.summary }}</p><small v-if="rule.reason" class="warning">{{ rule.reason }}</small></div><span class="badge badge-neutral">{{ rule.definition.enabled ? statusLabel(rule.runtime_status) : '已停用' }}</span><button class="btn" :disabled="busy || loading || saving" @click="toggleRule(rule)">{{ rule.definition.enabled ? '停用' : '启用' }}</button></div></details>

    </div>
    <section v-if="editing" ref="editor" class="card rule-editor" tabindex="-1" aria-labelledby="rule-editor-title">
      <div class="list-heading"><h3 id="rule-editor-title" tabindex="-1">{{ editingId ? '编辑规则' : '新建规则' }}</h3><button class="btn" :disabled="saving" @click="dismissEditor">返回我的规则</button></div>
      <nav class="rule-steps" aria-label="规则编辑步骤">
        <button v-for="(label, index) in ruleSteps" :key="label" type="button" class="btn"
          :aria-current="editorStep === index ? 'step' : undefined" @click="editorStep = index">{{ label }}</button>
      </nav>
      <form novalidate @submit.prevent="saveRule">
        <fieldset v-show="editorStep === 0" data-step="0" :disabled="saving"><legend>观察什么</legend><div class="fields">
          <label for="rule-name">规则名称<input id="rule-name" v-model="draft.name" class="input" required maxlength="100" /></label>
          <label for="rule-stream">摄像头<select id="rule-stream" v-model="draft.streamId" class="input" required @change="changeStream"><option value="" disabled>请选择摄像头</option><option v-for="stream in streams" :key="stream.id" :value="stream.id">{{ stream.name || stream.id }}</option></select></label>
          <label for="rule-capability">识别能力<select id="rule-capability" v-model="draft.capability" class="input" @change="changeCapability"><option v-for="item in editorCapabilities" :key="item.id" :value="item.id">{{ item.label }} · {{ statusLabel(item.status) }}</option></select></label>
          <label v-if="draft.capability === 'PET'" for="rule-species">宠物类别<select id="rule-species" v-model="draft.species" class="input"><option value="">所有宠物</option><option value="cat">仅猫</option><option value="dog">仅狗</option></select></label>

          <label v-if="isFrameRule" for="rule-statistics-scope">统计范围
            <select id="rule-statistics-scope" class="input" :value="statisticsScope"
              @change="changeStatisticsScope(($event.target as HTMLSelectElement).value as RuleStatisticsScope)">
              <option value="overall">按整体</option><option value="track">{{ singleTargetLabel }}</option>
            </select>
            <small class="muted">{{ statisticsScope === 'overall' ? '同一帧里有多个目标时，整体只计一次。' : '每条轨迹分别计数，分析会话重启后重新关联。' }}</small>
          </label>
          <label v-if="requiresZone || selectedCapability?.spatial || draft.zoneId" for="rule-zone">观察区域
            <select id="rule-zone" v-model="draft.zoneId" class="input" :required="requiresZone || sofaPreset">
              <option value="">{{ requiresZone || sofaPreset ? '请选择标定区域' : '整个画面' }}</option>
              <option v-if="draft.zoneId && !selectedZones.some(zone => zone.id === draft.zoneId)" :value="draft.zoneId">原区域不可用 · {{ draft.zoneId }}</option>
              <option v-for="zone in selectedZones" :key="zone.id" :value="zone.id">{{ zone.name }}</option>
            </select>
            <small><RouterLink :to="{ name: 'calibration', query: { stream_id: draft.streamId, from: 'rule' } }">前往区域标定</RouterLink></small>
          </label>
          <figure v-if="selectedCapability?.spatial && zonePreviewURL && selectedZones.some(zone => zone.points?.length)" class="rule-zone-map">
            <div class="zone-preview">
              <img :src="zonePreviewURL" alt="当前摄像头的标定底图" />
              <svg viewBox="0 0 1 1" preserveAspectRatio="none" aria-label="从标定底图选择区域">
                <polygon v-for="zone in selectedZones.filter(item => (item.points?.length || 0) >= 3)" :key="zone.id"
                  :points="zone.points!.map(point => point.join(',')).join(' ')" role="button" tabindex="0"
                  :aria-label="zone.name" :aria-pressed="draft.zoneId === zone.id" @click="draft.zoneId = zone.id"
                  @keydown.enter.prevent="draft.zoneId = zone.id" @keydown.space.prevent="draft.zoneId = zone.id">
                  <title>{{ zone.name }}</title>
                </polygon>
              </svg>
            </div>
            <figcaption class="muted">点击画面选择区域。区域重叠时可用上方下拉框。</figcaption>
          </figure>
          </div>
          <p v-if="sourceDefinition && sourceDefinition.scope.stream_ids.length > 1 && !narrowedCameraScope" class="muted">
            完整摄像头范围为 {{ streamNames(sourceDefinition.scope.stream_ids) }}。
            <button type="button" class="btn" @click="narrowedCameraScope = true">仅使用当前摄像头</button>
          </p>
          <p v-if="sourceDefinition?.scope.modes && sourceDefinition.scope.modes.length > 1" class="muted">
            当前规则包含多种模式 {{ sourceDefinition.scope.modes.join('、') }}。选择另一模式将替换这一范围。
          </p>
          <p v-if="frameSourceWarning || selectedCapability?.reason" class="warning">{{ frameSourceWarning || selectedCapability?.reason }}</p>
          <p v-if="draft.zoneId && selectedStreamStale" class="warning">摄像头视角已变化，重新标定后才能在此区域运行。</p>
        </fieldset>
        <fieldset v-show="editorStep === 1" data-step="1" :disabled="saving"><legend>触发条件</legend><div class="fields">
          <label for="rule-trigger">触发方式
            <select id="rule-trigger" :value="draft.trigger" class="input" @change="changeTrigger(($event.target as HTMLSelectElement).value as RuleTrigger)">
              <option v-for="trigger in triggerOptions" :key="trigger" :value="trigger">{{ triggerNames[trigger] }}</option>
            </select>
            <small v-if="draft.trigger === 'presence.started'" class="muted">首次有效看到目标时判断一次；确认离开后再次出现会开启新访问。</small>
            <small v-if="recordingOnly" class="muted">在事件时间线更新访问记录，结束后可查看最终时长。</small>
          </label>
          <template v-if="draft.trigger === 'attribute.threshold'"><label for="rule-attribute">属性<select id="rule-attribute" v-model="draft.attribute" class="input"><option value="lying_sec">躺卧时间（秒）</option><option value="still_sec">静止时间（秒）</option><option value="energy">动作能量（0–1）</option><option value="stgcn_prob">跌倒复核分数（0–1）</option></select></label><label for="rule-attribute-operator">比较方式<select id="rule-attribute-operator" v-model="draft.attributeOperator" class="input"><option value="gte">大于或等于</option><option value="gt">大于</option><option value="lte">小于或等于</option><option value="lt">小于</option><option value="eq">等于</option></select></label><label for="rule-attribute-value">属性阈值<input id="rule-attribute-value" v-model.number="draft.attributeValue" class="input" type="number" min="0" max="86400" step="any" /></label></template>
          <template v-if="draft.trigger === 'window.count_reached'">
            <label for="window-duration">滚动窗口（秒）<input id="window-duration" v-model.number="draft.windowSeconds" class="input" type="number" min="0.1" max="3600" step="0.001" required /></label>
            <label for="window-hits">{{ isFrameRule ? '最少命中帧数' : '最少命中次数' }}
              <input id="window-hits" v-model.number="draft.minHits" class="input" type="number" min="1" max="1000" required />
            </label>
          </template>
          <label v-if="draft.trigger === 'presence.accumulated_dwell'" for="accumulation-window">统计窗口（秒）
            <input id="accumulation-window" v-model.number="draft.accumulationSeconds" class="input" type="number" min="0.1" max="3600" step="0.001" required />
          </label>
          <label v-if="draft.trigger === 'zone.dwell_threshold' || draft.trigger === 'presence.accumulated_dwell'" for="dwell-duration">
            {{ draft.trigger === 'presence.accumulated_dwell' ? '累计停留阈值（秒）' : '连续停留阈值（秒）' }}
            <input id="dwell-duration" v-model.number="draft.durationSeconds" class="input" type="number"
              :min="draft.trigger === 'presence.accumulated_dwell' ? 0.001 : 0.1"
              :max="draft.trigger === 'presence.accumulated_dwell' ? draft.accumulationSeconds : 86400" step="0.001" required />
            <small v-if="draft.trigger === 'presence.accumulated_dwell'" class="muted">停留阈值不能超过统计窗口。</small>
          </label>
        </div></fieldset>
        <fieldset v-show="editorStep === 2" data-step="2" :disabled="saving"><legend>{{ recordingOnly ? '记录方式' : '提醒方式' }}</legend><div class="fields">
          <p v-if="recordingOnly" class="muted">仅生成停留记录，无告警推送。</p>
          <template v-else>
            <label for="rule-severity">告警等级<select id="rule-severity" v-model="draft.severity" class="input"><option value="low">低</option><option value="medium">中</option><option value="high">高</option></select></label>
            <label for="rule-cooldown">冷却时间（秒）<input id="rule-cooldown" v-model.number="draft.cooldownSeconds" class="input" type="number" min="0" max="86400" required />
              <small class="muted">0 表示关闭额外的冷却限制。</small>
            </label>
            <label for="rule-cooldown-scope">冷却适用范围
              <select id="rule-cooldown-scope" v-model="draft.cooldownScope" class="input">
                <option value="">默认 · {{ cooldownScope === 'rule_entity_session' ? '按轨迹' : cooldownScope === 'once_per_visit' ? '每次访问' : '共享冷却' }}</option>
                <option v-if="!isFrameRule && triggerIsZone" value="once_per_visit">每次区域访问</option>
                <option v-if="!isFrameRule || statisticsScope === 'track'" value="rule_entity_session">同一会话内目标</option>
                <option value="rule_camera">{{ isFrameRule ? '共享冷却' : '同一摄像头' }}</option>
                <option v-if="draft.zoneId && (!isFrameRule || draft.cooldownScope === 'rule_zone')" value="rule_zone">同一区域共享冷却</option>
              </select>
              <small v-if="isFrameRule" class="muted">共享冷却以同一规则、摄像头和观察区域为范围。</small>
            </label>
          </template>
          <label for="rule-enabled" class="checkbox-field"><input id="rule-enabled" v-model="draft.enabled" type="checkbox" /> 保存后启用</label>
        </div></fieldset>
        <details v-show="editorStep === 2" class="advanced"><summary>高级设置</summary><fieldset data-step="2" :disabled="saving"><legend>筛选、时段与重复提醒</legend><div class="fields">
          <label for="rule-description">说明（可选）<input id="rule-description" v-model="draft.description" class="input" maxlength="1000" /></label>
          <label for="rule-confidence-inherit" class="checkbox-field"><input id="rule-confidence-inherit" v-model="draft.inheritConfidence" type="checkbox" /> 继承全局置信度门槛</label>
          <label for="rule-confidence">最低置信度<input id="rule-confidence" v-model.number="draft.confidence" :disabled="draft.inheritConfidence" class="input" type="number" :min="confidenceFloor" max="1" step="any" /><small class="muted">不能低于全局接收门槛 {{ confidenceFloor }}</small></label>
          <label v-if="draft.capability === 'POSE'" for="rule-posture">姿态筛选<select id="rule-posture" v-model="draft.posture" class="input"><option value="">任意姿态</option><option value="stand">站立</option><option value="sit">坐姿</option><option value="lie">躺卧</option></select></label>
          <template v-if="draft.capability === 'PERSON' || draft.capability === 'POSE'"><label for="rule-is-child">儿童属性筛选<select id="rule-is-child" v-model="draft.isChild" class="input"><option value="">不限定</option><option value="true">检测器标记为儿童</option><option value="false">检测器标记为非儿童</option></select></label><label v-if="draft.capability === 'PERSON'" for="rule-moved">移动状态<select id="rule-moved" v-model="draft.moved" class="input"><option value="">不限定</option><option value="true">已检测到移动</option><option value="false">未检测到移动</option></select></label><label v-if="draft.capability === 'POSE'" for="rule-fall-candidate">跌倒候选<select id="rule-fall-candidate" v-model="draft.fallCandidate" class="input"><option value="">不限定</option><option value="true">存在跌倒候选</option><option value="false">无跌倒候选</option></select></label></template>
          <label v-if="hasConfirmation" for="inside-hits">进入连续确认次数<input id="inside-hits" v-model.number="draft.insideHits" class="input" type="number" min="1" max="20" /></label>
          <label v-if="hasConfirmation" for="outside-hits">离开连续确认次数<input id="outside-hits" v-model.number="draft.outsideHits" class="input" type="number" min="1" max="20" /></label>
          <label v-if="hasConfirmation" for="lost-grace">短遮挡宽限（秒）<input id="lost-grace" v-model.number="draft.graceSeconds" class="input" type="number" min="0.1" max="60" step="0.001" /></label>
          <label v-if="hasConfirmation" for="max-gap">连续观测最大间隔（秒）<input id="max-gap" v-model.number="draft.gapSeconds" class="input" type="number" min="0.1" max="60" step="0.001" /></label>
          <label v-if="draft.trigger === 'zone.dwell_threshold'" for="dwell-repeat">重复提醒间隔（秒）<input id="dwell-repeat" v-model.number="draft.repeatSeconds" class="input" type="number" min="0" max="86400" /><small class="muted">0 表示每次访问仅提醒一次。</small></label>
          <label v-if="draft.trigger==='window.count_reached'" for="window-trigger-mode">窗口触发方式<select id="window-trigger-mode" v-model="draft.windowTriggerMode" class="input"><option value="threshold_crossing">首次达标时触发</option><option value="every_hit">达标后每次命中均触发</option></select></label>
          <label v-if="!isFrameRule && draft.trigger==='window.count_reached'" for="window-count-scope">窗口计数范围<select id="window-count-scope" v-model="draft.windowCountScope" class="input"><option value="">{{ draft.windowTriggerMode === 'every_hit' ? '沿用原计数范围' : (windowTracksTargets ? '默认按同一目标' : '默认按同一摄像头') }}</option><option value="camera">同一摄像头</option><option v-if="windowTracksTargets" value="target">同一分析会话内的目标</option></select></label>
          <label for="rule-mode">摄像头模式<select id="rule-mode" v-model="draft.mode" class="input"><option value="">全部模式</option><option value="home">居家</option><option value="away">无人值守</option><option value="pet">宠物看护</option><option value="night">夜间</option></select></label>
          <label for="rule-schedule" class="checkbox-field"><input id="rule-schedule" v-model="draft.scheduleEnabled" type="checkbox" /> 限定每天生效时段</label><template v-if="draft.scheduleEnabled"><label for="schedule-timezone">时区<input id="schedule-timezone" v-model="draft.timezone" class="input" required maxlength="64" placeholder="Asia/Shanghai" /><small class="muted">默认 Asia/Shanghai 为北京时间。</small></label><label for="schedule-start">每天开始<input id="schedule-start" v-model="draft.scheduleStart" class="input" type="time" required /></label><label for="schedule-end">每天结束<input id="schedule-end" v-model="draft.scheduleEnd" class="input" type="time" required /><small class="muted">结束早于开始表示跨越午夜。</small></label></template>
          <label v-if="!recordingOnly" for="rule-event-type">事件类型（留空自动生成）<input id="rule-event-type" v-model="draft.eventType" class="input" maxlength="64" placeholder="例如 zone_enter" /></label>

        </div></fieldset></details>
        <div v-if="editorStep === 2" class="draft-summary">
          <strong>当前条件</strong><p>{{ draftSummary }}</p>
          <p v-if="!recordingOnly" class="muted">通知继承系统渠道。<RouterLink :to="{ name: 'settings', query: { section: 'notifications' } }">查看通知设置</RouterLink></p>
        </div>
        <div v-if="validation" class="validation-box" aria-live="polite"><strong>{{ validation.valid ? '规则摘要' : '请检查以下字段' }}</strong><p v-if="validation.valid">{{ validation.summary }}</p><ul v-else class="error"><li v-for="error in validation.errors" :key="error.field"><a href="#rule-editor-title" @click.prevent="focusError(error.field)">{{ fieldLabel(error.field) }}：{{ error.message }}</a></li></ul><p v-if="validation.runtime_status" class="muted">运行状态 · {{ statusLabel(validation.runtime_status) }}</p><p v-if="validation.reason" class="warning">{{ validation.reason }}</p><p v-for="warning in validation.warnings || []" :key="warning" class="warning">{{ warning }}</p></div>
        <p v-if="saveError" class="error" role="alert">{{ saveError }}</p><p v-if="conflicted" class="warning">服务器上的规则已被修改。当前草稿已保留，请复制内容或重新加载最新版本后再保存。<button type="button" class="btn" :disabled="saving" @click="reloadEditing">载入最新修订</button></p>
        <div v-if="editorStep < 2" class="actions editor-actions">
          <button type="button" class="btn btn-primary" @click="editorStep++">下一步</button>
        </div>
        <div v-else class="actions editor-actions"><button type="button" class="btn" :disabled="saving" @click="openDraftSimulation">试运行当前草稿</button><button type="button" class="btn" :disabled="saving || validating" @click="validateRule">{{ validating ? '校验中…' : '预览规则摘要' }}</button><button type="submit" class="btn btn-primary" :disabled="saving || validating || conflicted">{{ saving ? '保存中…' : '保存规则' }}</button><span class="muted">{{ editingId ? `基于修订 ${editingRevision} 保存` : '新规则仅影响保存后的观测' }}</span></div>
      </form>
    </section>
    <div v-if="archiveTarget" class="dialog-mask" v-escape-dismiss="cancelArchive" @click.self="cancelArchive"><section class="card dialog" role="dialog" aria-modal="true" aria-labelledby="archive-title"><h3 id="archive-title">归档「{{ archiveTarget.definition.name }}」</h3><p>停止后续评估并从规则列表移除，已有告警和触发证据继续保留。</p><div class="actions"><button class="btn" :disabled="busy" @click="cancelArchive">取消</button><button class="btn btn-danger" :disabled="busy" @click="archiveRule">确认归档</button></div></section></div>
    <section v-if="simulationRule || simulatingDraft" ref="simulationPanel" class="card simulation">
      <div class="list-heading">
        <h3>历史试运行 · {{ simulatingDraft ? (draft.name || '当前草稿') : simulationRule?.definition.name }}</h3>
        <button class="btn" @click="closeSimulation">关闭</button>
      </div>
      <p class="muted">{{ simulationIsFrame
        ? '用所选时段内保留的采样帧重新评估，最多保留最近 24 小时的完整帧。试运行不会写入记录或发送告警。'
        : '用保留的正向观测预估命中。试运行无需启用规则，也不会发送告警。' }}</p>
      <form class="actions" @submit.prevent="runSimulation">
        <label for="simulate-from">开始时间<input id="simulate-from" v-model="simulationFrom" class="input" type="datetime-local" step="1" required /></label>
        <label for="simulate-to">结束时间<input id="simulate-to" v-model="simulationTo" class="input" type="datetime-local" step="1" required /></label>
        <button class="btn" :disabled="simulating">{{ simulating ? '试运行中…' : simulationIsFrame ? '运行（最多 1000 帧）' : '运行（最多 1000 条观测）' }}</button>
      </form>
      <p v-if="simulationError" class="error" role="alert">{{ simulationError }}</p>
      <template v-if="simulation">
        <p role="status">
          已评估 {{ simulation.observation_count }} {{ simulationIsFrame ? '帧' : '条观测' }}，
          <template v-if="simulationRecordsOnly">预估记录 {{ simulatedVisits }} 次访问。</template>
          <template v-else>预估 {{ simulation.matches?.length || 0 }} 次告警。</template>
        </p>
        <p v-if="simulation.history_incomplete" class="warning">历史观测不完整，结果仅基于仍可读取的数据。</p>
        <p v-if="simulation.truncated" class="warning">达到本次试运行上限。可缩小时间范围后重试。</p>
        <p v-for="limitation in simulation.limitations || []" :key="limitation" class="warning">{{ limitation }}</p>
        <details v-if="simulation.known_detections?.length">
          <summary>已知检测轨迹（{{ simulation.known_detections.length }} 条）</summary>
          <p class="muted">这些正向检测补充时间与轨迹线索，不能确认空置或稳定物种。</p>
          <ul class="simulation-steps">
            <li v-for="item in simulation.known_detections" :key="item.event_id">
              {{ formatTime(item.wall_time_ms) }} · {{ streamNames([item.stream_id]) }}
              <span v-if="item.track_id"> · 轨迹 {{ item.track_id }}</span>
              <span v-if="item.raw_species"> · 原始标签 {{ speciesLabel(item.raw_species) }}</span>
            </li>
          </ul>
        </details>
        <div v-if="simulation.steps?.length" class="simulation-steps">
          <div v-for="(step, index) in simulation.steps" :key="index">
            <strong>{{ simulationReason(step.reason) || step.event_id || `观测 ${index + 1}` }}</strong>
            <span v-if="step.wall_time_ms" class="muted"> · {{ formatTime(step.wall_time_ms) }}</span>
            <p v-if="step.evidence?.zone_name || step.evidence?.track_id" class="muted">
              {{ [step.evidence.zone_name, step.evidence.track_id && '轨迹 ' + step.evidence.track_id].filter(Boolean).join(' · ') }}
            </p>
            <p v-if="step.evidence?.hit_count != null">窗口命中 {{ step.evidence.hit_count }} {{ simulationIsFrame ? '帧' : '次' }}<template v-if="step.evidence.min_hits != null"> / {{ step.evidence.min_hits }} 门槛</template></p>
            <p v-if="step.evidence?.observed_duration_ms != null">
              {{ step.evidence.accumulation_window_ms ? '窗口累计' : '估算停留' }} {{ secondsLabel(step.evidence.observed_duration_ms) }}
              <template v-if="step.evidence.minimum_duration_ms"> · 阈值 {{ secondsLabel(step.evidence.minimum_duration_ms) }}</template>
            </p>
            <p v-if="step.evidence?.cooldown_until_ms && step.reason === 'cooldown_active'">冷却至 {{ formatTime(step.evidence.cooldown_until_ms) }}</p>
          </div>
        </div>
      </template>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { RouterLink, onBeforeRouteLeave } from 'vue-router'
import { api, type StreamItem, type AlertSeverity } from '../api/client'
import { alertRulesAPI, type AlertCapability, type AlertRuleRecord, type RuleDefinition, type RuleTrigger, type RuleValidation, type RuleSimulation, type RuleCooldownScope, type RuleStatisticsScope } from '../api/alertRules'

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
type RuleZone = { id: string; name: string; enabled?: boolean; points?: number[][] }
type RuleCalibration = { snapshot_url?: string | null; stale?: boolean; calibration?: { polygons?: Record<string, RuleZone[]> } | null }
const cameraCapabilities = ref<AlertCapability[]>([])
const calibrations = ref<Record<string, RuleCalibration>>({}), confidenceFloor = ref(0.5)
const loading = ref(false), busy = ref(false), loadError = ref(''), actionError = ref(''), message = ref(''), enabledOnly = ref(false)
const ruleSteps = ['观察范围', '触发条件', '提醒与验证']
const editorStep = ref(0)
const sourceDefinition = ref<RuleDefinition | null>(null)
const narrowedCameraScope = ref(false)
const editing = ref(false), editingId = ref(''), editingRevision = ref(0), editor = ref<HTMLElement | null>(null)
const saving = ref(false), validating = ref(false), validation = ref<RuleValidation | null>(null), saveError = ref(''), conflicted = ref(false)
const archiveTarget = ref<AlertRuleRecord | null>(null), simulationRule = ref<AlertRuleRecord | null>(null), simulation = ref<RuleSimulation | null>(null)
const simulating = ref(false), simulationError = ref(''), simulationFrom = ref(''), simulationTo = ref('')
const simulatingDraft = ref(false), simulationPanel = ref<HTMLElement | null>(null)
let active = true, loadSequence = 0, capabilitySequence = 0, draftRevision = 0, editorSequence = 0, simulationSequence = 0
const defaultZoneGapSeconds = 1.5
const triggerNames: Record<RuleTrigger, string> = {
  'presence.started': '出现提醒',
  'zone.visit_recorded': '仅记录停留',
  'zone.dwell_threshold': '连续停留满时提醒',
  'presence.accumulated_dwell': '累计停留满时提醒',
  'detection.match': '每次检测匹配',
  'window.count_reached': '窗口内累计命中',
  'zone.entered': '确认进入区域',
  'zone.exited': '确认离开区域',
  'attribute.threshold': '姿态属性阈值',
  'legacy.builtin': '内置规则',
}
const initialDraft = () => ({ name: '', description: '', eventType: '', cooldownScope: '' as '' | RuleCooldownScope, statisticsScope: '' as '' | RuleStatisticsScope, accumulationSeconds: 3600, streamId: '', capability: 'PET', species: 'cat', trigger: 'zone.entered' as RuleTrigger, zoneId: '', insideHits: 2, outsideHits: 2, graceSeconds: defaultZoneGapSeconds, gapSeconds: defaultZoneGapSeconds, durationSeconds: 60, windowSeconds: 6, minHits: 2, windowTriggerMode: 'threshold_crossing' as 'threshold_crossing' | 'every_hit', windowCountScope: '' as '' | 'camera' | 'target', confidence: confidenceFloor.value, inheritConfidence: false, mode: '', moved: '', isChild: '', fallCandidate: '', attributeOperator: 'gte', scheduleEnabled: false, timezone: 'Asia/Shanghai', scheduleStart: '22:00', scheduleEnd: '07:00', posture: '', attribute: 'lying_sec', attributeValue: 30, severity: 'medium' as AlertSeverity, cooldownSeconds: 0, repeatSeconds: 0, enabled: true })
const draft = reactive(initialDraft())
let draftBaseline = ''
let returningFromCalibration = false
let simulationController: AbortController | undefined
const customRules = computed(() => records.value.filter(rule => !rule.builtin_key))
const builtinRules = computed(() => records.value.filter(rule => rule.builtin_key))
const visibleRules = computed(() => customRules.value.filter(rule => !enabledOnly.value || rule.definition.enabled))
const frameRulesAvailable = computed(() => capabilities.value.some(item => item.frame_triggers?.length))
const supportsFrames = (capability: string) => capabilities.value.some(item => item.id === capability && item.frame_triggers?.length)
const ruleVersion = computed(() => sourceDefinition.value?.schema_version ?? (supportsFrames(draft.capability) ? 2 : 1))
const isFrameRule = computed(() => ruleVersion.value === 2)
const recordingOnly = computed(() => draft.trigger === 'zone.visit_recorded')
const triggerIsZone = computed(() => draft.trigger.startsWith('zone.'))
const requiresZone = computed(() => triggerIsZone.value && (!isFrameRule.value || draft.trigger !== 'zone.dwell_threshold'))
const hasConfirmation = computed(() => isFrameRule.value || triggerIsZone.value || !!sourceDefinition.value?.when.confirmation)
const statisticsScope = computed<RuleStatisticsScope>(() => draft.statisticsScope || (draft.capability === 'PET' && draft.species ? 'track' : 'overall'))
const singleTargetLabel = computed(() => draft.capability === 'PERSON' ? '按单人' : '按单只')
const cooldownScope = computed<RuleCooldownScope>(() => {
  if (draft.cooldownScope && (draft.cooldownScope !== 'rule_entity_session' || !isFrameRule.value || statisticsScope.value === 'track') &&
    (draft.cooldownScope !== 'rule_zone' || draft.zoneId)) return draft.cooldownScope
  if (isFrameRule.value) return statisticsScope.value === 'track' ? 'rule_entity_session' : draft.zoneId ? 'rule_zone' : 'rule_camera'
  return triggerIsZone.value ? 'once_per_visit' : 'rule_camera'
})
const editorCapabilities = computed(() => sourceDefinition.value?.schema_version === 2
  ? capabilities.value.filter(item => item.id === 'PET' || item.id === 'PERSON')
  : capabilities.value)
const selectedCapability = computed(() => cameraCapabilities.value.find(item => item.id === draft.capability)
  || capabilities.value.find(item => item.id === draft.capability))
const cameraFrameState = computed(() => selectedCapability.value?.streams?.find(stream => stream.stream_id === draft.streamId))
const frameSourceWarning = computed(() => isFrameRule.value && cameraFrameState.value?.status === 'available'
  && !cameraFrameState.value.analysis_frame_version ? '当前分析会话未提供完整采样帧，规则暂不能实时运行。' : '')
const windowTracksTargets = computed(() => ['PERSON', 'PET', 'POSE'].includes(draft.capability))
const supportedTriggers = computed<RuleTrigger[]>(() => {
  if (isFrameRule.value) {
    const serviceTriggers = capabilities.value.find(item => item.id === draft.capability)?.frame_triggers
    return serviceTriggers || Object.keys(triggerNames).filter(trigger => !['attribute.threshold', 'legacy.builtin'].includes(trigger)) as RuleTrigger[]
  }
  const triggers: RuleTrigger[] = ['detection.match', 'window.count_reached']
  if (selectedCapability.value?.supports.includes('zone_transition')) triggers.push('zone.entered', 'zone.exited', 'zone.dwell_threshold')
  if (draft.capability === 'POSE') triggers.push('attribute.threshold')
  return triggers
})
const triggerOptions = computed(() => supportedTriggers.value.includes(draft.trigger) ? supportedTriggers.value : [...supportedTriggers.value, draft.trigger])
const calibration = computed(() => calibrations.value[draft.streamId])
const selectedZones = computed(() => Object.values(calibration.value?.calibration?.polygons || {})
  .flatMap(zones => zones.filter(zone => zone.id && zone.enabled !== false)))
const zonePreviewURL = computed(() => calibration.value?.snapshot_url)
const selectedStreamStale = computed(() => Boolean(calibration.value?.stale))
const draftSummary = computed(() => {
  let target = selectedCapability.value?.label || draft.capability
  if (draft.capability === 'PET' && draft.species) target = draft.species === 'cat' ? '猫' : '狗'
  if (draft.capability === 'PERSON' && draft.moved === 'true') target = '移动人员'
  const zone = selectedZones.value.find(item => item.id === draft.zoneId)?.name
  const conditions: Partial<Record<RuleTrigger, string>> = {
    'zone.dwell_threshold': `连续停留 ${draft.durationSeconds} 秒时提醒`,
    'presence.accumulated_dwell': `最近 ${draft.accumulationSeconds} 秒累计停留 ${draft.durationSeconds} 秒时提醒`,
    'zone.visit_recorded': '记录每次停留的起止和时长',
    'window.count_reached': `${draft.windowSeconds} 秒内命中至少 ${draft.minHits} ${isFrameRule.value ? '帧' : '次'}`,
    'attribute.threshold': `属性 ${draft.attribute} ${draft.attributeOperator} ${draft.attributeValue}`,
  }
  const parts = [streamNames(buildDefinition().scope.stream_ids), target, zone || (requiresZone.value ? '待选区域' : '整个画面')]
  if (isFrameRule.value) parts.push(statisticsScope.value === 'track' ? singleTargetLabel.value : '按整体')
  parts.push(conditions[draft.trigger] || triggerNames[draft.trigger])
  if (!recordingOnly.value) {
    const scopeLabel = { once_per_visit: '每次访问', rule_camera: '共享', rule_entity_session: '按轨迹', rule_zone: '同一区域' }[cooldownScope.value]
    parts.push(draft.cooldownSeconds ? `${scopeLabel}冷却 ${draft.cooldownSeconds} 秒` : '关闭冷却')
  }
  return parts.join(' · ')
})
watch([draft, narrowedCameraScope], () => {
  draftRevision++
  validation.value = null
  saveError.value = ''
  if (simulatingDraft.value) clearSimulationResult()
}, { deep: true, flush: 'sync' })
function statusLabel(status: string, readyLabel = '条件就绪') {
  return ({
    available: readyLabel, active: readyLabel, partial: '部分摄像头就绪', disabled: '已停用',
    model_missing: '模型未加载', source_unavailable: '数据源不可用', state_unavailable: '运行状态暂不可用',
    unsupported: '暂不支持', calibration_stale: '标定已过期', zone_missing: '区域不可用', unavailable: '暂停运行',
  } as Record<string, string>)[status] || '等待运行状态'
}
function simulationReason(reason: string) {
  const waiting = /^waiting_for_(entry|exit)_(\d+)_of_(\d+)$/.exec(reason || '')
  if (waiting) return `确认${waiting[1] === 'entry' ? '进入' : '离开'}中 · ${waiting[2]} / ${waiting[3]} 帧`
  return ({ present: '目标仍在场', visit_started: '开始一次访问', visit_ended: '访问已结束',
    waiting_for_valid_observation: '等待有效采样', observation_interrupted: '观测中断',
    visit_already_reminded: '本次访问已提醒', cumulative_already_reminded: '本轮累计已提醒', alerts_muted: '静默时段内暂停提醒', matched: '将产生告警', rule_disabled: '规则已停用', capability_unavailable: '识别能力不可用', confidence_below_threshold: '低于置信度门槛', outside_selected_zone: '目标位于区域外', transition_not_confirmed: '区域转换尚未确认', cooldown_active: '冷却时间内', calibration_stale: '标定已过期', no_track_geometry: '缺少跟踪信息或检测框', history_incomplete: '历史观测不完整', entity_mismatch: '目标类别或属性不匹配', capability_mismatch: '识别能力不匹配', attribute_mismatch: '属性条件未达到', mode_mismatch: '摄像头模式不匹配', schedule_mismatch: '未处于生效时段', baseline_initialized: '已建立目标位置基线', outside_scope: '不在所选摄像头范围', outside_schedule: '未处于生效时段', window_not_reached: '窗口内命中次数不足', window_already_reached: '本轮窗口已达标', condition_not_met: '触发条件未达到', attribute_below_threshold: '属性未达到阈值', attribute_missing: '观测缺少所需属性', duplicate_or_out_of_order: '重复或较旧观测已跳过', zone_unavailable: '区域或标定不可用', invalid_geometry: '检测框坐标无效', invalid_observation: '观测数据无效', invalid_schedule: '时区或时段配置无效' } as Record<string, string>)[reason] || reason }
function streamNames(ids: string[]) { return ids?.length ? ids.map(id => streams.value.find(stream => stream.id === id)?.name || id).join('、') : '全部摄像头' }
function secondsLabel(ms: number) { return `${Number((ms / 1000).toFixed(3))} 秒` }
function speciesLabel(value: string) { return value === 'cat' ? '猫' : value === 'dog' ? '狗' : value }
function formatTime(ms: number) { return new Date(ms).toLocaleString('zh-CN') }
function errorText(error: any, fallback: string) { return error?.message || fallback }
function fieldLabel(field: string) { return ({
  'when.statistics_scope': '统计范围', 'when.accumulation_window_ms': '统计窗口', 'then.action': '规则用途',
  'then.deduplication': '冷却适用范围', name: '规则名称', 'scope.stream_ids': '摄像头', 'when.zone_id': '区域', 'when.confidence_threshold': '最低置信度', 'when.entity.capability': '识别能力', 'when.duration_ms': '停留阈值', 'when.confirmation': '连续确认参数', 'then.cooldown_seconds': '冷却时间' } as Record<string, string>)[field] || field }
async function showField(id: string) {
  const el = editor.value?.querySelector<HTMLElement>('#' + id)
  const fieldset = el?.closest('fieldset')
  if (fieldset?.dataset.step) editorStep.value = Number(fieldset.dataset.step)
  const advanced = el?.closest('details')
  if (advanced) advanced.open = true
  await nextTick()
  el?.focus()
  return el
}

function focusError(field: string) {
  const fields: Record<string, string> = {
    name: 'rule-name', 'scope.stream_ids': 'rule-stream', 'scope.modes': 'rule-mode',
    'scope.schedule': 'schedule-timezone', 'when.zone_id': 'rule-zone', 'when.entity.capability': 'rule-capability',
    'when.confidence_threshold': 'rule-confidence', 'when.duration_ms': 'dwell-duration',
    'when.statistics_scope': 'rule-statistics-scope', 'when.accumulation_window_ms': 'accumulation-window', 'when.event': 'rule-trigger',
    'then.action': 'rule-trigger', 'then.deduplication': 'rule-cooldown-scope',
    'when.confirmation.outside_hits': 'outside-hits', 'when.confirmation.lost_grace_ms': 'lost-grace',
    'when.confirmation.max_observation_gap_ms': 'max-gap', 'when.confirmation.inside_hits': 'inside-hits',
    'when.window.min_hits': 'window-hits', 'when.window.window_ms': 'window-duration',
    'when.confirmation': 'inside-hits', 'when.attribute': 'rule-attribute-value', 'then.cooldown_seconds': 'rule-cooldown',
  }
  const key = fields[field] ? field : Object.keys(fields).find(key => field.startsWith(key + '.'))
  void showField(key ? fields[key] : 'rule-editor-title')
}

function draftSignature() { return JSON.stringify([draft, narrowedCameraScope.value]) }

function canDiscardDraft() {
  return !editing.value || !draftBaseline || draftSignature() === draftBaseline
    || window.confirm('放弃此规则草稿的未保存改动？')
}

function dismissEditor() {
  if (canDiscardDraft()) closeEditor()
}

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
async function showEditor() { if (simulatingDraft.value) closeSimulation(); const sequence = ++editorSequence; editing.value = true; editorStep.value = 0; draftBaseline = draftSignature(); validating.value = false; saveError.value = ''; validation.value = null; conflicted.value = false; await nextTick(); if (!active || !editing.value || sequence !== editorSequence) return; editor.value?.scrollIntoView({ block: 'start' }); editor.value?.focus({ preventScroll: true }) }
function openNew(requestedTrigger?: RuleTrigger, capability = requestedTrigger === 'window.count_reached' ? 'FIRE' : 'PET', name = '') {
  if (saving.value || busy.value || loading.value || !canDiscardDraft()) return false
  sofaPreset.value = false
  cameraCapabilities.value = []
  editingId.value = ''
  editingRevision.value = 0
  sourceDefinition.value = null
  narrowedCameraScope.value = false
  const trigger = requestedTrigger ?? (supportsFrames(capability) ? 'presence.started' : 'detection.match')
  const templateNames: Partial<Record<RuleTrigger, string>> = {
    'zone.entered': '猫咪进入区域', 'zone.exited': '猫咪离开区域', 'zone.dwell_threshold': '猫咪区域驻留超时',
    'window.count_reached': '明火窗口确认',
  }
  const species = trigger === 'zone.entered' || trigger === 'zone.exited' || trigger === 'zone.dwell_threshold' ? 'cat' : ''
  Object.assign(draft, initialDraft(), {
    trigger, streamId: streams.value[0]?.id || '', capability, species, name: name || templateNames[trigger] || '',
    inheritConfidence: supportsFrames(capability), severity: capability === 'FIRE' ? 'high' : 'medium',
  })
  void showEditor()
  void refreshCapabilities()
  return true
}

function openSofa() {
  if (!openNew('window.count_reached', 'PET', '猫咪待在沙发')) return
  sofaPreset.value = true
  Object.assign(draft, { severity: 'low', species: 'cat', windowSeconds: 20, minHits: 8, cooldownSeconds: 240,
    cooldownScope: 'rule_camera', windowCountScope: 'target', zoneId: selectedZones.value.find(zone => zone.name === '沙发')?.id || '' })
  draftBaseline = draftSignature()
}

function openEdit(rule: AlertRuleRecord, replace = false) {
  if (saving.value || busy.value || loading.value || (!replace && !canDiscardDraft())) return false
  sofaPreset.value = false
  cameraCapabilities.value = []
  const { definition } = rule
  const { when, then, scope } = definition
  const attrs = when.entity.attributes
  sourceDefinition.value = definition
  narrowedCameraScope.value = false
  editingId.value = rule.id
  editingRevision.value = rule.revision
  Object.assign(draft, initialDraft(), {
    name: definition.name, description: definition.description || '', enabled: definition.enabled,
    streamId: scope.stream_ids?.[0] || '', mode: scope.modes?.[0] || '',
    scheduleEnabled: !!scope.schedule, timezone: scope.schedule?.timezone || 'Asia/Shanghai',
    scheduleStart: scope.schedule?.start || '22:00', scheduleEnd: scope.schedule?.end || '07:00',
    trigger: when.event, capability: when.entity.capability, zoneId: when.zone_id || '',
    species: attrs?.species || '', posture: attrs?.posture || '', moved: attrs?.moved || '',
    isChild: attrs?.is_child || '', fallCandidate: attrs?.fall_candidate || '',
    confidence: when.confidence_threshold || confidenceFloor.value, inheritConfidence: !when.confidence_threshold,
    insideHits: when.confirmation?.inside_hits ?? 2, outsideHits: when.confirmation?.outside_hits ?? 2,
    graceSeconds: (when.confirmation?.lost_grace_ms ?? 1500) / 1000,
    gapSeconds: (when.confirmation?.max_observation_gap_ms ?? (definition.schema_version === 1 ? when.confirmation?.lost_grace_ms : undefined) ?? 1500) / 1000,
    durationSeconds: (when.duration_ms ?? 60000) / 1000, accumulationSeconds: (when.accumulation_window_ms ?? 3600000) / 1000,
    statisticsScope: when.statistics_scope || '',
    windowSeconds: (when.window?.window_ms ?? 6000) / 1000, minHits: when.window?.min_hits ?? 2,
    windowTriggerMode: when.window?.trigger_mode || (when.window && definition.schema_version === 1 ? 'every_hit' : 'threshold_crossing'),
    windowCountScope: when.window?.count_scope || '',
    attribute: when.attribute?.name || 'lying_sec', attributeOperator: when.attribute?.operator || 'gte', attributeValue: when.attribute?.value ?? 30,
    eventType: then.event_type || '', severity: then.severity || 'medium', cooldownScope: then.deduplication || '',
    cooldownSeconds: then.cooldown_seconds ?? 0, repeatSeconds: then.repeat_every_seconds ?? 0,
  })
  void showEditor()
  void refreshCapabilities()
  return true
}
function copyRule(rule: AlertRuleRecord) {
  if (!openEdit(rule)) return
  editingId.value = ''
  editingRevision.value = 0
  draft.name += '（副本）'
  draftBaseline = draftSignature()
}
function closeEditor() { if (!saving.value) { if (simulatingDraft.value) closeSimulation(); editing.value = false; editorSequence++; capabilitySequence++; validating.value = false; validation.value = null } }
function changeStream() {
  narrowedCameraScope.value = true
  draft.zoneId = ''
  cameraCapabilities.value = []
  void refreshCapabilities()
}
function changeCapability() {
  if (!windowTracksTargets.value && draft.windowCountScope === 'target') draft.windowCountScope = 'camera'
  if (!selectedCapability.value?.spatial) draft.zoneId = ''
  if (!supportedTriggers.value.includes(draft.trigger)) changeTrigger('detection.match')
  if (!isFrameRule.value && !selectedCapability.value?.supports.includes('zone_transition') &&
    (draft.cooldownScope === 'once_per_visit' || draft.cooldownScope === 'rule_zone')) draft.cooldownScope = ''
}
function changeTrigger(trigger: RuleTrigger) {
  if (trigger !== draft.trigger) sofaPreset.value = false
  draft.trigger = trigger
}
function changeStatisticsScope(scope: RuleStatisticsScope) {
  draft.statisticsScope = scope
  if (scope === 'overall' && draft.cooldownScope === 'rule_entity_session') draft.cooldownScope = ''
}
async function refreshCapabilities() {
  const stream = draft.streamId, sequence = ++capabilitySequence
  try {
    const response = await alertRulesAPI.capabilities(stream)
    if (active && sequence === capabilitySequence && stream === draft.streamId) {
      cameraCapabilities.value = response.capabilities || []
      confidenceFloor.value = response.confidence_threshold
    }
  } catch (error) {
    if (active && sequence === capabilitySequence) saveError.value = errorText(error, '能力状态加载失败')
  }
}

const eventCodes: Partial<Record<RuleTrigger, string>> = {
  'zone.entered': 'zone_enter', 'zone.exited': 'zone_exit', 'zone.dwell_threshold': 'zone_dwell',
  'presence.accumulated_dwell': 'accumulated_dwell',
}

function buildDefinition(): RuleDefinition {
  const original = sourceDefinition.value
  const attributes: Record<string, string> = original?.when.entity.capability === draft.capability
    ? { ...original.when.entity.attributes } : {}
  for (const field of ['species', 'posture', 'moved', 'is_child', 'fall_candidate']) delete attributes[field]
  if (draft.capability === 'PET' && draft.species) attributes.species = draft.species
  if (draft.capability === 'POSE' && draft.posture) attributes.posture = draft.posture
  if ((draft.capability === 'PERSON' || draft.capability === 'POSE') && draft.moved) attributes.moved = draft.moved
  if ((draft.capability === 'PERSON' || draft.capability === 'POSE') && draft.isChild) attributes.is_child = draft.isChild
  if (draft.capability === 'POSE' && draft.fallCandidate) attributes.fall_candidate = draft.fallCandidate

  const originalScope = original?.scope
  const streamIds = !narrowedCameraScope.value && originalScope?.stream_ids.length && draft.streamId === originalScope.stream_ids[0]
    ? [...originalScope.stream_ids] : draft.streamId ? [draft.streamId] : []
  const modes = originalScope?.modes?.length && draft.mode === originalScope.modes[0]
    ? [...originalScope.modes] : draft.mode ? [draft.mode] : []
  const definition: RuleDefinition = {
    schema_version: ruleVersion.value,
    name: draft.name.trim(),
    ...(draft.description.trim() ? { description: draft.description.trim() } : {}),
    enabled: draft.enabled,
    scope: {
      stream_ids: streamIds,
      ...(modes.length ? { modes } : {}),
      ...(draft.scheduleEnabled ? { schedule: { start: draft.scheduleStart, end: draft.scheduleEnd, timezone: draft.timezone } } : {}),
    },
    when: {
      event: draft.trigger,
      entity: { capability: draft.capability, ...(Object.keys(attributes).length ? { attributes } : {}) },
      confidence_threshold: draft.inheritConfidence ? 0 : draft.confidence,
    },
    then: recordingOnly.value ? { action: 'record_only' } : {
      ...(isFrameRule.value ? { action: 'record_and_alert' as const } : {}),
      event_type: draft.eventType.trim() || (draft.trigger === 'presence.started' ? `${draft.capability.toLowerCase()}_presence`
        : eventCodes[draft.trigger] || `custom_${draft.capability.toLowerCase()}`),
      severity: draft.severity,
      channels: 'inherit',
      deduplication: cooldownScope.value,
      cooldown_seconds: draft.cooldownSeconds,
    },
  }
  if (draft.zoneId) definition.when.zone_id = draft.zoneId
  if (isFrameRule.value) definition.when.statistics_scope = statisticsScope.value
  if (hasConfirmation.value) {
    definition.when.confirmation = {
      inside_hits: draft.insideHits, outside_hits: draft.outsideHits,
      lost_grace_ms: Math.round(draft.graceSeconds * 1000), max_observation_gap_ms: Math.round(draft.gapSeconds * 1000),
    }
  }
  if (draft.trigger === 'zone.dwell_threshold' || draft.trigger === 'presence.accumulated_dwell') {
    definition.when.duration_ms = Math.round(draft.durationSeconds * 1000)
  }
  if (draft.trigger === 'presence.accumulated_dwell') definition.when.accumulation_window_ms = Math.round(draft.accumulationSeconds * 1000)
  if (draft.trigger === 'zone.dwell_threshold' && draft.repeatSeconds > 0) definition.then.repeat_every_seconds = draft.repeatSeconds
  if (draft.trigger === 'window.count_reached') {
    const countScope = isFrameRule.value ? undefined : draft.windowCountScope ||
      (draft.windowTriggerMode === 'threshold_crossing' ? (windowTracksTargets.value ? 'target' : 'camera') : '')
    definition.when.window = {
      window_ms: Math.round(draft.windowSeconds * 1000), min_hits: draft.minHits,
      trigger_mode: draft.windowTriggerMode, ...(countScope ? { count_scope: countScope } : {}),
    }
  }
  if (draft.trigger === 'attribute.threshold') definition.when.attribute = { name: draft.attribute, operator: draft.attributeOperator, value: draft.attributeValue }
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
  const invalid = editor.value?.querySelector<HTMLInputElement | HTMLSelectElement>('input:invalid, select:invalid')
  if (invalid?.id) {
    await showField(invalid.id)
    invalid.reportValidity()
    return
  }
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
  if (!editingId.value || saving.value || !editing.value || !canDiscardDraft()) return
  const id = editingId.value, revision = draftRevision, sequence = editorSequence
  try {
    const latest = await alertRulesAPI.get(id)
    if (active && editing.value && sequence === editorSequence && editingId.value === id && draftRevision === revision) {
      records.value = records.value.map(record => record.id === id ? latest : record)
      openEdit(latest, true)
    }
  }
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
function localDate(ms: number) {
  const date = new Date(ms)
  return new Date(ms - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19)
}
const simulationIsFrame = computed(() => simulatingDraft.value ? isFrameRule.value : simulationRule.value?.definition.schema_version === 2)
const simulationRecordsOnly = computed(() => simulatingDraft.value ? recordingOnly.value : simulationRule.value?.definition.when.event === 'zone.visit_recorded')
const simulatedVisits = computed(() => new Set(simulation.value?.steps?.map(step => step.evidence?.visit_id).filter(Boolean)).size)
function clearSimulationResult() {
  simulationSequence++
  simulationController?.abort()
  simulationController = undefined
  simulating.value = false
  simulation.value = null
  simulationError.value = ''
}
function closeSimulation() {
  clearSimulationResult()
  simulationRule.value = null
  simulatingDraft.value = false
}
function initSimulationRange() {
  simulationTo.value = localDate(Date.now())
  simulationFrom.value = localDate(Date.now() - 3600000)
}
async function openSimulation(rule: AlertRuleRecord) {
  closeSimulation()
  simulationRule.value = rule
  initSimulationRange()
  await nextTick()
  simulationPanel.value?.scrollIntoView({ block: 'start' })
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
  const controller = new AbortController()
  simulationController = controller
  const sequence = ++simulationSequence, revision = draftRevision, isDraft = simulatingDraft.value
  const current = () => active && sequence === simulationSequence && (!isDraft || revision === draftRevision)
  simulating.value = true
  simulationError.value = ''
  simulation.value = null
  try {
    const result = isDraft ? await alertRulesAPI.simulateDraft(buildDefinition(), from, to, controller.signal) : await alertRulesAPI.simulate(simulationRule.value!.id, from, to, controller.signal)
    if (current()) simulation.value = result
  } catch (error: any) {
    if (current()) {
      simulationError.value = error?.status === 429 ? '试运行请求过于频繁，请稍候再试。' : errorText(error, '试运行失败')
      if (isDraft && error?.errors?.length) validation.value = { valid: false, errors: error.errors, summary: '' }
    }
  } finally {
    if (active && sequence === simulationSequence) { simulating.value = false; simulationController = undefined }
  }
}
watch([simulationFrom, simulationTo], clearSimulationResult, { flush: 'sync' })

onBeforeRouteLeave(to => {
  if (!editing.value) return
  if (saving.value) return false
  if (to.name === 'calibration' && to.query.from === 'rule') {
    returningFromCalibration = true
    return
  }
  if (!canDiscardDraft()) return false
  closeEditor()
})

onActivated(async () => {
  if (!returningFromCalibration) return
  returningFromCalibration = false
  await Promise.all([load(), refreshCapabilities()])
})
onMounted(load)
onUnmounted(() => { active = false; loadSequence++; capabilitySequence++; simulationController?.abort() })
</script>

<style scoped>
.rules-view, .rules-library { display: grid; gap: 16px; min-width: 0; align-content: start; }
.rule-presets { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 230px), 1fr)); gap: 10px; }
.preset { display: grid; gap: 3px; padding: 12px; text-align: left; }
.preset span { color: var(--muted); font-size: 14px; }
.rule-zone-map { grid-column: 1 / -1; margin: 0; width: min(100%, 540px); }
.zone-preview { position: relative; }
.zone-preview img { display: block; width: 100%; border-radius: 8px; }
.zone-preview svg { position: absolute; inset: 0; width: 100%; height: 100%; }
.zone-preview polygon { stroke: #fff; stroke-width: 2px; vector-effect: non-scaling-stroke; fill: rgb(0 0 0 / 20%); cursor: pointer; }
.zone-preview polygon:is(:focus-visible, [aria-pressed="true"]) { stroke: #a6d6aa; fill: rgb(33 89 67 / 45%); }
.rule-steps { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 6px; margin-top: 12px; }
.rule-steps button { font-size: 14px; padding-inline: 4px; }
.rule-steps button[aria-current] { color: var(--accent); border-color: var(--accent); background: var(--selected); }
.draft-summary { margin-top: 16px; padding: 12px; border: 1px solid var(--border); background: var(--panel-alt); border-radius: 8px; }
.rule-editor a { color: var(--accent); text-decoration: underline; }
.editor-open .rule-list { grid-template-columns: minmax(0, 1fr); }
@media (min-width: 980px) {
  .editor-open { grid-template-columns: minmax(200px, 1fr) minmax(0, 3fr); align-items: start; }
  .editor-open .rules-library { grid-row: 1 / span 2; }
  .editor-open .simulation { grid-column: 2; }
  .editor-open .fields { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (min-width: 1450px) {
  .editor-open:has(.simulation) { grid-template-columns: minmax(220px, 1fr) minmax(0, 2.5fr) minmax(240px, 1.15fr); }
  .editor-open .simulation { grid-column: 3; }
  .editor-open .simulation form label { width: 100%; }
}
@media (max-width: 979px) {
  .editor-open .rules-library { display: none; }
}
h2, h3, p { margin: 0; } h3 { font-size: 16px; } p { line-height: 1.7; } .muted { color: var(--muted); font-size: 13px; } small { font-size: 12px; }
.rule-card h4 { margin: 0; font-size: 15px; }
.page-heading, .list-heading, .actions, .templates { display: flex; gap: 12px; align-items: center; justify-content: space-between; flex-wrap: wrap; min-width: 0; }
.quiet-panel form, .templates .actions {margin-top:16px} summary {cursor:pointer} .advanced {margin-top:20px} .quiet-panel small {margin-left:8px}
.page-heading p { margin-top: 6px; } .actions { justify-content: flex-start; gap: 8px; } .actions > * { min-width: 0; max-width: 100%; }
.rule-overview { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 14px; } .rule-overview .card { display: grid; gap: 6px; } .rule-overview strong { font-size: 28px; font-variant-numeric: tabular-nums; }
.capability-panel summary, .builtin-list summary { cursor: pointer; font-weight: 600; } details > p { margin: 12px 0; } .capabilities { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; } .capabilities > div { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 10px; border: 1px solid var(--border); border-radius: 8px; } .capabilities small { flex-basis: 100%; }
.templates { display:block; background: linear-gradient(120deg, rgba(59,130,246,.08), var(--panel)); } .templates p { margin-top: 6px; } .list-heading { margin-bottom: 12px; } .list-heading > div { min-width: 0; } .rule-list { display: grid; gap: 12px; } .rule-card { display: grid; gap: 12px; overflow-wrap: anywhere; } .rule-card .list-heading { margin: 0; } .rule-card .actions { padding-top: 4px; }
.badge-neutral { background: var(--panel-alt); color: var(--muted); } .error { color: var(--danger); font-size: 13px; } .success { color: var(--ok); font-size: 13px; } .warning { color: var(--warn); font-size: 13px; } .empty { color: var(--muted); text-align: center; padding: 30px 16px; }
.builtin-row { display: flex; align-items: center; gap: 12px; padding: 14px 0; border-bottom: 1px solid var(--border); } .builtin-row > div { flex: 1; min-width: 0; } .builtin-list > .btn { margin-top: 6px; }
.rule-editor { scroll-margin-top: 20px; } fieldset { border: 0; border-top: 1px solid var(--border); min-width: 0; margin: 18px 0 0; padding: 16px 0 0; } legend { font-size: 14px; font-weight: 600; padding-right: 12px; } .fields { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 16px; } label { font-size: 13px; } .fields label, .simulation label { display: flex; flex-direction: column; gap: 7px; min-width: 0; } .input { width: 100%; min-width: 0; min-height: 40px; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px 10px; } .fields .checkbox-field { flex-direction: row; align-items: center; padding-top: 24px; } fieldset > p { margin-top: 14px; } input[type='checkbox'] { accent-color: var(--accent); } .validation-box { margin-top: 20px; padding: 16px; background: var(--panel-alt); border: 1px solid var(--border); border-radius: 10px; } .validation-box p { margin-top: 8px; } .editor-actions { margin-top: 20px; }
.dialog-mask { position: fixed; inset: 0; z-index: 120; display: grid; place-items: center; padding: 20px; background: var(--modal-overlay); } .dialog { width: min(100%, 500px); display: grid; gap: 16px; } .simulation { display: grid; gap: 14px; } .simulation-steps { max-height: 400px; overflow-y: auto; } .simulation-steps > div { padding: 10px 0; border-bottom: 1px solid var(--border); font-size: 13px; } .btn:disabled { opacity: .5; cursor: default; }
@media (max-width: 950px) { .fields, .capabilities { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
@media (max-width: 640px) { .rules-view { gap: 14px; } .rule-overview { gap: 8px; } .rule-overview .card { padding: 12px; } .rule-overview strong { font-size: 22px; } .rule-overview small { line-height: 1.5; } .fields, .capabilities { grid-template-columns: minmax(0, 1fr); } .page-heading > .actions, .templates > .actions { width: 100%; } .rule-card .actions .btn { flex: 1 1 80px; } .builtin-row { flex-wrap: wrap; } .builtin-row > div { flex-basis: 100%; } .fields .checkbox-field { padding-top: 0; } .simulation form label { width: 100%; } }
.rule-list { grid-template-columns: repeat(auto-fit,minmax(min(100%,340px),1fr)); align-items: start; }
</style>
