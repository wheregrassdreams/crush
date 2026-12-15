/**
 * Local smoke test for the DSH ACP-completion sideband scaffold.
 *
 * Runs the plugin against a mock Cordis ctx (no DSH process, no profile, no
 * ~/.dsh access) and exercises:
 *   - loopback Unix socket + discovery file + permissions + env config,
 *   - 127.0.0.1 TCP fallback via explicit config,
 *   - bearer-token authentication, protocol negotiation, ping/features,
 *   - subscribe filtering, assistant-stream mapping, durable session events,
 *   - stdout silence and ctx.effect cleanup.
 *
 * Run with Node 22+: node integrations/dsh-acp-completion/test/smoke.mjs
 */

import assert from 'node:assert/strict'
import { access, mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { apply } from '../index.js'

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

function createMockCtx(services = {}) {
  const listeners = new Map()
  const disposers = []
  const serviceMap = new Map(Object.entries(services))
  const ctx = {
    get(name) {
      return serviceMap.get(name)
    },
    on(event, handler) {
      let active = true
      const entry = { handler }
      const list = listeners.get(event) ?? []
      list.push(entry)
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
      const raw = await readFile(file, 'utf8')
      return JSON.parse(raw)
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
    socket.setEncoding('utf8')
    socket.on('data', chunk => {
      this.buffer += chunk
      let index
      while ((index = this.buffer.indexOf('\n')) !== -1) {
        const line = this.buffer.slice(0, index).replace(/\r$/u, '')
        this.buffer = this.buffer.slice(index + 1)
        if (line.trim() === '') continue
        this.messages.push(JSON.parse(line))
      }
    })
    socket.on('error', () => {})
    socket.on('close', () => {
      this.closed = true
    })
  }

  sendRaw(text) {
    this.socket.write(text)
  }

  async notify(method, params) {
    this.socket.write(`${JSON.stringify({ jsonrpc: '2.0', method, ...(params === undefined ? {} : { params }) })}\n`)
  }

  async request(method, params) {
    const id = this.nextId++
    this.socket.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, ...(params === undefined ? {} : { params }) })}\n`)
    return this.waitFor(
      message => message.id === id && (Object.hasOwn(message, 'result') || Object.hasOwn(message, 'error')),
      `${method} response`,
    )
  }

  async waitFor(predicate, label = 'message', timeoutMs = 2500) {
    const deadline = Date.now() + timeoutMs
    while (Date.now() < deadline) {
      const index = this.messages.findIndex(predicate)
      if (index !== -1) return this.messages.splice(index, 1)[0]
      if (this.closed) throw new Error(`connection closed while waiting for ${label}`)
      await sleep(10)
    }
    throw new Error(`timed out waiting for ${label}`)
  }

  async waitNotification(method, predicate = () => true, label = method) {
    return this.waitFor(
      message => message.method === method && Object.hasOwn(message, 'params') && predicate(message.params),
      label,
    )
  }

  async waitClose(timeoutMs = 2500) {
    const deadline = Date.now() + timeoutMs
    while (!this.closed && Date.now() < deadline) await sleep(10)
    assert.equal(this.closed, true, 'connection should close')
  }

  close() {
    this.socket.destroy()
  }
}

function connectPeer(discovery) {
  return new Promise((resolve, reject) => {
    const socket = discovery.transport === 'unix'
      ? net.createConnection({ path: discovery.socketPath })
      : net.createConnection({ host: discovery.host, port: discovery.port })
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

function assertRpcError(response, code, label) {
  assert.equal(Object.hasOwn(response, 'error'), true, `${label}: expected error response`)
  assert.equal(response.error.code, code, `${label}: error code`)
  return response.error
}

async function initializePeer(peer, token, requestedFeatures) {
  const response = await peer.request('initialize', {
    protocolVersion: 1,
    auth: { scheme: 'bearer', token },
    client: { name: 'crush-smoke', version: '0.0.0' },
    ...(requestedFeatures === undefined ? {} : { requestedFeatures }),
  })
  assert.equal(Object.hasOwn(response, 'error'), false, `initialize failed: ${JSON.stringify(response.error)}`)
  return response.result
}

function emitStream(mock, sessionId, frame) {
  mock.emit('agent/assistant-stream', {
    agent: { id: sessionId, session: { id: sessionId, seq: 0 } },
    frame,
  })
}

async function runUnixScenario(root) {
  const socketPath = path.join(root, 'sideband.sock')
  const discoveryFile = path.join(root, 'discovery.json')
  const token = 'unix-smoke-token'
  const envKeys = ['DSH_SIDEBAND_TRANSPORT', 'DSH_SIDEBAND_SOCKET', 'DSH_SIDEBAND_DISCOVERY', 'DSH_SIDEBAND_TOKEN']
  const savedEnv = Object.fromEntries(envKeys.map(key => [key, process.env[key]]))
  process.env.DSH_SIDEBAND_TRANSPORT = 'unix'
  process.env.DSH_SIDEBAND_SOCKET = socketPath
  process.env.DSH_SIDEBAND_DISCOVERY = discoveryFile
  process.env.DSH_SIDEBAND_TOKEN = token

  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }

  const mock = createMockCtx({
    acpAppStartup: { accepted: true },
    commands: { list: () => [] },
    sessions: {
      get: id => (id === 'session-a' ? { id: 'session-a', seq: 7 } : undefined),
      list: () => [{ id: 'session-a', seq: 7 }],
    },
  })
  const peers = []
  try {
    apply(mock.ctx, {})
    const discovery = await waitForDiscovery(discoveryFile)
    assert.equal(discovery.schemaVersion, 1)
    assert.equal(discovery.protocolVersion, 1)
    assert.equal(discovery.server.name, '@local/dsh-acp-completion')
    assert.equal(discovery.pid, process.pid)
    assert.equal(discovery.transport, 'unix')
    assert.equal(discovery.socketPath, socketPath)
    assert.equal(discovery.token, token)
    assert.equal((await stat(socketPath)).mode & 0o777, 0o600, 'socket mode should be 0600')
    assert.equal((await stat(discoveryFile)).mode & 0o777, 0o600, 'discovery mode should be 0600')

    // Unauthenticated request before initialize.
    const unauthenticated = await connectPeer(discovery)
    peers.push(unauthenticated)
    assertRpcError(await unauthenticated.request('ping', {}), -32001, 'ping before initialize')
    await unauthenticated.waitClose()

    // Wrong bearer token.
    const wrongToken = await connectPeer(discovery)
    peers.push(wrongToken)
    assertRpcError(
      await wrongToken.request('initialize', {
        protocolVersion: 1,
        auth: { scheme: 'bearer', token: 'not-the-token' },
      }),
      -32001,
      'wrong token',
    )
    await wrongToken.waitClose()

    // Unsupported protocol version.
    const wrongVersion = await connectPeer(discovery)
    peers.push(wrongVersion)
    const versionError = assertRpcError(
      await wrongVersion.request('initialize', {
        protocolVersion: 2,
        auth: { scheme: 'bearer', token },
      }),
      -32002,
      'wrong protocol version',
    )
    assert.deepEqual(versionError.data, { supported: [1] })
    await wrongVersion.waitClose()

    // Valid handshake.
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['streaming', 'session-events', 'commands', 'resync'])
    assert.equal(initialized.protocolVersion, 1)
    assert.equal(initialized.server.name, '@local/dsh-acp-completion')
    assert.equal(initialized.authenticated, true)
    assert.deepEqual(initialized.negotiatedFeatures, ['streaming', 'session-events'])
    assert.equal(initialized.features.streaming.state, 'ready')
    assert.equal(initialized.features['session-events'].state, 'ready')
    assert.equal(initialized.features.commands.state, 'planned')
    assert.equal(initialized.features.commands.servicesAvailable, true)
    assert.equal(initialized.features.resync.state, 'planned')
    assert.equal(initialized.features.goals.servicesAvailable, false)
    assert.equal(initialized.limits.maxMessageBytes, 16 * 1024 * 1024)

    const ping = await peer.request('ping', { echo: 'smoke' })
    assert.equal(ping.result.pong, true)
    assert.equal(ping.result.echo, 'smoke')
    assert.equal(ping.result.protocolVersion, 1)
    assert.equal(typeof ping.result.serverTime, 'number')

    const features = await peer.request('features')
    assert.equal(features.result.protocolVersion, 1)
    assert.equal(features.result.features.commands.servicesAvailable, true)

    const subscribed = await peer.request('subscribe', { sessions: ['session-a'], channels: ['stream', 'session'] })
    assert.equal(subscribed.result.subscriptionId, 'sub-1')
    assert.deepEqual(subscribed.result.sessions, ['session-a'])
    assert.deepEqual(subscribed.result.channels, ['stream', 'session'])
    assert.deepEqual(subscribed.result.cursors, { 'session-a': 7 })

    // A different session must not be delivered under this subscription.
    emitStream(mock, 'session-b', { type: 'start', attemptId: 'session-b:1', revision: 1, turn: 1, step: 1 })
    mock.emit('session/event', { id: 'session-b' }, {
      type: 'user/message', seq: 0, time: 1, data: { id: 'mb', role: 'user', content: [{ type: 'text', text: 'other' }] },
    })

    // Streaming start/chunk/end mapping for session-a.
    emitStream(mock, 'session-a', { type: 'start', attemptId: 'session-a:1', revision: 1, turn: 1, step: 1 })
    const start = await peer.waitNotification('assistant/stream', params => params.type === 'start')
    assert.deepEqual(start.params, {
      type: 'start', sessionId: 'session-a', attemptId: 'session-a:1', revision: 1, turn: 1, step: 1,
    })

    emitStream(mock, 'session-a', {
      type: 'chunk', attemptId: 'session-a:1', revision: 2, index: 0, time: 1760000000000,
      chunk: { type: 'text-delta', index: 0, text: 'Hel' },
    })
    const textChunk = await peer.waitNotification('assistant/stream', params => params.type === 'chunk')
    assert.deepEqual(textChunk.params.delta, { kind: 'text-delta', index: 0, text: 'Hel' })
    assert.equal(textChunk.params.index, 0)
    assert.equal(textChunk.params.revision, 2)
    assert.equal(textChunk.params.time, 1760000000000)

    emitStream(mock, 'session-a', {
      type: 'chunk', attemptId: 'session-a:1', revision: 3, index: 1, time: 1760000000001,
      chunk: { type: 'reasoning-delta', index: 0, text: 'thinking' },
    })
    const reasoningChunk = await peer.waitNotification('assistant/stream', params => params.type === 'chunk')
    assert.deepEqual(reasoningChunk.params.delta, { kind: 'reasoning-delta', index: 0, text: 'thinking' })

    emitStream(mock, 'session-a', {
      type: 'chunk', attemptId: 'session-a:1', revision: 4, index: 2, time: 1760000000002,
      chunk: { type: 'tool-call-delta', index: 0, id: 'call_1', name: 'bash', argumentsDelta: '{"command":' },
    })
    const toolChunk = await peer.waitNotification('assistant/stream', params => params.type === 'chunk')
    assert.deepEqual(toolChunk.params.delta, {
      kind: 'tool-call-delta', index: 0, callId: 'call_1', name: 'bash', argumentsDelta: '{"command":',
    })
    assert.equal(Object.hasOwn(toolChunk.params.delta, 'id'), false)

    emitStream(mock, 'session-a', {
      type: 'chunk', attemptId: 'session-a:1', revision: 5, index: 3, time: 1760000000003,
      chunk: { type: 'usage', usage: { inputTokens: 10, outputTokens: 2 } },
    })
    const usageChunk = await peer.waitNotification('assistant/stream', params => params.type === 'chunk')
    assert.deepEqual(usageChunk.params.delta, { kind: 'usage', usage: { inputTokens: 10, outputTokens: 2 } })

    emitStream(mock, 'session-a', {
      type: 'chunk', attemptId: 'session-a:1', revision: 6, index: 4, time: 1760000000004,
      chunk: { type: 'finish', reason: 'stop' },
    })
    const finishChunk = await peer.waitNotification('assistant/stream', params => params.type === 'chunk')
    assert.deepEqual(finishChunk.params.delta, { kind: 'finish', reason: 'stop' })

    emitStream(mock, 'session-a', {
      type: 'end', attemptId: 'session-a:1', revision: 7, index: 5,
      outcome: { kind: 'committed', eventType: 'assistant/message', seq: 9 },
    })
    const end = await peer.waitNotification('assistant/stream', params => params.type === 'end')
    assert.deepEqual(end.params, {
      type: 'end', sessionId: 'session-a', attemptId: 'session-a:1', revision: 7, index: 5,
      outcome: { kind: 'committed', eventType: 'assistant/message', seq: 9 },
    })

    // Durable session event forwarding.
    const eventA = {
      type: 'assistant/message', seq: 9, time: 2222, surfaceOp: 'append',
      data: {
        turn: 1, step: 1,
        message: { id: 'm1', role: 'assistant', content: [{ type: 'text', text: 'Hello' }] },
        stream: [],
      },
    }
    mock.emit('session/event', { id: 'session-a' }, eventA)
    const durable = await peer.waitNotification('session/event', params => params.sessionId === 'session-a')
    assert.deepEqual(durable.params, { sessionId: 'session-a', event: eventA })

    await sleep(80)
    assert.equal(
      peer.messages.some(message => message.params?.sessionId === 'session-b'),
      false,
      'session-b notifications must be filtered out',
    )

    // JSON-RPC framing errors do not kill an initialized connection.
    peer.sendRaw('{not-json\n')
    const parseError = await peer.waitFor(message => message.id === null && message.error !== undefined, 'parse error')
    assert.equal(parseError.error.code, -32700)
    assertRpcError(await peer.request('does/not/exist'), -32601, 'unknown method')
    const pingAfterError = await peer.request('ping')
    assert.equal(pingAfterError.result.pong, true)

    // unsubscribe stops delivery.
    const unsubscribed = await peer.request('unsubscribe')
    assert.equal(unsubscribed.result.subscriptionId, null)
    emitStream(mock, 'session-a', { type: 'start', attemptId: 'session-a:2', revision: 1, turn: 2, step: 1 })
    await sleep(80)
    assert.equal(
      peer.messages.some(message => message.method === 'assistant/stream'),
      false,
      'no stream notifications after unsubscribe',
    )

    await mock.dispose()
    assert.equal(mock.listenerCount('agent/assistant-stream'), 0)
    assert.equal(mock.listenerCount('session/event'), 0)
    await assert.rejects(access(socketPath), error => error.code === 'ENOENT')
    await assert.rejects(access(discoveryFile), error => error.code === 'ENOENT')
    await peer.waitClose()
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
    for (const key of envKeys) {
      if (savedEnv[key] === undefined) delete process.env[key]
      else process.env[key] = savedEnv[key]
    }
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
}

async function runTcpScenario(root) {
  const discoveryFile = path.join(root, 'tcp-discovery.json')
  const token = 'tcp-smoke-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const mock = createMockCtx({ acpAppStartup: { accepted: true } })
  const peers = []
  try {
    apply(mock.ctx, { transport: 'tcp', tcpPort: 0, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    assert.equal(discovery.transport, 'tcp')
    assert.equal(discovery.host, '127.0.0.1')
    assert.equal(Number.isInteger(discovery.port) && discovery.port > 0, true)
    assert.equal(discovery.token, token)
    assert.equal(discovery.transport === 'tcp' && Object.hasOwn(discovery, 'socketPath'), false)

    const peer = await connectPeer(discovery)
    peers.push(peer)
    await initializePeer(peer, token, ['streaming'])
    const subscribed = await peer.request('subscribe', { sessions: ['session-tcp'], channels: ['stream'] })
    assert.deepEqual(subscribed.result.sessions, ['session-tcp'])

    emitStream(mock, 'session-tcp', { type: 'start', attemptId: 'session-tcp:1', revision: 1, turn: 1, step: 1 })
    const start = await peer.waitNotification('assistant/stream', params => params.type === 'start')
    assert.equal(start.params.sessionId, 'session-tcp')

    await mock.dispose()
    await assert.rejects(access(discoveryFile), error => error.code === 'ENOENT')
    await peer.waitClose()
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

const root = await mkdtemp(path.join(os.tmpdir(), 'dsh-acp-completion-smoke-'))
try {
  await runUnixScenario(root)
  await runTcpScenario(root)
  console.log('dsh-acp-completion smoke: PASS (unix + tcp, auth/handshake/subscribe/stream/events/cleanup, stdout silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
