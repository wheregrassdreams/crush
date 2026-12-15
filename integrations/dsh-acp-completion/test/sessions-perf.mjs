/**
 * Focused Node 22 tests for sessions.list latency, bounded cold reads,
 * single-flight coalescing, revision-checked caching, and cache invalidation.
 *
 * Uses a dependency-free mock Cordis ctx and temp socket/discovery paths. It
 * never reads or writes ~/.dsh and never starts DSH.
 *
 * Run with Node 22+: node integrations/dsh-acp-completion/test/sessions-perf.mjs
 */

import assert from 'node:assert/strict'
import { access, mkdtemp, readFile, rm } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { apply } from '../index.js'

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
const READ_DELAY_MS = 40
const COLD_SESSIONS = 16

function createMockCtx(services = {}) {
  const listeners = new Map()
  const disposers = []
  const serviceMap = new Map(Object.entries(services))
  const ctx = {
    get(name) {
      return serviceMap.get(name)
    },
    on(event, handler, options) {
      const opts = typeof options === 'object' && options !== null
        ? { prepend: options.prepend === true, global: options.global === true }
        : { prepend: options === true, global: false }
      let active = true
      const entry = { handler, ...opts }
      const list = listeners.get(event) ?? []
      if (opts.prepend) list.unshift(entry)
      else list.push(entry)
      listeners.set(event, list)
      return () => {
        if (!active) return false
        active = false
        const current = listeners.get(event)
        if (current !== undefined) {
          const index = current.indexOf(entry)
          if (index !== -1) current.splice(index, 1)
        }
        return true
      }
    },
    effect(execute) {
      const dispose = execute()
      disposers.push(dispose)
      return dispose
    },
  }
  return {
    ctx,
    emit(event, ...args) {
      for (const entry of [...(listeners.get(event) ?? [])]) entry.handler(...args)
    },
    listenerCount(event) {
      return (listeners.get(event) ?? []).length
    },
    async dispose() {
      for (const dispose of disposers.splice(0).reverse()) {
        if (typeof dispose === 'function') await dispose()
      }
    },
  }
}

async function waitForDiscovery(file, timeoutMs = 3000) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    try {
      return JSON.parse(await readFile(file, 'utf8'))
    } catch {
      await sleep(10)
    }
  }
  throw new Error(`timed out waiting for discovery file ${file}`)
}

class Peer {
  constructor(socket) {
    this.socket = socket
    this.buffer = ''
    this.messages = []
    this.nextId = 1
    this.closed = false
    this.pending = new Map()
    socket.setEncoding('utf8')
    socket.on('data', chunk => {
      this.buffer += chunk
      let index
      while ((index = this.buffer.indexOf('\n')) !== -1) {
        const line = this.buffer.slice(0, index).replace(/\r$/u, '')
        this.buffer = this.buffer.slice(index + 1)
        if (line.trim() === '') continue
        const message = JSON.parse(line)
        this.messages.push(message)
        if (message.id !== undefined && this.pending.has(message.id)) {
          const resolve = this.pending.get(message.id)
          this.pending.delete(message.id)
          resolve(message)
        }
      }
    })
    socket.on('error', () => {})
    socket.on('close', () => {
      this.closed = true
    })
  }

  request(method, params, timeoutMs = 5000) {
    const id = this.nextId++
    const line = JSON.stringify({ jsonrpc: '2.0', id, method, ...(params === undefined ? {} : { params }) })
    this.socket.write(`${line}\n`)
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id)
        reject(new Error(`timed out waiting for ${method}`))
      }, timeoutMs)
      this.pending.set(id, message => {
        clearTimeout(timer)
        resolve(message)
      })
    })
  }

  close() {
    this.socket.destroy()
  }
}

function connectPeer(discovery) {
  return new Promise((resolve, reject) => {
    const socket = net.createConnection({ path: discovery.socketPath })
    const onError = error => {
      socket.removeListener('connect', onConnect)
      reject(error)
    }
    const onConnect = () => {
      socket.removeListener('error', onError)
      resolve(new Peer(socket))
    }
    socket.once('error', onError)
    socket.once('connect', onConnect)
  })
}

