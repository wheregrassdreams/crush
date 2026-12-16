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

import { createHash, randomBytes, randomUUID, timingSafeEqual } from 'node:crypto'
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
/** Bounded parallel cold-session reads per collection pass. */
const COLD_SESSION_CONCURRENCY = 8
/** Larger stored logs use a smaller sub-pool to limit peak decoded memory. */
const COLD_HEAVY_SESSION_BYTES = 512 * 1024
const COLD_HEAVY_SESSION_CONCURRENCY = 2
const KNOWN_CHANNELS = new Set([
  'stream',
  'session',
  'commands',
  'user-questions',
  'permissions',
  'jobs',
  'subagents',
  'compaction',
  'session-meta',
  'goals',
  'queue',
  'plan',
])
const RESYNC_CHANNELS = new Set(['subagents', 'compaction', 'session-meta', 'plan'])

/** Recap activity excerpt budget and exchange window (DSH TUI semantics). */
const RECAP_RECENT_CHARS = 6000
const RECAP_RECENT_TURNS = 6
/** Per-call pending tool argument budget in the side-question prompt. */
const SIDE_PENDING_ARGS_LIMIT = 400
/** Side-thread follow-up context defaults (DSH TUI btw thread semantics). */
const BTW_RECENT_TURNS_DEFAULT = 4
const BTW_CONTEXT_CHAR_BUDGET = 24000
const BTW_ANSWER_CHAR_BUDGET = 8000

/** Session-cut query modes. */
const SESSION_CUT_MODES = new Set(['fork', 'rewind', 'fork-session'])
/** User-message source kinds eligible as fork/rewind anchors. */
const SESSION_CUT_USER_SOURCE_KINDS = new Set(['user', 'retry', 'visible'])
/** Recovery codes and model-visible wording matching DSH session repair. */
const SESSION_CUT_TOOL_NOT_STARTED = 'TOOL_NOT_STARTED'
const SESSION_CUT_TOOL_OUTCOME_UNKNOWN = 'TOOL_OUTCOME_UNKNOWN'
const SESSION_CUT_CLOSER_TEXT = {
  interrupted: {
    started: 'The tool call was interrupted after it was recorded, but no result was durably recorded. Its outcome is unknown. Decide whether to retry from the tool semantics: retry only if the operation is read-only or idempotent; if it may have side effects, first verify external state or ask the user. Do not retry blindly.',
    notStarted: 'The tool call was interrupted before the Harness recorded it as started. Retry it if it is still needed.',
  },
  forked: {
    started: 'The history inherited by this branch records this tool call starting but does not include its result. The parent session may have completed it after the fork point. Decide whether to retry from the tool semantics: retry only if the operation is read-only or idempotent; if it may have side effects, first verify external state or ask the user. Do not retry blindly.',
    notStarted: 'The history inherited by this branch has no record of this tool call starting. The parent session may have executed it after the fork point. Decide whether to retry from the tool semantics: retry only if the operation is read-only or idempotent; if it may have side effects, first verify external state or ask the user. Do not retry blindly.',
  },
}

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
    state: 'ready',
    methods: ['resync', 'session/resync'],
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
    state: 'ready',
    methods: [
      'subagents.list',
      'subagents.transcript',
      'subagents.prompt',
      'subagents.interrupt',
      'subagents/update',
    ],
    services: ['subagents', 'sessionQuery', 'sessions'],
  },
  {
    name: 'compaction',
    version: 1,
    state: 'ready',
    methods: ['compaction.summary', 'compaction/update', 'compaction/summaryChunk'],
    services: ['compaction', 'sessionQuery'],
  },
  {
    name: 'goals',
    version: 1,
    state: 'ready',
    methods: ['goals.get', 'goals.control', 'goals/update', 'goals/activation'],
    services: ['goals'],
  },
  {
    name: 'plan',
    version: 1,
    state: 'ready',
    methods: ['plan.get', 'plan.set', 'plan/update'],
    services: ['planMode'],
  },
  {
    name: 'sessions',
    version: 1,
    state: 'ready',
    methods: [
      'sessions.list',
      'sessions.metadata',
      'sessions.rename',
      'sessions.transcript',
      'sessions/updated',
    ],
    services: ['sessions', 'sessionQuery', 'sessionTitle'],
  },
  {
    name: 'queue',
    version: 1,
    state: 'ready',
    methods: ['queue.list', 'queue.submit', 'queue.update', 'queue.clear', 'queue/updated'],
    services: ['agents', 'attachments'],
  },
  {
    name: 'jobs',
    version: 1,
    state: 'ready',
    methods: ['jobs.list', 'jobs.get', 'jobs.output', 'jobs.kill', 'jobs/event'],
    services: ['jobs'],
  },
  {
    name: 'recap',
    version: 1,
    state: 'ready',
    methods: ['recap.generate'],
    services: ['llm', 'agents'],
  },
  {
    name: 'btw',
    version: 1,
    state: 'ready',
    methods: ['btw.ask', 'btw.cancel'],
    services: ['llm', 'agents'],
  },
  {
    name: 'session-cut',
    version: 1,
    state: 'ready',
    methods: ['sessions.cut'],
    services: ['sessions', 'agents', 'sessionPersistence'],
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

/** Run an async mapper over items with bounded concurrency, preserving order. */
async function mapBounded(items, limit, mapper) {
  const results = new Array(items.length)
  let next = 0
  const worker = async () => {
    for (;;) {
      const index = next
      if (index >= items.length) return
      next += 1
      results[index] = await mapper(items[index], index)
    }
  }
  const workers = []
  for (let index = 0; index < Math.min(limit, items.length); index += 1) {
    workers.push(worker())
  }
  await Promise.all(workers)
  return results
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
      entry.servicesAvailable = definition.services.every(serviceName => {
        const service = safeGet(ctx, serviceName)
        if (definition.name === 'session-cut') return cutServiceUsable(serviceName, service)
        if (service === undefined) return false
        if (serviceName === 'llm') return typeof service.stream === 'function'
        if (serviceName === 'agents') return typeof service.get === 'function'
        return true
      })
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

/** True when a session-cut required service exposes the methods it needs. */
function cutServiceUsable(serviceName, service) {
  if (service === undefined || service === null) return false
  switch (serviceName) {
    case 'sessions':
      return typeof service.get === 'function' && typeof service.flush === 'function'
    case 'agents':
      return typeof service.get === 'function' && typeof service.create === 'function'
    case 'sessionPersistence':
      return ['create', 'open', 'stat', 'list', 'flush'].some(method => typeof service[method] === 'function')
    default:
      return true
  }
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

/** Map a DSH GoalError or goal-domain failure to a typed sideband error. */
function mapGoalError(error, fallbackMessage = 'Goal operation failed') {
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : fallbackMessage
  const mapped = code === undefined ? undefined : GOAL_ERROR_MAP[code]
  if (mapped !== undefined) {
    return new RpcError(mapped.rpcCode, message, { code: mapped.code })
  }
  if (error?.name === 'GoalError') {
    return new RpcError(ERRORS.CONFLICT, message, { ...(code === undefined ? {} : { code }) })
  }
  return new RpcError(ERRORS.INTERNAL, message, { ...(code === undefined ? {} : { code }) })
}

/** Normalize one DSH GoalView to a detached JSON-safe object. */
function normalizeGoalView(value) {
  if (!isRecord(value)) return undefined
  return {
    ...value,
    ...(isRecord(value.blockedReason) ? { blockedReason: { ...value.blockedReason } } : {}),
  }
}

/** Validate and copy a DSH GoalRef compare-and-set identity. */
function normalizeGoalRef(value) {
  if (!isRecord(value)) return undefined
  if (typeof value.id !== 'string' || value.id === '') return undefined
  if (typeof value.revision !== 'number' || !Number.isSafeInteger(value.revision) || value.revision <= 0) {
    return undefined
  }
  return { id: value.id, revision: value.revision }
}

/** Require a valid GoalRef in a goals.control request. */
function requireGoalRef(params) {
  const ref = normalizeGoalRef(params?.ref)
  if (ref === undefined) {
    throw new RpcError(
      ERRORS.INVALID_PARAMS,
      'ref must be an object with a non-empty string id and a positive safe-integer revision',
      { code: 'INVALID_PARAMS', field: 'ref' },
    )
  }
  return ref
}

/** Stable state fingerprint used to deduplicate goal updates from multiple feeds. */
function goalSignature(goal, ref) {
  if (goal === null || goal === undefined) {
    return JSON.stringify({ goal: null, ref: ref === undefined ? null : [ref.id, ref.revision] })
  }
  const blocked = isRecord(goal.blockedReason)
    ? [goal.blockedReason.code ?? null, goal.blockedReason.message ?? null]
    : null
  return JSON.stringify({
    id: goal.id ?? null,
    revision: goal.revision ?? null,
    objective: goal.objective ?? null,
    phase: goal.phase ?? null,
    blockedReason: blocked,
    maxGoalRounds: goal.maxGoalRounds ?? null,
    roundsStarted: goal.roundsStarted ?? null,
    createdAt: goal.createdAt ?? null,
    updatedAt: goal.updatedAt ?? null,
    activation: goal.activation ?? null,
  })
}

/** Strict browser-zone profile matching @deepseek-ai/dsh-util-time. */
const IANA_TIME_ZONE = /^[A-Za-z][A-Za-z0-9_+.-]*(?:\/[A-Za-z0-9_+.-]+)+$/u

/** Canonicalize UTC or an IANA Area/Location zone name; undefined when refused. */
function canonicalClientTimeZone(value) {
  if (typeof value !== 'string' || value.length === 0) return undefined
  if (value.trim() !== value) return undefined
  if (value !== 'UTC' && !IANA_TIME_ZONE.test(value)) return undefined
  try {
    const canonical = new Intl.DateTimeFormat('en-US', { timeZone: value }).resolvedOptions().timeZone
    if (canonical !== 'UTC' && !IANA_TIME_ZONE.test(canonical)) return undefined
    return canonical
  } catch {
    return undefined
  }
}

/** True for a request-abort shaped failure. */
function isAbortError(error, signal) {
  if (signal?.aborted === true) return true
  return error?.name === 'AbortError' || error?.code === 'ABORT_ERR' || error?.code === 'gateway/cancelled'
}

/** Build a CANCELLED typed error. */
function cancelledError(message = 'Request cancelled') {
  return new RpcError(ERRORS.CANCELLED, message, { code: 'CANCELLED' })
}

/** Await a promise while racing a client abort signal; late rejections are swallowed. */
function awaitWithAbort(promise, signal) {
  if (signal === undefined) return Promise.resolve(promise)
  if (signal.aborted) {
    Promise.resolve(promise).catch(() => {})
    return Promise.reject(cancelledError())
  }
  return new Promise((resolve, reject) => {
    let settled = false
    const onAbort = () => {
      if (settled) return
      settled = true
      Promise.resolve(promise).catch(() => {})
      reject(cancelledError())
    }
    signal.addEventListener('abort', onAbort, { once: true })
    Promise.resolve(promise).then(
      value => {
        if (settled) return
        settled = true
        signal.removeEventListener('abort', onAbort)
        if (signal.aborted) reject(cancelledError())
        else resolve(value)
      },
      error => {
        if (settled) return
        settled = true
        signal.removeEventListener('abort', onAbort)
        if (signal.aborted) reject(cancelledError())
        else reject(error)
      },
    )
  })
}

/** Detach one JSON-safe value. */
function cloneJson(value) {
  try {
    return structuredClone(value)
  } catch {
    try {
      return JSON.parse(JSON.stringify(value))
    } catch {
      return value
    }
  }
}

/** Deep-freeze a cloned value, matching DSH freezeMessage immutability. */
function freezeDeep(value) {
  const cloned = cloneJson(value)
  const visit = node => {
    if (node === null || typeof node !== 'object') return node
    for (const child of Object.values(node)) visit(child)
    if (!Object.isFrozen(node)) Object.freeze(node)
    return node
  }
  return visit(cloned)
}

/** First trimmed text block of a message content payload (DSH TUI recap semantics). */
function auxTextOfContent(content) {
  if (typeof content === 'string') return content.trim() || undefined
  if (!Array.isArray(content)) return undefined
  for (const block of content) {
    if (!isRecord(block) || block.type !== 'text') continue
    if (typeof block.text === 'string' && block.text.trim().length > 0) return block.text.trim()
  }
  return undefined
}

/** Collect recent user/assistant exchanges as `role: text` lines (DSH TUI semantics). */
function collectRecentActivity(events, limitChars = RECAP_RECENT_CHARS) {
  const entries = []
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event)) continue
    if (event.type === 'user/message') {
      const text = auxTextOfContent(event.data?.content)
      if (text !== undefined) entries.push({ role: 'user', text })
      continue
    }
    if (event.type === 'assistant/message') {
      const text = auxTextOfContent(event.data?.message?.content)
      if (text !== undefined) entries.push({ role: 'assistant', text })
    }
  }
  const tail = entries.slice(-RECAP_RECENT_TURNS * 2)
  let budget = limitChars
  const picked = []
  // Admit newest first so the most recent exchanges survive a long older entry.
  for (const entry of [...tail].reverse()) {
    if (budget <= 0) break
    const text = entry.text.length > budget ? entry.text.slice(0, budget) : entry.text
    picked.push({ role: entry.role, text })
    budget -= text.length + entry.role.length + 2
  }
  picked.reverse()
  return picked.map(entry => `${entry.role}: ${entry.text}`).join('\n')
}

/** Recap answer contract shared with the DSH TUI side prompts. */
const RECAP_CONTRACT = `Use the user's language and describe the work and its current outcome accurately.
Return one JSON object with two string fields:
- "title": a descriptive title of about 2-6 words.
- "summary": one line of about 10-20 words covering the most recent progress.
Do not include Markdown fences or any text outside the JSON object.`

/** Wrap a recent-activity excerpt with the JSON-only recap contract. */
function wrapRecapPrompt(activity) {
  return `Create a compact session recap from the activity excerpt below.
${RECAP_CONTRACT}

Activity excerpt:
${activity}`
}

/** Parse the model's recap response, falling back to raw text as the summary. */
function parseRecapResponse(raw) {
  const text = typeof raw === 'string' ? raw : String(raw ?? '')
  const start = text.indexOf('{')
  const end = text.lastIndexOf('}')
  if (start !== -1 && end > start) {
    try {
      const parsed = JSON.parse(text.slice(start, end + 1))
      if (parsed !== null && typeof parsed === 'object' && !Array.isArray(parsed)) {
        const summary = typeof parsed.summary === 'string' && parsed.summary.trim() !== ''
          ? parsed.summary.trim()
          : undefined
        const title = typeof parsed.title === 'string' && parsed.title.trim() !== ''
          ? parsed.title.trim()
          : undefined
        if (summary !== undefined) {
          return title === undefined ? { summary } : { summary, title }
        }
      }
    } catch {
      // Fall through to the raw-text fallback below.
    }
  }
  return { summary: text.trim() }
}

/** Wrapper contract for one tool-less, single-answer side question. */
function sideQuestionPrompt(question, running = []) {
  const pending = running.length === 0 ? '' : `
The main task is still executing these tool calls; their results are not available yet:
${running.map(line => `- ${line}`).join('\n')}`
  return `<side-question-context>
Give one concise answer to the question below using the conversation already provided.
This auxiliary call runs alongside the main session. The main task continues independently;
do not describe it as interrupted, resumed, or as work performed by this call.
No tools are available here: do not claim to inspect files, execute commands, browse,
or carry out future actions. There will be no follow-up turn for this call.
When the available context is insufficient, state what is unknown without promising research.${pending}
</side-question-context>

${question}`
}

/** Cut at a code-unit budget without stranding a high surrogate. */
function clipAuxText(text, limit) {
  if (text.length <= limit) return text
  const code = text.charCodeAt(limit - 1)
  const end = code >= 0xd800 && code <= 0xdbff ? limit - 1 : limit
  return `${text.slice(0, end)}…`
}

/** Collapse whitespace so pending tool arguments stay on one bullet line. */
function oneLineAuxText(text) {
  return text.replace(/\s+/g, ' ').trim()
}

/** Wrap a side question with pending tool-call context. */
function wrapSideQuestionPrompt(question, pending = []) {
  const lines = pending.map(call => {
    const args = typeof call?.arguments === 'string' ? call.arguments : String(call?.arguments ?? '')
    return `${typeof call?.name === 'string' ? call.name : ''} ${clipAuxText(oneLineAuxText(args), SIDE_PENDING_ARGS_LIMIT)}`
  })
  return sideQuestionPrompt(question, lines)
}

/** Carry recent side-thread Q/A pairs inside the single-turn question payload. */
function sideThreadQuestion(question, prior = [], omittedOlder = 0) {
  if (prior.length === 0 && omittedOlder === 0) return question
  const omitted = omittedOlder > 0
    ? `
${omittedOlder} earlier pair(s) of this thread are omitted here to stay within the context budget.`
    : ''
  const pairs = prior
    .map((turn, index) => `<side-thread-pair n="${index + 1}">
Q: ${turn.question}
A: ${turn.answer}
</side-thread-pair>`)
    .join('\n')
  return `<side-thread-context>
The quoted pairs below are the recent history of this side thread: quick
questions the user asked alongside the main session, with the answers given
at the time. Treat them as shared context for the new question at the end.
They are not turns of the main conversation and carry no tool results.${omitted}
</side-thread-context>

${pairs}

${question}`
}

/** Select recent completed side-thread pairs within the DSH TUI budgets. */
function selectSideThreadHistory(history) {
  if (!Array.isArray(history) || history.length === 0) return { prior: [], omittedOlder: 0 }
  const perAnswer = Math.min(BTW_ANSWER_CHAR_BUDGET, Math.floor(BTW_CONTEXT_CHAR_BUDGET / 2))
  const recent = history.slice(-BTW_RECENT_TURNS_DEFAULT)
  const accepted = []
  let used = 0
  for (let index = recent.length - 1; index >= 0; index -= 1) {
    const turn = recent[index]
    const clippedAnswer = clipAuxText(turn.answer, perAnswer)
    const size = turn.question.length + clippedAnswer.length
    if (accepted.length > 0 && used + size > BTW_CONTEXT_CHAR_BUDGET) break
    accepted.unshift({ question: turn.question, answer: clippedAnswer })
    used += size
  }
  return { prior: accepted, omittedOlder: history.length - accepted.length }
}

/** Tool-call ids one message answers (current tool-role or legacy result blocks). */
function answeredToolCallIds(message) {
  const ids = []
  if (!isRecord(message)) return ids
  if (message.role === 'tool' && typeof message.toolCallId === 'string') ids.push(message.toolCallId)
  if (Array.isArray(message.content)) {
    for (const block of message.content) {
      if (isRecord(block) && block.type === 'tool-result' && typeof block.toolCallId === 'string') {
        ids.push(block.toolCallId)
      }
    }
  }
  return ids
}

/** Remove unresolved tool calls from replayed history and report running ones. */
function splitUnresolvedToolCalls(messages, running) {
  const answered = new Set()
  const calls = []
  for (const message of Array.isArray(messages) ? messages : []) {
    if (!isRecord(message)) continue
    for (const id of answeredToolCallIds(message)) answered.add(id)
    if (message.role !== 'assistant' || !Array.isArray(message.content)) continue
    for (const block of message.content) {
      if (isRecord(block) && block.type === 'tool-call') calls.push(block)
    }
  }
  const unresolved = new Set(calls.filter(call => !answered.has(call.id)).map(call => call.id))
  if (unresolved.size === 0) return { messages, pending: [] }
  const pending = calls.filter(call => unresolved.has(call.id) && running.has(call.id))
  const kept = []
  for (const message of Array.isArray(messages) ? messages : []) {
    if (!isRecord(message)) continue
    if (message.role !== 'assistant') {
      kept.push(message)
      continue
    }
    const content = Array.isArray(message.content) ? message.content : []
    const filtered = content.filter(block => !isRecord(block) || block.type !== 'tool-call' || !unresolved.has(block.id))
    if (filtered.length === 0) continue
    kept.push(filtered.length === content.length ? message : { ...message, content: filtered })
  }
  return { messages: kept, pending }
}

/** Tool-call ids of the open step still waiting for their result. */
function openStepToolCallIds(events) {
  const open = new Set()
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event)) continue
    if (event.type === 'turn/start' || event.type === 'turn/end' || event.type === 'step/end') {
      open.clear()
    }
    if (event.type === 'assistant/message') {
      const content = event.data?.message?.content
      if (Array.isArray(content)) {
        for (const block of content) {
          if (isRecord(block) && block.type === 'tool-call' && block.id !== undefined) open.add(block.id)
        }
      }
    }
    if (event.type === 'tool/result') {
      const callId = event.data?.message?.source?.callId
      if (callId !== undefined) open.delete(callId)
    }
  }
  return open
}

/** View of an object with selected properties overridden, bound to the target. */
function readThroughAux(target, overrides) {
  return new Proxy(target, {
    get(object, key) {
      if (Object.hasOwn(overrides, key)) return overrides[key]
      const value = Reflect.get(object, key, object)
      return typeof value === 'function' ? value.bind(object) : value
    },
  })
}

/** Build a seeded side-branch view of an Agent (DSH TUI semantics). */
function sideBranchOfAgent(agent) {
  const session = agent.session
  const surface = session.surface
  const last = surface?.nodes?.at(-1)
  const generation = surface?.replaceGeneration
  const id = last === undefined || generation === undefined
    ? `${session.id}-btw-${randomUUID()}`
    : `${session.id}-btw-${generation}-${last}`
  const header = { ...session.header, parentSession: session.id, isSeeded: true }
  return readThroughAux(agent, { session: readThroughAux(session, { id, header }) })
}

/** Run a side call inside agents.withInitiator when supported. */
function runAsAuxSideBranch(agents, agent, operation) {
  if (typeof agents?.withInitiator !== 'function') return operation()
  try {
    return agents.withInitiator(sideBranchOfAgent(agent), operation)
  } catch {
    return operation()
  }
}

/** Effective system prompt text from the derived message surface. */
function currentSystemTextOf(session) {
  try {
    if (typeof session?.deriveMessages !== 'function') return undefined
    const messages = session.deriveMessages()
    if (!Array.isArray(messages)) return undefined
    const system = messages.findLast(message => isRecord(message) && message.role === 'system')
    const content = Array.isArray(system?.content) ? system.content : []
    const text = content.map(block => (isRecord(block) && block.type === 'text' && typeof block.text === 'string') ? block.text : '').join('')
    return text === '' ? undefined : text
  } catch {
    return undefined
  }
}

/** Derive history through the Session, falling back to durable message events. */
function sessionDerivedMessages(session, events) {
  try {
    if (typeof session?.deriveMessages === 'function') {
      const messages = session.deriveMessages()
      if (Array.isArray(messages)) return messages
    }
  } catch {
    // Fall back to durable message events below.
  }
  const messages = []
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event)) continue
    if (
      event.type === 'system/message'
      || event.type === 'developer/message'
      || event.type === 'assistant/message'
      || event.type === 'tool/result'
    ) {
      if (isRecord(event.data?.message)) messages.push(event.data.message)
    } else if (event.type === 'user/message' && isRecord(event.data)) {
      messages.push(event.data)
    }
  }
  return messages
}

/** Build an identified frozen DSH-shaped user message for a transient side call. */
function createAuxUserMessage(text, sourceKind) {
  return freezeDeep({
    id: randomUUID(),
    role: 'user',
    content: [{ type: 'text', text }],
    source: { kind: sourceKind },
  })
}

/** Build a tool-less auxiliary LLM request matching DSH TUI llmRequest semantics. */
function buildAuxLlmRequest(agent, session, messages, includesHistory, signal) {
  let header
  try {
    header = typeof session?.requestHeader === 'function' ? session.requestHeader() : undefined
  } catch {
    header = undefined
  }
  const config = isRecord(header?.config) ? header.config : undefined
  const legacySystem = typeof header?.system === 'string' ? header.system : undefined
  let system
  if (messages.some(message => isRecord(message) && message.role === 'system')) system = undefined
  else if (legacySystem !== undefined) system = legacySystem
  else if (includesHistory) system = undefined
  else system = currentSystemTextOf(session)
  let selection
  try {
    selection = typeof agent?.model?.current === 'function' ? agent.model.current() : undefined
  } catch {
    selection = undefined
  }
  const agentOptions = isRecord(agent?.options) ? agent.options : undefined
  const provider = typeof config?.provider === 'string' && config.provider !== ''
    ? config.provider
    : typeof selection?.provider === 'string' && selection.provider !== ''
      ? selection.provider
      : typeof agentOptions?.provider === 'string' && agentOptions.provider !== ''
        ? agentOptions.provider
        : undefined
  const model = typeof config?.model === 'string' && config.model !== ''
    ? config.model
    : typeof selection?.model === 'string' && selection.model !== ''
      ? selection.model
      : typeof agentOptions?.model === 'string' && agentOptions.model !== ''
        ? agentOptions.model
        : undefined
  if (provider === undefined || model === undefined) {
    throw new RpcError(ERRORS.CONFLICT, 'Session has no model route configured', {
      code: 'MODEL_ROUTE_UNAVAILABLE',
    })
  }
  const sessionId = typeof session?.id === 'string' && session.id !== ''
    ? session.id
    : sessionIdOf(agent)
  return {
    provider,
    model,
    messages,
    ...(system !== undefined ? { system } : {}),
    ...(config?.reasoningEffort !== undefined ? { reasoningEffort: config.reasoningEffort } : {}),
    ...(config?.temperature !== undefined ? { temperature: config.temperature } : {}),
    ...(config?.maxTokens !== undefined ? { maxTokens: config.maxTokens } : {}),
    ...(Array.isArray(config?.stop) ? { stop: [...config.stop] } : {}),
    ...(sessionId !== undefined ? { sessionId } : {}),
    ...(signal !== undefined ? { signal } : {}),
  }
}

/** Minimal BlockAssembler-compatible text accumulator for side calls. */
class AuxBlockAssembler {
  constructor() {
    this.partials = new Map()
    this.order = []
    this.finish = undefined
  }

  ensure(index, blockType) {
    let partial = this.partials.get(index)
    if (partial === undefined) {
      partial = { blockType, text: '', block: undefined }
      this.partials.set(index, partial)
      this.order.push(index)
    }
    return partial
  }

