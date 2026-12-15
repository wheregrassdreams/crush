/**
 * DSH ACP-completion sideband plugin (P0 feature batch).
 *
 * Listens on a loopback Unix domain socket (or 127.0.0.1 TCP fallback) and
 * forwards live assistant-stream frames and durable session events to
 * authenticated local clients. Never writes stdout: the ACP profile reserves
 * stdout for ACP JSON-RPC frames.
 *
 * All DSH services are optional lookups through ctx.get(); missing services
 * never fail plugin startup. The loader row injects [acpAppStartup] so this
 * plugin applies only after the ACP app accepts the invocation.
 *
 * Node built-ins only: no @deepseek-ai imports and no dependencies.
 */

import { createHash, randomBytes, timingSafeEqual } from 'node:crypto'
import { chmod, mkdir, open, readFile, rename, unlink } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'

/** Stable Cordis plugin name for loader diagnostics. */
export const name = 'acp-completion-sideband'

/** No required services: optional services are read with ctx.get() on demand. */
export const inject = []

const PLUGIN_NAME = '@local/dsh-acp-completion'
const PLUGIN_VERSION = '0.1.0'
const PROTOCOL_VERSION = 1
const DISCOVERY_SCHEMA_VERSION = 1
const DEFAULT_MAX_MESSAGE_BYTES = 16 * 1024 * 1024
const KNOWN_CHANNELS = new Set(['stream', 'session', 'commands', 'user-questions', 'permissions', 'jobs'])

/**
 * Feature manifest advertised during initialize. `ready` features are
 * implemented; `planned` entries make the contract visible and report whether
 * their optional DSH services currently resolve.
 */
const FEATURES = [
  {
    name: 'streaming',
    version: 1,
    state: 'ready',
    methods: ['assistant/stream'],
  },
  {
    name: 'session-events',
    version: 1,
    state: 'ready',
    methods: ['session/event'],
  },
  {
    name: 'resync',
    version: 1,
    state: 'planned',
    methods: ['subscribe', 'session/resync'],
    services: ['sessions', 'sessionQuery'],
  },
  {
    name: 'commands',
    version: 1,
    state: 'ready',
    methods: ['commands.list', 'commands.execute', 'commands/changed'],
    services: ['commands'],
  },
  {
    name: 'user-questions',
    version: 1,
    state: 'ready',
    methods: [
      'userQuestions/request',
      'userQuestions/answer',
      'userQuestions/cancel',
      'userQuestions/resolved',
      'userQuestions/cancelled',
    ],
    services: ['userQuestions'],
  },
  {
    name: 'permissions',
    version: 1,
    state: 'ready',
    methods: [
      'permissions.catalog',
      'permissions.current',
      'permissions.set',
      'permissions/catalog-changed',
      'permissions/changed',
      'approval/request',
    ],
    services: ['permissionPresets', 'approval'],
  },
  {
    name: 'subagents',
    version: 1,
    state: 'planned',
    methods: ['subagents/update', 'subagents/list', 'subagents/transcript', 'subagents/prompt', 'subagents/interrupt'],
    services: ['subagents', 'sessionQuery'],
  },
  {
    name: 'compaction',
    version: 1,
    state: 'planned',
    methods: ['compaction/update', 'compaction/summary'],
    services: ['compaction'],
  },
  {
    name: 'goals',
    version: 1,
    state: 'planned',
    methods: ['goals/state', 'goals/get', 'goals/control'],
    services: ['goals'],
  },
  {
    name: 'sessions',
    version: 1,
    state: 'planned',
    methods: [
      'session/list',
      'session/metadata',
      'session/rename',
      'session/fork',
      'session/transcript',
      'session/cancel',
      'session/updated',
    ],
    services: ['sessions', 'sessionQuery', 'sessionTitle'],
  },
  {
    name: 'queue',
    version: 1,
    state: 'planned',
    methods: ['queue/list', 'queue/submit', 'queue/update', 'queue/updated'],
    services: ['sessions', 'agents'],
  },
  {
    name: 'jobs',
    version: 1,
    state: 'ready',
    methods: ['jobs.list', 'jobs.get', 'jobs.output', 'jobs.kill', 'jobs/event'],
    services: ['jobs'],
  },
]

/** Map DSH UserQuestionError codes to sideband errors. */
function mapUserQuestionError(error, fallbackRpcCode) {
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = error?.message ?? 'User question operation failed'
  switch (code) {
    case 'BAD_ANSWER':
      return new RpcError(ERRORS.INVALID_PARAMS, message, { code })
    case 'REPLY_QUEUED':
      return new RpcError(ERRORS.CONFLICT, message, { code })
    case 'CALLER_NOT_LIVE':
    case 'DELEGATED_CALLER':
      return new RpcError(ERRORS.NOT_FOUND, message, { code })
    case 'ASK_CANCELLED':
    case 'ASK_ABORTED':
      return new RpcError(ERRORS.CANCELLED, message, { code })
    default:
      return new RpcError(fallbackRpcCode, message, { ...(code === undefined ? {} : { code }) })
  }
}

/** Read an optional service without failing startup when it is absent. */
function safeGet(ctx, serviceName) {
  try {
    if (ctx !== undefined && ctx !== null && typeof ctx.get === 'function') {
      return ctx.get(serviceName)
    }
  } catch {
    // Optional lookup failures must not fail the sideband.
  }
  return undefined
}

/** Build the live feature manifest for a handshake or `features` request. */
function buildFeatures(ctx) {
  const manifest = {}
  for (const definition of FEATURES) {
    const entry = {
      version: definition.version,
      state: definition.state,
      methods: [...definition.methods],
    }
    if (definition.services !== undefined) {
      entry.services = [...definition.services]
      entry.servicesAvailable = definition.services.every(serviceName => safeGet(ctx, serviceName) !== undefined)
    }
    manifest[definition.name] = entry
  }
  return manifest
}

/** Read a non-empty environment string. */
function envString(env, key) {
  const value = env?.[key]
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined
}

/** Read an environment integer, if valid. */
function envNumber(env, key) {
  const raw = envString(env, key)
  if (raw === undefined || !/^\d+$/u.test(raw)) return undefined
  const parsed = Number(raw)
  return Number.isSafeInteger(parsed) ? parsed : undefined
}

/** Clamp a positive integer option. */
function positiveInteger(value, fallback) {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0 ? value : fallback
}

/** Validate an optional TCP port (0 selects an ephemeral port). */
function tcpPort(value, fallback) {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 && value <= 65535 ? value : fallback
}

/** Validate a non-negative safe integer option. */
function nonNegativeInteger(value, fallback) {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 ? value : fallback
}

/** True for a plain (non-array, non-null) object. */
function isRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

/** Validate a required non-empty string parameter. */
function requiredString(params, field) {
  const value = params?.[field]
  if (typeof value !== 'string' || value.trim() === '') {
    throw new RpcError(ERRORS.INVALID_PARAMS, `${field} must be a non-empty string`, {
      code: 'INVALID_PARAMS',
      field,
    })
  }
  return value
}

/** Validate an optional non-empty string parameter. */
function optionalString(params, field) {
  if (params === undefined || params === null || !Object.hasOwn(params, field) || params[field] === undefined) {
    return undefined
  }
  const value = params[field]
  if (typeof value !== 'string' || value.trim() === '') {
    throw new RpcError(ERRORS.INVALID_PARAMS, `${field} must be a non-empty string`, {
      code: 'INVALID_PARAMS',
      field,
    })
  }
  return value
}

/** JSON-RPC error carrying a stable code and optional data. */
class RpcError extends Error {
  constructor(code, message, data) {
    super(message)
    this.name = 'RpcError'
    this.rpcCode = code
    this.data = data
  }
}

/** Typed error for an unmounted optional DSH service. */
function featureUnavailable(feature, services) {
  return new RpcError(ERRORS.FEATURE_UNAVAILABLE, `Feature unavailable: ${feature}`, {
    code: 'FEATURE_UNAVAILABLE',
    feature,
    services,
  })
}

/** Resolve the exact live Agent for a session id. */
function getAgent(ctx, sessionId) {
  if (typeof sessionId !== 'string' || sessionId === '') return undefined
  try {
    const agents = safeGet(ctx, 'agents')
    if (agents !== undefined && typeof agents.get === 'function') {
      const agent = agents.get(sessionId)
      if (agent !== undefined) return agent
    }
  } catch {
    // Optional lookup failure falls back to sessions below.
  }
  return undefined
}

/** Resolve a live Session, preferring the Agent's exact session instance. */
function getSession(ctx, sessionId) {
  if (typeof sessionId !== 'string' || sessionId === '') return undefined
  const agent = getAgent(ctx, sessionId)
  if (agent?.session !== undefined) return agent.session
  try {
    const sessions = safeGet(ctx, 'sessions')
    if (sessions !== undefined && typeof sessions.get === 'function') {
      const session = sessions.get(sessionId)
      if (session !== undefined) return session
    }
  } catch {
    // Missing session store means the session is not live.
  }
  return undefined
}

/** Resolve an Agent-shaped subject for command registry calls. */
function getCommandAgent(ctx, sessionId) {
  const agent = getAgent(ctx, sessionId)
  if (agent !== undefined) return agent
  const session = getSession(ctx, sessionId)
  if (session === undefined) return undefined
  return { id: sessionId, session }
}

