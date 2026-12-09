import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import vm from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import { transformSync } from 'esbuild'
import * as vue from 'vue'
import { renderToString } from '@vue/server-renderer'
import { requireViewModule } from './source-loader.mjs'

const require = createRequire(import.meta.url)

test('cleanup center shows database effects and keeps history deletion and media confirmation separate', async () => {
  const source = readFileSync(new URL('../src/views/CleanupView.vue', import.meta.url), 'utf8')
  const compiled = compileScript(parse(source).descriptor, { id: 'cleanup-center', inlineTemplate: true }).content
  const module = { exports: {} }
  vm.runInNewContext(transformSync(compiled, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports,
    require(id) {
      if (id === 'vue') return vue
      if (id.endsWith('DataRetentionPanel.vue')) return vue.defineComponent({ setup: () => () => vue.h('section', '统一数据清理') })
      if (id.endsWith('RecordingManagementPanel.vue')) return vue.defineComponent({ setup: () => () => vue.h('div', { id: 'recording-management' }, '后台录像任务') })
      return requireViewModule(id)
    },
  })
  const app = vue.createSSRApp(module.exports.default)
  app.component('RouterLink', vue.defineComponent({ props: ['to'], setup: (props, { slots }) => () => vue.h('a', { href: props.to }, slots.default?.()) }))
  const html = await renderToString(app)
  assert.match(html, /统一数据清理/)
  assert.match(html, /关闭或刷新页面后仍会继续/)
  assert.match(html, /同步移除对应录像索引、归档记录与临时回放引用/)
  assert.match(html, /待发送或失败通知、待生成片段会保留/)
  assert.match(html, /href="\/database"/)
  assert.match(html, /href="\/storage"/)
  assert.match(html, /重新预览已经解除引用/)
  assert.match(html, /分类入口的数据库、通用媒体和 Redis 清理/)
  assert.doesNotMatch(source, /api\.|clearEvents|confirm: true/)
})

test('management directories keep named landing pages and existing detail paths', () => {
  const source = readFileSync(new URL('../src/router/index.ts', import.meta.url), 'utf8')
  const module = { exports: {} }
  vm.runInNewContext(transformSync(source, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports,
    require(id) {
      if (id === 'vue-router') return { createRouter: value => value, createWebHistory: () => ({}) }
      if (id === './navigation') return requireViewModule('../router/navigation')
      if (id.endsWith('.vue')) return {}
      return requireViewModule(id)
    },
  })
  const routes = module.exports.default
  for (const [path, defaultTarget, paths] of [
    ['/data', 'cleanup', ['/cleanup', '/database', '/storage', '/redis']],
    ['/intelligence', 'alert-rules', ['/alert-rules', '/alerts', '/calibration', '/models']],
    ['/settings', 'settings', ['', 'analysis-service', 'stream-relay', 'media-processing']],
  ]) {
    const group = routes.routes.find(item => item.path === path)
    assert.equal(group.redirect, undefined)
    assert.equal(group.name || group.children[0].name, group.props.directoryName)
    assert.equal(group.props.defaultEntry.name, defaultTarget)
    assert.deepEqual(Array.from(group.children, item => item.path), paths)
  }
})

test('unified cleanup renders separate automatic policy and manual preview controls', async () => {
  const source = readFileSync(new URL('../src/components/DataRetentionPanel.vue', import.meta.url), 'utf8')
  const compiled = compileScript(parse(source).descriptor, { id: 'data-retention-panel', inlineTemplate: true }).content
  const module = { exports: {} }
  vm.runInNewContext(transformSync(compiled, { loader: 'ts', format: 'cjs' }).code, {
    module, exports: module.exports,
    require(id) {
      if (id === 'vue') return vue
      if (id.endsWith('/api/client')) return { api: {} }
      return requireViewModule(id)
    },
  })
  const html = await renderToString(vue.createSSRApp(module.exports.default))
  assert.match(html, /每 5 分钟执行/)
  assert.match(html, /id="scheduled-retention-hours"[^>]+value="3"/)
  assert.match(html, /保存自动清理设置/)
  assert.match(html, /预览清理/)
})