  push(chunk) {
    if (!isRecord(chunk)) return
    switch (chunk.type) {
      case 'block-start': {
        if (!this.partials.has(chunk.index)) {
          this.order.push(chunk.index)
          this.partials.set(chunk.index, { blockType: chunk.blockType, text: '', block: undefined })
        }
        return
      }
      case 'text-delta':
      case 'reasoning-delta': {
        const partial = this.ensure(chunk.index, chunk.type === 'text-delta' ? 'text' : 'reasoning')
        if (partial.block !== undefined) return
        if (typeof chunk.text === 'string') partial.text += chunk.text
        return
      }
      case 'block-end': {
        const blockType = isRecord(chunk.block) && typeof chunk.block.type === 'string' ? chunk.block.type : 'text'
        const partial = this.ensure(chunk.index, blockType)
        if (partial.block === undefined && isRecord(chunk.block)) partial.block = chunk.block
        return
      }
      case 'finish': {
        this.finish = chunk.reason
        return
      }
      default:
        return
    }
  }

  blocks() {
    const blocks = []
    for (const index of this.order) {
      const partial = this.partials.get(index)
      if (partial === undefined) continue
      if (partial.block !== undefined) {
        blocks.push(partial.block)
        continue
      }
      if (partial.blockType === 'text') blocks.push({ type: 'text', text: partial.text })
      else if (partial.blockType === 'reasoning') blocks.push({ type: 'reasoning', text: partial.text })
    }
    return blocks
  }
}

/** Map an auxiliary LLM failure to a typed sideband error. */
function mapAuxLlmError(error, feature, signal) {
  if (error instanceof RpcError) return error
  if (isAbortError(error, signal)) return cancelledError()
  const failure = isRecord(error?.failure) ? error.failure : undefined
  const code = typeof error?.code === 'string' && error.code !== ''
    ? error.code
    : typeof failure?.code === 'string' && failure.code !== ''
      ? failure.code
      : 'AUX_LLM_FAILED'
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : typeof failure?.message === 'string' && failure.message !== ''
      ? failure.message
      : 'Auxiliary LLM request failed'
  return new RpcError(ERRORS.INTERNAL, message, { code, feature })
}

/** Best-effort close of an abandoned side-call stream iterator. */
function closeAuxIterator(iterator) {
  try {
    Promise.resolve(iterator.return?.()).catch(() => {})
  } catch {
    // Iterator already closed or unable to return.
  }
}

/** Await one iterator step while honoring client abort promptly. */
function nextAuxStreamItem(iterator, signal) {
  if (signal?.aborted === true) {
    closeAuxIterator(iterator)
    return Promise.reject(cancelledError())
  }
  const next = iterator.next()
  if (signal === undefined) return Promise.resolve(next)
  return new Promise((resolve, reject) => {
    let settled = false
    const cleanup = () => signal.removeEventListener('abort', onAbort)
    const onAbort = () => {
      if (settled) return
      settled = true
      cleanup()
      closeAuxIterator(iterator)
      reject(cancelledError())
    }
    signal.addEventListener('abort', onAbort, { once: true })
    Promise.resolve(next).then(
      value => {
        if (settled) return
        settled = true
        cleanup()
        resolve(value)
      },
      error => {
        if (settled) return
        settled = true
        cleanup()
        reject(error)
      },
    )
  })
}

/** Run one no-tools auxiliary LLM stream and return its assembled text answer. */
async function runAuxSideCall(llm, options, signal, feature) {
  if (signal?.aborted === true) throw cancelledError()
  let iterable
  try {
    iterable = llm.stream(options)
  } catch (error) {
    throw mapAuxLlmError(error, feature, signal)
  }
  if (
    iterable === null
    || iterable === undefined
    || (typeof iterable !== 'object' && typeof iterable !== 'function')
    || typeof iterable[Symbol.asyncIterator] !== 'function'
  ) {
    throw new RpcError(ERRORS.INTERNAL, 'llm.stream did not return an async iterable', {
      code: 'AUX_LLM_FAILED',
      feature,
    })
  }
  const iterator = iterable[Symbol.asyncIterator]()
  const assembler = new AuxBlockAssembler()
  try {
    for (;;) {
      if (signal?.aborted === true) throw cancelledError()
      const next = await nextAuxStreamItem(iterator, signal)
      if (next?.done === true) break
      if (signal?.aborted === true) throw cancelledError()
      assembler.push(next?.value)
    }
  } catch (error) {
    if (error instanceof RpcError) throw error
    throw mapAuxLlmError(error, feature, signal)
  }
  if (signal?.aborted === true) throw cancelledError()
  const finish = assembler.finish ?? { kind: 'stop' }
  const finishKind = typeof finish === 'string' ? finish : finish?.kind
  if (finishKind === 'aborted') throw cancelledError()
  if (finishKind === 'error') {
    const failure = isRecord(finish?.failure) ? finish.failure : {}
    throw mapAuxLlmError({
      message: typeof failure.message === 'string' && failure.message !== '' ? failure.message : 'LLM stream failed',
      code: typeof failure.code === 'string' && failure.code !== '' ? failure.code : 'AUX_LLM_FAILED',
    }, feature, signal)
  }
  const answer = assembler.blocks()
    .filter(block => isRecord(block) && block.type === 'text' && typeof block.text === 'string')
    .map(block => block.text)
    .join('')
    .trim()
  if (answer === '') {
    throw new RpcError(ERRORS.INTERNAL, 'No response received', { code: 'EMPTY_RESPONSE', feature })
  }
  return answer
}

/** DSH PromptContentPart validation for queue submission. */
function parsePromptContentParts(rawContent) {
  let rawParts
  if (typeof rawContent === 'string') {
    rawParts = [{ type: 'text', text: rawContent }]
  } else if (Array.isArray(rawContent)) {
    rawParts = rawContent
  } else {
    throw new RpcError(ERRORS.INVALID_PARAMS, 'content must be a string or an array of PromptContentPart objects', {
      code: 'INVALID_PARAMS',
      field: 'content',
    })
  }
  if (rawParts.length === 0) {
    throw new RpcError(
      ERRORS.INVALID_PARAMS,
      'content must include non-whitespace text or an attachment; empty continuation prompts are unsupported',
      { code: 'CONTINUATION_UNSUPPORTED', field: 'content' },
    )
  }
  const parts = []
  let hasImage = false
  for (const raw of rawParts) {
    if (!isRecord(raw)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'content parts must be objects', {
        code: 'INVALID_PARAMS',
        field: 'content',
      })
    }
    if (raw.type === 'text') {
      if (typeof raw.text !== 'string') {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'text content part requires a string text', {
          code: 'INVALID_PARAMS',
          field: 'content',
        })
      }
      parts.push({ type: 'text', text: raw.text })
    } else if (raw.type === 'image') {
      if (typeof raw.mediaType !== 'string' || raw.mediaType === '' || typeof raw.data !== 'string') {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'image content part requires mediaType and base64 data strings', {
          code: 'INVALID_PARAMS',
          field: 'content',
        })
      }
      if (raw.name !== undefined && typeof raw.name !== 'string') {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'image content part name must be a string when supplied', {
          code: 'INVALID_PARAMS',
          field: 'content',
        })
      }
      parts.push({
        type: 'image',
        mediaType: raw.mediaType,
        data: raw.data,
        ...(raw.name === undefined ? {} : { name: raw.name }),
      })
      hasImage = true
    } else if (raw.type === 'file') {
      throw new RpcError(
        ERRORS.INVALID_PARAMS,
        'file attachment parts are not supported by the sideband queue',
        { code: 'UNSUPPORTED_CONTENT_PART', field: 'content', partType: 'file' },
      )
    } else {
      throw new RpcError(ERRORS.INVALID_PARAMS, `Unsupported content part type: ${String(raw.type)}`, {
        code: 'UNSUPPORTED_CONTENT_PART',
        field: 'content',
      })
    }
  }
  if (!parts.some(part => part.type !== 'text' || part.text.trim().length > 0)) {
    throw new RpcError(ERRORS.INVALID_PARAMS, 'content must include non-whitespace text or an attachment', {
      code: 'INVALID_PARAMS',
      field: 'content',
    })
  }
  return { parts, hasImage }
}

/** DSH QueueAction edit validation: text-only, non-whitespace replacement content. */
function parseQueueEditContent(rawContent) {
  let rawParts
  if (typeof rawContent === 'string') {
    rawParts = [{ type: 'text', text: rawContent }]
  } else if (Array.isArray(rawContent)) {
    rawParts = rawContent
  } else {
    throw new RpcError(ERRORS.INVALID_PARAMS, 'edit content must be a string or an array of text blocks', {
      code: 'INVALID_PARAMS',
      field: 'content',
    })
  }
  const parts = []
  for (const raw of rawParts) {
    if (!isRecord(raw)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'edit content parts must be objects', {
        code: 'INVALID_PARAMS',
        field: 'content',
      })
    }
    if (raw.type !== 'text') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'queue edits accept text content only', {
        code: 'QUEUE_EDIT_NON_TEXT',
        field: 'content',
      })
    }
    if (typeof raw.text !== 'string') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'text content part requires a string text', {
        code: 'INVALID_PARAMS',
        field: 'content',
      })
    }
    parts.push({ type: 'text', text: raw.text })
  }
  if (!parts.some(part => part.text.trim().length > 0)) {
    throw new RpcError(ERRORS.INVALID_PARAMS, 'queue edit content must include non-whitespace text', {
      code: 'INVALID_PARAMS',
      field: 'content',
    })
  }
  return parts
}

/** Build the compact text/attachment content summary for one queue item. */
function summarizeQueueContent(content) {
  const textParts = []
  const attachments = []
  const blockTypes = []
  const blocks = Array.isArray(content) ? content : []
  for (const block of blocks) {
    if (!isRecord(block)) {
      blockTypes.push('unknown')
      continue
    }
    const type = typeof block.type === 'string' ? block.type : 'unknown'
    blockTypes.push(type)
    if (type === 'text') {
      if (typeof block.text === 'string') textParts.push(block.text)
      continue
    }
    if (type === 'image' || type === 'file') {
      const ref = isRecord(block.attachment) ? block.attachment : block
      const entry = { type }
      if (typeof ref.attachmentId === 'string') entry.attachmentId = ref.attachmentId
      if (typeof ref.mediaType === 'string') entry.mediaType = ref.mediaType
      if (typeof ref.name === 'string') entry.name = ref.name
      if (typeof ref.bytes === 'number') entry.bytes = ref.bytes
      if (typeof ref.width === 'number') entry.width = ref.width
      if (typeof ref.height === 'number') entry.height = ref.height
      attachments.push(entry)
    }
  }
  return { text: textParts.join(''), attachments, blockTypes }
}

/** Caller-correctable attachment admission codes accepted as invalid params. */
const INVALID_ATTACHMENT_CODES = new Set([
  'TOO_MANY_IMAGES',
  'IMAGES_TOO_LARGE',
  'UNSUPPORTED_IMAGE_TYPE',
  'INVALID_IMAGE_BASE64',
  'INVALID_IMAGE',
  'IMAGE_TYPE_MISMATCH',
  'IMAGE_TOO_LARGE',
  'IMAGE_TOO_MANY_PIXELS',
  'IMAGE_DIMENSION_TOO_LARGE',
  'INVALID_FILE_BASE64',
  'INVALID_ATTACHMENT_REF',
])

/** Map queue/agent/inbox/attachment failures to typed sideband errors. */
function mapQueueError(error, fallbackMessage = 'Queue operation failed') {
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : fallbackMessage
  switch (code) {
    case 'session/queue-item-not-found':
      return new RpcError(ERRORS.NOT_FOUND, message, { code: 'QUEUE_ITEM_NOT_FOUND' })
    case 'session/steer-unavailable':
      return new RpcError(ERRORS.CONFLICT, message, { code: 'STEER_UNAVAILABLE' })
    case 'session/not-found':
      return new RpcError(ERRORS.NOT_FOUND, message, { code: 'SESSION_NOT_LIVE' })
    case 'session/agent-busy':
      return new RpcError(ERRORS.CONFLICT, message, { code: 'QUEUE_BUSY' })
    case 'session/invalid-time-zone':
      return new RpcError(ERRORS.INVALID_PARAMS, message, { code: 'SESSION_INVALID_TIME_ZONE' })
    case 'gateway/cancelled':
    case 'ABORT_ERR':
      return new RpcError(ERRORS.CANCELLED, message, { code: 'CANCELLED' })
    case 'gateway/bad-request':
      return new RpcError(ERRORS.INVALID_PARAMS, message, { code: 'INVALID_PARAMS' })
    case 'session/attachment-invalid': {
      const reason = typeof error?.details?.reason === 'string' ? error.details.reason : 'ATTACHMENT_INVALID'
      return new RpcError(ERRORS.INVALID_PARAMS, message, { code: reason })
    }
    case 'MODEL_DOES_NOT_SUPPORT_IMAGES':
      return new RpcError(ERRORS.INVALID_PARAMS, message, { code })
    default:
      break
  }
  if (code !== undefined && INVALID_ATTACHMENT_CODES.has(code)) {
    return new RpcError(ERRORS.INVALID_PARAMS, message, { code })
  }
  if (code !== undefined && code.startsWith('ATTACHMENT_')) {
    return new RpcError(ERRORS.INTERNAL, message, { code })
  }
  return new RpcError(ERRORS.INTERNAL, message, { ...(code === undefined ? {} : { code: code ?? 'QUEUE_FAILED' }) })
}

/** Source kinds that represent user-authored prompts in the queue UI. */
const QUEUE_USER_SOURCE_KINDS = new Set(['user', 'retry'])

/** Normalize one message source to the documented queue source shape. */
function queueSourceView(message) {
  const source = isRecord(message?.source) ? message.source : undefined
  if (source === undefined || typeof source.kind !== 'string' || source.kind === '') return undefined
  return {
    kind: source.kind,
    ...(typeof source.form === 'string' && source.form !== '' ? { form: source.form } : {}),
  }
}

/** True when a pending inbox message is internal/context rather than a user prompt. */
function queueMessageIsInternal(message) {
  const source = queueSourceView(message)
  return source === undefined || !QUEUE_USER_SOURCE_KINDS.has(source.kind)
}

/** True for a plan-mode narration notice that may be coalesced in the inbox. */
function isPlanModeNotice(message) {
  const source = queueSourceView(message)
  return source?.kind === 'plan-mode'
    && (source.form === undefined || source.form === 'notice')
}

/** Validate an optional non-negative safe integer parameter. */
function optionalNonNegativeInteger(params, field) {
  if (params === undefined || params === null || !Object.hasOwn(params, field) || params[field] === undefined) {
    return undefined
  }
  const value = params[field]
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) {
    throw new RpcError(ERRORS.INVALID_PARAMS, `${field} must be a non-negative safe integer`, {
      code: 'INVALID_PARAMS',
      field,
    })
  }
  return value
}

/** Validate an optional positive safe integer parameter. */
function optionalPositiveInteger(params, field) {
  if (params === undefined || params === null || !Object.hasOwn(params, field) || params[field] === undefined) {
    return undefined
  }
  const value = params[field]
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value <= 0) {
    throw new RpcError(ERRORS.INVALID_PARAMS, `${field} must be a positive safe integer`, {
      code: 'INVALID_PARAMS',
      field,
    })
  }
  return value
}

/** Read a plain session header object from a Session-like value. */
function sessionHeaderOf(session) {
  return isRecord(session?.header) ? session.header : undefined
}

/** Read the durable parent session id from a Session-like value or header. */
function parentSessionIdOf(session) {
  const header = sessionHeaderOf(session) ?? (isRecord(session) ? session : undefined)
  const parent = header?.parentSession ?? header?.parentSessionId
  return typeof parent === 'string' && parent !== '' ? parent : undefined
}

/** Walk live session headers to a top-level session id, with cycle protection. */
function resolveRootSessionId(ctx, startId) {
  if (typeof startId !== 'string' || startId === '') return undefined
  let current = startId
  const seen = new Set()
  while (!seen.has(current)) {
    seen.add(current)
    const session = getSession(ctx, current)
    const parent = parentSessionIdOf(session)
    if (parent === undefined || seen.has(parent)) break
    current = parent
  }
  return current
}

/** Fold the latest durable `session/title` event into a title snapshot. */
function foldTitleSnapshot(events) {
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const event = events[index]
    if (event?.type !== 'session/title' || !isRecord(event.data)) continue
    const title = event.data.title
    if (typeof title !== 'string' || title === '') continue
    return {
      title,
      messageSeqs: Array.isArray(event.data.messageSeqs) ? [...event.data.messageSeqs] : [],
      source: isRecord(event.data.source) ? { ...event.data.source } : { kind: 'fallback' },
      eventSeq: typeof event.seq === 'number' ? event.seq : 0,
      updatedAt: typeof event.time === 'number' ? event.time : 0,
    }
  }
  return undefined
}

/** Read live projection values for a session without mutating it. */
function projectionValuesOf(ctx, session) {
  if (session === undefined || session === null) return undefined
  try {
    const service = safeGet(ctx, 'sessionProjections')
    if (service === undefined || typeof service.snapshot !== 'function') return undefined
    const snapshot = service.snapshot(session)
    if (isRecord(snapshot?.values)) return snapshot.values
    return isRecord(snapshot) ? snapshot : undefined
  } catch {
    return undefined
  }
}

/** Build a GoalView from the registered `goal` projection when available. */
function goalViewFromProjection(ctx, session, activation = 'disarmed') {
  if (session === undefined) return undefined
  const values = projectionValuesOf(ctx, session)
  const projected = values?.goal
  if (!isRecord(projected) || !isRecord(projected.goal)) return undefined
  return normalizeGoalView({
    ...projected.goal,
    roundsStarted: typeof projected.roundsStarted === 'number' ? projected.roundsStarted : 0,
    createdAt: typeof projected.createdAt === 'number' ? projected.createdAt : 0,
    updatedAt: typeof projected.updatedAt === 'number' ? projected.updatedAt : 0,
    activation,
  })
}

/** Resolve the title snapshot from the title service, projection, or durable events. */
function titleSnapshotFor(ctx, session, events, projections) {
  if (session !== undefined && session !== null) {
    try {
      const service = safeGet(ctx, 'sessionTitle')
      if (service !== undefined && typeof service.get === 'function') {
        const value = service.get(session)
        if (isRecord(value) && typeof value.title === 'string' && value.title !== '') {
          return value
        }
      }
    } catch {
      // Fall through to the durable fold.
    }
  }
  const folded = foldTitleSnapshot(events)
  if (folded !== undefined) return folded
  const projected = projections?.title
  if (typeof projected === 'string' && projected !== '') {
    return {
      title: projected,
      messageSeqs: [],
      source: { kind: 'fallback' },
      eventSeq: typeof events?.at(-1)?.seq === 'number' ? events.at(-1).seq : 0,
      updatedAt: typeof events?.at(-1)?.time === 'number' ? events.at(-1).time : 0,
    }
  }
  return undefined
}

/** Read the archived session id set when workspaceRegistry is available. */
function archivedSessionSet(ctx) {
  try {
    const registry = safeGet(ctx, 'workspaceRegistry')
    if (registry === undefined || !Array.isArray(registry.archivedSessionIds)) return undefined
    return new Set(registry.archivedSessionIds.map(String))
  } catch {
    return undefined
  }
}

/** Last durable event seq of an event array, or undefined for an empty log. */
function lastEventSeq(events) {
  const value = Array.isArray(events) ? events.at(-1)?.seq : undefined
  return typeof value === 'number' ? value : undefined
}

/** Build one SessionSummary from resolved live/cold facts. */
function buildSessionSummary({
  ctx,
  sessionId,
  header,
  events,
  live,
  agent,
  running,
  titleSnapshot,
  archivedSet,
  seq,
}) {
  const list = Array.isArray(events) ? events : []
  const createdAt = typeof header?.createdAt === 'number' ? header.createdAt : undefined
  const lastEvent = list.length > 0 ? list[list.length - 1] : undefined
  const lastTime = typeof lastEvent?.time === 'number' ? lastEvent.time : 0
  const titleTime = typeof titleSnapshot?.updatedAt === 'number' ? titleSnapshot.updatedAt : 0
  const updatedAt = Math.max(createdAt ?? 0, lastTime, titleTime)
  const lastSeq = seq ?? lastEventSeq(list)
  const isRunning = running === true || (agent !== undefined && agent.status === 'running')
  const summary = {
    sessionId,
    title: typeof titleSnapshot?.title === 'string' ? titleSnapshot.title : null,
    titleSnapshot: titleSnapshot ?? null,
    createdAt: createdAt ?? updatedAt,
    updatedAt,
    live: live === true,
    running: isRunning,
    blank: !list.some(event => event?.type === 'user/message'),
    agentAvailable: agent !== undefined,
    ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
    ...(parentSessionIdOf(header) === undefined ? {} : { parentSessionId: parentSessionIdOf(header) }),
    ...(header?.origin === 'subagent' ? { origin: 'subagent' } : {}),
    ...(header?.isSeeded === true ? { isSeeded: true } : {}),
    ...(typeof header?.delegationDepth === 'number' ? { delegationDepth: header.delegationDepth } : {}),
    ...(typeof header?.agentPreset === 'string' ? { agentPreset: header.agentPreset } : {}),
    ...(archivedSet === undefined ? {} : { archived: archivedSet.has(sessionId) }),
  }
  if (lastSeq !== undefined) summary.seq = lastSeq
  return summary
}

/** Reapply the current archived flag to a cached base summary. */
function withArchivedSummary(summary, sessionId, archivedSet) {
  return archivedSet === undefined
    ? { ...summary }
    : { ...summary, archived: archivedSet.has(sessionId) }
}

/** Default subagent capability flags from mounted services. */
function subagentCapabilities(ctx, record = {}) {
  const service = safeGet(ctx, 'subagents')
  const canInterrupt = typeof service?.interrupt === 'function'
    || typeof service?.interruptByUser === 'function'
  const mode = record.mode
  const canPrompt = typeof service?.prompt === 'function'
    && mode !== 'one-shot'
    && mode !== 'external'
    && (mode === 'continuable' || (mode === undefined && record.local !== false))
  return {
    prompt: canPrompt,
    interrupt: canInterrupt,
    cancel: canInterrupt,
    transcript: record.mode !== 'external'
      && (safeGet(ctx, 'sessionQuery') !== undefined
        || getSession(ctx, record.sessionId) !== undefined
        || getSession(ctx, record.childSessionId) !== undefined),
  }
}

/** Map a SessionQueryError / session lookup failure to a typed sideband error. */
function mapSessionQueryError(error, fallbackMessage) {
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : fallbackMessage
  if (code === 'SESSION_QUERY_SESSION_NOT_FOUND') {
    return new RpcError(ERRORS.NOT_FOUND, message, { code: 'SESSION_NOT_FOUND' })
  }
  if (code === 'SESSION_QUERY_ABORTED') {
    return new RpcError(ERRORS.CANCELLED, message, { code: 'CANCELLED' })
  }
  if (code === 'SESSION_QUERY_CORRUPT_SESSION' || code === 'SESSION_QUERY_SOURCE_CONFLICT') {
    return new RpcError(ERRORS.CONFLICT, message, { code: code ?? 'SESSION_CORRUPT' })
  }
  if (code === 'SESSION_QUERY_PERSISTENCE_FAILED') {
    return new RpcError(ERRORS.INTERNAL, message, { code })
  }
  return mapCodedError(error, ERRORS.INTERNAL, fallbackMessage)
}

/** Map a DSH subagent/prompt failure to a typed sideband error. */
function mapSubagentError(error, childSessionId, fallbackMessage = 'Subagent operation failed') {
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : fallbackMessage
  const details = isRecord(error?.details) ? { ...error.details } : {}
  const detail = {
    ...details,
    ...(code === undefined ? {} : { code }),
    ...(childSessionId === undefined ? {} : { childSessionId }),
  }
  switch (code) {
    case 'gateway/bad-request':
    case 'subagent/invalid-time-zone':
    case 'subagent/attachment-invalid':
    case 'MODEL_DOES_NOT_SUPPORT_IMAGES':
    case 'ATTACHMENT_INVALID':
      return new RpcError(ERRORS.INVALID_PARAMS, message, {
        ...detail,
        code: code ?? 'INVALID_PARAMS',
      })
    case 'subagent/unauthorized':
    case 'UNAUTHORIZED':
      return new RpcError(ERRORS.NOT_FOUND, message, {
        ...detail,
        code: code ?? 'subagent/unauthorized',
      })
    case 'subagent/not-resumable':
    case 'subagent/delivery-unavailable':
    case 'NOT_RESUMABLE':
    case 'DRAINING':
    case 'ACTIVATION_CLOSING':
    case 'ACTIVATION_LIMIT_REACHED':
    case 'CONTINUATION_UNAVAILABLE':
    case 'PERSISTENCE_UNAVAILABLE':
      return new RpcError(ERRORS.CONFLICT, message, {
        ...detail,
        code: code ?? 'subagent/delivery-unavailable',
      })
    case 'gateway/cancelled':
    case 'CANCELLED':
      return new RpcError(ERRORS.CANCELLED, message, {
        ...detail,
        code: 'CANCELLED',
      })
    case 'SUBAGENT_CONTROL_QUERY_UNAVAILABLE':
      return new RpcError(ERRORS.FEATURE_UNAVAILABLE, message, {
        ...detail,
        code: 'FEATURE_UNAVAILABLE',
        feature: 'subagents',
        services: ['sessionQuery'],
      })
    case 'SUBAGENT_CONTROL_PROJECTIONS_UNAVAILABLE':
      return new RpcError(ERRORS.FEATURE_UNAVAILABLE, message, {
        ...detail,
        code: 'FEATURE_UNAVAILABLE',
        feature: 'subagents',
        services: ['sessionProjections'],
      })
    case 'SUBAGENT_CONTROL_SESSION_STORE_UNAVAILABLE':
      return new RpcError(ERRORS.FEATURE_UNAVAILABLE, message, {
        ...detail,
        code: 'FEATURE_UNAVAILABLE',
        feature: 'subagents',
        services: ['sessions'],
      })
    default:
      return new RpcError(ERRORS.INTERNAL, message, {
        ...detail,
        code: code ?? 'SUBAGENT_FAILED',
      })
  }
}