/** Snapshot live Session events through the supported accessors. */
function sessionEvents(session) {
  try {
    if (typeof session?.snapshotEvents === 'function') {
      const snapshot = session.snapshotEvents()
      if (Array.isArray(snapshot)) return snapshot
    }
    if (Array.isArray(session?.events)) return session.events
  } catch {
    // A malformed Session never breaks an observer notification.
  }
  return []
}

/** Read the last value of a field from durable session events of one type. */
function foldLastEventField(events, type, field) {
  let value
  for (const event of events) {
    if (event?.type !== type) continue
    const next = event?.data?.[field]
    if (typeof next === 'string') value = next
  }
  return value
}

/** List live session ids known through the Agent/Session stores. */
function liveSessionIds(ctx) {
  const ids = new Set()
  try {
    const agents = safeGet(ctx, 'agents')
    if (agents !== undefined && typeof agents.list === 'function') {
      for (const agent of agents.list() ?? []) {
        const id = sessionIdOf(agent)
        if (id !== undefined) ids.add(id)
      }
    }
  } catch {
    // Optional service.
  }
  try {
    const sessions = safeGet(ctx, 'sessions')
    if (sessions !== undefined && typeof sessions.list === 'function') {
      for (const session of sessions.list() ?? []) {
        const id = sessionIdOf(session)
        if (id !== undefined) ids.add(id)
      }
    }
  } catch {
    // Optional service.
  }
  return [...ids]
}

/** Build a DSH-compatible UserQuestionError shape without importing DSH. */
function userQuestionError(code, message) {
  const error = new Error(message)
  error.name = 'UserQuestionError'
  error.code = code
  return error
}

/** Validate and normalize one AskUserQuestionAnswer batch. */
function validateAnswerBatch(questions, rawAnswers) {
  const questionIds = questions.map(question => question?.id)
  const bad = message => new RpcError(ERRORS.INVALID_PARAMS, message, { code: 'BAD_ANSWER' })
  if (!Array.isArray(rawAnswers)) throw bad('answers must be an array')
  const seen = new Set()
  const answers = rawAnswers.map(item => {
    if (!isRecord(item) || typeof item.id !== 'string') throw bad('each answer requires a string id')
    if (seen.has(item.id)) throw bad(`duplicate answer for question ${JSON.stringify(item.id)}`)
    seen.add(item.id)
    if (!Array.isArray(item.selected) || item.selected.some(label => typeof label !== 'string')) {
      throw bad(`answer ${JSON.stringify(item.id)} selected must be an array of strings`)
    }
    if (item.custom !== undefined && typeof item.custom !== 'string') {
      throw bad(`answer ${JSON.stringify(item.id)} custom must be a string when supplied`)
    }
    return {
      id: item.id,
      selected: [...item.selected],
      ...(item.custom === undefined ? {} : { custom: item.custom }),
    }
  })
  if (seen.size !== questionIds.length || questionIds.some(id => !seen.has(id))) {
    throw bad('answer batch must name each question id exactly once')
  }
  return { answers }
}

/** Map a DSH error with a `code` property to a sideband RpcError. */
function mapCodedError(error, fallbackCode, fallbackMessage, mapping = {}) {
  const code = typeof error?.code === 'string' ? error.code : undefined
  if (code !== undefined && Object.hasOwn(mapping, code)) {
    const mapped = mapping[code]
    return new RpcError(mapped.rpcCode, error?.message ?? fallbackMessage, {
      code: mapped.code ?? code,
    })
  }
  return new RpcError(fallbackCode, error?.message ?? fallbackMessage, {
    ...(code === undefined ? {} : { code }),
  })
}

/** Resolve transport, socket, discovery, token, and limit options. */
function resolveOptions(config, env) {
  const configuredTransport = config.transport ?? envString(env, 'DSH_SIDEBAND_TRANSPORT')
  const transport = configuredTransport === 'tcp'
    ? 'tcp'
    : configuredTransport === 'unix'
      ? 'unix'
      : process.platform === 'win32'
        ? 'tcp'
        : 'unix'

  const runtimeDir = envString(env, 'XDG_RUNTIME_DIR') ?? os.tmpdir()
  const uid = typeof process.getuid === 'function' ? process.getuid() : 'user'
  const configuredSocket = config.socketPath ?? envString(env, 'DSH_SIDEBAND_SOCKET')
  const socketPath = configuredSocket ?? path.join(runtimeDir, `dsh-acp-completion-${uid}-${process.pid}.sock`)

  const configuredDiscovery = config.discoveryFile ?? envString(env, 'DSH_SIDEBAND_DISCOVERY')
  const discoveryOff = config.discovery === false
    || config.discoveryFile === false
    || configuredDiscovery === 'off'
    || configuredDiscovery === 'false'
  const discoveryFile = discoveryOff
    ? undefined
    : configuredDiscovery ?? path.join(runtimeDir, `dsh-acp-completion-${uid}.json`)

  const configuredToken = typeof config.token === 'string' && config.token !== ''
    ? config.token
    : envString(env, 'DSH_SIDEBAND_TOKEN')
  const token = configuredToken ?? randomBytes(32).toString('base64url')

  const maxMessageBytes = positiveInteger(
    config.maxMessageBytes ?? envNumber(env, 'DSH_SIDEBAND_MAX_MESSAGE_BYTES'),
    DEFAULT_MAX_MESSAGE_BYTES,
  )
  const configuredTcpPort = tcpPort(config.tcpPort ?? envNumber(env, 'DSH_SIDEBAND_TCP_PORT'), 0)
  const questionTimeoutMs = nonNegativeInteger(
    config.questionTimeoutMs ?? envNumber(env, 'DSH_SIDEBAND_QUESTION_TIMEOUT_MS'),
    0,
  )

  return {
    transport,
    socketPath,
    explicitSocket: configuredSocket !== undefined,
    discoveryFile,
    token,
    maxMessageBytes,
    tcpHost: '127.0.0.1',
    tcpPort: configuredTcpPort,
    questionTimeoutMs,
  }
}

/** Constant-time bearer-token comparison. */
function tokenEquals(provided, expected) {
  if (typeof provided !== 'string' || typeof expected !== 'string') return false
  const left = createHash('sha256').update(provided, 'utf8').digest()
  const right = createHash('sha256').update(expected, 'utf8').digest()
  return timingSafeEqual(left, right)
}

/** JSON-RPC error codes used by the sideband. */
const ERRORS = {
  PARSE: -32700,
  INVALID_REQUEST: -32600,
  METHOD_NOT_FOUND: -32601,
  INVALID_PARAMS: -32602,
  INTERNAL: -32603,
  UNAUTHENTICATED: -32001,
  UNSUPPORTED_PROTOCOL: -32002,
  FEATURE_UNAVAILABLE: -32003,
  STALE_REVISION: -32004,
  NOT_FOUND: -32005,
  CANCELLED: -32006,
  CONFLICT: -32007,
}

/** Map a DSH StreamChunk to the sideband delta vocabulary. */
function mapDelta(chunk) {
  if (chunk === null || typeof chunk !== 'object') {
    return { kind: 'unknown', raw: chunk }
  }
  switch (chunk.type) {
    case 'block-start':
      return { kind: 'block-start', index: chunk.index, blockType: chunk.blockType }
    case 'text-delta':
      return { kind: 'text-delta', index: chunk.index, text: chunk.text }
    case 'reasoning-delta':
      return { kind: 'reasoning-delta', index: chunk.index, text: chunk.text }
    case 'tool-call-delta':
      return {
        kind: 'tool-call-delta',
        index: chunk.index,
        callId: String(chunk.id),
        ...(chunk.name === undefined ? {} : { name: chunk.name }),
        argumentsDelta: chunk.argumentsDelta,
      }
    case 'block-end':
      return { kind: 'block-end', index: chunk.index, block: chunk.block }
    case 'usage':
      return { kind: 'usage', usage: chunk.usage }
    case 'finish':
      return {
        kind: 'finish',
        reason: chunk.reason,
        ...(chunk.replayState === undefined ? {} : { replayState: chunk.replayState }),
      }
    default:
      return { kind: 'unknown', raw: chunk }
  }
}

/** Map one Agent AssistantStreamFrame to the sideband `assistant/stream` params. */
function mapStreamFrame(sessionId, frame) {
  if (frame === null || typeof frame !== 'object') return undefined
  const attemptId = frame.attemptId === undefined ? undefined : String(frame.attemptId)
  if (attemptId === undefined) return undefined
  switch (frame.type) {
    case 'start':
      return {
        type: 'start',
        sessionId,
        attemptId,
        revision: frame.revision,
        turn: frame.turn,
        step: frame.step,
      }
    case 'chunk':
      return {
        type: 'chunk',
        sessionId,
        attemptId,
        revision: frame.revision,
        index: frame.index,
        time: frame.time,
        delta: mapDelta(frame.chunk),
      }
    case 'end': {
      const outcome = frame.outcome?.kind === 'committed'
        ? {
          kind: 'committed',
          eventType: frame.outcome.eventType,
          seq: frame.outcome.seq,
        }
        : { kind: 'abandoned' }
      return {
        type: 'end',
        sessionId,
        attemptId,
        revision: frame.revision,
        index: frame.index,
        outcome,
      }
    }
    default:
      return undefined
  }
}

