/**
 * DSH ACP-completion sideband plugin scaffold.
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
const KNOWN_CHANNELS = new Set(['stream', 'session'])

/**
 * Feature manifest advertised during initialize. `ready` features are
 * implemented by this scaffold; `planned` entries make the contract visible
 * and report whether their optional DSH services currently resolve.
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
    state: 'planned',
    methods: ['commands/list', 'commands/execute', 'commands/changed'],
    services: ['commands'],
  },
  {
    name: 'user-questions',
    version: 1,
    state: 'planned',
    methods: [
      'user-questions/request',
      'user-questions/answer',
      'user-questions/cancel',
      'user-questions/cancelled',
    ],
    services: ['userQuestions'],
  },
  {
    name: 'permissions',
    version: 1,
    state: 'planned',
    methods: [
      'permissions/catalog',
      'permissions/current',
      'permissions/set',
      'permissions/catalog-changed',
      'permissions/changed',
      'approval/request',
      'approval/decide',
      'approval/cancelled',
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
    state: 'planned',
    methods: ['jobs/list', 'jobs/status', 'jobs/output', 'jobs/kill', 'jobs/event'],
    services: ['jobs'],
  },
]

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

  return {
    transport,
    socketPath,
    explicitSocket: configuredSocket !== undefined,
    discoveryFile,
    token,
    maxMessageBytes,
    tcpHost: '127.0.0.1',
    tcpPort: configuredTcpPort,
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

    socket.on('error', () => {})
    socket.on('close', () => {
      this.destroyed = true
      this.subscription = undefined
      this.sideband.connections.delete(this)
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

  /** Flush a final error response, then stop sending and accept no more input. */
  rejectAndClose(id, code, message, data) {
    this.sendError(id, code, message, data)
    this.destroyed = true
    try {
      this.socket.end()
    } catch {
      // Already closed.
    }
  }

  destroy() {
    this.destroyed = true
    this.subscription = undefined
    try {
      this.socket.destroy()
    } catch {
      // Already closed.
    }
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
      // Responses to server-initiated requests are not used by this scaffold.
      if (hasId && (Object.hasOwn(message, 'result') || Object.hasOwn(message, 'error'))) return
      if (hasId) this.sendError(id, ERRORS.INVALID_REQUEST, 'Invalid Request')
      return
    }
    const isNotification = !hasId
    try {
      await this.dispatch(message.method, message.params, id, isNotification)
    } catch {
      if (!isNotification) this.sendError(id, ERRORS.INTERNAL, 'Internal error')
    }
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
      // $/cancel_request and unknown notifications are accepted as no-ops.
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
    try {
      const offStream = this.ctx.on(
        'agent/assistant-stream',
        payload => this.handleStream(payload),
        { global: true },
      )
      if (typeof offStream === 'function') this.disposers.push(offStream)
    } catch {
      // Event bus unavailable: sideband still serves ping/features/subscribe.
    }
    try {
      const offEvent = this.ctx.on(
        'session/event',
        (session, event) => this.handleSessionEvent(session, event),
        { global: true },
      )
      if (typeof offEvent === 'function') this.disposers.push(offEvent)
    } catch {
      // Event bus unavailable.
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
    } catch {
      // Contain mapping/serialization failures.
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
