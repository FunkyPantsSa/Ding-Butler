<template>
  <div class="settings-page">
    <section v-show="activeSection === 'notifications'" id="settings-notifications" class="card settings-panel" aria-labelledby="notification-title">
      <header class="panel-heading">
        <div>
          <h2 id="notification-title">通知渠道</h2>
          <p>选择告警的发送方式，保存后即可测试投递。</p>
        </div>
        <RouterLink to="/alert-rules" class="text-link">自定义规则 <span aria-hidden="true">↗</span></RouterLink>
      </header>

      <p v-if="loading" class="panel-body muted" role="status">正在加载通知设置…</p>
      <div v-else-if="loadError" class="panel-body">
        <p class="feedback error" role="alert">{{ loadError }}</p>
        <button type="button" class="btn" @click="load">重新加载</button>
      </div>
      <template v-else-if="loaded">
        <form @submit.prevent="save" @input="clearSaveFeedback">
          <fieldset class="channel-list" :disabled="saving">
            <legend class="visually-hidden">告警通知渠道</legend>
            <div v-for="channel in channels" :key="channel.id" class="channel">
              <div class="channel-row">
                <div class="channel-name">
                  <strong>{{ channel.label }}</strong>
                  <span class="muted">{{ channel.description }}</span>
                </div>
                <div class="channel-actions">
                  <button class="configure-button" type="button" :aria-label="(openChannel === channel.id ? '收起' : '配置') + channel.label"
                    :aria-expanded="openChannel === channel.id" :aria-controls="'channel-' + channel.id" @click="toggleChannelPanel(channel.id)">
                    {{ openChannel === channel.id ? '收起' : '配置' }}
                  </button>
                  <label class="switch">
                    <input v-model="form.channels" type="checkbox" role="switch" :value="channel.id" :aria-label="'启用' + channel.label" :disabled="qqBinding && channel.id === 'qq'" @change="handleChannelChange(channel.id)" />
                    <span aria-hidden="true"></span>
                  </label>
                </div>
              </div>

              <div v-show="openChannel === channel.id" :id="'channel-' + channel.id" class="channel-fields">
                <template v-if="channel.id !== 'qq'">
                  <label class="field" :for="channel.id + '-address'">
                    <span>{{ channel.id === 'feishu' ? '飞书机器人 Webhook 地址' : 'Webhook 地址' }}</span>
                    <input :id="channel.id + '-address'" v-model.trim="webhookDrafts[channel.id]" type="password" autocomplete="new-password"
                      :disabled="clearWebhook[channel.id]" :placeholder="configuredWebhooks[channel.id] ? '已配置，留空保留' : '输入 HTTP 或 HTTPS 地址'" class="input" />
                  </label>
                  <label v-if="configuredWebhooks[channel.id] && !form.channels.includes(channel.id)" class="check-label">
                    <input v-model="clearWebhook[channel.id]" type="checkbox" :disabled="!!webhookDrafts[channel.id]" />
                    保存时移除旧地址
                  </label>
                </template>

                <template v-else>
                  <div class="fields-grid">
                    <label class="field" for="qq-app-id">
                      <span>AppID</span>
                      <input id="qq-app-id" v-model.trim="form.qq_bot.app_id" inputmode="numeric" :disabled="qqBinding" class="input" @input="resetQQTarget" />
                    </label>
                    <label class="field" for="qq-app-secret">
                      <span>AppSecret</span>
                      <input id="qq-app-secret" v-model.trim="qqAppSecret" type="password" autocomplete="new-password" :disabled="qqBinding || clearQQAppSecret"
                        :placeholder="hasSavedQQAppSecret ? '已配置，留空保留' : '输入 QQ 开放平台的 AppSecret'" class="input" />
                    </label>
                    <label class="field" for="qq-target-type">
                      <span>接收类型</span>
                      <select id="qq-target-type" v-model="form.qq_bot.target_type" :disabled="qqBinding" class="input" @change="resetQQTarget">
                        <option value="group">QQ群</option>
                        <option value="private">QQ 私聊</option>
                      </select>
                    </label>
                    <label class="field" for="qq-target-openid">
                      <span>{{ form.qq_bot.target_type === 'group' ? 'QQ群 OpenID' : '用户 OpenID' }}</span>
                      <input id="qq-target-openid" v-model.trim="form.qq_bot.target_openid" :disabled="qqBinding" class="input" @input="resetQQSnapshot" />
                    </label>
                  </div>
                  <label v-if="hasSavedQQAppSecret && !form.channels.includes('qq')" class="check-label">
                    <input v-model="clearQQAppSecret" type="checkbox" :disabled="qqBinding || !!qqAppSecret" /> 保存时移除旧 AppSecret
                  </label>
                  <template v-if="form.channels.includes('qq')">
                    <label class="check-label">
                      <input v-model="form.qq_bot.include_snapshot" type="checkbox" :disabled="qqBinding" @change="clearQQSnapshotWait" /> 随 QQ 告警发送摄像头抓拍
                    </label>
                    <label class="check-label">
                      <input v-model="form.qq_bot.include_detection_boxes" type="checkbox" :disabled="qqBinding || !form.qq_bot.include_snapshot" /> 抓拍图上标注检测框
                    </label>
                    <p v-if="form.qq_bot.include_snapshot" class="muted">告警详情使用同一张图。触发帧可用时，才会标注检测框。</p>
                    <label class="check-label">
                      <input v-model="form.qq_bot.wait_for_snapshot" type="checkbox" :disabled="qqBinding || !form.qq_bot.include_snapshot" aria-describedby="qq-snapshot-wait-hint" /> 等待抓拍就绪再发送 QQ 告警
                    </label>
                    <p v-if="form.qq_bot.include_snapshot" id="qq-snapshot-wait-hint" class="muted">开启后最多等图 15 分钟，超时会标记投递失败。图片就绪后可重试。</p>
                    <div class="actions">
                      <button type="button" class="btn" :disabled="qqBinding || !form.qq_bot.app_id || (!qqAppSecret && !hasSavedQQAppSecret)" @click="bindQQTarget">
                        {{ qqBinding ? '等待 QQ 消息…' : '绑定 QQ 接收对象' }}
                      </button>
                      <button v-if="qqBinding" type="button" class="btn" @click="qqBindingRequest?.abort()">取消绑定</button>
                    </div>
                    <p v-if="qqBinding" class="feedback" role="status">请在 45 秒内{{ form.qq_bot.target_type === 'group' ? '到目标群里 @机器人并发送' : '私聊机器人并发送' }} <code>绑定告警 {{ qqBindingCode }}</code>。</p>
                    <p v-if="qqBindingError" class="feedback error" role="alert">{{ qqBindingError }}</p>
                  </template>
                </template>
              </div>
            </div>
          </fieldset>
          <div class="panel-footer">
            <div class="footer-row">
              <span v-if="saved" class="success" role="status">通知设置已保存</span>
              <span v-else-if="notificationDirty" class="muted">有未保存的更改</span>
              <span v-else class="muted">{{ enabledChannelCount ? `已启用 ${enabledChannelCount} 个通知渠道` : '未启用外部通知' }}</span>
              <button class="btn btn-primary" type="submit" :disabled="!notificationDirty || saving || qqBinding">{{ saving ? '保存中…' : '保存通知设置' }}</button>
            </div>
            <p v-if="saveError" class="feedback error" role="alert">{{ saveError }}</p>
          </div>
        </form>

        <details class="panel-disclosure" @toggle="openDelivery">
          <summary><span>测试与投递记录</span><span class="chevron" aria-hidden="true">›</span></summary>
          <div class="disclosure-body">
            <div class="footer-row">
              <div class="actions">
                <button type="button" class="btn" :disabled="saving || testNotifyBusy || !hasSavedExternalChannel" @click="sendTestNotify()">发送测试通知</button>
                <button v-if="savedChannels.includes('qq')" type="button" class="btn" :disabled="saving || testNotifyBusy || qqBinding" @click="sendTestNotify(true)">发送 QQ 测试图片</button>
              </div>
              <button type="button" class="configure-button" :disabled="outboxLoading" @click="loadOutbox">{{ outboxLoading ? '刷新中…' : '刷新记录' }}</button>
            </div>
            <p v-if="notificationDirty" class="muted help">测试使用已保存的配置。</p>
            <p v-if="testNotifyMessage" class="success" role="status">{{ testNotifyMessage }}</p>
            <p v-if="testNotifyError || outboxError" class="feedback error" role="alert">{{ testNotifyError || outboxError }}</p>
            <p v-if="!outbox.length && !outboxLoading && !outboxError" class="muted help">暂无投递记录</p>
            <ul v-if="outbox.length" class="record-list">
              <li v-for="item in outbox.slice(0, 10)" :key="item.id">
                <div class="record-name">
                  <strong>{{ channelLabel(item.channel) }}</strong>
                  <span class="muted">{{ item.business_event_id }}</span>
                  <span v-if="item.channel === 'qq' && item.status !== 'sent' && item.last_error" class="muted">{{ item.last_error }}</span>
                </div>
                <div class="actions">
                  <span class="badge" :class="item.status === 'sent' ? 'badge-ok' : item.status === 'pending' ? 'badge-low' : 'badge-high'">{{ outboxStatus[item.status] || '状态未知' }}</span>
                  <button v-if="item.status !== 'sent' && item.status !== 'pending'" type="button" class="configure-button" :disabled="!!retrying" @click="retryItem(item.id)">重试</button>
                </div>
              </li>
            </ul>
          </div>
        </details>
      </template>
    </section>

    <section v-show="activeSection === 'security'" id="settings-security" class="card settings-panel" aria-labelledby="security-title">
      <header class="panel-heading">
        <div>
          <h2 id="security-title">登录安全</h2>
          <p>管理登录有效期和管理员密码。</p>
        </div>
      </header>

      <form class="panel-body" @submit.prevent="saveSecuritySettings">
        <h3>登录有效期</h3>
        <p class="muted help">到期后需要重新登录。保存新有效期后，当前会话会重新计时。</p>
        <div class="actions">
          <label for="session-timeout-minutes" class="minutes-label">
            <input id="session-timeout-minutes" v-model.number="sessionTimeoutMinutes" class="input" aria-label="登录有效期（分钟）"
              type="number" min="1" max="1440" step="1" required :disabled="!securityLoaded || securityLoading || securitySaving" @input="clearSecuritySaveFeedback" />
            分钟
          </label>
          <button v-if="securityLoaded" class="btn btn-primary" type="submit" :disabled="!validSessionTimeout || securitySaving">{{ securitySaving ? '保存中…' : '保存有效期' }}</button>
          <button v-else type="button" class="btn" :disabled="securityLoading" @click="loadSecuritySettings">{{ securityLoading ? '加载中…' : '重新加载' }}</button>
        </div>
        <p v-if="securitySaved" class="success" role="status">登录有效期已更新</p>
        <p v-if="securityLoadError || securitySaveError" class="feedback error" role="alert">{{ securityLoadError || securitySaveError }}</p>
      </form>

      <details class="panel-disclosure" @toggle="clearPasswordOnClose">
        <summary><span>修改管理员密码</span><span class="chevron" aria-hidden="true">›</span></summary>
        <form class="disclosure-body" @submit.prevent="changeAdminPassword">
          <p class="muted help">新密码需为 12–72 字节。更新后，其他设备上的旧会话会失效。</p>
          <fieldset class="password-fields" :disabled="passwordBusy">
            <legend class="visually-hidden">更新管理员密码</legend>
            <label class="field" for="admin-current-password">当前密码
              <input id="admin-current-password" v-model="passwordForm.current" class="input" type="password" autocomplete="current-password" required />
            </label>
            <label class="field" for="admin-new-password">新密码
              <input id="admin-new-password" v-model="passwordForm.next" class="input" type="password" autocomplete="new-password" required />
            </label>
            <label class="field" for="admin-confirm-password">确认新密码
              <input id="admin-confirm-password" v-model="passwordForm.confirm" class="input" type="password" autocomplete="new-password" required />
            </label>
          </fieldset>
          <button class="btn btn-primary" type="submit" :disabled="passwordBusy">{{ passwordBusy ? '更新中…' : '更新密码' }}</button>
          <p v-if="passwordMessage" class="success" role="status">{{ passwordMessage }}</p>
          <p v-if="passwordError" class="feedback error" role="alert">{{ passwordError }}</p>
        </form>
      </details>
    </section>

    <section v-show="activeSection === 'media-access'" id="settings-media-access" class="card settings-panel" aria-labelledby="media-access-title">
      <header class="panel-heading">
        <div>
          <h2 id="media-access-title">媒体访问</h2>
          <p>控制所有用户从网页读取图片、回放和实时画面的方式。</p>
        </div>
      </header>
      <form class="panel-body" @submit.prevent="saveMediaAccess">
        <div class="actions">
          <label for="media-proxy-enabled">通过 BFF 代理媒体</label>
          <label class="switch">
            <input id="media-proxy-enabled" v-model="mediaProxyEnabled" type="checkbox" role="switch"
              aria-describedby="media-proxy-help" :disabled="savedMediaProxy === null || mediaAccessBusy" @change="clearMediaFeedback" />
            <span aria-hidden="true"></span>
          </label>
        </div>
        <p id="media-proxy-help" class="muted help">开启后，图片、录像和 HTTP 直播经 BFF 转发。关闭后，已归档的图片和录像先经 BFF 登录鉴权，再跳转到对象存储或媒体服务下载。HTTP 直播直接连接媒体服务，临时生成检测框的告警图由 BFF 返回。保存后重新打开当前直播或录像以应用设置。</p>
        <button v-if="savedMediaProxy !== null" type="submit" class="btn btn-primary" :disabled="mediaAccessBusy || savedMediaProxy === mediaProxyEnabled">{{ mediaAccessBusy ? '保存中…' : '保存媒体访问设置' }}</button>
        <p v-else-if="mediaAccessBusy" class="muted help" role="status">正在加载媒体访问设置…</p>
        <button v-else type="button" class="btn" @click="loadMediaAccess">重新加载</button>
        <p v-if="mediaAccessSaved" class="success" role="status">媒体访问设置已保存，新的请求将使用此设置。</p>
        <p v-if="mediaAccessError" class="feedback error" role="alert">{{ mediaAccessError }}</p>
      </form>
    </section>

    <section v-show="activeSection === 'mijia'" id="settings-mijia" class="card settings-panel" aria-labelledby="mijia-title">
      <header class="panel-heading">
        <div>
          <h2 id="mijia-title">米家接入</h2>
          <p>连接小米账号，将米家摄像头添加到系统。</p>
        </div>
        <span v-if="miLoaded" class="badge" :class="miStatus.configured ? 'badge-ok' : 'badge-low'">{{ miStatus.configured ? '已连接' : '未连接' }}</span>
      </header>

      <p v-if="miLoading && !miLoaded" class="panel-body muted" role="status">正在读取账号状态…</p>
      <div v-else-if="!miLoaded" class="panel-body">
        <p v-if="miError" class="feedback error" role="alert">{{ miError }}</p>
        <button type="button" class="btn" @click="loadMiStatus">重新加载</button>
      </div>
      <template v-else>
        <div v-if="miStatus.configured" class="panel-body">
          <div class="footer-row">
            <h3>小米账号</h3>
            <div class="actions">
              <button class="btn" type="button" :disabled="miBusy || devLoading || !!onboarding" @click="toggleMiLogin">{{ miRelogin ? '收起登录表单' : '重新登录' }}</button>
              <button class="btn" type="button" :disabled="miBusy || !!onboarding" @click="logoutMi">断开账号</button>
            </div>
          </div>
          <p v-if="!miRelogin && miError" class="feedback error" role="alert">{{ miError }}</p>
        </div>

        <form v-if="!miStatus.configured || miRelogin" class="panel-body mi-login" @submit.prevent="startMiLogin(miRelogin)">
          <div class="fields-grid">
            <label class="field" for="mi-account">小米账号
              <input id="mi-account" v-model.trim="miLogin.username" placeholder="手机号 / 邮箱 / 小米 ID" autocomplete="username" class="input" :disabled="miBusy" required />
            </label>
            <label class="field" for="mi-password">小米密码
              <input id="mi-password" v-model="miLogin.password" type="password" autocomplete="current-password" class="input" :disabled="miBusy" required />
            </label>
          </div>
          <button class="btn btn-primary" type="submit" :disabled="miBusy">{{ miBusy ? '处理中…' : '登录小米账号' }}</button>
        </form>

        <div v-if="miLoginState?.status === 'need_2fa'" class="panel-body verification">
          <p class="help">验证码将发往 {{ miLoginState.masked_target || '安全手机或邮箱' }}。</p>
          <form class="actions" @submit.prevent="verifyMiCode">
            <button class="btn" type="button" :disabled="miBusy" @click="sendMiCode">发送验证码</button>
            <input v-model.trim="miCode" type="password" autocomplete="one-time-code" inputmode="numeric" aria-label="小米验证码" placeholder="输入验证码" class="input code-input" :disabled="miBusy" required />
            <button class="btn btn-primary" type="submit" :disabled="miBusy || !miCode">提交验证</button>
          </form>
        </div>
        <div v-if="miLoginState?.status === 'need_browser_confirm'" class="panel-body verification">
          <a :href="miLoginState.notification_url" target="_blank" rel="noreferrer" class="text-link">打开小米安全确认页面 <span aria-hidden="true">↗</span></a>
        </div>
        <div v-if="miMsg || (miError && (!miStatus.configured || miRelogin))" class="panel-body mi-feedback">
          <p v-if="miMsg" class="muted help" role="status">{{ miMsg }}</p>
          <p v-if="miError && (!miStatus.configured || miRelogin)" class="feedback error" role="alert">{{ miError }}</p>
        </div>

        <details v-if="miStatus.configured" class="panel-disclosure" @toggle="openMiDevices">
          <summary>
            <span>云端摄像头 <small v-if="devLoaded">{{ miDevices.length }} 台</small></span>
            <span class="chevron" aria-hidden="true">›</span>
          </summary>
          <div class="disclosure-body">
            <button type="button" class="btn" :disabled="devLoading" @click="fetchMiDevices">{{ devLoading ? '加载中…' : '刷新设备列表' }}</button>
            <p v-if="devError" class="feedback error" role="alert">{{ devError }}</p>
            <ul v-if="miDevices.length" class="record-list">
              <li v-for="device in miDevices" :key="device.did">
                <div class="record-name">
                  <strong>{{ device.name || device.model }}</strong>
                  <span class="muted">{{ device.model }} · {{ device.isOnline ? '在线' : '离线' }}</span>
                </div>
                <button type="button" class="btn" :disabled="!!onboarding || miBusy" @click="onboardMiDevice(device)">{{ onboarding === device.did ? '接入中…' : '接入摄像头' }}</button>
              </li>
            </ul>
            <p v-else-if="devLoaded && !devLoading && !devError" class="muted help">暂无云端设备。</p>
          </div>
        </details>

        <details class="panel-disclosure" @toggle="clearMiImportWhenClosed">
          <summary><span>高级 · 手动导入已有凭据</span><span class="chevron" aria-hidden="true">›</span></summary>
          <form class="disclosure-body mi-login" autocomplete="off" @submit.prevent="importMiCredentials">
            <p v-if="miStatus.configured" class="help">导入将替换当前接入的小米账号凭据。</p>
            <div class="fields-grid">
              <label class="field">用户 ID<input v-model.trim="miImport.userId" class="input" required :disabled="miBusy" /></label>
              <label class="field">Service Token<input v-model.trim="miImport.serviceToken" class="input" type="password" autocomplete="off" required :disabled="miBusy" /></label>
              <label class="field">Ssecurity<input v-model.trim="miImport.ssecurity" class="input" type="password" autocomplete="off" required :disabled="miBusy" /></label>
              <label class="field">Pass Token（选填）<input v-model.trim="miImport.passToken" class="input" type="password" autocomplete="off" :disabled="miBusy" /></label>
            </div>
            <button type="submit" class="btn btn-primary" :disabled="miBusy || devLoading || Boolean(onboarding)">导入凭据</button>
            <p v-if="miImportError" class="feedback error" role="alert">{{ miImportError }}</p>
            <p v-if="miImportMessage" class="help" role="status">{{ miImportMessage }}</p>
          </form>
        </details>

        <footer class="panel-footer">
          <RouterLink to="/settings/stream-relay" class="text-link">查看摄像头中转状态 <span aria-hidden="true">↗</span></RouterLink>
        </footer>
      </template>
    </section>

    <section v-show="activeSection === 'appearance'" id="settings-appearance" class="card settings-panel" aria-labelledby="appearance-title">
      <header class="panel-heading"><div><h2 id="appearance-title">外观</h2><p>主题偏好保存在此浏览器。</p></div></header>
      <fieldset class="panel-body theme-options">
        <legend class="theme-legend">主题</legend>
        <label v-for="choice in themeChoices" :key="choice.value">
          <input type="radio" name="appearance" :value="choice.value" :checked="themePreference === choice.value" @change="setTheme(choice.value)" />
          {{ choice.label }}
        </label>
      </fieldset>
    </section>

  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch, watchEffect } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import { api, type MiLoginResp, type NotificationOutboxItem, type NotificationSettings, type NotificationSettingsUpdate, type QQNotificationSettings } from '../api/client'
