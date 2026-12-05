<template>
  <div class="settings-grid">
      <section class="card notification-card">
        <h2 style="margin-top:0">通知渠道与检测模型开关</h2>
        <div class="form">
          <label>启用的通知渠道</label>
          <div class="choice-row">
            <label><input type="checkbox" value="console" v-model="form.channels" /> 控制台日志</label>
            <label><input type="checkbox" value="webhook" v-model="form.channels" /> Webhook</label>
            <label><input type="checkbox" value="feishu" v-model="form.channels" /> 飞书机器人</label>
          </div>
          <label>启用的 AI 检测器（保存后自动重载会话）</label>
          <div class="choice-row">
            <label v-for="det in allDetectors" :key="det">
              <input type="checkbox" :value="det" v-model="form.enabled_detectors" /> {{ det }}
            </label>
          </div>
          <div class="muted help-text">检测置信度可在 <RouterLink to="/settings/analysis-service" style="color:var(--accent)">分析服务</RouterLink> 页面调整。</div>
          <div class="field-grid">
            <label class="field" for="analysis-fps">分析帧率（fps）
              <input id="analysis-fps" type="number" v-model.number="form.analysis_fps" min="1" max="15" class="input" />
              <span class="muted help-text">1–15 fps，越高越耗 CPU</span>
            </label>
            <label class="field" for="retain-days">自动清理保留天数
              <input id="retain-days" type="number" v-model.number="form.retain_days" min="1" max="3650" step="1" class="input" />
              <span class="muted help-text">1–3650 天</span>
            </label>
            <label class="field full-field" for="notify-webhook">Webhook URL
              <input id="notify-webhook" v-model="form.webhook_url" placeholder="https://..." class="input" />
            </label>
            <label class="field full-field" for="feishu-webhook">飞书机器人 Webhook
              <input id="feishu-webhook" v-model="form.feishu_webhook" placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..." class="input" />
            </label>
          </div>
          <div class="muted help-text">自动清理旧原始检测、已完成通知和已过期临时媒体引用，保留告警与配置。前往「数据与存储」的 <RouterLink to="/database" style="color:var(--accent)">数据库</RouterLink> 页签查看记录或预览手动清理。</div>
          <div class="row">
            <button class="btn btn-primary" :disabled="saving" @click="save">{{ saving ? '保存中...' : '保存设置' }}</button>
            <button class="btn" @click="sendTestNotify">发送测试通知</button>
            <span v-if="saved" class="badge badge-ok">已生效</span>
          </div>
          <div v-if="saveError" class="err-banner">{{ saveError }}</div>
          <RouterLink to="/alerts" class="alert-config-link">🔔 前往智能配置 · 告警规则</RouterLink>
          <RouterLink to="/models" class="alert-config-link">🧠 前往智能配置 · 模型管理与下载</RouterLink>
          <RouterLink to="/settings/analysis-service" class="alert-config-link">📈 分析服务状态、速度与运行详情</RouterLink>
        </div>
      </section>
      <section class="card account-card">
        <div class="top-bar">
          <h2 style="margin:0">小米账号与设备接入</h2>
          <span :class="['badge', miStatus.configured ? 'badge-ok' : 'badge-low']">
            {{ miStatus.configured ? '已登录 (' + miStatus.user_id + ')' : '未登录' }}
          </span>
        </div>

        <div class="form">
          <label for="mi-account">小米账号</label>
          <input id="mi-account" v-model="miLogin.username" placeholder="手机号 / 邮箱 / 小米 ID" autocomplete="username" class="input" />
          <label for="mi-password">小米密码</label>
          <input id="mi-password" v-model="miLogin.password" type="password" autocomplete="current-password" class="input" />
          <div class="row">
            <button class="btn btn-primary" :disabled="miBusy" @click="startMiLogin(false)">
              {{ miBusy ? '登录中...' : '登录小米账号' }}
            </button>
            <button class="btn" :disabled="miBusy" @click="startMiLogin(true)">强制重登</button>
            <button class="btn" v-if="miStatus.configured" @click="logoutMi">断开账号</button>
          </div>

          <div v-if="miLoginState?.status === 'need_2fa'" class="twofa-box">
            <div>二次验证目标：<strong>{{ miLoginState.masked_target || '安全手机/邮箱' }}</strong></div>
            <div class="row">
              <button class="btn" @click="sendMiCode">1. 发送验证码</button>
              <input v-model="miCode" placeholder="输入收到的验证码" class="input code-input" />
              <button class="btn btn-primary" @click="verifyMiCode">2. 提交验证</button>
            </div>
          </div>

          <div v-if="miLoginState?.status === 'need_browser_confirm'" class="twofa-box">
            <div>{{ miLoginState.message }}</div>
            <a :href="miLoginState.notification_url" target="_blank" style="color:var(--accent);text-decoration:underline;word-break:break-all">
              点击打开小米安全确认页面
            </a>
          </div>

          <div v-if="miMsg" class="muted" style="font-size:13px">{{ miMsg }}</div>
        </div>

        <details v-if="miStatus.configured" class="mi-devices">
          <summary>
            <span>云端小米设备 <span class="badge badge-low">{{ miDevices.length }} 台</span></span>
            <span class="muted device-summary">{{ devLoading ? '加载中…' : devError ? '加载失败 · 展开重试' : '展开 / 收起' }}</span>
          </summary>
          <div class="device-toolbar">
            <span class="muted help-text">选择设备接入，已接入摄像头的转换详情见下方入口。</span>
            <button class="btn mini-btn" :disabled="devLoading" @click="fetchMiDevices">{{ devLoading ? '加载中...' : '刷新设备列表' }}</button>
          </div>
          <div v-if="devError" class="err-banner" role="alert">{{ devError }}</div>
          <div v-if="miDevices.length" class="outbox-list device-list">
            <div v-for="d in miDevices" :key="d.did" class="outbox-item">
              <div class="row-between">
                <div>
                  <strong>{{ d.name }}</strong>
                  <div class="muted" style="font-size:12px">{{ d.model }} · {{ d.localip || '未知IP' }} · did={{ d.did }}</div>
                </div>
                <button class="btn btn-primary mini-btn" @click="onboardMiDevice(d)">一键接入</button>
              </div>
            </div>
          </div>
          <p v-else-if="!devLoading && !devError" class="muted help-text">暂无云端设备，可刷新设备列表后重试。</p>
        </details>

        <RouterLink to="/settings/stream-relay" class="alert-config-link">查看 go2rtc 与米家摄像头转换详情 →</RouterLink>

        <details style="margin-top:12px">
          <summary class="muted" style="cursor:pointer;font-size:12px">高级：手动导入已有 token 凭据</summary>
          <div class="form" style="margin-top:8px">
            <input v-model="miForm.userId" placeholder="userId" class="input" />
            <input v-model="miForm.serviceToken" type="password" placeholder="serviceToken" class="input" />
            <input v-model="miForm.ssecurity" type="password" placeholder="ssecurity" class="input" />
            <input v-model="miForm.passToken" type="password" placeholder="passToken（go2rtc 必需）" class="input" />
            <button class="btn" @click="saveMi">保存凭据 (0600)</button>
          </div>
        </details>
      </section>
      <section class="card security-card">
        <div class="top-bar">
          <h2 style="margin:0">登录安全</h2>
          <button class="btn mini-btn" :disabled="securityLoading || securitySaving" @click="loadSecuritySettings">{{ securityLoading ? '加载中…' : '重新加载' }}</button>
        </div>
        <div class="muted help-text">登录有效期默认 30 分钟，可设置为 1–1440 分钟。到期需要重新登录；查看页面、播放和自动刷新不会延长有效期。保存后，当前登录从保存时重新计时。</div>
        <form class="form" @submit.prevent="saveSecuritySettings">
          <label for="session-timeout-minutes">登录有效期（分钟）</label>
          <input id="session-timeout-minutes" v-model.number="sessionTimeoutMinutes" class="input threshold-input" type="number" min="1" max="1440" step="1" required :disabled="!securityLoaded || securityLoading || securitySaving" @input="clearSecuritySaveFeedback" />
          <div class="row">
            <button class="btn btn-primary" type="submit" :disabled="!securityLoaded || !validSessionTimeout || securityLoading || securitySaving">{{ securitySaving ? '保存中…' : '保存登录有效期' }}</button>
            <span v-if="securitySaved" class="badge badge-ok" role="status">登录有效期已更新</span>
          </div>
          <div v-if="securityLoadError" class="err-banner" role="alert">{{ securityLoadError }}</div>
          <div v-if="securitySaveError" class="err-banner" role="alert">{{ securitySaveError }}</div>
        </form>
      </section>
      <section class="card password-card">
        <h2 style="margin-top:0">管理员密码</h2>
        <div class="muted help-text">更新登录密码。新密码需为 12–72 字节；保存后，其他设备上的旧会话会失效，当前设备保持登录。</div>
        <form class="form" @submit.prevent="changeAdminPassword">
          <label for="admin-current-password">当前密码</label>
          <input id="admin-current-password" v-model="passwordForm.current" class="input" type="password" autocomplete="current-password" required />
          <label for="admin-new-password">新密码</label>
          <input id="admin-new-password" v-model="passwordForm.next" class="input" type="password" autocomplete="new-password" required />
          <label for="admin-confirm-password">确认新密码</label>
          <input id="admin-confirm-password" v-model="passwordForm.confirm" class="input" type="password" autocomplete="new-password" required />
          <div class="row">
            <button class="btn btn-primary" type="submit" :disabled="passwordBusy">{{ passwordBusy ? '更新中…' : '更新密码' }}</button>
            <span v-if="passwordMessage" class="badge badge-ok" role="status">{{ passwordMessage }}</span>
          </div>
          <div v-if="passwordError" class="err-banner" role="alert">{{ passwordError }}</div>
        </form>
      </section>
      <section class="card health-card">
        <div class="top-bar">
          <h2 style="margin:0">系统服务健康状态</h2>
          <button class="btn" @click="refreshStatus">刷新状态</button>
        </div>
        <div v-if="store.systemStatus" class="status-list">
          <div v-for="(val, key) in store.systemStatus" :key="key" class="status-item">
            <div class="row-between">
              <strong>{{ String(key).toUpperCase() }}</strong>
              <span :class="['badge', val.status === 'ok' ? 'badge-ok' : 'badge-high']">{{ val.status }}</span>
            </div>
            <details class="service-details">
              <summary>运行详情</summary>
              <pre class="mini-json">{{ JSON.stringify(val, null, 2) }}</pre>
            </details>
          </div>
        </div>
        <p v-else class="muted help-text">尚未读取服务状态，可点击“刷新状态”重试。</p>
      </section>
      <section class="card outbox-card">
        <div class="top-bar">
          <h2 style="margin:0">通知 Outbox / 重试队列</h2>
          <button class="btn" @click="loadOutbox">刷新</button>
        </div>
        <div v-if="!outbox.length" class="muted" style="font-size:13px">暂无通知队列记录</div>
        <div class="outbox-list">
          <div v-for="it in outbox.slice(0, 10)" :key="it.id" class="outbox-item">
            <div class="row-between">
              <span><strong>{{ it.channel }}</strong> · {{ it.business_event_id }}</span>
              <div class="row">
                <span :class="['badge', it.status === 'sent' ? 'badge-ok' : it.status === 'failed' ? 'badge-high' : 'badge-medium']">{{ it.status }}</span>
                <button v-if="it.status !== 'sent'" class="btn mini-btn" @click="retryItem(it.id)">重试</button>
              </div>
            </div>
            <div v-if="it.last_error" class="muted" style="font-size:11px;margin-top:4px">{{ it.last_error }}</div>
          </div>
        </div>
      </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api, type MiLoginResp } from '../api/client'
