export interface SessionTiming {
  expires_at: number
  session_timeout_minutes: number
}

export type SessionEndReason = 'expired' | 'unauthorized' | 'logout' | 'remote-logout'

interface SessionEnvironment {
  now: () => number
  setTimer: (callback: () => void, delay: number) => unknown
  clearTimer: (timer: unknown) => void
  window?: Pick<Window, 'addEventListener' | 'removeEventListener'>
  document?: Pick<Document, 'addEventListener' | 'removeEventListener' | 'visibilityState'>
  storage?: Pick<Storage, 'setItem'>
}

// Only timing and logout notifications are shared between tabs. The HttpOnly
// session cookie remains entirely under browser/server control.
const STORAGE_KEY = 'ding-butler:auth-state'

function browserEnvironment(): SessionEnvironment {
  let storage: Storage | undefined
  try { storage = typeof window === 'undefined' ? undefined : window.localStorage } catch {}
  return {
    now: () => Date.now(),
    setTimer: (callback, delay) => setTimeout(callback, delay),
    clearTimer: timer => clearTimeout(timer as ReturnType<typeof setTimeout>),
    window: typeof window === 'undefined' ? undefined : window,
    document: typeof document === 'undefined' ? undefined : document,
    storage,
  }
}

export function createAuthSession(environment: Partial<SessionEnvironment> = {}) {
  const env = { ...browserEnvironment(), ...environment }
  const listeners = new Set<(reason: SessionEndReason) => void>()
  let expiresAt = 0
  let timeoutMinutes = 30
  let mode: 'unknown' | 'authenticated' | 'optional' | 'signed-out' = 'unknown'
  // Identity changes discard private replies; cookie rotation only makes an
  // older request's 401 irrelevant to the replacement session.
  let generation = 0
  let revision = 0
  let timer: unknown
  let started = false

  function clearTimer() {
    if (timer !== undefined) env.clearTimer(timer)
    timer = undefined
  }

  function broadcast(type: 'session' | 'logout') {
    try {
      env.storage?.setItem(STORAGE_KEY, JSON.stringify({
        type, expires_at: expiresAt, session_timeout_minutes: timeoutMinutes,
        sent_at: env.now(), nonce: Math.random(),
      }))
    } catch {
      // Private browsing or a disabled storage API must not break local logout.
    }
  }

  function invalidate(reason: SessionEndReason, notifyOtherTabs = true) {
    if (mode === 'signed-out') return
    clearTimer()
    mode = 'signed-out'
    expiresAt = 0
    generation++
    revision++
    if (notifyOtherTabs) broadcast('logout')
    listeners.forEach(listener => listener(reason))
  }

  function checkExpiry() {
    if (mode !== 'authenticated') return
    clearTimer()
    const remaining = expiresAt - env.now()
    if (remaining <= 0) invalidate('expired')
    else timer = env.setTimer(checkExpiry, Math.min(remaining, 2_147_483_647))
  }

  function accept(timing: SessionTiming, optional = false, notifyOtherTabs = false,
    options: { newLogin?: boolean; cookieRotated?: boolean } = {}) {
    if (!optional && (!Number.isFinite(timing.expires_at) || timing.expires_at <= env.now())) {
      invalidate('expired')
      return false
    }
    const nextExpiry = optional ? 0 : timing.expires_at
    const identityChanged = options.newLogin || mode !== (optional ? 'optional' : 'authenticated')
    if (identityChanged) generation++
    if (identityChanged || expiresAt !== nextExpiry || notifyOtherTabs || options.cookieRotated) revision++
    mode = optional ? 'optional' : 'authenticated'
    expiresAt = nextExpiry
    timeoutMinutes = timing.session_timeout_minutes
    clearTimer()
    checkExpiry()
    if (notifyOtherTabs && !optional) broadcast('session')
    return true
  }

  function onStorage(event: Event) {
    const change = event as StorageEvent
    if (change.key !== STORAGE_KEY || !change.newValue || mode === 'optional') return
    try {
      const message = JSON.parse(change.newValue)
      if (message.type === 'logout') invalidate('remote-logout', false)
      else if (message.type === 'session' && mode === 'authenticated'
        && Number.isInteger(message.session_timeout_minutes)
        && message.session_timeout_minutes >= 1 && message.session_timeout_minutes <= 1440) {
        accept(message, false, false, { cookieRotated: true })
      }
    } catch {}
  }

  function onVisible() {
    if (env.document?.visibilityState !== 'hidden') checkExpiry()
  }

  return {
    accept,
    invalidate,
    checkExpiry,
    get generation() { return generation },
    get revision() { return revision },
    get authenticated() { return mode === 'authenticated' },
    get optional() { return mode === 'optional' },
    get expiresAt() { return expiresAt },
    onInvalidated(listener: (reason: SessionEndReason) => void) {
      listeners.add(listener)
      return () => { listeners.delete(listener) }
    },
    start() {
      if (started) return
      started = true
      env.window?.addEventListener('storage', onStorage)
      env.window?.addEventListener('focus', onVisible)
      env.document?.addEventListener('visibilitychange', onVisible)
      checkExpiry()
    },
    stop() {
      started = false
      clearTimer()
      env.window?.removeEventListener('storage', onStorage)
      env.window?.removeEventListener('focus', onVisible)
      env.document?.removeEventListener('visibilitychange', onVisible)
    },
  }
}

export const authSession = createAuthSession()

export function handleUnauthorized(status: number, requestRevision: number, isLogin = false) {
  if (status === 401 && !isLogin && requestRevision === authSession.revision) {
    authSession.invalidate('unauthorized')
  }
}