import { useButlerStore } from '../stores/butler'
import { setTheme, themePreference, type Theme } from '../theme'
import { defaultSettingsSection, settingsSections, type SettingsSection } from '../router/navigation'

const props = defineProps<{ section?: string }>()
const emit = defineEmits<{ directoryValues: [values: Partial<Record<SettingsSection, string>>] }>()
const router = useRouter()
const store = useButlerStore()
const themeChoices: { value: Theme; label: string }[] = [
  { value: 'system', label: '跟随系统' },
  { value: 'light', label: '浅色' },
  { value: 'dark', label: '深色' },
]
const activeSection = ref<SettingsSection>(defaultSettingsSection)
const channels = [
  { id: 'webhook', label: 'Webhook', description: '向自建服务发送告警' },
  { id: 'feishu', label: '飞书机器人', description: '向飞书群发送告警' },
  { id: 'qq', label: 'QQ 官方机器人', description: '向 QQ 群或私聊发送告警' },
] as const
type Channel = (typeof channels)[number]['id']
const webhookChannels = ['webhook', 'feishu'] as const
const webhookKeys = { webhook: 'webhook_url', feishu: 'feishu_webhook' } as const
const openChannel = ref<Channel | null>(null)
const defaultQQSettings: QQNotificationSettings = {
  app_id: '', target_type: 'group', target_openid: '', include_snapshot: false, include_detection_boxes: false, wait_for_snapshot: false,
}

