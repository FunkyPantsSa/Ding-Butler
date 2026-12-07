<template>
  <div v-if="!authReady || (needAuth && (!authedUser || mustChangePassword))" class="auth-screen">
    <div v-if="!authReady" class="card auth-card auth-loading" role="status">正在检查登录状态…</div>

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

  <div v-else class="layout" :class="{ 'sidebar-collapsed': sidebarCollapsed }">
    <a class="skip-link" href="#workspace">跳到页面内容</a>
    <aside class="sidebar">
      <div class="brand">
        <img class="logo" src="/logo.svg" alt="Ding-Butler logo" />
        <div class="brand-name">
          <div class="title">Ding-Butler</div>
          <div class="sub">家庭看护系统</div>
        </div>
      </div>
      <button type="button" class="sidebar-toggle" aria-controls="primary-navigation"
        :aria-expanded="!sidebarCollapsed" :aria-label="sidebarCollapsed ? '展开左侧菜单' : '收起左侧菜单'"
        @click="sidebarCollapsed = !sidebarCollapsed">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"
          stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <rect x="3" y="4" width="18" height="16" rx="2" />
          <path d="M9 4v16" />
          <path :d="sidebarCollapsed ? 'm13 9 3 3-3 3' : 'm16 9-3 3 3 3'" />
        </svg>
      </button>
      <nav id="primary-navigation" class="nav" aria-label="主导航">
        <div v-for="group in navigation" :key="group.id" class="nav-group">
          <div :id="group.id" class="nav-group-label">{{ group.label }}</div>
          <ul class="nav-group-links" :aria-labelledby="group.id">
            <li v-for="item in group.links" :key="item.to">
              <RouterLink :to="item.to" :aria-label="item.label"
                :class="{ 'section-active': route.matched.some(record => record.path === item.to) }">
                <svg class="nav-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6"
                  stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path :d="item.icon" />
                </svg>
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
      <RouterView />
    </main>
    <div class="toast-stack">
      <div v-for="t in store.toasts" :key="t.id" class="toast">
        <span :class="['badge', `badge-${t.severity}`]">{{ t.event_type }}</span>
        <div class="toast-msg">{{ t.summary }}</div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import { api } from './api/client'
import { authSession, type SessionEndReason } from './auth/session'
import { useButlerStore } from './stores/butler'

const store = useButlerStore()
const route = useRoute()
const sidebarCollapsed = ref(false)
const navigation = [
  { id: 'nav-care', label: '日常看护', links: [
    { to: '/', label: '实时看护', short: '看护', icon: 'M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6S2 12 2 12Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z' },
    { to: '/patrol', label: '智能巡视', short: '巡视', icon: 'M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5m5-3a3 3 0 1 0 6 0 3 3 0 1 0-6 0Z' },
    { to: '/events', label: '事件时间线', short: '事件', icon: 'M5 3v18 M9 6h10 M9 12h7 M9 18h10' },
    { to: '/playback', label: '录像回放', short: '回放', icon: 'M3 5h18v14H3Z M10 9l5 3-5 3Z' },
    { to: '/report', label: '看护日报', short: '日报', icon: 'M4 4v16h16 M8 16v-4 M13 16V8 M18 16V5' },
  ] },
  { id: 'nav-configuration', label: '设备与配置', links: [
    { to: '/cameras', label: '摄像头管理', short: '摄像头', icon: 'M3 7h12v10H3Z M15 10l6-3v10l-6-3' },
    { to: '/intelligence', label: '智能配置', short: '智能', icon: 'M12 2 4 6v6c0 4 3.5 7 8 10 4.5-3 8-6 8-10V6l-8-4Z M9 12l2 2 4-4' },
    { to: '/data', label: '数据与存储', short: '数据', icon: 'M20 6c0 1.7-3.6 3-8 3S4 7.7 4 6s3.6-3 8-3 8 1.3 8 3Z M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6 M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3' },
    { to: '/settings', label: '设置与状态', short: '设置', icon: 'M4 6h5m4 0h7M4 12h10m4 0h2M4 18h2m4 0h10M9 3v6m5 0v6m-8 0v6' },
  ] },
]
const needAuth = ref(false)
const authReady = ref(false)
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
  await Promise.allSettled([store.loadStreams()])
  if (attempt === authAttempt && (!needAuth.value || authedUser.value) && !mustChangePassword.value) store.startSSE()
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
  authSession.start()
  void initAuth()
})
onUnmounted(() => {
  unsubscribeAuth()
  authSession.stop()
  store.clearSession()
})
</script>

