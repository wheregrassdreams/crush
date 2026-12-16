/**
 * Local session-cut test for the DSH ACP-completion sideband plugin.
 *
 * Runs against a dependency-free mock Cordis ctx (no DSH process, no profile)
 * and covers sessions.cut fork/rewind/fork-session: message-to-seq boundaries,
 * child-owned open-turn closers, rewind prompt restoration and inbox clear,
 * whole-session fork (closed and safely closable open tail), source
 * immutability, typed validation/not-found/busy/first-turn/open-turn errors,
 * service availability, flush-then-dispose lifecycle, disposed notification
 * suppression for internally created children, optional workspace attach,
 * failure mapping, cleanup, and stdout/stderr silence.
 *
 * Run with Node 22+: node integrations/dsh-acp-completion/test/session-cut.mjs
 */

import assert from 'node:assert/strict'
import { access, mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { apply } from '../index.js'

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/u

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
    this.history = []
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
        const message = JSON.parse(line)
        this.messages.push(message)
        this.history.push(message)
      }
    })
    socket.on('error', () => {})
    socket.on('close', () => {
      this.closed = true
    })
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

  countNotifications(method, predicate = () => true) {
    return this.history.filter(message => (
      message.method === method && Object.hasOwn(message, 'params') && predicate(message.params)
    )).length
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

async function initializePeer(peer, token, requestedFeatures) {
  const response = await peer.request('initialize', {
    protocolVersion: 1,
    auth: { scheme: 'bearer', token },
    client: { name: 'crush-session-cut-test', version: '0.0.0' },
    ...(requestedFeatures === undefined ? {} : { requestedFeatures }),
  })
  assert.equal(Object.hasOwn(response, 'error'), false, `initialize failed: ${JSON.stringify(response.error)}`)
  return response.result
}

function assertRpcError(response, code, label) {
  assert.equal(Object.hasOwn(response, 'error'), true, `${label}: expected error response, got ${JSON.stringify(response.result)}`)
  assert.equal(response.error.code, code, `${label}: error code (${JSON.stringify(response.error)})`)
  return response.error
}

function codedError(message, code) {
  const error = new Error(message)
  error.code = code
  return error
}

function makeSourceEvents() {
  return [
    { type: 'turn/start', seq: 0, time: 1000, data: { turn: 0 } },
    {
      type: 'user/message', seq: 1, time: 1010,
      data: {
        id: 'msg-1', role: 'user',
        content: [{ type: 'text', text: 'First prompt' }],
        source: { kind: 'user' },
      },
    },
    { type: 'step/start', seq: 2, time: 1020, data: { turn: 0, step: 1 } },
    {
      type: 'assistant/message', seq: 3, time: 1030,
      data: {
        turn: 0, step: 1,
        message: {
          id: 'asst-1', role: 'assistant',
          content: [
            { type: 'text', text: 'Working' },
            { type: 'tool-call', id: 'call-1', name: 'bash', arguments: { command: 'ls' } },
            { type: 'tool-call', id: 'call-2', name: 'read', arguments: { path: 'README.md' } },
          ],
        },
        stream: [],
      },
    },
    {
      type: 'tool/call', seq: 4, time: 1040,
      data: { turn: 0, step: 1, callId: 'call-1', name: 'bash', arguments: { command: 'ls' } },
    },
    {
      type: 'user/message', seq: 5, time: 1050,
      data: {
        id: 'msg-2', role: 'user',
        content: [{ type: 'text', text: 'Steer second' }],
        source: { kind: 'user' },
      },
    },
    { type: 'step/end', seq: 6, time: 1060, data: { turn: 0, step: 1 } },
    { type: 'turn/end', seq: 7, time: 1070, data: { turn: 0, reason: { kind: 'completed' } } },
    { type: 'turn/start', seq: 8, time: 1080, data: { turn: 1 } },
    {
      type: 'user/message', seq: 9, time: 1090,
      data: {
        id: 'notice-1', role: 'user',
        content: [{ type: 'text', text: 'Plan notice' }],
        source: { kind: 'plan-mode', form: 'notice' },
      },
    },
    {
      type: 'user/message', seq: 10, time: 1100,
      data: {
        id: 'msg-3', role: 'user',
        content: [{ type: 'text', text: 'Second prompt' }],
        source: { kind: 'user' },
      },
    },
    { type: 'step/start', seq: 11, time: 1110, data: { turn: 1, step: 1 } },
    {
      type: 'assistant/message', seq: 12, time: 1120,
      data: {
        turn: 1, step: 1,
        message: {
          id: 'asst-2', role: 'assistant',
          content: [{ type: 'text', text: 'Answer' }],
        },
        stream: [],
      },
    },
    { type: 'step/end', seq: 13, time: 1130, data: { turn: 1, step: 1 } },
    { type: 'turn/end', seq: 14, time: 1140, data: { turn: 1, reason: { kind: 'completed' } } },
    {
      type: 'session/title', seq: 15, time: 1150,
      data: { title: 'Source title', messageSeqs: [], source: { kind: 'user' } },
    },
  ]
}

function makeSourceSession(id, events, headerInput = {}) {
  const header = {
    version: 4,
    id,
    createdAt: 1000,
    cwd: '/work',
    isSeeded: false,
    ...headerInput,
  }
  return {
    id,
    header,
    events,
    seq: events.reduce((max, event) => Math.max(max, (event.seq ?? -1) + 1), 0),
    inheritedEventCount: 0,
    snapshotEvents() {
      return this.events
    },
    append(type, data, opts) {
      const event = {
        type,
        seq: this.events.length,
        time: 9000 + this.events.length,
        data,
        ...(opts ?? {}),
      }
      this.events.push(event)
      this.seq = this.events.length
      return event
    },
  }
}

function defaultSourceEvents() {
  return makeSourceEvents()
}

function createCutMock(config = {}) {
  const calls = {
    order: [],
    creates: [],
    createdChildren: [],
    workspaceAttach: [],
    workspaceResolve: [],
    workspaceCreate: [],
    childModelSelect: [],
    childInboxClear: [],
    sourceAppend: [],
    sourceCancel: [],
    sourceInboxClear: [],
    sourceModelSelect: [],
    flush: [],
    dispose: [],
    persistenceStat: [],
    sessionTitleGet: [],
    sessionTitleRename: [],
  }
  const fail = {
    create: false,
    flush: false,
    dispose: false,
    setup: false,
  }
  const route = config.route ?? { provider: 'deepseek', model: 'chat', reasoningEffort: 'high' }
  const sourceEvents = (config.events ?? defaultSourceEvents()).map(event => structuredClone(event))
  const sourceSession = makeSourceSession('session-a', sourceEvents, config.header ?? {
    cwd: '/work',
    agentPreset: 'coder',
  })
  const sourceAgent = {
    id: 'session-a',
    session: sourceSession,
    status: config.sourceStatus ?? 'idle',
    options: { provider: 'options-provider', model: 'options-model' },
    model: {
      current() {
        return config.route === undefined ? route : config.route
      },
      select(selected) {
        calls.sourceModelSelect.push(selected)
      },
    },
    inbox: {
      nextTurn: [],
      nextStep: [],
      clear() {
        calls.sourceInboxClear.push('session-a')
      },
    },
    cancel(...args) {
      calls.sourceCancel.push(args)
    },
  }
  const sessionsMap = new Map([['session-a', sourceSession]])
  const agentsMap = new Map([['session-a', sourceAgent]])
  let emit = () => {}

  const childAppend = (child, type, data, appendOpts) => {
    const event = {
      type,
      seq: child.events.length,
      time: 5000 + child.events.length,
      data: structuredClone(data),
      ...(appendOpts?.surfaceOp !== undefined ? { surfaceOp: appendOpts.surfaceOp } : {}),
      ...(appendOpts?.sourceEventSeqs !== undefined
        ? { sourceEventSeqs: [...appendOpts.sourceEventSeqs] }
        : {}),
    }
    child.events.push(event)
    child.seq = child.events.length
    emit('session/event', child, event)
    return event
  }

  const makeChild = (childId, options) => {
    const events = (options.seed ?? []).map(event => structuredClone(event))
    const header = {
      version: 4,
      id: childId,
      createdAt: 2000,
      ...(options.meta?.cwd === undefined ? {} : { cwd: options.meta.cwd }),
      ...(options.meta?.parentSession === undefined ? {} : { parentSession: options.meta.parentSession }),
      isSeeded: options.meta?.isSeeded === true,
      ...(options.meta?.agentPreset === undefined ? {} : { agentPreset: options.meta.agentPreset }),
    }
    const child = {
      id: childId,
      header,
      events,
      seq: events.length,
      inheritedEventCount: options.inheritedEventCount ?? 0,
      snapshotEvents() {
        return this.events
      },
      append(type, data, appendOpts) {
        return childAppend(this, type, data, appendOpts)
      },
    }
    // DSH Session construction appends the inherited seed marker as a
    // child-owned event at seq === inheritedEventCount.
    if (header.isSeeded) {
      child.events.push({
        type: 'session/end-seed',
        seq: child.events.length,
        time: 4000,
        data: { inherited: true },
      })
      child.seq = child.events.length
    }
    return child
  }

  const agents = {
    get: id => agentsMap.get(id),
    list: () => [...agentsMap.values()],
    async create(options) {
      calls.order.push(['create', options.sessionId])
      calls.creates.push(options)
      if (fail.create) throw new Error('create exploded')
      const childId = options.sessionId
      const child = makeChild(childId, options)
      sessionsMap.set(childId, child)
      calls.createdChildren.push(child)
      emit('session/created', child)
      const agent = {
        id: childId,
        session: child,
        status: 'idle',
        options: options.agentOptions ?? {},
        model: {
          selectedRoute: undefined,
          current() {
            return this.selectedRoute ?? options.agentOptions
          },
          select(selected) {
            this.selectedRoute = { ...selected }
            calls.childModelSelect.push({ sessionId: childId, route: { ...selected } })
          },
        },
        inbox: {
          nextTurn: [],
          nextStep: [],
          clear() {
            calls.childInboxClear.push(childId)
          },
        },
        cancel() {},
      }
      let disposed = false
      try {
        if (fail.setup) throw new Error('setup exploded')
        await options.setup?.({}, agent)
      } catch (error) {
        sessionsMap.delete(childId)
        emit('session/disposed', child)
        throw error
      }
      agentsMap.set(childId, agent)
      emit('agent/created', { agent })
      return {
        agent,
        async dispose() {
          if (disposed) return
          disposed = true
          calls.order.push(['dispose', childId])
          calls.dispose.push(childId)
          agentsMap.delete(childId)
          emit('agent/disposed', { agent })
          sessionsMap.delete(childId)
          emit('session/disposed', child)
          if (fail.dispose) throw new Error('dispose exploded')
        },
      }
    },
  }

  const sessions = {
    get: id => sessionsMap.get(id),
    list: () => [...sessionsMap.values()],
    async flush(session) {
      calls.order.push(['flush', session?.id])
      calls.flush.push(session?.id)
      if (fail.flush) throw new Error('flush exploded')
      emit('session/flush', session)
      return true
    },
  }

  const sessionPersistence = {
    identity: Symbol('cut-persistence'),
    async create() {
      throw new Error('unused create')
    },
    async open() {
      throw new Error('unused open')
    },
    async stat(id) {
      calls.persistenceStat.push(id)
      if (id === 'session-cold') {
        return { header: { version: 4, id: 'session-cold', cwd: '/work', createdAt: 500 } }
      }
      return undefined
    },
    async list() {
      return []
    },
    async flush() {},
  }

  const services = {
    acpAppStartup: { accepted: true },
    sessions,
    agents,
    sessionPersistence,
  }
  if (config.includeSessionTitle !== false) {
    services.sessionTitle = {
      get(session) {
        calls.sessionTitleGet.push(session?.id)
        const events = typeof session?.snapshotEvents === 'function'
          ? session.snapshotEvents()
          : []
        for (let index = events.length - 1; index >= 0; index -= 1) {
          const event = events[index]
          if (event?.type !== 'session/title' || typeof event.data?.title !== 'string') continue
          return {
            title: event.data.title,
            messageSeqs: Array.isArray(event.data.messageSeqs) ? [...event.data.messageSeqs] : [],
            source: event.data.source ?? { kind: 'user' },
            eventSeq: event.seq,
            updatedAt: event.time,
          }
        }
        return undefined
      },
      async rename(session, title) {
        calls.sessionTitleRename.push([session?.id, title])
        if (typeof session?.append !== 'function') return undefined
        const event = session.append('session/title', {
          title,
          messageSeqs: [],
          source: { kind: 'user' },
        })
        return {
          title,
          messageSeqs: [],
          source: { kind: 'user' },
          eventSeq: event.seq,
          updatedAt: event.time,
        }
      },
    }
  }
  if (config.includeWorkspace !== false) {
    services.workspaceRegistry = {
      async resolveByPath(cwd) {
        calls.workspaceResolve.push(cwd)
        return {
          async attachSession(sessionId) {
            calls.workspaceAttach.push([cwd, sessionId])
          },
        }
      },
      async create(cwd) {
        calls.workspaceCreate.push(cwd)
        return {
          async attachSession(sessionId) {
            calls.workspaceAttach.push([cwd, sessionId])
          },
        }
      },
    }
  }

  const core = createMockCtx(services)
  emit = core.emit
  return {
    ...core,
    calls,
    fail,
    sourceSession,
    sourceAgent,
    sourceEvents,
    sessionsMap,
    agentsMap,
    route,
  }
}

function sourceSnapshot(session) {
  return JSON.stringify({
    id: session.id,
    header: session.header,
    events: session.events,
    seq: session.seq,
    inheritedEventCount: session.inheritedEventCount,
  })
}

function assertSourceUntouched(instance, before, label) {
  assert.equal(sourceSnapshot(instance.sourceSession), before, `${label}: source session must be unchanged`)
  assert.deepEqual(instance.calls.sourceAppend, [], `${label}: source append must not be called`)
  assert.deepEqual(instance.calls.sourceCancel, [], `${label}: source cancel must not be called`)
  assert.deepEqual(instance.calls.sourceInboxClear, [], `${label}: source inbox clear must not be called`)
  assert.deepEqual(instance.calls.sourceModelSelect, [], `${label}: source model select must not be called`)
}

async function runMainScenario(root) {
  const socketPath = path.join(root, 'cut.sock')
  const discoveryFile = path.join(root, 'cut-discovery.json')
  const token = 'cut-main-token'
  let capturedStdout = ''
  let capturedStderr = ''
  const originalStdoutWrite = process.stdout.write
  const originalStderrWrite = process.stderr.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  process.stderr.write = function (chunk) {
    capturedStderr += String(chunk)
    return true
  }
  const instance = createCutMock()
  const peers = []
  try {
    apply(instance.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['session-cut'])
    assert.deepEqual(initialized.negotiatedFeatures, ['session-cut'])
    assert.deepEqual(initialized.features['session-cut'], {
      version: 1,
      state: 'ready',
      methods: ['sessions.cut'],
      services: ['sessions', 'agents', 'sessionPersistence'],
      servicesAvailable: true,
    })
    const subscribed = await peer.request('subscribe', {
      sessions: ['*'],
      channels: ['session-meta'],
    })
    assert.deepEqual(subscribed.result.channels, ['session-meta'])

    // ── fork from msg-2: inclusive boundary inside an open turn ─────────────
    const forkBefore = sourceSnapshot(instance.sourceSession)
    const forked = await peer.request('sessions.cut', {
      sessionId: 'session-a',
      mode: 'fork',
      messageId: 'msg-2',
    })
    assert.equal(Object.hasOwn(forked, 'error'), false, `fork failed: ${JSON.stringify(forked.error)}`)
    assert.match(forked.result.sessionId, UUID_V4)
    assert.notEqual(forked.result.sessionId, 'session-a')
    assert.equal(forked.result.parentSessionId, 'session-a')
    assert.equal(forked.result.title, 'Source title (fork)')
    assert.equal(forked.result.cwd, '/work')
    assert.equal(Object.hasOwn(forked.result, 'prompt'), false, 'fork must not return prompt')
    assert.equal(instance.calls.creates.length, 1)
    const forkOptions = instance.calls.creates[0]
    assert.equal(forkOptions.sessionId, forked.result.sessionId)
    assert.deepEqual(forkOptions.meta, {
      cwd: '/work',
      parentSession: 'session-a',
      isSeeded: true,
      agentPreset: 'coder',
    })
    assert.deepEqual(forkOptions.agentOptions, instance.route)
    assert.equal(forkOptions.inheritedEventCount, 6)
    assert.equal(forkOptions.seed.length, 6)
    assert.deepEqual(forkOptions.seed.map(event => event.seq), [0, 1, 2, 3, 4, 5])
    assert.equal(forkOptions.seed.at(-1).data.id, 'msg-2')
    const forkChild = instance.calls.createdChildren[0]
    assert.equal(forkChild.id, forked.result.sessionId)
    assert.equal(forkChild.header.version, 4)
    assert.equal(forkChild.header.id, forked.result.sessionId)
    assert.equal(forkChild.header.cwd, '/work')
    assert.equal(forkChild.header.parentSession, 'session-a')
    assert.equal(forkChild.header.isSeeded, true)
    assert.equal(forkChild.header.agentPreset, 'coder')
    assert.equal(forkChild.inheritedEventCount, 6)
    assert.deepEqual(forkChild.events.slice(0, 6), instance.sourceEvents.slice(0, 6))
    assert.deepEqual(forkChild.events[6], {
      type: 'session/end-seed',
      seq: 6,
      time: 4000,
      data: { inherited: true },
    })
    const forkClosers = forkChild.events.slice(7, 11)
    assert.deepEqual(
      forkClosers.map(event => event.type),
      ['tool/result', 'tool/result', 'step/end', 'turn/end'],
    )
    assert.equal(forkClosers.every(event => event.seq >= forkChild.inheritedEventCount), true)
    assert.equal(forkClosers[0].seq, 7)
    assert.equal(forkClosers[0].surfaceOp, 'append')
    assert.deepEqual(forkClosers[0].sourceEventSeqs, [4])
    assert.equal(forkClosers[0].data.turn, 0)
    assert.equal(forkClosers[0].data.step, 1)
    assert.equal(forkClosers[0].data.message.role, 'tool')
    assert.equal(forkClosers[0].data.message.toolCallId, 'call-1')
    assert.equal(forkClosers[0].data.message.isError, true)
    assert.deepEqual(forkClosers[0].data.message.source, { kind: 'tool', callId: 'call-1' })
    assert.equal(forkClosers[0].data.message.id, 'interrupted-tool-result-call-1-7')
    assert.equal(forkClosers[0].data.error.code, 'TOOL_OUTCOME_UNKNOWN')
    assert.match(forkClosers[0].data.message.content[0].text, /interrupted/iu)
    assert.equal(forkClosers[1].seq, 8)
    assert.equal(Object.hasOwn(forkClosers[1], 'sourceEventSeqs'), false)
    assert.equal(forkClosers[1].data.turn, 0)
    assert.equal(forkClosers[1].data.step, 1)
    assert.equal(forkClosers[1].data.message.toolCallId, 'call-2')
    assert.equal(forkClosers[1].data.message.isError, true)
    assert.deepEqual(forkClosers[1].data.message.source, { kind: 'tool', callId: 'call-2' })
    assert.equal(forkClosers[1].data.message.id, 'interrupted-tool-result-call-2-8')
    assert.equal(forkClosers[1].data.error.code, 'TOOL_NOT_STARTED')
    assert.match(forkClosers[1].data.message.content[0].text, /before the Harness recorded/iu)
    assert.deepEqual(forkClosers[2].data, { turn: 0, step: 1 })
    assert.deepEqual(forkClosers[3].data, {
      turn: 0,
      reason: { kind: 'aborted', reason: { kind: 'user' } },
    })
    assert.deepEqual(forkChild.events[11], {
      type: 'session/title',
      seq: 11,
      time: 5000 + 11,
      data: { title: 'Source title (fork)', messageSeqs: [], source: { kind: 'user' } },
    })
    assert.equal(instance.calls.sessionTitleGet.includes('session-a'), true)
    assert.deepEqual(instance.calls.sessionTitleRename, [])
    assert.deepEqual(instance.calls.childModelSelect[0], {
      sessionId: forked.result.sessionId,
      route: instance.route,
    })
    assert.deepEqual(instance.calls.childInboxClear, [], 'fork must not clear child inbox')
    assert.deepEqual(instance.calls.workspaceAttach, [['/work', forked.result.sessionId]])
    assert.deepEqual(instance.calls.order, [
      ['create', forked.result.sessionId],
      ['flush', forked.result.sessionId],
      ['dispose', forked.result.sessionId],
    ])
    assertSourceUntouched(instance, forkBefore, 'fork')
    const forkId = forked.result.sessionId

    // ── rewind to msg-3: drop its whole turn and restore prompt ─────────────
    const rewindBefore = sourceSnapshot(instance.sourceSession)
    const rewound = await peer.request('sessions.cut', {
      sessionId: 'session-a',
      mode: 'rewind',
      messageId: 'msg-3',
    })
    assert.equal(Object.hasOwn(rewound, 'error'), false, `rewind failed: ${JSON.stringify(rewound.error)}`)
    assert.match(rewound.result.sessionId, UUID_V4)
    assert.notEqual(rewound.result.sessionId, forkId)
    assert.equal(rewound.result.parentSessionId, 'session-a')
    assert.equal(rewound.result.title, 'Source title (rewind)')
    assert.equal(rewound.result.cwd, '/work')
    assert.equal(rewound.result.prompt, 'Second prompt')
    assert.equal(instance.calls.creates.length, 2)
    const rewindOptions = instance.calls.creates[1]
    assert.equal(rewindOptions.inheritedEventCount, 8)
    assert.equal(rewindOptions.seed.length, 8)
    assert.deepEqual(rewindOptions.seed.map(event => event.seq), [0, 1, 2, 3, 4, 5, 6, 7])
    assert.equal(rewindOptions.seed.at(-1).type, 'turn/end')
    assert.equal(rewindOptions.seed.at(-1).data.turn, 0)
    assert.deepEqual(rewindOptions.meta, {
      cwd: '/work',
      parentSession: 'session-a',
      isSeeded: true,
      agentPreset: 'coder',
    })
    const rewindChild = instance.calls.createdChildren[1]
    assert.equal(rewindChild.id, rewound.result.sessionId)
    assert.equal(rewindChild.inheritedEventCount, 8)
    assert.deepEqual(rewindChild.events.slice(0, 8), instance.sourceEvents.slice(0, 8))
    assert.deepEqual(
      rewindChild.events.slice(8).map(event => event.type),
      ['session/end-seed', 'session/title'],
      'closed rewind seed needs no closers',
    )
    assert.deepEqual(rewindChild.events.at(-1).data, {
      title: 'Source title (rewind)',
      messageSeqs: [],
      source: { kind: 'user' },
    })
    assert.deepEqual(instance.calls.childModelSelect.at(-1), {
      sessionId: rewound.result.sessionId,
      route: instance.route,
    })
    assert.deepEqual(instance.calls.childInboxClear, [rewound.result.sessionId])
    assert.deepEqual(instance.calls.workspaceAttach.at(-1), ['/work', rewound.result.sessionId])
    assert.deepEqual(instance.calls.order.slice(-3), [
      ['create', rewound.result.sessionId],
      ['flush', rewound.result.sessionId],
      ['dispose', rewound.result.sessionId],
    ])
    assertSourceUntouched(instance, rewindBefore, 'rewind')
    const rewindId = rewound.result.sessionId

    // ── fork-session: whole log, no prompt, closed tail ─────────────────────
    const forkSessionBefore = sourceSnapshot(instance.sourceSession)
    const forkedSession = await peer.request('sessions.cut', {
      sessionId: 'session-a',
      mode: 'fork-session',
    })
    assert.equal(Object.hasOwn(forkedSession, 'error'), false, JSON.stringify(forkedSession.error))
    assert.match(forkedSession.result.sessionId, UUID_V4)
    assert.notEqual(forkedSession.result.sessionId, forkId)
    assert.notEqual(forkedSession.result.sessionId, rewindId)
    assert.equal(forkedSession.result.parentSessionId, 'session-a')
    assert.equal(forkedSession.result.title, 'Fork: Source title')
    assert.equal(forkedSession.result.cwd, '/work')
    assert.equal(Object.hasOwn(forkedSession.result, 'prompt'), false)
    assert.equal(instance.calls.creates.length, 3)
    const forkSessionOptions = instance.calls.creates[2]
    assert.equal(forkSessionOptions.inheritedEventCount, 16)
    assert.equal(forkSessionOptions.seed.length, 16)
    assert.deepEqual(forkSessionOptions.seed.map(event => event.seq), Array.from({ length: 16 }, (_, index) => index))
    assert.deepEqual(forkSessionOptions.meta, {
      cwd: '/work',
      parentSession: 'session-a',
      isSeeded: true,
      agentPreset: 'coder',
    })
    const forkSessionChild = instance.calls.createdChildren[2]
    assert.equal(forkSessionChild.inheritedEventCount, 16)
    assert.deepEqual(forkSessionChild.events.slice(0, 16), instance.sourceEvents)
    assert.deepEqual(
      forkSessionChild.events.slice(16).map(event => event.type),
      ['session/end-seed', 'session/title'],
      'closed fork-session needs no closers',
    )
    assert.deepEqual(instance.calls.childInboxClear, [rewindId], 'fork-session must not clear inbox')
    assert.deepEqual(instance.calls.workspaceAttach.at(-1), ['/work', forkedSession.result.sessionId])
    assertSourceUntouched(instance, forkSessionBefore, 'fork-session')
    const forkSessionId = forkedSession.result.sessionId

    // ── first-turn rewind rejected ──────────────────────────────────────────
    const firstBefore = sourceSnapshot(instance.sourceSession)
    const firstError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'rewind', messageId: 'msg-1' }),
      -32007,
      'rewind first turn',
    )
    assert.equal(firstError.data?.code, 'REWIND_FIRST_TURN')
    assert.equal(firstError.data?.sessionId, 'session-a')
    assert.equal(firstError.data?.messageId, 'msg-1')
    assert.equal(instance.calls.creates.length, 3)
    assertSourceUntouched(instance, firstBefore, 'first-turn rewind')

    // ── missing message ─────────────────────────────────────────────────────
    const missingError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork', messageId: 'missing-msg' }),
      -32005,
      'fork missing message',
    )
    assert.equal(missingError.data?.code, 'MESSAGE_NOT_FOUND')
    assert.equal(missingError.data?.sessionId, 'session-a')
    assert.equal(missingError.data?.messageId, 'missing-msg')
    assert.equal(instance.calls.creates.length, 3)

    // ── busy source rejects without cancelling/mutating source ───────────────
    instance.sourceAgent.status = 'running'
    const busyBefore = sourceSnapshot(instance.sourceSession)
    const busyError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32007,
      'busy source',
    )
    assert.equal(busyError.data?.code, 'SESSION_BUSY')
    assert.equal(instance.calls.creates.length, 3)
    assertSourceUntouched(instance, busyBefore, 'busy source')
    assert.equal(instance.sourceAgent.status, 'running')
    assert.equal(instance.calls.sourceCancel.length, 0)
    instance.sourceAgent.status = 'idle'

    // ── active compaction is guarded as busy ────────────────────────────────
    const compactionEvent = {
      type: 'compaction/start',
      seq: 16,
      time: 1160,
      data: { compactionId: 'cmp-active' },
    }
    instance.sourceSession.events.push(compactionEvent)
    instance.sourceSession.seq = 17
    const compactionBefore = sourceSnapshot(instance.sourceSession)
    const compactionError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32007,
      'active compaction',
    )
    assert.equal(compactionError.data?.code, 'SESSION_BUSY')
    assert.equal(compactionError.data?.reason, 'compaction')
    assert.equal(compactionError.data?.compactionId, 'cmp-active')
    assert.equal(instance.calls.creates.length, 3)
    assertSourceUntouched(
      {
        ...instance,
        sourceSession: {
          ...instance.sourceSession,
          events: instance.sourceSession.events,
          seq: instance.sourceSession.seq,
        },
      },
      compactionBefore,
      'active compaction',
    )
    instance.sourceSession.events.pop()
    instance.sourceSession.seq = 16

    // ── cold/missing live session distinction ───────────────────────────────
    const coldError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-cold', mode: 'fork-session' }),
      -32005,
      'cold source session',
    )
    assert.equal(coldError.data?.code, 'SESSION_NOT_LIVE')
    assert.equal(coldError.data?.sessionId, 'session-cold')
    const notFoundError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-missing', mode: 'fork-session' }),
      -32005,
      'missing source session',
    )
    assert.equal(notFoundError.data?.code, 'SESSION_NOT_FOUND')
    assert.equal(notFoundError.data?.sessionId, 'session-missing')

    // ── parameter validation ────────────────────────────────────────────────
    const validationCases = [
      [{ mode: 'fork-session' }, 'sessionId'],
      [{ sessionId: '', mode: 'fork-session' }, 'sessionId'],
      [{ sessionId: 'session-a' }, 'mode'],
      [{ sessionId: 'session-a', mode: 'cancel' }, 'mode'],
      [{ sessionId: 'session-a', mode: 'fork' }, 'messageId'],
      [{ sessionId: 'session-a', mode: 'rewind' }, 'messageId'],
      [{ sessionId: 'session-a', mode: 'fork', messageId: 42 }, 'messageId'],
      [{ sessionId: 'session-a', mode: 'fork-session', messageId: 'msg-1' }, 'messageId'],
    ]
    for (const [params, field] of validationCases) {
      const error = assertRpcError(await peer.request('sessions.cut', params), -32602, `invalid ${field}`)
      assert.equal(error.data?.code, 'INVALID_PARAMS')
      assert.equal(error.data?.field, field)
    }
    const nonObject = assertRpcError(await peer.request('sessions.cut', 'not-an-object'), -32602, 'invalid params shape')
    assert.equal(nonObject.data?.code, 'INVALID_PARAMS')
    assert.equal(instance.calls.creates.length, 3)

    // ── internal create/flush/dispose failures are typed and checked ─────────
    const failureBefore = sourceSnapshot(instance.sourceSession)
    instance.fail.flush = true
    const flushError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32603,
      'flush failure',
    )
    assert.equal(flushError.data?.code, 'SESSION_CUT_FAILED')
    assert.equal(flushError.message, 'flush exploded')
    assert.equal(instance.calls.flush.length, 4)
    assert.equal(instance.calls.dispose.length, 4, 'dispose must run after a failed flush')
    assertSourceUntouched(instance, failureBefore, 'flush failure')
    instance.fail.flush = false

    instance.fail.dispose = true
    const disposeError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32603,
      'dispose failure',
    )
    assert.equal(disposeError.data?.code, 'SESSION_CUT_FAILED')
    assert.equal(disposeError.message, 'dispose exploded')
    assert.equal(instance.calls.flush.length, 5)
    assert.equal(instance.calls.dispose.length, 5)
    assertSourceUntouched(instance, failureBefore, 'dispose failure')
    instance.fail.dispose = false

    instance.fail.create = true
    const createError = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32603,
      'create failure',
    )
    assert.equal(createError.data?.code, 'SESSION_CUT_FAILED')
    assert.equal(createError.message, 'create exploded')
    assert.equal(instance.calls.creates.length, 6)
    assertSourceUntouched(instance, failureBefore, 'create failure')
    instance.fail.create = false

    // ── disposed notifications suppressed for internally created cut children ─
    await sleep(40)
    const allCutChildIds = instance.calls.createdChildren.map(child => child.id)
    assert.equal(allCutChildIds.length, 5)
    assert.equal(new Set(allCutChildIds).size, allCutChildIds.length, 'cut child ids must be unique')
    for (const childId of allCutChildIds) {
      assert.equal(
        peer.countNotifications('sessions/updated', params => (
          params.kind === 'disposed' && params.sessionId === childId
        )),
        0,
        `no disposed notification for cut child ${childId}`,
      )
    }
    // Ordinary external disposal still broadcasts.
    instance.emit('session/disposed', {
      id: 'external-session',
      header: { version: 4, id: 'external-session' },
    })
    await sleep(40)
    assert.equal(
      peer.countNotifications('sessions/updated', params => (
        params.kind === 'disposed' && params.sessionId === 'external-session'
      )) >= 1,
      true,
      'non-cut session disposal must still broadcast',
    )
    assertSourceUntouched(instance, failureBefore, 'after all cuts')

    await instance.dispose()
    await peer.waitClose()
    await assert.rejects(access(socketPath), error => error.code === 'ENOENT')
    await assert.rejects(access(discoveryFile), error => error.code === 'ENOENT')
  } finally {
    process.stdout.write = originalStdoutWrite
    process.stderr.write = originalStderrWrite
    for (const peer of peers) {
      try {
        peer.close()
      } catch {
        // Already closed.
      }
    }
    await instance.dispose().catch(() => {})
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
  assert.equal(capturedStderr, '', 'plugin must not write stderr')
}