/** Extract a session id from a DSH Session-like or Agent-like object. */
function sessionIdOf(subject) {
  const id = subject?.id ?? subject?.session?.id ?? subject?.header?.id
  return typeof id === 'string' && id !== '' ? id : undefined
}

/** One authenticated NDJSON client connection. */
class Connection {
  constructor(sideband, socket) {
    this.sideband = sideband
    this.socket = socket
    this.initialized = false
    this.subscription = undefined
    this.destroyed = false
    this.pending = Buffer.alloc(0)
    this.queue = Promise.resolve()
    this.inflight = new Map()
    this.cleaned = false

    socket.on('error', () => {})
    socket.on('close', () => {
      this.cleanup()
    })
    socket.on('data', chunk => this.onData(chunk))
    socket.on('end', () => {
      if (!socket.destroyed) socket.end()
    })
  }

  send(message) {
    if (this.destroyed || this.socket.destroyed) return
    try {
      this.socket.write(`${JSON.stringify(message)}\n`)
    } catch {
      // Transport write failures are contained; the close handler cleans up.
    }
  }

  sendResult(id, result) {
    this.send({ jsonrpc: '2.0', id, result })
  }

  sendError(id, code, message, data) {
    this.send({
      jsonrpc: '2.0',
      id: id === undefined ? null : id,
      error: { code, message, ...(data === undefined ? {} : { data }) },
    })
  }

  sendNotification(method, params) {
    this.send({ jsonrpc: '2.0', method, params })
  }

  /** Idempotently release per-connection resources and notify the sideband. */
  cleanup() {
    if (this.cleaned) return
    this.cleaned = true
    this.destroyed = true
    this.subscription = undefined
    this.abortInflight()
    this.sideband.connections.delete(this)
    this.sideband.connectionClosed(this)
  }

  /** Abort every in-flight abortable client request on this connection. */
  abortInflight() {
    for (const controller of this.inflight.values()) {
      try {
        controller.abort()
      } catch {
        // Already aborted.
      }
    }
    this.inflight.clear()
  }

  /** Abort one in-flight request, if present. */
  abortRequest(id) {
    const controller = this.inflight.get(id)
    if (controller === undefined) return false
    try {
      controller.abort()
    } catch {
      // Already aborted.
    }
    return true
  }

  /** Flush a final error response, then stop sending and accept no more input. */
  rejectAndClose(id, code, message, data) {
    this.sendError(id, code, message, data)
    this.destroyed = true
    try {
      this.socket.end()
    } catch {
      // Already closed.
    }
    this.cleanup()
  }

  destroy() {
    this.destroyed = true
    this.abortInflight()
    try {
      this.socket.destroy()
    } catch {
      // Already closed.
    }
    this.cleanup()
  }

  onData(chunk) {
    if (this.destroyed || this.sideband.closed) return
    this.pending = this.pending.length === 0 ? chunk : Buffer.concat([this.pending, chunk])
    let newline
    while ((newline = this.pending.indexOf(0x0a)) !== -1) {
      const lineBuffer = this.pending.subarray(0, newline)
      this.pending = this.pending.subarray(newline + 1)
      if (lineBuffer.length > this.sideband.options.maxMessageBytes) {
        this.rejectAndClose(null, ERRORS.INVALID_REQUEST, 'Message too large')
        return
      }
      const line = lineBuffer.toString('utf8').replace(/\r$/u, '')
      if (line.trim() === '') continue
      this.enqueue(line)
    }
    if (this.pending.length > this.sideband.options.maxMessageBytes) {
      this.rejectAndClose(null, ERRORS.INVALID_REQUEST, 'Message too large')
    }
  }

  enqueue(line) {
    this.queue = this.queue
      .then(() => this.handleLine(line))
      .catch(() => {})
  }

  async handleLine(line) {
    let message
    try {
      message = JSON.parse(line)
    } catch {
      this.sendError(null, ERRORS.PARSE, 'Parse error')
      return
    }
    if (message === null || typeof message !== 'object' || Array.isArray(message)) {
      this.sendError(null, ERRORS.INVALID_REQUEST, 'Invalid Request')
      return
    }
    const hasId = Object.hasOwn(message, 'id')
    const id = hasId ? message.id : undefined
    if (hasId && id !== null && typeof id !== 'string' && typeof id !== 'number') {
      this.sendError(null, ERRORS.INVALID_REQUEST, 'Invalid Request')
      return
    }
    if (message.jsonrpc !== '2.0') {
      if (hasId) this.sendError(id, ERRORS.INVALID_REQUEST, 'Invalid Request')
      return
    }
    if (typeof message.method !== 'string' || message.method === '') {
      // Response to a server-initiated request (userQuestions/request).
      if (hasId && (Object.hasOwn(message, 'result') || Object.hasOwn(message, 'error'))) {
        try {
          this.sideband.handleClientResponse(this, message)
        } catch {
          // Malformed responses never tear down the connection.
        }
        return
      }
      if (hasId) this.sendError(id, ERRORS.INVALID_REQUEST, 'Invalid Request')
      return
    }
    const isNotification = !hasId
    try {
      // Long-running requests (commands.execute, user-questions) must not
      // block later lines: $/cancel_request and userQuestions/answer may arrive
      // while the request is still pending.
      Promise.resolve(this.dispatch(message.method, message.params, id, isNotification)).catch(error => {
        if (isNotification || this.destroyed) return
        if (error instanceof RpcError) {
          this.sendError(id, error.rpcCode, error.message, error.data)
        } else {
          this.sendError(id, ERRORS.INTERNAL, 'Internal error')
        }
      })
    } catch (error) {
      if (!isNotification) {
        if (error instanceof RpcError) this.sendError(id, error.rpcCode, error.message, error.data)
        else this.sendError(id, ERRORS.INTERNAL, 'Internal error')
      }
    }
  }

  /** Abort an in-flight request from a $/cancel_request notification. */
  handleCancelRequest(params) {
    if (!isRecord(params)) return
    if (!Object.hasOwn(params, 'id')) return
    this.abortRequest(params.id)
  }

  async dispatch(method, params, id, isNotification) {
    if (!this.initialized) {
      if (method === 'initialize' && !isNotification) {
        this.handleInitialize(params, id)
        return
      }
      if (!isNotification) {
        this.rejectAndClose(id, ERRORS.UNAUTHENTICATED, 'Not authenticated: send initialize first')
      } else {
        this.destroy()
      }
      return
    }
    if (isNotification) {
      if (method === '$/cancel_request') this.handleCancelRequest(params)
      // Unknown notifications are accepted as no-ops.
      return
    }
    switch (method) {
      case 'initialize':
        this.sendError(id, ERRORS.INVALID_REQUEST, 'Already initialized')
        return
      case 'ping': {
        const result = {
          pong: true,
          protocolVersion: PROTOCOL_VERSION,
          serverTime: Date.now(),
        }
        if (params !== null && typeof params === 'object' && Object.hasOwn(params, 'echo')) {
          result.echo = params.echo
        }
        this.sendResult(id, result)
        return
      }
      case 'features':
        this.sendResult(id, {
          protocolVersion: PROTOCOL_VERSION,
          features: buildFeatures(this.sideband.ctx),
        })
        return
      case 'subscribe':
        this.handleSubscribe(params, id)
        return
      case 'unsubscribe':
        this.subscription = undefined
        this.sendResult(id, { subscriptionId: null })
        return
      case 'commands.list':
      case 'commands/list': {
        const result = this.sideband.handleCommandsList(params)
        this.sendResult(id, result)
        return
      }
      case 'commands.execute':
      case 'commands/execute': {
        const controller = new AbortController()
        if (id !== undefined && id !== null) this.inflight.set(id, controller)
        try {
          const result = await this.sideband.handleCommandsExecute(params, controller.signal)
          this.sendResult(id, result)
        } finally {
          if (id !== undefined && id !== null) this.inflight.delete(id)
        }
        return
      }
      case 'userQuestions/answer':
      case 'user-questions/answer': {
        const result = await this.sideband.handleUserQuestionAnswer(params, this)
        this.sendResult(id, result)
        return
      }
      case 'userQuestions/cancel':
      case 'user-questions/cancel': {
        const result = this.sideband.handleUserQuestionCancel(params, this)
        this.sendResult(id, result)
        return
      }
      case 'permissions.catalog':
      case 'permissions/catalog': {
        this.sendResult(id, this.sideband.handlePermissionsCatalog(params))
        return
      }
      case 'permissions.current':
      case 'permissions/current': {
        this.sendResult(id, this.sideband.handlePermissionsCurrent(params))
        return
      }
      case 'permissions.set':
      case 'permissions/set': {
        this.sendResult(id, this.sideband.handlePermissionsSet(params))
        return
      }
      case 'jobs.list':
      case 'jobs/list': {
        const result = await this.sideband.handleJobsList(params)
        this.sendResult(id, result)
        return
      }
      case 'jobs.get':
      case 'jobs/status':
      case 'jobs/get': {
        this.sendResult(id, this.sideband.handleJobsGet(params))
        return
      }
      case 'jobs.output':
      case 'jobs/output': {
        this.sendResult(id, this.sideband.handleJobsOutput(params))
        return
      }
      case 'jobs.kill':
      case 'jobs/kill': {
        this.sendResult(id, this.sideband.handleJobsKill(params))
        return
      }
      default:
        this.sendError(id, ERRORS.METHOD_NOT_FOUND, `Method not found: ${method}`)
    }
  }

