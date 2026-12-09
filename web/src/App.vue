<template>
  <div v-if="!authReady || sessionOpening || (needAuth && (!authedUser || mustChangePassword))" class="auth-screen">
    <div v-if="!authReady || sessionOpening" class="card auth-card auth-loading" role="status">正在检查登录状态…</div>

    <form v-else-if="!authedUser" class="card auth-card" @submit.prevent="doLogin">
      <div class="auth-brand">
        <img class="auth-logo" src="/logo.svg" alt="" />
        <div>
          <h1 class="auth-title">登录 Ding-Butler</h1>
          <div class="auth-subtitle">家庭看护管理控制台</div>
        </div>
      </div>
      <label class="auth-label" for="login-user">用户名</label>
      <input id="login-user" v-model="loginUser" class="login-input" autocomplete="username" placeholder="admin" required />
      <label class="auth-label" for="login-password">密码</label>
      <input id="login-password" v-model="loginPass" class="login-input" type="password" autocomplete="current-password" placeholder="请输入密码" required />
      <button class="btn btn-primary" type="submit" :disabled="authBusy">{{ authBusy ? '登录中…' : '登录' }}</button>
      <div v-if="loginErr" class="auth-error" role="alert">{{ loginErr }}</div>
    </form>

    <form v-else class="card auth-card" @submit.prevent="submitForcedPasswordChange">
      <div class="auth-brand">
        <img class="auth-logo" src="/logo.svg" alt="" />
        <div>
          <h1 class="auth-title">请先修改初始密码</h1>
          <div class="auth-subtitle">为保障账户安全，设置新密码后才能进入控制台</div>
        </div>
      </div>
      <label class="auth-label" for="forced-current-password">当前密码</label>
      <input id="forced-current-password" v-model="changeCurrentPass" class="login-input" type="password" autocomplete="current-password" required />
      <label class="auth-label" for="forced-new-password">新密码</label>
      <input id="forced-new-password" v-model="changeNewPass" class="login-input" type="password" autocomplete="new-password" required />
      <label class="auth-label" for="forced-confirm-password">确认新密码</label>
      <input id="forced-confirm-password" v-model="changeConfirmPass" class="login-input" type="password" autocomplete="new-password" required />
      <div class="auth-hint">新密码需为 12–72 字节。</div>
      <button class="btn btn-primary" type="submit" :disabled="authBusy">{{ authBusy ? '保存中…' : '保存新密码并继续' }}</button>
      <div v-if="loginErr" class="auth-error" role="alert">{{ loginErr }}</div>
    </form>
  </div>

  <div v-else class="layout">
    <a class="skip-link" href="#workspace">跳到页面内容</a>
    <aside class="sidebar">
      <div class="brand">
        <img class="logo" src="/logo.svg" alt="Ding-Butler logo" />
        <div class="brand-name">
          <div class="title">Ding-Butler</div>
          <div class="sub">家庭看护系统</div>
        </div>
      </div>
      <nav id="primary-navigation" class="nav" aria-label="主导航">
        <div v-for="group in navigation" :key="group.id" class="nav-group">
          <div v-if="group.links.length > 1" :id="group.id" class="nav-group-label">{{ group.label }}</div>
          <ul class="nav-group-links" :aria-labelledby="group.links.length > 1 ? group.id : undefined">
            <li v-for="item in group.links" :key="item.to">
              <RouterLink :to="item.to" :aria-label="item.label"
                :class="{ 'section-active': sectionActive(item.to) }">
                <NavIcon :path="item.icon" />
                <span class="nav-label">{{ item.label }}</span>
                <span class="nav-label-compact">{{ item.short }}</span>
              </RouterLink>
            </li>
          </ul>
        </div>
      </nav>
      <div class="sse-pill">
        <span :class="['dot', store.sseConnected ? 'dot-on' : '']"></span>
        <span class="connection-status"><span class="status-prefix">实时连接</span>{{ store.sseConnected ? '在线' : '重连中' }}</span>
        <button v-if="needAuth && authedUser" class="logout-btn" :disabled="authBusy" @click="doLogout">退出</button>
      </div>
    </aside>
    <main id="workspace" class="content" tabindex="-1">
      <ParentLink v-if="route.meta.fromMore" class="standalone-parent" mobile-only to="/more" label="返回更多" />
      <RouterView v-slot="{ Component }">
        <component :is="Component" v-if="route.name === 'more'" :can-logout="needAuth && Boolean(authedUser)"
          :auth-busy="authBusy" :connected="store.sseConnected" @logout="doLogout" />
        <component :is="Component" v-else />
      </RouterView>
    </main>
    <nav class="bottom-navigation" aria-label="手机主导航">
      <RouterLink v-for="item in bottomLinks" :key="item.to" :to="item.to"
        :class="{ 'section-active': sectionActive(item.to) }">
        <NavIcon :path="item.icon" />
        <span>{{ item.short }}</span>
      </RouterLink>
    </nav>
    <div class="toast-stack" aria-live="polite">
      <article v-for="t in visibleToasts" :key="t.id" class="toast">
        <RouterLink :to="eventLink(t.id)" class="toast-link" @click="store.dismissToast(t.id)">
          <span :class="['badge', `badge-${t.severity}`]">{{ severityLabels[t.severity] }}</span>
          <div class="toast-msg">{{ t.summary || eventTypeName(t.event_type) }} <span aria-hidden="true">›</span></div>
        </RouterLink>
        <button type="button" class="toast-dismiss" aria-label="关闭告警提示" @click="store.dismissToast(t.id)">
          <NavIcon path="m6 6 12 12M18 6 6 18" />
        </button>
      </article>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import { api } from './api/client'