import { useButlerStore } from '../stores/butler'

const router = useRouter()
const store = useButlerStore()
const saved = ref(false)
const saving = ref(false)
const saveError = ref('')
const passwordForm = ref({ current: '', next: '', confirm: '' })
const passwordBusy = ref(false)
const passwordMessage = ref('')
const passwordError = ref('')
const sessionTimeoutMinutes = ref<number | string>(30)
const securityLoaded = ref(false)
const securityLoading = ref(false)
const securitySaving = ref(false)
const securitySaved = ref(false)
const securityLoadError = ref('')
const securitySaveError = ref('')
const validSessionTimeout = computed(() => {
  const minutes = Number(sessionTimeoutMinutes.value)
  return Number.isInteger(minutes) && minutes >= 1 && minutes <= 1440
})
let securitySequence = 0
let securityDisposed = false
const miBusy = ref(false)
const devLoading = ref(false)
const miMsg = ref('')
const devError = ref('')
const miCode = ref('')
const miLoginState = ref<MiLoginResp | null>(null)
const miStatus = ref<{ configured: boolean; user_id?: string }>({ configured: false })
const miDevices = ref<any[]>([])
const outbox = ref<any[]>([])
const miLogin = ref({ username: '', password: '' })
const miForm = ref({ userId: '', serviceToken: '', ssecurity: '', passToken: '' })
const allDetectors = ['person', 'pet', 'pose', 'fire', 'smoke', 'audio', 'stgcn']
const form = ref({
  channels: ['console'] as string[],
  webhook_url: '',
  feishu_webhook: '',
  retain_days: 7,
  enabled_detectors: [...allDetectors],
  analysis_fps: 5,
})

