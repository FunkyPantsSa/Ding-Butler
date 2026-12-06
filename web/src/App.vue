<template>
  <div v-if="!authReady || (needAuth && (!authedUser || mustChangePassword))" class="auth-screen">
    <div v-if="!authReady" class="card auth-card auth-loading" role="status">正在检查登录状态…</div>

    <form v-else-if="!authedUser" class="card auth-card" @submit.prevent="doLogin">
      <div class="auth-brand">
        <img class="auth-logo" src="/logo.svg" alt="" />
        <div>
          <div class="auth-title">登录 Ding-Butler</div>
          <div class="auth-subtitle">家庭看护管理控制台</div>
        </div>
      </div>
      <label class="auth-label" for="login-user">用户名</label>
      <input id="login-user" v-model="loginUser" class="login-input" autocomplete="username" placeholder="admin" required />
      <label class="auth-label" for="login-password">密码</label>
      <input id="login-password" v-model="loginPass" class="login-input" type="password" autocomplete="current-password" placeholder="请输入密码" required />
      <div class="auth-hint">首次登录：admin / 123456。登录后需要立即设置新密码。</div>
      <button class="btn btn-primary" type="submit" :disabled="authBusy">{{ authBusy ? '登录中…' : '登录' }}</button>
      <div v-if="loginErr" class="auth-error" role="alert">{{ loginErr }}</div>
    </form>

    <form v-else class="card auth-card" @submit.prevent="submitForcedPasswordChange">
      <div class="auth-brand">
        <img class="auth-logo" src="/logo.svg" alt="" />
        <div>
          <div class="auth-title">请先修改初始密码</div>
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
    <aside class="sidebar" @keydown.esc="navigationOpen = false">
      <div class="brand">
        <img class="logo" src="/logo.svg" alt="Ding-Butler logo" />
        <div>
          <div class="title">Ding-Butler</div>
          <div class="sub">家庭看护系统</div>
        </div>
      </div>
      <button
        type="button"
        class="btn nav-toggle"
        aria-controls="primary-navigation"
        :aria-expanded="navigationOpen"
        @click="navigationOpen = !navigationOpen"
      >{{ navigationOpen ? '收起菜单' : '☰ 菜单' }}</button>
      <nav id="primary-navigation" :class="['nav', { 'is-open': navigationOpen }]" aria-label="主导航" @click="navigationOpen = false">
        <RouterLink to="/">📺 实时看护</RouterLink>
        <RouterLink to="/cameras">📷 摄像头管理</RouterLink>
        <RouterLink to="/events">🚨 事件时间线</RouterLink>
        <RouterLink to="/playback">🎞️ 录像回放</RouterLink>
        <RouterLink to="/report">📊 看护日报</RouterLink>
        <RouterLink to="/intelligence">🧠 智能配置</RouterLink>
        <RouterLink to="/data">🗄️ 数据与存储</RouterLink>
        <RouterLink to="/settings">⚙️ 设置与状态</RouterLink>
      </nav>
      <div class="sse-pill">
        <span :class="['dot', store.sseConnected ? 'dot-on' : '']"></span>
        SSE {{ store.sseConnected ? '实时在线' : '重连中' }}
        <button v-if="needAuth && authedUser" class="logout-btn" :disabled="authBusy" @click="doLogout">退出</button>
      </div>
    </aside>
    <main class="content">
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
import { onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import { api } from './api/client'
import { authSession, type SessionEndReason } from './auth/session'
import { useButlerStore } from './stores/butler'

const store = useButlerStore()
const route = useRoute()
const navigationOpen = ref(false)
watch(() => route.fullPath, () => { navigationOpen.value = false })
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
  navigationOpen.value = false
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
.layout { display: flex; min-height: 100vh; min-height: 100dvh; }
.sidebar {
  position: sticky; top: 0; height: 100vh; height: 100dvh; overflow-y: auto;
  width: 248px; flex-shrink: 0; background: linear-gradient(180deg, #111c31 0%, #0f172a 60%); border-right: 1px solid var(--border);
  padding: 24px 16px; display: flex; flex-direction: column; gap: 24px;
}
.brand { display: flex; align-items: center; gap: 10px; padding: 4px 8px; }
.nav-toggle { display: none; }
.logo { width: 36px; height: 36px; flex: 0 0 36px; object-fit: contain; border-radius: 8px; }
.title { font-weight: 700; font-size: 17px; }
.sub { font-size: 11px; color: var(--muted); }
.nav { display: flex; flex-direction: column; gap: 5px; flex: 1; }
.nav a {
  display: flex; align-items: center; min-height: 46px;
  padding: 10px 13px; border: 1px solid transparent; border-radius: 10px; color: var(--muted); font-size: 14px;
  transition: background .16s ease, color .16s ease, border-color .16s ease;
}
.nav a.router-link-active, .nav a:hover {
  background: linear-gradient(100deg, rgba(56, 189, 248, .13), rgba(56, 189, 248, .04));
  border-color: rgba(56, 189, 248, .16); color: var(--text);
}
.sse-pill {
  font-size: 12px; color: var(--muted); display: flex; align-items: center; gap: 8px; padding: 9px 12px;
  border: 1px solid var(--border); border-radius: 10px; background: rgba(255,255,255,.025);
}
.dot { width: 8px; height: 8px; flex-shrink: 0; border-radius: 50%; background: #64748b; }
.dot-on { background: var(--ok); box-shadow: 0 0 8px var(--ok); }
.content { flex: 1; width: 100%; max-width: calc(var(--management-width) + 64px); min-width: 0; margin-inline: auto; padding: clamp(20px, 2.4vw, 40px); }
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
.auth-title { font-size: 22px; font-weight: 700; line-height: 1.35; }
.auth-subtitle, .auth-hint { color: var(--muted); font-size: 13px; }
.auth-label { font-size: 13px; font-weight: 600; }
.login-input { width: 100%; background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px; }
.login-input:focus { border-color: var(--accent); }
.auth-error { color: #fca5a5; font-size: 13px; }
.logout-btn { margin-left: auto; background: none; border: none; color: var(--accent); cursor: pointer; font-size: 12px; }

@media (max-width: 1100px) {
  .layout { flex-direction: column; }
  .sidebar {
    position: static; width: 100%; height: auto; overflow: visible;
    display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 12px;
    padding: 14px 20px; border-right: 0; border-bottom: 1px solid var(--border);
    padding-top: max(14px, env(safe-area-inset-top));
    padding-left: max(20px, env(safe-area-inset-left));
    padding-right: max(20px, env(safe-area-inset-right));
  }
  .brand { padding: 0; min-width: 0; }
  .sse-pill { grid-column: 2; grid-row: 1; align-self: center; }
  .nav { grid-column: 1 / -1; display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 6px; }
  .nav a { justify-content: center; padding: 10px 6px; }
  .content {
    padding: 20px;
    padding-left: max(20px, env(safe-area-inset-left));
    padding-right: max(20px, env(safe-area-inset-right));
    padding-bottom: max(20px, env(safe-area-inset-bottom));
  }
}

@media (max-width: 640px) {
  .sidebar {
    gap: 8px; padding: 12px 16px;
    padding-top: max(12px, env(safe-area-inset-top));
    padding-left: max(16px, env(safe-area-inset-left));
    padding-right: max(16px, env(safe-area-inset-right));
  }
  .nav-toggle { display: inline-flex; align-items: center; justify-content: center; }
  .sse-pill { grid-column: 1 / -1; grid-row: 2; border: 0; padding: 0; min-height: 24px; }
  .logout-btn { min-height: 32px; padding: 0 8px; }
  .nav { display: none; grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .nav.is-open { display: grid; }
  .nav a { justify-content: flex-start; font-size: 13px; padding: 10px 8px; }
  .content {
    padding: 16px 12px;
    padding-left: max(12px, env(safe-area-inset-left));
    padding-right: max(12px, env(safe-area-inset-right));
    padding-bottom: max(20px, env(safe-area-inset-bottom));
  }
  .toast-stack {
    right: max(12px, env(safe-area-inset-right)); left: max(12px, env(safe-area-inset-left));
    bottom: max(12px, env(safe-area-inset-bottom)); width: auto;
  }
}
</style>