import { authSession, type SessionEndReason } from './auth/session'
import { useButlerStore } from './stores/butler'
import { bottomLinks, eventLink, navigation } from './router/navigation'
import NavIcon from './components/NavIcon.vue'
import ParentLink from './components/ParentLink.vue'
import { startTheme } from './theme'
import { eventTypeName, severityLabels } from './utils/eventLabels'

const store = useButlerStore()
const route = useRoute()
const visibleToasts = computed(() => store.toasts.filter(event => event.id !== route.params.eventId).slice(0, 2))
function sectionActive(path: string): boolean {
  if (path === '/more') return !bottomLinks.slice(0, 3).some(item => sectionActive(item.to))
  return route.matched.some(record => record.path === path)
    || (path === '/events' && route.name === 'event-detail')
}

let stopTheme: (() => void) | undefined
const needAuth = ref(false)
const authReady = ref(false)
const sessionOpening = ref(false)
const authBusy = ref(false)
const authedUser = ref('')
const mustChangePassword = ref(false)
const loginUser = ref('admin')
const loginPass = ref('')
const changeCurrentPass = ref('')
const changeNewPass = ref('')
const changeConfirmPass = ref('')
const loginErr = ref('')
let authAttempt = 0

function clearAuthenticatedState(reason: SessionEndReason) {
  authAttempt++
  needAuth.value = true
  authReady.value = true
  sessionOpening.value = false
  authBusy.value = false
  authedUser.value = ''
  mustChangePassword.value = false
  loginPass.value = ''
  changeCurrentPass.value = ''
  changeNewPass.value = ''
  changeConfirmPass.value = ''
  loginErr.value = reason === 'logout' ? '' : reason === 'remote-logout'
    ? '已在其他页面退出，请重新登录。' : '登录已失效，请重新登录。'
  store.clearSession()
}

const unsubscribeAuth = authSession.onInvalidated(clearAuthenticatedState)

async function initAuth() {
  const attempt = ++authAttempt
  try {
    const me = await api.authMe()
    if (attempt !== authAttempt) return
    needAuth.value = !me.auth_optional
    mustChangePassword.value = Boolean(me.must_change_password)
    if (me.authenticated || me.auth_optional) {
      authedUser.value = me.username
      store.setViewer(me.auth_optional && !me.authenticated ? null : me.username)
      if (!mustChangePassword.value) await loadSession()
    }
  } catch {
    if (attempt !== authAttempt) return
    needAuth.value = true
    loginErr.value = '无法检查登录状态，请确认服务连接后重试。'
  } finally {
    if (attempt === authAttempt) authReady.value = true
  }
}

async function loadSession() {
  const attempt = authAttempt
  sessionOpening.value = true
  await Promise.allSettled([store.loadStreams()])
  if (attempt === authAttempt) {
    sessionOpening.value = false
    if ((!needAuth.value || authedUser.value) && !mustChangePassword.value) store.startSSE()
  }
}

async function doLogin() {
  if (authBusy.value) return
  const attempt = ++authAttempt
  loginErr.value = ''
  authBusy.value = true
  try {
    const result = await api.login(loginUser.value, loginPass.value)
    if (attempt !== authAttempt) return
    authedUser.value = result.username || loginUser.value
    store.setViewer(authedUser.value)
    mustChangePassword.value = Boolean(result.must_change_password)
    if (mustChangePassword.value) {
      changeCurrentPass.value = loginPass.value
      changeNewPass.value = ''
      changeConfirmPass.value = ''
    } else {
      await loadSession()
    }
    loginPass.value = ''
  } catch {
    if (attempt === authAttempt) loginErr.value = '登录失败，请检查用户名、密码和服务连接。'
  } finally {
    if (attempt === authAttempt) authBusy.value = false
  }
}