function codedError(message, code) {
  const error = new Error(message)
  error.code = code
  return error
}

function assertRpcError(response, code, label) {
  assert.equal(Object.hasOwn(response, 'error'), true, `${label}: expected error response`)
  assert.equal(response.error.code, code, `${label}: error code (${JSON.stringify(response.error)})`)
  return response.error
}

function createSessionsMock() {
  const calls = {
    listSessions: 0,
    observe: 0,
    readSession: 0,
    active: 0,
    maxActive: 0,
    disposed: 0,
  }
  const items = new Map()
  const revisions = new Map()
  const identity = Symbol('sessions-perf-persistence')
  let revisionCounter = 0

  const makeHeader = (id, createdAt, extra = {}) => ({
    version: 4,
    id,
    createdAt,
    cwd: '/work',
    isSeeded: false,
    ...extra,
  })
  const makeSession = (header, events = []) => {
    const session = {
      id: header.id,
      header,
      events,
      seq: events.length,
      inheritedEventCount: 0,
      snapshotEvents() {
        return this.events
      },
    }
    return session
  }
  const addItem = (header, events = []) => {
    const session = makeSession(header, events)
    items.set(header.id, { header, events, session, corrupt: false })
    revisions.set(header.id, `rev-${++revisionCounter}`)
    return session
  }

  for (let index = 0; index < COLD_SESSIONS; index += 1) {
    const id = `cold-${String(index).padStart(2, '0')}`
    const header = makeHeader(id, 1000 + index * 100)
    const events = [
      {
        type: 'session/title',
        seq: 0,
        time: 2000 + index * 10,
        data: { title: `Cold ${index}`, messageSeqs: [1], source: { kind: 'user' } },
      },
    ]
    if (index % 2 === 0) {
      events.push({
        type: 'user/message',
        seq: 1,
        time: 2100 + index * 10,
        data: { id: `u${index}`, role: 'user', content: [{ type: 'text', text: 'hi' }], source: { kind: 'user' } },
      })
    } else {
      events.push({
        type: 'assistant/message',
        seq: 1,
        time: 2100 + index * 10,
        data: {
          turn: 1,
          step: 1,
          message: { id: `a${index}`, role: 'assistant', content: [{ type: 'text', text: 'yo' }] },
          stream: [],
        },
      })
    }
    addItem(header, events)
  }

  const corruptHeader = makeHeader('corrupt-1', 9000)
  const corruptSession = makeSession(corruptHeader, [])
  items.set('corrupt-1', { header: corruptHeader, events: [], session: corruptSession, corrupt: true })
  revisions.set('corrupt-1', 'rev-corrupt')

  const childHeader = makeHeader('child-1', 3000, { origin: 'subagent', parentSession: 'cold-00' })
  addItem(childHeader, [
    {
      type: 'session/title',
      seq: 0,
      time: 3100,
      data: { title: 'Child', messageSeqs: [], source: { kind: 'fallback' } },
    },
  ])
  const otherHeader = makeHeader('other-1', 3500, { cwd: '/other' })
  addItem(otherHeader, [
    {
      type: 'session/title',
      seq: 0,
      time: 3600,
      data: { title: 'Other', messageSeqs: [], source: { kind: 'fallback' } },
    },
  ])

  const liveSession = addItem(makeHeader('live-1', 4000), [
    {
      type: 'session/title',
      seq: 0,
      time: 4100,
      data: { title: 'Live Title', messageSeqs: [1], source: { kind: 'user' } },
    },
    {
      type: 'user/message',
      seq: 1,
      time: 4200,
      data: { id: 'live-u1', role: 'user', content: [{ type: 'text', text: 'hello' }], source: { kind: 'user' } },
    },
  ])
  const liveAgent = { id: 'live-1', session: liveSession, status: 'idle' }

  const sessionQuery = {
    async listSessions() {
      calls.listSessions += 1
      return [...items.values()]
        .map(item => ({
          header: structuredClone(item.header),
          live: item.header.id === 'live-1',
          persisted: true,
        }))
        .sort((left, right) => right.header.createdAt - left.header.createdAt)
    },
    async observeSession(id, options = {}) {
      calls.observe += 1
      assert.equal(options.projectionMode, 'none')
      const item = items.get(id)
      if (item === undefined) {
        throw codedError(`session "${id}" not found`, 'SESSION_QUERY_SESSION_NOT_FOUND')
      }
      if (item.corrupt) {
        throw codedError(`session "${id}" is corrupt`, 'SESSION_QUERY_CORRUPT_SESSION')
      }
      calls.active += 1
      calls.maxActive = Math.max(calls.maxActive, calls.active)
      try {
        await sleep(READ_DELAY_MS)
      } catch (error) {
        calls.active -= 1
        throw error
      }
      let disposed = false
      return {
        source: 'prepared',
        header: structuredClone(item.header),
        inheritedEventCount: 0,
        cursor: item.events.at(-1)?.seq ?? -1,
        get events() {
          return item.events
        },
        [Symbol.dispose]() {
          if (disposed) return
          disposed = true
          calls.active -= 1
          calls.disposed += 1
        },
      }
    },
    async readSession() {
      calls.readSession += 1
      throw new Error('readSession should not be used when observeSession is available')
    },
  }

  const services = {
    acpAppStartup: { accepted: true },
    sessions: {
      get: id => (id === 'live-1' ? liveSession : undefined),
      list: () => [liveSession],
    },
    agents: {
      get: id => (id === 'live-1' ? liveAgent : undefined),
      list: () => [liveAgent],
    },
    sessionQuery,
    sessionPersistence: {
      identity,
      async list() {
        return [...items.values()].map(item => ({
          header: structuredClone(item.header),
          revision: revisions.get(item.header.id),
        }))
      },
    },
    workspaceRegistry: { archivedSessionIds: ['cold-03', 'live-1'] },
  }
  const mock = createMockCtx(services)
  return {
    mock,
    calls,
    items,
    revisions,
    sessionQuery,
    appendEvent(id, event) {
      const item = items.get(id)
      item.events.push(event)
      item.session.seq = item.events.length
      mock.emit('session/event', item.session, event)
    },
    bumpRevision(id) {
      revisions.set(id, `rev-${++revisionCounter}`)
    },
  }
}