async function loadSecuritySettings() {
  if (securityLoading.value || securitySaving.value) return
  const sequence = ++securitySequence
  securityLoading.value = true
  securityLoaded.value = false
  securityLoadError.value = ''
  securitySaved.value = false
  try {
    const settings = await api.getSecuritySettings()
    if (securityDisposed || sequence !== securitySequence) return
    const minutes = settings.session_timeout_minutes
    if (!Number.isInteger(minutes) || minutes < 1 || minutes > 1440) throw new Error('服务返回了无效的登录有效期。')
    sessionTimeoutMinutes.value = minutes
    securityLoaded.value = true
  } catch (error: any) {
    if (!securityDisposed && sequence === securitySequence) securityLoadError.value = error?.message || '登录安全设置加载失败，请重试。'
  } finally {
    if (!securityDisposed && sequence === securitySequence) securityLoading.value = false
  }
}

function clearSecuritySaveFeedback() {
  securitySaved.value = false
  securitySaveError.value = ''
}

async function saveSecuritySettings() {
  if (!securityLoaded.value || securityLoading.value || securitySaving.value) return
  clearSecuritySaveFeedback()
  if (!validSessionTimeout.value) {
    securitySaveError.value = '登录有效期必须是 1–1440 之间的整数分钟。'
    return
  }
  const sequence = ++securitySequence
  securitySaving.value = true
  try {
    const settings = await api.putSecuritySettings(Number(sessionTimeoutMinutes.value))
    if (securityDisposed || sequence !== securitySequence) return
    sessionTimeoutMinutes.value = settings.session_timeout_minutes
    securitySaved.value = true
  } catch (error: any) {
    if (!securityDisposed && sequence === securitySequence) securitySaveError.value = error?.message || '登录有效期保存失败，设置尚未生效。'
  } finally {
    if (!securityDisposed && sequence === securitySequence) securitySaving.value = false
  }
}