async function submitForcedPasswordChange() {
  if (authBusy.value) return
  loginErr.value = ''
	const passwordBytes = new TextEncoder().encode(changeNewPass.value).length
	if (passwordBytes < 12 || passwordBytes > 72) {
		loginErr.value = '新密码需为 12–72 字节。'
    return
  }
  if (changeNewPass.value !== changeConfirmPass.value) {
    loginErr.value = '两次输入的新密码不一致。'
    return
  }
  authBusy.value = true
  const attempt = ++authAttempt
  try {
    await api.changePassword(changeCurrentPass.value, changeNewPass.value)
    if (attempt !== authAttempt) return
    mustChangePassword.value = false
    changeCurrentPass.value = ''
    changeNewPass.value = ''
    changeConfirmPass.value = ''
    await loadSession()
  } catch (e: any) {
    if (attempt === authAttempt) loginErr.value = e?.message || '密码修改失败，请检查当前密码后重试。'
  } finally {
    if (attempt === authAttempt) authBusy.value = false
  }
}

async function doLogout() {
  authSession.invalidate('logout')
  const attempt = authAttempt
  authBusy.value = true
  try {
    await api.logout()
  } catch {
    if (attempt === authAttempt) loginErr.value = '本页已退出，但服务器退出请求失败，请检查网络后重试。'
  } finally {
    if (attempt === authAttempt) authBusy.value = false
  }
}

onMounted(() => {
  stopTheme = startTheme()
  authSession.start()
  void initAuth()
})
onUnmounted(() => {
  stopTheme?.()
  unsubscribeAuth()
  authSession.stop()
  store.clearSession()
})
</script>

<style scoped>
.layout { --sidebar-width: 190px; display: flex; min-height: 100vh; min-height: 100dvh; }
.skip-link { position: fixed; top: 8px; left: 8px; transform: translateY(-160%); z-index: 110; padding: 8px 14px; border-radius: 6px; background: var(--text); color: var(--bg); }
.skip-link:focus { transform: none; }
.sidebar {
  position: sticky; top: 0; height: 100vh; height: 100dvh; overflow-y: auto; width: var(--sidebar-width); flex-shrink: 0;
  display: flex; flex-direction: column; gap: 20px; padding: 24px 14px 16px;
  background: var(--panel); border-right: 1px solid var(--border);
}
.brand { display: flex; align-items: center; gap: 10px; padding: 0 8px; }
.logo { width: 36px; height: 36px; object-fit: contain; }
.title { font-weight: 700; font-size: 17px; letter-spacing: -.025em; }
.sub { font-size: 12px; color: var(--muted); }
.nav { display: grid; gap: 15px; align-content: start; }
.nav-group-label {
  display: flex; align-items: center; gap: 10px; margin: 0 8px 7px;
  color: var(--muted); font-size: 11px; font-weight: 650; letter-spacing: .08em;
}
.nav-group-label::after { content: ''; flex: 1; border-top: 1px solid var(--border); }
.nav-group-links { display: grid; gap: 3px; list-style: none; margin: 0; padding: 0 0 0 4px; }
.nav a { display: flex; align-items: center; gap: 10px; padding: 9px 12px; min-height: 40px; border-radius: 6px; color: var(--text); font-size: 14px; }
.nav-label-compact { display: none; }
.nav a:hover { background: var(--panel-alt); }
.nav a.router-link-exact-active, .nav a.section-active { background: var(--selected); color: var(--accent); box-shadow: inset 3px 0 var(--accent); font-weight: 600; }
.sse-pill { margin-top: auto; padding: 12px 8px 0; border-top: 1px solid var(--border); color: var(--muted); display: flex; align-items: center; gap: 8px; font-size: 12px; }
.dot { width: 7px; height: 7px; flex-shrink: 0; border-radius: 50%; background: var(--muted); }
.dot-on { background: var(--ok); }
.content { flex: 1; min-width: 0; padding: clamp(16px, 1.2vw, 24px); }
.content:focus { outline: none; }
.toast-stack {
  position: fixed; right: max(20px, env(safe-area-inset-right)); bottom: max(20px, env(safe-area-inset-bottom)); display: flex; flex-direction: column; gap: 10px; z-index: 99;
  width: min(360px, calc(100% - 40px)); max-height: 50dvh; overflow-y: auto;
}
.toast {
  background: var(--panel); border: 1px solid var(--accent); border-radius: 10px;
  padding: 12px 16px; min-width: 0; overflow-wrap: anywhere; box-shadow: 0 10px 25px rgba(0,0,0,.45);
}
.toast-msg { margin-top: 6px; font-size: 13px; }
.auth-screen {
  min-height: 100vh; min-height: 100dvh; display: grid; place-items: center;
  padding: max(24px, env(safe-area-inset-top)) max(20px, env(safe-area-inset-right))
    max(24px, env(safe-area-inset-bottom)) max(20px, env(safe-area-inset-left));
  background: var(--bg);
}
.auth-card { width: min(100%, 420px); display: flex; flex-direction: column; gap: 12px; padding: clamp(20px, 5vw, 32px); }
.auth-loading { text-align: center; }
.auth-brand { display: flex; align-items: center; gap: 14px; margin-bottom: 8px; }
.auth-logo { width: 48px; height: 48px; flex: 0 0 48px; object-fit: contain; border-radius: 12px; }
.auth-title { margin: 0; font-size: 22px; font-weight: 700; line-height: 1.35; }
.auth-subtitle, .auth-hint { color: var(--muted); font-size: 13px; }
.auth-label { font-size: 13px; font-weight: 600; }
.login-input { width: 100%; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px; }
.login-input:focus { border-color: var(--accent); }
.auth-error { color: var(--danger); font-size: 13px; }
.logout-btn { margin-left: auto; background: none; border: none; color: var(--accent); cursor: pointer; font-size: 12px; }

