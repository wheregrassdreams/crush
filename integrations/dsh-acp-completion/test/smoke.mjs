/**
 * Local smoke test for the DSH ACP-completion sideband plugin.
 *
 * Runs the plugin against a mock Cordis ctx (no DSH process, no profile, no
 * ~/.dsh access) and exercises:
 *   - loopback Unix socket + discovery file + permissions + env config,
 *   - 127.0.0.1 TCP fallback via explicit config,
 *   - bearer-token authentication, protocol negotiation, ping/features,
 *   - subscribe filtering, assistant-stream mapping, durable session events,
 *   - P0 commands, user questions, permissions/approval metadata, jobs,
 *   - typed feature-unavailable errors when optional services are absent,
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
    waterfall(event, ...args) {
      const inner = args.pop()
      const hooks = [...(listeners.get(event) ?? [])].map(entry => entry.handler)
      const dispatch = () => {
        const callback = hooks.shift()
        if (callback === undefined) return Promise.resolve().then(() => inner())
        let called = false
        const next = () => {
          if (called) throw new Error('next() called multiple times')
          called = true
          return dispatch()
        }
        try {
          return Promise.resolve(callback(...args, next))
        } catch (error) {
          return Promise.reject(error)
        }
      }
      return dispatch()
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

  sendResponse(id, result) {
    this.socket.write(`${JSON.stringify({ jsonrpc: '2.0', id, result })}\n`)
  }

  startRequest(method, params) {
    const id = this.nextId++
    this.socket.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, ...(params === undefined ? {} : { params }) })}\n`)
    return {
      id,
      response: this.waitFor(
        message => message.id === id && (Object.hasOwn(message, 'result') || Object.hasOwn(message, 'error')),
        `${method} response`,
      ),
    }
  }

  async request(method, params) {
    return this.startRequest(method, params).response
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

  async waitServerRequest(method, predicate = () => true, label = method) {
    return this.waitFor(
      message => Object.hasOwn(message, 'id') && message.method === method
        && Object.hasOwn(message, 'params') && predicate(message.params),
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

function codedError(message, code) {
  const error = new Error(message)
  error.code = code
  return error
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
    assert.deepEqual(initialized.negotiatedFeatures, ['streaming', 'session-events', 'commands'])
    assert.equal(initialized.features.streaming.state, 'ready')
    assert.equal(initialized.features['session-events'].state, 'ready')
    assert.equal(initialized.features.commands.state, 'ready')
    assert.equal(initialized.features.commands.servicesAvailable, true)
    assert.equal(initialized.features['user-questions'].state, 'ready')
    assert.equal(initialized.features['user-questions'].servicesAvailable, false)
    assert.equal(initialized.features.permissions.state, 'ready')
    assert.equal(initialized.features.permissions.servicesAvailable, false)
    assert.equal(initialized.features.jobs.state, 'ready')
    assert.equal(initialized.features.jobs.servicesAvailable, false)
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
    for (const event of [
      'agent/assistant-stream',
      'session/event',
      'commands/change',
      'permission-presets/catalog-changed',
      'user-questions/request',
      'approval/request',
    ]) {
      assert.equal(mock.listenerCount(event), 0, `${event} listener should be disposed`)
    }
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

function createFeatureMock() {
  const calls = {
    commands: [],
    commandSignals: [],
    userQuestionAnswer: [],
    jobReadAt: [],
    jobRead: 0,
  }
  const session = {
    id: 'session-a',
    header: { id: 'session-a' },
    seq: 0,
    events: [],
    snapshotEvents() {
      return this.events
    },
  }
  const agent = { id: 'session-a', session }
  const agentsMap = new Map([['session-a', agent]])
  let mock
  const appendEvent = (target, type, data) => {
    const event = { type, seq: target.events.length, time: Date.now(), data }
    target.events.push(event)
    target.seq = target.events.length
    if (mock !== undefined) mock.emit('session/event', target, event)
    return event
  }
  session.events.push(
    { type: 'permission/preset', seq: 0, time: 1, data: { preset: 'workspace-write' } },
    { type: 'sandbox/mode', seq: 1, time: 2, data: { mode: 'workspace-write' } },
    { type: 'approval/policy', seq: 2, time: 3, data: { policy: 'ask' } },
  )
  session.seq = session.events.length

  const presets = {
    'read-only': { sandbox: 'read-only', approval: 'ask' },
    'workspace-write': { sandbox: 'workspace-write', approval: 'ask' },
    'danger-full-access': { sandbox: 'danger-full-access', approval: 'never' },
  }
  const presetNames = Object.keys(presets)
  const presetDescription = name => `Preset ${name}`
  const permissionPresets = {
    names: presetNames,
    defaultPreset: 'workspace-write',
    catalog() {
      return {
        options: presetNames.map(value => ({ value, name: value, description: presetDescription(value) })),
        defaultOptions: presetNames.map(value => ({ value, name: value, description: presetDescription(value) })),
        defaultPreset: 'workspace-write',
      }
    },
    current(target) {
      const preset = foldEvent(target, 'permission/preset', 'preset')
      const sandbox = foldEvent(target, 'sandbox/mode', 'mode')
      const approval = foldEvent(target, 'approval/policy', 'policy')
      if (preset !== undefined && presets[preset]?.sandbox === sandbox && presets[preset]?.approval === approval) {
        return preset
      }
      for (const [name, spec] of Object.entries(presets)) {
        if (spec.sandbox === sandbox && spec.approval === approval) return name
      }
      return 'custom'
    },
    resolve(name) {
      if (!Object.hasOwn(presets, name)) throw new Error(`unknown preset "${name}"`)
      return presets[name]
    },
    optionOf(name) {
      if (name === 'custom') {
        return { value: 'custom', name: 'Custom', description: 'No preset matches.' }
      }
      if (!Object.hasOwn(presets, name)) throw new Error(`unknown preset "${name}"`)
      return { value: name, name, description: presetDescription(name) }
    },
    set(target, name) {
      if (!Object.hasOwn(presets, name)) throw new Error(`unknown preset "${name}"`)
      const spec = presets[name]
      const current = this.current(target)
      if (current !== name) appendEvent(target, 'permission/preset', { preset: name })
      if (foldEvent(target, 'sandbox/mode', 'mode') !== spec.sandbox) {
        appendEvent(target, 'sandbox/mode', { mode: spec.sandbox })
      }
      if (foldEvent(target, 'approval/policy', 'policy') !== spec.approval) {
        appendEvent(target, 'approval/policy', { policy: spec.approval })
      }
    },
  }

  const commands = {
    list(target) {
      calls.commands.push(['list', target.id])
      return [
        { definitionId: '@deepseek-ai/dsh-command-compact', name: 'compact', description: 'Compact older conversation history' },
        {
          definitionId: '@deepseek-ai/dsh-plan-mode', name: 'plan', description: 'Enter or leave plan mode',
          input: { hint: '[off|message]', attachments: true },
        },
        {
          definitionId: '@deepseek-ai/dsh-command-goal', name: 'goal', description: 'Set or view the goal',
          input: { hint: '[<objective>|clear|edit <objective>|pause|resume]', attachments: true },
        },
        {
          definitionId: '@deepseek-ai/dsh-permission-presets', name: 'permission',
          description: 'Switch the permission preset (sandbox mode + approval policy)', input: { hint: '<preset>' },
        },
        {
          definitionId: '@deepseek-ai/dsh-command-feedback', name: 'feedback',
          description: 'Record feedback about this session', input: { hint: '<text>' },
        },
      ]
    },
    async execute(target, line, attachments, signal) {
      calls.commands.push(['execute', target.id, line, attachments])
      if (line === '/slow') {
        calls.commandSignals.push(signal)
        return await new Promise((resolve, reject) => {
          const onAbort = () => reject(new Error('command aborted'))
          if (signal.aborted) {
            onAbort()
            return
          }
          signal.addEventListener('abort', onAbort, { once: true })
        })
      }
      if (line === '/boom') throw new Error('boom')
      if (line === '/fail') return { commandId: 'cmd-err', result: { kind: 'error', text: 'missing argument' } }
      if (line === '/permission read-only') {
        return { commandId: 'cmd-1', result: { kind: 'success', text: 'preset read-only' } }
      }
      return undefined
    },
  }

  const userQuestions = {
    answer(target, callId, answer) {
      calls.userQuestionAnswer.push([target.id, callId, answer])
      if (callId === 'call_bad') throw codedError('bad batch', 'BAD_ANSWER')
      if (callId === 'call_cont') return true
      return false
    },
  }

  const job = {
    id: 'bash-1',
    kind: 'bash',
    label: 'npm test',
    owner: 'session-a',
    status: 'running',
    startedAt: 10,
    output: { total: 12, earliest: 0 },
  }
  const unownedJob = {
    id: 'bash-2',
    kind: 'bash',
    label: 'echo done',
    status: 'completed',
    startedAt: 20,
    finishedAt: 30,
    output: { total: 0, earliest: 0 },
  }
  const jobs = new Map([[job.id, job], [unownedJob.id, unownedJob]])
  const jobSubscriptions = []
  let jobSubscriptionsDisposed = 0
  const jobService = {
    list(caller) {
      calls.commands.push(['jobs.list', caller])
      return [...jobs.values()]
        .filter(item => item.owner === undefined || item.owner === caller)
        .map(item => ({ ...item, output: { ...item.output } }))
    },
    get(id, caller) {
      const item = jobs.get(id)
      if (item === undefined) throw codedError(`unknown job ${id}`, 'JOB_NOT_FOUND')
      if (item.owner !== undefined && item.owner !== caller) {
        throw codedError(`job ${id} belongs to another session`, 'JOB_FOREIGN_SESSION')
      }
      return { ...item, output: { ...item.output } }
    },
    readAt(id, from, caller) {
      const item = this.get(id, caller)
      if (!Number.isSafeInteger(from) || from < 0) throw new Error('invalid output read offset')
      calls.jobReadAt.push([id, from, caller])
      return {
        chunks: [
          { at: 0, text: 'hello ', channel: 'stdout' },
          { at: 6, text: 'world\n', channel: 'stderr' },
        ],
        next: item.output.total,
        lossy: false,
      }
    },
    read() {
      calls.jobRead += 1
      throw new Error('jobs.read must never be called by the sideband')
    },
    kill(id, caller, reason) {
      this.get(id, caller)
      const item = jobs.get(id)
      if (item.status === 'running' || item.status === 'stopping') {
        item.status = 'stopping'
        item.killReason = reason
        return 'requested'
      }
      return 'already-finished'
    },
    events: {
      subscribe(filter, listener) {
        const entry = { filter, listener, active: true }
        jobSubscriptions.push(entry)
        return () => {
          if (!entry.active) return
          entry.active = false
          jobSubscriptionsDisposed += 1
        }
      },
    },
  }

  const services = {
    acpAppStartup: { accepted: true },
    commands,
    agents: {
      get: id => agentsMap.get(id),
      list: () => [...agentsMap.values()],
    },
    sessions: {
      get: id => (id === 'session-a' ? session : undefined),
      list: () => [session],
    },
    userQuestions,
    permissionPresets,
    approval: {
      config: { policy: 'ask' },
      overrideOf: target => foldEvent(target, 'approval/policy', 'policy'),
      setPolicy() {},
    },
    sandboxPolicy: { defaultMode: 'workspace-write' },
    jobs: jobService,
  }
  mock = createMockCtx(services)
  return {
    mock,
    session,
    agent,
    job,
    unownedJob,
    calls,
    jobSubscriptions,
    jobSubscriptionsDisposed: () => jobSubscriptionsDisposed,
    emitJobEvent(event) {
      for (const entry of jobSubscriptions) {
        if (entry.active) entry.listener(event)
      }
    },
    appendEvent: (target, type, data) => appendEvent(target, type, data),
  }
}

function foldEvent(session, type, field) {
  let value
  for (const event of session.events) {
    if (event.type === type && typeof event.data?.[field] === 'string') value = event.data[field]
  }
  return value
}

async function runFeatureScenario(root) {
  const socketPath = path.join(root, 'features.sock')
  const discoveryFile = path.join(root, 'features-discovery.json')
  const token = 'features-smoke-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createFeatureMock()
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token, questionTimeoutMs: 150 })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token)
    assert.equal(initialized.features.commands.state, 'ready')
    assert.equal(initialized.features.commands.servicesAvailable, true)
    assert.equal(initialized.features['user-questions'].state, 'ready')
    assert.equal(initialized.features['user-questions'].servicesAvailable, true)
    assert.equal(initialized.features.permissions.state, 'ready')
    assert.equal(initialized.features.permissions.servicesAvailable, true)
    assert.equal(initialized.features.jobs.state, 'ready')
    assert.equal(initialized.features.jobs.servicesAvailable, true)
    assert.equal(initialized.features.resync.state, 'planned')
    assert.deepEqual(initialized.negotiatedFeatures, [
      'streaming', 'session-events', 'commands', 'user-questions', 'permissions', 'jobs',
    ])

    const subscribed = await peer.request('subscribe', {
      sessions: ['session-a'],
      channels: ['stream', 'session', 'commands', 'user-questions', 'permissions', 'jobs'],
    })
    assert.equal(subscribed.result.subscriptionId, 'sub-1')
    assert.deepEqual(subscribed.result.channels, [
      'stream', 'session', 'commands', 'user-questions', 'permissions', 'jobs',
    ])

    // ── Commands ────────────────────────────────────────────────────────────
    const commandList = await peer.request('commands.list', { sessionId: 'session-a' })
    const names = commandList.result.commands.map(descriptor => descriptor.name)
    for (const name of ['compact', 'plan', 'goal', 'permission', 'feedback']) {
      assert.equal(names.includes(name), true, `commands.list should include /${name}`)
    }
    const planDescriptor = commandList.result.commands.find(descriptor => descriptor.name === 'plan')
    assert.equal(planDescriptor.input.hint, '[off|message]')
    assert.equal(planDescriptor.inputHint, '[off|message]')
    assert.equal(planDescriptor.source, '@deepseek-ai/dsh-plan-mode')
    assert.equal(planDescriptor.definitionId, '@deepseek-ai/dsh-plan-mode')
    const compactDescriptor = commandList.result.commands.find(descriptor => descriptor.name === 'compact')
    assert.equal(compactDescriptor.inputHint, undefined)
    assert.equal(compactDescriptor.source, '@deepseek-ai/dsh-command-compact')
    assertRpcError(
      await peer.request('commands.list', { sessionId: 'missing-session' }),
      -32005,
      'commands.list unknown session',
    )
    assertRpcError(
      await peer.request('commands.list', {}),
      -32602,
      'commands.list missing sessionId',
    )

    const success = await peer.request('commands.execute', {
      sessionId: 'session-a',
      line: '/permission read-only',
    })
    assert.deepEqual(success.result, {
      matched: true,
      commandId: 'cmd-1',
      result: { kind: 'success', text: 'preset read-only' },
    })
    const errorResult = await peer.request('commands.execute', {
      sessionId: 'session-a',
      line: '/fail',
    })
    assert.deepEqual(errorResult.result, {
      matched: true,
      commandId: 'cmd-err',
      result: { kind: 'error', text: 'missing argument' },
    })
    const unmatched = await peer.request('commands.execute', {
      sessionId: 'session-a',
      line: '/unknown',
    })
    assert.deepEqual(unmatched.result, { matched: false })
    const thrown = await peer.request('commands.execute', {
      sessionId: 'session-a',
      line: '/boom',
    })
    const thrownError = assertRpcError(thrown, -32603, 'commands.execute thrown handler')
    assert.equal(thrownError.message, 'boom')
    assert.equal(thrownError.data?.code, 'COMMAND_FAILED')

    // $/cancel_request aborts an in-flight command execution.
    const slow = peer.startRequest('commands.execute', { sessionId: 'session-a', line: '/slow' })
    const cancelDeadline = Date.now() + 1000
    while (feature.calls.commandSignals.length === 0 && Date.now() < cancelDeadline) await sleep(5)
    assert.equal(feature.calls.commandSignals.length, 1, 'slow command should receive a signal')
    await peer.notify('$/cancel_request', { id: slow.id })
    const cancelled = assertRpcError(await slow.response, -32006, 'commands.execute cancelled')
    assert.equal(cancelled.data?.code, 'CANCELLED')
    assert.equal(feature.calls.commandSignals[0].aborted, true)

    mock.emit('commands/change')
    const commandsChanged = await peer.waitNotification('commands/changed')
    assert.deepEqual(commandsChanged.params, {})

    // ── User questions / elicitation ───────────────────────────────────────
    const planQuestion = {
      id: 'q1',
      question: 'Approve this plan and leave plan mode?',
      header: 'Plan review',
      detail: '# Plan\n\nDo the thing.',
      options: [
        { label: 'Approve', description: 'Leave plan mode' },
        { label: 'Keep planning', description: 'Stay in plan mode' },
      ],
      multiSelect: false,
      intent: { kind: 'plan-review', approve: 'Approve', callId: 'call_plan' },
    }
    const firstController = new AbortController()
    let firstSettled = false
    const firstQuestion = mock.waterfall(
      'user-questions/request',
      { questions: [planQuestion], agent: feature.agent, signal: firstController.signal },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    firstQuestion.then(() => { firstSettled = true }, () => { firstSettled = true })
    const serverRequest = await peer.waitServerRequest(
      'userQuestions/request',
      params => params.requestId === 'uq-1',
      'plan-review userQuestions/request',
    )
    assert.equal(serverRequest.id, 'uq-1')
    assert.equal(serverRequest.params.sessionId, 'session-a')
    assert.equal(serverRequest.params.callId, 'call_plan')
    assert.deepEqual(serverRequest.params.questions, [planQuestion])
    assert.equal(serverRequest.params.expiresAt, serverRequest.params.expiresAt)
    assert.equal(typeof serverRequest.params.expiresAt, 'number')
    assert.equal(serverRequest.params.timeoutMs, 150)
    await sleep(40)
    assert.equal(firstSettled, false, 'waterfall answerer must block until the client answers')
    peer.sendResponse(serverRequest.id, { answers: [{ id: 'q1', selected: ['Approve'] }] })
    const firstAnswer = await firstQuestion
    assert.deepEqual(firstAnswer, { answers: [{ id: 'q1', selected: ['Approve'] }] })
    const firstResolved = await peer.waitNotification(
      'userQuestions/resolved',
      params => params.requestId === 'uq-1',
    )
    assert.equal(firstResolved.params.reason, 'answered')
    assert.equal(firstResolved.params.callId, 'call_plan')

    // Method-based answer with validation: bad batch rejected, pending remains.
    const secondQuestion = mock.waterfall(
      'user-questions/request',
      {
        questions: [{ id: 'q2', question: 'Pick one', options: [{ label: 'A' }, { label: 'B' }] }],
        agent: feature.agent,
        wait: { callId: 'call_2', timed: false },
      },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const secondRequest = await peer.waitServerRequest(
      'userQuestions/request',
      params => params.requestId === 'uq-2',
    )
    assert.equal(secondRequest.params.callId, 'call_2')
    assert.deepEqual(secondRequest.params.wait, { callId: 'call_2', timed: false })
    assert.equal(secondRequest.params.timed, false)
    const badAnswer = await peer.request('userQuestions/answer', {
      requestId: 'uq-2',
      answers: [],
    })
    const badAnswerError = assertRpcError(badAnswer, -32602, 'bad answer batch')
    assert.equal(badAnswerError.data?.code, 'BAD_ANSWER')
    const methodAnswer = await peer.request('userQuestions/answer', {
      requestId: 'uq-2',
      answers: [{ id: 'q2', selected: ['A'], custom: 'extra' }],
    })
    assert.deepEqual(methodAnswer.result, { accepted: true, mode: 'request' })
    assert.deepEqual(await secondQuestion, {
      answers: [{ id: 'q2', selected: ['A'], custom: 'extra' }],
    })
    await peer.waitNotification('userQuestions/resolved', params => params.requestId === 'uq-2')

    // Cancel rejects the waterfall and emits userQuestions/cancelled.
    const thirdController = new AbortController()
    const thirdQuestion = mock.waterfall(
      'user-questions/request',
      {
        questions: [{ id: 'q3', question: 'Dismiss me' }],
        agent: feature.agent,
        signal: thirdController.signal,
      },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const thirdRequest = await peer.waitServerRequest(
      'userQuestions/request',
      params => params.requestId === 'uq-3',
    )
    const thirdRejected = assert.rejects(
      thirdQuestion,
      error => error.name === 'UserQuestionError' && error.code === 'ASK_CANCELLED',
    )
    const cancelledAnswer = await peer.request('userQuestions/cancel', {
      requestId: thirdRequest.params.requestId,
      reason: 'dismissed',
    })
    assert.deepEqual(cancelledAnswer.result, { accepted: true, mode: 'request' })
    await thirdRejected
    const thirdCancelled = await peer.waitNotification(
      'userQuestions/cancelled',
      params => params.requestId === 'uq-3',
    )
    assert.equal(thirdCancelled.params.reason, 'dismissed')
    const unknownCancel = await peer.request('userQuestions/cancel', { requestId: 'uq-999' })
    assertRpcError(unknownCancel, -32005, 'cancel unknown question')
    assert.equal(unknownCancel.error.data?.code, 'REQUEST_NOT_PENDING')

    // Timeout cleans up the pending request.
    const timeoutQuestion = mock.waterfall(
      'user-questions/request',
      {
        questions: [{ id: 'q4', question: 'Never answered' }],
        agent: feature.agent,
      },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const timeoutRejected = assert.rejects(
      timeoutQuestion,
      error => error.name === 'UserQuestionError' && error.code === 'ASK_CANCELLED',
    )
    await peer.waitServerRequest('userQuestions/request', params => params.requestId === 'uq-4')
    await timeoutRejected
    const timeoutCancelled = await peer.waitNotification(
      'userQuestions/cancelled',
      params => params.requestId === 'uq-4',
    )
    assert.equal(timeoutCancelled.params.reason, 'timeout')

    // AbortSignal cleanup.
    const abortController = new AbortController()
    const abortQuestion = mock.waterfall(
      'user-questions/request',
      {
        questions: [{ id: 'q5', question: 'Aborted' }],
        agent: feature.agent,
        signal: abortController.signal,
      },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const abortRejected = assert.rejects(
      abortQuestion,
      error => error.name === 'UserQuestionError' && error.code === 'ASK_ABORTED',
    )
    await peer.waitServerRequest('userQuestions/request', params => params.requestId === 'uq-5')
    abortController.abort()
    await abortRejected
    const abortCancelled = await peer.waitNotification(
      'userQuestions/cancelled',
      params => params.requestId === 'uq-5',
    )
    assert.equal(abortCancelled.params.reason, 'aborted')

    // Continued timed question answered via callId through ctx.userQuestions.
    const continued = await peer.request('userQuestions/answer', {
      sessionId: 'session-a',
      callId: 'call_cont',
      answers: [{ id: 'c1', selected: ['Yes'] }],
    })
    assert.deepEqual(continued.result, { accepted: true, mode: 'continued', stillContinued: true })
    assert.deepEqual(feature.calls.userQuestionAnswer.at(-1), [
      'session-a',
      'call_cont',
      { answers: [{ id: 'c1', selected: ['Yes'] }] },
    ])
    const continuedBad = await peer.request('userQuestions/answer', {
      sessionId: 'session-a',
      callId: 'call_bad',
      answers: [{ id: 'c1', selected: ['Yes'] }],
    })
    const continuedBadError = assertRpcError(continuedBad, -32602, 'continued bad answer')
    assert.equal(continuedBadError.data?.code, 'BAD_ANSWER')
    const continuedMissing = await peer.request('userQuestions/answer', {
      sessionId: 'session-a',
      callId: 'call_unknown',
      answers: [{ id: 'c1', selected: [] }],
    })
    const continuedMissingError = assertRpcError(continuedMissing, -32005, 'continued unknown call')
    assert.equal(continuedMissingError.data?.code, 'REQUEST_NOT_PENDING')

    // ── Permissions and approval metadata ──────────────────────────────────
    const catalog = await peer.request('permissions.catalog', { sessionId: 'session-a' })
    assert.equal(catalog.result.defaultPreset, 'workspace-write')
    assert.equal(catalog.result.current, 'workspace-write')
    assert.deepEqual(
      catalog.result.options.map(option => option.value),
      ['read-only', 'workspace-write', 'danger-full-access'],
    )
    const current = await peer.request('permissions.current', { sessionId: 'session-a' })
    assert.deepEqual(current.result, {
      sessionId: 'session-a',
      current: 'workspace-write',
      option: {
        value: 'workspace-write', name: 'workspace-write', description: 'Preset workspace-write',
      },
      sandbox: 'workspace-write',
      approval: 'ask',
    })
    const changedPromise = peer.request('permissions.set', { sessionId: 'session-a', preset: 'read-only' })
    const setResult = await changedPromise
    assert.equal(setResult.result.current, 'read-only')
    assert.equal(setResult.result.sandbox, 'read-only')
    assert.equal(setResult.result.approval, 'ask')
    assert.deepEqual(setResult.result.option, {
      value: 'read-only', name: 'read-only', description: 'Preset read-only',
    })
    const changedNotification = await peer.waitNotification(
      'permissions/changed',
      params => params.sessionId === 'session-a' && params.current === 'read-only'
        && params.sandbox === 'read-only' && params.approval === 'ask',
    )
    assert.equal(changedNotification.params.current, 'read-only')
    assert.equal(typeof changedNotification.params.seq, 'number')

    const unknownPreset = await peer.request('permissions.set', {
      sessionId: 'session-a',
      preset: 'not-a-preset',
    })
    const unknownPresetError = assertRpcError(unknownPreset, -32602, 'unknown preset')
    assert.equal(unknownPresetError.data?.code, 'UNKNOWN_PRESET')
    assert.deepEqual(unknownPresetError.data?.available, ['read-only', 'workspace-write', 'danger-full-access'])
    const reservedPreset = await peer.request('permissions.set', {
      sessionId: 'session-a',
      preset: 'custom',
    })
    assert.equal(assertRpcError(reservedPreset, -32602, 'reserved custom preset').data?.code, 'UNKNOWN_PRESET')
    assert.equal(
      (await peer.request('permissions.current', { sessionId: 'session-a' })).result.current,
      'read-only',
      'rejected preset must not change state',
    )
    assertRpcError(
      await peer.request('permissions.current', { sessionId: 'missing-session' }),
      -32005,
      'permissions.current unknown session',
    )
    mock.emit('permission-presets/catalog-changed')
    const catalogChanged = await peer.waitNotification('permissions/catalog-changed')
    assert.equal(catalogChanged.params.catalog.defaultPreset, 'workspace-write')
    assert.equal(catalogChanged.params.catalog.options.length, 3)

    // Approval metadata is published, and the waterfall still resolves via
    // the downstream answerer exactly once (no sideband answer/decide).
    feature.appendEvent(feature.session, 'approval/asked', {
      id: 'approval-uuid-1',
      toolName: 'bash',
      callId: 'call_appr',
      reason: 'needs write',
    })
    let downstreamCalls = 0
    const approvalOutcome = await mock.waterfall(
      'approval/request',
      {
        agent: feature.agent,
        toolName: 'bash',
        callId: 'call_appr',
        reason: 'writes outside the workspace',
        displayReason: { en: 'Writes outside the workspace', zh: '写入工作区之外' },
      },
      () => {
        downstreamCalls += 1
        return Promise.resolve('allowed-once')
      },
    )
    assert.equal(approvalOutcome, 'allowed-once')
    assert.equal(downstreamCalls, 1, 'sideband must delegate approvals exactly once')
    const approvalNotification = await peer.waitNotification(
      'approval/request',
      params => params.sessionId === 'session-a' && params.callId === 'call_appr',
    )
    assert.match(approvalNotification.params.requestId, /^appr-/u)
    assert.equal(approvalNotification.params.toolName, 'bash')
    assert.equal(approvalNotification.params.approvalId, 'approval-uuid-1')
    assert.equal(approvalNotification.params.reason, 'writes outside the workspace')
    assert.deepEqual(approvalNotification.params.displayReason, {
      en: 'Writes outside the workspace', zh: '写入工作区之外',
    })
    assert.deepEqual(approvalNotification.params.options, [
      { value: 'allowed-once', label: 'Allow once' },
      { value: 'rejected', label: 'Reject' },
    ])
    assertRpcError(await peer.request('approval/decide', { requestId: 'appr-1' }), -32601, 'approval/decide is not exposed')

    // ── Jobs ───────────────────────────────────────────────────────────────
    const jobList = await peer.request('jobs.list', { sessionId: 'session-a' })
    assert.deepEqual(jobList.result.jobs.map(item => item.id), ['bash-1', 'bash-2'])
    const allJobs = await peer.request('jobs.list', {})
    assert.deepEqual(allJobs.result.jobs.map(item => item.id).sort(), ['bash-1', 'bash-2'])
    const jobGet = await peer.request('jobs.get', { jobId: 'bash-1' })
    assert.equal(jobGet.result.job.id, 'bash-1')
    assert.equal(jobGet.result.job.owner, 'session-a')
    const foreign = await peer.request('jobs.get', { jobId: 'bash-1', sessionId: 'session-b' })
    const foreignError = assertRpcError(foreign, -32005, 'jobs.get foreign session')
    assert.equal(foreignError.data?.code, 'JOB_FOREIGN_SESSION')
    const unknownJob = await peer.request('jobs.get', { jobId: 'bash-unknown' })
    assertRpcError(unknownJob, -32005, 'jobs.get unknown job')

    const output = await peer.request('jobs.output', { jobId: 'bash-1', offset: 0 })
    assert.equal(output.result.jobId, 'bash-1')
    assert.equal(output.result.next, 12)
    assert.equal(output.result.lossy, false)
    assert.deepEqual(output.result.chunks, [
      { at: 0, text: 'hello ', channel: 'stdout' },
      { at: 6, text: 'world\n', channel: 'stderr' },
    ])
    assert.equal(output.result.job.id, 'bash-1')
    assert.deepEqual(feature.calls.jobReadAt.at(-1), ['bash-1', 0, 'session-a'])
    assert.equal(feature.calls.jobRead, 0, 'sideband must use readAt, never read')
    assertRpcError(
      await peer.request('jobs.output', { jobId: 'bash-1', offset: -1 }),
      -32602,
      'jobs.output negative offset',
    )
    const killed = await peer.request('jobs.kill', {
      sessionId: 'session-a',
      jobId: 'bash-1',
      reason: 'user stop',
    })
    assert.deepEqual(killed.result, { result: 'requested' })
    assert.equal(feature.job.status, 'stopping')
    const alreadyFinished = await peer.request('jobs.kill', { jobId: 'bash-2' })
    assert.deepEqual(alreadyFinished.result, { result: 'already-finished' })

    // Live registry events become jobs/event notifications.
    feature.emitJobEvent({ type: 'output', id: 'bash-1', owner: 'session-a', total: 12 })
    const outputEvent = await peer.waitNotification(
      'jobs/event',
      params => params.type === 'output' && params.jobId === 'bash-1',
    )
    assert.equal(outputEvent.params.source, 'registry')
    assert.equal(outputEvent.params.owner, 'session-a')
    assert.equal(outputEvent.params.total, 12)
    feature.emitJobEvent({
      type: 'settled',
      job: { ...feature.job, status: 'completed', finishedAt: 40 },
      cause: 'producer',
      awaited: false,
    })
    const settledEvent = await peer.waitNotification(
      'jobs/event',
      params => params.type === 'settled' && params.source === 'registry',
    )
    assert.equal(settledEvent.params.cause, 'producer')
    assert.equal(settledEvent.params.awaited, false)

    // Durable job/registered and job/settled session events also become jobs/event.
    const registered = feature.appendEvent(feature.session, 'job/registered', {
      jobId: 'bash-3', owner: 'session-a', kind: 'bash', label: 'durable job', startedAt: 50,
    })
    const durableRegistered = await peer.waitNotification(
      'jobs/event',
      params => params.source === 'session' && params.type === 'registered' && params.data?.jobId === 'bash-3',
    )
    assert.equal(durableRegistered.params.sessionId, 'session-a')
    assert.equal(durableRegistered.params.seq, registered.seq)
    feature.appendEvent(feature.session, 'job/settled', {
      jobId: 'bash-3', owner: 'session-a', kind: 'bash', label: 'durable job',
      startedAt: 50, finishedAt: 60, status: 'completed', cause: 'producer', producerReported: true,
    })
    const durableSettled = await peer.waitNotification(
      'jobs/event',
      params => params.source === 'session' && params.type === 'settled' && params.data?.jobId === 'bash-3',
    )
    assert.equal(durableSettled.params.data.status, 'completed')

    // Pending question is cleaned up when the sideband closes.
    const closingQuestion = mock.waterfall(
      'user-questions/request',
      { questions: [{ id: 'q6', question: 'Closing' }], agent: feature.agent },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const closingRejected = assert.rejects(
      closingQuestion,
      error => error.name === 'UserQuestionError' && error.code === 'ASK_CANCELLED',
    )
    await peer.waitServerRequest('userQuestions/request', params => params.requestId === 'uq-6')
    await mock.dispose()
    await closingRejected
    assert.equal(feature.jobSubscriptions.every(entry => entry.active === false), true)
    assert.equal(feature.jobSubscriptionsDisposed(), 1)
    for (const event of [
      'agent/assistant-stream',
      'session/event',
      'commands/change',
      'permission-presets/catalog-changed',
      'user-questions/request',
      'approval/request',
    ]) {
      assert.equal(mock.listenerCount(event), 0, `${event} listener should be disposed`)
    }
    await peer.waitClose()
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

async function runNoServicesScenario(root) {
  const socketPath = path.join(root, 'minimal.sock')
  const discoveryFile = path.join(root, 'minimal-discovery.json')
  const token = 'minimal-smoke-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const mock = createMockCtx({ acpAppStartup: { accepted: true } })
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token)
    for (const feature of ['commands', 'user-questions', 'permissions', 'jobs']) {
      assert.equal(initialized.features[feature].state, 'ready')
      assert.equal(initialized.features[feature].servicesAvailable, false, `${feature} servicesAvailable`)
    }
    const commandsError = assertRpcError(
      await peer.request('commands.list', { sessionId: 'session-a' }),
      -32003,
      'commands.list unavailable',
    )
    assert.equal(commandsError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(commandsError.data?.services, ['commands'])
    const jobsError = assertRpcError(await peer.request('jobs.list', {}), -32003, 'jobs.list unavailable')
    assert.equal(jobsError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(jobsError.data?.services, ['jobs'])
    const permissionsError = assertRpcError(
      await peer.request('permissions.catalog', {}),
      -32003,
      'permissions.catalog unavailable',
    )
    assert.equal(permissionsError.data?.code, 'FEATURE_UNAVAILABLE')
    const questionError = assertRpcError(
      await peer.request('userQuestions/answer', {
        sessionId: 'session-a',
        callId: 'call_1',
        answers: [{ id: 'q1', selected: [] }],
      }),
      -32003,
      'userQuestions continued answer unavailable',
    )
    assert.equal(questionError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.equal((await peer.request('ping')).result.pong, true)

    // A pending question is cancelled when its only eligible connection drops.
    const questionSubscribed = await peer.request('subscribe', {
      sessions: ['session-a'], channels: ['user-questions'],
    })
    assert.deepEqual(questionSubscribed.result.channels, ['user-questions'])
    const disconnectQuestion = mock.waterfall(
      'user-questions/request',
      {
        questions: [{ id: 'q1', question: 'Disconnect me' }],
        agent: { id: 'session-a', session: { id: 'session-a' } },
      },
      () => Promise.reject(new Error('should not delegate to next()')),
    )
    const disconnectRejected = assert.rejects(
      disconnectQuestion,
      error => error.name === 'UserQuestionError' && error.code === 'ASK_CANCELLED',
    )
    const questionRequest = await peer.waitServerRequest(
      'userQuestions/request',
      params => params.sessionId === 'session-a',
    )
    assert.equal(questionRequest.params.requestId, 'uq-1')
    peer.close()
    await peer.waitClose()
    await disconnectRejected

    await mock.dispose()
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
  await runFeatureScenario(root)
  await runNoServicesScenario(root)
  await runTcpScenario(root)
  console.log('dsh-acp-completion smoke: PASS (unix+tcp, auth/handshake/subscribe/stream/events/cleanup, P0 commands/questions/permissions/approvals/jobs, stdout silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