const loaded = ref(false)
const loading = ref(false)
const loadError = ref('')
const saved = ref(false)
const saving = ref(false)
const saveError = ref('')
const form = ref({ channels: [] as string[], qq_bot: { ...defaultQQSettings } })
const savedChannels = ref<string[]>([])
const savedQQ = ref({ ...defaultQQSettings })
const savedQQSecret = ref(false)
const configuredWebhooks = ref({ webhook: false, feishu: false })
const webhookDrafts = ref({ webhook: '', feishu: '' })
const clearWebhook = ref({ webhook: false, feishu: false })
const qqAppSecret = ref('')
const clearQQAppSecret = ref(false)
const qqBinding = ref(false)
const qqBindingCode = ref('')
const qqBindingError = ref('')
let qqBindingRequest: AbortController | undefined

const hasSavedQQAppSecret = computed(() => savedQQSecret.value && form.value.qq_bot.app_id === savedQQ.value.app_id)
const enabledChannelCount = computed(() => channels.filter(channel => form.value.channels.includes(channel.id)).length)
const hasSavedExternalChannel = computed(() => channels.some(channel => savedChannels.value.includes(channel.id)))
const notificationUpdate = computed<NotificationSettingsUpdate>(() => {
  const changes: NotificationSettingsUpdate = {}
  const draft = form.value
  if (draft.channels.length !== savedChannels.value.length || draft.channels.some(channel => !savedChannels.value.includes(channel))) {
    changes.channels = draft.channels
  }
  for (const channel of webhookChannels) {
    if (webhookDrafts.value[channel] || clearWebhook.value[channel]) changes[webhookKeys[channel]] = webhookDrafts.value[channel]
  }
  if (qqAppSecret.value || clearQQAppSecret.value || JSON.stringify(draft.qq_bot) !== JSON.stringify(savedQQ.value)) {
    changes.qq_bot = { ...draft.qq_bot }
    if (qqAppSecret.value || clearQQAppSecret.value) changes.qq_bot.app_secret = qqAppSecret.value
  }
  return changes
})
const notificationDirty = computed(() => Object.keys(notificationUpdate.value).length > 0)