  handleInitialize(params, id) {
    if (params === null || typeof params !== 'object' || Array.isArray(params)) {
      this.sendError(id, ERRORS.INVALID_PARAMS, 'initialize params must be an object')
      return
    }
    const auth = params.auth
    const validAuth = auth !== null
      && typeof auth === 'object'
      && auth.scheme === 'bearer'
      && tokenEquals(auth.token, this.sideband.options.token)
    if (!validAuth) {
      this.rejectAndClose(id, ERRORS.UNAUTHENTICATED, 'Authentication failed', { code: 'UNAUTHENTICATED' })
      return
    }
    if (params.protocolVersion !== PROTOCOL_VERSION) {
      this.rejectAndClose(
        id,
        ERRORS.UNSUPPORTED_PROTOCOL,
        `Unsupported protocol version: ${String(params.protocolVersion)}`,
        { supported: [PROTOCOL_VERSION] },
      )
      return
    }
    if (params.requestedFeatures !== undefined) {
      const requested = params.requestedFeatures
      if (!Array.isArray(requested) || requested.some(item => typeof item !== 'string')) {
        this.sendError(id, ERRORS.INVALID_PARAMS, 'requestedFeatures must be an array of strings')
        return
      }
    }
    const features = buildFeatures(this.sideband.ctx)
    const readyNames = Object.keys(features).filter(feature => features[feature].state === 'ready')
    const requestedFeatures = Array.isArray(params.requestedFeatures) ? params.requestedFeatures : undefined
    const negotiatedFeatures = requestedFeatures === undefined
      ? readyNames
      : readyNames.filter(feature => requestedFeatures.includes(feature))

    this.initialized = true
    this.sendResult(id, {
      protocolVersion: PROTOCOL_VERSION,
      server: { name: PLUGIN_NAME, version: PLUGIN_VERSION },
      authenticated: true,
      negotiatedFeatures,
      features,
      limits: { maxMessageBytes: this.sideband.options.maxMessageBytes },
    })
  }

  handleSubscribe(params, id) {
    if (params !== undefined && (params === null || typeof params !== 'object' || Array.isArray(params))) {
      this.sendError(id, ERRORS.INVALID_PARAMS, 'subscribe params must be an object')
      return
    }
    const options = params ?? {}

    let channels = ['stream', 'session']
    if (options.channels !== undefined) {
      if (!Array.isArray(options.channels) || options.channels.some(item => typeof item !== 'string')) {
        this.sendError(id, ERRORS.INVALID_PARAMS, 'channels must be an array of strings')
        return
      }
      const unknown = options.channels.filter(channel => !KNOWN_CHANNELS.has(channel))
      if (unknown.length > 0) {
        this.sendError(id, ERRORS.INVALID_PARAMS, `Unsupported channel(s): ${unknown.join(', ')}`, { supported: [...KNOWN_CHANNELS] })
        return
      }
      channels = [...new Set(options.channels)]
    }

    let wildcard = true
    let sessionIds = []
    if (options.sessions !== undefined) {
      if (!Array.isArray(options.sessions) || options.sessions.some(item => typeof item !== 'string' || item === '')) {
        this.sendError(id, ERRORS.INVALID_PARAMS, 'sessions must be an array of non-empty strings')
        return
      }
      if (!options.sessions.includes('*')) {
        wildcard = false
        sessionIds = [...new Set(options.sessions)]
      }
    }

    const cursors = this.liveCursors(wildcard, sessionIds)
    const subscriptionId = `sub-${this.sideband.nextSubscriptionId()}`
    this.subscription = {
      subscriptionId,
      wildcard,
      sessions: new Set(sessionIds),
      channels: new Set(channels),
    }
    this.sendResult(id, {
      subscriptionId,
      sessions: wildcard ? ['*'] : sessionIds,
      channels,
      cursors,
    })
  }

  /** Best-effort seq watermarks for live subscribed sessions (not a resync snapshot). */
  liveCursors(wildcard, sessionIds) {
    const cursors = {}
    try {
      const sessions = safeGet(this.sideband.ctx, 'sessions')
      if (sessions === undefined) return cursors
      if (wildcard) {
        if (typeof sessions.list !== 'function') return cursors
        for (const session of sessions.list()) {
          const id = sessionIdOf(session)
          if (id !== undefined) cursors[id] = typeof session.seq === 'number' ? session.seq : 0
        }
      } else if (typeof sessions.get === 'function') {
        for (const id of sessionIds) {
          const session = sessions.get(id)
          if (session !== undefined) cursors[id] = typeof session.seq === 'number' ? session.seq : 0
        }
      }
    } catch {
      // Cursors are advisory only.
    }
    return cursors
  }

  matches(sessionId, channel) {
    const subscription = this.subscription
    if (!this.initialized || subscription === undefined) return false
    if (!subscription.channels.has(channel)) return false
    // Global feature notifications (commands/changed, catalog changes) carry
    // no session id and reach every subscriber of their channel.
    if (sessionId === undefined || sessionId === null) return true
    return subscription.wildcard || subscription.sessions.has(sessionId)
  }
}

/** Loopback sideband server plus its Cordis subscriptions and cleanup. */
class Sideband {
  constructor(ctx, config) {
    this.ctx = ctx
    this.options = resolveOptions(config ?? {}, process.env)
    this.server = undefined
    this.socketPath = undefined
    this.transportInfo = undefined
    this.discoveryWritten = false
    this.discoveryOwned = false
    this.connections = new Set()
    this.disposers = []
    this.closed = false
    this.closing = undefined
    this.starting = undefined
    this.subscriptionSeq = 0
    this.questionSeq = 0
    this.approvalSeq = 0
    this.pendingQuestions = new Map()
    this.pendingByCallId = new Map()
    this.pendingByQuestionId = new Map()
    this.jobsSubscribed = false
  }

  nextSubscriptionId() {
    this.subscriptionSeq += 1
    return String(this.subscriptionSeq)
  }

  start() {
    this.subscribe()
    this.starting = this.listen()
    return this.starting
  }

  subscribe() {
    this.subscribeEvent('agent/assistant-stream', payload => this.handleStream(payload), { global: true })
    this.subscribeEvent('session/event', (session, event) => this.handleSessionEvent(session, event), { global: true })
    this.subscribeEvent('commands/change', () => this.handleCommandsChange(), { global: true })
    this.subscribeEvent(
      'permission-presets/catalog-changed',
      () => this.handlePermissionCatalogChanged(),
      { global: true },
    )
    this.subscribeEvent(
      'user-questions/request',
      (request, next) => this.handleUserQuestionRequest(request, next),
      { global: true, prepend: true },
    )
    // Observe approvals before dsh-acp's answerer consumes the waterfall, then
    // delegate unchanged. Sideband never answers an approval request itself.
    this.subscribeEvent(
      'approval/request',
      (request, next) => this.observeApprovalRequest(request, next),
      { global: true, prepend: true },
    )
    this.ensureJobsSubscription()
  }

  /** Register one optional Cordis listener with contained failure. */
  subscribeEvent(event, handler, options) {
    try {
      const dispose = this.ctx.on(event, handler, options)
      if (typeof dispose === 'function') this.disposers.push(dispose)
    } catch {
      // Event bus or event unavailable: other listeners still work.
    }
  }

  /** Subscribe lazily to the optional jobs event stream, once. */
  ensureJobsSubscription() {
    if (this.closed || this.jobsSubscribed) return
    const jobs = safeGet(this.ctx, 'jobs')
    if (jobs === undefined || jobs.events === undefined || typeof jobs.events.subscribe !== 'function') return
    try {
      const dispose = jobs.events.subscribe({ owners: 'all' }, event => this.handleJobEvent(event))
      this.jobsSubscribed = true
      if (typeof dispose === 'function') this.disposers.push(dispose)
    } catch {
      // Optional jobs event stream unavailable.
    }
  }

  handleStream(payload) {
    try {
      const agent = payload?.agent
      const frame = payload?.frame
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      const params = mapStreamFrame(sessionId, frame)
      if (params === undefined) return
      this.broadcast('stream', sessionId, 'assistant/stream', params)
    } catch {
      // Malformed or non-serializable frames must not break other listeners.
    }
  }

  handleSessionEvent(session, event) {
    try {
      const sessionId = sessionIdOf(session)
      if (sessionId === undefined || event === null || typeof event !== 'object') return
      this.broadcast('session', sessionId, 'session/event', { sessionId, event })
      if (
        event.type === 'permission/preset'
        || event.type === 'sandbox/mode'
        || event.type === 'approval/policy'
      ) {
        try {
          const state = this.permissionState(session, sessionId, { requireService: false })
          this.broadcast('permissions', sessionId, 'permissions/changed', {
            ...state,
            ...(event.seq === undefined ? {} : { seq: event.seq }),
          })
        } catch {
          // A malformed permission fold must not break event forwarding.
        }
      }
      if (event.type === 'job/registered' || event.type === 'job/settled') {
        this.broadcast('jobs', sessionId, 'jobs/event', {
          type: event.type === 'job/registered' ? 'registered' : 'settled',
          source: 'session',
          sessionId,
          ...(event.seq === undefined ? {} : { seq: event.seq }),
          ...(event.time === undefined ? {} : { time: event.time }),
          data: event.data,
        })
      }
    } catch {
      // Contain mapping/serialization failures.
    }
  }

