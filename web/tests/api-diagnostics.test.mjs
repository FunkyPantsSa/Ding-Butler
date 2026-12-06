import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTypeScript } from './source-loader.mjs'

function harness(fetch) {
  const logs = []
  const client = loadTypeScript('src/api/client.ts', {
    fetch,
    console: { warn: (...args) => logs.push(args) },
  })
  return { client, logs }
}

test('failed API calls expose the server request ID without logging private data', async () => {
  const { client, logs } = harness(async () => new Response(JSON.stringify({ error: 'private-response', code: 'unavailable' }), {
    status: 502, headers: { 'X-Request-ID': 'server-request-id' },
  }))
  await assert.rejects(client.requestJSON('/streams/camera-secret/analysis?token=test-query-secret', {
    method: 'POST', body: JSON.stringify({ password: 'test-body-secret' }),
  }), error => error.requestId === 'server-request-id' && error.status === 502 && error.code === 'unavailable')
  assert.equal(logs.length, 1)
  assert.equal(logs[0][1].request_id, 'server-request-id')
  assert.equal(logs[0][1].route, '/streams/:id/analysis')
  assert.equal(logs[0][1].status, 502)
  assert.equal(typeof logs[0][1].elapsed_ms, 'number')
  const text = JSON.stringify(logs)
  for (const secret of ['camera-secret', 'test-query-secret', 'test-body-secret', 'private-response']) assert.equal(text.includes(secret), false)
  await assert.rejects(client.requestJSON('/streams/camera-secret/presets/123/goto'))
  assert.equal(logs[1][1].route, '/streams/:id/presets/:id/goto')
  await assert.rejects(client.requestJSON('/unknown-secret/path-secret?token=test-query-secret'))
  assert.equal(logs[2][1].route, '/:id/:id')
})

test('network and malformed responses get safe diagnostics while aborted polling stays quiet', async () => {
  const network = harness(async () => { throw new Error('private-url-and-token') })
  await assert.rejects(network.client.api.getStreams())
  assert.equal(network.logs[0][1].reason, 'network_error')
  assert.equal(JSON.stringify(network.logs).includes('private-url-and-token'), false)

  const malformed = harness(async () => new Response('private-invalid-json', { headers: { 'X-Request-ID': 'bad-json-id' } }))
  await assert.rejects(malformed.client.api.getStreams())
  assert.equal(malformed.logs[0][1].reason, 'invalid_json')
  assert.equal(malformed.logs[0][1].request_id, 'bad-json-id')
  assert.equal(JSON.stringify(malformed.logs).includes('private-invalid-json'), false)

  const aborted = harness(async () => { throw Object.assign(new Error('aborted'), { name: 'AbortError' }) })
  await assert.rejects(aborted.client.api.getStreams())
  assert.equal(aborted.logs.length, 0)

  const success = harness(async () => new Response('{"streams":[]}'))
  await success.client.api.getStreams()
  assert.equal(success.logs.length, 0)
})

test('event API detects an outdated backend and safely addresses event details', async () => {
  const old = harness(async () => new Response('{"events":[]}'))
  await assert.rejects(old.client.api.getEvents({ page: '1', page_size: '20' }), /后端服务版本尚未更新.*分页/)
  assert.deepEqual(JSON.parse(JSON.stringify(await old.client.api.getEvents())), { events: [] })

  const unfiltered = harness(async () => new Response('{"events":[],"page":1,"page_size":10,"has_more":false}'))
  await assert.rejects(unfiltered.client.api.getEvents({ page: '1', severity: 'high' }), /重启后端服务后使用风险筛选/)
  await assert.rejects(unfiltered.client.api.getEventStats({ severity: 'high' }), /重启后端服务后使用风险筛选/)

  const filtered = harness(async () => new Response('{"events":[],"page":1,"page_size":10,"has_more":false,"severity":"high"}'))
  assert.equal((await filtered.client.api.getEvents({ page: '1', severity: 'high' })).severity, 'high')

  const stats = harness(async () => new Response('{"error":"event not found"}', { status: 404, headers: { 'X-Request-ID': 'outdated-request' } }))
  await assert.rejects(stats.client.api.getEventStats(), error => /后端服务版本尚未更新.*统计/.test(error.message) && error.requestId === 'outdated-request')

  let called
  const current = harness(async (url, init) => {
    called = { url, init }
    return new Response('{"id":"event-id"}')
  })
  const controller = new AbortController()
  await current.client.api.getEventDetail('event/id?secret', controller.signal)
  assert.equal(called.url, '/api/events/event%2Fid%3Fsecret')
  assert.equal(called.init.signal, controller.signal)
  await current.client.api.updateEventStatus('event/id', 'acked')
  assert.equal(called.url, '/api/events/event%2Fid')
})