const outbox = ref<NotificationOutboxItem[]>([])
const outboxLoading = ref(false)
const outboxError = ref('')
const retrying = ref('')
const outboxStatus: Record<string, string> = { sent: '已送达', pending: '待投递', failed: '投递失败' }
const testNotifyBusy = ref(false)
const testNotifyMessage = ref('')
const testNotifyError = ref('')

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
const validSessionTimeout = computed(() => typeof sessionTimeoutMinutes.value === 'number'
  && Number.isInteger(sessionTimeoutMinutes.value) && sessionTimeoutMinutes.value >= 1 && sessionTimeoutMinutes.value <= 1440)
let securityDisposed = false

type MiDevice = Awaited<ReturnType<typeof api.miDevices>>['devices'][number]
const miLoaded = ref(false)
const miLoading = ref(false)
const miBusy = ref(false)
const miRelogin = ref(false)
const miMsg = ref('')
const miError = ref('')
const miCode = ref('')
const miLoginState = ref<MiLoginResp | null>(null)
const miStatus = ref<{ configured: boolean; user_id?: string }>({ configured: false })
const miLogin = ref({ username: '', password: '' })
const blankMiImport = () => ({ userId: '', serviceToken: '', ssecurity: '', passToken: '' })
const miImport = ref(blankMiImport())
const miImportMessage = ref('')
const miImportError = ref('')
const miDevices = ref<MiDevice[]>([])
const devLoaded = ref(false)
const devLoading = ref(false)
const devError = ref('')
const onboarding = ref('')