async function load() {
  const s = await api.getSettings()
  const settings = { ...s }
  delete settings.confidence_threshold
  form.value = { ...form.value, ...settings }
  try {
    miStatus.value = await api.getMiCreds()
    if (miStatus.value.configured) {
      await fetchMiDevices()
    }
  } catch {}
  await loadOutbox()
  await store.loadStatus()
}

async function startMiLogin(force: boolean) {
  miBusy.value = true
  miMsg.value = ''
  try {
    const res = await api.miLoginStart(miLogin.value.username, miLogin.value.password, force)
    miLoginState.value = res
    miMsg.value = res.message || ''
    if (res.status === 'ok') {
      miStatus.value = await api.getMiCreds()
      await fetchMiDevices()
    }
  } catch (e: any) {
    miMsg.value = e?.message || '登录请求失败'
  } finally {
    miBusy.value = false
  }
}

async function sendMiCode() {
  const res = await api.miSendCode()
  miMsg.value = res.message || ''
}

async function verifyMiCode() {
  const res = await api.miVerifyCode(miCode.value)
  miLoginState.value = res
  miMsg.value = res.message || ''
  if (res.status === 'ok') {
    miStatus.value = await api.getMiCreds()
    await fetchMiDevices()
  }
}

async function logoutMi() {
  await api.clearMiCreds()
  miStatus.value = { configured: false }
  miDevices.value = []
  miLoginState.value = null
  miMsg.value = '已清除本地米家凭据'
}

