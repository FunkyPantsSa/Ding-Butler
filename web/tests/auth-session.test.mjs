import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { createSourceLoader, loadTypeScript, requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)
const deferred = () => { let resolve; const promise = new Promise(yes => { resolve = yes }); return { promise, resolve } }
const response = (status, body) => ({ ok: status >= 200 && status < 300, status, json: async () => body, text: async () => JSON.stringify(body) })
const timing = (expires_at = Date.now() + 60_000, session_timeout_minutes = 30) => ({ expires_at, session_timeout_minutes })
const signedIn = () => ({ ...timing(), authenticated: true, username: 'admin', auth_optional: false, must_change_password: false })
const flush = async () => { for (let i = 0; i < 12; i++) await Promise.resolve() }

function eventSurface() {
  const handlers = new Map()
  return {
    addEventListener(type, handler) { if (!handlers.has(type)) handlers.set(type, new Set()); handlers.get(type).add(handler) },
    removeEventListener(type, handler) { handlers.get(type)?.delete(handler) },
    emit(type, value = {}) { handlers.get(type)?.forEach(handler => handler(value)) },
  }
}

function fakeClock(start = 1000) {
  let now = start, nextTimer = 0
  const timers = new Map(), window = eventSurface(), document = { ...eventSurface(), visibilityState: 'visible' }
  const env = {
    now: () => now, window, document,
    setTimer(callback, delay) { const id = ++nextTimer; timers.set(id, { callback, at: now + delay }); return id },
    clearTimer(id) { timers.delete(id) },
  }
  return { env, timers, window, document, advance(ms, runTimers = true) {
    now += ms
    if (runTimers) for (const [id, timer] of [...timers]) if (timer.at <= now) { timers.delete(id); timer.callback() }
  } }
}

function clientHarness(fetch, additionalGlobals = {}) {
  const clock = fakeClock()
  const loader = createSourceLoader({ fetch, setTimeout: clock.env.setTimer, clearTimeout: clock.env.clearTimer, ...additionalGlobals })
  return { ...loader, client: loader.load('src/api/client.ts'), session: loader.load('src/auth/session.ts').authSession, clock }
}

function mountVue(file, overrides) {
  const hooks = { mounted: [], unmounted: [] }, module = { exports: {} }
  const source = compileScript(parse(readFileSync(new URL(`../src/${file}`, import.meta.url), 'utf8')).descriptor, { id: 'auth-test' }).content
  vm.runInNewContext(transformSync(source, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports, console, TextEncoder, setTimeout, clearTimeout,
    require(id) {
      if (Object.hasOwn(overrides, id)) return overrides[id]
      if (id === 'vue') return { ...vue, onMounted(fn) { hooks.mounted.push(fn) }, onUnmounted(fn) { hooks.unmounted.push(fn) } }
      if (id.endsWith('.vue')) return {}
      return requireViewModule(id)
    },
  })
  return { state: module.exports.default.setup({}, { expose() {}, emit() {} }), hooks, dispose: () => hooks.unmounted.forEach(fn => fn()) }
}

test('absolute session expiry is not renewed by checks and expires immediately on background restoration', () => {
  const { createAuthSession } = loadTypeScript('src/auth/session.ts')
  const clock = fakeClock(), session = createAuthSession(clock.env), reasons = []
  session.onInvalidated(reason => reasons.push(reason)); session.start()
  session.accept(timing(61_000))
  clock.advance(30_000); session.checkExpiry()
  assert.equal(session.expiresAt, 61_000)
  clock.document.visibilityState = 'hidden'
  clock.advance(31_000, false)
  clock.document.emit('visibilitychange')
  assert.equal(session.authenticated, true)
  clock.document.visibilityState = 'visible'; clock.document.emit('visibilitychange')
  assert.equal(session.authenticated, false)
  assert.deepEqual(reasons, ['expired'])
  assert.equal(clock.timers.size, 0)
  session.stop()
})

test('timer expiry clears authentication once and renewed timing replaces the old deadline', () => {
  const { createAuthSession } = loadTypeScript('src/auth/session.ts')
  const clock = fakeClock(), session = createAuthSession(clock.env), reasons = []
  session.onInvalidated(reason => reasons.push(reason))
  session.accept(timing(61_000)); clock.advance(30_000)
  session.accept(timing(121_000, 2))
  clock.advance(30_000); assert.equal(session.authenticated, true)
  clock.advance(60_000); assert.equal(session.authenticated, false)
  session.checkExpiry(); assert.deepEqual(reasons, ['expired'])
})