const savedMediaProxy = ref<boolean | null>(null)
const mediaProxyEnabled = ref(false)
const mediaAccessBusy = ref(false)
const mediaAccessSaved = ref(false)
const mediaAccessError = ref('')

function openSection(section: typeof activeSection.value) {
  if (section === activeSection.value) return
  resetPasswordForm()
  miLogin.value.password = ''
  miCode.value = ''
  miImport.value = blankMiImport()
  miImportError.value = miImportMessage.value = ''
  activeSection.value = section
  if (section === 'security' && !securityLoaded.value) void loadSecuritySettings()
  if (section === 'media-access' && savedMediaProxy.value === null) void loadMediaAccess()
  if (section === 'mijia' && !miLoaded.value) void loadMiStatus()
}

function clearMediaFeedback() {
  mediaAccessSaved.value = false
  mediaAccessError.value = ''
}

async function loadMediaAccess() {
  if (mediaAccessBusy.value) return
  clearMediaFeedback()
  mediaAccessBusy.value = true
  try {
    const settings = await api.getMediaAccess()
    savedMediaProxy.value = mediaProxyEnabled.value = settings.proxy_enabled
  } catch {
    mediaAccessError.value = '无法读取媒体访问设置，请重试。'
  } finally {
    mediaAccessBusy.value = false
  }
}

async function saveMediaAccess() {
  if (mediaAccessBusy.value || savedMediaProxy.value === null || savedMediaProxy.value === mediaProxyEnabled.value) return
  clearMediaFeedback()
  mediaAccessBusy.value = true
  try {
    const settings = await api.putMediaAccess(mediaProxyEnabled.value)
    savedMediaProxy.value = mediaProxyEnabled.value = settings.proxy_enabled
    mediaAccessSaved.value = true
  } catch {
    mediaAccessError.value = '无法保存媒体访问设置，请重试。'
  } finally {
    mediaAccessBusy.value = false
  }
}

function applyNotificationSettings(settings: NotificationSettings) {
  const qq = settings.qq_bot
  savedQQ.value = {
    app_id: qq?.app_id || '',
    target_type: qq?.target_type || 'group',
    target_openid: qq?.target_openid || '',
    include_snapshot: Boolean(qq?.include_snapshot),
    include_detection_boxes: Boolean(qq?.include_detection_boxes),
    wait_for_snapshot: Boolean(qq?.wait_for_snapshot),
  }
  savedQQSecret.value = Boolean(qq?.app_secret_configured)
  savedChannels.value = Array.isArray(settings.channels) ? [...settings.channels] : ['console']
  form.value = { channels: [...savedChannels.value], qq_bot: { ...savedQQ.value } }
  configuredWebhooks.value = { webhook: Boolean(settings.webhook_url_configured), feishu: Boolean(settings.feishu_webhook_configured) }
  webhookDrafts.value = { webhook: '', feishu: '' }
  clearWebhook.value = { webhook: false, feishu: false }
  qqAppSecret.value = ''
  clearQQAppSecret.value = false
}

async function load() {
  if (loading.value || saving.value) return
  loading.value = true
  loadError.value = ''
  try {
    applyNotificationSettings(await api.getSettings())
    loaded.value = true
  } catch {
    loadError.value = '无法读取通知设置，请重试。'
  } finally {
    loading.value = false
  }
}

function clearSaveFeedback() {
  saved.value = false
  saveError.value = ''
}

function toggleChannelPanel(channel: Channel) {
  openChannel.value = openChannel.value === channel ? null : channel
}

function handleChannelChange(channel: Channel) {
  if (!form.value.channels.includes(channel)) return
  if (channel === 'qq') clearQQAppSecret.value = false
  else clearWebhook.value[channel] = false
  openChannel.value = channel
}