function assertSorted(summaries) {
  for (let index = 1; index < summaries.length; index += 1) {
    const previous = summaries[index - 1]
    const current = summaries[index]
    assert.ok(
      previous.updatedAt > current.updatedAt
        || (previous.updatedAt === current.updatedAt && previous.createdAt >= current.createdAt),
      `sessions must be sorted by updatedAt then createdAt descending at ${index}`,
    )
  }
}

async function runScenario(root) {
  const socketPath = path.join(root, 'sessions-perf.sock')
  const discoveryFile = path.join(root, 'sessions-perf-discovery.json')
  const token = 'sessions-perf-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createSessionsMock()
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await peer.request('initialize', {
      protocolVersion: 1,
      auth: { scheme: 'bearer', token },
      client: { name: 'crush-sessions-perf-test', version: '0.0.0' },
      requestedFeatures: ['sessions'],
    })
    assert.equal(Object.hasOwn(initialized, 'error'), false, JSON.stringify(initialized.error))

    // Concurrent identical calls share one collection/read pass.
    const start = performance.now()
    const [first, second] = await Promise.all([
      peer.request('sessions.list', { cwd: '/work' }),
      peer.request('sessions.list', { cwd: '/work' }),
    ])
    const elapsed = performance.now() - start
    assert.equal(Object.hasOwn(first, 'error'), false, JSON.stringify(first.error))
    assert.equal(Object.hasOwn(second, 'error'), false, JSON.stringify(second.error))
    assert.deepEqual(first.result, second.result)
    assert.equal(feature.calls.listSessions, 1, 'concurrent list calls share discovery')
    assert.equal(feature.calls.readSession, 0, 'observeSession is the preferred cold path')
    assert.equal(feature.calls.observe, COLD_SESSIONS + 1, 'one read per cold/corrupt session')
    assert.equal(feature.calls.maxActive <= 8, true, `bounded concurrency, got ${feature.calls.maxActive}`)
    assert.equal(feature.calls.maxActive >= 2, true, 'cold reads run in parallel')
    assert.equal(feature.calls.disposed, COLD_SESSIONS, 'every observation lease is disposed')
    const sequentialMs = (COLD_SESSIONS + 1) * READ_DELAY_MS
    assert.ok(
      elapsed < sequentialMs * 0.75,
      `parallel list (${elapsed.toFixed(1)}ms) should beat sequential (${sequentialMs}ms)`,
    )

    const listed = first.result.sessions
    assert.equal(listed.length, COLD_SESSIONS + 2, '16 cold + corrupt + live')
    assert.equal(listed.some(session => session.sessionId === 'child-1'), false)
    assert.equal(listed.some(session => session.sessionId === 'other-1'), false)
    assertSorted(listed)

    const cold3 = listed.find(session => session.sessionId === 'cold-03')
    assert.equal(cold3.title, 'Cold 3')
    assert.deepEqual(cold3.titleSnapshot, {
      title: 'Cold 3',
      messageSeqs: [1],
      source: { kind: 'user' },
      eventSeq: 0,
      updatedAt: 2030,
    })
    assert.equal(cold3.createdAt, 1300)
    assert.equal(cold3.updatedAt, 2130)
    assert.equal(cold3.cwd, '/work')
    assert.equal(cold3.live, false)
    assert.equal(cold3.running, false)
    assert.equal(cold3.blank, true)
    assert.equal(cold3.archived, true)
    assert.equal(cold3.agentAvailable, false)
    assert.equal(cold3.seq, 1)
    const cold2 = listed.find(session => session.sessionId === 'cold-02')
    assert.equal(cold2.blank, false)
    assert.equal(cold2.archived, false)
    const corrupt = listed.find(session => session.sessionId === 'corrupt-1')
    assert.equal(corrupt.title, null)
    assert.equal(corrupt.titleSnapshot, null)
    assert.equal(corrupt.createdAt, 9000)
    assert.equal(corrupt.updatedAt, 9000)
    assert.equal(corrupt.blank, true)
    assert.equal(corrupt.live, false)
    assert.equal(Object.hasOwn(corrupt, 'seq'), false)
    const live = listed.find(session => session.sessionId === 'live-1')
    assert.equal(live.title, 'Live Title')
    assert.equal(live.live, true)
    assert.equal(live.running, false)
    assert.equal(live.blank, false)
    assert.equal(live.agentAvailable, true)
    assert.equal(live.updatedAt, 4200)
    assert.equal(live.seq, 1)
    assert.equal(live.archived, true)

    // Warm calls reuse cached cold summaries (corrupt rows retry each pass).
    const beforeWarm = feature.calls.observe
    const warmStart = performance.now()
    const warm = await peer.request('sessions.list', { cwd: '/work' })
    const warmElapsed = performance.now() - warmStart
    assert.equal(Object.hasOwn(warm, 'error'), false, JSON.stringify(warm.error))
    assert.deepEqual(warm.result, first.result)
    assert.equal(feature.calls.observe, beforeWarm + 1, 'warm list only retries the corrupt row')
    assert.equal(feature.calls.listSessions, 2, 'discovery still runs per list call')
    assert.ok(warmElapsed < 200, `warm list should stay fast, got ${warmElapsed.toFixed(1)}ms`)

    // Explicit sessions.metadata ids preserve input order from cache.
    const beforeMetadata = feature.calls.observe
    const metadata = await peer.request('sessions.metadata', {
      sessionIds: ['cold-05', 'cold-01', 'cold-00'],
    })
    assert.equal(Object.hasOwn(metadata, 'error'), false, JSON.stringify(metadata.error))
    assert.deepEqual(
      metadata.result.sessions.map(session => session.sessionId),
      ['cold-05', 'cold-01', 'cold-00'],
    )
    assert.equal(feature.calls.observe, beforeMetadata, 'metadata hits the same cache')
    const missing = await peer.request('sessions.metadata', { sessionIds: ['cold-01', 'missing-1'] })
    const missingError = assertRpcError(missing, -32005, 'sessions.metadata missing id')
    assert.equal(missingError.data?.code, 'SESSION_NOT_FOUND')
    const corruptMetadata = await peer.request('sessions.metadata', { sessionIds: ['corrupt-1'] })
    const corruptError = assertRpcError(corruptMetadata, -32007, 'sessions.metadata corrupt id')
    assert.equal(corruptError.data?.code, 'SESSION_QUERY_CORRUPT_SESSION')
    const beforeSubagents = feature.calls.observe
    const includeSubagents = await peer.request('session/list', {
      cwd: '/work',
      includeSubagents: true,
    })
    assert.equal(Object.hasOwn(includeSubagents, 'error'), false, JSON.stringify(includeSubagents.error))
    const child = includeSubagents.result.sessions.find(session => session.sessionId === 'child-1')
    assert.equal(child.parentSessionId, 'cold-00')
    assert.equal(child.origin, 'subagent')
    assert.equal(feature.calls.observe, beforeSubagents + 2, 'reads the uncached child and retries corrupt')

    // A durable session/title event invalidates only that session's cache.
    feature.appendEvent('cold-03', {
      type: 'session/title',
      seq: 2,
      time: 9000,
      data: { title: 'Renamed Cold', messageSeqs: [1], source: { kind: 'user' } },
    })
    const beforeRename = feature.calls.observe
    const renamed = await peer.request('sessions.list', { cwd: '/work' })
    assert.equal(Object.hasOwn(renamed, 'error'), false, JSON.stringify(renamed.error))
    assert.equal(feature.calls.observe, beforeRename + 2, 'rename invalidates one cold summary plus corrupt retry')
    const renamed3 = renamed.result.sessions.find(session => session.sessionId === 'cold-03')
    assert.equal(renamed3.title, 'Renamed Cold')
    assert.equal(renamed3.titleSnapshot.eventSeq, 2)
    assert.equal(renamed3.titleSnapshot.updatedAt, 9000)
    assert.equal(renamed3.updatedAt, 9000)
    assert.equal(renamed3.seq, 2)
    assertSorted(renamed.result.sessions)

    // A changed persistence revision invalidates without a plugin event.
    const cold7 = feature.items.get('cold-07')
    cold7.events.push({
      type: 'session/title',
      seq: 2,
      time: 9500,
      data: { title: 'External Update', messageSeqs: [], source: { kind: 'fallback' } },
    })
    cold7.session.seq = cold7.events.length
    feature.bumpRevision('cold-07')
    const beforeExternal = feature.calls.observe
    const external = await peer.request('sessions.list', { cwd: '/work' })
    assert.equal(Object.hasOwn(external, 'error'), false, JSON.stringify(external.error))
    assert.equal(feature.calls.observe, beforeExternal + 2, 'revision change invalidates one summary plus corrupt retry')
    const updated7 = external.result.sessions.find(session => session.sessionId === 'cold-07')
    assert.equal(updated7.title, 'External Update')
    assert.equal(updated7.updatedAt, 9500)
    assert.equal(updated7.seq, 2)

    await mock.dispose()
    for (const event of ['session/event', 'session/created', 'session/disposed', 'session/flush']) {
      assert.equal(mock.listenerCount(event), 0, `${event} listener should be disposed`)
    }
    peer.close()
    await assert.rejects(access(socketPath), error => error.code === 'ENOENT')
    await assert.rejects(access(discoveryFile), error => error.code === 'ENOENT')
  } finally {
    process.stdout.write = originalWrite
    for (const peer of peers) {
      try {
        peer.close()
      } catch {
        // Already closed.
      }
    }
    await mock.dispose().catch(() => {})
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
}

const root = await mkdtemp(path.join(os.tmpdir(), 'dsh-acp-completion-sessions-perf-'))
try {
  await runScenario(root)
  console.log('dsh-acp-completion sessions-perf: PASS (bounded concurrency, single-flight, cache/invalidation, order/errors, stdout silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