test('tabs share logout and updated expiry without storing a token; optional auth ignores tab logout', () => {
  const { createAuthSession } = loadTypeScript('src/auth/session.ts')
  const left = fakeClock(), right = fakeClock(), messages = []
  left.env.storage = { setItem(key, newValue) { messages.push(JSON.parse(newValue)); right.window.emit('storage', { key, newValue }) } }
  const a = createAuthSession(left.env), b = createAuthSession(right.env), reasons = []
  a.start(); b.start(); b.onInvalidated(reason => reasons.push(reason))
  a.accept(timing(61_000)); b.accept(timing(61_000))
  a.accept(timing(121_000, 2), false, true)
  assert.equal(b.expiresAt, 121_000)
  a.invalidate('logout')
  assert.equal(b.authenticated, false); assert.deepEqual(reasons, ['remote-logout'])
  assert.equal(messages.some(message => 'token' in message || 'cookie' in message), false)
  b.accept(timing(0), true)
  a.accept(timing(61_000)); a.invalidate('logout')
  assert.equal(b.optional, true)
  a.stop(); b.stop()
})

test('business 401 invalidates once, login 401 and permission 403 keep an existing session', async () => {
  let status = 401
  const { client, session } = clientHarness(async () => response(status, { error: 'rejected' }))
  session.accept(timing()); const reasons = []; session.onInvalidated(reason => reasons.push(reason))
  await assert.rejects(client.api.login('admin', 'wrong'), /rejected/)
  assert.equal(session.authenticated, true)
  status = 403; await assert.rejects(client.api.getStreams(), /rejected/)
  assert.equal(session.authenticated, true)
  status = 401
  await assert.rejects(client.api.getStreams(), /rejected/)
  await assert.rejects(client.api.getEvents(), /rejected/)
  assert.deepEqual(reasons, ['unauthorized'])
})

test('old responses cannot sign out a newer session or return private data after logout', async () => {
  const pending = deferred()
  const { client, session } = clientHarness(() => pending.promise)
  session.accept(timing(Date.now() + 60_000))
  const old = client.api.getStreams()
  session.accept(timing(Date.now() + 120_000))
  pending.resolve(response(401, { error: 'old request' }))
  await assert.rejects(old, /old request/)
  assert.equal(session.authenticated, true)
  const success = deferred()
  const next = clientHarness(() => success.promise)
  next.session.accept(timing())
  const request = next.client.api.getEvents(); next.session.invalidate('logout')
  success.resolve(response(200, { events: [{ id: 'private' }] }))
  await assert.rejects(request, /登录状态已改变/)
})

test('cookie renewal preserves a successful in-flight mutation while an explicit new login discards old replies', async () => {
  const pending = deferred(), window = eventSurface(), h = clientHarness(() => pending.promise, { window })
  h.session.start()
  h.session.accept(timing(Date.now() + 60_000))
  const generation = h.session.generation, revision = h.session.revision
  const update = h.client.api.updateStream('cam1', { name: 'updated' })
  window.emit('storage', { key: 'ding-butler:auth-state', newValue: JSON.stringify({ type: 'session', ...timing(Date.now() + 120_000) }) })
  assert.equal(h.session.generation, generation)
  assert.notEqual(h.session.revision, revision)
  const rotatedRevision = h.session.revision
  window.emit('storage', { key: 'ding-butler:auth-state', newValue: JSON.stringify({ type: 'session', ...timing(h.session.expiresAt) }) })
  assert.notEqual(h.session.revision, rotatedRevision, 'a new cookie can have the same expiry millisecond')
  pending.resolve(response(200, { id: 'cam1', name: 'updated' }))
  assert.equal((await update).name, 'updated')
  assert.equal(h.session.authenticated, true)

  const oldReply = deferred(), fresh = clientHarness(() => oldReply.promise)
  fresh.session.accept(timing())
  const request = fresh.client.api.getEvents()
  fresh.session.accept(timing(), false, true, { newLogin: true })
  oldReply.resolve(response(200, { events: [{ id: 'old-session' }] }))
  await assert.rejects(request, /登录状态已改变/)
  h.session.stop(); fresh.session.stop()
})