function channelLabel(channel: string) {
  return channels.find(item => item.id === channel)?.label || (channel === 'console' ? '控制台' : channel)
}

async function save() {
  if (!loaded.value || !notificationDirty.value || saving.value || qqBinding.value) return
  clearSaveFeedback()
  for (const channel of webhookChannels) {
    if (form.value.channels.includes(channel) && !configuredWebhooks.value[channel] && !webhookDrafts.value[channel]) {
      openChannel.value = channel
      saveError.value = `请先填写${channelLabel(channel)}的 Webhook 地址。`
      return
    }
    if (webhookDrafts.value[channel]) {
      try {
        const address = new URL(webhookDrafts.value[channel])
        if (!['http:', 'https:'].includes(address.protocol)) throw new Error()
      } catch {
        openChannel.value = channel
        saveError.value = `请输入有效的 ${channelLabel(channel)} HTTP 或 HTTPS 地址。`
        return
      }
    }
  }
  saving.value = true
  try {
    const response = await api.updateNotificationSettings(notificationUpdate.value)
    if (!response.ok || !response.settings) throw new Error('服务未确认保存结果，请重试。')
    applyNotificationSettings(response.settings)
    saved.value = true
  } catch (cause) {
    saveError.value = cause instanceof Error ? cause.message : '通知设置保存失败，请重试。'
  } finally {
    saving.value = false
  }
}

function resetQQTarget() {
  form.value.qq_bot.target_openid = ''
  resetQQSnapshot()
  qqBindingError.value = ''
}

function resetQQSnapshot() {
  form.value.qq_bot.include_snapshot = false
  form.value.qq_bot.include_detection_boxes = false
  clearQQSnapshotWait()
}

function clearQQSnapshotWait() {
  if (!form.value.qq_bot.include_snapshot) form.value.qq_bot.wait_for_snapshot = false
}

async function bindQQTarget() {
  if (qqBinding.value || saving.value) return
  const request = new AbortController()
  qqBindingRequest = request
  qqBinding.value = true
  qqBindingError.value = ''
  qqBindingCode.value = Array.from(crypto.getRandomValues(new Uint8Array(6)), byte => byte.toString(16).padStart(2, '0')).join('').toUpperCase()
  const { app_id, target_type } = form.value.qq_bot
  try {
    const response = await api.bindQQTarget({ app_id, target_type, app_secret: qqAppSecret.value || undefined, code: qqBindingCode.value }, request.signal)
    if (request.signal.aborted) return
    if (form.value.qq_bot.target_openid !== response.target_openid) resetQQSnapshot()
    form.value.qq_bot.target_openid = response.target_openid
    clearSaveFeedback()
  } catch (cause) {
    if (!request.signal.aborted) qqBindingError.value = cause instanceof Error ? cause.message : '未能获取 QQ 接收对象，请重试。'
  } finally {
    qqBindingRequest = undefined
    qqBinding.value = false
  }
}

function openDelivery(event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open) void loadOutbox()
}

async function loadOutbox() {
  if (outboxLoading.value) return
  outboxLoading.value = true
  outboxError.value = ''
  try {
    outbox.value = ((await api.getOutbox()).items || []).filter(item => item.channel !== 'console')
  } catch {
    outboxError.value = '无法读取通知投递记录，请刷新重试。'
  } finally {
    outboxLoading.value = false
  }
}

async function retryItem(id: string) {
  if (retrying.value) return
  retrying.value = id
  outboxError.value = ''
  try {
    await api.retryOutbox(id)
    await loadOutbox()
  } catch {
    outboxError.value = '重试请求失败，请稍后再试。'
  } finally {
    retrying.value = ''
  }
}

async function sendTestNotify(withQQImage = false) {
  if (testNotifyBusy.value || saving.value) return
  testNotifyBusy.value = true
  testNotifyMessage.value = ''
  testNotifyError.value = ''
  try {
    if (withQQImage) await api.testQQImage()
    else await api.testNotify()
    testNotifyMessage.value = '测试已提交，可刷新记录查看投递结果。'
    await loadOutbox()
  } catch (cause) {
    testNotifyError.value = cause instanceof Error ? cause.message : '测试通知提交失败。'
  } finally {
    testNotifyBusy.value = false
  }
}

async function loadSecuritySettings() {
  if (securityLoading.value || securitySaving.value) return
  securityLoading.value = true
  securityLoaded.value = false
  securityLoadError.value = ''
  clearSecuritySaveFeedback()
  try {
    const { session_timeout_minutes: minutes } = await api.getSecuritySettings()
    if (securityDisposed) return
    if (!Number.isInteger(minutes) || minutes < 1 || minutes > 1440) throw new Error('服务返回了无效的登录有效期。')
    sessionTimeoutMinutes.value = minutes
    securityLoaded.value = true
  } catch (cause) {
    if (!securityDisposed) securityLoadError.value = (cause as Error)?.message || '登录安全设置加载失败，请重试。'
  } finally {
    securityLoading.value = false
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
  securitySaving.value = true
  try {
    const settings = await api.putSecuritySettings(Number(sessionTimeoutMinutes.value))
    if (securityDisposed) return
    sessionTimeoutMinutes.value = settings.session_timeout_minutes
    securitySaved.value = true
  } catch (cause) {
    if (!securityDisposed) securitySaveError.value = cause instanceof Error ? cause.message : '登录有效期保存失败，请重试。'
  } finally {
    securitySaving.value = false
  }
}

function resetPasswordForm() {
  passwordForm.value = { current: '', next: '', confirm: '' }
  passwordError.value = ''
  passwordMessage.value = ''
}

function clearPasswordOnClose(event: Event) {
  if (!(event.currentTarget as HTMLDetailsElement).open) resetPasswordForm()
}

async function changeAdminPassword() {
  if (passwordBusy.value) return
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
    resetPasswordForm()
    passwordMessage.value = '密码已更新，其他设备的旧会话已失效。'
  } catch (cause) {
    passwordError.value = cause instanceof Error ? cause.message : '密码更新失败，请检查当前密码后重试。'
  } finally {
    passwordBusy.value = false
  }
}