async function fetchMiDevices() {
  devLoading.value = true
  devError.value = ''
  try {
    const res = await api.miDevices()
    miDevices.value = res.devices || []
    if (!miDevices.value.length && res.error) {
      devError.value = res.error
    }
  } catch (e: any) {
    miDevices.value = []
    devError.value = e?.message || '获取米家设备列表失败'
  } finally {
    devLoading.value = false
  }
}

async function onboardMiDevice(d: any) {
  const uid = miStatus.value.user_id || ''
  const id = `mi_${d.did}`
  await api.createStream({
    id,
    name: d.name || d.model,
    mi_device_id: d.did,
    internal_rtsp_url: `xiaomi://${uid}:cn@${d.localip}?did=${encodeURIComponent(d.did)}&model=${encodeURIComponent(d.model)}`,
    mode: 'home',
    enabled: true,
  })
  await store.loadStreams()
  store.activeStreamId = id
  router.push('/')
}

async function loadOutbox() {
  try {
    const res = await api.getOutbox()
    outbox.value = res.items || []
  } catch {}
}

async function retryItem(id: string) {
  await api.retryOutbox(id)
  await loadOutbox()
}

async function save() {
  if (saving.value) return
  saving.value = true
  saved.value = false
  saveError.value = ''
  try {
    await api.putSettings({ ...form.value })
    saved.value = true
    setTimeout(() => (saved.value = false), 2500)
  } catch (e: any) {
    saveError.value = e?.message || '保存失败，设置尚未生效。'
  } finally {
    saving.value = false
  }
}

async function changeAdminPassword() {
  passwordMessage.value = ''
  passwordError.value = ''
	const passwordBytes = new TextEncoder().encode(passwordForm.value.next).length
	if (passwordBytes < 12 || passwordBytes > 72) {
		passwordError.value = '新密码需为 12–72 字节。'
    return
  }
  if (passwordForm.value.next !== passwordForm.value.confirm) {
    passwordError.value = '两次输入的新密码不一致。'
    return
  }

  passwordBusy.value = true
  try {
    await api.changePassword(passwordForm.value.current, passwordForm.value.next)
    passwordForm.value = { current: '', next: '', confirm: '' }
    passwordMessage.value = '密码已更新，其他设备的旧会话已失效。'
  } catch (e: any) {
    passwordError.value = e?.message || '密码更新失败，请检查当前密码后重试。'
  } finally {
    passwordBusy.value = false
  }
}

async function sendTestNotify() {
  await api.testNotify()
  await loadOutbox()
}

async function saveMi() {
  await api.saveMiCreds(miForm.value)
  miStatus.value = await api.getMiCreds()
  miMsg.value = '已手动保存米家凭据'
  await fetchMiDevices()
}

function refreshStatus() {
  store.loadStatus()
}

onMounted(load)
onMounted(loadSecuritySettings)
onUnmounted(() => { securityDisposed = true; securitySequence++ })
</script>

