import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const source = readFileSync(new URL('../src/views/AlertsView.vue', import.meta.url), 'utf8')
const compile = inlineTemplate => transformSync(compileScript(parse(source).descriptor, { id: 'builtin-alerts-test', inlineTemplate }).content, { loader: 'ts', format: 'cjs' }).code
const code = compile(false)
const plain = value => JSON.parse(JSON.stringify(value))
function mount(overrides = {}) {
  const mounted = [], calls = []
  const api = {
    getAlertSettings: async () => ({ rules: { fire: { enabled: false, severity: 'high', cooldown_seconds: 45, window_seconds: 8, min_hits: 3 } } }),
    putAlertSettings: async body => { calls.push(plain(body)); return { ok: true } },
    ...overrides,
  }
  const module = { exports: {} }
  vm.runInNewContext(code, { module, exports: module.exports, console, structuredClone, require(id) {
    if (id === 'vue') return { ...vue, onMounted: fn => mounted.push(fn) }
    if (id === '../api/client') return { api }
    if (id === 'vue-router') return { RouterLink: {} }
    return require(id)
  } })
  const state = module.exports.default.setup({}, { expose() {} })
  return { state, calls, load: () => mounted[0]() }
}

test('loaded settings retain defaults, saved values and an unchanged baseline', async () => {
  const page = mount(); await page.load()
  assert.equal(page.state.visibleRules.value.length, 18)
  assert.equal(page.state.enabledCount.value, 17)
  assert.equal(page.state.rules.fire.cooldown_seconds, 45)
  assert.equal(page.state.rules.illness.min_signals, 2)
  assert.deepEqual(plain(page.state.changedRuleKeys.value), [])
  assert.equal(page.state.triggerSummary(page.state.ruleDefinitions.find(rule => rule.key === 'fire')), '8 秒内累计 3 次')
  assert.equal(page.state.triggerSummary(page.state.ruleDefinitions.find(rule => rule.key === 'zone_dwell')), '20 分钟内累计 60 次 · 卫生间')
  assert.equal(page.state.formatDuration(5400), '90 分钟')
})

test('category, condition search and status filters combine without exposing hidden bulk selections', async () => {
  const page = mount(); await page.load()
  page.state.activeCategory.value = 'environment'
  page.state.toggleSelectAll({ target: { checked: true } })
  assert.equal(page.state.selectedRuleKeys.value.length, 6)
  assert.equal(page.state.allRulesSelected.value, true)
  page.state.searchQuery.value = '窗口'
  assert.equal(page.state.selectedRuleKeys.value.length, 0)
  assert.deepEqual(plain(page.state.visibleRules.value.map(rule => rule.key)), ['fire', 'smoke'])
  page.state.statusFilter.value = 'disabled'
  assert.deepEqual(plain(page.state.visibleRules.value.map(rule => rule.key)), ['fire'])
  page.state.toggleSelectAll({ target: { checked: true } })
  page.state.setSelectedEnabled(true)
  assert.equal(page.state.rules.fire.enabled, true)
  assert.equal(page.state.visibleRules.value.length, 0)
  assert.equal(page.state.selectedRuleKeys.value.length, 0)
  assert.equal(page.state.rules.smoke.enabled, true)
  assert.deepEqual(plain(page.state.changedRuleKeys.value), ['fire'])
})

test('overview shortcuts reset other filters and high severity excludes disabled rules', async () => {
  const page = mount(); await page.load()
  page.state.searchQuery.value = '宠物'; page.state.activeCategory.value = 'pet'
  page.state.toggleStatusFilter('high')
  assert.equal(page.state.searchQuery.value, '')
  assert.equal(page.state.activeCategory.value, 'all')
  assert.equal(page.state.visibleRules.value.some(rule => rule.key === 'fire'), false)
  assert.equal(page.state.visibleRules.value.every(rule => page.state.rules[rule.key].enabled && page.state.rules[rule.key].severity === 'high'), true)
  page.state.toggleStatusFilter('high')
  assert.equal(page.state.statusFilter.value, 'all')
})