async function loadMiStatus() {
  if (miLoading.value) return
  miLoading.value = true
  miError.value = ''
  try {
    miStatus.value = await api.getMiCreds()
    miLoaded.value = true
  } catch {
    miError.value = '无法读取小米账号状态，请重试。'
  } finally {
    miLoading.value = false
  }
}

function clearMiImportWhenClosed(event: Event) {
  if (!(event.currentTarget as HTMLDetailsElement).open) miImport.value = blankMiImport()
}

async function importMiCredentials() {
  if (miBusy.value || devLoading.value || onboarding.value) return
  const { userId, serviceToken, ssecurity, passToken } = miImport.value
  if (!userId || !serviceToken || !ssecurity) return
  miBusy.value = true
  miImportError.value = miImportMessage.value = ''
  try {
    await api.saveMiCreds({ userId, serviceToken, ssecurity, ...(passToken ? { passToken } : {}) })
    miImport.value = blankMiImport()
    miLoginState.value = null
    miCode.value = ''
    miRelogin.value = false
    miDevices.value = []
    devLoaded.value = false
    miImportMessage.value = '凭据已导入。'
    // Keep the saved result visible even if verifying the account status fails.
    miStatus.value = { configured: true }
    await loadMiStatus()
  } catch {
    miImportError.value = '凭据导入失败，请核对字段和服务连接后重试。'
  } finally {
    miBusy.value = false
  }
}

function toggleMiLogin() {
  miRelogin.value = !miRelogin.value
  miLogin.value.password = ''
  miLoginState.value = null
  miCode.value = ''
  miMsg.value = ''
  miError.value = ''
}

async function runMiLogin(request: () => Promise<MiLoginResp>) {
  if (miBusy.value) return
  miBusy.value = true
  miMsg.value = ''
  miError.value = ''
  try {
    const response = await request()
    miLoginState.value = response
    if (response.status === 'error') {
      miError.value = response.message || '小米账号验证失败，请重试。'
      return
    }
    miMsg.value = response.message || ''
    if (response.status === 'ok') {
      miLogin.value = { username: '', password: '' }
      miCode.value = ''
      miRelogin.value = false
      miDevices.value = []
      devLoaded.value = false
      await loadMiStatus()
      if (miStatus.value.configured) await fetchMiDevices()
    }
  } catch (cause) {
    miError.value = cause instanceof Error ? cause.message : '小米账号操作失败，请重试。'
  } finally {
    miBusy.value = false
  }
}

async function startMiLogin(force: boolean) {
  miLoginState.value = null
  const request = runMiLogin(() => api.miLoginStart(miLogin.value.username, miLogin.value.password, force))
  miLogin.value.password = ''
  await request
}

async function sendMiCode() {
  if (miBusy.value) return
  miBusy.value = true
  miMsg.value = ''
  miError.value = ''
  try {
    const response = await api.miSendCode()
    if (response.status === 'error') miError.value = response.message || '发送验证码失败。'
    else miMsg.value = response.message || '验证码已发送。'
  } catch {
    miError.value = '发送验证码失败，请重试。'
  } finally {
    miBusy.value = false
  }
}

async function verifyMiCode() {
  const request = runMiLogin(() => api.miVerifyCode(miCode.value))
  miCode.value = ''
  await request
}

async function logoutMi() {
  if (miBusy.value) return
  miBusy.value = true
  miError.value = ''
  try {
    await api.clearMiCreds()
    miStatus.value = { configured: false }
    miDevices.value = []
    devLoaded.value = false
    miLoginState.value = null
    miRelogin.value = false
    miLogin.value = { username: '', password: '' }
    miCode.value = ''
    miMsg.value = '小米账号已断开。'
  } catch {
    miError.value = '无法断开小米账号，请重试。'
  } finally {
    miBusy.value = false
  }
}

function openMiDevices(event: Event) {
  if ((event.currentTarget as HTMLDetailsElement).open && !devLoaded.value) void fetchMiDevices()
}

async function fetchMiDevices() {
  if (devLoading.value || !miStatus.value.configured) return
  const account = miStatus.value
  devLoading.value = true
  devError.value = ''
  try {
    const response = await api.miDevices()
    if (miStatus.value !== account) return
    miDevices.value = response.devices || []
    if (!miDevices.value.length && response.error) devError.value = response.error
    devLoaded.value = !devError.value
  } catch {
    if (miStatus.value === account) devError.value = '获取米家设备列表失败，请重试。'
  } finally {
    devLoading.value = false
  }
}

async function onboardMiDevice(device: MiDevice) {
  if (onboarding.value || miBusy.value) return
  const id = `mi_${device.did}`
  onboarding.value = device.did
  devError.value = ''
  try {
    await api.createStream({
      id,
      name: device.name || device.model,
      mi_device_id: device.did,
      internal_rtsp_url: `xiaomi://${miStatus.value.user_id || ''}:cn@${device.localip}?did=${encodeURIComponent(device.did)}&model=${encodeURIComponent(device.model)}`,
      mode: 'home',
      enabled: true,
    })
    await store.loadStreams()
    await router.push({ name: 'live', query: { stream_id: id } })
  } catch {
    devError.value = '无法接入摄像头，请检查设备状态后重试。'
  } finally {
    onboarding.value = ''
  }
}

onMounted(load)
watch(() => props.section, value => {
  openSection(settingsSections.find(section => section.id === value)?.id || defaultSettingsSection)
}, { immediate: true })
watchEffect(() => emit('directoryValues', {
  appearance: themeChoices.find(choice => choice.value === themePreference.value)?.label,
  mijia: miLoaded.value ? (miStatus.value.configured ? '已连接' : '未连接') : undefined,
  'media-access': savedMediaProxy.value === null ? undefined : (savedMediaProxy.value ? '通过 BFF 代理' : '直接访问媒体'),
}))
onUnmounted(() => {
  qqBindingRequest?.abort()
  securityDisposed = true
})
</script>

