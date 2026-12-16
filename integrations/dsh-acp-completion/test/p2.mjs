/**
 * Local P2 smoke test for the DSH ACP-completion sideband plugin.
 *
 * Runs against a dependency-free mock Cordis ctx (no DSH process, no profile)
 * and covers goals (state/control/events/errors/projection/absent), plan mode
 * (get/set/pending/notifications/projection/resync/errors/absent), and
 * queue/steer (list/submit queue+steer/update edit/remove/steer/clear/events/
 * errors/absent), stdout silence, and ctx.effect listener cleanup.
 *
 * Run with Node 22+: node integrations/dsh-acp-completion/test/p2.mjs
 */

import assert from 'node:assert/strict'
import { access, mkdtemp, readFile, rm, stat } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { apply } from '../index.js'

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

const PLUGIN_EVENTS = [
  'agent/assistant-stream',
  'session/event',
  'subagent/start',
  'subagent/end',
  'agent/created',
  'agent/disposed',
  'agent/status',
  'agent/error',
  'session/created',
  'session/disposed',
  'session/flush',
  'llm/stream',
  'commands/change',
  'permission-presets/catalog-changed',
  'user-questions/request',
  'approval/request',
  'goal/changed',
  'goal/activation-changed',
  'agent/inbox/inserted',
  'agent/inbox/claimed',
  'agent/inbox/discarded',
]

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

  async notify(method, params) {
    this.socket.write(`${JSON.stringify({ jsonrpc: '2.0', method, ...(params === undefined ? {} : { params }) })}\n`)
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

function assertRpcError(response, code, label) {
  assert.equal(Object.hasOwn(response, 'error'), true, `${label}: expected error response`)
  assert.equal(response.error.code, code, `${label}: error code (${JSON.stringify(response.error)})`)
  return response.error
}

async function initializePeer(peer, token, requestedFeatures) {
  const response = await peer.request('initialize', {
    protocolVersion: 1,
    auth: { scheme: 'bearer', token },
    client: { name: 'crush-p2-test', version: '0.0.0' },
    ...(requestedFeatures === undefined ? {} : { requestedFeatures }),
  })
  assert.equal(Object.hasOwn(response, 'error'), false, `initialize failed: ${JSON.stringify(response.error)}`)
  return response.result
}

function codedError(message, code, name = 'Error') {
  const error = new Error(message)
  error.name = name
  error.code = code
  return error
}

function goalError(message, code) {
  return codedError(message, code, 'GoalError')
}

function makeSession(id, headerInput = {}, events = []) {
  const header = { version: 4, id, createdAt: 1000, cwd: '/work', isSeeded: false, ...headerInput }
  return {
    id,
    header,
    events,
    seq: events.reduce((max, event) => Math.max(max, (event.seq ?? -1) + 1), 0),
    inheritedEventCount: 0,
    snapshotEvents() {
      return this.events
    },
  }
}

function createGoalsMock() {
  const calls = {
    goals: [],
    commands: [],
    forceAgentNotLive: false,
  }
  const state = new Map()
  let goalCounter = 0
  let commandCounter = 0
  let clock = 10000
  const nextTime = () => {
    clock += 1
    return clock
  }
  let mock
  const appendEvent = (session, type, data, time) => {
    const seq = session.events.reduce((max, event) => Math.max(max, (event.seq ?? -1) + 1), 0)
    const event = { type, seq, time: time ?? nextTime(), data }
    session.events.push(event)
    session.seq = Math.max(session.seq ?? 0, seq + 1)
    if (mock !== undefined) mock.emit('session/event', session, event)
    return event
  }
  const sessionA = makeSession('session-a')
  const sessionProj = makeSession('session-proj', { createdAt: 1500 })
  const agentsMap = new Map()
  const sessionsMap = new Map([
    ['session-a', sessionA],
    ['session-proj', sessionProj],
  ])
  const agentA = {
    id: 'session-a',
    session: sessionA,
    status: 'idle',
    inbox: { nextTurn: [], nextStep: [] },
  }
  agentsMap.set('session-a', agentA)
  const projections = new Map([
    ['session-proj', {
      goal: {
        id: 'goal-proj',
        revision: 2,
        objective: 'Projected goal',
        phase: 'active',
        maxGoalRounds: 8,
      },
      roundsStarted: 1,
      createdAt: 100,
      updatedAt: 200,
    }],
  ])
  const viewOf = (sessionId, entry) => {
    if (entry === undefined || entry.goal === undefined) return undefined
    return {
      ...entry.goal,
      ...(entry.goal.blockedReason === undefined ? {} : { blockedReason: { ...entry.goal.blockedReason } }),
      roundsStarted: entry.roundsStarted,
      createdAt: entry.createdAt,
      updatedAt: entry.updatedAt,
      activation: entry.activation,
    }
  }
  const assertLive = agent => {
    if (calls.forceAgentNotLive || agentsMap.get(agent?.id) !== agent) {
      throw goalError(`agent "${agent?.id}" is not live in this registry`, 'GOAL_AGENT_NOT_LIVE')
    }
  }
  const expectCurrent = (sessionId, ref) => {
    const entry = state.get(sessionId)
    if (entry === undefined || entry.goal === undefined) {
      throw goalError('no current goal', 'GOAL_NOT_FOUND')
    }
    if (ref?.id !== entry.goal.id || ref?.revision !== entry.goal.revision) {
      throw goalError(
        `stale goal ref "${ref?.id}" revision ${ref?.revision}; current is "${entry.goal.id}" revision ${entry.goal.revision}`,
        'GOAL_STALE_REVISION',
      )
    }
    return entry
  }
  const emitChange = (agent, operation, ref, entry) => {
    const sessionId = agent.id
    const changedActivation = entry.previousActivation !== entry.activation
    const view = viewOf(sessionId, entry)
    if (mock !== undefined) {
      mock.emit('goal/changed', {
        agent,
        change: {
          operation,
          ref: { ...ref },
          ...(view === undefined ? {} : { goal: view }),
        },
      })
      if (changedActivation) {
        mock.emit('goal/activation-changed', {
          sessionId,
          ...(view === undefined ? {} : {
            goal: { id: view.id, revision: view.revision, activation: view.activation },
          }),
        })
      }
    }
  }
  const commitSnapshot = (agent, operation, goal, entry, extra = {}) => {
    const sessionId = agent.id
    const previousActivation = entry?.activation
    const nextEntry = {
      ...(entry ?? {}),
      goal: {
        ...goal,
        ...(goal.blockedReason === undefined ? {} : { blockedReason: { ...goal.blockedReason } }),
      },
      roundsStarted: extra.roundsStarted ?? entry?.roundsStarted ?? 0,
      createdAt: extra.createdAt ?? entry?.createdAt ?? nextTime(),
      updatedAt: extra.updatedAt ?? nextTime(),
      activation: extra.activation ?? entry?.activation ?? 'disarmed',
      previousActivation,
    }
    state.set(sessionId, nextEntry)
    const event = appendEvent(agent.session, 'goal/change', {
      kind: 'goal/change',
      version: 1,
      operation,
      goal: { ...nextEntry.goal },
      roundsStarted: nextEntry.roundsStarted,
      createdAt: nextEntry.createdAt,
      updatedAt: nextEntry.updatedAt,
    })
    const view = viewOf(sessionId, nextEntry)
    const ref = { id: view.id, revision: view.revision }
    emitChange(agent, operation, ref, nextEntry)
    return { view, event }
  }
  const clearGoal = (agent, ref, entry) => {
    const cleared = { id: entry.goal.id, revision: entry.goal.revision + 1 }
    const sessionId = agent.id
    const previousActivation = entry.activation
    state.set(sessionId, {
      goal: undefined,
      roundsStarted: 0,
      createdAt: undefined,
      updatedAt: undefined,
      activation: 'disarmed',
      previousActivation,
    })
    appendEvent(agent.session, 'goal/change', {
      kind: 'goal/change',
      version: 1,
      operation: 'clear',
      cleared: { ...cleared },
      clearedAt: nextTime(),
    })
    emitChange(agent, 'clear', cleared, state.get(sessionId))
    return cleared
  }
  const goals = {
    get(agent) {
      assertLive(agent)
      calls.goals.push(['get', agent.id])
      return viewOf(agent.id, state.get(agent.id))
    },
    create(agent, request) {
      assertLive(agent)
      calls.goals.push(['create', agent.id, request])
      if (typeof request?.objective !== 'string' || request.objective.trim() === '') {
        throw goalError('goal objective must be a non-empty string', 'GOAL_INVALID_OBJECTIVE')
      }
      if (request.maxGoalRounds !== undefined
        && (typeof request.maxGoalRounds !== 'number'
          || !Number.isSafeInteger(request.maxGoalRounds)
          || request.maxGoalRounds < 1)) {
        throw goalError('maxGoalRounds must be a positive safe integer', 'GOAL_INVALID_MAX_ROUNDS')
      }
      const current = state.get(agent.id)
      if (current?.goal !== undefined && current.goal.phase !== 'complete') {
        throw goalError(`goal "${current.goal.id}" already exists with phase "${current.goal.phase}"`, 'GOAL_ALREADY_EXISTS')
      }
      const now = nextTime()
      goalCounter += 1
      const goal = {
        id: `goal-${goalCounter}`,
        revision: 1,
        objective: request.objective.trim(),
        phase: 'active',
        maxGoalRounds: request.maxGoalRounds ?? 5,
      }
      return commitSnapshot(agent, 'create', goal, undefined, {
        roundsStarted: 0,
        createdAt: now,
        updatedAt: now,
        activation: 'armed',
      }).view
    },
    edit(agent, ref, request) {
      assertLive(agent)
      calls.goals.push(['edit', agent.id, ref, request])
      const entry = expectCurrent(agent.id, ref)
      if (request?.objective === undefined && request?.maxGoalRounds === undefined) {
        throw goalError('goal edit requires objective and/or maxGoalRounds', 'GOAL_INVALID_EDIT')
      }
      if (request.objective !== undefined
        && (typeof request.objective !== 'string' || request.objective.trim() === '')) {
        throw goalError('goal objective must be a non-empty string', 'GOAL_INVALID_OBJECTIVE')
      }
      if (request.maxGoalRounds !== undefined
        && (typeof request.maxGoalRounds !== 'number'
          || !Number.isSafeInteger(request.maxGoalRounds)
          || request.maxGoalRounds < 1)) {
        throw goalError('maxGoalRounds must be a positive safe integer', 'GOAL_INVALID_MAX_ROUNDS')
      }
      const goal = {
        ...entry.goal,
        revision: entry.goal.revision + 1,
        ...(request.objective === undefined ? {} : { objective: request.objective.trim() }),
        ...(request.maxGoalRounds === undefined ? {} : { maxGoalRounds: request.maxGoalRounds }),
      }
      return commitSnapshot(agent, 'edit', goal, entry).view
    },
    pause(agent, ref) {
      assertLive(agent)
      calls.goals.push(['pause', agent.id, ref])
      const entry = expectCurrent(agent.id, ref)
      if (entry.goal.phase !== 'active') {
        throw goalError(`cannot pause goal "${entry.goal.id}" from phase "${entry.goal.phase}"`, 'GOAL_INVALID_TRANSITION')
      }
      return commitSnapshot(agent, 'pause', {
        ...entry.goal,
        revision: entry.goal.revision + 1,
        phase: 'paused',
      }, entry, { activation: 'disarmed' }).view
    },
    resume(agent, ref) {
      assertLive(agent)
      calls.goals.push(['resume', agent.id, ref])
      const entry = expectCurrent(agent.id, ref)
      if (!['active', 'paused', 'blocked'].includes(entry.goal.phase)) {
        throw goalError(`cannot resume goal "${entry.goal.id}" from phase "${entry.goal.phase}"`, 'GOAL_INVALID_TRANSITION')
      }
      if (entry.goal.phase === 'active' && entry.activation === 'armed') {
        throw goalError(`goal "${entry.goal.id}" is already active and armed`, 'GOAL_INVALID_TRANSITION')
      }
      if (entry.roundsStarted >= entry.goal.maxGoalRounds) {
        throw goalError(`goal "${entry.goal.id}" exhausted goal rounds`, 'GOAL_INVALID_TRANSITION')
      }
      const goal = { ...entry.goal, revision: entry.goal.revision + 1, phase: 'active' }
      delete goal.blockedReason
      return commitSnapshot(agent, 'resume', goal, entry, { activation: 'armed' }).view
    },
    complete(agent, ref) {
      assertLive(agent)
      calls.goals.push(['complete', agent.id, ref])
      const entry = expectCurrent(agent.id, ref)
      if (!['active', 'paused', 'blocked'].includes(entry.goal.phase)) {
        throw goalError(`cannot complete goal "${entry.goal.id}" from phase "${entry.goal.phase}"`, 'GOAL_INVALID_TRANSITION')
      }
      const goal = { ...entry.goal, revision: entry.goal.revision + 1, phase: 'complete' }
      delete goal.blockedReason
      return commitSnapshot(agent, 'complete', goal, entry, { activation: 'disarmed' }).view
    },
    block(agent, ref, reason) {
      assertLive(agent)
      calls.goals.push(['block', agent.id, ref, reason])
      const entry = expectCurrent(agent.id, ref)
      if (entry.goal.phase !== 'active') {
        throw goalError(`cannot block goal "${entry.goal.id}" from phase "${entry.goal.phase}"`, 'GOAL_INVALID_TRANSITION')
      }
      if (typeof reason?.code !== 'string'
        || !/^[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/u.test(reason.code)
        || typeof reason?.message !== 'string'
        || reason.message.trim() === '') {
        throw goalError(
          'goal block reason requires a lower-kebab-case code and a non-empty message',
          'GOAL_INVALID_BLOCK_REASON',
        )
      }
      const goal = {
        ...entry.goal,
        revision: entry.goal.revision + 1,
        phase: 'blocked',
        blockedReason: { code: reason.code, message: reason.message.trim() },
      }
      return commitSnapshot(agent, 'block', goal, entry, { activation: 'disarmed' }).view
    },
    clear(agent, ref) {
      assertLive(agent)
      calls.goals.push(['clear', agent.id, ref])
      const entry = expectCurrent(agent.id, ref)
      return clearGoal(agent, ref, entry)
    },
    disarm(agent) {
      assertLive(agent)
      calls.goals.push(['disarm', agent.id])
      const entry = state.get(agent.id)
      if (entry?.goal === undefined) return undefined
      const previousActivation = entry.activation
      const next = { ...entry, activation: 'disarmed', previousActivation }
      state.set(agent.id, next)
      if (previousActivation !== 'disarmed' && mock !== undefined) {
        const view = viewOf(agent.id, next)
        mock.emit('goal/activation-changed', {
          sessionId: agent.id,
          goal: { id: view.id, revision: view.revision, activation: 'disarmed' },
        })
      }
      return viewOf(agent.id, next)
    },
  }
  const commands = {
    async execute(agent, line, attachments, signal) {
      calls.commands.push([agent.id, line, attachments, signal?.aborted === true])
      if (line.startsWith('/goal ')) {
        const objective = line.slice('/goal '.length).trim()
        goals.create(agent, { objective })
        return { commandId: `cmd-${++commandCounter}`, result: { kind: 'success', text: 'Goal created' } }
      }
      return { commandId: `cmd-${++commandCounter}`, result: { kind: 'error', text: 'unsupported' } }
    },
  }
  const services = {
    acpAppStartup: { accepted: true },
    agents: {
      get: id => agentsMap.get(id),
      list: () => [...agentsMap.values()],
    },
    sessions: {
      get: id => sessionsMap.get(id),
      list: () => [...sessionsMap.values()],
    },
    sessionProjections: {
      snapshot(session) {
        return {
          asOfSeq: Math.max(0, (session.seq ?? 0) - 1),
          values: { goal: projections.get(session.id) ?? null },
        }
      },
    },
    goals,
    commands,
  }
  mock = createMockCtx(services)
  return {
    mock,
    calls,
    agentA,
    sessionA,
    sessionProj,
    goals,
    appendEvent,
  }
}

async function runGoalsScenario(root) {
  const socketPath = path.join(root, 'goals.sock')
  const discoveryFile = path.join(root, 'goals-discovery.json')
  const token = 'goals-p2-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createGoalsMock()
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['goals', 'queue'])
    assert.deepEqual(initialized.negotiatedFeatures, ['goals', 'queue'])
    assert.equal(initialized.features.goals.state, 'ready')
    assert.equal(initialized.features.goals.servicesAvailable, true)
    assert.deepEqual(initialized.features.goals.methods, [
      'goals.get', 'goals.control', 'goals/update', 'goals/activation',
    ])
    assert.equal(initialized.features.queue.state, 'ready')
    assert.equal(initialized.features.queue.servicesAvailable, false, 'attachments is not mounted here')
    assert.deepEqual(initialized.features.queue.methods, [
      'queue.list', 'queue.submit', 'queue.update', 'queue.clear', 'queue/updated',
    ])

    const subscribed = await peer.request('subscribe', {
      sessions: ['*'],
      channels: ['goals'],
    })
    assert.deepEqual(subscribed.result.channels, ['goals'])

    // ── goals.get and create ────────────────────────────────────────────────
    const emptyGoal = await peer.request('goals.get', { sessionId: 'session-a' })
    assert.deepEqual(emptyGoal.result, { sessionId: 'session-a', goal: null })
    assertRpcError(await peer.request('goals.get', {}), -32602, 'goals.get missing sessionId')
    const missingLive = await peer.request('goals.get', { sessionId: 'missing-session' })
    const missingLiveError = assertRpcError(missingLive, -32005, 'goals.get non-live')
    assert.equal(missingLiveError.data?.code, 'SESSION_NOT_LIVE')

    feature.calls.forceAgentNotLive = true
    const agentNotLive = await peer.request('goals.get', { sessionId: 'session-a' })
    const agentNotLiveError = assertRpcError(agentNotLive, -32005, 'goals.get GOAL_AGENT_NOT_LIVE')
    assert.equal(agentNotLiveError.data?.code, 'GOAL_AGENT_NOT_LIVE')
    feature.calls.forceAgentNotLive = false

    const invalidObjective = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: '   ',
    })
    const invalidObjectiveError = assertRpcError(invalidObjective, -32602, 'goals.create invalid objective')
    assert.equal(invalidObjectiveError.data?.code, 'GOAL_INVALID_OBJECTIVE')
    const invalidRounds = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: 'Bad rounds',
      maxGoalRounds: 0,
    })
    assert.equal(
      assertRpcError(invalidRounds, -32602, 'goals.create invalid rounds').data?.code,
      'GOAL_INVALID_MAX_ROUNDS',
    )
    const badAction = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'explode',
    })
    assert.equal(assertRpcError(badAction, -32602, 'goals.control bad action').data?.code, 'INVALID_PARAMS')
    assertRpcError(
      await peer.request('goals.control', { sessionId: 'session-a', action: 'pause' }),
      -32602,
      'goals.control missing ref',
    )

    const created = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: 'Ship P2 goals',
      maxGoalRounds: 7,
    })
    assert.equal(Object.hasOwn(created, 'error'), false, JSON.stringify(created.error))
    const createdGoal = created.result.goal
    assert.equal(created.result.sessionId, 'session-a')
    assert.equal(created.result.action, 'create')
    assert.match(createdGoal.id, /^goal-/u)
    assert.equal(createdGoal.revision, 1)
    assert.equal(createdGoal.objective, 'Ship P2 goals')
    assert.equal(createdGoal.phase, 'active')
    assert.equal(createdGoal.activation, 'armed')
    assert.equal(createdGoal.roundsStarted, 0)
    assert.equal(createdGoal.maxGoalRounds, 7)
    assert.equal(typeof createdGoal.createdAt, 'number')
    assert.equal(typeof createdGoal.updatedAt, 'number')
    assert.deepEqual(created.result.ref, { id: createdGoal.id, revision: 1 })
    assert.equal(typeof created.result.seq, 'number')
    const createdNotification = await peer.waitNotification(
      'goals/update',
      params => params.sessionId === 'session-a' && params.goal?.id === createdGoal.id,
      'goals/update create',
    )
    assert.deepEqual(createdNotification.params.goal, createdGoal)
    assert.equal(createdNotification.params.operation, 'create')
    assert.equal(typeof createdNotification.params.seq, 'number')
    assert.equal(createdNotification.params.source, 'session/event')
    const createdActivation = await peer.waitNotification(
      'goals/activation',
      params => params.sessionId === 'session-a' && params.goal?.id === createdGoal.id,
      'goals/activation create',
    )
    assert.deepEqual(createdActivation.params.goal, {
      id: createdGoal.id,
      revision: 1,
      activation: 'armed',
    })
    await sleep(30)
    assert.equal(
      peer.countNotifications(
        'goals/update',
        params => params.sessionId === 'session-a' && params.goal?.id === createdGoal.id,
      ),
      1,
      'session/event + goal/changed + activation-changed must dedupe to one goals/update',
    )
    assert.equal(
      peer.countNotifications(
        'goals/activation',
        params => params.sessionId === 'session-a' && params.goal?.id === createdGoal.id,
      ),
      1,
    )

    const fetched = await peer.request('goals.get', { sessionId: 'session-a' })
    assert.deepEqual(fetched.result.goal, createdGoal)
    assert.equal(typeof fetched.result.seq, 'number')

    const alreadyExists = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: 'Another',
    })
    assert.equal(
      assertRpcError(alreadyExists, -32007, 'goals.create already exists').data?.code,
      'GOAL_ALREADY_EXISTS',
    )

    // ── edit/pause/resume/block/complete with CAS refs ──────────────────────
    const stale = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'edit',
      ref: { id: createdGoal.id, revision: 99 },
      objective: 'Stale edit',
    })
    const staleError = assertRpcError(stale, -32004, 'goals.edit stale revision')
    assert.equal(staleError.data?.code, 'GOAL_STALE_REVISION')

    const edited = await peer.request('goals/control', {
      sessionId: 'session-a',
      action: 'edit',
      ref: { id: createdGoal.id, revision: 1 },
      objective: 'Ship P2 goals and queue',
      maxGoalRounds: 9,
    })
    assert.equal(edited.result.goal.revision, 2)
    assert.equal(edited.result.goal.objective, 'Ship P2 goals and queue')
    assert.equal(edited.result.goal.maxGoalRounds, 9)
    assert.equal(edited.result.goal.phase, 'active')
    assert.equal(edited.result.goal.activation, 'armed')
    const editedNotification = await peer.waitNotification(
      'goals/update',
      params => params.sessionId === 'session-a' && params.goal?.revision === 2,
      'goals/update edit',
    )
    assert.equal(editedNotification.params.operation, 'edit')
    assert.equal(editedNotification.params.goal.objective, 'Ship P2 goals and queue')

    const invalidEdit = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'edit',
      ref: { id: createdGoal.id, revision: 2 },
    })
    assert.equal(assertRpcError(invalidEdit, -32602, 'goals.edit empty').data?.code, 'GOAL_INVALID_EDIT')

    const paused = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'pause',
      ref: { id: createdGoal.id, revision: 2 },
    })
    assert.equal(paused.result.goal.phase, 'paused')
    assert.equal(paused.result.goal.activation, 'disarmed')
    assert.equal(paused.result.goal.revision, 3)
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'pause' && params.goal?.revision === 3,
      'goals/update pause',
    )
    const pausedAgain = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'pause',
      ref: { id: createdGoal.id, revision: 3 },
    })
    assert.equal(
      assertRpcError(pausedAgain, -32007, 'goals.pause invalid transition').data?.code,
      'GOAL_INVALID_TRANSITION',
    )

    const resumed = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'resume',
      ref: { id: createdGoal.id, revision: 3 },
    })
    assert.equal(resumed.result.goal.phase, 'active')
    assert.equal(resumed.result.goal.activation, 'armed')
    assert.equal(resumed.result.goal.revision, 4)
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'resume' && params.goal?.revision === 4,
      'goals/update resume',
    )

    const blocked = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'block',
      ref: { id: createdGoal.id, revision: 4 },
      reason: { code: 'needs-input', message: 'Waiting on user' },
    })
    assert.equal(blocked.result.goal.phase, 'blocked')
    assert.deepEqual(blocked.result.goal.blockedReason, { code: 'needs-input', message: 'Waiting on user' })
    assert.equal(blocked.result.goal.activation, 'disarmed')
    assert.equal(blocked.result.goal.revision, 5)
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'block' && params.goal?.revision === 5,
      'goals/update block',
    )
    const completed = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'complete',
      ref: { id: createdGoal.id, revision: 5 },
    })
    assert.equal(completed.result.goal.phase, 'complete')
    assert.equal(completed.result.goal.activation, 'disarmed')
    assert.equal(completed.result.goal.revision, 6)
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'complete' && params.goal?.revision === 6,
      'goals/update complete',
    )

    // Completed goals may be replaced; disarm keeps the revision.
    const replaced = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: 'Replacement goal',
    })
    const replacement = replaced.result.goal
    assert.notEqual(replacement.id, createdGoal.id)
    assert.equal(replacement.revision, 1)
    assert.equal(replacement.activation, 'armed')
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'create' && params.goal?.id === replacement.id,
      'goals/update replacement',
    )
    const badBlock = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'block',
      ref: { id: replacement.id, revision: 1 },
      reason: { code: 'Not Kebab', message: '' },
    })
    assert.equal(
      assertRpcError(badBlock, -32602, 'goals.block invalid reason').data?.code,
      'GOAL_INVALID_BLOCK_REASON',
    )
    const disarmed = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'disarm',
    })
    assert.equal(disarmed.result.action, 'disarm')
    assert.equal(disarmed.result.goal.id, replacement.id)
    assert.equal(disarmed.result.goal.revision, 1)
    assert.equal(disarmed.result.goal.activation, 'disarmed')
    await peer.waitNotification(
      'goals/activation',
      params => params.sessionId === 'session-a'
        && params.goal?.id === replacement.id
        && params.goal.activation === 'disarmed',
      'goals/activation disarm',
    )
    const disarmUpdate = await peer.waitNotification(
      'goals/update',
      params => params.goal?.id === replacement.id && params.goal.activation === 'disarmed',
      'goals/update disarm',
    )
    assert.equal(disarmUpdate.params.goal.activation, 'disarmed')
    assert.equal(disarmUpdate.params.goal.revision, 1)

    // ── pause/clear/not-found ───────────────────────────────────────────────
    const pausedReplacement = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'pause',
      ref: { id: replacement.id, revision: 1 },
    })
    assert.equal(pausedReplacement.result.goal.revision, 2)
    await peer.waitNotification(
      'goals/update',
      params => params.operation === 'pause' && params.goal?.id === replacement.id && params.goal.revision === 2,
      'goals/update pause replacement',
    )
    const cleared = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'clear',
      ref: { id: replacement.id, revision: 2 },
    })
    assert.equal(cleared.result.goal, null)
    assert.deepEqual(cleared.result.ref, { id: replacement.id, revision: 3 })
    const clearedNotification = await peer.waitNotification(
      'goals/update',
      params => params.operation === 'clear' && params.sessionId === 'session-a',
      'goals/update clear',
    )
    assert.equal(clearedNotification.params.goal, null)
    assert.deepEqual(clearedNotification.params.ref, { id: replacement.id, revision: 3 })
    const clearAgain = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'clear',
      ref: { id: replacement.id, revision: 2 },
    })
    assert.equal(assertRpcError(clearAgain, -32005, 'goals.clear not found').data?.code, 'GOAL_NOT_FOUND')
    const clearMissing = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'clear',
      ref: { id: replacement.id, revision: 3 },
    })
    assert.equal(assertRpcError(clearMissing, -32005, 'goals.clear empty').data?.code, 'GOAL_NOT_FOUND')
    assert.equal((await peer.request('goals.get', { sessionId: 'session-a' })).result.goal, null)

    // ── projection fallback and raw durable goal/change folding ─────────────
    mock.emit('goal/activation-changed', {
      sessionId: 'session-proj',
      goal: { id: 'goal-proj', revision: 2, activation: 'armed' },
    })
    const projectedUpdate = await peer.waitNotification(
      'goals/update',
      params => params.sessionId === 'session-proj' && params.goal?.id === 'goal-proj',
      'goals/update projection',
    )
    assert.equal(projectedUpdate.params.goal.objective, 'Projected goal')
    assert.equal(projectedUpdate.params.goal.roundsStarted, 1)
    assert.equal(projectedUpdate.params.goal.maxGoalRounds, 8)
    assert.equal(projectedUpdate.params.goal.activation, 'armed')
    assert.equal(projectedUpdate.params.source, 'goal/activation-changed')
    await peer.waitNotification(
      'goals/activation',
      params => params.sessionId === 'session-proj',
      'goals/activation projection',
    )
    mock.emit('session/event', feature.sessionProj, {
      type: 'goal/change',
      seq: 5,
      time: 5000,
      data: {
        kind: 'goal/change',
        version: 1,
        operation: 'edit',
        goal: {
          id: 'goal-proj',
          revision: 3,
          objective: 'Projected v3',
          phase: 'active',
          maxGoalRounds: 8,
        },
        roundsStarted: 1,
        createdAt: 100,
        updatedAt: 200,
      },
    })
    const rawUpdate = await peer.waitNotification(
      'goals/update',
      params => params.sessionId === 'session-proj' && params.goal?.revision === 3,
      'goals/update durable fold',
    )
    assert.equal(rawUpdate.params.seq, 5)
    assert.equal(rawUpdate.params.operation, 'edit')
    assert.equal(rawUpdate.params.goal.activation, 'armed')
    assert.equal(rawUpdate.params.source, 'session/event')

    // ── /goal command path still flows state updates ─────────────────────────
    const commanded = await peer.request('commands.execute', {
      sessionId: 'session-a',
      line: '/goal Command objective',
    })
    assert.equal(commanded.result.matched, true)
    assert.equal(commanded.result.result.kind, 'success')
    const commandUpdate = await peer.waitNotification(
      'goals/update',
      params => params.sessionId === 'session-a' && params.goal?.objective === 'Command objective',
      'goals/update command',
    )
    assert.equal(commandUpdate.params.operation, 'create')
    assert.equal(commandUpdate.params.goal.activation, 'armed')

    await mock.dispose()
    for (const event of PLUGIN_EVENTS) {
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

function createQueueMock(options = {}) {
  const includeAttachments = options.includeAttachments !== false
  const calls = {
    followup: [],
    steer: [],
    inbox: [],
    admit: [],
    retire: [],
    resolveModel: [],
    slowAdmission: false,
    imageSupported: true,
    pendingAdmission: undefined,
    clock: 20000,
  }
  let mock
  let clock = 20000
  const nextTime = () => {
    clock += 1
    calls.clock = clock
    return clock
  }
  const sessionA = makeSession('session-a')
  const childSession = makeSession('session-child', { origin: 'subagent', parentSession: 'session-a', delegationDepth: 1 })
  const sessionsMap = new Map([
    ['session-a', sessionA],
    ['session-child', childSession],
  ])
  const appendEvent = (session, type, data, time) => {
    const seq = session.events.reduce((max, event) => Math.max(max, (event.seq ?? -1) + 1), 0)
    const event = { type, seq, time: time ?? nextTime(), data }
    session.events.push(event)
    session.seq = Math.max(session.seq ?? 0, seq + 1)
    if (mock !== undefined) mock.emit('session/event', session, event)
    return event
  }
  const nextTurn = []
  const nextStep = []
  const makeAgent = sessionId => {
    const session = sessionsMap.get(sessionId)
    const agent = {
      id: sessionId,
      session,
      status: 'idle',
      model: {
        current: () => ({ provider: 'deepseek-official', model: 'deepseek-v4-flash' }),
      },
      inbox: {
        get nextTurn() {
          return sessionId === 'session-a' ? nextTurn : []
        },
        get nextStep() {
          return sessionId === 'session-a' ? nextStep : []
        },
        append(target, message) {
          const array = target === 'next-turn'
            ? (sessionId === 'session-a' ? nextTurn : [])
            : (sessionId === 'session-a' ? nextStep : [])
          array.push(message)
        },
        prepend(target, message) {
          const array = target === 'next-turn'
            ? (sessionId === 'session-a' ? nextTurn : [])
            : (sessionId === 'session-a' ? nextStep : [])
          array.unshift(message)
        },
        replace(messageId, newMessage) {
          return splice(messageId, 1, [newMessage], true)
        },
        remove(messageId) {
          return splice(messageId, 1, [], true)
        },
        clear() {
          if (sessionId !== 'session-a') return
          if (nextStep.length > 0) spliceAt('next-step', 0, nextStep.length, [], true)
          if (nextTurn.length > 0) spliceAt('next-turn', 0, nextTurn.length, [], true)
        },
        splice(target, start, deleteCount, inserted) {
          return spliceAt(target, start, deleteCount, inserted, true)
        },
      },
      followup(message) {
        if (sessionId !== 'session-a') throw new Error('unexpected followup on child')
        calls.followup.push(message)
        spliceAt('next-turn', nextTurn.length, 0, [message], true)
      },
      steer(message) {
        if (sessionId !== 'session-a') throw new Error('unexpected steer on child')
        calls.steer.push(message)
        spliceAt('next-step', nextStep.length, 0, [message], true)
      },
    }
    return agent
  }
  const locate = (target, messageId) => {
    const array = target === 'next-turn' ? nextTurn : nextStep
    const index = array.findIndex(message => message.id === messageId)
    return index === -1 ? undefined : { target, index, array }
  }
  const spliceAt = (target, start, deleteCount, inserted, discardRemoved) => {
    if (sessionA === undefined) return []
    const array = target === 'next-turn' ? nextTurn : nextStep
    const removed = array.splice(start, deleteCount, ...inserted)
    const eventData = {
      target,
      start,
      ...(removed.length === 0 ? {} : { removedCount: removed.length }),
      inserted: inserted.map(message => cloneJson(message)),
      ...(discardRemoved && removed.length > 0 ? { outcome: 'canceled' } : {}),
    }
    calls.inbox.push([target, start, removed.map(message => message.id), inserted.map(message => message.id)])
    const event = appendEvent(sessionA, 'agent/inbox/spliced', eventData)
    if (discardRemoved) {
      for (const message of removed) {
        if (mock !== undefined) mock.emit('agent/inbox/discarded', { agent: agentA, message })
      }
    }
    for (const message of inserted) {
      if (mock !== undefined) mock.emit('agent/inbox/inserted', { agent: agentA, message })
    }
    return removed
  }
  const splice = (messageId, deleteCount, inserted, discardRemoved) => {
    const found = locate('next-turn', messageId) ?? locate('next-step', messageId)
    if (found === undefined) return false
    spliceAt(found.target, found.index, deleteCount, inserted, discardRemoved)
    return true
  }
  const agentA = makeAgent('session-a')
  const childAgent = makeAgent('session-child')
  const agentsMap = new Map([
    ['session-a', agentA],
    ['session-child', childAgent],
  ])
  let planActive = false
  let planNoticeSeq = 0
  const planMode = {
    get(agent) {
      return { active: agent.id === 'session-a' ? planActive : false }
    },
    set(agent, wanted) {
      if (agent.id !== 'session-a') throw codedError('session is not live', 'SESSION_NOT_LIVE')
      if (wanted === planActive) return 'noop'
      planActive = wanted
      const text = wanted
        ? 'The user switched this session to plan mode.'
        : 'The user switched this session back to the default mode.'
      const notice = {
        id: `plan-notice-${++planNoticeSeq}`,
        role: 'user',
        content: [{ type: 'text', text }],
        source: { kind: 'plan-mode', form: 'notice', summary: text },
      }
      spliceAt('next-step', nextStep.length, 0, [notice], false)
      return 'committed'
    },
  }
  const cloneJson = value => JSON.parse(JSON.stringify(value))
  const admit = parts => parts.map(part => {
    if (part.type === 'text') return { type: 'text', text: part.text }
    return {
      type: 'image',
      attachment: {
        attachmentId: `att-${part.mediaType.replace('/', '-')}`,
        mediaType: part.mediaType,
        bytes: 4,
        width: 1,
        height: 1,
        ...(part.name === undefined ? {} : { name: part.name }),
      },
    }
  })
  const attachments = {
    async admitPromptContent(parts) {
      calls.admit.push(parts)
      if (calls.slowAdmission) {
        return new Promise(resolve => {
          calls.pendingAdmission = () => resolve(admit(parts))
        })
      }
      return admit(parts)
    },
  }
  const llm = {
    async resolveModelInfo(provider, model) {
      calls.resolveModel.push([provider, model])
      return { inputModalities: calls.imageSupported ? ['text', 'image'] : ['text'] }
    },
  }
  const fileUploads = {
    retirePrompt(agent, requestId) {
      calls.retire.push([agent.id, requestId])
    },
  }
  const services = {
    acpAppStartup: { accepted: true },
    agents: {
      get: id => agentsMap.get(id),
      list: () => [...agentsMap.values()],
    },
    sessions: {
      get: id => sessionsMap.get(id),
      list: () => [...sessionsMap.values()],
    },
    ...(includeAttachments ? { attachments } : {}),
    ...(options.plan === true ? { planMode } : {}),
    llm,
    fileUploads,
  }
  mock = createMockCtx(services)
  return {
    mock,
    calls,
    agentA,
    childAgent,
    sessionA,
    appendEvent,
    spliceAt,
    nextTurn,
    nextStep,
    planMode,
    nextPlanActive: () => planActive,
  }
}

async function runQueueScenario(root) {
  const socketPath = path.join(root, 'queue.sock')
  const discoveryFile = path.join(root, 'queue-discovery.json')
  const token = 'queue-p2-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createQueueMock()
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['queue'])
    assert.deepEqual(initialized.negotiatedFeatures, ['queue'])
    assert.equal(initialized.features.queue.state, 'ready')
    assert.equal(initialized.features.queue.servicesAvailable, true)

    const subscribed = await peer.request('subscribe', {
      sessions: ['session-a'],
      channels: ['queue'],
    })
    assert.deepEqual(subscribed.result.channels, ['queue'])

    // ── list ────────────────────────────────────────────────────────────────
    const emptyList = await peer.request('queue.list', { sessionId: 'session-a' })
    assert.deepEqual(emptyList.result, {
      sessionId: 'session-a',
      running: false,
      nextTurn: [],
      nextStep: [],
      items: [],
    })
    assertRpcError(await peer.request('queue.list', {}), -32602, 'queue.list missing sessionId')
    const missingAgent = await peer.request('queue.list', { sessionId: 'missing-session' })
    assert.equal(assertRpcError(missingAgent, -32005, 'queue.list non-live').data?.code, 'SESSION_NOT_LIVE')

    // ── submit queue text ───────────────────────────────────────────────────
    const submitted = await peer.request('queue.submit', {
      sessionId: 'session-a',
      requestId: 'req-queue-1',
      mode: 'queue',
      content: [{ type: 'text', text: 'Also fix the lint errors.' }],
      clientTimeZone: 'Asia/Shanghai',
    })
    assert.equal(Object.hasOwn(submitted, 'error'), false, JSON.stringify(submitted.error))
    assert.equal(submitted.result.accepted, true)
    assert.equal(submitted.result.sessionId, 'session-a')
    assert.equal(submitted.result.requestId, 'req-queue-1')
    assert.equal(submitted.result.mode, 'queue')
    assert.equal(submitted.result.clientTimeZone, 'Asia/Shanghai')
    assert.equal(typeof submitted.result.itemId, 'string')
    assert.equal(submitted.result.itemId.length > 0, true)
    assert.equal(feature.calls.followup.length, 1)
    assert.equal(feature.calls.steer.length, 0)
    const queuedMessage = feature.calls.followup[0]
    assert.equal(queuedMessage.id, submitted.result.itemId)
    assert.equal(queuedMessage.role, 'user')
    assert.equal(queuedMessage.source.kind, 'user')
    assert.equal(queuedMessage.source.rpcId, 'req-queue-1')
    assert.equal(queuedMessage.source.clientTimeZone, 'Asia/Shanghai')
    assert.equal(Object.isFrozen(queuedMessage), true, 'UserMessage must be frozen')
    const queuedItem = submitted.result.queue.nextTurn[0]
    assert.equal(queuedItem.id, submitted.result.itemId)
    assert.equal(queuedItem.placement, 'queued')
    assert.equal(queuedItem.mode, 'queue')
    assert.equal(queuedItem.rpcId, 'req-queue-1')
    assert.deepEqual(queuedItem.source, { kind: 'user' })
    assert.equal(queuedItem.internal, false)
    assert.equal(queuedItem.ordinal, 0)
    assert.equal(typeof queuedItem.createdAt, 'number')
    assert.equal(queuedItem.summary.text, 'Also fix the lint errors.')
    assert.deepEqual(queuedItem.summary.attachments, [])
    assert.deepEqual(queuedItem.content, [{ type: 'text', text: 'Also fix the lint errors.' }])
    assert.equal(submitted.result.queue.running, false)
    assert.equal(submitted.result.queue.nextStep.length, 0)

    const queueUpdate1 = await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a' && params.nextTurn?.length === 1,
      'queue/updated submit queue',
    )
    assert.equal(queueUpdate1.params.seq, 0)
    assert.equal(queueUpdate1.params.nextTurn[0].id, submitted.result.itemId)
    assert.equal(queueUpdate1.params.items[0].placement, 'queued')
    await sleep(30)
    assert.equal(
      peer.countNotifications(
        'queue/updated',
        params => params.sessionId === 'session-a' && params.nextTurn?.[0]?.id === submitted.result.itemId,
      ),
      1,
      'spliced + inserted + explicit publish must dedupe to one queue/updated',
    )

    // Idempotent requestId replay returns the same item without re-enqueueing.
    const replay = await peer.request('queue.submit', {
      sessionId: 'session-a',
      requestId: 'req-queue-1',
      mode: 'queue',
      content: [{ type: 'text', text: 'Also fix the lint errors.' }],
    })
    assert.equal(replay.result.accepted, true)
    assert.equal(replay.result.itemId, submitted.result.itemId)
    assert.equal(replay.result.duplicate, true)
    assert.equal(feature.calls.followup.length, 1)
    assert.equal(feature.nextTurn.length, 1)

    // ── submit steer ────────────────────────────────────────────────────────
    const steered = await peer.request('queue.submit', {
      sessionId: 'session-a',
      mode: 'steer',
      content: [{ type: 'text', text: 'Focus on tests first.' }],
    })
    assert.equal(steered.result.accepted, true)
    assert.equal(steered.result.mode, 'steer')
    assert.match(steered.result.requestId, /^sideband-/u)
    assert.equal(feature.calls.steer.length, 1)
    assert.equal(steered.result.queue.nextTurn.length, 1)
    assert.equal(steered.result.queue.nextStep.length, 1)
    const steerItem = steered.result.queue.nextStep[0]
    assert.equal(steerItem.placement, 'steering')
    assert.equal(steerItem.mode, 'steer')
    assert.deepEqual(steerItem.source, { kind: 'user' })
    assert.equal(steerItem.internal, false)
    assert.equal(steerItem.ordinal, 1)
    assert.equal(steerItem.summary.text, 'Focus on tests first.')
    const queueUpdate2 = await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a' && params.nextStep?.length === 1,
      'queue/updated submit steer',
    )
    assert.equal(queueUpdate2.params.items.length, 2)
    assert.equal(queueUpdate2.params.items[1].placement, 'steering')

    // ── submit image with attachment admission + time-zone validation ───────
    const imageSubmitted = await peer.request('queue.submit', {
      sessionId: 'session-a',
      mode: 'queue',
      content: [
        { type: 'text', text: 'See screenshot' },
        { type: 'image', mediaType: 'image/png', data: 'AAAA', name: 'shot.png' },
      ],
    })
    assert.equal(Object.hasOwn(imageSubmitted, 'error'), false, JSON.stringify(imageSubmitted.error))
    assert.equal(imageSubmitted.result.queue.nextTurn.length, 2)
    const imageItem = imageSubmitted.result.queue.nextTurn[1]
    assert.equal(imageItem.placement, 'queued')
    assert.equal(imageItem.ordinal, 1)
    assert.equal(imageItem.summary.text, 'See screenshot')
    assert.equal(imageItem.summary.attachments.length, 1)
    assert.deepEqual(imageItem.summary.attachments[0], {
      type: 'image',
      attachmentId: 'att-image-png',
      mediaType: 'image/png',
      bytes: 4,
      width: 1,
      height: 1,
      name: 'shot.png',
    })
    assert.equal(feature.calls.admit.length, 1)
    assert.equal(feature.calls.resolveModel.length, 1)
    assert.deepEqual(feature.calls.followup[1].content[1], {
      type: 'image',
      attachment: {
        attachmentId: 'att-image-png',
        mediaType: 'image/png',
        bytes: 4,
        width: 1,
        height: 1,
        name: 'shot.png',
      },
    })
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a' && params.nextTurn?.length === 2,
      'queue/updated submit image',
    )

    feature.calls.imageSupported = false
    const unsupportedImage = await peer.request('queue.submit', {
      sessionId: 'session-a',
      mode: 'queue',
      content: [{ type: 'image', mediaType: 'image/png', data: 'AAAA' }],
    })
    const unsupportedImageError = assertRpcError(unsupportedImage, -32602, 'queue.submit image unsupported')
    assert.equal(unsupportedImageError.data?.code, 'MODEL_DOES_NOT_SUPPORT_IMAGES')
    feature.calls.imageSupported = true
    assert.equal(feature.calls.followup.length, 2)

    const badTimeZone = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: 'hello',
      clientTimeZone: 'Not/AZone',
    })
    assert.equal(
      assertRpcError(badTimeZone, -32602, 'queue.submit invalid timezone').data?.code,
      'SESSION_INVALID_TIME_ZONE',
    )
    const emptyContent = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: [],
    })
    assert.equal(
      assertRpcError(emptyContent, -32602, 'queue.submit empty content').data?.code,
      'CONTINUATION_UNSUPPORTED',
    )
    const whitespaceContent = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: [{ type: 'text', text: '   ' }],
    })
    assertRpcError(whitespaceContent, -32602, 'queue.submit whitespace content')
    const badMode = await peer.request('queue.submit', {
      sessionId: 'session-a',
      mode: 'async',
      content: 'hello',
    })
    assertRpcError(badMode, -32602, 'queue.submit bad mode')
    const filePart = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: [{ type: 'file', receiptId: 'r1' }],
    })
    assert.equal(
      assertRpcError(filePart, -32602, 'queue.submit file part').data?.code,
      'UNSUPPORTED_CONTENT_PART',
    )
    const childSubmit = await peer.request('queue.submit', {
      sessionId: 'session-child',
      content: 'child input',
    })
    const childSubmitError = assertRpcError(childSubmit, -32007, 'queue.submit subagent owned')
    assert.equal(childSubmitError.data?.code, 'SUBAGENT_OWNED')

    // ── update edit / remove / steer ────────────────────────────────────────
    const firstId = submitted.result.itemId
    const edited = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'edit', content: [{ type: 'text', text: 'Revised lint task.' }] },
    })
    assert.equal(Object.hasOwn(edited, 'error'), false, JSON.stringify(edited.error))
    assert.equal(edited.result.accepted, true)
    assert.equal(edited.result.action, 'edit')
    const editedItem = edited.result.queue.nextTurn[0]
    assert.equal(editedItem.id, firstId)
    assert.equal(editedItem.placement, 'queued')
    assert.equal(editedItem.rpcId, 'req-queue-1')
    assert.equal(editedItem.summary.text, 'Revised lint task.')
    assert.equal(feature.calls.followup.length, 2, 'edit must not enqueue a new message')
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextTurn?.[0]?.summary?.text === 'Revised lint task.',
      'queue/updated edit',
    )

    const nonTextEdit = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'edit', content: [{ type: 'image', mediaType: 'image/png', data: 'AAAA' }] },
    })
    assert.equal(
      assertRpcError(nonTextEdit, -32602, 'queue.update non-text edit').data?.code,
      'QUEUE_EDIT_NON_TEXT',
    )
    const emptyEdit = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'edit', content: [{ type: 'text', text: '  ' }] },
    })
    assertRpcError(emptyEdit, -32602, 'queue.update empty edit')
    const badAction = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'promote' },
    })
    assertRpcError(badAction, -32602, 'queue.update bad action')
    const missingItem = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: 'msg-missing',
      action: { kind: 'remove' },
    })
    assert.equal(
      assertRpcError(missingItem, -32005, 'queue.update missing item').data?.code,
      'QUEUE_ITEM_NOT_FOUND',
    )

    // Steer is unavailable while idle or for a next-step item.
    const steerIdle = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'steer' },
    })
    const steerIdleError = assertRpcError(steerIdle, -32007, 'queue.update steer idle')
    assert.equal(steerIdleError.data?.code, 'STEER_UNAVAILABLE')
    assert.equal(feature.nextTurn.some(message => message.id === firstId), true)

    feature.agentA.status = 'running'
    const steerNextStep = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: steerItem.id,
      action: { kind: 'steer' },
    })
    assert.equal(
      assertRpcError(steerNextStep, -32007, 'queue.update steer next-step').data?.code,
      'STEER_UNAVAILABLE',
    )
    const promoted = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: firstId,
      action: { kind: 'steer' },
    })
    assert.equal(Object.hasOwn(promoted, 'error'), false, JSON.stringify(promoted.error))
    assert.equal(promoted.result.accepted, true)
    assert.equal(promoted.result.action, 'steer')
    assert.equal(feature.nextTurn.some(message => message.id === firstId), false)
    const promotedItem = promoted.result.queue.nextStep.find(item => item.id === firstId)
    assert.equal(promotedItem?.placement, 'steering')
    assert.equal(promotedItem?.mode, 'steer')
    assert.equal(promotedItem?.summary.text, 'Revised lint task.')
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextStep?.some(item => item.id === firstId && item.placement === 'steering'),
      'queue/updated steer',
    )

    // Remove retires the rpcId upload binding.
    const removedId = imageSubmitted.result.itemId
    const removed = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: removedId,
      action: { kind: 'remove' },
    })
    assert.equal(removed.result.accepted, true)
    assert.equal(removed.result.action, 'remove')
    assert.equal(removed.result.queue.nextTurn.some(item => item.id === removedId), false)
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextTurn?.every(item => item.id !== removedId)
        && params.nextTurn.length === 0,
      'queue/updated remove',
    )

    // ── context placement + live inbox events + claimed/discarded ───────────
    const contextMessage = {
      id: 'msg-context',
      role: 'user',
      content: [{ type: 'text', text: 'Injected context' }],
      source: { kind: 'plugin-context' },
    }
    feature.spliceAt('next-step', feature.nextStep.length, 0, [contextMessage], true)
    const contextList = await peer.request('queue.list', { sessionId: 'session-a' })
    const contextItem = contextList.result.items.find(item => item.id === 'msg-context')
    assert.equal(contextItem?.placement, 'context')
    assert.equal(contextItem?.mode, 'context')
    assert.deepEqual(contextItem?.source, { kind: 'plugin-context' })
    assert.equal(contextItem?.internal, true)
    assert.equal(contextItem?.summary.text, 'Injected context')
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextStep?.some(item => item.id === 'msg-context' && item.placement === 'context'),
      'queue/updated context',
    )

    // Internal plan-mode notices stay in snapshots with metadata, cannot be
    // mutated through queue.update, and survive queue.clear.
    const planNotice = {
      id: 'msg-plan-notice',
      role: 'user',
      content: [{ type: 'text', text: 'The user switched this session to plan mode.' }],
      source: {
        kind: 'plan-mode',
        form: 'notice',
        summary: 'The user switched this session to plan mode.',
      },
    }
    feature.spliceAt('next-step', feature.nextStep.length, 0, [planNotice], true)
    const planNoticeList = await peer.request('queue.list', { sessionId: 'session-a' })
    const planNoticeItem = planNoticeList.result.items.find(item => item.id === planNotice.id)
    assert.equal(planNoticeItem?.placement, 'context')
    assert.equal(planNoticeItem?.mode, 'context')
    assert.deepEqual(planNoticeItem?.source, { kind: 'plan-mode', form: 'notice' })
    assert.equal(planNoticeItem?.internal, true)
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextStep?.some(item => item.id === planNotice.id && item.internal === true),
      'queue/updated plan notice',
    )
    for (const action of [
      { kind: 'edit', content: [{ type: 'text', text: 'not allowed' }] },
      { kind: 'remove' },
      { kind: 'steer' },
    ]) {
      const rejected = await peer.request('queue.update', {
        sessionId: 'session-a',
        itemId: planNotice.id,
        action,
      })
      const rejectedError = assertRpcError(rejected, -32007, `queue.update internal ${action.kind}`)
      assert.equal(rejectedError.data?.code, 'QUEUE_ITEM_INTERNAL')
      assert.equal(rejectedError.data?.itemId, planNotice.id)
    }
    assert.equal(feature.nextStep.some(message => message.id === planNotice.id), true)

    // Claim retires a message and emits a live claimed event without a discard.
    const claimedId = steerItem.id
    feature.spliceAt('next-step', 0, 1, [], false)
    mock.emit('agent/inbox/claimed', {
      agent: feature.agentA,
      message: feature.calls.steer[0],
      turn: 1,
    })
    const claimedList = await peer.request('queue.list', { sessionId: 'session-a' })
    assert.equal(claimedList.result.items.some(item => item.id === claimedId), false)
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.items?.every(item => item.id !== claimedId),
      'queue/updated claimed',
    )

    // A pure live inserted event emits without a durable seq.
    feature.nextStep.push({
      id: 'msg-live',
      role: 'user',
      content: [{ type: 'text', text: 'Live steering' }],
      source: { kind: 'user' },
    })
    mock.emit('agent/inbox/inserted', {
      agent: feature.agentA,
      message: feature.nextStep.at(-1),
    })
    const liveUpdate = await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.nextStep?.some(item => item.id === 'msg-live'),
      'queue/updated live inserted',
    )
    assert.equal(Object.hasOwn(liveUpdate.params, 'seq'), false)

    // A live discarded event emits the new snapshot.
    const liveIndex = feature.nextStep.findIndex(message => message.id === 'msg-live')
    const discarded = feature.nextStep.splice(liveIndex, 1)[0]
    mock.emit('agent/inbox/discarded', { agent: feature.agentA, message: discarded })
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.items?.every(item => item.id !== 'msg-live'),
      'queue/updated live discarded',
    )

    // ── clear and cancel alias ──────────────────────────────────────────────
    feature.agentA.status = 'idle'
    const beforeClear = await peer.request('queue.list', { sessionId: 'session-a' })
    const beforeClearUser = beforeClear.result.items.filter(item => item.internal !== true)
    const beforeClearInternal = beforeClear.result.items.filter(item => item.internal === true)
    assert.equal(beforeClearUser.length, 1)
    assert.equal(beforeClearInternal.length, 2)
    const cleared = await peer.request('queue.clear', { sessionId: 'session-a' })
    assert.equal(cleared.result.accepted, true)
    assert.equal(cleared.result.cleared, beforeClearUser.length)
    assert.equal(cleared.result.queue.nextTurn.length, 0)
    assert.equal(cleared.result.queue.nextStep.length, beforeClearInternal.length)
    assert.deepEqual(
      cleared.result.queue.items.map(item => item.id).sort(),
      beforeClearInternal.map(item => item.id).sort(),
    )
    assert.equal(cleared.result.queue.items.every(item => item.internal === true), true)
    assert.deepEqual(cleared.result.queue.items.map(item => item.placement), ['context', 'context'])
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a'
        && params.items?.length === beforeClearInternal.length
        && params.items.every(item => item.internal === true),
      'queue/updated clear',
    )
    const added = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: 'Clear via cancel alias',
    })
    assert.equal(added.result.accepted, true)
    await peer.waitNotification(
      'queue/updated',
      params => params.sessionId === 'session-a' && params.nextTurn?.length === 1,
      'queue/updated before cancel alias',
    )
    const cancelled = await peer.request('queue.cancel', { sessionId: 'session-a' })
    assert.equal(cancelled.result.accepted, true)
    assert.equal(cancelled.result.cleared, 1)
    assert.equal(cancelled.result.queue.items.length, beforeClearInternal.length)
    assert.equal(cancelled.result.queue.items.every(item => item.internal === true), true)

    // ── abort/cancellation during image admission ───────────────────────────
    feature.calls.slowAdmission = true
    const slowSubmit = peer.startRequest('queue.submit', {
      sessionId: 'session-a',
      mode: 'queue',
      content: [{ type: 'image', mediaType: 'image/png', data: 'BBBB' }],
    })
    const admissionDeadline = Date.now() + 1000
    while (feature.calls.pendingAdmission === undefined && Date.now() < admissionDeadline) await sleep(5)
    assert.equal(typeof feature.calls.pendingAdmission, 'function', 'admission should be pending')
    const beforeAbortCount = feature.calls.followup.length
    await peer.notify('$/cancel_request', { id: slowSubmit.id })
    const aborted = assertRpcError(await slowSubmit.response, -32006, 'queue.submit aborted')
    assert.equal(aborted.data?.code, 'CANCELLED')
    feature.calls.pendingAdmission()
    await sleep(40)
    assert.equal(feature.calls.followup.length, beforeAbortCount, 'aborted admission must not enqueue')
    assert.equal(
      (await peer.request('queue.list', { sessionId: 'session-a' })).result.items.length,
      beforeClearInternal.length,
    )
    feature.calls.slowAdmission = false

    await mock.dispose()
    for (const event of PLUGIN_EVENTS) {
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

async function runQueueAttachmentsAbsentScenario(root) {
  const socketPath = path.join(root, 'queue-no-attachments.sock')
  const discoveryFile = path.join(root, 'queue-no-attachments-discovery.json')
  const token = 'queue-no-attachments-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createQueueMock({ includeAttachments: false })
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['queue'])
    assert.equal(initialized.features.queue.state, 'ready')
    assert.equal(initialized.features.queue.servicesAvailable, false)
    const subscribed = await peer.request('subscribe', {
      sessions: ['session-a'],
      channels: ['queue'],
    })
    assert.deepEqual(subscribed.result.channels, ['queue'])
    const listed = await peer.request('queue.list', { sessionId: 'session-a' })
    assert.deepEqual(listed.result.items, [])
    const text = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: 'text works without attachments',
    })
    assert.equal(text.result.accepted, true)
    assert.equal(text.result.queue.nextTurn.length, 1)
    const image = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: [{ type: 'image', mediaType: 'image/png', data: 'AAAA' }],
    })
    const imageError = assertRpcError(image, -32003, 'queue.submit image missing attachments')
    assert.equal(imageError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(imageError.data?.services, ['attachments'])
    await mock.dispose()
    for (const event of PLUGIN_EVENTS) {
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

async function runPlanQueueInternalScenario(root) {
  const socketPath = path.join(root, 'plan-queue.sock')
  const discoveryFile = path.join(root, 'plan-queue-discovery.json')
  const token = 'plan-queue-p2-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createQueueMock({ plan: true })
  const mock = feature.mock
  const peers = []
  const planNotices = () => feature.nextStep.filter(message => message?.source?.kind === 'plan-mode')
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['queue', 'plan'])
    assert.deepEqual(initialized.negotiatedFeatures, ['plan', 'queue'])
    assert.equal(initialized.features.queue.state, 'ready')
    assert.equal(initialized.features.plan.state, 'ready')
    assert.equal(initialized.features.plan.servicesAvailable, true)

    const queued = await peer.request('queue.submit', {
      sessionId: 'session-a',
      requestId: 'req-user-queued',
      mode: 'queue',
      content: [{ type: 'text', text: 'User queued prompt' }],
    })
    const queuedId = queued.result.itemId
    const steered = await peer.request('queue.submit', {
      sessionId: 'session-a',
      requestId: 'req-user-steered',
      mode: 'steer',
      content: [{ type: 'text', text: 'User steering prompt' }],
    })
    const steeredId = steered.result.itemId

    // Repeated idle plan-mode toggles each inject a narration notice; the
    // plugin coalesces them to at most one without touching user messages.
    const entered = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.equal(entered.result.outcome, 'committed')
    assert.equal(planNotices().length, 1)
    const exited = await peer.request('plan.set', { sessionId: 'session-a', active: false })
    assert.equal(exited.result.outcome, 'committed')
    assert.equal(planNotices().length, 1)
    assert.equal(planNotices()[0].id, 'plan-notice-2')
    const reentered = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.equal(reentered.result.outcome, 'committed')
    assert.equal(planNotices().length, 1)
    assert.equal(planNotices()[0].id, 'plan-notice-3')
    assert.equal(feature.nextStep.filter(message => message.id === steeredId).length, 1)
    assert.equal(feature.nextTurn.filter(message => message.id === queuedId).length, 1)

    const noop = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.equal(noop.result.outcome, 'noop')
    assert.equal(planNotices().length, 1)

    const listed = await peer.request('queue.list', { sessionId: 'session-a' })
    assert.equal(listed.result.items.length, 3)
    const listedQueued = listed.result.items.find(item => item.id === queuedId)
    const listedSteered = listed.result.items.find(item => item.id === steeredId)
    const listedNotice = listed.result.items.find(item => item.source?.kind === 'plan-mode')
    assert.equal(listedQueued?.internal, false)
    assert.deepEqual(listedQueued?.source, { kind: 'user' })
    assert.equal(listedQueued?.placement, 'queued')
    assert.equal(listedSteered?.internal, false)
    assert.deepEqual(listedSteered?.source, { kind: 'user' })
    assert.equal(listedSteered?.placement, 'steering')
    assert.equal(listedNotice?.id, 'plan-notice-3')
    assert.equal(listedNotice?.internal, true)
    assert.deepEqual(listedNotice?.source, { kind: 'plan-mode', form: 'notice' })
    assert.equal(listedNotice?.placement, 'context')
    assert.equal(listedNotice?.summary.text, 'The user switched this session to plan mode.')

    const internalRejected = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: 'plan-notice-3',
      action: { kind: 'remove' },
    })
    assert.equal(
      assertRpcError(internalRejected, -32007, 'queue.update plan notice').data?.code,
      'QUEUE_ITEM_INTERNAL',
    )

    const cleared = await peer.request('queue.clear', { sessionId: 'session-a' })
    assert.equal(cleared.result.accepted, true)
    assert.equal(cleared.result.cleared, 2)
    assert.equal(feature.nextTurn.length, 0)
    assert.equal(feature.nextStep.length, 1)
    assert.equal(feature.nextStep[0].id, 'plan-notice-3')
    assert.equal(cleared.result.queue.items.length, 1)
    assert.equal(cleared.result.queue.items[0].id, 'plan-notice-3')
    assert.equal(cleared.result.queue.items[0].internal, true)
    const clearedAgain = await peer.request('queue.clear', { sessionId: 'session-a' })
    assert.equal(clearedAgain.result.cleared, 0)
    assert.equal(feature.nextStep.length, 1)
    assert.equal(feature.nextStep[0].id, 'plan-notice-3')

    // Missing inbox.remove skips coalescing gracefully; restoring it resumes.
    const originalRemove = feature.agentA.inbox.remove
    feature.agentA.inbox.remove = undefined
    try {
      const noRemove = await peer.request('plan.set', { sessionId: 'session-a', active: false })
      assert.equal(noRemove.result.outcome, 'committed')
      assert.equal(planNotices().length, 2)
    } finally {
      feature.agentA.inbox.remove = originalRemove
    }
    const restored = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.equal(restored.result.outcome, 'committed')
    assert.equal(planNotices().length, 1)
    assert.equal(planNotices()[0].id, 'plan-notice-5')

    await mock.dispose()
    for (const event of PLUGIN_EVENTS) {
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

function createPlanMock() {
  const calls = {
    get: [],
    set: [],
    snapshot: 0,
    busy: false,
    hideGet: false,
    setError: undefined,
  }
  let mock
  let active = false
  let pendingTarget = null
  const projectionViews = new Map()
  const projectionListeners = new Set()
  const appendEvent = (session, type, data) => {
    const seq = session.events.reduce((max, event) => Math.max(max, (event.seq ?? -1) + 1), 0)
    const event = { type, seq, time: 10000 + seq, data }
    session.events.push(event)
    session.seq = Math.max(session.seq ?? 0, seq + 1)
    if (session.id === 'session-a' && type === 'plan/mode' && typeof data?.active === 'boolean') {
      active = data.active
      pendingTarget = null
    }
    if (mock !== undefined) mock.emit('session/event', session, event)
    return event
  }
  const sessionA = makeSession('session-a')
  const sessionB = makeSession('session-b')
  const agentsMap = new Map([
    ['session-a', { id: 'session-a', session: sessionA, status: 'idle' }],
    ['session-b', { id: 'session-b', session: sessionB, status: 'idle' }],
  ])
  const sessionsMap = new Map([
    ['session-a', sessionA],
    ['session-b', sessionB],
  ])
  const planMode = {
    get(agent) {
      calls.get.push(agent.id)
      if (agent.id !== 'session-a') return { active: false }
      return pendingTarget === null ? { active } : { active, pending: pendingTarget }
    },
    set(agent, wanted) {
      calls.set.push([agent.id, wanted])
      if (calls.setError !== undefined) throw calls.setError
      if (agent.id !== 'session-a') throw codedError('session is not live', 'SESSION_NOT_LIVE')
      const target = pendingTarget ?? active
      if (wanted === target) return 'noop'
      if (calls.busy) {
        if (wanted === active) {
          pendingTarget = null
          return 'cancelled'
        }
        pendingTarget = wanted
        return 'queued'
      }
      if (wanted === active) {
        pendingTarget = null
        return 'cancelled'
      }
      active = wanted
      pendingTarget = null
      appendEvent(sessionA, 'plan/mode', { active })
      return 'committed'
    },
  }
  const services = {
    acpAppStartup: { accepted: true },
    agents: {
      get: id => agentsMap.get(id),
      list: () => [...agentsMap.values()],
    },
    sessions: {
      get: id => sessionsMap.get(id),
      list: () => [...sessionsMap.values()],
    },
    sessionProjections: {
      snapshot(session) {
        calls.snapshot += 1
        const projected = projectionViews.get(session.id)
        return {
          asOfSeq: Math.max(0, (session.seq ?? 0) - 1),
          values: projected === undefined ? {} : { plan: { ...projected } },
        }
      },
      onEventChanged(listener) {
        projectionListeners.add(listener)
        return () => projectionListeners.delete(listener)
      },
    },
    planMode,
  }
  mock = createMockCtx(services)
  return {
    mock,
    calls,
    sessionA,
    sessionB,
    planMode,
    projectionListenerCount: () => projectionListeners.size,
    setBusy(value) { calls.busy = value },
    commitPending() {
      if (pendingTarget === null) return
      active = pendingTarget
      pendingTarget = null
      appendEvent(sessionA, 'plan/mode', { active })
    },
    setProjection(sessionId, view) {
      if (view === undefined) projectionViews.delete(sessionId)
      else projectionViews.set(sessionId, { ...view })
    },
    emitProjection(sessionId, view, seq = 0) {
      const session = sessionsMap.get(sessionId)
      if (session === undefined) throw new Error(`unknown session ${sessionId}`)
      projectionViews.set(sessionId, { ...view })
      for (const listener of [...projectionListeners]) {
        listener(session, [{ key: 'plan', val: { ...view } }], seq)
      }
    },
    appendEvent,
  }
}

async function runPlanScenario(root) {
  const socketPath = path.join(root, 'plan.sock')
  const discoveryFile = path.join(root, 'plan-discovery.json')
  const token = 'plan-p2-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createPlanMock()
  const mock = feature.mock
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token, ['plan'])
    assert.deepEqual(initialized.negotiatedFeatures, ['plan'])
    assert.equal(initialized.features.plan.state, 'ready')
    assert.equal(initialized.features.plan.servicesAvailable, true)
    assert.deepEqual(initialized.features.plan.methods, ['plan.get', 'plan.set', 'plan/update'])
    assert.deepEqual(initialized.features.plan.services, ['planMode'])

    const subscribed = await peer.request('subscribe', {
      sessions: ['*'],
      channels: ['plan'],
    })
    assert.deepEqual(subscribed.result.channels, ['plan'])
    assert.equal(feature.projectionListenerCount(), 1, 'projection change feed must be subscribed')

    // ── plan.get / plan.set committed ───────────────────────────────────────
    const initial = await peer.request('plan.get', { sessionId: 'session-a' })
    assert.deepEqual(initial.result, { sessionId: 'session-a', active: false })
    assertRpcError(await peer.request('plan.get', {}), -32602, 'plan.get missing sessionId')
    assert.equal(
      assertRpcError(await peer.request('plan.get', { sessionId: 'missing' }), -32005, 'plan.get non-live').data?.code,
      'SESSION_NOT_LIVE',
    )
    assertRpcError(await peer.request('plan.set', { sessionId: 'session-a' }), -32602, 'plan.set missing active')
    assert.equal(
      assertRpcError(
        await peer.request('plan.set', { sessionId: 'session-a', active: 'yes' }),
        -32602,
        'plan.set non-boolean active',
      ).data?.code,
      'INVALID_PARAMS',
    )
    assert.equal(
      assertRpcError(
        await peer.request('plan.set', { sessionId: 'missing', active: true }),
        -32005,
        'plan.set non-live',
      ).data?.code,
      'SESSION_NOT_LIVE',
    )

    const entered = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.deepEqual(entered.result, {
      sessionId: 'session-a',
      active: true,
      outcome: 'committed',
    })
    const enteredUpdate = await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === true,
      'plan/update committed',
    )
    assert.equal(enteredUpdate.params.pending, undefined)
    assert.equal(enteredUpdate.params.source, 'session/event')
    assert.equal(typeof enteredUpdate.params.seq, 'number')
    await sleep(30)
    assert.equal(
      peer.countNotifications('plan/update', params => params.sessionId === 'session-a' && params.active === true),
      1,
      'plan/mode event + plan.set fallback must dedupe to one plan/update',
    )
    const activeGet = await peer.request('plan.get', { sessionId: 'session-a' })
    assert.deepEqual(activeGet.result, { sessionId: 'session-a', active: true })

    // ── pending queued enter/exit during an open turn ───────────────────────
    feature.setBusy(true)
    const queuedExit = await peer.request('plan.set', { sessionId: 'session-a', active: false })
    assert.deepEqual(queuedExit.result, {
      sessionId: 'session-a',
      active: true,
      pending: true,
      outcome: 'queued',
    })
    const queuedUpdate = await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.pending === true && params.active === true,
      'plan/update queued exit',
    )
    assert.equal(queuedUpdate.params.source, 'plan.set')
    const queuedGet = await peer.request('plan.get', { sessionId: 'session-a' })
    assert.deepEqual(queuedGet.result, { sessionId: 'session-a', active: true, pending: true })

    feature.commitPending()
    const exitedUpdate = await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === false,
      'plan/update committed exit',
    )
    assert.equal(exitedUpdate.params.pending, undefined)
    assert.equal(exitedUpdate.params.source, 'session/event')

    const queuedEnter = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    assert.deepEqual(queuedEnter.result, {
      sessionId: 'session-a',
      active: false,
      pending: true,
      outcome: 'queued',
    })
    await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === false && params.pending === true,
      'plan/update queued enter',
    )
    feature.commitPending()
    await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === true,
      'plan/update committed enter',
    )
    feature.setBusy(false)
    const committedExit = await peer.request('plan.set', { sessionId: 'session-a', active: false })
    assert.deepEqual(committedExit.result, {
      sessionId: 'session-a',
      active: false,
      outcome: 'committed',
    })
    await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === false,
      'plan/update committed exit 2',
    )
    const noop = await peer.request('plan.set', { sessionId: 'session-a', active: false })
    assert.equal(noop.result.outcome, 'noop')

    // ── errors keep cached state intact ────────────────────────────────────
    feature.calls.setError = new Error('planMode exploded')
    const failedSet = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    const failedError = assertRpcError(failedSet, -32603, 'plan.set failure')
    assert.equal(failedError.data?.code, undefined)
    const afterFailure = await peer.request('plan.get', { sessionId: 'session-a' })
    assert.deepEqual(afterFailure.result, { sessionId: 'session-a', active: false })
    feature.calls.setError = undefined

    // ── durable plan/mode fallback and projection changes ───────────────────
    const externalEvent = feature.appendEvent(feature.sessionA, 'plan/mode', { active: true })
    const eventUpdate = await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-a' && params.active === true && params.seq === externalEvent.seq,
      'plan/update durable plan/mode',
    )
    assert.equal(eventUpdate.params.source, 'session/event')

    feature.emitProjection('session-b', { active: false, pending: true }, 7)
    const projectedPending = await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-b' && params.pending === true && params.active === false,
      'plan/update projection pending',
    )
    assert.equal(projectedPending.params.seq, 7)
    assert.equal(projectedPending.params.source, 'projection')
    feature.calls.hideGet = true
    const fallbackPlan = feature.planMode
    const originalGet = fallbackPlan.get
    fallbackPlan.get = undefined
    try {
      const projectedGet = await peer.request('plan.get', { sessionId: 'session-b' })
      assert.deepEqual(projectedGet.result, { sessionId: 'session-b', active: false, pending: true })
    } finally {
      fallbackPlan.get = originalGet
      feature.calls.hideGet = false
    }
    feature.emitProjection('session-b', { active: true, pending: false }, 8)
    await peer.waitNotification(
      'plan/update',
      params => params.sessionId === 'session-b' && params.active === true && params.seq === 8,
      'plan/update projection active',
    )
    // A projection without a plan key stays silent.
    feature.setProjection('session-b', undefined)
    await sleep(30)
    assert.equal(peer.countNotifications('plan/update', params => params.sessionId === 'session-b'), 2)

    // ── resync refresh ──────────────────────────────────────────────────────
    const resync = await peer.request('resync', {
      sessions: ['session-a', 'session-b'],
      channels: ['plan'],
    })
    assert.equal(Array.isArray(resync.result.channels.plan.states), true)
    assert.deepEqual(
      resync.result.channels.plan.states.find(state => state.sessionId === 'session-a'),
      { sessionId: 'session-a', active: true },
    )
    const sessionResync = await peer.request('session/resync', {
      sessionId: 'session-b',
      channels: ['plan'],
    })
    assert.deepEqual(sessionResync.result.channels.plan.state, {
      sessionId: 'session-b',
      active: false,
    })

    await mock.dispose()
    assert.equal(feature.projectionListenerCount(), 0, 'projection listener must be disposed')
    for (const event of PLUGIN_EVENTS) {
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

async function runAbsentScenario(root) {
  const socketPath = path.join(root, 'p2-absent.sock')
  const discoveryFile = path.join(root, 'p2-absent-discovery.json')
  const token = 'p2-absent-token'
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
    assert.equal((await stat(socketPath)).mode & 0o777, 0o600)
    assert.equal((await stat(discoveryFile)).mode & 0o777, 0o600)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token)
    assert.equal(initialized.features.goals.state, 'ready')
    assert.equal(initialized.features.goals.servicesAvailable, false)
    assert.equal(initialized.features.queue.state, 'ready')
    assert.equal(initialized.features.queue.servicesAvailable, false)
    assert.equal(initialized.features.plan.state, 'ready')
    assert.equal(initialized.features.plan.servicesAvailable, false)
    assert.equal(initialized.features.recap.state, 'ready')
    assert.equal(initialized.features.recap.servicesAvailable, false)
    assert.equal(initialized.features.btw.state, 'ready')
    assert.equal(initialized.features.btw.servicesAvailable, false)
    assert.equal(initialized.features['session-cut'].state, 'ready')
    assert.equal(initialized.features['session-cut'].servicesAvailable, false)

    const subscribed = await peer.request('subscribe', {
      sessions: ['session-a'],
      channels: ['goals', 'queue', 'plan'],
    })
    assert.deepEqual(subscribed.result.channels, ['goals', 'queue', 'plan'])

    const goalsGet = await peer.request('goals.get', { sessionId: 'session-a' })
    const goalsGetError = assertRpcError(goalsGet, -32003, 'goals.get unavailable')
    assert.equal(goalsGetError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(goalsGetError.data?.services, ['goals'])
    const goalsControl = await peer.request('goals.control', {
      sessionId: 'session-a',
      action: 'create',
      objective: 'No service',
    })
    const goalsControlError = assertRpcError(goalsControl, -32003, 'goals.control unavailable')
    assert.equal(goalsControlError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(goalsControlError.data?.services, ['goals'])

    const queueList = await peer.request('queue.list', { sessionId: 'session-a' })
    const queueListError = assertRpcError(queueList, -32003, 'queue.list unavailable')
    assert.equal(queueListError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(queueListError.data?.services, ['agents'])
    const queueSubmit = await peer.request('queue.submit', {
      sessionId: 'session-a',
      content: 'hello',
    })
    const queueSubmitError = assertRpcError(queueSubmit, -32003, 'queue.submit unavailable')
    assert.equal(queueSubmitError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(queueSubmitError.data?.services, ['agents'])
    const queueUpdate = await peer.request('queue.update', {
      sessionId: 'session-a',
      itemId: 'msg-1',
      action: { kind: 'remove' },
    })
    const queueUpdateError = assertRpcError(queueUpdate, -32003, 'queue.update unavailable')
    assert.equal(queueUpdateError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(queueUpdateError.data?.services, ['agents'])
    const queueClear = await peer.request('queue.clear', { sessionId: 'session-a' })
    const queueClearError = assertRpcError(queueClear, -32003, 'queue.clear unavailable')
    assert.equal(queueClearError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(queueClearError.data?.services, ['agents'])

    const planGet = await peer.request('plan.get', { sessionId: 'session-a' })
    const planGetError = assertRpcError(planGet, -32003, 'plan.get unavailable')
    assert.equal(planGetError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(planGetError.data?.services, ['planMode'])
    const planSet = await peer.request('plan.set', { sessionId: 'session-a', active: true })
    const planSetError = assertRpcError(planSet, -32003, 'plan.set unavailable')
    assert.equal(planSetError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(planSetError.data?.services, ['planMode'])
    const recap = await peer.request('recap.generate', { sessionId: 'session-a' })
    const recapError = assertRpcError(recap, -32003, 'recap.generate unavailable')
    assert.equal(recapError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.equal(recapError.data?.feature, 'recap')
    assert.deepEqual(recapError.data?.services, ['llm', 'agents'])
    const btwAsk = await peer.request('btw.ask', { sessionId: 'session-a', question: 'Why?' })
    const btwAskError = assertRpcError(btwAsk, -32003, 'btw.ask unavailable')
    assert.equal(btwAskError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.equal(btwAskError.data?.feature, 'btw')
    assert.deepEqual(btwAskError.data?.services, ['llm', 'agents'])
    const btwCancel = await peer.request('btw.cancel', { sessionId: 'session-a' })
    const btwCancelError = assertRpcError(btwCancel, -32003, 'btw.cancel unavailable')
    assert.equal(btwCancelError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.deepEqual(btwCancelError.data?.services, ['llm', 'agents'])
    const cut = await peer.request('sessions.cut', { sessionId: 'session-a', mode: 'fork-session' })
    const cutError = assertRpcError(cut, -32003, 'sessions.cut unavailable')
    assert.equal(cutError.data?.code, 'FEATURE_UNAVAILABLE')
    assert.equal(cutError.data?.feature, 'session-cut')
    assert.deepEqual(cutError.data?.services, ['sessions', 'agents', 'sessionPersistence'])

    await mock.dispose()
    for (const event of PLUGIN_EVENTS) {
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

const root = await mkdtemp(path.join(os.tmpdir(), 'dsh-acp-completion-p2-'))
try {
  await runGoalsScenario(root)
  await runPlanScenario(root)
  await runQueueScenario(root)
  await runQueueAttachmentsAbsentScenario(root)
  await runPlanQueueInternalScenario(root)
  await runAbsentScenario(root)
  console.log('dsh-acp-completion p2: PASS (goals state/control/events/errors/absent, plan get/set/pending/events/projection/resync/errors/absent, queue list/submit/update/clear/events/errors/absent, internal queue metadata/clear/coalescing, recap/btw absent, cleanup, stdout silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