<style scoped>
.settings-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  grid-template-areas:
    "notification notification"
    "account account"
    "security password"
    "health outbox";
  gap: 20px;
  align-items: start;
}
.settings-grid > *, .card, .form, .row > *, .row-between > *, .top-bar > * { min-width: 0; }
.card { overflow-wrap: anywhere; }
.card h2 { font-size: 18px; line-height: 1.5; }
.security-card { grid-area: security; }
.password-card { grid-area: password; }
.health-card { grid-area: health; }
.account-card { grid-area: account; }
.notification-card { grid-area: notification; }
.outbox-card { grid-area: outbox; }
.form { display: flex; flex-direction: column; gap: 10px; }
.form > label, .field { font-size: 13px; font-weight: 500; }
.card > .help-text + .form { margin-top: 16px; }
.form > label:not(:first-child) { margin-top: 4px; }
.row { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; }
.row-between { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; gap: 8px; flex-wrap: wrap; }
.input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 7px 10px; width: 100%; min-width: 0; max-width: 100%; }
.field-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; margin-top: 4px; }
.field { display: grid; align-content: start; gap: 7px; min-width: 0; }
.field .help-text { font-weight: 400; }
.full-field { grid-column: 1 / -1; }
.choice-row { display: flex; align-items: center; flex-wrap: wrap; gap: 7px; }
.choice-row label { display: inline-flex; align-items: center; gap: 6px; min-height: 36px; padding: 6px 10px; border: 1px solid var(--border); border-radius: 7px; background: var(--bg); font-size: 12px; cursor: pointer; }
.choice-row label:has(input:checked) { border-color: color-mix(in srgb, var(--accent) 55%, var(--border)); background: rgba(56,189,248,.07); }
.choice-row input { margin: 0; accent-color: var(--accent); }
.twofa-box { background: rgba(56,189,248,.1); border: 1px solid var(--accent); border-radius: 8px; padding: 10px; display: flex; flex-direction: column; gap: 8px; font-size: 13px; }
.twofa-box .code-input { flex: 1 1 160px; width: auto; }
.err-banner { background: rgba(239,68,68,.15); border: 1px solid var(--danger); color: #fca5a5; border-radius: 8px; padding: 8px 10px; font-size: 12px; margin-bottom: 8px; }
.status-list { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.outbox-list { display: flex; flex-direction: column; gap: 10px; }
.mi-devices { margin-top: 14px; border: 1px solid var(--border); border-radius: 8px; }
.mi-devices summary { cursor: pointer; padding: 12px; font-size: 13px; }
.mi-devices summary > span:first-child { font-weight: 600; }
.mi-devices summary .badge { margin-left: 6px; }
.device-summary { margin-left: 12px; font-size: 12px; }
.device-toolbar { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; padding: 0 12px 12px; }
.mi-devices > .err-banner, .mi-devices > p { margin: 0 12px 12px; }
.device-list { max-height: 380px; overflow-y: auto; padding: 0 12px 12px; }
.status-item, .outbox-item { background: var(--panel-alt); padding: 10px; border-radius: 8px; border: 1px solid var(--border); min-width: 0; }
.mini-json { margin: 6px 0 0 0; max-width: 100%; font-size: 11px; color: var(--muted); white-space: pre-wrap; overflow-wrap: anywhere; }
.service-details { margin-top: 8px; font-size: 12px; }
.service-details summary { color: var(--muted); cursor: pointer; }
.mini-btn { font-size: 12px; padding: 4px 10px; }
.alert-config-link { display: block; margin-top: 12px; color: var(--accent); font-size: 13px; }
.form .alert-config-link { margin-top: 0; }
.muted { color: var(--muted); }
.threshold-input { max-width: 130px; }
.help-text { font-size: 12px; line-height: 1.7; }
@media (max-width: 820px) {
  .settings-grid {
    grid-template-columns: minmax(0, 1fr);
    grid-template-areas:
      "notification"
      "account"
      "security"
      "password"
      "health"
      "outbox";
    gap: 16px;
  }
}
@media (max-width: 600px) {
  .top-bar { align-items: flex-start; }
  .top-bar h2, .card > h2 { font-size: 18px; line-height: 1.4; }
  .row, .row-between { gap: 8px; }
  .field-grid { gap: 12px; }
  .choice-row label { min-height: 40px; }
  .twofa-box .row { align-items: stretch; }
  .twofa-box .code-input { flex-basis: 100%; width: 100%; }
}
@media (max-width: 420px) { .status-list, .field-grid { grid-template-columns: minmax(0, 1fr); } }
</style>