async function runOpenTurnForkSessionScenario(root) {
  const socketPath = path.join(root, 'open-fork.sock')
  const discoveryFile = path.join(root, 'open-fork-discovery.json')
  const token = 'cut-open-token'
  let capturedStdout = ''
  let capturedStderr = ''
  const originalStdoutWrite = process.stdout.write
  const originalStderrWrite = process.stderr.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  process.stderr.write = function (chunk) {
    capturedStderr += String(chunk)
    return true
  }
  const events = [
    { type: 'turn/start', seq: 0, time: 1000, data: { turn: 0 } },
    {
      type: 'user/message', seq: 1, time: 1010,
      data: {
        id: 'msg-open', role: 'user',
        content: [{ type: 'text', text: 'Open prompt' }],
        source: { kind: 'user' },
      },
    },
    { type: 'step/start', seq: 2, time: 1020, data: { turn: 0, step: 1 } },
    {
      type: 'assistant/message', seq: 3, time: 1030,
      data: {
        turn: 0, step: 1,
        message: {
          id: 'asst-open', role: 'assistant',
          content: [{ type: 'tool-call', id: 'call-open', name: 'bash', arguments: {} }],
        },
        stream: [],
      },
    },
    {
      type: 'tool/call', seq: 4, time: 1040,
      data: { turn: 0, step: 1, callId: 'call-open', name: 'bash', arguments: {} },
    },
  ]
  const instance = createCutMock({ events })
  const peers = []
  try {
    apply(instance.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    await initializePeer(peer, token, ['session-cut'])
    const before = sourceSnapshot(instance.sourceSession)
    const response = await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' })
    assert.equal(Object.hasOwn(response, 'error'), false, JSON.stringify(response.error))
    assert.match(response.result.title, /^Fork: /u)
    assert.equal(Object.hasOwn(response.result, 'prompt'), false)
    const options = instance.calls.creates[0]
    assert.equal(options.seed.length, 5)
    assert.equal(options.inheritedEventCount, 5)
    const child = instance.calls.createdChildren[0]
    assert.deepEqual(
      child.events.slice(5).map(event => event.type),
      ['session/end-seed', 'tool/result', 'step/end', 'turn/end', 'session/title'],
    )
    const toolResult = child.events[6]
    assert.equal(toolResult.seq, 6)
    assert.equal(toolResult.data.message.toolCallId, 'call-open')
    assert.equal(toolResult.data.error.code, 'TOOL_OUTCOME_UNKNOWN')
    assert.deepEqual(toolResult.sourceEventSeqs, [4])
    assert.deepEqual(child.events[8].data, {
      turn: 0,
      reason: { kind: 'aborted', reason: { kind: 'user' } },
    })
    assertSourceUntouched(instance, before, 'open-turn fork-session')
    await instance.dispose()
    await peer.waitClose()
  } finally {
    process.stdout.write = originalStdoutWrite
    process.stderr.write = originalStderrWrite
    for (const peer of peers) {
      try {
        peer.close()
      } catch {
        // Already closed.
      }
    }
    await instance.dispose().catch(() => {})
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
  assert.equal(capturedStderr, '', 'plugin must not write stderr')
}

async function runUnclosableOpenTurnScenario(root) {
  const socketPath = path.join(root, 'unclosable.sock')
  const discoveryFile = path.join(root, 'unclosable-discovery.json')
  const token = 'cut-unclosable-token'
  let capturedStdout = ''
  let capturedStderr = ''
  const originalStdoutWrite = process.stdout.write
  const originalStderrWrite = process.stderr.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  process.stderr.write = function (chunk) {
    capturedStderr += String(chunk)
    return true
  }
  const events = [
    { type: 'turn/start', seq: 0, time: 1000, data: { turn: 'bad-turn' } },
    {
      type: 'user/message', seq: 1, time: 1010,
      data: {
        id: 'msg-bad', role: 'user',
        content: [{ type: 'text', text: 'Bad open prompt' }],
        source: { kind: 'user' },
      },
    },
  ]
  const instance = createCutMock({ events })
  const peers = []
  try {
    apply(instance.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    await initializePeer(peer, token, ['session-cut'])
    const before = sourceSnapshot(instance.sourceSession)
    const error = assertRpcError(
      await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' }),
      -32007,
      'unclosable open turn',
    )
    assert.equal(error.data?.code, 'OPEN_TURN')
    assert.equal(instance.calls.creates.length, 0)
    assertSourceUntouched(instance, before, 'unclosable open turn')
    await instance.dispose()
    await peer.waitClose()
  } finally {
    process.stdout.write = originalStdoutWrite
    process.stderr.write = originalStderrWrite
    for (const peer of peers) {
      try {
        peer.close()
      } catch {
        // Already closed.
      }
    }
    await instance.dispose().catch(() => {})
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
  assert.equal(capturedStderr, '', 'plugin must not write stderr')
}

async function runAbsentWorkspaceScenario(root) {
  const socketPath = path.join(root, 'no-workspace.sock')
  const discoveryFile = path.join(root, 'no-workspace-discovery.json')
  const token = 'cut-no-workspace-token'
  let capturedStdout = ''
  let capturedStderr = ''
  const originalStdoutWrite = process.stdout.write
  const originalStderrWrite = process.stderr.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  process.stderr.write = function (chunk) {
    capturedStderr += String(chunk)
    return true
  }
  const instance = createCutMock({ includeWorkspace: false, includeSessionTitle: false })
  const peers = []
  try {
    apply(instance.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    await initializePeer(peer, token, ['session-cut'])
    const before = sourceSnapshot(instance.sourceSession)
    const response = await peer.request('sessions.cut', {
      sessionId: 'session-a',
      mode: 'fork-session',
    })
    assert.equal(Object.hasOwn(response, 'error'), false, JSON.stringify(response.error))
    assert.deepEqual(instance.calls.workspaceAttach, [])
    assert.equal(instance.calls.workspaceResolve.length, 0)
    assert.deepEqual(instance.calls.order, [
      ['create', response.result.sessionId],
      ['flush', response.result.sessionId],
      ['dispose', response.result.sessionId],
    ])
    assertSourceUntouched(instance, before, 'absent workspace')
    await instance.dispose()
    await peer.waitClose()
  } finally {
    process.stdout.write = originalStdoutWrite
    process.stderr.write = originalStderrWrite
    for (const peer of peers) {
      try {
        peer.close()
      } catch {
        // Already closed.
      }
    }
    await instance.dispose().catch(() => {})
  }
  assert.equal(capturedStdout, '', 'plugin must not write stdout')
  assert.equal(capturedStderr, '', 'plugin must not write stderr')
}

async function runUnavailableScenario(root, name, buildServices, expectedServices) {
  const socketPath = path.join(root, `cut-${name}.sock`)
  const discoveryFile = path.join(root, `cut-${name}-discovery.json`)
  const token = `cut-${name}-token`
  let capturedStdout = ''
  let capturedStderr = ''
  const originalStdoutWrite = process.stdout.write
  const originalStderrWrite = process.stderr.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  process.stderr.write = function (chunk) {
    capturedStderr += String(chunk)
    return true
  }
  const mock = createMockCtx(buildServices())
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token)
    assert.equal(initialized.features['session-cut'].state, 'ready')
    assert.deepEqual(initialized.features['session-cut'].methods, ['sessions.cut'])
    assert.deepEqual(initialized.features['session-cut'].services, [
      'sessions', 'agents', 'sessionPersistence',
    ])
    assert.equal(initialized.features['session-cut'].servicesAvailable, false, `${name} servicesAvailable`)
    const response = await peer.request('sessions.cut', {
      sessionId: 'session-a',
      mode: 'fork-session',
    })
    const error = assertRpcError(response, -32003, `${name} sessions.cut unavailable`)
    assert.equal(error.data?.code, 'FEATURE_UNAVAILABLE')
    assert.equal(error.data?.feature, 'session-cut')
    assert.deepEqual(error.data?.services, expectedServices)
    assert.equal(error.message, 'Feature unavailable: session-cut')
    await mock.dispose()
    await peer.waitClose()
    await assert.rejects(access(socketPath), error => error.code === 'ENOENT')
    await assert.rejects(access(discoveryFile), error => error.code === 'ENOENT')
  } finally {
    process.stdout.write = originalStdoutWrite
    process.stderr.write = originalStderrWrite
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
  assert.equal(capturedStderr, '', 'plugin must not write stderr')
}

const root = await mkdtemp(path.join(os.tmpdir(), 'dsh-acp-completion-cut-'))
try {
  await runMainScenario(root)
  await runOpenTurnForkSessionScenario(root)
  await runUnclosableOpenTurnScenario(root)
  await runAbsentWorkspaceScenario(root)
  await runUnavailableScenario(root, 'no-services', () => ({
    acpAppStartup: { accepted: true },
  }), ['sessions', 'agents', 'sessionPersistence'])
  await runUnavailableScenario(root, 'sessions-no-flush', () => ({
    acpAppStartup: { accepted: true },
    sessions: { get: () => undefined },
    agents: { get: () => undefined, create: async () => { throw new Error('unused') } },
    sessionPersistence: { stat: async () => undefined },
  }), ['sessions'])
  await runUnavailableScenario(root, 'agents-no-create', () => ({
    acpAppStartup: { accepted: true },
    sessions: { get: () => undefined, flush: async () => true },
    agents: { get: () => undefined },
    sessionPersistence: { stat: async () => undefined },
  }), ['agents'])
  await runUnavailableScenario(root, 'persistence-empty', () => ({
    acpAppStartup: { accepted: true },
    sessions: { get: () => undefined, flush: async () => true },
    agents: { get: () => undefined, create: async () => { throw new Error('unused') } },
    sessionPersistence: {},
  }), ['sessionPersistence'])
  console.log('dsh-acp-completion session-cut: PASS (fork boundary/closers, rewind prompt/drop, fork-session closed/open, source immutable, errors/validation, services, flush-dispose, disposed suppression, workspace attach, stdout/stderr silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