/** Map a compaction end error string to an ACP-style transaction status. */
function compactionStatusForError(error) {
  if (typeof error !== 'string' || error === '') return 'completed'
  return /cancel|abort/iu.test(error) ? 'cancelled' : 'failed'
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

/** Stable DSH GoalError code routing. */
const GOAL_ERROR_MAP = {
  GOAL_AGENT_NOT_LIVE: { rpcCode: ERRORS.NOT_FOUND, code: 'GOAL_AGENT_NOT_LIVE' },
  GOAL_NOT_FOUND: { rpcCode: ERRORS.NOT_FOUND, code: 'GOAL_NOT_FOUND' },
  GOAL_ALREADY_EXISTS: { rpcCode: ERRORS.CONFLICT, code: 'GOAL_ALREADY_EXISTS' },
  GOAL_STALE_REVISION: { rpcCode: ERRORS.STALE_REVISION, code: 'GOAL_STALE_REVISION' },
  GOAL_INVALID_OBJECTIVE: { rpcCode: ERRORS.INVALID_PARAMS, code: 'GOAL_INVALID_OBJECTIVE' },
  GOAL_INVALID_MAX_ROUNDS: { rpcCode: ERRORS.INVALID_PARAMS, code: 'GOAL_INVALID_MAX_ROUNDS' },
  GOAL_INVALID_BLOCK_REASON: { rpcCode: ERRORS.INVALID_PARAMS, code: 'GOAL_INVALID_BLOCK_REASON' },
  GOAL_INVALID_EDIT: { rpcCode: ERRORS.INVALID_PARAMS, code: 'GOAL_INVALID_EDIT' },
  GOAL_INVALID_TRANSITION: { rpcCode: ERRORS.CONFLICT, code: 'GOAL_INVALID_TRANSITION' },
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
      case 'resync': {
        this.sendResult(id, await this.sideband.handleResync(params))
        return
      }
      case 'session/resync':
      case 'sessions.resync':
      case 'sessions/resync': {
        this.sendResult(id, await this.sideband.handleSessionResync(params))
        return
      }
      case 'subagents.list':
      case 'subagents/list': {
        this.sendResult(id, await this.sideband.handleSubagentsList(params))
        return
      }
      case 'subagents.transcript':
      case 'subagents/transcript': {
        this.sendResult(id, await this.sideband.handleSubagentsTranscript(params))
        return
      }
      case 'subagents.prompt':
      case 'subagents/prompt': {
        const controller = new AbortController()
        if (id !== undefined && id !== null) this.inflight.set(id, controller)
        try {
          const result = await this.sideband.handleSubagentsPrompt(params, controller.signal)
          this.sendResult(id, result)
        } finally {
          if (id !== undefined && id !== null) this.inflight.delete(id)
        }
        return
      }
      case 'subagents.interrupt':
      case 'subagents/interrupt': {
        this.sendResult(id, this.sideband.handleSubagentsInterrupt(params))
        return
      }
      case 'goals.get':
      case 'goals/get':
      case 'goals/state': {
        this.sendResult(id, this.sideband.handleGoalsGet(params))
        return
      }
      case 'goals.control':
      case 'goals/control': {
        this.sendResult(id, this.sideband.handleGoalsControl(params))
        return
      }
      case 'plan.get':
      case 'plan/get': {
        this.sendResult(id, this.sideband.handlePlanGet(params))
        return
      }
      case 'plan.set':
      case 'plan/set': {
        this.sendResult(id, this.sideband.handlePlanSet(params))
        return
      }
      case 'queue.list':
      case 'queue/list': {
        this.sendResult(id, this.sideband.handleQueueList(params))
        return
      }
      case 'queue.submit':
      case 'queue/submit': {
        const controller = new AbortController()
        if (id !== undefined && id !== null) this.inflight.set(id, controller)
        try {
          const result = await this.sideband.handleQueueSubmit(params, controller.signal)
          this.sendResult(id, result)
        } finally {
          if (id !== undefined && id !== null) this.inflight.delete(id)
        }
        return
      }
      case 'queue.update':
      case 'queue/update': {
        this.sendResult(id, this.sideband.handleQueueUpdate(params))
        return
      }
      case 'queue.clear':
      case 'queue/clear':
      case 'queue.cancel':
      case 'queue/cancel': {
        this.sendResult(id, this.sideband.handleQueueClear(params))
        return
      }
      case 'recap.generate': {
        const controller = new AbortController()
        if (id !== undefined && id !== null) this.inflight.set(id, controller)
        try {
          const result = await this.sideband.handleRecapGenerate(params, controller.signal)
          this.sendResult(id, result)
        } finally {
          if (id !== undefined && id !== null) this.inflight.delete(id)
        }
        return
      }
      case 'btw.ask': {
        const controller = new AbortController()
        if (id !== undefined && id !== null) this.inflight.set(id, controller)
        try {
          const result = await this.sideband.handleBtwAsk(params, controller)
          this.sendResult(id, result)
        } finally {
          if (id !== undefined && id !== null) this.inflight.delete(id)
        }
        return
      }
      case 'btw.cancel': {
        this.sendResult(id, this.sideband.handleBtwCancel(params))
        return
      }
      case 'compaction.summary':
      case 'compaction/summary': {
        this.sendResult(id, await this.sideband.handleCompactionSummary(params))
        return
      }
      case 'sessions.cut': {
        this.sendResult(id, await this.sideband.handleSessionsCut(params))
        return
      }
      case 'sessions.list':
      case 'sessions/list':
      case 'session/list': {
        this.sendResult(id, await this.sideband.handleSessionsList(params))
        return
      }
      case 'sessions.metadata':
      case 'sessions/metadata': {
        this.sendResult(id, await this.sideband.handleSessionsMetadata(params))
        return
      }
      case 'session/metadata': {
        this.sendResult(id, await this.sideband.handleSessionMetadata(params))
        return
      }
      case 'sessions.rename':
      case 'sessions/rename':
      case 'session/rename': {
        this.sendResult(id, await this.sideband.handleSessionsRename(params))
        return
      }
      case 'sessions.transcript':
      case 'sessions/transcript':
      case 'session/transcript': {
        this.sendResult(id, await this.sideband.handleSessionsTranscript(params))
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

/** True for a non-negative safe integer. */
function isSafeNonNegativeInteger(value) {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0
}

/** Read one event at an exact seq, tolerating sparse or out-of-order arrays. */
function eventAtSeq(events, seq) {
  if (!isSafeNonNegativeInteger(seq)) return undefined
  const direct = events[seq]
  if (direct?.seq === seq) return direct
  return events.find(event => event?.seq === seq)
}

/** Copy a log prefix through an inclusive seq in log order. */
function eventsThroughSeq(events, boundary) {
  if (!isSafeNonNegativeInteger(boundary)) return []
  return events.filter(event => (
    isRecord(event)
    && typeof event.seq === 'number'
    && Number.isSafeInteger(event.seq)
    && event.seq >= 0
    && event.seq <= boundary
  ))
}

/** Return the still-open compaction id, if any, from durable events. */
function activeCompactionIdOf(events) {
  const active = new Set()
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event)) continue
    const id = isRecord(event.data) && typeof event.data.compactionId === 'string'
      ? event.data.compactionId
      : undefined
    if (id === undefined || id === '') continue
    if (event.type === 'compaction/start') active.add(id)
    else if (event.type === 'compaction/end') active.delete(id)
  }
  return active.size > 0 ? [...active][0] : undefined
}

/** Find a human user-message event by data.id. */
function findCutMessageEvent(events, messageId) {
  let match
  for (const event of Array.isArray(events) ? events : []) {
    if (event?.type !== 'user/message' || !isRecord(event.data)) continue
    if (event.data.id !== messageId) continue
    const source = event.data.source
    if (isRecord(source)
      && typeof source.kind === 'string'
      && source.kind !== ''
      && !SESSION_CUT_USER_SOURCE_KINDS.has(source.kind)) {
      continue
    }
    match = event
  }
  return match
}

/** Rewind boundary: the seq just before the selected message's enclosing turn. */
function rewindBoundaryForEvent(events, selected) {
  for (let seq = selected.seq; seq >= 0; seq -= 1) {
    const event = eventAtSeq(events, seq)
    if (event === undefined) break
    if (event.type === 'turn/start') return event.seq - 1
    if (event.type === 'turn/end') break
  }
  return selected.seq - 1
}

/** First text block text, trimmed (DSH turnUserText semantics). */
function firstTextOfContent(content) {
  if (!Array.isArray(content)) return ''
  const block = content.find(item => item?.type === 'text')
  return typeof block?.text === 'string' ? block.text.trim() : ''
}

/** Restored prompt text from the dropped turn's first user-sourced message. */
function droppedTurnUserText(events, boundary) {
  const endSeq = lastEventSeq(events) ?? boundary
  for (let seq = boundary + 1; seq <= endSeq; seq += 1) {
    const event = eventAtSeq(events, seq)
    if (event === undefined) continue
    if (event.type === 'turn/end') break
    if (event.type !== 'user/message' || !isRecord(event.data)) continue
    const source = event.data.source
    if (!isRecord(source) || source.kind !== 'user') continue
    const text = firstTextOfContent(event.data.content)
    if (text !== '') return text
  }
  return ''
}

/** Track open turn/step markers over events (v4 log). */
function deriveOpenTurnState(events) {
  let openTurn = null
  let openStep = null
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event) || typeof event.type !== 'string') continue
    switch (event.type) {
      case 'turn/start':
        openTurn = event.data?.turn
        openStep = null
        break
      case 'turn/end':
        openTurn = null
        openStep = null
        break
      case 'step/start':
        openStep = event.data?.step
        break
      case 'step/end':
        openStep = null
        break
      default:
        break
    }
  }
  return { openTurn, openStep }
}

/**
 * Minimal dependency-free replication of DSH `interruptedTurnClosers` /
 * `ToolCallRecovery`: synthesize error tool results, `step/end`, and
 * `turn/end` for an open tail turn.
 */
function openTurnClosers(events, cause) {
  const causeKind = cause?.kind === 'forked' ? 'forked' : 'interrupted'
  const text = SESSION_CUT_CLOSER_TEXT[causeKind]
  const pendingCalls = new Map()
  let openTurn = null
  let openStep = null
  let last
  for (const event of Array.isArray(events) ? events : []) {
    if (!isRecord(event) || typeof event.type !== 'string') continue
    last = { seq: event.seq, time: event.time }
    switch (event.type) {
      case 'turn/start':
      case 'turn/end':
      case 'step/end':
        pendingCalls.clear()
        break
      case 'assistant/message': {
        const content = event.data?.message?.content
        if (Array.isArray(content)) {
          for (const block of content) {
            if (block?.type === 'tool-call') {
              pendingCalls.set(block.id, {
                turn: event.data?.turn,
                step: event.data?.step,
              })
            }
          }
        }
        break
      }
      case 'tool/call': {
        const entry = pendingCalls.get(event.data?.callId)
        if (entry !== undefined) entry.callSeq = event.seq
        break
      }
      case 'tool/result': {
        const callId = event.data?.message?.source?.callId
        const entry = pendingCalls.get(callId)
        if (event.surfaceOp === 'append'
          && entry !== undefined
          && entry.turn === event.data?.turn
          && entry.step === event.data?.step) {
          pendingCalls.delete(callId)
        }
        break
      }
      default:
        break
    }
    switch (event.type) {
      case 'turn/start':
        openTurn = event.data?.turn
        openStep = null
        break
      case 'turn/end':
        openTurn = null
        openStep = null
        break
      case 'step/start':
        openStep = event.data?.step
        break
      case 'step/end':
        openStep = null
        break
      default:
        break
    }
  }
  if (openTurn === null || last === undefined) return []
  let seq = isSafeNonNegativeInteger(last.seq) ? last.seq + 1 : 0
  const time = last.time
  const closers = []
  for (const [callId, entry] of pendingCalls) {
    const started = entry.callSeq !== undefined
    const message = {
      id: `${causeKind}-tool-result-${callId}-${seq}`,
      role: 'tool',
      toolCallId: callId,
      isError: true,
      source: { kind: 'tool', callId },
      content: [{
        type: 'text',
        text: started ? text.started : text.notStarted,
      }],
    }
    closers.push({
      type: 'tool/result',
      seq,
      time,
      data: {
        turn: entry.turn,
        step: entry.step,
        message,
        error: started
          ? { name: 'ToolOutcomeUnknownError', code: SESSION_CUT_TOOL_OUTCOME_UNKNOWN }
          : { name: 'ToolNotStartedError', code: SESSION_CUT_TOOL_NOT_STARTED },
      },
      surfaceOp: 'append',
      ...(started ? { sourceEventSeqs: [entry.callSeq] } : {}),
    })
    seq += 1
  }
  if (openStep !== null) {
    closers.push({
      type: 'step/end',
      seq,
      time,
      data: { turn: openTurn, step: openStep },
    })
    seq += 1
  }
  closers.push({
    type: 'turn/end',
    seq,
    time,
    data: { turn: openTurn, reason: { kind: causeKind } },
  })
  return closers
}

/** Decide whether a seed's open tail turn can be closed by child-owned closers. */
function analyzeOpenTurnClosability(events) {
  const state = deriveOpenTurnState(events)
  if (state.openTurn === null) return { closable: true, open: false, turn: undefined }
  if (!isSafeNonNegativeInteger(state.openTurn)) {
    return { closable: false, open: true, reason: 'open turn has no valid turn number' }
  }
  if (state.openStep !== null && !isSafeNonNegativeInteger(state.openStep)) {
    return { closable: false, open: true, reason: 'open step has no valid step number' }
  }
  try {
    openTurnClosers(events, { kind: 'interrupted' })
  } catch (error) {
    return {
      closable: false,
      open: true,
      reason: typeof error?.message === 'string' && error.message !== ''
        ? error.message
        : 'open turn cannot be closed',
    }
  }
  return { closable: true, open: true, turn: state.openTurn }
}

/** Append DSH TUI `closeLiveForkTurn` semantics to a live child Session. */
function appendForkClosers(session, turn) {
  let events
  if (typeof session?.snapshotEvents === 'function') {
    events = session.snapshotEvents()
    if (!Array.isArray(events)) throw new Error('live Session contract violation: snapshotEvents() did not return an array')
  } else if (Array.isArray(session?.events)) {
    events = session.events
  } else {
    throw new Error('live Session contract violation: neither snapshotEvents() nor events is available')
  }
  const closers = openTurnClosers(events, { kind: 'interrupted' })
  for (const event of closers) {
    switch (event.type) {
      case 'tool/result':
        session.append('tool/result', event.data, {
          surfaceOp: event.surfaceOp,
          ...(event.sourceEventSeqs === undefined ? {} : { sourceEventSeqs: event.sourceEventSeqs }),
        })
        break
      case 'step/end':
        session.append('step/end', event.data)
        break
      case 'turn/end':
        if (event.data.turn !== turn) {
          throw new Error('fork turn closure does not match its selected turn')
        }
        session.append('turn/end', { turn, reason: { kind: 'aborted', reason: { kind: 'user' } } })
        break
      default:
        throw new Error(`unsupported fork closure event: ${event.type}`)
    }
  }
}

/** Normalize a provider/model route object. */
function normalizeModelRoute(route) {
  if (!isRecord(route)) return undefined
  if (typeof route.provider !== 'string' || route.provider === '') return undefined
  if (typeof route.model !== 'string' || route.model === '') return undefined
  return {
    provider: route.provider,
    model: route.model,
    ...(typeof route.reasoningEffort === 'string' && route.reasoningEffort !== ''
      ? { reasoningEffort: route.reasoningEffort }
      : {}),
  }
}

/** Resolve the source Agent's current model route for child agentOptions. */
function sourceAgentRoute(agent, events) {
  try {
    const model = agent?.model
    if (model !== undefined && model !== null && typeof model.current === 'function') {
      const route = normalizeModelRoute(model.current())
      if (route !== undefined) return route
    }
  } catch {
    // Fall through to recorded/options route.
  }
  const fromOptions = normalizeModelRoute(agent?.options)
  if (fromOptions !== undefined) return fromOptions
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const event = events[index]
    if (event?.type === 'request/header' && isRecord(event.data?.header?.config)) {
      const route = normalizeModelRoute(event.data.header.config)
      if (route !== undefined) return route
    }
  }
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const event = events[index]
    if (event?.type === 'model/selection') {
      const route = normalizeModelRoute(event.data)
      if (route !== undefined) return route
    }
  }
  return {}
}

/** Resolve the source durable agent preset (selected event wins over header). */
function sourceAgentPreset(sourceSession, events) {
  for (let index = events.length - 1; index >= 0; index -= 1) {
    const event = events[index]
    if (event?.type !== 'agent-preset/selected' || !isRecord(event.data)) continue
    if (typeof event.data.agentPreset === 'string' && event.data.agentPreset !== '') {
      return event.data.agentPreset
    }
  }
  const header = sessionHeaderOf(sourceSession)
  return typeof header?.agentPreset === 'string' && header.agentPreset !== ''
    ? header.agentPreset
    : undefined
}