<style scoped>
.layout { --sidebar-width: 204px; display: flex; min-height: 100vh; min-height: 100dvh; }
.skip-link { position: fixed; top: 8px; left: 8px; transform: translateY(-160%); z-index: 110; padding: 8px 14px; border-radius: 6px; background: var(--text); color: var(--bg); }
.skip-link:focus { transform: none; }
.sidebar {
  position: sticky; top: 0; height: 100vh; height: 100dvh; overflow-y: auto; width: var(--sidebar-width); flex-shrink: 0;
  display: flex; flex-direction: column; gap: 28px; padding: 24px 14px 16px;
  background: #101927; border-right: 1px solid var(--border);
}
.brand { display: flex; align-items: center; gap: 10px; padding: 0 8px; }
.sidebar-toggle { display: none; }
.logo { width: 36px; height: 36px; object-fit: contain; }
.title { font-weight: 700; font-size: 17px; letter-spacing: -.025em; }
.sub { font-size: 12px; color: var(--muted); }
.nav { display: grid; gap: 24px; align-content: start; }
.nav-group-label {
  display: flex; align-items: center; gap: 10px; margin: 0 8px 7px;
  color: #91a6bf; font-size: 11px; font-weight: 650; letter-spacing: .08em;
}
.nav-group-label::after { content: ''; flex: 1; border-top: 1px solid var(--border); }
.nav-group-links { display: grid; gap: 3px; list-style: none; margin: 0; padding: 0 0 0 4px; }
.nav a { display: flex; align-items: center; gap: 10px; padding: 9px 12px; min-height: 40px; border-radius: 6px; color: #bdcadd; font-size: 14px; }
.nav-icon { width: 18px; height: 18px; flex: none; }
.nav-label-compact { display: none; }
.nav a:hover { background: var(--panel-alt); }
.nav a.router-link-exact-active, .nav a.section-active { background: #1c3349; color: #bceaff; box-shadow: inset 3px 0 #61c7ee; font-weight: 600; }
.sse-pill { margin-top: auto; padding: 12px 8px 0; border-top: 1px solid var(--border); color: var(--muted); display: flex; align-items: center; gap: 8px; font-size: 12px; }
.dot { width: 7px; height: 7px; flex-shrink: 0; border-radius: 50%; background: #8997aa; }
.dot-on { background: var(--ok); }
.content { flex: 1; width: 100%; max-width: calc(var(--management-width) + 64px); min-width: 0; margin-inline: auto; padding: clamp(18px, 2.1vw, 36px); }
.content:focus { outline: none; }
.toast-stack {
  position: fixed; right: max(20px, env(safe-area-inset-right)); bottom: max(20px, env(safe-area-inset-bottom)); display: flex; flex-direction: column; gap: 10px; z-index: 99;
  width: min(360px, calc(100% - 40px)); max-height: 50dvh; overflow-y: auto;
}
.toast {
  background: #1e293b; border: 1px solid var(--accent); border-radius: 10px;
  padding: 12px 16px; min-width: 0; overflow-wrap: anywhere; box-shadow: 0 10px 25px rgba(0,0,0,.45);
}
.toast-msg { margin-top: 6px; font-size: 13px; }
.auth-screen {
  min-height: 100vh; min-height: 100dvh; display: grid; place-items: center;
  padding: max(24px, env(safe-area-inset-top)) max(20px, env(safe-area-inset-right))
    max(24px, env(safe-area-inset-bottom)) max(20px, env(safe-area-inset-left));
  background: radial-gradient(ellipse at top, #172554 0%, var(--bg) 58%);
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
.auth-error { color: #fca5a5; font-size: 13px; }
.logout-btn { margin-left: auto; background: none; border: none; color: var(--accent); cursor: pointer; font-size: 12px; }

@media (max-width: 1000px) {
  .layout { --sidebar-width: calc(64px + env(safe-area-inset-left)); }
  .sidebar {
    gap: 12px; padding: max(10px, env(safe-area-inset-top)) 4px max(8px, env(safe-area-inset-bottom)) calc(4px + env(safe-area-inset-left));
    scrollbar-width: thin; overscroll-behavior-y: contain;
  }
  .sidebar-toggle {
    display: grid; place-items: center; align-self: center; flex: none; width: 44px; height: 44px;
    padding: 0; border: 1px solid var(--border); border-radius: 8px; color: var(--text);
    background: var(--panel); cursor: pointer; touch-action: manipulation;
  }
  .sidebar-toggle svg { width: 21px; height: 21px; }
  .sidebar-toggle:focus-visible { outline-offset: -2px; }
  .brand, .nav-group-label, .nav-label, .status-prefix { display: none; }
  .sidebar-collapsed { --sidebar-width: 0px; }
  .sidebar-collapsed .sidebar {
    position: fixed; inset: auto auto max(12px, env(safe-area-inset-bottom)) max(8px, env(safe-area-inset-left));
    z-index: 90; width: auto; height: auto; padding: 0; border: 0; background: transparent; overflow: visible;
  }
  .sidebar-collapsed :is(.nav, .sse-pill) { display: none; }
  .sidebar-collapsed .content { padding-left: max(8px, env(safe-area-inset-left)); padding-bottom: max(68px, calc(env(safe-area-inset-bottom) + 56px)); }
  .nav { gap: 8px; }
  .nav-group-links { gap: 2px; padding: 0; }
  .nav-group + .nav-group { border-top: 1px solid var(--border); padding-top: 8px; }
  .nav a { flex-direction: column; justify-content: center; min-height: 47px; gap: 2px; padding: 4px 0; }
  .nav a:focus-visible { outline-offset: -2px; }
  .nav-label-compact { display: block; font-size: 11px; line-height: 1.3; white-space: nowrap; }
  .sse-pill { flex-direction: column; gap: 3px; padding: 8px 0 0; text-align: center; font-size: 11px; }
  .logout-btn { width: 100%; min-height: 44px; margin: 0; padding-inline: 0; }
  .content { padding: max(14px, env(safe-area-inset-top)) max(12px, env(safe-area-inset-right)) max(20px, env(safe-area-inset-bottom)) 12px; }
}
@media (max-width: 640px) {
  .layout { --sidebar-width: calc(55px + env(safe-area-inset-left)); }
  .content { padding-inline: 8px max(8px, env(safe-area-inset-right)); }
  .toast-stack { right: max(8px, env(safe-area-inset-right)); left: calc(var(--sidebar-width) + 8px); width: auto; }
  .sidebar-collapsed .toast-stack { left: max(60px, calc(env(safe-area-inset-left) + 52px)); }
}
</style>