  /** Eligible authenticated connections for a channel/session notification. */
  eligibleConnections(sessionId, channel) {
    const result = []
    for (const connection of this.connections) {
      if (connection.destroyed || connection.socket.destroyed) continue
      if (!connection.initialized) continue
      if (!connection.matches(sessionId, channel)) continue
      result.push(connection)
    }
    return result
  }

  /** Notify connections about one pending question resolution/cancellation. */
  broadcastQuestionNotification(method, pending, reason) {
    this.broadcast('user-questions', pending.sessionId, method, {
      requestId: pending.requestId,
      ...(pending.sessionId === undefined ? {} : { sessionId: pending.sessionId }),
      ...(pending.callId === undefined ? {} : { callId: pending.callId }),
      reason,
    })
  }

  /** Create a pending question entry and index it by request/call/question id. */
  registerPendingQuestion(pending) {
    this.pendingQuestions.set(pending.requestId, pending)
    if (pending.callId !== undefined) this.pendingByCallId.set(String(pending.callId), pending.requestId)
    for (const id of pending.questionIds) this.pendingByQuestionId.set(String(id), pending.requestId)
  }

  /** Remove a settled question from every index. */
  unregisterPendingQuestion(pending) {
    if (this.pendingQuestions.get(pending.requestId) === pending) {
      this.pendingQuestions.delete(pending.requestId)
    }
    if (pending.callId !== undefined
      && this.pendingByCallId.get(String(pending.callId)) === pending.requestId) {
      this.pendingByCallId.delete(String(pending.callId))
    }
    for (const id of pending.questionIds) {
      if (this.pendingByQuestionId.get(String(id)) === pending.requestId) {
        this.pendingByQuestionId.delete(String(id))
      }
    }
    if (pending.timer !== undefined) {
      clearTimeout(pending.timer)
      pending.timer = undefined
    }
    if (pending.signal !== undefined && pending.onAbort !== undefined) {
      pending.signal.removeEventListener('abort', pending.onAbort)
    }
  }

  /** Find a pending question by request, call, or question id. */
  findPendingQuestion(params) {
    if (!isRecord(params)) return undefined
    if (typeof params.requestId === 'string' && params.requestId !== '') {
      return this.pendingQuestions.get(params.requestId)
    }
    if (typeof params.callId === 'string' && params.callId !== '') {
      const requestId = this.pendingByCallId.get(params.callId)
      if (requestId !== undefined) return this.pendingQuestions.get(requestId)
    }
    if (typeof params.questionId === 'string' && params.questionId !== '') {
      const requestId = this.pendingByQuestionId.get(params.questionId)
      if (requestId !== undefined) return this.pendingQuestions.get(requestId)
    }
    return undefined
  }

  /** Resolve one pending question with a validated answer batch. */
  settleQuestionAnswer(pending, rawAnswers) {
    if (pending.settled) return
    const answer = validateAnswerBatch(pending.questions, rawAnswers)
    pending.settled = true
    this.unregisterPendingQuestion(pending)
    pending.resolve(answer)
    this.broadcastQuestionNotification('userQuestions/resolved', pending, 'answered')
  }

  /** Cancel/reject one pending question with a DSH-compatible error. */
  settleQuestionCancel(pending, reason, error) {
    if (pending.settled) return
    pending.settled = true
    this.unregisterPendingQuestion(pending)
    pending.reject(error)
    this.broadcastQuestionNotification('userQuestions/cancelled', pending, reason)
  }

  /** Cancel every pending question (connection loss or plugin disposal). */
  cancelAllPendingQuestions(reason, code, message) {
    for (const pending of [...this.pendingQuestions.values()]) {
      this.settleQuestionCancel(pending, reason, userQuestionError(code, message))
    }
  }

  /** Connection closed: drop it from pending question answerer sets. */
  connectionClosed(connection) {
    for (const pending of [...this.pendingQuestions.values()]) {
      if (!pending.connections.delete(connection)) continue
      if (pending.connections.size === 0 && !pending.settled) {
        this.settleQuestionCancel(
          pending,
          'disconnected',
          userQuestionError('ASK_CANCELLED', 'The sideband client disconnected before answering'),
        )
      }
    }
  }

  broadcast(channel, sessionId, method, params) {
    if (this.closed) return
    let payload
    try {
      payload = `${JSON.stringify({ jsonrpc: '2.0', method, params })}\n`
    } catch {
      return
    }
    for (const connection of this.connections) {
      if (!connection.matches(sessionId, channel)) continue
      if (connection.destroyed || connection.socket.destroyed) continue
      try {
        connection.socket.write(payload)
      } catch {
        // Per-connection write failures are contained.
      }
    }
  }

  /** Resolve an optional DSH service with required methods, or throw -32003. */
  requireService(name, methods, feature) {
    const service = safeGet(this.ctx, name)
    if (service === undefined || methods.some(method => typeof service?.[method] !== 'function')) {
      throw featureUnavailable(feature, [name])
    }
    return service
  }

  /** Resolve an exact live Agent for command execution/list. */
  requireAgent(sessionId) {
    const agent = getCommandAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    return agent
  }