.bottom-navigation { display: none; }
.standalone-parent { margin-bottom: 12px; }
.toast { display: grid; grid-template-columns: minmax(0, 1fr) auto; align-items: center; gap: 8px; }
.toast-link { min-height: 44px; }
.toast-dismiss { display: grid; place-items: center; width: 44px; height: 44px; background: transparent; border: 0; border-radius: 8px; cursor: pointer; }
.toast-dismiss:hover { background: var(--panel-alt); }

@media (max-width: 1050px) {
  .layout { --sidebar-width: calc(68px + env(safe-area-inset-left)); }
  .sidebar {
    gap: 12px; padding: max(10px, env(safe-area-inset-top)) 4px max(8px, env(safe-area-inset-bottom)) calc(4px + env(safe-area-inset-left));
    scrollbar-width: thin;
  }
  .brand { justify-content: center; }
  .brand-name, .nav-group-label, .nav-label, .status-prefix { display: none; }
  .nav { gap: 8px; }
  .nav-group-links { gap: 2px; padding: 0; }
  .nav-group + .nav-group { border-top: 1px solid var(--border); padding-top: 8px; }
  .nav a { flex-direction: column; justify-content: center; min-height: 47px; gap: 2px; padding: 4px 0; }
  .nav a:focus-visible { outline-offset: -2px; }
  .nav-label-compact { display: block; font-size: 12px; line-height: 1.3; }
  .sse-pill { flex-direction: column; gap: 3px; padding: 8px 0 0; text-align: center; }
  .logout-btn { width: 100%; min-height: 44px; margin: 0; }
}
@media (max-width: 760px), (orientation: landscape) and (max-height: 500px) and (pointer: coarse) {
  .layout { --bottom-navigation-height: calc(60px + env(safe-area-inset-bottom)); }
  .sidebar { display: none; }
  .content {
    padding: max(16px, env(safe-area-inset-top)) max(10px, env(safe-area-inset-right))
      calc(var(--bottom-navigation-height) + 16px) max(10px, env(safe-area-inset-left));
  }
  .bottom-navigation {
    position: fixed; inset: auto 0 0; z-index: 85;
    display: grid; grid-template-columns: repeat(4, minmax(0, 1fr));
    min-height: var(--bottom-navigation-height); background: var(--panel);
    padding: 4px max(4px, env(safe-area-inset-right)) env(safe-area-inset-bottom) max(4px, env(safe-area-inset-left));
    border-top: 1px solid var(--border);
  }
  .bottom-navigation a {
    display: grid; justify-items: center; align-content: center; gap: 2px; min-height: 44px;
    color: var(--muted); font-size: 13px; border-radius: 8px;
  }
  .bottom-navigation a.section-active { color: var(--accent); background: var(--selected); font-weight: 650; }
  .bottom-navigation a:focus-visible { outline-offset: -3px; }
  .toast-stack { right: max(8px, env(safe-area-inset-right)); bottom: calc(var(--bottom-navigation-height) + 8px); width: min(340px, calc(100% - 16px)); }
}
</style>