test('an auth-me probe from a rotated cookie rechecks instead of rolling back expiry or ending the new session', async () => {
  const pending = deferred(); let calls = 0
  const renewed = signedIn(); renewed.expires_at += 60_000
  const h = clientHarness(() => ++calls === 1 ? pending.promise : Promise.resolve(response(200, renewed)))
  h.session.accept(timing(renewed.expires_at - 60_000))
  const probe = h.client.api.authMe()
  h.session.accept(renewed)
  pending.resolve(response(200, { authenticated: false, auth_optional: false, expires_at: 0, session_timeout_minutes: 30 }))
  assert.equal((await probe).authenticated, true)
  assert.equal(calls, 2)
  assert.equal(h.session.expiresAt, renewed.expires_at)
  assert.equal(h.session.authenticated, true)
  h.session.stop()
})

test('login, password and security saves use cookies and update expiry; polling does not', async () => {
  let expires = Date.now() + 60_000
  const calls = []
  const { client, session } = clientHarness(async (url, init) => {
    calls.push({ url, init })
    return response(200, url.endsWith('/streams') ? { streams: [] } : { ...timing(expires), ok: true, username: 'admin' })
  })
  await client.api.login('admin', 'correct'); assert.equal(session.expiresAt, expires)
  expires += 60_000; await client.api.getStreams(); assert.notEqual(session.expiresAt, expires)
  await client.api.changePassword('old', 'new'); assert.equal(session.expiresAt, expires)
  expires += 60_000; await client.api.putSecuritySettings(30); assert.equal(session.expiresAt, expires)
  assert.equal(calls.every(call => call.init.credentials === 'include'), true)
  assert.deepEqual(JSON.parse(calls.at(-1).init.body), { session_timeout_minutes: 30 })
  session.stop()
})

test('SSE failure rechecks the session, deduplicates probes and preserves reconnects for network errors', async () => {
  const connections = [], probe = deferred(); let requests = 0
  class FakeEventSource {
    constructor(url, options) { this.url = url; this.options = options; this.closed = false; connections.push(this) }
    addEventListener() {}
    close() { this.closed = true }
  }
  const { client, session } = clientHarness(() => { requests++; return probe.promise }, { EventSource: FakeEventSource })
  session.accept(timing())
  let close
  session.onInvalidated(() => close())
  close = client.subscribeEvents(() => {})
  const es = connections[0]
  assert.equal(es.options.withCredentials, true)
  es.onerror(); es.onerror(); assert.equal(requests, 1)
  probe.resolve(response(200, { authenticated: false, auth_optional: false })); await flush()
  assert.equal(session.authenticated, false); assert.equal(es.closed, true)
  const offline = clientHarness(async () => { throw new Error('offline') }, { EventSource: FakeEventSource })
  offline.session.accept(timing()); const stop = offline.client.subscribeEvents(() => {})
  connections.at(-1).onerror(); await flush()
  assert.equal(offline.session.authenticated, true); assert.equal(connections.at(-1).closed, false)
  stop(); offline.session.stop()
})

test('root clears private state and ignores pending initialization when the session becomes invalid', async () => {
  const pending = deferred(), h = clientHarness(async () => response(200, signedIn()))
  let clearCount = 0, starts = 0
  const store = { setViewer() {}, loadStreams: () => pending.promise, loadEvents: async () => {}, startSSE() { starts++ }, clearSession() { clearCount++ } }
  const page = mountVue('App.vue', {
    './api/client': { api: h.client.api }, './auth/session': { authSession: h.session },
    './stores/butler': { useButlerStore: () => store }, 'vue-router': { useRoute: () => ({ fullPath: '/' }) },
  })
  const init = page.state.initAuth(); await flush()
  assert.equal(page.state.authedUser.value, 'admin')
  h.session.invalidate('unauthorized')
  assert.equal(page.state.authedUser.value, '')
  assert.equal(page.state.needAuth.value, true)
  assert.match(page.state.loginErr.value, /重新登录/)
  assert.equal(clearCount, 1)
  pending.resolve(); await init
  assert.equal(starts, 0)
  page.dispose()
})

test('session startup loads cameras without fetching event history and still subscribes when cameras fail', async () => {
  for (const failStreams of [false, true]) {
    const h = clientHarness(async () => response(200, signedIn()))
    let streamLoads = 0, historyLoads = 0, starts = 0
    const store = {
      setViewer() {},
      async loadStreams() { streamLoads++; if (failStreams) throw new Error('camera list unavailable') },
      async loadEvents() { historyLoads++ },
      startSSE() { starts++ }, clearSession() {},
    }
    const page = mountVue('App.vue', {
      './api/client': { api: h.client.api }, './auth/session': { authSession: h.session },
      './stores/butler': { useButlerStore: () => store }, 'vue-router': { useRoute: () => ({ fullPath: '/' }) },
    })
    await page.state.initAuth()
    assert.equal(streamLoads, 1)
    assert.equal(historyLoads, 0, 'history is fetched only by the page that displays it')
    assert.equal(starts, 1, 'live notifications remain available without a history request')
    assert.equal(page.state.authReady.value, true)
    page.dispose()
  }
})