/** Clean a derived child title and apply a fallback. */
function normalizeCutTitle(value, fallback) {
  const cleaned = typeof value === 'string'
    ? value
      .replace(/\u001B\[[0-?]*[ -/]*[@-~]/gu, '')
      .replace(/[\u0000-\u001F\u007F-\u009F]/gu, ' ')
      .replace(/\s+/gu, ' ')
      .trim()
    : ''
  return cleaned !== '' ? cleaned : fallback
}

/** Derive a distinguishing title for a cut child session. */
function deriveCutTitle(mode, sourceTitle, sourceSessionId) {
  const shortId = sourceSessionId.slice(0, 8)
  const base = typeof sourceTitle === 'string' && sourceTitle.trim() !== ''
    ? sourceTitle.trim()
    : undefined
  if (mode === 'fork') {
    return normalizeCutTitle(base === undefined ? `Fork: ${shortId}` : `${base} (fork)`, `Fork: ${shortId}`)
  }
  if (mode === 'rewind') {
    return normalizeCutTitle(base === undefined ? `Rewind: ${shortId}` : `${base} (rewind)`, `Rewind: ${shortId}`)
  }
  return normalizeCutTitle(base === undefined ? `Fork: ${shortId}` : `Fork: ${base}`, `Fork: ${shortId}`)
}

/** Map a child creation/flush/dispose failure to a typed internal error. */
function mapCutInternalError(error, fallbackMessage = 'Session cut failed') {
  if (error instanceof RpcError) return error
  const code = typeof error?.code === 'string' && error.code !== '' ? error.code : 'SESSION_CUT_FAILED'
  const message = typeof error?.message === 'string' && error.message !== ''
    ? error.message
    : fallbackMessage
  return new RpcError(ERRORS.INTERNAL, message, { code })
}

/** Best-effort durable workspace attachment for a cut child. */
async function attachCutChildToWorkspace(ctx, cwd, sessionId) {
  if (typeof cwd !== 'string' || cwd === '') return false
  try {
    const registry = safeGet(ctx, 'workspaceRegistry')
    if (registry === undefined || registry === null) return false
    let workspace
    if (typeof registry.resolveByPath === 'function') workspace = await registry.resolveByPath(cwd)
    if ((workspace === undefined || workspace === null) && typeof registry.create === 'function') {
      workspace = await registry.create(cwd)
    }
    if (workspace === undefined || workspace === null || typeof workspace.attachSession !== 'function') {
      return false
    }
    await workspace.attachSession(sessionId)
    return true
  } catch {
    return false
  }
}

/** Append a durable session/title event to a child, preferring its live Session. */
async function applyCutTitle(ctx, session, title) {
  if (session === undefined || session === null || typeof title !== 'string' || title === '') return false
  try {
    if (typeof session.append === 'function') {
      session.append('session/title', {
        title,
        messageSeqs: [],
        source: { kind: 'user' },
      })
      return true
    }
  } catch {
    // Fall through to the optional title service.
  }
  try {
    const service = safeGet(ctx, 'sessionTitle')
    if (service !== undefined && typeof service.rename === 'function') {
      await service.rename(session, title)
      return true
    }
  } catch {
    // Title derivation is optional.
  }
  return false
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
    this.subagents = new Map()
    this.compactions = new Map()
    this.titleSeqs = new Map()
    this.resyncSeq = 0
    this.goalStates = new Map()
    this.planStates = new Map()
    this.queueMeta = new Map()
    this.queueFingerprints = new Map()
    this.queueRequests = new Map()
    this.queueAdmissionChains = new Map()
    this.coldSummaryCache = new Map()
    this.coldSummaryFlights = new Map()
    this.summaryGenerations = new Map()
    this.collectFlights = new Map()
    this.coldCachePersistenceIdentity = undefined
    this.heavyColdReads = 0
    this.heavyColdReadWaiters = []
    this.activeBtw = new Set()
    /** Child ids created internally by sessions.cut whose disposed broadcast is suppressed. */
    this.cutChildren = new Set()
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
    this.subscribeEvent('subagent/start', info => this.handleSubagentStart(info), { global: true })
    this.subscribeEvent('subagent/end', info => this.handleSubagentEnd(info), { global: true })
    this.subscribeEvent('agent/created', payload => this.handleAgentCreated(payload), { global: true })
    this.subscribeEvent('agent/disposed', payload => this.handleAgentDisposed(payload), { global: true })
    this.subscribeEvent('agent/status', payload => this.handleAgentStatus(payload), { global: true })
    this.subscribeEvent('agent/error', payload => this.handleAgentError(payload), { global: true })
    this.subscribeEvent('session/created', session => this.handleSessionLifecycle('created', session), { global: true })
    this.subscribeEvent('session/disposed', session => this.handleSessionLifecycle('disposed', session), { global: true })
    this.subscribeEvent('session/flush', session => this.handleSessionLifecycle('flushed', session), { global: true })
    this.subscribeEvent('llm/stream', (options, next) => this.observeLlmStream(options, next), { global: true })
    this.subscribeEvent('commands/change', () => this.handleCommandsChange(), { global: true })
    this.subscribeEvent('goal/changed', payload => this.handleGoalChanged(payload), { global: true })
    this.subscribeEvent('goal/activation-changed', payload => this.handleGoalActivationChanged(payload), { global: true })
    this.ensureProjectionSubscription()
    this.subscribeEvent(
      'agent/inbox/inserted',
      payload => this.handleInboxEvent('inserted', payload),
      { global: true },
    )
    this.subscribeEvent(
      'agent/inbox/claimed',
      payload => this.handleInboxEvent('claimed', payload),
      { global: true },
    )
    this.subscribeEvent(
      'agent/inbox/discarded',
      payload => this.handleInboxEvent('discarded', payload),
      { global: true },
    )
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

  /** Subscribe to session projection changes for plan state when available. */
  ensureProjectionSubscription() {
    if (this.closed) return
    const projections = safeGet(this.ctx, 'sessionProjections')
    if (projections === undefined || typeof projections.onEventChanged !== 'function') return
    try {
      const dispose = projections.onEventChanged((session, changes, seq) => {
        this.handleProjectionEventChanged(session, changes, seq)
      })
      if (typeof dispose === 'function') this.disposers.push(dispose)
    } catch {
      // Optional projection change feed unavailable.
    }
  }

  handleProjectionEventChanged(session, changes, seq) {
    try {
      if (!Array.isArray(changes)) return
      const sessionId = sessionIdOf(session)
      if (sessionId === undefined) return
      const change = changes.find(entry => entry?.key === 'plan')
      if (change === undefined) return
      const value = change.val
      if (!isRecord(value) || typeof value.active !== 'boolean') return
      this.publishPlanUpdate(sessionId, {
        active: value.active,
        pending: value.pending === true,
        ...(typeof seq === 'number' ? { seq } : {}),
        source: 'projection',
      })
    } catch {
      // Observer failures never disturb event forwarding.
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
      this.invalidateSessionSummaryCache(sessionId)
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
      if (typeof event.type === 'string' && event.type.startsWith('compaction/')) {
        this.handleCompactionEvent(sessionId, event)
      }
      if (event.type === 'goal/change') {
        this.handleGoalChangeEvent(session, sessionId, event)
      } else if (event.type === 'agent/inbox/spliced') {
        this.handleInboxSplicedEvent(sessionId, event)
      } else if (event.type === 'plan/mode') {
        this.handlePlanModeEvent(sessionId, event)
      } else if (
        event.type === 'command/run'
        || event.type === 'command/done'
      ) {
        this.syncPlanProjection(session, sessionId, {
          ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
          source: 'session/event',
        })
      }
      if (event.type === 'subagent/catalog') {
        this.handleSubagentCatalog(session, sessionId, event)
      } else if (event.type === 'subagent/descriptor') {
        this.handleSubagentDescriptor(session, sessionId, event)
      } else if (event.type === 'session/title') {
        this.handleSessionTitleEvent(session, sessionId, event)
      } else {
        this.noteSubagentSessionEvent(session, sessionId, event)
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

  /** Routing ids for session metadata notifications (child updates reach parent/root). */
  sessionMetaTargets(sessionId, session) {
    const parent = parentSessionIdOf(session) ?? this.subagents.get(sessionId)?.parentSessionId
    if (parent === undefined) return [sessionId]
    return [sessionId, parent, resolveRootSessionId(this.ctx, parent)]
  }

  /** Broadcast one notification to connections matching any of several session ids. */
  broadcastAny(channel, sessionIds, method, params) {
    if (this.closed) return
    const ids = [...new Set((sessionIds ?? []).filter(id => typeof id === 'string' && id !== ''))]
    const targets = ids.length === 0 ? [undefined] : ids
    let payload
    try {
      payload = `${JSON.stringify({ jsonrpc: '2.0', method, params })}\n`
    } catch {
      return
    }
    for (const connection of this.connections) {
      if (connection.destroyed || connection.socket.destroyed) continue
      if (!targets.some(id => connection.matches(id, channel))) continue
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

  /** Resolve the three session-cut services, checking usable methods. */
  requireCutServices() {
    const missing = []
    const sessions = safeGet(this.ctx, 'sessions')
    if (!cutServiceUsable('sessions', sessions)) missing.push('sessions')
    const agents = safeGet(this.ctx, 'agents')
    if (!cutServiceUsable('agents', agents)) missing.push('agents')
    const persistence = safeGet(this.ctx, 'sessionPersistence')
    if (!cutServiceUsable('sessionPersistence', persistence)) missing.push('sessionPersistence')
    if (missing.length > 0) throw featureUnavailable('session-cut', missing)
    return { sessions, agents, persistence }
  }

  /** Resolve optional aux-query services, reporting every missing one. */
  requireAuxServices(feature) {
    const missing = []
    const llm = safeGet(this.ctx, 'llm')
    if (llm === undefined || typeof llm.stream !== 'function') missing.push('llm')
    const agents = safeGet(this.ctx, 'agents')
    if (agents === undefined || typeof agents.get !== 'function') missing.push('agents')
    if (missing.length > 0) throw featureUnavailable(feature, missing)
    return { llm, agents }
  }

  /** Resolve an exact live Agent with its live Session for aux queries. */
  requireAuxAgent(agents, sessionId) {
    let agent
    try {
      agent = agents.get(sessionId)
    } catch {
      agent = undefined
    }
    if (agent === undefined || agent === null || agent.session === undefined || agent.session === null) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    return agent
  }

  /** Handle recap.generate with an abortable no-tools LLM call. */
  async handleRecapGenerate(params, signal) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'recap.generate params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    if (params.force !== undefined && typeof params.force !== 'boolean') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'force must be a boolean', {
        code: 'INVALID_PARAMS',
        field: 'force',
      })
    }
    const { llm, agents } = this.requireAuxServices('recap')
    const agent = this.requireAuxAgent(agents, sessionId)
    if (signal?.aborted === true) throw cancelledError('Recap cancelled')
    const session = agent.session
    const activity = collectRecentActivity(sessionEvents(session), RECAP_RECENT_CHARS)
    if (activity === '') {
      throw new RpcError(ERRORS.CONFLICT, 'No recent activity to recap.', {
        code: 'RECAP_NO_ACTIVITY',
      })
    }
    let request
    try {
      const message = createAuxUserMessage(wrapRecapPrompt(activity), 'dsh-tui-recap')
      request = buildAuxLlmRequest(agent, session, [message], false, signal)
    } catch (error) {
      if (error instanceof RpcError) throw error
      throw mapAuxLlmError(error, 'recap', signal)
    }
    const answer = await runAuxSideCall(llm, request, signal, 'recap')
    const parsed = parseRecapResponse(answer)
    return parsed.title === undefined
      ? { summary: parsed.summary }
      : { summary: parsed.summary, title: parsed.title }
  }

  /** Handle btw.ask as an independent side branch without session writes. */
  async handleBtwAsk(params, controller) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'btw.ask params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const question = requiredString(params, 'question').trim()
    const requestId = optionalString(params, 'requestId')
    const history = []
    if (params.history !== undefined) {
      if (!Array.isArray(params.history)) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'history must be an array', {
          code: 'INVALID_PARAMS',
          field: 'history',
        })
      }
      for (const entry of params.history) {
        if (!isRecord(entry) || typeof entry.question !== 'string' || typeof entry.answer !== 'string') {
          throw new RpcError(ERRORS.INVALID_PARAMS, 'history entries must have string question and answer', {
            code: 'INVALID_PARAMS',
            field: 'history',
          })
        }
        history.push({ question: entry.question, answer: entry.answer })
      }
    }
    const { llm, agents } = this.requireAuxServices('btw')
    const agent = this.requireAuxAgent(agents, sessionId)
    const signal = controller?.signal
    if (signal?.aborted === true) throw cancelledError('Side question cancelled')
    const session = agent.session
    const events = sessionEvents(session)
    const running = openStepToolCallIds(events)
    const derived = sessionDerivedMessages(session, events)
    const historySplit = splitUnresolvedToolCalls(derived, running)
    const { prior, omittedOlder } = selectSideThreadHistory(history)
    const prompt = wrapSideQuestionPrompt(
      sideThreadQuestion(question, prior, omittedOlder),
      historySplit.pending,
    )
    let request
    try {
      const message = createAuxUserMessage(prompt, 'dsh-tui-btw')
      request = buildAuxLlmRequest(agent, session, [...historySplit.messages, message], true, signal)
    } catch (error) {
      if (error instanceof RpcError) throw error
      throw mapAuxLlmError(error, 'btw', signal)
    }
    const entry = { sessionId, requestId, controller }
    this.activeBtw.add(entry)
    try {
      if (signal?.aborted === true) throw cancelledError('Side question cancelled')
      const answer = await runAsAuxSideBranch(agents, agent, () => runAuxSideCall(llm, request, signal, 'btw'))
      return { answer }
    } finally {
      this.activeBtw.delete(entry)
    }
  }

  /** Handle btw.cancel by aborting matching active side questions. */
  handleBtwCancel(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'btw.cancel params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const requestId = optionalString(params, 'requestId')
    const { agents } = this.requireAuxServices('btw')
    this.requireAuxAgent(agents, sessionId)
    let count = 0
    for (const entry of [...this.activeBtw]) {
      if (entry.sessionId !== sessionId) continue
      if (requestId !== undefined && entry.requestId !== requestId) continue
      try {
        entry.controller.abort()
      } catch {
        // Already aborted.
      }
      count += 1
    }
    return { cancelled: count > 0, count }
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

  // ── P1: session snapshots, subagents, compaction, metadata, resync ───────

  /** Read a live-preferred session log without resuming a cold Agent. */
  async readSessionSnapshot(sessionId, feature = 'sessions') {
    const liveSession = getSession(this.ctx, sessionId)
    if (liveSession !== undefined) {
      return {
        sessionId,
        header: sessionHeaderOf(liveSession) ?? { id: sessionId },
        events: sessionEvents(liveSession),
        live: true,
        source: 'live',
        inheritedEventCount: typeof liveSession.inheritedEventCount === 'number'
          ? liveSession.inheritedEventCount
          : 0,
      }
    }
    const query = safeGet(this.ctx, 'sessionQuery')
    if (query !== undefined && typeof query.observeSession === 'function') {
      let observation
      try {
        observation = await query.observeSession(sessionId, { projectionMode: 'none' })
        const header = isRecord(observation?.header) ? observation.header : { id: sessionId }
        const events = Array.isArray(observation?.events) ? observation.events : []
        return {
          sessionId,
          header,
          events,
          live: observation?.source === 'live',
          source: 'sessionQuery',
          inheritedEventCount: typeof observation?.inheritedEventCount === 'number'
            ? observation.inheritedEventCount
            : 0,
          cursor: typeof observation?.cursor === 'number' ? observation.cursor : undefined,
        }
      } catch (error) {
        throw mapSessionQueryError(error, `Failed to read session ${sessionId}`)
      } finally {
        try {
          observation?.[Symbol.dispose]?.()
        } catch {
          // Lease disposal is best effort.
        }
      }
    }
    if (query !== undefined && typeof query.readSession === 'function') {
      try {
        const snapshot = await query.readSession(sessionId)
        const header = isRecord(snapshot?.session)
          ? snapshot.session
          : isRecord(snapshot?.header) ? snapshot.header : { id: sessionId }
        return {
          sessionId,
          header,
          events: Array.isArray(snapshot?.events) ? snapshot.events : [],
          live: false,
          source: 'sessionQuery',
          inheritedEventCount: typeof snapshot?.inheritedEventCount === 'number'
            ? snapshot.inheritedEventCount
            : 0,
        }
      } catch (error) {
        throw mapSessionQueryError(error, `Failed to read session ${sessionId}`)
      }
    }
    throw featureUnavailable(feature, ['sessionQuery'])
  }

  /** List logical sessions through sessionQuery or the live store. */
  async listDiscoveredSessions() {
    const query = safeGet(this.ctx, 'sessionQuery')
    if (query !== undefined && typeof query.listSessions === 'function') {
      let records
      try {
        records = await query.listSessions()
      } catch (error) {
        throw mapSessionQueryError(error, 'Failed to list sessions')
      }
      return (Array.isArray(records) ? records : []).filter(isRecord).map(record => ({
        header: isRecord(record.header)
          ? record.header
          : isRecord(record.session) ? record.session : { id: String(record.id ?? '') },
        live: record.live === true,
        persisted: record.persisted === true,
      }))
    }
    const sessions = safeGet(this.ctx, 'sessions')
    if (sessions !== undefined && typeof sessions.list === 'function') {
      const list = sessions.list()
      return (Array.isArray(list) ? list : []).filter(isRecord).map(session => ({
        header: sessionHeaderOf(session) ?? { id: sessionIdOf(session) },
        live: true,
        persisted: false,
        session,
      }))
    }
    const agents = safeGet(this.ctx, 'agents')
    if (agents !== undefined && typeof agents.list === 'function') {
      const list = agents.list()
      return (Array.isArray(list) ? list : []).map(agent => {
        const session = agent?.session
        return {
          header: sessionHeaderOf(session) ?? { id: sessionIdOf(agent) },
          live: true,
          persisted: false,
          session,
        }
      }).filter(record => typeof record.header?.id === 'string')
    }
    return undefined
  }

  /** Build a synchronous SessionSummary from live objects when possible. */
  liveSummarySync(sessionId, options = {}) {
    const { session, live = true, running, titleSnapshot } = options
    const hasAgentOption = Object.hasOwn(options, 'agent')
    const liveSession = session ?? getSession(this.ctx, sessionId)
    const liveAgent = hasAgentOption ? options.agent : getAgent(this.ctx, sessionId)
    const header = sessionHeaderOf(liveSession) ?? sessionHeaderOf(liveAgent?.session)
    if (header === undefined) return undefined
    const events = sessionEvents(liveSession ?? liveAgent?.session)
    const projections = projectionValuesOf(this.ctx, liveSession ?? liveAgent?.session)
    const resolvedTitle = titleSnapshot
      ?? titleSnapshotFor(this.ctx, liveSession ?? liveAgent?.session, events, projections)
    return buildSessionSummary({
      ctx: this.ctx,
      sessionId,
      header,
      events,
      live: live && liveSession !== undefined,
      agent: live ? liveAgent : undefined,
      running: running === true || (live && liveAgent?.status === 'running'),
      titleSnapshot: resolvedTitle,
      archivedSet: archivedSessionSet(this.ctx),
      seq: lastEventSeq(events),
    })
  }

  /** Build an async SessionSummary from live or cold session data. */
  async sessionSummaryFor(sessionId, archivedSet) {
    const snapshot = await this.readSessionSnapshot(sessionId, 'sessions')
    const liveSession = getSession(this.ctx, sessionId)
    const agent = getAgent(this.ctx, sessionId)
    const projections = projectionValuesOf(this.ctx, liveSession)
    const titleSnapshot = titleSnapshotFor(this.ctx, liveSession, snapshot.events, projections)
    return buildSessionSummary({
      ctx: this.ctx,
      sessionId,
      header: snapshot.header,
      events: snapshot.events,
      live: snapshot.live || liveSession !== undefined,
      agent,
      running: agent?.status === 'running',
      titleSnapshot,
      archivedSet,
      seq: lastEventSeq(snapshot.events),
    })
  }

  /** Drop cached and in-flight summary state for one session. */
  invalidateSessionSummaryCache(sessionId) {
    if (typeof sessionId !== 'string' || sessionId === '') return
    this.summaryGenerations.set(sessionId, (this.summaryGenerations.get(sessionId) ?? 0) + 1)
    this.coldSummaryCache.delete(sessionId)
    for (const key of [...this.coldSummaryFlights.keys()]) {
      if (key.startsWith(`${sessionId}\u0000`)) this.coldSummaryFlights.delete(key)
    }
    if (this.collectFlights.size > 0) this.collectFlights.clear()
  }

  /** Read persistence revisions once per collection for cache validation. */
  async coldSessionRevisions() {
    const persistence = safeGet(this.ctx, 'sessionPersistence')
    if (persistence === undefined || typeof persistence.list !== 'function') return undefined
    try {
      const snapshots = await persistence.list()
      if (!Array.isArray(snapshots)) return undefined
      const identity = persistence.identity
      if (identity !== this.coldCachePersistenceIdentity) {
        this.coldSummaryCache.clear()
        this.coldSummaryFlights.clear()
        this.coldCachePersistenceIdentity = identity
      }
      const revisions = new Map()
      for (const snapshot of snapshots) {
        if (!isRecord(snapshot) || !isRecord(snapshot.header)) continue
        const id = snapshot.header.id
        if (typeof id !== 'string' || id === '') continue
        revisions.set(id, {
          revision: snapshot.revision,
          sizeBytes: typeof snapshot.sizeBytes === 'number' ? snapshot.sizeBytes : undefined,
        })
      }
      return { identity, revisions }
    } catch {
      return undefined
    }
  }

  /** Run one heavy cold-log read through the smaller memory-limited pool. */
  async withColdReadBudget(sizeBytes, run) {
    if (!(typeof sizeBytes === 'number' && sizeBytes >= COLD_HEAVY_SESSION_BYTES)) return run()
    if (this.heavyColdReads < COLD_HEAVY_SESSION_CONCURRENCY) {
      this.heavyColdReads += 1
    } else {
      await new Promise(resolve => this.heavyColdReadWaiters.push(resolve))
    }
    try {
      return await run()
    } finally {
      const next = this.heavyColdReadWaiters.shift()
      if (next !== undefined) next()
      else this.heavyColdReads -= 1
    }
  }

  /** Summarize one cold session with revision-checked caching and single-flight. */
  async coldSessionSummaryFor(sessionId, archivedSet, getRevisionInfo) {
    if (getSession(this.ctx, sessionId) !== undefined) {
      return this.sessionSummaryFor(sessionId, archivedSet)
    }
    const revisionInfo = await getRevisionInfo()
    const identity = revisionInfo?.identity
    const revisionEntry = revisionInfo?.revisions.get(sessionId)
    const revision = revisionEntry?.revision
    const sizeBytes = revisionEntry?.sizeBytes
    const generation = this.summaryGenerations.get(sessionId) ?? 0
    const cached = this.coldSummaryCache.get(sessionId)
    if (cached !== undefined
      && cached.generation === generation
      && cached.identity === identity
      && cached.revision === revision) {
      return withArchivedSummary(cached.summary, sessionId, archivedSet)
    }
    const revisionKey = typeof revision === 'symbol' ? revision.description ?? '' : String(revision ?? '')
    const flightKey = `${sessionId}\u0000${generation}\u0000${revisionKey}`
    let flight = this.coldSummaryFlights.get(flightKey)
    if (flight === undefined) {
      const promise = (async () => {
        const summary = await this.withColdReadBudget(
          sizeBytes,
          () => this.sessionSummaryFor(sessionId, undefined),
        )
        if ((this.summaryGenerations.get(sessionId) ?? 0) === generation
          && (this.coldCachePersistenceIdentity === identity || identity === undefined)) {
          const current = this.coldSummaryCache.get(sessionId)
          const replaceable = current === undefined
            || current.generation !== generation
            || current.identity !== identity
            || current.revision === revision
          if (replaceable && summary.live !== true) {
            this.coldSummaryCache.set(sessionId, { identity, revision, generation, summary })
          }
        }
        return summary
      })()
      flight = { sessionId, promise }
      this.coldSummaryFlights.set(flightKey, flight)
      void promise.finally(() => {
        if (this.coldSummaryFlights.get(flightKey) === flight) this.coldSummaryFlights.delete(flightKey)
      }).catch(() => {})
    }
    const summary = await flight.promise
    return withArchivedSummary(summary, sessionId, archivedSet)
  }

  /** Collect SessionSummaries for requested ids or the whole logical corpus. */
  async collectSessionSummaries(options = {}) {
    const {
      sessionIds,
      includeSubagents = false,
      cwd,
      skipMissing = false,
      sort = true,
    } = options
    const key = JSON.stringify([
      sessionIds === undefined ? null : sessionIds,
      includeSubagents === true,
      cwd === undefined ? null : cwd,
      skipMissing === true,
      sort !== false,
    ])
    const existing = this.collectFlights.get(key)
    if (existing !== undefined) return existing
    const flight = this.collectSessionSummariesPass({
      sessionIds,
      includeSubagents,
      cwd,
      skipMissing,
      sort,
    })
    this.collectFlights.set(key, flight)
    try {
      return await flight
    } finally {
      if (this.collectFlights.get(key) === flight) this.collectFlights.delete(key)
    }
  }

  /** Run one uncached collection pass over requested ids or the corpus. */
  async collectSessionSummariesPass({
    sessionIds,
    includeSubagents = false,
    cwd,
    skipMissing = false,
    sort = true,
  } = {}) {
    const archivedSet = archivedSessionSet(this.ctx)
    const summaries = []
    let revisionsPromise
    const getRevisionInfo = () => {
      revisionsPromise ??= this.coldSessionRevisions()
      return revisionsPromise
    }
    if (sessionIds !== undefined) {
      const results = await mapBounded(sessionIds, COLD_SESSION_CONCURRENCY, async sessionId => {
        try {
          return {
            ok: true,
            summary: await this.coldSessionSummaryFor(sessionId, archivedSet, getRevisionInfo),
          }
        } catch (error) {
          return { ok: false, error }
        }
      })
      for (const result of results) {
        if (!result.ok) {
          if (skipMissing && result.error instanceof RpcError && result.error.rpcCode === ERRORS.NOT_FOUND) continue
          throw result.error
        }
        const summary = result.summary
        if (cwd !== undefined && summary.cwd !== cwd) continue
        if (!includeSubagents && summary.origin === 'subagent') continue
        summaries.push(summary)
      }
      return sort
        ? summaries.sort((left, right) => right.updatedAt - left.updatedAt || right.createdAt - left.createdAt)
        : summaries
    }
    const records = await this.listDiscoveredSessions()
    if (records === undefined) throw featureUnavailable('sessions', ['sessions', 'sessionQuery'])
    const candidates = []
    for (const record of records) {
      const sessionId = typeof record.header?.id === 'string' ? record.header.id : undefined
      if (sessionId === undefined) continue
      if (!includeSubagents && record.header?.origin === 'subagent') continue
      if (cwd !== undefined && record.header?.cwd !== cwd) continue
      candidates.push({ record, sessionId })
    }
    const results = await mapBounded(candidates, COLD_SESSION_CONCURRENCY, async ({ record, sessionId }) => {
      if (record.session !== undefined) {
        const liveSummary = this.liveSummarySync(sessionId, {
          session: record.session,
          live: record.live,
        })
        if (liveSummary !== undefined) return { summary: liveSummary }
      }
      try {
        return {
          summary: await this.coldSessionSummaryFor(sessionId, archivedSet, getRevisionInfo),
        }
      } catch (error) {
        if (skipMissing && error instanceof RpcError && error.rpcCode === ERRORS.NOT_FOUND) {
          return { skip: true }
        }
        // A corrupt/unreadable row still surfaces its immutable header facts.
        const events = []
        const titleSnapshot = undefined
        const agent = getAgent(this.ctx, sessionId)
        return {
          summary: buildSessionSummary({
            ctx: this.ctx,
            sessionId,
            header: record.header,
            events,
            live: record.live === true,
            agent,
            running: agent?.status === 'running',
            titleSnapshot,
            archivedSet,
          }),
        }
      }
    })
    for (const result of results) {
      if (result.skip !== true) summaries.push(result.summary)
    }
    return sort
      ? summaries.sort((left, right) => right.updatedAt - left.updatedAt || right.createdAt - left.createdAt)
      : summaries
  }

  /** Normalize a DSH subagent catalog mode. */
  normalizeSubagentMode(mode) {
    return mode === 'one-shot' || mode === 'continuable' || mode === 'external' || mode === 'unknown'
      ? mode
      : 'unknown'
  }

  /** Create or merge one tracked subagent record. */
  ensureSubagentRecord(childId, patch = {}) {
    if (typeof childId !== 'string' || childId === '') return undefined
    const existing = this.subagents.get(childId)
    const record = {
      sessionId: childId,
      childSessionId: childId,
      ...(existing ?? {}),
      ...Object.fromEntries(Object.entries(patch).filter(([, value]) => value !== undefined)),
    }
    if (record.parentSessionId !== undefined) {
      record.rootSessionId = record.rootSessionId
        ?? resolveRootSessionId(this.ctx, record.parentSessionId)
    }
    record.description = record.label
      ?? record.title
      ?? record.name
      ?? record.description
      ?? `${record.provider ?? 'subagent'} task`
    record.capabilities = subagentCapabilities(this.ctx, record)
    this.subagents.set(childId, record)
    return record
  }

  /** Refresh derived fields (title/cwd/descriptor/projections) of a subagent record. */
  refreshSubagentRecord(record) {
    if (record === undefined) return undefined
    const sessionId = record.sessionId
    const childAgent = getAgent(this.ctx, sessionId)
    const childSession = childAgent?.session ?? getSession(this.ctx, sessionId)
    const header = sessionHeaderOf(childSession)
    if (typeof header?.cwd === 'string' && record.cwd === undefined) record.cwd = header.cwd
    const parentId = parentSessionIdOf(header)
    if (record.parentSessionId === undefined && parentId !== undefined) {
      record.parentSessionId = parentId
      record.rootSessionId = resolveRootSessionId(this.ctx, parentId)
    }
    const events = sessionEvents(childSession)
    const projections = projectionValuesOf(this.ctx, childSession)
    if (projections !== undefined) {
      const identity = projections.subagent
      if (isRecord(identity)) {
        if (typeof identity.mode === 'string') record.mode = this.normalizeSubagentMode(identity.mode)
        if (typeof identity.label === 'string' && identity.label !== '') record.label = identity.label
      }
      if (isRecord(projections.subagentTiming)) record.timing = projections.subagentTiming
      if (typeof projections.title === 'string' && projections.title !== '') record.title = projections.title
    }
    if (record.mode === undefined || record.label === undefined || record.provider === undefined) {
      for (const event of events) {
        if (event?.type !== 'subagent/descriptor' || !isRecord(event.data)) continue
        if (typeof event.data.mode === 'string') record.mode = this.normalizeSubagentMode(event.data.mode)
        if (typeof event.data.label === 'string' && event.data.label !== '') record.label = event.data.label
        if (typeof event.data.provider === 'string' && event.data.provider !== '') record.provider = event.data.provider
        break
      }
    }
    const titleSnapshot = titleSnapshotFor(this.ctx, childSession, events, projections)
    if (titleSnapshot !== undefined) record.title = titleSnapshot.title
    if (childAgent !== undefined) {
      if (childAgent.status === 'running') record.state = 'working'
      else if (childAgent.status === 'idle' && record.state === 'unknown') record.state = 'idle'
    } else if (isRecord(record.timing) && isRecord(record.timing.active) && record.state === 'unknown') {
      record.state = 'working'
    }
    record.description = record.label
      ?? (typeof record.title === 'string' && record.title !== '' ? record.title : undefined)
      ?? record.name
      ?? record.description
      ?? `${record.provider ?? 'subagent'} task`
    record.capabilities = subagentCapabilities(this.ctx, record)
    return record
  }

  /** Publish one normalized subagents/update patch to parent/root/child subscribers. */
  publishSubagent(kind, record, extra = {}) {
    if (record === undefined) return
    if (record.rootSessionId === undefined && record.parentSessionId !== undefined) {
      record.rootSessionId = resolveRootSessionId(this.ctx, record.parentSessionId)
    }
    if (record.description === undefined) {
      record.description = record.label
        ?? (typeof record.title === 'string' && record.title !== '' ? record.title : undefined)
        ?? record.name
        ?? `${record.provider ?? 'subagent'} task`
    }
    record.capabilities = subagentCapabilities(this.ctx, record)
    this.subagents.set(record.sessionId, record)
    const params = {
      kind,
      sessionId: record.sessionId,
      childSessionId: record.sessionId,
      ...(record.parentSessionId === undefined ? {} : { parentSessionId: record.parentSessionId }),
      ...(record.rootSessionId === undefined ? {} : { rootSessionId: record.rootSessionId }),
      ...(record.title === undefined ? {} : { title: record.title }),
      ...(record.label === undefined ? {} : { label: record.label }),
      ...(record.name === undefined ? {} : { name: record.name }),
      ...(record.path === undefined ? {} : { path: record.path }),
      ...(record.description === undefined ? {} : { description: record.description }),
      state: record.state ?? 'unknown',
      ...(record.cwd === undefined ? {} : { cwd: record.cwd }),
      capabilities: record.capabilities,
      updatedAt: typeof record.updatedAt === 'number' ? record.updatedAt : Date.now(),
      ...(typeof record.seq === 'number' ? { seq: record.seq } : {}),
      ...(record.mode === undefined ? {} : { mode: record.mode }),
      ...(record.runId === undefined ? {} : { runId: record.runId }),
      ...(record.provider === undefined ? {} : { provider: record.provider }),
      ...(typeof record.local === 'boolean' ? { local: record.local } : {}),
      ...(record.timing === undefined ? {} : { timing: record.timing }),
      ...(record.stopReason === undefined ? {} : { stopReason: record.stopReason }),
      ...(record.lastAssistantMessage === undefined ? {} : { lastAssistantMessage: record.lastAssistantMessage }),
      ...extra,
    }
    this.broadcastAny(
      'subagents',
      [record.sessionId, record.parentSessionId, record.rootSessionId],
      'subagents/update',
      params,
    )
    return params
  }

  /** Handle Cordis `subagent/start`. */
  handleSubagentStart(info) {
    try {
      if (!isRecord(info)) return
      const childId = typeof info.id === 'string' ? info.id : undefined
      if (childId === undefined || childId === '') return
      const existing = this.subagents.get(childId)
      const freshRun = existing === undefined
        || (typeof info.runId === 'string' && existing.runId !== info.runId)
      const patch = {
        ...(freshRun ? { runId: info.runId, stopReason: undefined, lastAssistantMessage: undefined } : {}),
        ...(typeof info.runId === 'string' ? { runId: info.runId } : {}),
        ...(typeof info.provider === 'string' ? { provider: info.provider } : {}),
        ...(typeof info.local === 'boolean' ? { local: info.local } : {}),
        ...(typeof info.parentSessionId === 'string' ? { parentSessionId: info.parentSessionId } : {}),
        state: 'working',
        updatedAt: Date.now(),
      }
      const record = this.ensureSubagentRecord(childId, patch)
      if (freshRun) {
        delete record.stopReason
        delete record.lastAssistantMessage
      }
      record.rootSessionId = resolveRootSessionId(this.ctx, record.parentSessionId)
      this.refreshSubagentRecord(record)
      record.state = 'working'
      this.publishSubagent('started', record, {
        source: 'subagent/start',
      })
    } catch {
      // Observer failures never disturb subagent lifecycle.
    }
  }

  /** Handle Cordis `subagent/end`. */
  handleSubagentEnd(info) {
    try {
      if (!isRecord(info)) return
      const childId = typeof info.id === 'string' ? info.id : undefined
      if (childId === undefined || childId === '') return
      const existing = this.subagents.get(childId)
      if (existing?.runId !== undefined && typeof info.runId === 'string' && existing.runId !== info.runId) {
        // Stale settlement from an earlier residency epoch.
        return
      }
      const stopReason = typeof info.stopReason === 'string' ? info.stopReason : 'unknown'
      const state = stopReason === 'error' ? 'needs_action' : 'idle'
      const record = this.ensureSubagentRecord(childId, {
        ...(typeof info.runId === 'string' ? { runId: info.runId } : {}),
        ...(typeof info.provider === 'string' ? { provider: info.provider } : {}),
        ...(typeof info.local === 'boolean' ? { local: info.local } : {}),
        ...(typeof info.parentSessionId === 'string' ? { parentSessionId: info.parentSessionId } : {}),
        stopReason,
        lastAssistantMessage: Array.isArray(info.lastAssistantMessage)
          ? info.lastAssistantMessage
          : undefined,
        state,
        updatedAt: Date.now(),
      })
      record.rootSessionId = resolveRootSessionId(this.ctx, record.parentSessionId)
      this.refreshSubagentRecord(record)
      record.state = state
      this.publishSubagent('ended', record, {
        source: 'subagent/end',
        stopReason,
      })
    } catch {
      // Observer failures never disturb subagent lifecycle.
    }
  }

  /** Handle durable `subagent/catalog` on a parent session. */
  handleSubagentCatalog(session, parentSessionId, event) {
    try {
      if (!isRecord(event.data)) return
      const data = event.data
      const childId = typeof data.childId === 'string'
        ? data.childId
        : typeof data.id === 'string' ? data.id : undefined
      if (childId === undefined || childId === '') return
      const existing = this.subagents.get(childId)
      let state = existing?.state
      if (state === undefined) {
        const childAgent = getAgent(this.ctx, childId)
        state = childAgent?.status === 'running'
          ? 'working'
          : childAgent?.status === 'idle' ? 'idle' : 'unknown'
      }
      const record = this.ensureSubagentRecord(childId, {
        parentSessionId,
        rootSessionId: resolveRootSessionId(this.ctx, parentSessionId),
        ...(data.mode === undefined ? {} : { mode: this.normalizeSubagentMode(data.mode) }),
        ...(typeof data.label === 'string' ? { label: data.label } : {}),
        ...(typeof data.name === 'string' && data.name !== '' ? { name: data.name } : {}),
        ...(typeof data.createdAt === 'number' ? { createdAt: data.createdAt } : {}),
        ...(typeof data.childCreatedAt === 'number' ? { createdAt: data.childCreatedAt } : {}),
        state: state ?? 'unknown',
        updatedAt: typeof event.time === 'number' ? event.time : Date.now(),
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
      })
      this.refreshSubagentRecord(record)
      this.publishSubagent('catalog', record, {
        source: 'subagent/catalog',
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        ...(typeof event.time === 'number' ? { time: event.time } : {}),
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Handle durable `subagent/descriptor` on a child session. */
  handleSubagentDescriptor(session, childSessionId, event) {
    try {
      if (!isRecord(event.data)) return
      const data = event.data
      const existing = this.subagents.get(childSessionId)
      const header = sessionHeaderOf(session)
      const parentId = parentSessionIdOf(session) ?? existing?.parentSessionId
      let state = existing?.state
      if (state === undefined) {
        const childAgent = getAgent(this.ctx, childSessionId)
        state = childAgent?.status === 'running'
          ? 'working'
          : childAgent?.status === 'idle' ? 'idle' : 'unknown'
      }
      const record = this.ensureSubagentRecord(childSessionId, {
        ...(parentId === undefined ? {} : { parentSessionId: parentId }),
        rootSessionId: parentId === undefined
          ? resolveRootSessionId(this.ctx, childSessionId)
          : resolveRootSessionId(this.ctx, parentId),
        ...(data.mode === undefined ? {} : { mode: this.normalizeSubagentMode(data.mode) }),
        ...(typeof data.label === 'string' && data.label !== '' ? { label: data.label } : {}),
        ...(typeof data.provider === 'string' && data.provider !== '' ? { provider: data.provider } : {}),
        ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
        state: state ?? 'unknown',
        updatedAt: typeof event.time === 'number' ? event.time : Date.now(),
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
      })
      this.publishSubagent('catalog', record, {
        source: 'subagent/descriptor',
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        ...(typeof event.time === 'number' ? { time: event.time } : {}),
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Keep child-session projection/status state current from ordinary events. */
  noteSubagentSessionEvent(session, sessionId, event) {
    try {
      const header = sessionHeaderOf(session)
      const existing = this.subagents.get(sessionId)
      if (existing === undefined && header?.origin !== 'subagent') return
      const patch = {
        ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
        ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        ...(typeof event.time === 'number' ? { updatedAt: event.time } : {}),
      }
      const record = this.ensureSubagentRecord(sessionId, patch)
      this.refreshSubagentRecord(record)
    } catch {
      // Projection refresh is best effort.
    }
  }

  /** Handle Cordis `agent/created`. */
  handleAgentCreated(payload) {
    try {
      const agent = payload?.agent ?? payload
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      this.invalidateSessionSummaryCache(sessionId)
      const session = agent?.session
      const header = sessionHeaderOf(session)
      const isSubagent = this.subagents.has(sessionId) || header?.origin === 'subagent'
      if (isSubagent) {
        const record = this.ensureSubagentRecord(sessionId, {
          ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
          ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
          state: agent?.status === 'running'
            ? 'working'
            : agent?.status === 'idle' ? 'idle' : this.subagents.get(sessionId)?.state ?? 'unknown',
          updatedAt: Date.now(),
        })
        this.refreshSubagentRecord(record)
        this.publishSubagent('status', record, {
          source: 'agent/created',
          status: agent?.status,
        })
      }
      const summary = this.liveSummarySync(sessionId, { agent, session, live: true })
      if (summary !== undefined) {
        this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
          kind: 'status',
          sessionId,
          running: summary.running,
          liveAgent: true,
          session: summary,
        })
      }
    } catch {
      // Observer failures never disturb agent creation.
    }
  }

  /** Handle Cordis `agent/disposed`. */
  handleAgentDisposed(payload) {
    try {
      const agent = payload?.agent ?? payload
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      this.invalidateSessionSummaryCache(sessionId)
      const session = agent?.session
      const header = sessionHeaderOf(session)
      const isSubagent = this.subagents.has(sessionId) || header?.origin === 'subagent'
      if (isSubagent) {
        const existing = this.subagents.get(sessionId)
        if (existing !== undefined) {
          if (existing.state === 'working' && existing.stopReason === undefined) existing.state = 'unknown'
          existing.updatedAt = Date.now()
          this.publishSubagent('status', existing, {
            source: 'agent/disposed',
            status: 'disposed',
          })
        }
      }
      const summary = this.liveSummarySync(sessionId, { agent: undefined, session, live: false, running: false })
      if (summary !== undefined) {
        this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
          kind: 'status',
          sessionId,
          running: false,
          liveAgent: false,
          session: summary,
        })
      }
    } catch {
      // Observer failures never disturb agent disposal.
    }
  }

  /** Handle Cordis `agent/status`. */
  handleAgentStatus(payload) {
    try {
      const agent = payload?.agent
      const status = typeof payload?.status === 'string' ? payload.status : agent?.status
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      this.invalidateSessionSummaryCache(sessionId)
      const session = agent?.session
      const header = sessionHeaderOf(session)
      const isSubagent = this.subagents.has(sessionId) || header?.origin === 'subagent'
      if (isSubagent) {
        const record = this.ensureSubagentRecord(sessionId, {
          ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
          ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
          state: status === 'running' ? 'working' : status === 'idle' ? 'idle' : undefined,
          updatedAt: Date.now(),
        })
        if (record !== undefined) {
          this.refreshSubagentRecord(record)
          if (status === 'running') record.state = 'working'
          else if (status === 'idle' && record.state !== 'needs_action') record.state = 'idle'
          this.publishSubagent('status', record, {
            source: 'agent/status',
            status,
          })
        }
      }
      const summary = this.liveSummarySync(sessionId, {
        agent,
        session,
        live: true,
        running: status === 'running',
      })
      if (summary !== undefined) {
        this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
          kind: 'status',
          sessionId,
          running: summary.running,
          liveAgent: true,
          session: summary,
        })
      }
    } catch {
      // Observer failures never disturb status forwarding.
    }
  }

  /** Handle Cordis `agent/error`. */
  handleAgentError(payload) {
    try {
      const agent = payload?.agent
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      const error = payload?.error
      const message = error instanceof Error
        ? error.message
        : typeof error === 'string'
          ? error
          : isRecord(error) && typeof error.message === 'string'
            ? error.message
            : 'Agent error'
      const session = agent?.session
      const header = sessionHeaderOf(session)
      const isSubagent = this.subagents.has(sessionId) || header?.origin === 'subagent'
      if (isSubagent) {
        const record = this.ensureSubagentRecord(sessionId, {
          ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
          ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
          state: 'needs_action',
          updatedAt: Date.now(),
        })
        if (record !== undefined) {
          this.refreshSubagentRecord(record)
          record.state = 'needs_action'
          this.publishSubagent('status', record, {
            source: 'agent/error',
            status: 'error',
            error: message,
          })
        }
      }
      const summary = this.liveSummarySync(sessionId, { agent, session, live: true })
      this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
        kind: 'error',
        sessionId,
        message,
        ...(summary === undefined ? {} : { session: summary }),
      })
    } catch {
      // Observer failures never disturb error forwarding.
    }
  }

  /** Handle Cordis `session/created`, `session/disposed`, and `session/flush`. */
  handleSessionLifecycle(kind, session) {
    try {
      const sessionId = sessionIdOf(session)
      if (sessionId === undefined) return
      this.invalidateSessionSummaryCache(sessionId)
      if (kind === 'disposed') {
        this.titleSeqs.delete(sessionId)
        this.goalStates.delete(sessionId)
        this.planStates.delete(sessionId)
        this.queueMeta.delete(sessionId)
        this.queueFingerprints.delete(sessionId)
        this.queueRequests.delete(sessionId)
        this.queueAdmissionChains.delete(sessionId)
        const compaction = this.compactions.get(sessionId)
        if (compaction !== undefined) compaction.active = undefined
        const existing = this.subagents.get(sessionId)
        if (existing !== undefined) {
          if (existing.state === 'working' && existing.stopReason === undefined) existing.state = 'unknown'
          existing.updatedAt = Date.now()
          // Refresh without a synthetic subagents/update; agent/disposed and end own status edges.
          this.refreshSubagentRecord(existing)
        }
        if (!this.cutChildren.has(sessionId)) {
          this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
            kind: 'disposed',
            sessionId,
          })
        }
        return
      }
      if (kind === 'created') {
        const header = sessionHeaderOf(session)
        if (this.subagents.has(sessionId) || header?.origin === 'subagent') {
          const record = this.ensureSubagentRecord(sessionId, {
            ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
            ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
            ...(typeof session.seq === 'number' ? { seq: Math.max(0, session.seq - 1) } : {}),
            updatedAt: Date.now(),
          })
          this.refreshSubagentRecord(record)
        }
        const summary = this.liveSummarySync(sessionId, { session, live: true })
        if (summary !== undefined) {
          this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
            kind: 'created',
            sessionId,
            session: summary,
          })
        }
        return
      }
      // session/flush: report the durable checkpoint cursor without blocking it.
      const summary = this.liveSummarySync(sessionId, { session, live: true })
      this.broadcastAny('session-meta', this.sessionMetaTargets(sessionId, session), 'sessions/updated', {
        kind: 'flushed',
        sessionId,
        ...(summary?.seq === undefined ? {} : { seq: summary.seq }),
        ...(summary === undefined ? {} : { session: summary }),
      })
    } catch {
      // Observer failures never disturb session lifecycle.
    }
  }

  /** Handle durable `session/title` and push sessions/updated metadata. */
  handleSessionTitleEvent(session, sessionId, event) {
    try {
      if (!isRecord(event.data) || typeof event.data.title !== 'string') return
      const titleSnapshot = {
        title: event.data.title,
        messageSeqs: Array.isArray(event.data.messageSeqs) ? [...event.data.messageSeqs] : [],
        source: isRecord(event.data.source) ? { ...event.data.source } : { kind: 'fallback' },
        eventSeq: typeof event.seq === 'number' ? event.seq : 0,
        updatedAt: typeof event.time === 'number' ? event.time : Date.now(),
      }
      this.publishSessionTitle(sessionId, session, titleSnapshot)
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Broadcast one deduplicated title update and update child subagent metadata. */
  publishSessionTitle(sessionId, session, titleSnapshot) {
    if (titleSnapshot === undefined || typeof titleSnapshot.title !== 'string') return
    const eventSeq = typeof titleSnapshot.eventSeq === 'number' ? titleSnapshot.eventSeq : undefined
    const previousSeq = this.titleSeqs.get(sessionId)
    if (eventSeq !== undefined && previousSeq !== undefined && eventSeq <= previousSeq) return
    if (eventSeq !== undefined) this.titleSeqs.set(sessionId, eventSeq)
    const header = sessionHeaderOf(session)
    if (this.subagents.has(sessionId) || header?.origin === 'subagent') {
      const record = this.ensureSubagentRecord(sessionId, {
        ...(parentSessionIdOf(session) === undefined ? {} : { parentSessionId: parentSessionIdOf(session) }),
        ...(typeof header?.cwd === 'string' ? { cwd: header.cwd } : {}),
        title: titleSnapshot.title,
        updatedAt: titleSnapshot.updatedAt,
      })
      this.publishSubagent('status', record, {
        source: 'session/title',
        title: titleSnapshot.title,
      })
    }
    const summary = this.liveSummarySync(sessionId, {
      ...(session === undefined ? {} : { session }),
      live: true,
      titleSnapshot,
    })
    const parentId = parentSessionIdOf(session)
    const rootId = parentId === undefined ? undefined : resolveRootSessionId(this.ctx, parentId)
    this.broadcastAny('session-meta', [sessionId, parentId, rootId], 'sessions/updated', {
      kind: 'title',
      sessionId,
      title: titleSnapshot.title,
      seq: titleSnapshot.eventSeq,
      source: titleSnapshot.source,
      updatedAt: titleSnapshot.updatedAt,
      ...(summary === undefined ? {} : { session: summary }),
    })
  }

  /** Observe durable compaction events and emit compaction/update notifications. */
  handleCompactionEvent(sessionId, event) {
    if (!isRecord(event.data)) return
    const data = event.data
    let state = this.compactions.get(sessionId)
    if (state === undefined) {
      state = { active: undefined, transactions: new Map(), lastPrune: undefined }
      this.compactions.set(sessionId, state)
    }
    const time = typeof event.time === 'number' ? event.time : Date.now()
    const seq = typeof event.seq === 'number' ? event.seq : undefined
    if (event.type === 'compaction/start') {
      const compactionId = typeof data.compactionId === 'string' ? data.compactionId : undefined
      if (compactionId === undefined) return
      const transaction = {
        compactionId,
        status: 'in_progress',
        turn: data.turn ?? null,
        ...(typeof data.sourceCommandId === 'string' ? { sourceCommandId: data.sourceCommandId } : {}),
        startedAt: time,
        ...(seq === undefined ? {} : { startSeq: seq }),
      }
      state.transactions.set(compactionId, transaction)
      state.active = { compactionId, turn: data.turn ?? null, startedAt: time, seq }
      this.broadcast('compaction', sessionId, 'compaction/update', {
        sessionId,
        type: 'start',
        compactionId,
        status: 'in_progress',
        turn: data.turn ?? null,
        ...(typeof data.sourceCommandId === 'string' ? { sourceCommandId: data.sourceCommandId } : {}),
        ...(seq === undefined ? {} : { seq }),
        time,
        updatedAt: time,
      })
      return
    }
    if (event.type === 'compaction/summary') {
      const compactionId = typeof data.compactionId === 'string' ? data.compactionId : undefined
      if (compactionId === undefined) return
      const existing = state.transactions.get(compactionId) ?? { compactionId, status: 'in_progress' }
      const transaction = {
        ...existing,
        summary: Array.isArray(data.summary) ? data.summary : [],
        ...(isRecord(data.shadowedRange) ? { shadowedRange: data.shadowedRange } : {}),
        ...(Array.isArray(data.shadowedSeqs) ? { shadowedSeqs: data.shadowedSeqs } : {}),
        ...(typeof data.shadowedTokenCount === 'number' ? { shadowedTokenCount: data.shadowedTokenCount } : {}),
        ...(typeof data.provider === 'string' ? { provider: data.provider } : {}),
        ...(typeof data.model === 'string' ? { model: data.model } : {}),
        ...(typeof data.maxTokens === 'number' ? { maxTokens: data.maxTokens } : {}),
        ...(isRecord(data.usage) ? { usage: data.usage } : {}),
        ...(seq === undefined ? {} : { summarySeq: seq }),
        summaryTime: time,
      }
      state.transactions.set(compactionId, transaction)
      this.broadcast('compaction', sessionId, 'compaction/update', {
        sessionId,
        type: 'summary',
        compactionId,
        status: 'in_progress',
        summary: transaction.summary,
        ...(transaction.shadowedRange === undefined ? {} : { shadowedRange: transaction.shadowedRange }),
        ...(transaction.shadowedSeqs === undefined ? {} : { shadowedSeqs: transaction.shadowedSeqs }),
        ...(transaction.shadowedTokenCount === undefined ? {} : { shadowedTokenCount: transaction.shadowedTokenCount }),
        ...(transaction.provider === undefined ? {} : { provider: transaction.provider }),
        ...(transaction.model === undefined ? {} : { model: transaction.model }),
        ...(transaction.maxTokens === undefined ? {} : { maxTokens: transaction.maxTokens }),
        ...(transaction.usage === undefined ? {} : { usage: transaction.usage }),
        ...(seq === undefined ? {} : { seq }),
        time,
      })
      return
    }
    if (event.type === 'compaction/end') {
      const compactionId = typeof data.compactionId === 'string' ? data.compactionId : undefined
      if (compactionId === undefined) return
      const error = typeof data.error === 'string' ? data.error : undefined
      const status = compactionStatusForError(error)
      const existing = state.transactions.get(compactionId) ?? { compactionId }
      const transaction = {
        ...existing,
        status,
        ...(error === undefined ? {} : { error }),
        endedAt: time,
        ...(seq === undefined ? {} : { endSeq: seq }),
      }
      state.transactions.set(compactionId, transaction)
      if (state.active?.compactionId === compactionId) state.active = undefined
      this.broadcast('compaction', sessionId, 'compaction/update', {
        sessionId,
        type: 'end',
        compactionId,
        status,
        turn: data.turn ?? null,
        ...(error === undefined ? {} : { error }),
        ...(seq === undefined ? {} : { seq }),
        time,
        updatedAt: time,
      })
      return
    }
    if (event.type === 'compaction/prune') {
      const prune = {
        shadowedRange: isRecord(data.shadowedRange) ? data.shadowedRange : undefined,
        shadowedSeqs: Array.isArray(data.shadowedSeqs) ? data.shadowedSeqs : undefined,
        shadowedTokenCount: typeof data.shadowedTokenCount === 'number' ? data.shadowedTokenCount : undefined,
        seq,
        time,
      }
      state.lastPrune = prune
      this.broadcast('compaction', sessionId, 'compaction/update', {
        sessionId,
        type: 'prune',
        status: 'completed',
        ...(prune.shadowedRange === undefined ? {} : { shadowedRange: prune.shadowedRange }),
        ...(prune.shadowedSeqs === undefined ? {} : { shadowedSeqs: prune.shadowedSeqs }),
        ...(prune.shadowedTokenCount === undefined ? {} : { shadowedTokenCount: prune.shadowedTokenCount }),
        ...(seq === undefined ? {} : { seq }),
        time,
      })
    }
  }

  /** Wrap the compaction LLM stream to forward live summary chunks. */
  observeLlmStream(options, next) {
    const stream = next()
    try {
      const rawSessionId = options?.sessionId
      const sessionId = typeof rawSessionId === 'string'
        ? rawSessionId
        : rawSessionId === undefined || rawSessionId === null ? undefined : String(rawSessionId)
      if (options?.purpose !== 'compaction' || sessionId === undefined) return stream
      const active = this.compactions.get(sessionId)?.active
      if (active === undefined) return stream
      const compactionId = active.compactionId
      const sideband = this
      return (async function* () {
        let index = 0
        for await (const chunk of stream) {
          try {
            if (chunk?.type === 'text-delta' && typeof chunk.text === 'string' && chunk.text !== '') {
              sideband.broadcast('compaction', sessionId, 'compaction/summaryChunk', {
                sessionId,
                compactionId,
                index: index++,
                text: chunk.text,
                time: Date.now(),
              })
            }
          } catch {
            // Never disturb the model stream.
          }
          yield chunk
        }
      })()
    } catch {
      return stream
    }
  }

  /** Fold compaction transactions from durable session events. */
  foldCompactionFromEvents(sessionId, events, requestedId) {
    const transactions = new Map()
    let activeId
    for (const event of Array.isArray(events) ? events : []) {
      if (!isRecord(event) || !isRecord(event.data) || typeof event.type !== 'string') continue
      const data = event.data
      const compactionId = typeof data.compactionId === 'string' ? data.compactionId : undefined
      const time = typeof event.time === 'number' ? event.time : undefined
      const seq = typeof event.seq === 'number' ? event.seq : undefined
      if (event.type === 'compaction/start' && compactionId !== undefined) {
        transactions.set(compactionId, {
          compactionId,
          status: 'in_progress',
          turn: data.turn ?? null,
          ...(typeof data.sourceCommandId === 'string' ? { sourceCommandId: data.sourceCommandId } : {}),
          startedAt: time,
          ...(seq === undefined ? {} : { startSeq: seq }),
        })
        activeId = compactionId
      } else if (event.type === 'compaction/summary' && compactionId !== undefined) {
        const existing = transactions.get(compactionId) ?? { compactionId, status: 'in_progress' }
        transactions.set(compactionId, {
          ...existing,
          summary: Array.isArray(data.summary) ? data.summary : [],
          ...(isRecord(data.shadowedRange) ? { shadowedRange: data.shadowedRange } : {}),
          ...(Array.isArray(data.shadowedSeqs) ? { shadowedSeqs: data.shadowedSeqs } : {}),
          ...(typeof data.shadowedTokenCount === 'number' ? { shadowedTokenCount: data.shadowedTokenCount } : {}),
          ...(typeof data.provider === 'string' ? { provider: data.provider } : {}),
          ...(typeof data.model === 'string' ? { model: data.model } : {}),
          ...(typeof data.maxTokens === 'number' ? { maxTokens: data.maxTokens } : {}),
          ...(isRecord(data.usage) ? { usage: data.usage } : {}),
          ...(seq === undefined ? {} : { summarySeq: seq }),
          summaryTime: time,
        })
      } else if (event.type === 'compaction/end' && compactionId !== undefined) {
        const existing = transactions.get(compactionId) ?? { compactionId }
        const error = typeof data.error === 'string' ? data.error : undefined
        transactions.set(compactionId, {
          ...existing,
          status: compactionStatusForError(error),
          ...(error === undefined ? {} : { error }),
          endedAt: time,
          ...(seq === undefined ? {} : { endSeq: seq }),
        })
        if (activeId === compactionId) activeId = undefined
      }
    }
    let selected
    if (requestedId !== undefined) {
      selected = transactions.get(requestedId)
    } else {
      selected = [...transactions.values()].sort((left, right) => (
        (right.startSeq ?? right.summarySeq ?? right.endSeq ?? -1)
        - (left.startSeq ?? left.summarySeq ?? left.endSeq ?? -1)
      ))[0]
    }
    if (selected === undefined) {
      return { sessionId, active: false, compactionId: null }
    }
    const active = activeId !== undefined
      && activeId === selected.compactionId
      && selected.status === 'in_progress'
    const seq = selected.summarySeq ?? selected.endSeq ?? selected.startSeq
    return {
      sessionId,
      active,
      compactionId: selected.compactionId,
      status: active ? 'in_progress' : selected.status,
      summary: selected.summary ?? [],
      ...(selected.shadowedRange === undefined ? {} : { shadowedRange: selected.shadowedRange }),
      ...(selected.shadowedSeqs === undefined ? {} : { shadowedSeqs: selected.shadowedSeqs }),
      ...(selected.shadowedTokenCount === undefined ? {} : { shadowedTokenCount: selected.shadowedTokenCount }),
      ...(selected.provider === undefined ? {} : { provider: selected.provider }),
      ...(selected.model === undefined ? {} : { model: selected.model }),
      ...(selected.maxTokens === undefined ? {} : { maxTokens: selected.maxTokens }),
      ...(selected.usage === undefined ? {} : { usage: selected.usage }),
      ...(seq === undefined ? {} : { seq }),
      ...(selected.startedAt === undefined ? {} : { startedAt: selected.startedAt }),
      ...(selected.endedAt === undefined ? {} : { endedAt: selected.endedAt }),
      ...(selected.error === undefined ? {} : { lastError: selected.error }),
      ...(selected.turn === undefined ? {} : { turn: selected.turn }),
      ...(selected.sourceCommandId === undefined ? {} : { sourceCommandId: selected.sourceCommandId }),
    }
  }

  /** Handle compaction.summary / compaction/summary. */
  async handleCompactionSummary(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'compaction.summary params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const requestedId = optionalString(params, 'compactionId')
    const snapshot = await this.readSessionSnapshot(sessionId, 'compaction')
    return this.foldCompactionFromEvents(sessionId, snapshot.events, requestedId)
  }

  /** Read a bounded transcript snapshot in log or surface view. */
  async readTranscript(sessionId, params, feature) {
    const view = params.view === undefined ? 'log' : params.view
    if (view !== 'log' && view !== 'surface') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'view must be "log" or "surface"', {
        code: 'INVALID_PARAMS',
        field: 'view',
      })
    }
    const afterSeq = optionalNonNegativeInteger(params, 'afterSeq')
    const beforeSeq = optionalNonNegativeInteger(params, 'beforeSeq')
    const throughSeq = optionalNonNegativeInteger(params, 'throughSeq')
    const maxMessages = optionalPositiveInteger(params, 'maxMessages')
    let header
    let events
    let inheritedEventCount = 0
    let sourceCursor
    let live = false
    if (view === 'surface') {
      const query = safeGet(this.ctx, 'sessionQuery')
      if (query === undefined || typeof query.readSurface !== 'function') {
        throw featureUnavailable(feature, ['sessionQuery'])
      }
      let surface
      try {
        surface = await query.readSurface(sessionId)
      } catch (error) {
        throw mapSessionQueryError(error, `Failed to read surface for session ${sessionId}`)
      }
      header = isRecord(surface?.session) ? surface.session : { id: sessionId }
      events = Array.isArray(surface?.events) ? surface.events : []
      inheritedEventCount = typeof surface?.inheritedEventCount === 'number' ? surface.inheritedEventCount : 0
      sourceCursor = typeof surface?.capturedThroughSeq === 'number' ? surface.capturedThroughSeq : lastEventSeq(events)
    } else {
      const snapshot = await this.readSessionSnapshot(sessionId, feature)
      header = snapshot.header
      events = snapshot.events
      inheritedEventCount = snapshot.inheritedEventCount ?? 0
      live = snapshot.live
      sourceCursor = lastEventSeq(events) ?? (typeof snapshot.cursor === 'number' ? snapshot.cursor : undefined)
    }
    let filtered = events.filter(event => {
      if (!isRecord(event)) return false
      const seq = event.seq
      if (typeof seq !== 'number') return false
      if (afterSeq !== undefined && seq <= afterSeq) return false
      if (beforeSeq !== undefined && seq >= beforeSeq) return false
      if (throughSeq !== undefined && seq > throughSeq) return false
      return true
    })
    filtered = [...filtered].sort((left, right) => left.seq - right.seq)
    let hasMore = false
    if (maxMessages !== undefined && filtered.length > maxMessages) {
      hasMore = true
      filtered = afterSeq !== undefined
        ? filtered.slice(0, maxMessages)
        : filtered.slice(-maxMessages)
    }
    const cursor = lastEventSeq(filtered)
      ?? (throughSeq !== undefined ? throughSeq : sourceCursor ?? -1)
    return {
      sessionId,
      header,
      cursor,
      inheritedEventCount,
      live,
      events: filtered,
      hasMore,
    }
  }

  /** Distinguish a persisted cold session from a completely unknown id. */
  async coldSessionExists(sessionId) {
    const persistence = safeGet(this.ctx, 'sessionPersistence')
    if (persistence !== undefined && typeof persistence.stat === 'function') {
      try {
        const snapshot = await persistence.stat(sessionId)
        if (snapshot !== undefined && snapshot !== null) return true
        return false
      } catch {
        // Fall through to list/query stores.
      }
    }
    if (persistence !== undefined && typeof persistence.list === 'function') {
      try {
        const snapshots = await persistence.list()
        if (Array.isArray(snapshots)
          && snapshots.some(snapshot => snapshot?.header?.id === sessionId)) {
          return true
        }
      } catch {
        // Fall through to query stores.
      }
    }
    const query = safeGet(this.ctx, 'sessionQuery')
    if (query !== undefined && typeof query.observeSession === 'function') {
      let observation
      try {
        observation = await query.observeSession(sessionId, { projectionMode: 'none' })
        return observation !== undefined && observation !== null
      } catch (error) {
        if (error?.code === 'SESSION_QUERY_SESSION_NOT_FOUND') return false
      } finally {
        try {
          observation?.[Symbol.dispose]?.()
        } catch {
          // Lease disposal is best effort.
        }
      }
    }
    if (query !== undefined && typeof query.readSession === 'function') {
      try {
        const snapshot = await query.readSession(sessionId)
        return snapshot !== undefined && snapshot !== null
      } catch (error) {
        if (error?.code === 'SESSION_QUERY_SESSION_NOT_FOUND') return false
      }
    }
    return false
  }

  /** Handle sessions.cut (fork from message, rewind to message, fork-session). */
  async handleSessionsCut(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions.cut params must be an object', {
        code: 'INVALID_PARAMS',
      })
    }
    const sessionId = requiredString(params, 'sessionId')
    const mode = params.mode
    if (typeof mode !== 'string' || !SESSION_CUT_MODES.has(mode)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'mode must be "fork", "rewind", or "fork-session"', {
        code: 'INVALID_PARAMS',
        field: 'mode',
      })
    }
    let messageId
    if (mode === 'fork-session') {
      if (params.messageId !== undefined) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'messageId is not allowed for fork-session', {
          code: 'INVALID_PARAMS',
          field: 'messageId',
        })
      }
    } else {
      messageId = requiredString(params, 'messageId')
    }

    const services = this.requireCutServices()
    const sourceAgent = getAgent(this.ctx, sessionId)
    const sourceSession = getSession(this.ctx, sessionId)
    if (sourceSession === undefined) {
      const cold = await this.coldSessionExists(sessionId)
      throw new RpcError(
        ERRORS.NOT_FOUND,
        cold ? `Session is not live: ${sessionId}` : `Session not found: ${sessionId}`,
        {
          code: cold ? 'SESSION_NOT_LIVE' : 'SESSION_NOT_FOUND',
          sessionId,
        },
      )
    }
    if (sourceAgent !== undefined && sourceAgent.status === 'running') {
      throw new RpcError(ERRORS.CONFLICT, `Session is busy: ${sessionId}`, {
        code: 'SESSION_BUSY',
        sessionId,
      })
    }
    const sourceSessionId = typeof sourceSession.id === 'string' && sourceSession.id !== ''
      ? sourceSession.id
      : sessionId
    const sourceEvents = sessionEvents(sourceSession)
    const activeCompaction = activeCompactionIdOf(sourceEvents)
    if (activeCompaction !== undefined) {
      throw new RpcError(ERRORS.CONFLICT, `Session compaction is in progress: ${sessionId}`, {
        code: 'SESSION_BUSY',
        sessionId,
        reason: 'compaction',
        compactionId: activeCompaction,
      })
    }

    let boundary
    let restoredPrompt
    if (mode === 'fork-session') {
      if (sourceEvents.length > 0) {
        const last = sourceEvents[sourceEvents.length - 1]
        if (!isRecord(last) || !isSafeNonNegativeInteger(last.seq)) {
          throw new RpcError(ERRORS.INTERNAL, 'Session log has an invalid tail event', {
            code: 'SESSION_CUT_FAILED',
          })
        }
        boundary = last.seq
      }
    } else {
      const selected = findCutMessageEvent(sourceEvents, messageId)
      if (selected === undefined) {
        throw new RpcError(ERRORS.NOT_FOUND, `Message not found in session: ${messageId}`, {
          code: 'MESSAGE_NOT_FOUND',
          sessionId,
          messageId,
        })
      }
      if (!isSafeNonNegativeInteger(selected.seq)) {
        throw new RpcError(ERRORS.INTERNAL, 'Selected message has an invalid seq', {
          code: 'SESSION_CUT_FAILED',
        })
      }
      if (mode === 'fork') {
        boundary = selected.seq
      } else {
        boundary = rewindBoundaryForEvent(sourceEvents, selected)
        if (boundary < 0) {
          throw new RpcError(ERRORS.CONFLICT, 'Cannot rewind to the first turn of a session', {
            code: 'REWIND_FIRST_TURN',
            sessionId,
            messageId,
          })
        }
        restoredPrompt = droppedTurnUserText(sourceEvents, boundary)
      }
    }

    const seed = boundary === undefined ? [] : eventsThroughSeq(sourceEvents, boundary)
    const closure = analyzeOpenTurnClosability(seed)
    if (!closure.closable) {
      throw new RpcError(ERRORS.CONFLICT, `Session has an open turn that cannot be closed: ${closure.reason}`, {
        code: 'OPEN_TURN',
        sessionId,
      })
    }

    let childId
    do {
      childId = randomUUID()
    } while (
      childId === sourceSessionId
      || childId === sessionId
      || getSession(this.ctx, childId) !== undefined
    )

    const sourceHeader = sessionHeaderOf(sourceSession)
    const sourceCwd = typeof sourceHeader?.cwd === 'string' && sourceHeader.cwd !== ''
      ? sourceHeader.cwd
      : undefined
    const sourceTitle = titleSnapshotFor(
      this.ctx,
      sourceSession,
      sourceEvents,
      projectionValuesOf(this.ctx, sourceSession),
    )?.title
    const title = deriveCutTitle(mode, sourceTitle, sourceSessionId)
    const route = sourceAgentRoute(sourceAgent, sourceEvents)
    const preset = sourceAgentPreset(sourceSession, sourceEvents)
    const meta = {
      ...(sourceCwd === undefined ? {} : { cwd: sourceCwd }),
      parentSession: sourceSessionId,
      isSeeded: true,
      ...(preset === undefined ? {} : { agentPreset: preset }),
    }

    let titleApplied = false
    const setup = async (_agentCtx, agent) => {
      if (route.provider !== undefined
        && route.model !== undefined
        && agent?.model !== undefined
        && typeof agent.model.select === 'function') {
        agent.model.select(route)
      }
      if (closure.open && closure.turn !== undefined) {
        appendForkClosers(agent.session, closure.turn)
      }
      if (mode === 'rewind'
        && agent?.inbox !== undefined
        && typeof agent.inbox.clear === 'function') {
        agent.inbox.clear()
      }
      if (await applyCutTitle(this.ctx, agent?.session, title)) titleApplied = true
    }

    const options = {
      sessionId: childId,
      seed,
      inheritedEventCount: seed.length,
      meta,
      agentOptions: route,
      setup,
    }

    this.cutChildren.add(childId)
    let handle
    let primaryError
    try {
      try {
        handle = await services.agents.create(options)
      } catch (error) {
        primaryError = error
      }
      if (primaryError === undefined) {
        try {
          const childSession = handle?.agent?.session
          if (childSession === undefined || childSession === null) {
            throw new Error('Session cut child has no live session')
          }
          const actualId = typeof childSession.id === 'string' ? childSession.id : ''
          if (actualId === '' || actualId === sourceSessionId || actualId !== childId) {
            throw new Error(`Session cut returned an invalid child session id: ${actualId}`)
          }
          await attachCutChildToWorkspace(this.ctx, sourceCwd, childId)
          await services.sessions.flush(childSession)
        } catch (error) {
          primaryError = error
        }
      }
    } finally {
      if (handle !== undefined) {
        try {
          if (typeof handle.dispose !== 'function') {
            throw new Error('Session cut child handle has no dispose()')
          }
          await handle.dispose()
        } catch (error) {
          if (primaryError === undefined) primaryError = error
        }
      }
      this.cutChildren.delete(childId)
    }
    if (primaryError !== undefined) {
      throw mapCutInternalError(primaryError, 'Session cut failed')
    }
    if (childId === sourceSessionId) {
      throw new RpcError(ERRORS.INTERNAL, 'Session cut returned the source session', {
        code: 'SESSION_CUT_SOURCE_CHILD',
      })
    }
    return {
      sessionId: childId,
      parentSessionId: sourceSessionId,
      ...(titleApplied ? { title } : {}),
      ...(sourceCwd === undefined ? {} : { cwd: sourceCwd }),
      ...(mode === 'rewind' && typeof restoredPrompt === 'string' && restoredPrompt !== ''
        ? { prompt: restoredPrompt }
        : {}),
    }
  }

  /** Handle sessions.list / session/list. */
  async handleSessionsList(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions.list params must be an object')
    }
    const options = params ?? {}
    if (options.cursor !== undefined && typeof options.cursor !== 'string') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'cursor must be a string', {
        code: 'INVALID_PARAMS',
        field: 'cursor',
      })
    }
    const cwd = optionalString(options, 'cwd')
    if (options.includeSubagents !== undefined && typeof options.includeSubagents !== 'boolean') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'includeSubagents must be a boolean', {
        code: 'INVALID_PARAMS',
        field: 'includeSubagents',
      })
    }
    const sessions = await this.collectSessionSummaries({
      includeSubagents: options.includeSubagents === true,
      cwd,
      sort: true,
      skipMissing: false,
    })
    return { sessions }
  }

  /** Parse an optional sessionIds/sessionId selection. */
  parseSessionSelection(params) {
    if (params.sessionIds !== undefined) {
      if (!Array.isArray(params.sessionIds)
        || params.sessionIds.some(id => typeof id !== 'string' || id === '')) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'sessionIds must be an array of non-empty strings', {
          code: 'INVALID_PARAMS',
          field: 'sessionIds',
        })
      }
      return [...new Set(params.sessionIds)]
    }
    if (params.sessionId !== undefined) {
      return [requiredString(params, 'sessionId')]
    }
    return undefined
  }

  /** Handle sessions.metadata / sessions/metadata. */
  async handleSessionsMetadata(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions.metadata params must be an object')
    }
    const options = params ?? {}
    const sessionIds = this.parseSessionSelection(options)
    const sessions = await this.collectSessionSummaries({
      sessionIds,
      includeSubagents: true,
      sort: sessionIds === undefined,
      skipMissing: false,
    })
    return { sessions }
  }

  /** Handle session/metadata for one detailed session. */
  async handleSessionMetadata(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'session/metadata params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const snapshot = await this.readSessionSnapshot(sessionId, 'sessions')
    const liveSession = getSession(this.ctx, sessionId)
    const agent = getAgent(this.ctx, sessionId)
    const projections = projectionValuesOf(this.ctx, liveSession)
    const titleSnapshot = titleSnapshotFor(this.ctx, liveSession, snapshot.events, projections)
    const archivedSet = archivedSessionSet(this.ctx)
    const summary = buildSessionSummary({
      ctx: this.ctx,
      sessionId,
      header: snapshot.header,
      events: snapshot.events,
      live: snapshot.live || liveSession !== undefined,
      agent,
      running: agent?.status === 'running',
      titleSnapshot,
      archivedSet,
      seq: lastEventSeq(snapshot.events),
    })
    let model
    for (let index = snapshot.events.length - 1; index >= 0; index -= 1) {
      const event = snapshot.events[index]
      if (event?.type !== 'request/header' || !isRecord(event.data?.header?.config)) continue
      const config = event.data.header.config
      if (typeof config.provider === 'string' && typeof config.model === 'string') {
        model = {
          provider: config.provider,
          model: config.model,
          ...(typeof config.reasoningEffort === 'string'
            ? { reasoningEffort: config.reasoningEffort }
            : {}),
        }
        break
      }
    }
    let permissions
    if (liveSession !== undefined) {
      try {
        const state = this.permissionState(liveSession, sessionId, { requirePermissionService: false })
        const selected = {
          ...(typeof state.current === 'string' ? { current: state.current } : {}),
          ...(typeof state.sandbox === 'string' ? { sandbox: state.sandbox } : {}),
          ...(typeof state.approval === 'string' ? { approval: state.approval } : {}),
        }
        if (Object.keys(selected).length > 0) permissions = selected
      } catch {
        // Optional permission enrichment.
      }
    }
    let queue
    const inbox = agent?.inbox
    if (inbox !== undefined && (Array.isArray(inbox.nextTurn) || Array.isArray(inbox.nextStep))) {
      queue = {
        nextTurn: Array.isArray(inbox.nextTurn) ? inbox.nextTurn : [],
        nextStep: Array.isArray(inbox.nextStep) ? inbox.nextStep : [],
      }
    }
    return {
      sessionId,
      header: snapshot.header,
      title: titleSnapshot ?? null,
      live: summary.live,
      liveAgent: agent !== undefined,
      agentAvailable: agent !== undefined,
      running: summary.running,
      blank: summary.blank,
      updatedAt: summary.updatedAt,
      ...(summary.cwd === undefined ? {} : { cwd: summary.cwd }),
      ...(summary.parentSessionId === undefined ? {} : { parentSessionId: summary.parentSessionId }),
      ...(summary.origin === undefined ? {} : { origin: summary.origin }),
      ...(summary.archived === undefined ? {} : { archived: summary.archived }),
      ...(summary.seq === undefined ? {} : { seq: summary.seq }),
      ...(model === undefined ? {} : { model }),
      ...(permissions === undefined ? {} : { permissions }),
      ...(queue === undefined ? {} : { queue }),
      summary,
    }
  }

  /** Handle sessions.rename / session/rename. */
  async handleSessionsRename(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions.rename params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    if (typeof params.title !== 'string' || params.title.trim() === '') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'session title must contain visible characters', {
        code: 'SESSION_TITLE_INVALID',
        field: 'title',
      })
    }
    const title = params.title
    const service = this.requireService('sessionTitle', ['rename'], 'sessions')
    const session = getSession(this.ctx, sessionId)
    if (session === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    let snapshot
    try {
      snapshot = await service.rename(session, title)
    } catch (error) {
      const code = typeof error?.code === 'string' ? error.code : undefined
      if (error?.name === 'SessionTitleInvalidError' || code === 'SESSION_TITLE_INVALID') {
        throw new RpcError(ERRORS.INVALID_PARAMS, error?.message ?? 'Session title is invalid', {
          code: 'SESSION_TITLE_INVALID',
        })
      }
      if (/not live/iu.test(typeof error?.message === 'string' ? error.message : '')) {
        throw new RpcError(ERRORS.NOT_FOUND, error.message, {
          code: 'SESSION_NOT_LIVE',
          sessionId,
        })
      }
      throw mapCodedError(error, ERRORS.INTERNAL, 'sessionTitle.rename failed')
    }
    const snapshotRecord = isRecord(snapshot)
      ? snapshot
      : titleSnapshotFor(this.ctx, session, sessionEvents(session))
        ?? { title, messageSeqs: [], source: { kind: 'user' }, eventSeq: 0, updatedAt: Date.now() }
    const summary = this.liveSummarySync(sessionId, {
      session,
      live: true,
      titleSnapshot: snapshotRecord,
    })
    this.publishSessionTitle(sessionId, session, snapshotRecord)
    return {
      sessionId,
      title: snapshotRecord.title,
      seq: typeof snapshotRecord.eventSeq === 'number'
        ? snapshotRecord.eventSeq
        : summary?.seq ?? 0,
      metadata: summary,
    }
  }

  /** Handle sessions.transcript / session/transcript. */
  async handleSessionsTranscript(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions.transcript params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    return this.readTranscript(sessionId, params, 'sessions')
  }

  /** Handle subagents.list / subagents/list. */
  async handleSubagentsList(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'subagents.list params must be an object')
    }
    const options = params ?? {}
    const parentSessionId = optionalString(options, 'parentSessionId') ?? optionalString(options, 'sessionId')
    if (parentSessionId === undefined) {
      throw new RpcError(
        ERRORS.INVALID_PARAMS,
        'parentSessionId or sessionId must be a non-empty string',
        { code: 'INVALID_PARAMS', field: 'parentSessionId' },
      )
    }
    if (options.recursive !== undefined && typeof options.recursive !== 'boolean') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'recursive must be a boolean', {
        code: 'INVALID_PARAMS',
        field: 'recursive',
      })
    }
    const service = this.requireService('subagents', ['listDescendants'], 'subagents')
    let raw
    try {
      raw = await service.listDescendants(parentSessionId)
    } catch (error) {
      throw mapSubagentError(error, undefined, 'subagents.list failed')
    }
    if (!Array.isArray(raw)) {
      throw new RpcError(ERRORS.INTERNAL, 'subagents.listDescendants returned a non-array result')
    }
    const archivedSet = archivedSessionSet(this.ctx)
    const entries = []
    for (const entry of raw) {
      if (!isRecord(entry)) continue
      const id = typeof entry.id === 'string'
        ? entry.id
        : typeof entry.childSessionId === 'string' ? entry.childSessionId : undefined
      if (id === undefined || id === '') continue
      const depth = typeof entry.depth === 'number' ? entry.depth : 1
      if (options.recursive === false && depth > 1) continue
      if (entry.kind === 'diagnostic') {
        entries.push({
          ...entry,
          id,
          sessionId: id,
          parentId: entry.parentId ?? parentSessionId,
          parentSessionId: entry.parentId ?? parentSessionId,
          depth,
          state: 'unknown',
        })
        continue
      }
      const parentId = typeof entry.parentId === 'string' ? entry.parentId : parentSessionId
      const existing = this.subagents.get(id)
      let summary
      try {
        summary = await this.sessionSummaryFor(id, archivedSet)
      } catch {
        summary = undefined
      }
      const childAgent = getAgent(this.ctx, id)
      let state = existing?.state
      if (state === undefined) {
        state = childAgent?.status === 'running'
          ? 'working'
          : childAgent?.status === 'idle' ? 'idle' : 'unknown'
      }
      const mode = typeof entry.mode === 'string'
        ? this.normalizeSubagentMode(entry.mode)
        : existing?.mode
      const record = this.ensureSubagentRecord(id, {
        parentSessionId: parentId,
        rootSessionId: resolveRootSessionId(this.ctx, parentId),
        ...(mode === undefined ? {} : { mode }),
        ...(typeof entry.label === 'string' ? { label: entry.label } : {}),
        ...(typeof entry.name === 'string' && entry.name !== ''
          ? { name: entry.name }
          : typeof entry.path === 'string' && entry.path !== '' ? { name: entry.path } : {}),
        ...(typeof entry.path === 'string' ? { path: entry.path } : {}),
        ...(typeof entry.provider === 'string' ? { provider: entry.provider } : {}),
        ...(summary?.title === undefined || summary.title === null ? {} : { title: summary.title }),
        ...(summary?.cwd === undefined ? {} : { cwd: summary.cwd }),
        ...(summary?.seq === undefined ? {} : { seq: summary.seq }),
        ...(typeof entry.createdAt === 'number' ? { createdAt: entry.createdAt } : {}),
        state: state ?? 'unknown',
        updatedAt: existing?.updatedAt ?? Date.now(),
      })
      this.refreshSubagentRecord(record)
      const parentForPublish = record.parentSessionId ?? parentId
      entries.push({
        ...entry,
        kind: 'child',
        id,
        sessionId: id,
        parentId: parentForPublish,
        parentSessionId: parentForPublish,
        rootSessionId: record.rootSessionId ?? resolveRootSessionId(this.ctx, parentForPublish),
        depth,
        ...(record.path === undefined ? {} : { path: record.path }),
        ...(record.mode === undefined ? {} : { mode: record.mode }),
        ...(record.label === undefined ? {} : { label: record.label }),
        ...(record.name === undefined ? {} : { name: record.name }),
        ...(record.title === undefined ? {} : { title: record.title }),
        description: record.description,
        state: record.state ?? 'unknown',
        activity: typeof entry.activity === 'string'
          ? entry.activity
          : record.state === 'working' ? 'running' : 'inactive',
        ...(record.cwd === undefined ? {} : { cwd: record.cwd }),
        capabilities: subagentCapabilities(this.ctx, record),
        updatedAt: record.updatedAt,
        ...(typeof record.seq === 'number' ? { seq: record.seq } : {}),
        ...(typeof entry.hasChildren === 'boolean' ? { hasChildren: entry.hasChildren } : {}),
        ...(record.timing === undefined ? {} : { timing: record.timing }),
      })
    }
    return { sessionId: parentSessionId, parentSessionId, entries }
  }

  /** Handle subagents.transcript / subagents/transcript. */
  async handleSubagentsTranscript(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'subagents.transcript params must be an object')
    }
    const childSessionId = optionalString(params, 'childSessionId') ?? optionalString(params, 'sessionId')
    if (childSessionId === undefined) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'childSessionId must be a non-empty string', {
        code: 'INVALID_PARAMS',
        field: 'childSessionId',
      })
    }
    const parentSessionId = optionalString(params, 'parentSessionId')
    if (parentSessionId !== undefined) {
      const service = this.requireService('subagents', ['listDescendants'], 'subagents')
      let rows
      try {
        rows = await service.listDescendants(parentSessionId)
      } catch (error) {
        throw mapSubagentError(error, childSessionId, 'subagents.transcript membership check failed')
      }
      const match = (Array.isArray(rows) ? rows : []).find(entry => (
        isRecord(entry)
        && (entry.id === childSessionId || entry.childSessionId === childSessionId)
        && (entry.kind === undefined || entry.kind === 'child')
      ))
      if (match === undefined) {
        throw new RpcError(ERRORS.NOT_FOUND, `Subagent ${childSessionId} is not a child of ${parentSessionId}`, {
          code: 'SUBAGENT_NOT_FOUND',
          parentSessionId,
          childSessionId,
        })
      }
    }
    return this.readTranscript(childSessionId, params, 'subagents')
  }

  /** Handle subagents.prompt / subagents/prompt. */
  async handleSubagentsPrompt(params, signal) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'subagents.prompt params must be an object')
    }
    const childSessionId = requiredString(params, 'childSessionId')
    let delivery = 'queue'
    const rawMode = params.mode
    if (params.delivery !== undefined && params.delivery !== 'queue' && params.delivery !== 'steer') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'delivery must be "queue" or "steer"', {
        code: 'INVALID_PARAMS',
        field: 'delivery',
      })
    }
    if (rawMode !== undefined && typeof rawMode !== 'string') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'mode must be a string', {
        code: 'INVALID_PARAMS',
        field: 'mode',
      })
    }
    if (rawMode === 'queue' || rawMode === 'steer') {
      if (params.delivery !== undefined && params.delivery !== rawMode) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'delivery and mode disagree', {
          code: 'INVALID_PARAMS',
          field: 'delivery',
        })
      }
      delivery = rawMode
    } else if (rawMode !== undefined
      && rawMode !== 'continuable'
      && rawMode !== 'one-shot'
      && rawMode !== 'external'
      && rawMode !== 'unknown') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'mode must be "queue" or "steer"', {
        code: 'INVALID_PARAMS',
        field: 'mode',
      })
    } else if (params.delivery !== undefined) {
      delivery = params.delivery
    }
    let content
    if (typeof params.content === 'string') {
      if (params.content.trim() === '') {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'content must be a non-empty string or array', {
          code: 'INVALID_PARAMS',
          field: 'content',
        })
      }
      content = [{ type: 'text', text: params.content }]
    } else if (Array.isArray(params.content) && params.content.length > 0) {
      content = []
      for (const part of params.content) {
        if (!isRecord(part)) {
          throw new RpcError(ERRORS.INVALID_PARAMS, 'content parts must be objects', {
            code: 'INVALID_PARAMS',
            field: 'content',
          })
        }
        if (part.type === 'text' && typeof part.text === 'string') {
          content.push({ type: 'text', text: part.text })
        } else if (part.type === 'image' && typeof part.mediaType === 'string' && typeof part.data === 'string') {
          content.push({
            type: 'image',
            mediaType: part.mediaType,
            data: part.data,
            ...(typeof part.name === 'string' ? { name: part.name } : {}),
          })
        } else {
          throw new RpcError(ERRORS.INVALID_PARAMS, 'unsupported PromptContentPart', {
            code: 'INVALID_PARAMS',
            field: 'content',
          })
        }
      }
    } else {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'content must be a non-empty string or array', {
        code: 'INVALID_PARAMS',
        field: 'content',
      })
    }
    const requestId = optionalString(params, 'requestId')
      ?? `sideband-${Date.now().toString(36)}-${randomBytes(6).toString('hex')}`
    const clientTimeZone = optionalString(params, 'clientTimeZone')
    const service = safeGet(this.ctx, 'subagents')
    if (service === undefined || typeof service.prompt !== 'function') {
      throw featureUnavailable('subagents', ['subagents'])
    }
    const request = {
      requestId,
      childSessionId,
      delivery,
      content,
      ...(clientTimeZone === undefined ? {} : { clientTimeZone }),
    }
    let receipt
    try {
      receipt = await service.prompt(request, signal ?? new AbortController().signal)
    } catch (error) {
      if (signal?.aborted === true || error?.name === 'AbortError' || error?.code === 'ABORT_ERR') {
        throw new RpcError(ERRORS.CANCELLED, 'Subagent prompt cancelled', { code: 'CANCELLED' })
      }
      throw mapSubagentError(error, childSessionId, 'subagents.prompt failed')
    }
    if (signal?.aborted === true) {
      throw new RpcError(ERRORS.CANCELLED, 'Subagent prompt cancelled', { code: 'CANCELLED' })
    }
    if (!isRecord(receipt) || typeof receipt.messageId !== 'string' || receipt.messageId === '') {
      throw new RpcError(ERRORS.INTERNAL, 'subagents.prompt returned an invalid receipt')
    }
    return { messageId: receipt.messageId }
  }

  /** Handle subagents.interrupt / subagents/interrupt. */
  handleSubagentsInterrupt(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'subagents.interrupt params must be an object')
    }
    const childSessionId = requiredString(params, 'childSessionId')
    const service = safeGet(this.ctx, 'subagents')
    const hasInterruptByUser = typeof service?.interruptByUser === 'function'
    const hasInterrupt = typeof service?.interrupt === 'function'
    if (service === undefined || (!hasInterruptByUser && !hasInterrupt)) {
      throw featureUnavailable('subagents', ['subagents'])
    }
    try {
      if (hasInterruptByUser) {
        service.interruptByUser(childSessionId)
      } else {
        service.interrupt(childSessionId, { kind: 'user' })
      }
    } catch (error) {
      throw mapSubagentError(error, childSessionId, 'subagents.interrupt failed')
    }
    return { accepted: true }
  }

  // ── P2: goals ────────────────────────────────────────────────────────────

  /** Publish one deduplicated full-goal update on the goals channel. */
  publishGoalUpdate(sessionId, { goal, operation, ref, seq, source } = {}) {
    if (this.closed) return
    const normalizedGoal = goal === null || goal === undefined ? null : normalizeGoalView(goal)
    if (normalizedGoal === undefined) return
    const normalizedRef = normalizeGoalRef(ref)
      ?? (normalizedGoal === null ? undefined : { id: normalizedGoal.id, revision: normalizedGoal.revision })
    const signature = goalSignature(normalizedGoal, normalizedRef)
    const previous = this.goalStates.get(sessionId)
    if (previous?.signature === signature) {
      if (previous.seq === undefined && typeof seq === 'number') previous.seq = seq
      return
    }
    let stateSeq
    if (typeof seq === 'number') {
      stateSeq = seq
    } else if (
      previous?.seq !== undefined
      && normalizedRef !== undefined
      && previous.ref?.id === normalizedRef.id
      && previous.ref?.revision === normalizedRef.revision
    ) {
      stateSeq = previous.seq
    }
    this.goalStates.set(sessionId, {
      goal: normalizedGoal,
      ...(normalizedRef === undefined ? {} : { ref: normalizedRef }),
      ...(stateSeq === undefined ? {} : { seq: stateSeq }),
      signature,
    })
    this.broadcast('goals', sessionId, 'goals/update', {
      sessionId,
      goal: normalizedGoal,
      ...(typeof operation === 'string' ? { operation } : {}),
      ...(normalizedRef === undefined ? {} : { ref: normalizedRef }),
      ...(stateSeq === undefined ? {} : { seq: stateSeq }),
      ...(typeof source === 'string' ? { source } : {}),
    })
  }

  /** Observe Cordis `goal/changed` after a durable goal mutation commits. */
  handleGoalChanged(payload) {
    try {
      if (!isRecord(payload) || !isRecord(payload.change)) return
      const sessionId = sessionIdOf(payload.agent)
      if (sessionId === undefined) return
      const change = payload.change
      const operation = typeof change.operation === 'string' ? change.operation : undefined
      let ref = normalizeGoalRef(change.ref)
      let goal = null
      if (operation !== 'clear' && isRecord(change.goal)) {
        goal = normalizeGoalView(change.goal) ?? null
        if (goal === null) return
        ref = normalizeGoalRef({ id: goal.id, revision: goal.revision }) ?? ref
      } else if (operation !== 'clear' && change.goal !== undefined) {
        return
      }
      this.publishGoalUpdate(sessionId, { goal, operation, ref, source: 'goal/changed' })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Fold durable `goal/change` session events into the current GoalView. */
  handleGoalChangeEvent(session, sessionId, event) {
    try {
      const data = event?.data
      if (!isRecord(data)) return
      const operation = typeof data.operation === 'string' ? data.operation : undefined
      let goal = null
      let ref
      if (operation === 'clear') {
        ref = normalizeGoalRef(data.cleared)
      } else if (isRecord(data.goal)) {
        const previous = this.goalStates.get(sessionId)?.goal
        let activation = 'disarmed'
        if (operation === 'create' || operation === 'resume') activation = 'armed'
        else if (operation === 'pause' || operation === 'complete' || operation === 'block') activation = 'disarmed'
        else if (typeof previous?.activation === 'string') activation = previous.activation
        const fallbackTime = typeof event.time === 'number' ? event.time : Date.now()
        goal = normalizeGoalView({
          ...data.goal,
          roundsStarted: typeof data.roundsStarted === 'number' ? data.roundsStarted : 0,
          createdAt: typeof data.createdAt === 'number' ? data.createdAt : fallbackTime,
          updatedAt: typeof data.updatedAt === 'number' ? data.updatedAt : fallbackTime,
          activation,
        }) ?? null
        if (goal === null || typeof goal.id !== 'string') return
        ref = { id: goal.id, revision: goal.revision }
      } else {
        return
      }
      this.publishGoalUpdate(sessionId, {
        goal,
        operation,
        ref,
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        source: 'session/event',
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Observe process-local goal activation changes and emit both notifications. */
  handleGoalActivationChanged(payload) {
    try {
      if (!isRecord(payload)) return
      const sessionId = typeof payload.sessionId === 'string' && payload.sessionId !== ''
        ? payload.sessionId
        : undefined
      if (sessionId === undefined) return
      const rawGoal = payload.goal
      const info = isRecord(rawGoal)
        && typeof rawGoal.id === 'string'
        && rawGoal.id !== ''
        && typeof rawGoal.revision === 'number'
        && Number.isSafeInteger(rawGoal.revision)
        && (rawGoal.activation === 'armed' || rawGoal.activation === 'disarmed')
        ? { id: rawGoal.id, revision: rawGoal.revision, activation: rawGoal.activation }
        : undefined
      this.broadcast('goals', sessionId, 'goals/activation', {
        sessionId,
        ...(info === undefined ? {} : { goal: { ...info } }),
      })
      if (info === undefined) return
      const cached = this.goalStates.get(sessionId)?.goal
      let view
      if (cached !== undefined && cached !== null && cached.id === info.id && cached.revision === info.revision) {
        view = normalizeGoalView({ ...cached, activation: info.activation })
      } else {
        const agent = getAgent(this.ctx, sessionId)
        const service = safeGet(this.ctx, 'goals')
        if (agent !== undefined && service !== undefined && typeof service.get === 'function') {
          try {
            const current = service.get(agent)
            if (isRecord(current) && current.id === info.id && current.revision === info.revision) {
              view = normalizeGoalView({ ...current, activation: info.activation })
            }
          } catch {
            // Fall through to the projection.
          }
        }
        if (view === undefined) {
          const session = getSession(this.ctx, sessionId)
          const projected = goalViewFromProjection(this.ctx, session, info.activation)
          if (projected !== undefined && projected.id === info.id && projected.revision === info.revision) {
            view = projected
          }
        }
      }
      if (view === undefined) return
      this.publishGoalUpdate(sessionId, {
        goal: view,
        ref: { id: view.id, revision: view.revision },
        source: 'goal/activation-changed',
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Handle goals.get / goals/get / goals/state. */
  handleGoalsGet(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'goals.get params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const service = this.requireService('goals', ['get'], 'goals')
    const agent = getAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    let raw
    try {
      raw = service.get(agent)
    } catch (error) {
      throw mapGoalError(error, 'goals.get failed')
    }
    let goal = null
    if (raw !== undefined && raw !== null) {
      const normalized = normalizeGoalView(raw)
      if (normalized === undefined || typeof normalized.id !== 'string' || normalized.id === '') {
        throw new RpcError(ERRORS.INTERNAL, 'goals.get returned an invalid goal view')
      }
      goal = normalized
      const previous = this.goalStates.get(sessionId)
      const ref = { id: goal.id, revision: goal.revision }
      this.goalStates.set(sessionId, {
        goal,
        ref,
        ...(previous?.seq === undefined ? {} : { seq: previous.seq }),
        signature: goalSignature(goal, ref),
      })
    } else {
      this.goalStates.set(sessionId, { goal: null, signature: goalSignature(null, undefined) })
    }
    const seq = this.goalStates.get(sessionId)?.seq
    return {
      sessionId,
      goal,
      ...(typeof seq === 'number' ? { seq } : {}),
    }
  }

  /** Handle goals.control / goals/control for every native GoalService mutation. */
  handleGoalsControl(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'goals.control params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const action = requiredString(params, 'action')
    const actionMethods = {
      create: 'create',
      edit: 'edit',
      pause: 'pause',
      resume: 'resume',
      complete: 'complete',
      block: 'block',
      clear: 'clear',
      disarm: 'disarm',
    }
    if (!Object.hasOwn(actionMethods, action)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, `Unknown goal action: ${action}`, {
        code: 'INVALID_PARAMS',
        field: 'action',
        supported: Object.keys(actionMethods),
      })
    }
    const service = this.requireService('goals', [actionMethods[action]], 'goals')
    const agent = getAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    let goal = null
    let ref
    try {
      switch (action) {
        case 'create': {
          const request = { objective: params.objective }
          if (Object.hasOwn(params, 'maxGoalRounds') && params.maxGoalRounds !== undefined) {
            request.maxGoalRounds = params.maxGoalRounds
          }
          const view = normalizeGoalView(service.create(agent, request))
          if (view === undefined || typeof view.id !== 'string' || view.id === '') {
            throw new RpcError(ERRORS.INTERNAL, 'goals.create returned an invalid goal view')
          }
          goal = view
          ref = { id: view.id, revision: view.revision }
          break
        }
        case 'edit': {
          const currentRef = requireGoalRef(params)
          const request = {}
          if (Object.hasOwn(params, 'objective') && params.objective !== undefined) {
            request.objective = params.objective
          }
          if (Object.hasOwn(params, 'maxGoalRounds') && params.maxGoalRounds !== undefined) {
            request.maxGoalRounds = params.maxGoalRounds
          }
          const view = normalizeGoalView(service.edit(agent, currentRef, request))
          if (view === undefined || typeof view.id !== 'string' || view.id === '') {
            throw new RpcError(ERRORS.INTERNAL, 'goals.edit returned an invalid goal view')
          }
          goal = view
          ref = { id: view.id, revision: view.revision }
          break
        }
        case 'pause':
        case 'resume':
        case 'complete': {
          const currentRef = requireGoalRef(params)
          const view = normalizeGoalView(service[action](agent, currentRef))
          if (view === undefined || typeof view.id !== 'string' || view.id === '') {
            throw new RpcError(ERRORS.INTERNAL, `goals.${action} returned an invalid goal view`)
          }
          goal = view
          ref = { id: view.id, revision: view.revision }
          break
        }
        case 'block': {
          const currentRef = requireGoalRef(params)
          const view = normalizeGoalView(service.block(agent, currentRef, params.reason))
          if (view === undefined || typeof view.id !== 'string' || view.id === '') {
            throw new RpcError(ERRORS.INTERNAL, 'goals.block returned an invalid goal view')
          }
          goal = view
          ref = { id: view.id, revision: view.revision }
          break
        }
        case 'clear': {
          const currentRef = requireGoalRef(params)
          const cleared = normalizeGoalRef(service.clear(agent, currentRef))
          if (cleared === undefined) {
            throw new RpcError(ERRORS.INTERNAL, 'goals.clear returned an invalid goal ref')
          }
          goal = null
          ref = cleared
          break
        }
        case 'disarm': {
          const raw = service.disarm(agent)
          if (raw === undefined || raw === null) {
            goal = null
          } else {
            const view = normalizeGoalView(raw)
            if (view === undefined || typeof view.id !== 'string' || view.id === '') {
              throw new RpcError(ERRORS.INTERNAL, 'goals.disarm returned an invalid goal view')
            }
            goal = view
            ref = { id: view.id, revision: view.revision }
          }
          break
        }
        default:
          break
      }
    } catch (error) {
      if (error instanceof RpcError) throw error
      throw mapGoalError(error, `goals.${action} failed`)
    }
    if (goal !== null || action === 'clear') {
      this.publishGoalUpdate(sessionId, {
        goal,
        operation: action,
        ref,
        source: 'goals.control',
      })
    }
    const seq = this.goalStates.get(sessionId)?.seq
    return {
      sessionId,
      action,
      goal,
      ...(ref === undefined ? {} : { ref }),
      ...(typeof seq === 'number' ? { seq } : {}),
    }
  }

  // ── Plan mode ────────────────────────────────────────────────────────────

  /** Normalize one plan state (active + optional pending flag). */
  normalizePlanState(raw) {
    if (!isRecord(raw) || typeof raw.active !== 'boolean') return undefined
    return {
      active: raw.active,
      ...(raw.pending === true ? { pending: true } : {}),
    }
  }

  /** Read the projection's plan view when available. */
  planProjectionState(session) {
    if (session === undefined || session === null) return undefined
    const values = projectionValuesOf(this.ctx, session)
    const projected = values?.plan
    if (!isRecord(projected) || typeof projected.active !== 'boolean') return undefined
    return {
      active: projected.active,
      ...(projected.pending === true ? { pending: true } : {}),
    }
  }

  /** Resolve current plan state from planMode.get with a projection fallback. */
  readPlanState(sessionId, agent) {
    const service = safeGet(this.ctx, 'planMode')
    if (service === undefined) return undefined
    const session = agent?.session ?? getSession(this.ctx, sessionId)
    const projected = this.planProjectionState(session)
    let raw
    if (typeof service.get === 'function') {
      raw = service.get(agent)
    }
    if (raw === undefined && projected === undefined) return undefined
    if (raw === undefined) return projected
    if (!isRecord(raw) || typeof raw.active !== 'boolean') {
      throw new RpcError(ERRORS.INTERNAL, 'planMode.get returned an invalid plan state')
    }
    // DSH planMode.get exposes `pending` as the selected target; the plan
    // projection exposes `pending` as "a change is pending". Both normalize
    // to the projection shape.
    let pending = typeof raw.pending === 'boolean' ? raw.pending !== raw.active : false
    if (projected?.pending === true) pending = true
    return {
      active: raw.active,
      ...(pending ? { pending: true } : {}),
    }
  }

  /** Remember a read plan state without emitting a notification. */
  rememberPlanState(sessionId, { active, pending } = {}) {
    if (typeof sessionId !== 'string' || sessionId === '' || typeof active !== 'boolean') return
    const pendingFlag = pending === true
    const signature = `${active ? '1' : '0'}:${pendingFlag ? '1' : '0'}`
    const previous = this.planStates.get(sessionId)
    this.planStates.set(sessionId, {
      active,
      pending: pendingFlag,
      ...(previous?.seq === undefined ? {} : { seq: previous.seq }),
      signature,
    })
  }

  /** Publish one deduplicated plan/update notification on the plan channel. */
  publishPlanUpdate(sessionId, { active, pending, seq, source } = {}) {
    if (this.closed) return
    if (typeof sessionId !== 'string' || sessionId === '' || typeof active !== 'boolean') return
    const pendingFlag = pending === true
    const signature = `${active ? '1' : '0'}:${pendingFlag ? '1' : '0'}`
    const previous = this.planStates.get(sessionId)
    if (previous?.signature === signature) {
      if (previous.seq === undefined && typeof seq === 'number') previous.seq = seq
      return
    }
    let stateSeq
    if (typeof seq === 'number') {
      stateSeq = seq
    } else if (previous !== undefined) {
      stateSeq = previous.seq
    }
    this.planStates.set(sessionId, {
      active,
      pending: pendingFlag,
      ...(stateSeq === undefined ? {} : { seq: stateSeq }),
      signature,
    })
    this.broadcast('plan', sessionId, 'plan/update', {
      sessionId,
      active,
      ...(pendingFlag ? { pending: true } : {}),
      ...(stateSeq === undefined ? {} : { seq: stateSeq }),
      ...(typeof source === 'string' ? { source } : {}),
    })
  }

  /** Fold one durable plan/mode event into a plan/update notification. */
  handlePlanModeEvent(sessionId, event) {
    try {
      const data = event?.data
      if (!isRecord(data) || typeof data.active !== 'boolean') return
      this.publishPlanUpdate(sessionId, {
        active: data.active,
        pending: false,
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        source: 'session/event',
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Read the plan projection after a durability event and publish changes. */
  syncPlanProjection(session, sessionId, { seq, source } = {}) {
    try {
      const projected = this.planProjectionState(session)
      if (projected === undefined) return
      this.publishPlanUpdate(sessionId, {
        ...projected,
        ...(typeof seq === 'number' ? { seq } : {}),
        ...(typeof source === 'string' ? { source } : {}),
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Handle plan.get / plan/get. */
  handlePlanGet(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'plan.get params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const service = safeGet(this.ctx, 'planMode')
    if (service === undefined) throw featureUnavailable('plan', ['planMode'])
    const agent = getAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    let raw
    try {
      raw = this.readPlanState(sessionId, agent)
    } catch (error) {
      if (error instanceof RpcError) throw error
      throw mapCodedError(error, ERRORS.INTERNAL, 'plan.get failed')
    }
    if (raw === undefined) throw featureUnavailable('plan', ['planMode'])
    const state = this.normalizePlanState(raw)
    if (state === undefined) {
      throw new RpcError(ERRORS.INTERNAL, 'plan.get returned an invalid plan state')
    }
    this.rememberPlanState(sessionId, state)
    return {
      sessionId,
      active: state.active,
      ...(state.pending === true ? { pending: true } : {}),
    }
  }

  /**
   * Coalesce pending plan-mode narration notices in the live Agent inbox,
   * keeping at most the latest notice and removing older duplicates. Missing
   * inbox/remove APIs and failures are ignored so plan.set still succeeds.
   */
  coalescePlanModeNotices(agent) {
    const inbox = agent?.inbox
    if (!isRecord(inbox) || typeof inbox.remove !== 'function') return
    const messages = []
    if (Array.isArray(inbox.nextTurn)) messages.push(...inbox.nextTurn)
    if (Array.isArray(inbox.nextStep)) messages.push(...inbox.nextStep)
    const notices = messages.filter(isPlanModeNotice)
    if (notices.length <= 1) return
    const keep = notices[notices.length - 1]
    for (const notice of notices) {
      if (notice === keep) continue
      if (typeof notice?.id !== 'string' || notice.id === '') continue
      try {
        inbox.remove(notice.id)
      } catch {
        // Best-effort coalescing must never fail plan.set.
      }
    }
  }

  /** Handle plan.set / plan/set by calling native planMode.set. */
  handlePlanSet(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'plan.set params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    if (typeof params.active !== 'boolean') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'active must be a boolean', {
        code: 'INVALID_PARAMS',
        field: 'active',
      })
    }
    const service = this.requireService('planMode', ['set'], 'plan')
    const agent = getAgent(this.ctx, sessionId)
    if (agent === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    let before
    try {
      before = this.readPlanState(sessionId, agent)
    } catch {
      before = undefined
    }
    let outcome
    try {
      const raw = service.set(agent, params.active)
      if (typeof raw === 'string') outcome = raw
    } catch (error) {
      throw mapCodedError(error, ERRORS.INTERNAL, 'plan.set failed')
    }
    this.coalescePlanModeNotices(agent)
    let state
    try {
      state = this.readPlanState(sessionId, agent)
    } catch {
      state = undefined
    }
    if (state === undefined) {
      const active = before?.active ?? false
      if (outcome === 'committed') {
        state = { active: params.active }
      } else if (outcome === 'queued') {
        state = {
          active,
          ...(params.active !== active ? { pending: true } : {}),
        }
      } else {
        state = {
          active,
          ...(before?.pending === true ? { pending: true } : {}),
        }
      }
    }
    const normalized = this.normalizePlanState(state) ?? { active: params.active }
    this.publishPlanUpdate(sessionId, {
      ...normalized,
      source: 'plan.set',
    })
    return {
      sessionId,
      active: normalized.active,
      ...(normalized.pending === true ? { pending: true } : {}),
      ...(outcome === undefined ? {} : { outcome }),
    }
  }

  /** Fold durable plan/mode events as a fallback for cold resync snapshots. */
  foldPlanStateFromEvents(events) {
    let active = false
    for (const event of Array.isArray(events) ? events : []) {
      if (event?.type === 'plan/mode' && typeof event.data?.active === 'boolean') {
        active = event.data.active
      }
    }
    return { active }
  }

  /** Best-effort current plan state for resync snapshots without throwing. */
  planStateForResync(sessionId, events) {
    const agent = getAgent(this.ctx, sessionId)
    const session = agent?.session ?? getSession(this.ctx, sessionId)
    try {
      if (agent !== undefined) {
        const live = this.readPlanState(sessionId, agent)
        if (live !== undefined) return live
      }
      const projected = this.planProjectionState(session)
      if (projected !== undefined) return projected
    } catch {
      // Fall back to the durable fold.
    }
    return this.foldPlanStateFromEvents(events ?? sessionEvents(session))
  }

  /** Collect plan states for the resync snapshot and refresh the cache. */
  collectPlanResyncStates(sessionsFilter) {
    const ids = new Set()
    if (sessionsFilter !== undefined) {
      for (const id of sessionsFilter) ids.add(id)
    } else {
      for (const id of liveSessionIds(this.ctx)) ids.add(id)
      for (const id of this.planStates.keys()) ids.add(id)
    }
    const states = []
    for (const sessionId of ids) {
      const live = getSession(this.ctx, sessionId)
      const state = this.planStateForResync(sessionId, live === undefined ? undefined : sessionEvents(live))
      if (state === undefined) continue
      const normalized = this.normalizePlanState(state) ?? { active: false }
      this.publishPlanUpdate(sessionId, { ...normalized, source: 'resync' })
      states.push({
        sessionId,
        active: normalized.active,
        ...(normalized.pending === true ? { pending: true } : {}),
      })
    }
    return states
  }

  // ── P2: queue and steer ─────────────────────────────────────────────────

  /** Resolve a live Agent through ctx.agents for queue operations. */
  requireQueueAgent(sessionId) {
    const agents = this.requireService('agents', ['get'], 'queue')
    let agent
    try {
      agent = agents.get(sessionId)
    } catch (error) {
      throw mapQueueError(error, 'agents.get failed')
    }
    if (agent === undefined || agent === null) {
      throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
        code: 'SESSION_NOT_LIVE',
        sessionId,
      })
    }
    return agent
  }

  /** Reject ordinary queue mutation of a subagent-owned child Session. */
  requireQueueMutableAgent(agent, sessionId) {
    const header = sessionHeaderOf(agent?.session)
      ?? (isRecord(agent?.session) ? agent.session : undefined)
    if (header?.origin === 'subagent') {
      throw new RpcError(
        ERRORS.CONFLICT,
        `Session is owned by subagent routing; use subagents.prompt for ${sessionId}`,
        { code: 'SUBAGENT_OWNED', sessionId },
      )
    }
  }

  /** Record or read the observation time of one pending inbox message. */
  noteQueueMeta(sessionId, messageId, createdAt) {
    if (typeof messageId !== 'string' || messageId === '' || typeof createdAt !== 'number') return
    let meta = this.queueMeta.get(sessionId)
    if (meta === undefined) {
      meta = new Map()
      this.queueMeta.set(sessionId, meta)
    }
    if (!meta.has(messageId)) meta.set(messageId, createdAt)
  }

  /** Resolve when one pending message entered the inbox, when observable. */
  queueCreatedAtFor(sessionId, session, messageId) {
    if (typeof messageId !== 'string' || messageId === '') return undefined
    let meta = this.queueMeta.get(sessionId)
    const known = meta?.get(messageId)
    if (typeof known === 'number') return known
    if (session === undefined) return undefined
    const events = sessionEvents(session)
    for (let index = events.length - 1; index >= 0; index -= 1) {
      const event = events[index]
      if (event?.type !== 'agent/inbox/spliced') continue
      const inserted = event?.data?.inserted
      if (!Array.isArray(inserted)) continue
      if (!inserted.some(message => message?.id === messageId)) continue
      const time = typeof event.time === 'number' ? event.time : undefined
      if (time !== undefined) this.noteQueueMeta(sessionId, messageId, time)
      return time
    }
    return undefined
  }

  /** Build one normalized queue item with source, placement, summary, and ordinal. */
  queueItemFor(sessionId, session, message, placement, ordinal) {
    const content = Array.isArray(message?.content) ? message.content : []
    const rawSource = isRecord(message?.source) ? message.source : undefined
    const source = queueSourceView(message)
    const internal = queueMessageIsInternal(message)
    const rpcId = rawSource?.kind === 'user' && typeof rawSource.rpcId === 'string' && rawSource.rpcId !== ''
      ? rawSource.rpcId
      : undefined
    const createdAt = this.queueCreatedAtFor(sessionId, session, message?.id)
    const mode = placement === 'queued' ? 'queue' : placement === 'steering' ? 'steer' : 'context'
    return {
      id: typeof message?.id === 'string' ? message.id : String(message?.id ?? ''),
      placement,
      mode,
      ...(rpcId === undefined ? {} : { rpcId }),
      ...(source === undefined ? {} : { source }),
      internal,
      ordinal,
      ...(createdAt === undefined ? {} : { createdAt }),
      content: cloneJson(content),
      summary: summarizeQueueContent(content),
    }
  }

  /** Snapshot the live Agent's inbox in delivery order. */
  queueSnapshot(sessionId, agent) {
    const inbox = agent?.inbox
    const nextTurnMessages = Array.isArray(inbox?.nextTurn) ? inbox.nextTurn : undefined
    const nextStepMessages = Array.isArray(inbox?.nextStep) ? inbox.nextStep : undefined
    if (nextTurnMessages === undefined && nextStepMessages === undefined) return undefined
    const session = getSession(this.ctx, sessionId)
    let ordinal = 0
    const nextTurn = (nextTurnMessages ?? []).map(message => (
      this.queueItemFor(sessionId, session, message, 'queued', ordinal++)
    ))
    const nextStep = (nextStepMessages ?? []).map(message => {
      const placement = queueMessageIsInternal(message) ? 'context' : 'steering'
      return this.queueItemFor(sessionId, session, message, placement, ordinal++)
    })
    return {
      sessionId,
      running: agent?.status === 'running',
      nextTurn,
      nextStep,
      items: [...nextTurn, ...nextStep],
    }
  }

  /** Broadcast one deduplicated queue/updated replacement snapshot. */
  publishQueueUpdate(sessionId, agent, { seq, source } = {}) {
    if (this.closed) return
    const snapshot = this.queueSnapshot(sessionId, agent)
    if (snapshot === undefined) return
    const itemSignature = item => [
      item.id,
      item.placement,
      item.mode,
      item.rpcId ?? null,
      item.source?.kind ?? null,
      item.source?.form ?? null,
      item.internal === true,
      item.content,
    ]
    const signature = JSON.stringify({
      running: snapshot.running,
      nextTurn: snapshot.nextTurn.map(itemSignature),
      nextStep: snapshot.nextStep.map(itemSignature),
    })
    if (this.queueFingerprints.get(sessionId) === signature) return
    this.queueFingerprints.set(sessionId, signature)
    this.broadcast('queue', sessionId, 'queue/updated', {
      ...snapshot,
      ...(typeof seq === 'number' ? { seq } : {}),
    })
  }

  /** Observe live agent/inbox/inserted|claimed|discarded notifications. */
  handleInboxEvent(kind, payload) {
    try {
      const agent = payload?.agent
      const sessionId = sessionIdOf(agent)
      if (sessionId === undefined) return
      const message = payload?.message
      if (kind === 'inserted' && isRecord(message) && typeof message.id === 'string') {
        this.noteQueueMeta(sessionId, message.id, Date.now())
      }
      const currentAgent = agent ?? getAgent(this.ctx, sessionId)
      if (currentAgent === undefined) return
      this.publishQueueUpdate(sessionId, currentAgent, { source: `agent/inbox/${kind}` })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Fold durable `agent/inbox/spliced` session events into queue snapshots. */
  handleInboxSplicedEvent(sessionId, event) {
    try {
      const data = event?.data
      if (isRecord(data) && Array.isArray(data.inserted)) {
        const time = typeof event.time === 'number' ? event.time : Date.now()
        for (const message of data.inserted) {
          if (isRecord(message) && typeof message.id === 'string') {
            this.noteQueueMeta(sessionId, message.id, time)
          }
        }
      }
      const agent = getAgent(this.ctx, sessionId)
      if (agent === undefined) return
      this.publishQueueUpdate(sessionId, agent, {
        ...(typeof event.seq === 'number' ? { seq: event.seq } : {}),
        source: 'session/event',
      })
    } catch {
      // Observer failures never disturb event forwarding.
    }
  }

  /** Handle queue.list / queue/list. */
  handleQueueList(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'queue.list params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const agent = this.requireQueueAgent(sessionId)
    const snapshot = this.queueSnapshot(sessionId, agent)
    if (snapshot === undefined) {
      throw new RpcError(ERRORS.FEATURE_UNAVAILABLE, 'Agent inbox is unavailable', {
        code: 'FEATURE_UNAVAILABLE',
        feature: 'queue',
        services: ['agents'],
      })
    }
    return snapshot
  }

  /** Serialize image admission and enqueue per session, honoring abort. */
  async serializeQueueAdmission(sessionId, task, signal) {
    const prior = this.queueAdmissionChains.get(sessionId) ?? Promise.resolve()
    let release
    const gate = new Promise(resolve => {
      release = resolve
    })
    const tail = prior.catch(() => {}).then(() => gate)
    this.queueAdmissionChains.set(sessionId, tail)
    try {
      await awaitWithAbort(prior.catch(() => {}), signal)
      if (signal?.aborted === true) throw cancelledError()
      return await task()
    } finally {
      release()
      void tail.then(() => {
        if (this.queueAdmissionChains.get(sessionId) === tail) {
          this.queueAdmissionChains.delete(sessionId)
        }
      })
    }
  }

  /** Look up an already accepted prompt request id in local tracking or the log. */
  findAcceptedQueueMessage(sessionId, session, requestId) {
    const tracked = this.queueRequests.get(sessionId)?.get(requestId)
    if (tracked !== undefined) return { id: tracked.itemId }
    if (session === undefined) return undefined
    const events = sessionEvents(session)
    for (let index = events.length - 1; index >= 0; index -= 1) {
      const event = events[index]
      const messages = event?.type === 'agent/inbox/spliced'
        ? event?.data?.inserted
        : event?.type === 'user/message' ? [event?.data] : undefined
      if (!Array.isArray(messages)) continue
      for (const message of messages) {
        if (!isRecord(message) || !isRecord(message.source)) continue
        const source = message.source
        if ((source.kind === 'user' || source.kind === 'retry') && source.rpcId === requestId) {
          return { id: typeof message.id === 'string' ? message.id : '' }
        }
      }
    }
    return undefined
  }

  /** Best-effort model image capability validation matching the session controller. */
  async checkQueueImageModel(agent, signal) {
    const current = typeof agent?.model?.current === 'function' ? agent.model.current() : undefined
    const llm = safeGet(this.ctx, 'llm')
    if (!isRecord(current) || llm === undefined || typeof llm.resolveModelInfo !== 'function') return
    let model
    try {
      model = await awaitWithAbort(llm.resolveModelInfo(current.provider, current.model), signal)
    } catch (error) {
      if (error instanceof RpcError || signal?.aborted === true) throw error
      throw mapQueueError(error, 'Failed to resolve model image support')
    }
    if (Array.isArray(model?.inputModalities) && !model.inputModalities.includes('image')) {
      throw new RpcError(ERRORS.INVALID_PARAMS, `Model "${current.model}" does not support image input.`, {
        code: 'MODEL_DOES_NOT_SUPPORT_IMAGES',
      })
    }
  }

  /** Handle queue.submit / queue/submit (queue or steer). */
  async handleQueueSubmit(params, signal) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'queue.submit params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const mode = params.mode === undefined ? 'queue' : params.mode
    if (mode !== 'queue' && mode !== 'steer') {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'mode must be "queue" or "steer"', {
        code: 'INVALID_PARAMS',
        field: 'mode',
      })
    }
    const agent = this.requireQueueAgent(sessionId)
    this.requireQueueMutableAgent(agent, sessionId)
    if (mode === 'steer' && typeof agent.steer !== 'function') {
      throw featureUnavailable('queue', ['agents'])
    }
    if (mode === 'queue' && typeof agent.followup !== 'function') {
      throw featureUnavailable('queue', ['agents'])
    }
    const { parts, hasImage } = parsePromptContentParts(params.content)
    const requestId = optionalString(params, 'requestId')
      ?? `sideband-${Date.now().toString(36)}-${randomBytes(6).toString('hex')}`
    let clientTimeZone
    if (params.clientTimeZone !== undefined) {
      const canonical = canonicalClientTimeZone(params.clientTimeZone)
      if (canonical === undefined) {
        throw new RpcError(
          ERRORS.INVALID_PARAMS,
          'clientTimeZone must be UTC or a valid IANA Area/Location name',
          { code: 'SESSION_INVALID_TIME_ZONE', field: 'clientTimeZone' },
        )
      }
      clientTimeZone = canonical
    }
    if (signal?.aborted === true) throw cancelledError('Queue submission cancelled')
    return await this.serializeQueueAdmission(sessionId, async () => {
      if (signal?.aborted === true) throw cancelledError('Queue submission cancelled')
      const currentAgent = this.requireQueueAgent(sessionId)
      this.requireQueueMutableAgent(currentAgent, sessionId)
      const duplicate = this.findAcceptedQueueMessage(sessionId, currentAgent.session, requestId)
      if (duplicate !== undefined) {
        const snapshot = this.queueSnapshot(sessionId, currentAgent)
        return {
          accepted: true,
          sessionId,
          requestId,
          itemId: duplicate.id,
          mode,
          duplicate: true,
          ...(clientTimeZone === undefined ? {} : { clientTimeZone }),
          ...(snapshot === undefined ? {} : { queue: snapshot }),
        }
      }
      let contentBlocks
      try {
        if (hasImage) {
          await this.checkQueueImageModel(currentAgent, signal)
          const attachments = this.requireService('attachments', ['admitPromptContent'], 'queue')
          const admitted = await awaitWithAbort(attachments.admitPromptContent(parts), signal)
          if (!Array.isArray(admitted)) {
            throw new RpcError(ERRORS.INTERNAL, 'attachments.admitPromptContent returned an invalid result')
          }
          contentBlocks = admitted.map(part => {
            if (part?.type === 'text') return { type: 'text', text: part.text }
            if (part?.type === 'image') return { type: 'image', attachment: cloneJson(part.attachment) }
            if (part?.type === 'file') return { type: 'file', attachment: cloneJson(part.attachment) }
            return cloneJson(part)
          })
        } else {
          contentBlocks = parts.map(part => ({ type: 'text', text: part.text }))
        }
      } catch (error) {
        if (error instanceof RpcError) throw error
        if (isAbortError(error, signal)) throw cancelledError('Queue submission cancelled')
        throw mapQueueError(error, 'Queue content admission failed')
      }
      if (signal?.aborted === true) throw cancelledError('Queue submission cancelled')
      const agents = this.requireService('agents', ['get'], 'queue')
      let liveCheck
      try {
        liveCheck = agents.get(sessionId)
      } catch {
        liveCheck = undefined
      }
      if (liveCheck !== currentAgent) {
        throw new RpcError(ERRORS.NOT_FOUND, `Session is not live: ${sessionId}`, {
          code: 'SESSION_NOT_LIVE',
          sessionId,
        })
      }
      const itemId = randomUUID()
      const message = freezeDeep({
        id: itemId,
        role: 'user',
        content: contentBlocks,
        source: {
          kind: 'user',
          rpcId: requestId,
          ...(clientTimeZone === undefined ? {} : { clientTimeZone }),
        },
      })
      try {
        if (mode === 'steer') currentAgent.steer(message)
        else currentAgent.followup(message)
      } catch (error) {
        if (error instanceof RpcError) throw error
        if (isAbortError(error, signal)) throw cancelledError('Queue submission cancelled')
        throw mapQueueError(error, `queue.submit ${mode} failed`)
      }
      let requests = this.queueRequests.get(sessionId)
      if (requests === undefined) {
        requests = new Map()
        this.queueRequests.set(sessionId, requests)
      }
      requests.set(requestId, {
        itemId,
        mode,
        ...(clientTimeZone === undefined ? {} : { clientTimeZone }),
      })
      const snapshot = this.queueSnapshot(sessionId, currentAgent)
      if (snapshot !== undefined) this.publishQueueUpdate(sessionId, currentAgent, { source: 'queue.submit' })
      return {
        accepted: true,
        sessionId,
        requestId,
        itemId,
        mode,
        ...(clientTimeZone === undefined ? {} : { clientTimeZone }),
        ...(snapshot === undefined ? {} : { queue: snapshot }),
      }
    }, signal)
  }

  /** Handle queue.update / queue/update for pending inbox mutations. */
  handleQueueUpdate(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'queue.update params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const itemId = requiredString(params, 'itemId')
    const action = params.action
    if (!isRecord(action) || (action.kind !== 'edit' && action.kind !== 'remove' && action.kind !== 'steer')) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'action.kind must be "edit", "remove", or "steer"', {
        code: 'INVALID_PARAMS',
        field: 'action',
      })
    }
    let editContent
    if (action.kind === 'edit') editContent = parseQueueEditContent(action.content)
    const agent = this.requireQueueAgent(sessionId)
    this.requireQueueMutableAgent(agent, sessionId)
    const inbox = agent.inbox
    if (!isRecord(inbox)
      || !Array.isArray(inbox.nextTurn)
      || !Array.isArray(inbox.nextStep)) {
      throw new RpcError(ERRORS.FEATURE_UNAVAILABLE, 'Agent inbox is unavailable', {
        code: 'FEATURE_UNAVAILABLE',
        feature: 'queue',
        services: ['agents'],
      })
    }
    const nextTurn = inbox.nextTurn.find(message => message?.id === itemId)
    const nextStep = inbox.nextStep.find(message => message?.id === itemId)
    const target = nextTurn !== undefined ? 'next-turn' : nextStep !== undefined ? 'next-step' : undefined
    if (target === undefined) {
      throw new RpcError(ERRORS.NOT_FOUND, `Queue item is no longer pending: ${itemId}`, {
        code: 'QUEUE_ITEM_NOT_FOUND',
        sessionId,
        itemId,
      })
    }
    const located = target === 'next-turn' ? nextTurn : nextStep
    if (queueMessageIsInternal(located)) {
      throw new RpcError(ERRORS.CONFLICT, `Queue item is internal and cannot be modified: ${itemId}`, {
        code: 'QUEUE_ITEM_INTERNAL',
        sessionId,
        itemId,
      })
    }
    if (action.kind === 'edit') {
      if (typeof inbox.replace !== 'function') {
        throw featureUnavailable('queue', ['agents'])
      }
      const replacement = freezeDeep({
        ...cloneJson(located),
        content: editContent,
      })
      let replaced
      try {
        replaced = inbox.replace(itemId, replacement)
      } catch (error) {
        throw mapQueueError(error, 'queue.update edit failed')
      }
      if (replaced === false) {
        throw new RpcError(ERRORS.NOT_FOUND, `Queue item is no longer pending: ${itemId}`, {
          code: 'QUEUE_ITEM_NOT_FOUND',
          sessionId,
          itemId,
        })
      }
    } else if (action.kind === 'remove') {
      if (typeof inbox.remove !== 'function') {
        throw featureUnavailable('queue', ['agents'])
      }
      let removed
      try {
        removed = inbox.remove(itemId)
      } catch (error) {
        throw mapQueueError(error, 'queue.update remove failed')
      }
      if (removed === false) {
        throw new RpcError(ERRORS.NOT_FOUND, `Queue item is no longer pending: ${itemId}`, {
          code: 'QUEUE_ITEM_NOT_FOUND',
          sessionId,
          itemId,
        })
      }
      const source = located?.source
      if (source?.kind === 'user' && typeof source.rpcId === 'string') {
        const fileUploads = safeGet(this.ctx, 'fileUploads')
        if (fileUploads !== undefined && typeof fileUploads.retirePrompt === 'function') {
          try {
            fileUploads.retirePrompt(agent, source.rpcId)
          } catch {
            // Upload retirement is best effort.
          }
        }
      }
    } else {
      if (target !== 'next-turn' || agent.status !== 'running') {
        throw new RpcError(ERRORS.CONFLICT, 'Current turn no longer accepts steering', {
          code: 'STEER_UNAVAILABLE',
          sessionId,
          itemId,
        })
      }
      if (typeof inbox.remove !== 'function' || typeof agent.steer !== 'function') {
        throw featureUnavailable('queue', ['agents'])
      }
      let removed
      try {
        removed = inbox.remove(itemId)
      } catch (error) {
        throw mapQueueError(error, 'queue.update steer failed')
      }
      if (removed === false) {
        throw new RpcError(ERRORS.NOT_FOUND, `Queue item is no longer pending: ${itemId}`, {
          code: 'QUEUE_ITEM_NOT_FOUND',
          sessionId,
          itemId,
        })
      }
      try {
        agent.steer(freezeDeep(cloneJson(located)))
      } catch (error) {
        throw mapQueueError(error, 'queue.update steer failed')
      }
    }
    const snapshot = this.queueSnapshot(sessionId, agent)
    if (snapshot !== undefined) this.publishQueueUpdate(sessionId, agent, { source: 'queue.update' })
    return {
      accepted: true,
      sessionId,
      itemId,
      action: action.kind,
      ...(snapshot === undefined ? {} : { queue: snapshot }),
    }
  }

  /**
   * Handle queue.clear / queue.cancel by clearing user-facing pending inbox
   * prompts only, preserving internal/context notices.
   */
  handleQueueClear(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'queue.clear params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const agent = this.requireQueueAgent(sessionId)
    this.requireQueueMutableAgent(agent, sessionId)
    const inbox = agent.inbox
    if (!isRecord(inbox)
      || !Array.isArray(inbox.nextTurn)
      || !Array.isArray(inbox.nextStep)) {
      throw new RpcError(ERRORS.FEATURE_UNAVAILABLE, 'Agent inbox is unavailable', {
        code: 'FEATURE_UNAVAILABLE',
        feature: 'queue',
        services: ['agents'],
      })
    }
    const pending = [...inbox.nextTurn, ...inbox.nextStep]
    const userItems = pending.filter(message => !queueMessageIsInternal(message))
    const hasInternal = userItems.length < pending.length
    let cleared = 0
    try {
      if (userItems.length > 0) {
        if (!hasInternal && typeof inbox.clear === 'function') {
          inbox.clear()
          cleared = userItems.length
        } else if (typeof inbox.remove === 'function') {
          for (const message of userItems) {
            if (typeof message?.id !== 'string' || message.id === '') continue
            if (inbox.remove(message.id) !== false) cleared += 1
          }
        } else {
          throw featureUnavailable('queue', ['agents'])
        }
      }
    } catch (error) {
      if (error instanceof RpcError) throw error
      throw mapQueueError(error, 'queue.clear failed')
    }
    const snapshot = this.queueSnapshot(sessionId, agent)
    if (snapshot !== undefined) this.publishQueueUpdate(sessionId, agent, { source: 'queue.clear' })
    return {
      accepted: true,
      sessionId,
      cleared,
      ...(snapshot === undefined ? {} : { queue: snapshot }),
    }
  }

  /** Collect the current subagent snapshot for resync. */
  async collectSubagentResyncEntries(sessionFilter) {
    const entries = new Map()
    for (const record of this.subagents.values()) {
      if (sessionFilter !== undefined
        && !sessionFilter.has(record.sessionId)
        && !sessionFilter.has(record.parentSessionId)
        && !sessionFilter.has(record.rootSessionId)) continue
      entries.set(record.sessionId, { ...record, capabilities: subagentCapabilities(this.ctx, record) })
    }
    const service = safeGet(this.ctx, 'subagents')
    if (service !== undefined && typeof service.listDescendants === 'function') {
      const roots = sessionFilter !== undefined
        ? [...sessionFilter]
        : liveSessionIds(this.ctx)
      for (const root of roots) {
        try {
          const rows = await service.listDescendants(root)
          for (const row of Array.isArray(rows) ? rows : []) {
            if (!isRecord(row) || row.kind === 'diagnostic') continue
            const id = typeof row.id === 'string' ? row.id : undefined
            if (id === undefined || id === '') continue
            const existing = entries.get(id) ?? this.subagents.get(id) ?? { sessionId: id, childSessionId: id }
            const record = {
              ...existing,
              parentSessionId: existing.parentSessionId ?? row.parentId ?? root,
              rootSessionId: existing.rootSessionId ?? resolveRootSessionId(this.ctx, root),
              ...(existing.mode === undefined && typeof row.mode === 'string'
                ? { mode: this.normalizeSubagentMode(row.mode) }
                : {}),
              ...(existing.label === undefined && typeof row.label === 'string' ? { label: row.label } : {}),
              ...(existing.name === undefined && typeof row.name === 'string' ? { name: row.name } : {}),
              ...(existing.path === undefined && typeof row.path === 'string' ? { path: row.path } : {}),
              state: existing.state ?? 'unknown',
              updatedAt: existing.updatedAt ?? Date.now(),
            }
            record.description = record.description
              ?? record.label
              ?? record.name
              ?? `${record.provider ?? 'subagent'} task`
            record.capabilities = subagentCapabilities(this.ctx, record)
            entries.set(id, record)
          }
        } catch {
          // Best-effort tree snapshot; in-memory lifecycle records remain.
        }
      }
    }
    return [...entries.values()]
  }

  /** Collect the current compaction snapshot list for resync. */
  async collectCompactionResyncSnapshots(sessionFilter) {
    const ids = new Set()
    if (sessionFilter !== undefined) {
      for (const id of sessionFilter) ids.add(id)
    } else {
      for (const id of liveSessionIds(this.ctx)) ids.add(id)
      for (const id of this.compactions.keys()) ids.add(id)
    }
    const snapshots = []
    for (const sessionId of ids) {
      try {
        const snapshot = await this.readSessionSnapshot(sessionId, 'resync')
        const folded = this.foldCompactionFromEvents(sessionId, snapshot.events)
        if (folded.compactionId !== null) snapshots.push(folded)
      } catch {
        // Sessions without readable history or without compaction stay silent.
      }
    }
    return snapshots
  }

  /** Handle resync for a reconnecting client (snapshot only; no journal replay). */
  async handleResync(params) {
    if (params !== undefined && !isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'resync params must be an object')
    }
    const options = params ?? {}
    let sessionsFilter
    if (options.sessions !== undefined) {
      if (!Array.isArray(options.sessions)
        || options.sessions.some(id => typeof id !== 'string' || id === '')) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'sessions must be an array of non-empty strings', {
          code: 'INVALID_PARAMS',
          field: 'sessions',
        })
      }
      if (!options.sessions.includes('*')) sessionsFilter = new Set(options.sessions)
    }
    let channelNames = ['subagents', 'compaction', 'session-meta', 'plan']
    if (options.channels !== undefined) {
      if (!Array.isArray(options.channels)
        || options.channels.some(channel => typeof channel !== 'string')) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'channels must be an array of strings', {
          code: 'INVALID_PARAMS',
          field: 'channels',
        })
      }
      const unsupported = options.channels.filter(channel => !RESYNC_CHANNELS.has(channel))
      if (unsupported.length > 0) {
        throw new RpcError(ERRORS.INVALID_PARAMS, `Unsupported resync channel(s): ${unsupported.join(', ')}`, {
          code: 'INVALID_PARAMS',
          supported: [...RESYNC_CHANNELS],
        })
      }
      channelNames = [...new Set(options.channels)]
    }
    const storageAvailable = (safeGet(this.ctx, 'sessionQuery') !== undefined
      && typeof safeGet(this.ctx, 'sessionQuery')?.listSessions === 'function')
      || (safeGet(this.ctx, 'sessions') !== undefined
        && typeof safeGet(this.ctx, 'sessions')?.list === 'function')
    if (!storageAvailable) {
      throw featureUnavailable('resync', ['sessions', 'sessionQuery'])
    }
    const channels = {}
    const cursors = {}
    if (channelNames.includes('session-meta')) {
      const sessions = await this.collectSessionSummaries({
        sessionIds: sessionsFilter === undefined ? undefined : [...sessionsFilter],
        includeSubagents: true,
        sort: true,
        skipMissing: true,
      })
      channels['session-meta'] = { sessions }
      for (const summary of sessions) {
        if (typeof summary.seq === 'number') cursors[summary.sessionId] = summary.seq
      }
    }
    if (channelNames.includes('subagents')) {
      channels.subagents = {
        entries: await this.collectSubagentResyncEntries(sessionsFilter),
      }
    }
    if (channelNames.includes('compaction')) {
      channels.compaction = {
        snapshots: await this.collectCompactionResyncSnapshots(sessionsFilter),
      }
    }
    if (channelNames.includes('plan')) {
      channels.plan = {
        states: this.collectPlanResyncStates(sessionsFilter),
      }
    }
    if (sessionsFilter !== undefined) {
      for (const sessionId of sessionsFilter) {
        if (cursors[sessionId] !== undefined) continue
        const live = getSession(this.ctx, sessionId)
        if (live !== undefined && typeof live.seq === 'number') {
          cursors[sessionId] = Math.max(0, live.seq - 1)
        }
      }
    }
    this.resyncSeq += 1
    return {
      resyncId: `rs-${this.resyncSeq}`,
      generatedAt: Date.now(),
      sessions: sessionsFilter === undefined ? ['*'] : [...sessionsFilter],
      channels,
      cursors,
      limits: {
        snapshotOnly: true,
        fullJournalReplay: false,
        assistantStreamBaseline: false,
      },
    }
  }

  /** Handle session/resync as a per-session snapshot plus feature state. */
  async handleSessionResync(params) {
    if (!isRecord(params)) {
      throw new RpcError(ERRORS.INVALID_PARAMS, 'session/resync params must be an object')
    }
    const sessionId = requiredString(params, 'sessionId')
    const afterSeq = optionalNonNegativeInteger(params, 'afterSeq')
    let requestedChannels
    if (params.channels !== undefined) {
      if (!Array.isArray(params.channels)
        || params.channels.some(channel => typeof channel !== 'string')) {
        throw new RpcError(ERRORS.INVALID_PARAMS, 'channels must be an array of strings', {
          code: 'INVALID_PARAMS',
          field: 'channels',
        })
      }
      const unsupported = params.channels.filter(channel => !RESYNC_CHANNELS.has(channel))
      if (unsupported.length > 0) {
        throw new RpcError(ERRORS.INVALID_PARAMS, `Unsupported resync channel(s): ${unsupported.join(', ')}`, {
          code: 'INVALID_PARAMS',
          supported: [...RESYNC_CHANNELS],
        })
      }
      requestedChannels = new Set(params.channels)
    }
    const snapshot = await this.readSessionSnapshot(sessionId, 'resync')
    const liveSession = getSession(this.ctx, sessionId)
    const agent = getAgent(this.ctx, sessionId)
    const projections = projectionValuesOf(this.ctx, liveSession)
    const titleSnapshot = titleSnapshotFor(this.ctx, liveSession, snapshot.events, projections)
    const archivedSet = archivedSessionSet(this.ctx)
    const metadata = buildSessionSummary({
      ctx: this.ctx,
      sessionId,
      header: snapshot.header,
      events: snapshot.events,
      live: snapshot.live || liveSession !== undefined,
      agent,
      running: agent?.status === 'running',
      titleSnapshot,
      archivedSet,
      seq: lastEventSeq(snapshot.events),
    })
    const events = afterSeq === undefined
      ? snapshot.events
      : snapshot.events.filter(event => typeof event?.seq === 'number' && event.seq > afterSeq)
    const result = {
      sessionId,
      header: snapshot.header,
      cursor: lastEventSeq(events) ?? lastEventSeq(snapshot.events) ?? -1,
      title: typeof titleSnapshot?.title === 'string' ? titleSnapshot.title : null,
      titleSnapshot: titleSnapshot ?? null,
      events,
      hasMore: false,
      metadata,
      limits: {
        snapshotOnly: true,
        fullJournalReplay: false,
        assistantStreamBaseline: false,
      },
      channels: {},
    }
    if (requestedChannels === undefined || requestedChannels.has('subagents')) {
      result.channels.subagents = {
        entries: await this.collectSubagentResyncEntries(new Set([sessionId])),
      }
    }
    if (requestedChannels === undefined || requestedChannels.has('compaction')) {
      result.channels.compaction = {
        snapshot: this.foldCompactionFromEvents(sessionId, snapshot.events),
      }
    }
    if (requestedChannels === undefined || requestedChannels.has('session-meta')) {
      result.channels['session-meta'] = { session: metadata }
    }
    if (requestedChannels === undefined || requestedChannels.has('plan')) {
      const folded = this.foldPlanStateFromEvents(snapshot.events)
      const planned = this.planStateForResync(sessionId, snapshot.events) ?? folded
      const normalized = this.normalizePlanState(planned) ?? { active: false }
      result.channels.plan = {
        state: {
          sessionId,
          active: normalized.active,
          ...(normalized.pending === true ? { pending: true } : {}),
        },
      }
      this.publishPlanUpdate(sessionId, { ...normalized, source: 'resync' })
    }
    return result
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
      for (const entry of [...this.activeBtw]) {
        try {
          entry.controller.abort()
        } catch {
          // Already aborted.
        }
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