test('reverting a value or discarding edits clears pending changes without writing settings', async () => {
  const page = mount(); await page.load()
  page.state.rules.fall.cooldown_seconds = 120
  assert.deepEqual(plain(page.state.changedRuleKeys.value), ['fall'])
  page.state.rules.fall.cooldown_seconds = 60
  assert.equal(page.state.changedRuleKeys.value.length, 0)
  page.state.rules.fire.enabled = true; page.state.rules.illness.min_signals = 4
  page.state.statusFilter.value = 'modified'
  assert.equal(page.state.visibleRules.value.length, 2)
  page.state.discardChanges()
  assert.equal(page.state.rules.fire.enabled, false)
  assert.equal(page.state.rules.illness.min_signals, 2)
  assert.equal(page.state.changedRuleKeys.value.length, 0)
  assert.equal(page.state.visibleRules.value.length, 0)
  assert.equal(page.calls.length, 0)
})

test('saving submits every setting once and advances the baseline only on success', async () => {
  let finish
  const page = mount({ putAlertSettings: body => { page.calls.push(plain(body)); return new Promise(resolve => { finish = resolve }) } }); await page.load()
  page.state.rules.fire.enabled = true
  const pending = page.state.save()
  assert.equal(page.state.saving.value, true)
  await page.state.save()
  assert.equal(page.calls.length, 1)
  assert.equal(Object.keys(page.calls[0].rules).length, 18)
  assert.equal(page.calls[0].rules.fire.window_seconds, 8)
  assert.equal(page.state.changedRuleKeys.value.length, 1)
  finish({ ok: true }); await pending
  assert.equal(page.state.changedRuleKeys.value.length, 0)
  assert.equal(page.state.saved.value, true)
  page.state.rules.fire.cooldown_seconds = 46
  assert.equal(page.state.saved.value, false)
})

test('failed saves preserve edits and validation reveals the invalid rule across filters', async () => {
  const page = mount({ putAlertSettings: async () => { throw new Error('连接中断') } }); await page.load()
  page.state.rules.illness.min_signals = 2.5
  page.state.searchQuery.value = '宠物'; page.state.activeCategory.value = 'pet'
  await page.state.save()
  assert.match(page.state.saveError.value, /异常信号数量.*整数/)
  assert.equal(page.state.expandedRuleKey.value, 'illness')
  assert.equal(page.state.hasFilters.value, false)
  assert.equal(page.state.saving.value, false)
  page.state.rules.illness.min_signals = 3
  assert.equal(page.state.saveError.value, '')
  await page.state.save()
  assert.equal(page.state.saveError.value, '连接中断')
  assert.equal(page.state.changedRuleKeys.value.length, 1)
  assert.equal(page.state.saved.value, false)
})

test('a failed settings load never permits saving default placeholders', async () => {
  const page = mount({ getAlertSettings: async () => { throw new Error('读取失败') } }); await page.load()
  assert.equal(page.state.loadError.value, '读取失败')
  assert.equal(page.state.loading.value, false)
  page.state.rules.fall.enabled = false
  await page.state.save()
  assert.equal(page.calls.length, 0)
})

test('rendered overview has all rules, accessible switches and collapsed parameter fields', async () => {
  const module = { exports: {} }
  vm.runInNewContext(compile(true), { module, exports: module.exports, console, structuredClone, require(id) {
    if (id === 'vue') return { ...vue, onMounted: fn => vue.onServerPrefetch(fn) }
    if (id === '../api/client') return { api: { getAlertSettings: async () => ({ rules: {} }) } }
    if (id === 'vue-router') return { RouterLink: { props: ['to'], setup(props, { slots }) { return () => vue.h('a', { href: props.to }, slots.default?.()) } } }
    return require(id)
  } })
  const { renderToString } = require('@vue/server-renderer')
  const html = await renderToString(vue.createSSRApp(module.exports.default))
  assert.equal((html.match(/role="switch"/g) || []).length, 18)
  assert.equal((html.match(/aria-expanded="false"/g) || []).length, 18)
  assert.doesNotMatch(html, /type="number"/)
  assert.match(html, /高等级已启用/)
  assert.match(html, /20 分钟内累计 60 次 · 卫生间/)
  assert.match(html, /href="\/calibration"/)
  assert.match(html, /href="\/settings\/analysis-service"/)
  assert.doesNotMatch(html, /class="save-bar"/)
  assert.doesNotMatch(html, /\[object Object\]/)
})