test('security settings validate integer limits, separate loading errors and prevent duplicate saves', async () => {
  const saving = deferred(), calls = []
  let failLoad = true
  const page = mountVue('views/SettingsView.vue', {
    '../api/client': { api: {
      getSecuritySettings: async () => { if (failLoad) throw new Error('security unavailable'); return { session_timeout_minutes: 30 } },
      putSecuritySettings: minutes => { calls.push(minutes); return saving.promise },
    } }, '../stores/butler': { useButlerStore: () => ({}) }, 'vue-router': { useRouter: () => ({}) },
  })
  const state = page.state
  await state.loadSecuritySettings()
  assert.match(state.securityLoadError.value, /security unavailable/)
  assert.equal(state.saveError.value, '')
  await state.saveSecuritySettings(); assert.equal(calls.length, 0)
  failLoad = false; await state.loadSecuritySettings()
  for (const value of [0, 1441, 1.5, '']) {
    state.sessionTimeoutMinutes.value = value; await state.saveSecuritySettings()
    assert.match(state.securitySaveError.value, /整数分钟/)
  }
  state.sessionTimeoutMinutes.value = 1440
  const request = state.saveSecuritySettings(); await state.saveSecuritySettings()
  assert.deepEqual(calls, [1440]); saving.resolve(timing(Date.now() + 60_000, 1440)); await request
  assert.equal(state.securitySaved.value, true); assert.equal(state.securitySaveError.value, '')
  page.dispose()
})

test('saving boxed QQ snapshots and waiting for images preserves separate analysis and retention settings', async () => {
  let stored = {
    channels: ['console', 'qq'], retain_days: 7, confidence_threshold: 0.5, analysis_fps: 5, webhook_url_configured: true,
    qq_bot: { app_id: '12345', target_type: 'group', target_openid: 'GROUP_OPENID', include_snapshot: true, app_secret_configured: true },
  }
  const requests = []
  const page = mountVue('views/SettingsView.vue', {
    '../api/client': { api: {
      getSettings: async () => ({ ...stored }),
      updateNotificationSettings: async body => {
        requests.push(body)
        stored = { ...stored, ...body, qq_bot: { ...stored.qq_bot, ...body.qq_bot } }
        return { ok: true, settings: stored }
      },
    } },
    '../stores/butler': { useButlerStore: () => ({ loadStatus: async () => {} }) },
    'vue-router': { useRouter: () => ({}) },
  })
  await page.state.load()
  assert.equal(page.state.webhookDrafts.value.webhook, '')
  stored.confidence_threshold = 0.8
  assert.equal(page.state.form.value.qq_bot.include_detection_boxes, false)
  assert.equal(page.state.form.value.qq_bot.wait_for_snapshot, false)
  page.state.form.value.qq_bot.include_detection_boxes = true
  page.state.form.value.qq_bot.wait_for_snapshot = true
  await page.state.save()
  assert.equal(Object.hasOwn(requests[0], 'confidence_threshold'), false)
  assert.equal(Object.hasOwn(requests[0], 'webhook_url'), false)
  assert.equal(Object.hasOwn(requests[0], 'channels'), false)
  assert.equal(stored.confidence_threshold, 0.8)
  assert.equal(stored.retain_days, 7)
  assert.equal(requests[0].qq_bot.include_detection_boxes, true)
  assert.equal(Object.hasOwn(requests[0].qq_bot, 'app_secret'), false)
  assert.equal(page.state.form.value.qq_bot.include_detection_boxes, true)
  assert.equal(requests[0].qq_bot.wait_for_snapshot, true)
  assert.equal(page.state.form.value.qq_bot.wait_for_snapshot, true)
  assert.equal(page.state.saved.value, true)
  page.state.form.value.qq_bot.include_snapshot = false
  page.state.clearQQSnapshotWait()
  assert.equal(page.state.form.value.qq_bot.wait_for_snapshot, false)
  page.dispose()
})
