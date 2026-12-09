import { readonly, ref } from 'vue'

export type Theme = 'system' | 'light' | 'dark'
const storageKey = 'ding-butler.appearance'
const preference = ref<Theme>('system')
const appearance = ref<'light' | 'dark'>('light')
export const themePreference = readonly(preference)
export const effectiveTheme = readonly(appearance)
let system: MediaQueryList | undefined

function applyTheme() {
  appearance.value = preference.value === 'system' ? (system?.matches ? 'dark' : 'light') : preference.value
  document.documentElement.dataset.theme = appearance.value
  document.querySelector('meta[name="theme-color"]')?.setAttribute('content', appearance.value === 'dark' ? '#151C19' : '#F5F3EC')
}

export function setTheme(theme: Theme) {
  preference.value = theme
  try { window.localStorage.setItem(storageKey, theme) } catch { /* Session-only when storage is unavailable. */ }
  applyTheme()
}

export function startTheme() {
  try {
    const saved = window.localStorage.getItem(storageKey)
    if (saved === 'dark' || saved === 'light' || saved === 'system') preference.value = saved
  } catch { /* System theme remains the default. */ }
  system = window.matchMedia('(prefers-color-scheme: dark)')
  system.addEventListener('change', applyTheme)
  applyTheme()
  return () => system?.removeEventListener('change', applyTheme)
}
