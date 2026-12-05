<template>
  <div class="settings-grid">
    <div class="col">
      <div class="card">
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
      </div>

      <div class="card">
        <div class="top-bar">
          <h2 style="margin:0">小米账号与设备接入</h2>
          <span :class="['badge', miStatus.configured ? 'badge-ok' : 'badge-low']">
            {{ miStatus.configured ? '已登录 (' + miStatus.user_id + ')' : '未登录' }}
          </span>
        </div>

        <div class="form">
          <input v-model="miLogin.username" placeholder="小米账号（手机号 / 邮箱 / 小米ID）" class="input" />
          <input v-model="miLogin.password" type="password" placeholder="小米密码" class="input" />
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

        <div v-if="miStatus.configured" style="margin-top:14px">
          <div class="row-between" style="margin-bottom:8px">
            <strong>云端小米设备</strong>
            <button class="btn mini-btn" @click="fetchMiDevices">{{ devLoading ? '加载中...' : '刷新设备列表' }}</button>
          </div>
          <div v-if="devError" class="err-banner">{{ devError }}</div>
          <div v-if="miDevices.length" class="outbox-list">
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
        </div>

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
      </div>

      <div class="card">
        <h2 style="margin-top:0">通知渠道与检测模型开关</h2>
        <div class="form">
          <label>启用的通知渠道</label>
          <div class="row wrap">
            <label><input type="checkbox" value="console" v-model="form.channels" /> 控制台日志</label>
            <label><input type="checkbox" value="webhook" v-model="form.channels" /> Webhook</label>
            <label><input type="checkbox" value="feishu" v-model="form.channels" /> 飞书机器人</label>
          </div>
          <label>启用的 AI 检测器（保存后自动重载会话）</label>
          <div class="row wrap">
            <label v-for="det in allDetectors" :key="det">
              <input type="checkbox" :value="det" v-model="form.enabled_detectors" /> {{ det }}
            </label>
          </div>
          <label for="confidence-threshold">全局检测置信度阈值（0–100%）</label>
          <div class="row">
            <input
              id="confidence-threshold"
              v-model.number="confidenceThresholdPercent"
              type="number"
              min="0"
              max="100"
              step="1"
              class="input threshold-input"
              @input="clearSaveFeedback"
            />
            <span>%</span>
          </div>
          <div class="muted help-text">所有摄像头统一生效。低于阈值的检测不显示检测框，也不触发新告警；达到阈值后仍须满足对应告警规则。保存成功后自动重载会话。</div>
          <label>分析帧率（fps，1-15，越高越耗 CPU）</label>
          <input type="number" v-model.number="form.analysis_fps" min="1" max="15" class="input" />
          <label>Webhook URL</label>
          <input v-model="form.webhook_url" placeholder="https://..." class="input" />
          <label>飞书机器人 Webhook</label>
          <input v-model="form.feishu_webhook" placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/..." class="input" />
          <label>自动清理保留天数</label>
          <input type="number" v-model.number="form.retain_days" min="1" max="3650" step="1" class="input" />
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
      </div>

      <div class="card">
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
      </div>
    </div>

    <div class="card">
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
          <pre class="mini-json">{{ JSON.stringify(val, null, 2) }}</pre>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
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
const confidenceThresholdPercent = ref<number | string>(50)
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
  confidence_threshold: 0.5,
  enabled_detectors: [...allDetectors],
  analysis_fps: 5,
})

async function load() {
  const s = await api.getSettings()
  form.value = { ...form.value, ...s }
  const configuredThreshold = Number(s?.confidence_threshold)
  confidenceThresholdPercent.value = Number.isFinite(configuredThreshold) && configuredThreshold >= 0 && configuredThreshold <= 1
    ? configuredThreshold * 100
    : 50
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
    internal_rtsp_url: `xiaomi://${uid}:cn@${d.localip}?did=${d.did}&model=${d.model}&subtype=2`,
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
  const percent = Number(confidenceThresholdPercent.value)
  if (!Number.isFinite(percent) || percent < 0 || percent > 100) {
    saved.value = false
    saveError.value = '置信度阈值必须是 0 到 100 之间的数字。'
    return
  }

  saving.value = true
  saved.value = false
  saveError.value = ''
  try {
    await api.putSettings({ ...form.value, confidence_threshold: percent / 100 })
    form.value = { ...form.value, confidence_threshold: percent / 100 }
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

function clearSaveFeedback() {
  saved.value = false
  saveError.value = ''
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
</script>

<style scoped>
.settings-grid { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1fr); gap: 20px; align-items: start; }
.settings-grid > *, .card, .form, .row > *, .row-between > *, .top-bar > * { min-width: 0; }
.card { overflow-wrap: anywhere; }
.col { display: flex; flex-direction: column; gap: 16px; min-width: 0; }
.form { display: flex; flex-direction: column; gap: 10px; }
.row { display: flex; gap: 10px; align-items: center; flex-wrap: wrap; }
.wrap { flex-wrap: wrap; }
.row-between { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.top-bar { display: flex; justify-content: space-between; align-items: center; margin-bottom: 12px; gap: 8px; flex-wrap: wrap; }
.input { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 7px 10px; width: 100%; min-width: 0; max-width: 100%; }
.twofa-box { background: rgba(56,189,248,.1); border: 1px solid var(--accent); border-radius: 8px; padding: 10px; display: flex; flex-direction: column; gap: 8px; font-size: 13px; }
.twofa-box .code-input { flex: 1 1 160px; width: auto; }
.err-banner { background: rgba(239,68,68,.15); border: 1px solid var(--danger); color: #fca5a5; border-radius: 8px; padding: 8px 10px; font-size: 12px; margin-bottom: 8px; }
.status-list, .outbox-list { display: flex; flex-direction: column; gap: 10px; }
.status-item, .outbox-item { background: var(--panel-alt); padding: 10px; border-radius: 8px; border: 1px solid var(--border); min-width: 0; }
.mini-json { margin: 6px 0 0 0; max-width: 100%; font-size: 11px; color: var(--muted); white-space: pre-wrap; overflow-wrap: anywhere; }
.mini-btn { font-size: 12px; padding: 4px 10px; }
.muted { color: var(--muted); }
.threshold-input { max-width: 130px; }
.help-text { font-size: 12px; }
@media (max-width: 1120px) { .settings-grid { grid-template-columns: minmax(0, 1fr); } }
@media (max-width: 600px) {
  .settings-grid { gap: 16px; }
  .top-bar { align-items: flex-start; }
  .top-bar h2, .card > h2 { font-size: 20px; line-height: 1.4; }
  .row, .row-between { gap: 8px; }
  .wrap label { display: inline-flex; align-items: center; gap: 4px; min-height: 36px; }
  .twofa-box .row { align-items: stretch; }
  .twofa-box .code-input { flex-basis: 100%; width: 100%; }
}
</style>