  /** Resolve a live Session for permission mutations/queries. */
  requireSession(sessionId) {
    const session = getSession(this.ctx, sessionId)
    if (session === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    return session
  }

  /** Handle commands.list / commands/list. */
  handleCommandsList(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'commands.list params must be an object')
    }
    const sessionId = requiredString(params ?? {}, 'sessionId')
    const commands = this.requireService('commands', ['list'], 'commands')
    const agent = this.requireAgent(sessionId)
    let raw
    try {
      raw = commands.list(agent)
    } catch (error) {
      throw mapCodedError(error, ERRORS.INTERNAL, 'commands.list failed', {
        SESSION_NOT_LIVE: { rpcCode: ERRORS.NOT_FOUND, code: 'SESSION_NOT_LIVE' },
      })
    }
    if (!Array.isArray(raw)) {
      throw new RpcError(ERRORS.INTERNAL, 'commands.list returned a non-array result')
    }
    const descriptors = []
    for (const descriptor of raw) {
      if (!isRecord(descriptor) || typeof descriptor.name !== 'string') continue
      const input = descriptor.input === undefined ? undefined : descriptor.input
      descriptors.push({
        ...descriptor,
        ...(isRecord(input) && typeof input.hint === 'string'
          ? { inputHint: input.hint }
          : {}),
        source: typeof descriptor.definitionId === 'string'
          ? descriptor.definitionId
          : 'global',
      })
    }
    return { sessionId, commands: descriptors }
  }

  /** Handle commands.execute / commands/execute with AbortSignal support. */
  async handleCommandsExecute(params, signal) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'commands.execute params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const line = requiredString(params, 'line')
    let attachments = []
    if (params.attachments !== undefined) {
      if (!Array.isArray(params.attachments)) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'attachments must be an array', {
          code: 'INVALID_PARAMS',
          field: 'attachments',
        })
      }
      attachments = params.attachments
    }
    const commands = this.requireService('commands', ['execute'], 'commands')
    const agent = this.requireAgent(sessionId)
    let execution
    try {
      execution = await commands.execute(agent, line, attachments, signal)
    } catch (error) {
      if (signal?.aborted === true || error?.name === 'AbortError' || error?.code === 'ABORT_ERR') {
        throw new RpcError(ERRORS.CANCELLED, 'Command execution cancelled', { code: 'CANCELLED' })
      }
      const mapped = mapCodedError(error, ERRORS.INTERNAL, 'commands.execute failed', {
        SESSION_NOT_LIVE: { rpcCode: ERRORS.NOT_FOUND, code: 'SESSION_NOT_LIVE' },
      })
      if (typeof error?.code !== 'string') mapped.data = { ...mapped.data, code: 'COMMAND_FAILED' }
      throw mapped
    }
    if (execution === undefined || execution === null) {
      return { matched: false }
    }
    if (!isRecord(execution) || !isRecord(execution.result)) {
      throw new RpcError(ERRORS.INTERNAL, 'commands.execute returned an invalid result')
    }
    const result = execution.result
    return {
      matched: true,
      commandId: execution.commandId,
      result: {
        kind: result.kind,
        ...(result.text === undefined ? {} : { text: result.text }),
        ...(result.sourceEventSeq === undefined ? {} : { sourceEventSeq: result.sourceEventSeq }),
      },
    }
  }

  /** commands/change is payload-free; notify every commands subscriber. */
  handleCommandsChange() {
    this.broadcast('commands', undefined, 'commands/changed', {})
  }

  /** Handle the user-questions waterfall answerer. */
  handleUserQuestionRequest(request, next) {
    if (this.closed || !isRecord(request) || !Array.isArray(request.questions) || request.questions.length === 0) {
      return next()
    }
    const sessionId = sessionIdOf(request.agent)
    const connections = this.eligibleConnections(sessionId, 'user-questions')
    if (connections.length === 0) return next()

    let payloadQuestions
    try {
      payloadQuestions = JSON.parse(JSON.stringify(request.questions))
    } catch {
      return next()
    }
    const requestId = `uq-${++this.questionSeq}`
    const wait = isRecord(request.wait)
      ? {
        ...(request.wait.callId === undefined ? {} : { callId: request.wait.callId }),
        ...(request.wait.timed === undefined ? {} : { timed: request.wait.timed }),
      }
      : undefined
    let callId = typeof wait?.callId === 'string' ? wait.callId : undefined
    if (callId === undefined) {
      for (const question of request.questions) {
        if (typeof question?.intent?.callId === 'string') {
          callId = question.intent.callId
          break
        }
      }
    }
    const timeoutMs = this.options.questionTimeoutMs
    const createdAt = Date.now()
    const questionIds = request.questions
      .map(question => question?.id)
      .filter(id => typeof id === 'string')
    const payload = {
      requestId,
      ...(sessionId === undefined ? {} : { sessionId }),
      ...(callId === undefined ? {} : { callId }),
      ...(wait === undefined ? {} : { wait, timed: wait.timed === true }),
      questions: payloadQuestions,
      ...(timeoutMs > 0 ? { expiresAt: createdAt + timeoutMs, timeoutMs } : {}),
    }
    try {
      JSON.stringify(payload)
    } catch {
      return next()
    }
    if (request.signal?.aborted === true) {
      return Promise.reject(userQuestionError(
        'ASK_ABORTED',
        'ask_user_question was aborted before the user answered',
      ))
    }

    return new Promise((resolve, reject) => {
      const pending = {
        requestId,
        sessionId,
        callId,
        questionIds,
        questions: request.questions,
        connections: new Set(),
        resolve,
        reject,
        timer: undefined,
        signal: request.signal,
        onAbort: undefined,
        settled: false,
      }
      this.registerPendingQuestion(pending)
      if (request.signal !== undefined) {
        pending.onAbort = () => {
          this.settleQuestionCancel(
            pending,
            'aborted',
            userQuestionError('ASK_ABORTED', 'ask_user_question was aborted before the user answered'),
          )
        }
        request.signal.addEventListener('abort', pending.onAbort, { once: true })
      }
      if (timeoutMs > 0) {
        pending.timer = setTimeout(() => {
          this.settleQuestionCancel(
            pending,
            'timeout',
            userQuestionError('ASK_CANCELLED', 'ask_user_question timed out waiting for a sideband answer'),
          )
        }, timeoutMs)
        if (typeof pending.timer.unref === 'function') pending.timer.unref()
      }
      let sent = 0
      for (const connection of connections) {
        if (connection.destroyed || connection.socket.destroyed) continue
        if (this.sendServerRequest(connection, requestId, 'userQuestions/request', payload)) {
          pending.connections.add(connection)
          sent += 1
        }
      }
      if (sent === 0) {
        this.unregisterPendingQuestion(pending)
        pending.settled = true
        const fallback = next()
        Promise.resolve(fallback).then(resolve, reject)
      }
    })
  }

  /** Send one server-initiated JSON-RPC request. */
  sendServerRequest(connection, id, method, params) {
    if (connection.destroyed || connection.socket.destroyed) return false
    try {
      connection.send({ jsonrpc: '2.0', id, method, params })
      return true
    } catch {
      return false
    }
  }

  /** Handle a JSON-RPC response to a sideband userQuestions/request. */
  handleClientResponse(connection, message) {
    if (typeof message.id !== 'string') return false
    const pending = this.pendingQuestions.get(message.id)
    if (pending === undefined) return false
    if (!pending.connections.has(connection)) return true
    if (message.error !== undefined) {
      this.settleQuestionCancel(
        pending,
        'cancelled',
        userQuestionError('ASK_CANCELLED', 'The sideband client cancelled the question'),
      )
      return true
    }
    const result = message.result
    if (isRecord(result) && result.cancelled === true) {
      this.settleQuestionCancel(
        pending,
        'cancelled',
        userQuestionError('ASK_CANCELLED', 'The user cancelled the question'),
      )
      return true
    }
    const rawAnswers = isRecord(result) ? result.answers : undefined
    try {
      this.settleQuestionAnswer(pending, rawAnswers)
    } catch {
      // A malformed response leaves the request pending for another client or
      // until cancellation/timeout.
    }
    return true
  }

  /** Handle userQuestions/answer (pending request or continued callId). */
  async handleUserQuestionAnswer(params, connection) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'userQuestions/answer params must be an object')
    }
    const pending = this.findPendingQuestion(params)
    if (pending !== undefined) {
      if (!pending.connections.has(connection)) {
        throw new RpcError(ERRORS.NOT_FOUND, 'User question request is not pending for this connection', {
          code: 'REQUEST_NOT_PENDING',
        })
      }
      this.settleQuestionAnswer(pending, params.answers)
      return { accepted: true, mode: 'request' }
    }
    if (typeof params.requestId === 'string' && params.requestId !== '') {
      throw new RpcError(ERRORS.NOT_FOUND, 'User question request is not pending', {
        code: 'REQUEST_NOT_PENDING',
      })
    }
    if (typeof params.callId !== 'string' || params.callId === '') {
      throw new RpcError(ERRORS.NOT_FOUND, 'User question request is not pending', {
        code: 'REQUEST_NOT_PENDING',
      })
    }
    const sessionId = requiredString(params, 'sessionId')
    const service = this.requireService('userQuestions', ['answer'], 'user-questions')
    const agent = getAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    if (!Array.isArray(params.answers)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'answers must be an array', { code: 'BAD_ANSWER' })
    }
    let stillContinued
    try {
      stillContinued = service.answer(agent, params.callId, { answers: params.answers })
    } catch (error) {
      throw mapUserQuestionError(error, ERRORS.INTERNAL)
    }
    if (stillContinued === false) {
      throw new RpcError(ERRORS.NOT_FOUND, 'Continued user question was not found', {
        code: 'REQUEST_NOT_PENDING',
      })
    }
    return { accepted: true, mode: 'continued', stillContinued: Boolean(stillContinued) }
  }

  /** Handle userQuestions/cancel. */
  handleUserQuestionCancel(params, connection) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'userQuestions/cancel params must be an object')
    }
    const pending = this.findPendingQuestion(params)
    if (pending !== undefined) {
      if (!pending.connections.has(connection)) {
        throw new RpcError(ERRORS.NOT_FOUND, 'User question request is not pending for this connection', {
          code: 'REQUEST_NOT_PENDING',
        })
      }
      const reason = typeof params.reason === 'string' && params.reason !== ''
        ? params.reason
        : 'cancelled'
      this.settleQuestionCancel(
        pending,
        reason,
        userQuestionError('ASK_CANCELLED', 'The user cancelled the question'),
      )
      return { accepted: true, mode: 'request' }
    }
    if (typeof params.callId === 'string' && params.callId !== '') {
      // Continued calls cannot retract a queued reply; acknowledge dismissal.
      return { accepted: true, mode: 'continued' }
    }
    throw new RpcError(ERRORS.NOT_FOUND, 'User question request is not pending', {
      code: 'REQUEST_NOT_PENDING',
    })
  }

  /** Compute the complete effective permission state for one session. */
  permissionState(session, sessionId, { requirePermissionService = false } = {}) {
    let service
    if (requirePermissionService) {
      service = this.requireService('permissionPresets', ['current', 'optionOf'], 'permissions')
    } else {
      try {
        service = safeGet(this.ctx, 'permissionPresets')
      } catch {
        service = undefined
      }
    }
    const readString = read => {
      try {
        const value = read()
        return typeof value === 'string' && value !== '' ? value : undefined
      } catch {
        return undefined
      }
    }
    let current
    if (service !== undefined && typeof service.current === 'function') {
      try {
        current = service.current(session)
      } catch (error) {
        if (requirePermissionService) {
          throw mapCodedError(error, ERRORS.INTERNAL, 'permissionPresets.current failed')
        }
      }
    }
    const events = sessionEvents(session)
    if (current === undefined) {
      current = foldLastEventField(events, 'permission/preset', 'preset')
    }
    let option
    if (service !== undefined && typeof service.optionOf === 'function' && typeof current === 'string') {
      try {
        const value = service.optionOf(current)
        if (isRecord(value)) option = { ...value }
      } catch {
        // custom/unknown current may not resolve to an option.
      }
    }
    let resolved
    if (service !== undefined && typeof service.resolve === 'function'
      && typeof current === 'string' && current !== 'custom') {
      try {
        const value = service.resolve(current)
        if (isRecord(value)) resolved = value
      } catch {
        // Unavailable/reserved presets are not resolved.
      }
    }
    const sandbox = foldLastEventField(events, 'sandbox/mode', 'mode')
      ?? resolved?.sandbox
      ?? readString(() => safeGet(this.ctx, 'sandboxPolicy')?.defaultMode)
      ?? readString(() => safeGet(this.ctx, 'shell')?.sandboxMode)
    const approval = foldLastEventField(events, 'approval/policy', 'policy')
      ?? resolved?.approval
      ?? readString(() => {
        const service = safeGet(this.ctx, 'approval')
        return service?.overrideOf?.(session) ?? service?.config?.policy
      })
    return {
      sessionId,
      ...(typeof current === 'string' ? { current } : {}),
      ...(option === undefined ? {} : { option }),
      ...(sandbox === undefined ? {} : { sandbox }),
      ...(approval === undefined ? {} : { approval }),
    }
  }

  /** Handle permissions.catalog / permissions/catalog. */
  handlePermissionsCatalog(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'permissions.catalog params must be an object')
    }
    const service = this.requireService('permissionPresets', ['catalog'], 'permissions')
    const sessionId = optionalString(params ?? {}, 'sessionId')
    let catalog
    try {
      catalog = service.catalog()
    } catch (error) {
      throw mapCodedError(error, ERRORS.INTERNAL, 'permissionPresets.catalog failed')
    }
    if (!isRecord(catalog)) {
      throw new RpcError(ERRORS.INTERNAL, 'permissionPresets.catalog returned an invalid result')
    }
    const result = {
      options: Array.isArray(catalog.options) ? catalog.options : [],
      defaultOptions: Array.isArray(catalog.defaultOptions) ? catalog.defaultOptions : [],
      defaultPreset: catalog.defaultPreset,
    }
    if (sessionId !== undefined) {
      const session = this.requireSession(sessionId)
      if (typeof service.current !== 'function') {
        throw featureUnavailable('permissions', ['permissionPresets'])
      }
      try {
        result.current = service.current(session)
      } catch (error) {
        throw mapCodedError(error, ERRORS.INTERNAL, 'permissionPresets.current failed')
      }
    }
    return result
  }

  /** Handle permissions.current / permissions/current. */
  handlePermissionsCurrent(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'permissions.current params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const session = this.requireSession(sessionId)
    return this.permissionState(session, sessionId, { requirePermissionService: true })
  }

  /** Handle permissions.set / permissions/set. */
  handlePermissionsSet(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'permissions.set params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const preset = requiredString(params, 'preset')
    const service = this.requireService(
      'permissionPresets',
      ['catalog', 'set', 'current', 'optionOf'],
      'permissions',
    )
    const session = this.requireSession(sessionId)
    let catalog
    try {
      catalog = service.catalog()
    } catch (error) {
      throw mapCodedError(error, ERRORS.INTERNAL, 'permissionPresets.catalog failed')
    }
    const available = Array.isArray(catalog?.options)
      ? catalog.options.map(option => option?.value).filter(value => typeof value === 'string')
      : []
    if (preset === 'custom' || !available.includes(preset)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, `Unknown or unavailable permission preset: ${preset}`, {
        code: 'UNKNOWN_PRESET',
        preset,
        available,
      })
    }
    try {
      service.set(session, preset)
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      if (/unknown preset|not available|reserved/iu.test(message)) {
        throw new RpcError(ERRORS.INVALID_PARAMS, message, {
          code: 'UNKNOWN_PRESET',
          preset,
          available,
        })
      }
      throw mapCodedError(error, ERRORS.INTERNAL, 'permissionPresets.set failed')
    }
    return this.permissionState(session, sessionId, { requirePermissionService: true })
  }

  /** permission-presets/catalog-changed is payload-free; read the live catalog. */
  handlePermissionCatalogChanged() {
    let catalog
    try {
      const service = safeGet(this.ctx, 'permissionPresets')
      const value = service?.catalog?.()
      catalog = isRecord(value)
        ? {
          options: Array.isArray(value.options) ? value.options : [],
          defaultOptions: Array.isArray(value.defaultOptions) ? value.defaultOptions : [],
          defaultPreset: value.defaultPreset,
        }
        : { options: [], defaultOptions: [], defaultPreset: null }
    } catch {
      catalog = { options: [], defaultOptions: [], defaultPreset: null }
    }
    this.broadcast('permissions', undefined, 'permissions/catalog-changed', { catalog })
  }

  /** Observe approval/request for metadata enrichment; never answer it. */
  observeApprovalRequest(request, next) {
    try {
      if (!this.closed && isRecord(request)) {
        const session = request.agent?.session
        const sessionId = sessionIdOf(request.agent) ?? sessionIdOf(session)
        const approvalId = this.pendingApprovalId(session, request.callId, request.toolName)
        const requestId = `appr-${++this.approvalSeq}`
        const params = {
          requestId,
          ...(sessionId === undefined ? {} : { sessionId }),
          toolName: request.toolName,
          ...(request.callId === undefined ? {} : { callId: String(request.callId) }),
          ...(approvalId === undefined ? {} : { approvalId }),
          ...(request.reason === undefined ? {} : { reason: request.reason }),
          ...(request.displayReason === undefined ? {} : { displayReason: request.displayReason }),
          options: [
            { value: 'allowed-once', label: 'Allow once' },
            { value: 'rejected', label: 'Reject' },
          ],
        }
        this.broadcast('permissions', sessionId, 'approval/request', params)
      }
    } catch {
      // Metadata enrichment is best-effort; never disturb the approval chain.
    }
    return next()
  }

  /** Find the open approval/asked audit id paired with a pending ask. */
  pendingApprovalId(session, callId, toolName) {
    const events = sessionEvents(session)
    const decided = new Set()
    for (const event of events) {
      if (event?.type === 'approval/decided' && event.data?.id !== undefined) {
        decided.add(String(event.data.id))
      }
    }
    for (let index = events.length - 1; index >= 0; index -= 1) {
      const event = events[index]
      if (event?.type !== 'approval/asked' || event.data?.id === undefined) continue
      if (decided.has(String(event.data.id))) continue
      if (callId !== undefined && event.data.callId !== undefined) {
        if (String(event.data.callId) === String(callId)) return String(event.data.id)
        continue
      }
      if (toolName === undefined || event.data.toolName === toolName) return String(event.data.id)
    }
    return undefined
  }

  /** Require the optional jobs registry and attach its event stream. */
  requireJobs() {
    const jobs = this.requireService('jobs', ['list', 'get', 'readAt', 'kill'], 'jobs')
    this.ensureJobsSubscription()
    return jobs
  }

  /** Map a DSH JobError to the sideband error model. */
  mapJobError(error, jobId) {
    const code = typeof error?.code === 'string' ? error.code : undefined
    const detail = {
      ...(code === undefined ? {} : { code }),
      ...(jobId === undefined ? {} : { jobId }),
    }
    if (code === 'JOB_NOT_FOUND' || code === 'JOB_FOREIGN_SESSION' || code === 'JOB_OWNER_NOT_LIVE') {
      return new RpcError(ERRORS.NOT_FOUND, error?.message ?? 'Job not found', {
        ...detail,
        code: code ?? 'JOB_NOT_FOUND',
      })
    }
    if (code === 'JOB_LIMIT_REACHED') {
      return new RpcError(ERRORS.CONFLICT, error?.message ?? 'Job limit reached', {
        ...detail,
        code,
      })
    }
    return new RpcError(ERRORS.INTERNAL, error?.message ?? 'Job operation failed', {
      ...detail,
      code: code ?? 'JOB_FAILED',
    })
  }

  /** Resolve the fenced caller for a job lookup: explicit id or owning live session. */
  resolveJobCaller(jobs, sessionId, jobId) {
    if (sessionId !== undefined) return sessionId
    let firstError
    try {
      jobs.get(jobId, undefined)
      return undefined
    } catch (error) {
      firstError = error
    }
    for (const candidate of liveSessionIds(this.ctx)) {
      try {
        jobs.get(jobId, candidate)
        return candidate
      } catch {
        // Try the next live owner.
      }
    }
    throw this.mapJobError(firstError ?? { code: 'JOB_NOT_FOUND', message: `Unknown job ${jobId}` }, jobId)
  }

  /** Handle jobs.list / jobs/list. */
  handleJobsList(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'jobs.list params must be an object')
    }
    const sessionId = optionalString(params ?? {}, 'sessionId')
    const jobs = this.requireJobs()
    let result
    try {
      if (sessionId !== undefined) {
        result = jobs.list(sessionId)
      } else {
        const byId = new Map()
        for (const job of jobs.list(undefined) ?? []) {
          if (job?.id !== undefined) byId.set(String(job.id), job)
        }
        for (const candidate of liveSessionIds(this.ctx)) {
          for (const job of jobs.list(candidate) ?? []) {
            if (job?.id !== undefined) byId.set(String(job.id), job)
          }
        }
        result = [...byId.values()]
      }
    } catch (error) {
      throw this.mapJobError(error)
    }
    return { jobs: Array.isArray(result) ? result : [] }
  }

  /** Handle jobs.get / jobs/status. */
  handleJobsGet(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'jobs.get params must be an object')
    }
    const jobId = requiredString(params, 'jobId')
    const sessionId = optionalString(params, 'sessionId')
    const jobs = this.requireJobs()
    const caller = this.resolveJobCaller(jobs, sessionId, jobId)
    try {
      return { job: jobs.get(jobId, caller) }
    } catch (error) {
      throw this.mapJobError(error, jobId)
    }
  }

  /** Handle jobs.output / jobs/output using non-consuming readAt only. */
  handleJobsOutput(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'jobs.output params must be an object')
    }
    const jobId = requiredString(params, 'jobId')
    const sessionId = optionalString(params, 'sessionId')
    const rawOffset = params.offset !== undefined ? params.offset : params.from
    const offset = rawOffset === undefined ? 0 : rawOffset
    if (typeof offset !== 'number' || !Number.isSafeInteger(offset) || offset < 0) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'offset must be a non-negative safe integer', {
        code: 'INVALID_OFFSET',
      })
    }
    const jobs = this.requireJobs()
    const caller = this.resolveJobCaller(jobs, sessionId, jobId)
    let read
    let job
    try {
      read = jobs.readAt(jobId, offset, caller)
      job = jobs.get(jobId, caller)
    } catch (error) {
      throw this.mapJobError(error, jobId)
    }
    return {
      jobId,
      chunks: Array.isArray(read?.chunks) ? read.chunks : [],
      next: typeof read?.next === 'number' ? read.next : 0,
      lossy: read?.lossy === true,
      job,
    }
  }

  /** Handle jobs.kill / jobs/kill. */
  handleJobsKill(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'jobs.kill params must be an object')
    }
    const jobId = requiredString(params, 'jobId')
    const sessionId = optionalString(params, 'sessionId')
    if (params.reason !== undefined && typeof params.reason !== 'string') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'reason must be a string')
    }
    const jobs = this.requireJobs()
    const caller = this.resolveJobCaller(jobs, sessionId, jobId)
    let outcome
    try {
      outcome = jobs.kill(jobId, caller, params.reason)
    } catch (error) {
      throw this.mapJobError(error, jobId)
    }
    const result = typeof outcome === 'string'
      ? outcome
      : typeof outcome?.outcome === 'string'
        ? outcome.outcome
        : String(outcome)
    return { result }
  }

  /** Forward one live JobRegistry event as jobs/event. */
  handleJobEvent(event) {
    if (this.closed || !isRecord(event)) return
    let sessionId
    let params
    if (event.type === 'output') {
      sessionId = event.owner
      params = {
        type: 'output',
        source: 'registry',
        jobId: String(event.id),
        ...(event.owner === undefined ? {} : { owner: event.owner }),
        total: event.total,
      }
    } else if (event.type === 'settled') {
      sessionId = event.job?.owner
      params = {
        type: 'settled',
        source: 'registry',
        job: event.job,
        cause: event.cause,
        awaited: event.awaited === true,
      }
    } else if (
      event.type === 'registered'
      || event.type === 'progress'
      || event.type === 'stopping'
      || event.type === 'removed'
    ) {
      sessionId = event.job?.owner
      params = { type: event.type, source: 'registry', job: event.job }
    } else {
      return
    }
    this.broadcast('jobs', sessionId, 'jobs/event', params)
  }

  accept(socket) {
    if (this.closed) {
      socket.destroy()
      return
    }
    const connection = new Connection(this, socket)
    this.connections.add(connection)
  }

  async listen() {
    if (this.closed) return
    if (this.options.transport === 'unix') {
      try {
        await this.listenUnix(this.options.socketPath)
        return
      } catch (error) {
        // An automatically chosen socket path may exceed platform limits or
        // be unwritable; fall back to loopback TCP only when not explicit.
        if (this.options.explicitSocket) {
          throw error
        }
      }
    }
    await this.listenTcp(this.options.tcpPort)
  }

  createServer() {
    const server = net.createServer({ allowHalfOpen: false }, socket => this.accept(socket))
    server.on('error', () => {})
    return server
  }

  async listenUnix(socketPath) {
    try {
      await mkdir(path.dirname(socketPath), { recursive: true, mode: 0o700 })
    } catch {
      // The runtime directory may already exist or be uncreatable; listen reports the latter.
    }
    const server = this.createServer()
    let listening = false
    try {
      await new Promise((resolve, reject) => {
        const onError = error => {
          server.removeListener('listening', onListening)
          reject(error)
        }
        const onListening = () => {
          server.removeListener('error', onError)
          listening = true
          resolve()
        }
        server.once('error', onError)
        server.once('listening', onListening)
        server.listen(socketPath)
      })
      if (this.closed) {
        await new Promise(resolve => server.close(() => resolve()))
        await unlink(socketPath).catch(() => {})
        return
      }
      await chmod(socketPath, 0o600).catch(() => {})
      this.server = server
      this.socketPath = socketPath
      this.transportInfo = { transport: 'unix', socketPath }
      await this.writeDiscovery()
    } catch (error) {
      try {
        server.close()
      } catch {
        // Already closed or never listening.
      }
      // Only remove a socket this listener actually bound; never unlink an
      // existing socket owned by another process after EADDRINUSE.
      if (listening) await unlink(socketPath).catch(() => {})
      throw error
    }
  }

  async listenTcp(port) {
    const server = this.createServer()
    try {
      await new Promise((resolve, reject) => {
        const onError = error => {
          server.removeListener('listening', onListening)
          reject(error)
        }
        const onListening = () => {
          server.removeListener('error', onError)
          resolve()
        }
        server.once('error', onError)
        server.once('listening', onListening)
        server.listen({ host: this.options.tcpHost, port })
      })
      if (this.closed) {
        await new Promise(resolve => server.close(() => resolve()))
        return
      }
      const address = server.address()
      const actualPort = address !== null && typeof address === 'object' ? address.port : port
      this.server = server
      this.transportInfo = { transport: 'tcp', host: this.options.tcpHost, port: actualPort }
      await this.writeDiscovery()
    } catch (error) {
      try {
        server.close()
      } catch {
        // Already closed or never listening.
      }
      throw error
    }
  }

  async writeDiscovery() {
    const discoveryFile = this.options.discoveryFile
    if (discoveryFile === undefined || this.transportInfo === undefined) return
    this.discoveryOwned = true
    try {
      await mkdir(path.dirname(discoveryFile), { recursive: true, mode: 0o700 })
    } catch {
      // Existing directories are fine.
    }
    const info = {
      schemaVersion: DISCOVERY_SCHEMA_VERSION,
      protocolVersion: PROTOCOL_VERSION,
      server: { name: PLUGIN_NAME, version: PLUGIN_VERSION },
      pid: process.pid,
      startedAt: Date.now(),
      ...this.transportInfo,
      token: this.options.token,
    }
    const temp = `${discoveryFile}.${process.pid}.${randomBytes(6).toString('hex')}.tmp`
    try {
      const handle = await open(temp, 'wx', 0o600)
      try {
        await handle.writeFile(`${JSON.stringify(info, null, 2)}\n`, 'utf8')
      } finally {
        await handle.close()
      }
      await chmod(temp, 0o600).catch(() => {})
      if (this.closed) {
        await unlink(temp).catch(() => {})
        return
      }
      await rename(temp, discoveryFile)
      await chmod(discoveryFile, 0o600).catch(() => {})
      this.discoveryWritten = true
      if (this.closed) await this.removeDiscovery()
    } catch {
      await unlink(temp).catch(() => {})
      // Discovery is optional for an explicitly configured client; listening still works.
    }
  }

  async removeDiscovery() {
    const discoveryFile = this.options.discoveryFile
    if (discoveryFile === undefined || !this.discoveryOwned) return
    this.discoveryOwned = false
    this.discoveryWritten = false
    try {
      const raw = await readFile(discoveryFile, 'utf8')
      const info = JSON.parse(raw)
      if (info?.pid === process.pid && info?.token === this.options.token) {
        await unlink(discoveryFile)
      }
    } catch {
      // Absent, replaced, or unreadable discovery is not ours to remove.
    }
  }

  close() {
    if (this.closing !== undefined) return this.closing
    this.closed = true
    this.closing = (async () => {
      for (const dispose of this.disposers.splice(0).reverse()) {
        try {
          dispose()
        } catch {
          // Listener already removed.
        }
      }
      // Wait for a pending bind to settle so it observes `closed` and releases
      // its listener/socket before this cleanup returns.
      if (this.starting !== undefined) {
        await this.starting.catch(() => {})
      }
      this.cancelAllPendingQuestions('closed', 'ASK_CANCELLED', 'The sideband is shutting down')
      for (const connection of [...this.connections]) {
        connection.destroy()
      }
      this.connections.clear()
      const server = this.server
      this.server = undefined
      if (server !== undefined) {
        if (typeof server.closeAllConnections === 'function') {
          try {
            server.closeAllConnections()
          } catch {
            // Best effort.
          }
        }
        await new Promise(resolve => {
          try {
            server.close(() => resolve())
          } catch {
            resolve()
          }
        })
      }
      if (this.socketPath !== undefined) {
        const socketPath = this.socketPath
        this.socketPath = undefined
        await unlink(socketPath).catch(() => {})
      }
      await this.removeDiscovery()
    })()
    return this.closing
  }
}

/**
 * Cordis plugin entry: bind the sideband after the loader's [acpAppStartup]
 * dependency activates, and tear it down with the plugin fiber.
 * @param {object} ctx - Cordis context.
 * @param {object} [config] - Optional sideband configuration.
 */
export function apply(ctx, config = {}) {
  ctx.effect(() => {
    const sideband = new Sideband(ctx, config)
    sideband.start().catch(() => {
      sideband.close().catch(() => {})
    })
    return () => sideband.close()
  }, 'acp-completion-sideband')
}