<style scoped>
.settings-page { width: min(100%, 700px); }
.theme-options { border: 0; min-width: 0; margin: 0; display: flex; flex-wrap: wrap; gap: 6px 16px; }
.theme-options label { display: inline-flex; align-items: center; gap: 6px; min-height: 44px; }
.theme-legend { margin-left: var(--section-inset); padding: 8px 0 0; }
.chevron { color: var(--muted); font-size: 21px; line-height: 1; }
.text-link { color: var(--accent); }
.text-link { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; font-weight: 600; }
.text-link:hover { text-decoration: underline; }

.settings-panel {
  --section-inset: clamp(16px, 3vw, 30px);
  padding: 0;
  background: var(--panel);
}
.panel-heading, .panel-body, .panel-footer, .disclosure-body { padding: 18px var(--section-inset); }
.panel-heading { display: flex; align-items: center; justify-content: space-between; gap: 10px 18px; flex-wrap: wrap; border-bottom: 1px solid var(--border); padding-block: 22px; }
.panel-heading h2 { margin: 0; font-size: 20px; font-weight: 650; }
.panel-heading p { margin: 4px 0 0; color: var(--muted); font-size: 13px; }
.panel-body, .disclosure-body { display: grid; justify-items: start; gap: 12px; margin: 0; }
.panel-body h3 { margin: 0; font-size: 15px; }
.panel-footer { background: rgba(8, 15, 29, .23); border-top: 1px solid var(--border); font-size: 13px; }
.panel-footer:last-child { border-radius: 0 0 13px 13px; }
.footer-row { display: flex; width: 100%; align-items: center; justify-content: space-between; gap: 10px 16px; flex-wrap: wrap; }
.footer-row > * { min-width: 0; }

.channel-list, .password-fields { min-width: 0; margin: 0; padding: 0; border: 0; }
.channel { padding-inline: var(--section-inset); }
.channel + .channel { border-top: 1px solid var(--border); }
.channel-row { display: flex; min-height: 72px; align-items: center; justify-content: space-between; gap: 8px 16px; padding-block: 10px; }
.channel-name, .record-name { min-width: 0; }
.channel-name strong, .record-name strong { display: block; font-size: 14px; }
.channel-name .muted, .record-name .muted { display: block; margin-top: 3px; font-size: 12px; }
.channel-actions, .actions { display: flex; align-items: center; gap: 10px; }
.actions { flex-wrap: wrap; }
.channel-actions { flex-shrink: 0; }
.configure-button {
  min-height: 36px;
  padding: 4px 8px;
  border: 1px solid transparent;
  border-radius: 8px;
  background: transparent;
  color: var(--accent);
  font-size: 13px;
  cursor: pointer;
}
.configure-button:hover:not(:disabled), .configure-button[aria-expanded="true"] { background: color-mix(in srgb, var(--accent) 12%, transparent); }
.configure-button:disabled { opacity: .55; cursor: default; }
.switch { position: relative; display: inline-flex; align-items: center; min-height: 44px; cursor: pointer; }
.switch input { position: absolute; inset: 0; width: 100%; height: 100%; margin: 0; opacity: 0; cursor: inherit; }
.switch span { display: flex; width: 42px; height: 24px; align-items: center; padding: 3px; border: 1px solid var(--border); border-radius: 999px; background: var(--border); }
.switch span::after { content: ''; width: 16px; height: 16px; border-radius: 50%; background: var(--muted); transition: transform .15s; }
.switch input:checked + span { border-color: var(--accent); background: var(--accent); }
.switch input:checked + span::after { transform: translateX(18px); background: #fff; }
.switch input:focus-visible + span { outline: 2px solid var(--accent); outline-offset: 3px; }
.switch input:disabled + span { opacity: .55; }
.channel-fields { display: grid; gap: 14px; margin-bottom: 16px; padding: 15px; border: 1px solid var(--border); border-radius: 10px; background: rgba(8, 15, 29, .32); }

.fields-grid { display: grid; width: 100%; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 12px 16px; }
.field { display: grid; gap: 6px; min-width: 0; font-size: 13px; font-weight: 600; }
.input { width: 100%; min-height: 40px; padding: 7px 10px; border: 1px solid var(--border-strong); border-radius: 8px; background: var(--bg); font-weight: 400; }
.input::placeholder { color: var(--muted); }
.input:disabled { opacity: .6; }
.check-label, .minutes-label { display: inline-flex; align-items: center; gap: 8px; font-size: 13px; }
.check-label input { margin: 0; accent-color: var(--accent); }
.minutes-label .input { width: 116px; }
.code-input { width: min(100%, 160px); }
.password-fields { display: grid; width: min(100%, 410px); gap: 12px; }
.mi-login, .verification { border-bottom: 1px solid var(--border); }
.mi-feedback { padding-block: 12px; }
.help, .success, .feedback { margin: 0; font-size: 13px; }
.success { color: var(--ok); }
.feedback { width: 100%; padding: 8px 10px; border-radius: 8px; background: color-mix(in srgb, var(--accent) 10%, transparent); }
.feedback.error { color: var(--danger); background: rgba(239, 68, 68, .12); }
.panel-footer .feedback { margin-top: 10px; }

.panel-disclosure { border-top: 1px solid var(--border); }
.panel-disclosure > summary { display: flex; min-height: 60px; align-items: center; justify-content: space-between; gap: 10px; padding: 10px var(--section-inset); list-style: none; font-size: 14px; font-weight: 600; cursor: pointer; }
.panel-disclosure > summary::-webkit-details-marker { display: none; }
.panel-disclosure > summary:hover { background: rgba(255, 255, 255, .025); }
.panel-disclosure > summary small { margin-left: 6px; color: var(--muted); font-size: 12px; font-weight: 400; }
.panel-disclosure[open] > summary .chevron { transform: rotate(90deg); }
.disclosure-body { padding-top: 0; }
.record-list { width: 100%; max-height: 360px; overflow-y: auto; margin: 0; padding: 0; list-style: none; }
.record-list li { display: flex; align-items: center; justify-content: space-between; gap: 8px 12px; padding: 10px 0; border-top: 1px solid var(--border); }
.visually-hidden { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }

@media (max-width: 490px) {
  .fields-grid { grid-template-columns: minmax(0, 1fr); }
  .channel-fields { padding: 12px; }
  .record-list li { flex-wrap: wrap; }
}
</style>
