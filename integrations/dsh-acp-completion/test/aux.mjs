/**
 * Local auxiliary-query test for the DSH ACP-completion sideband plugin.
 *
 * Runs against a dependency-free mock Cordis ctx (no DSH process, no profile)
 * and covers recap.generate and btw.ask/btw.cancel: activity collection,
 * recap prompt/parse/fallback, side-question derived history and unresolved
 * tool-call splitting, side-thread history budgets, no-tools/no-write
 * requests, service absence, typed errors, cancellation, and stdout silence.
 *
 * Run with Node 22+: node integrations/dsh-acp-completion/test/aux.mjs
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

async function waitFor(predicate, label, timeoutMs = 2500) {
  const deadline = Date.now() + timeoutMs
  while (Date.now() < deadline) {
    if (predicate()) return
    await sleep(10)
  }
  throw new Error(`timed out waiting for ${label}`)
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

async function initializePeer(peer, token, requestedFeatures) {
  const response = await peer.request('initialize', {
    protocolVersion: 1,
    auth: { scheme: 'bearer', token },
    client: { name: 'crush-aux-smoke', version: '0.0.0' },
    ...(requestedFeatures === undefined ? {} : { requestedFeatures }),
  })
  assert.equal(Object.hasOwn(response, 'error'), false, `initialize failed: ${JSON.stringify(response.error)}`)
  return response.result
}

function assertRpcError(response, code, label) {
  assert.ok(response.error !== undefined, `${label}: expected error, got ${JSON.stringify(response.result)}`)
  assert.equal(response.error.code, code, `${label}: rpc code`)
  return response.error
}

function codedError(message, code) {
  const error = new Error(message)
  error.code = code
  return error
}

function textChunks(text) {
  const split = Math.ceil(text.length / 2)
  return [
    { type: 'block-start', index: 0, blockType: 'text' },
    { type: 'text-delta', index: 0, text: text.slice(0, split) },
    { type: 'text-delta', index: 0, text: text.slice(split) },
    { type: 'block-end', index: 0, block: { type: 'text', text } },
    { type: 'finish', reason: { kind: 'stop' } },
  ]
}

function createAuxMock(services = {}) {
  const calls = {
    streams: [],
    withInitiator: [],
    sessionWrites: [],
    mainOps: [],
    slowSignals: [],
  }
  const replies = []
  const state = {
    events: [],
    messages: [],
    requestHeader: undefined,
    selection: undefined,
    options: undefined,
  }
  const llm = {
    stream(options) {
      const record = { options, index: calls.streams.length }
      calls.streams.push(record)
      const reply = replies.shift()
      if (typeof reply === 'function') return reply(options, record)
      const chunks = reply ?? textChunks('default answer')
      return (async function* () {
        for (const chunk of chunks) yield chunk
      })()
    },
  }
  const session = {
    id: 'session-a',
    header: { id: 'session-a', createdAt: 1000, isSeeded: false },
    surface: { nodes: [7], replaceGeneration: 3 },
    snapshotEvents() {
      return state.events
    },
    deriveMessages() {
      return state.messages
    },
    requestHeader() {
      return state.requestHeader
    },
    append(...args) {
      calls.sessionWrites.push(['append', ...args])
      throw new Error('session.append must not be called by auxiliary queries')
    },
  }
  const agent = {
    id: 'session-a',
    session,
    options: { provider: 'option-provider', model: 'option-model' },
    model: {
      current() {
        return state.selection
      },
    },
    cancel(...args) {
      calls.mainOps.push(['cancel', ...args])
    },
    followup(...args) {
      calls.mainOps.push(['followup', ...args])
    },
    steer(...args) {
      calls.mainOps.push(['steer', ...args])
    },
    inject(...args) {
      calls.mainOps.push(['inject', ...args])
    },
    send(...args) {
      calls.mainOps.push(['send', ...args])
    },
  }
  const agentsMap = new Map([['session-a', agent]])
  const agentsService = {
    get(id) {
      return agentsMap.get(id)
    },
    list() {
      return [...agentsMap.values()]
    },
    withInitiator(target, operation) {
      calls.withInitiator.push({
        sessionId: target.session.id,
        header: target.session.header,
      })
      return operation()
    },
  }
  let mock
  const defaults = {
    acpAppStartup: { accepted: true },
    llm,
    agents: agentsService,
  }
  const merged = { ...defaults, ...services }
  for (const key of Object.keys(merged)) {
    if (merged[key] === undefined) delete merged[key]
  }
  mock = createMockCtx(merged)
  return {
    mock,
    llm,
    agent,
    session,
    state,
    calls,
    replies,
    pushReply(reply) {
      replies.push(reply)
    },
    pushSlowReply(marker) {
      replies.push(options => (async function* () {
        calls.slowSignals.push({ marker, signal: options.signal, options })
        await new Promise(resolve => {
          if (options.signal?.aborted) {
            resolve()
            return
          }
          options.signal?.addEventListener('abort', resolve, { once: true })
        })
        yield {
          type: 'finish',
          reason: { kind: 'aborted', failure: { message: 'aborted', code: 'ABORTED' } },
        }
      })())
    },
  }
}

function userEvent(text, seq = 0) {
  return {
    type: 'user/message',
    seq,
    time: seq + 1,
    data: { id: `u-${seq}`, role: 'user', content: [{ type: 'text', text }], source: { kind: 'user' } },
  }
}

function assistantEvent(text, seq = 0, extraBlocks = []) {
  return {
    type: 'assistant/message',
    seq,
    time: seq + 1,
    data: {
      turn: 1,
      step: 1,
      message: {
        id: `a-${seq}`,
        role: 'assistant',
        content: [...extraBlocks, { type: 'text', text }],
        source: { kind: 'model', provider: 'p', model: 'm' },
      },
      stream: [],
    },
  }
}

function makeConversationEvents() {
  const events = []
  let seq = 0
  for (let index = 0; index < 10; index += 1) {
    events.push(userEvent(`U${index}-text`, seq++))
    events.push({ type: 'tool/call', seq: seq++, time: seq, data: { callId: `call-${index}`, name: 'bash' } })
    events.push({
      type: 'notice',
      seq: seq++,
      time: seq,
      data: { message: `chrome-${index}` },
    })
    events.push(assistantEvent(`A${index}-text`, seq++))
  }
  // Chrome-only rows must not count as recent activity.
  events.push({
    type: 'user/message',
    seq: seq++,
    time: seq,
    data: { id: 'img', role: 'user', content: [{ type: 'image', attachment: { attachmentId: 'img-1' } }], source: { kind: 'user' } },
  })
  events.push({
    type: 'assistant/message',
    seq: seq++,
    time: seq,
    data: {
      turn: 1,
      step: 1,
      message: {
        id: 'reason-only',
        role: 'assistant',
        content: [{ type: 'reasoning', text: 'hidden' }],
        source: { kind: 'model', provider: 'p', model: 'm' },
      },
      stream: [],
    },
  })
  return events
}

async function runMainScenario(root) {
  const socketPath = path.join(root, 'aux.sock')
  const discoveryFile = path.join(root, 'aux-discovery.json')
  const token = 'aux-main-token'
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
    return true
  }
  const feature = createAuxMock()
  const { mock, session, agent, state, calls } = feature
  const peers = []
  try {
    apply(mock.ctx, { socketPath, discoveryFile, token })
    const discovery = await waitForDiscovery(discoveryFile)
    assert.equal((await stat(socketPath)).mode & 0o777, 0o600)
    assert.equal((await stat(discoveryFile)).mode & 0o777, 0o600)
    const peer = await connectPeer(discovery)
    peers.push(peer)
    const initialized = await initializePeer(peer, token)
    assert.equal(initialized.features.recap.state, 'ready')
    assert.equal(initialized.features.recap.servicesAvailable, true)
    assert.deepEqual(initialized.features.recap.methods, ['recap.generate'])
    assert.deepEqual(initialized.features.recap.services, ['llm', 'agents'])
    assert.equal(initialized.features.btw.state, 'ready')
    assert.equal(initialized.features.btw.servicesAvailable, true)
    assert.deepEqual(initialized.features.btw.methods, ['btw.ask', 'btw.cancel'])
    assert.deepEqual(initialized.features.btw.services, ['llm', 'agents'])
    assert.deepEqual(initialized.negotiatedFeatures.slice(-3), ['recap', 'btw', 'session-cut'])

    // ── recap.generate: activity selection, request shape, JSON parse ───────
    state.events = makeConversationEvents()
    state.messages = [
      {
        id: 'sys',
        role: 'system',
        content: [{ type: 'text', text: 'You are system.' }],
        source: { kind: 'system-prompt' },
      },
      { id: 'u0', role: 'user', content: [{ type: 'text', text: 'hello' }], source: { kind: 'user' } },
    ]
    state.requestHeader = {
      config: {
        provider: 'test-provider',
        model: 'test-model',
        reasoningEffort: 'high',
        temperature: 0.2,
        maxTokens: 321,
        stop: ['END'],
      },
    }
    const eventsSnapshot = JSON.stringify(state.events)
    feature.pushReply(textChunks('Sure:\n{"title":"Fix sideband","summary":"Added recap and btw features"}\nDone'))
    const recap = await peer.request('recap.generate', { sessionId: 'session-a', force: true })
    assert.equal(recap.error, undefined, `recap failed: ${JSON.stringify(recap.error)}`)
    assert.deepEqual(recap.result, { summary: 'Added recap and btw features', title: 'Fix sideband' })
    assert.equal(calls.streams.length, 1)
    const recapOptions = calls.streams[0].options
    assert.equal(recapOptions.provider, 'test-provider')
    assert.equal(recapOptions.model, 'test-model')
    assert.equal(recapOptions.reasoningEffort, 'high')
    assert.equal(recapOptions.temperature, 0.2)
    assert.equal(recapOptions.maxTokens, 321)
    assert.deepEqual(recapOptions.stop, ['END'])
    assert.equal(recapOptions.sessionId, 'session-a')
    assert.equal(recapOptions.system, 'You are system.')
    assert.equal(Object.hasOwn(recapOptions, 'tools'), false)
    assert.equal(recapOptions.toolHistory, undefined)
    assert.equal(recapOptions.purpose, undefined)
    assert.equal(recapOptions.messages.length, 1)
    const recapMessage = recapOptions.messages[0]
    assert.equal(recapMessage.role, 'user')
    assert.equal(typeof recapMessage.id, 'string')
    assert.equal(Object.isFrozen(recapMessage), true)
    assert.equal(recapMessage.content.length, 1)
    assert.equal(recapMessage.content[0].type, 'text')
    assert.deepEqual(recapMessage.source, { kind: 'dsh-tui-recap' })
    const recapPrompt = recapMessage.content[0].text
    assert.ok(recapPrompt.startsWith('Create a compact session recap from the activity excerpt below.\n'))
    assert.ok(recapPrompt.includes('Return one JSON object with two string fields:'))
    assert.ok(recapPrompt.includes('\n\nActivity excerpt:\n'))
    assert.ok(recapPrompt.includes('user: U4-text'))
    assert.ok(recapPrompt.includes('assistant: A9-text'))
    assert.ok(!recapPrompt.includes('U3-text'), 'activity must keep only the last 6 exchanges')
    assert.ok(!recapPrompt.includes('A3-text'), 'activity must keep only the last 6 exchanges')
    assert.ok(recapPrompt.indexOf('user: U4-text') < recapPrompt.indexOf('assistant: A4-text'))
    assert.ok(recapPrompt.indexOf('assistant: A4-text') < recapPrompt.indexOf('user: U9-text'))
    assert.ok(recapPrompt.indexOf('user: U9-text') < recapPrompt.indexOf('assistant: A9-text'))
    assert.ok(!recapPrompt.includes('chrome-'), 'tool/chrome rows are skipped')
    assert.equal(JSON.stringify(state.events), eventsSnapshot)
    assert.equal(calls.sessionWrites.length, 0)
    assert.equal(calls.mainOps.length, 0)

    // Raw-text fallback, missing summary fallback, empty title omitted.
    feature.pushReply(textChunks('Plain summary only'))
    const recapRaw = await peer.request('recap.generate', { sessionId: 'session-a' })
    assert.deepEqual(recapRaw.result, { summary: 'Plain summary only' })
    assert.equal(Object.hasOwn(recapRaw.result, 'title'), false)

    feature.pushReply(textChunks('{"title":"Only title"}'))
    const recapNoSummary = await peer.request('recap.generate', { sessionId: 'session-a' })
    assert.deepEqual(recapNoSummary.result, { summary: '{"title":"Only title"}' })
    assert.equal(Object.hasOwn(recapNoSummary.result, 'title'), false)

    feature.pushReply(textChunks('{"title":"  ","summary":"  trimmed summary  "}'))
    const recapNoTitle = await peer.request('recap.generate', { sessionId: 'session-a' })
    assert.deepEqual(recapNoTitle.result, { summary: 'trimmed summary' })
    assert.equal(Object.hasOwn(recapNoTitle.result, 'title'), false)

    // Agent model-selection fallback when no request header is recorded yet.
    state.requestHeader = undefined
    state.selection = { provider: 'selected-provider', model: 'selected-model', reasoningEffort: 'low' }
    feature.pushReply(textChunks('{"title":"Selection","summary":"Uses selection"}'))
    const recapSelection = await peer.request('recap.generate', { sessionId: 'session-a' })
    assert.deepEqual(recapSelection.result, { summary: 'Uses selection', title: 'Selection' })
    const selectionOptions = calls.streams.at(-1).options
    assert.equal(selectionOptions.provider, 'selected-provider')
    assert.equal(selectionOptions.model, 'selected-model')
    assert.equal(Object.hasOwn(selectionOptions, 'reasoningEffort'), false)
    assert.equal(selectionOptions.system, 'You are system.')
    state.requestHeader = {
      config: {
        provider: 'test-provider',
        model: 'test-model',
        reasoningEffort: 'high',
        temperature: 0.2,
        maxTokens: 321,
        stop: ['END'],
      },
    }
    state.selection = undefined

    // Recap 6000-char newest-first budget.
    state.events = [
      userEvent('old-marker', 0),
      assistantEvent('H'.repeat(7000), 1),
      userEvent('new-question', 2),
      assistantEvent('new-answer', 3),
    ]
    feature.pushReply(textChunks('{"summary":"budgeted"}'))
    const recapBudget = await peer.request('recap.generate', { sessionId: 'session-a' })
    assert.deepEqual(recapBudget.result, { summary: 'budgeted' })
    const budgetPrompt = calls.streams.at(-1).options.messages[0].content[0].text
    assert.ok(budgetPrompt.includes(`assistant: ${'H'.repeat(5961)}\nuser: new-question\nassistant: new-answer`))
    assert.ok(!budgetPrompt.includes('H'.repeat(5962)))
    assert.ok(!budgetPrompt.includes('old-marker'))

    // No-activity recap returns a typed error and never calls the model.
    state.events = [
      { type: 'tool/call', seq: 0, time: 1, data: { callId: 'call-1', name: 'bash' } },
      {
        type: 'user/message',
        seq: 1,
        time: 2,
        data: { role: 'user', content: [{ type: 'image', attachment: { attachmentId: 'img' } }] },
      },
      {
        type: 'assistant/message',
        seq: 2,
        time: 3,
        data: {
          message: {
            role: 'assistant',
            content: [{ type: 'reasoning', text: 'only thinking' }],
          },
        },
      },
    ]
    const streamsBeforeNoActivity = calls.streams.length
    const noActivity = await peer.request('recap.generate', { sessionId: 'session-a' })
    const noActivityError = assertRpcError(noActivity, -32007, 'recap no activity')
    assert.equal(noActivityError.data?.code, 'RECAP_NO_ACTIVITY')
    assert.equal(noActivityError.message, 'No recent activity to recap.')
    assert.equal(calls.streams.length, streamsBeforeNoActivity)

    // Restore valid activity for the remaining recap error/cancellation cases.
    state.events = makeConversationEvents()

    // Empty answer, finish error, stream throw, invalid params, absent session.
    feature.pushReply([
      { type: 'block-start', index: 0, blockType: 'reasoning' },
      { type: 'reasoning-delta', index: 0, text: 'thinking only' },
      { type: 'finish', reason: { kind: 'stop' } },
    ])
    const emptyRecap = await peer.request('recap.generate', { sessionId: 'session-a' })
    const emptyRecapError = assertRpcError(emptyRecap, -32603, 'recap empty answer')
    assert.equal(emptyRecapError.data?.code, 'EMPTY_RESPONSE')
    assert.equal(emptyRecapError.message, 'No response received')

    feature.pushReply([
      { type: 'finish', reason: { kind: 'error', failure: { message: 'upstream rate limit', code: 'RATE_LIMIT' } } },
    ])
    const failedRecap = await peer.request('recap.generate', { sessionId: 'session-a' })
    const failedRecapError = assertRpcError(failedRecap, -32603, 'recap finish error')
    assert.equal(failedRecapError.data?.code, 'RATE_LIMIT')
    assert.equal(failedRecapError.message, 'upstream rate limit')

    feature.pushReply(() => {
      return (async function* () {
        throw codedError('stream exploded', 'STREAM_CLOSED')
      })()
    })
    const thrownRecap = await peer.request('recap.generate', { sessionId: 'session-a' })
    const thrownRecapError = assertRpcError(thrownRecap, -32603, 'recap stream throw')
    assert.equal(thrownRecapError.data?.code, 'STREAM_CLOSED')
    assert.equal(thrownRecapError.message, 'stream exploded')

    const invalidForce = await peer.request('recap.generate', { sessionId: 'session-a', force: 'yes' })
    const invalidForceError = assertRpcError(invalidForce, -32602, 'recap invalid force')
    assert.equal(invalidForceError.data?.code, 'INVALID_PARAMS')
    assert.equal(invalidForceError.data?.field, 'force')
    const missingSessionId = await peer.request('recap.generate', {})
    const missingSessionIdError = assertRpcError(missingSessionId, -32602, 'recap missing sessionId')
    assert.equal(missingSessionIdError.data?.field, 'sessionId')
    const nonObjectParams = await peer.request('recap.generate', [])
    assertRpcError(nonObjectParams, -32602, 'recap non-object params')
    const absentSession = await peer.request('recap.generate', { sessionId: 'missing-session' })
    const absentSessionError = assertRpcError(absentSession, -32005, 'recap absent session')
    assert.equal(absentSessionError.data?.code, 'SESSION_NOT_LIVE')
    assert.equal(absentSessionError.data?.sessionId, 'missing-session')

    // recap $/cancel_request aborts the request and returns CANCELLED.
    const streamCountBeforeCancel = calls.streams.length
    feature.pushSlowReply('recap-cancel')
    const slowRecap = peer.startRequest('recap.generate', { sessionId: 'session-a' })
    await waitFor(() => calls.slowSignals.some(entry => entry.marker === 'recap-cancel'), 'recap stream start')
    const slowRecapEntry = calls.slowSignals.find(entry => entry.marker === 'recap-cancel')
    await peer.notify('$/cancel_request', { id: slowRecap.id })
    const cancelledRecap = await slowRecap.response
    const cancelledRecapError = assertRpcError(cancelledRecap, -32006, 'recap cancelled')
    assert.equal(cancelledRecapError.data?.code, 'CANCELLED')
    assert.equal(slowRecapEntry.signal.aborted, true)
    assert.equal(calls.streams.length, streamCountBeforeCancel + 1)
    assert.equal(calls.sessionWrites.length, 0)

    // ── btw.ask: derived history, unresolved tool-call split, answer ────────
    state.events = [
      { type: 'turn/start', seq: 0, time: 1, data: { turn: 1 } },
      {
        type: 'assistant/message',
        seq: 1,
        time: 2,
        data: {
          turn: 1,
          step: 1,
          message: {
            id: 'a-calls',
            role: 'assistant',
            content: [
              { type: 'tool-call', id: 'call_open', name: 'bash', arguments: '{"command":"sleep 10"}\n  --flag' },
              { type: 'tool-call', id: 'call_closed', name: 'read', arguments: '{}' },
            ],
            source: { kind: 'model', provider: 'p', model: 'm' },
          },
          stream: [],
        },
      },
      {
        type: 'tool/result',
        seq: 2,
        time: 3,
        data: {
          turn: 1,
          step: 1,
          message: {
            id: 'tr-closed',
            role: 'tool',
            toolCallId: 'call_closed',
            content: [{ type: 'text', text: 'done' }],
            source: { kind: 'tool', callId: 'call_closed' },
          },
        },
      },
    ]
    state.messages = [
      {
        id: 'sys',
        role: 'system',
        content: [{ type: 'text', text: 'SYS PROMPT' }],
        source: { kind: 'system-prompt' },
      },
      { id: 'u0', role: 'user', content: [{ type: 'text', text: 'main q' }], source: { kind: 'user' } },
      {
        id: 'a1',
        role: 'assistant',
        content: [
          { type: 'tool-call', id: 'call_open', name: 'bash', arguments: '{"command":"sleep 10"}\n  --flag' },
          { type: 'tool-call', id: 'call_closed', name: 'read', arguments: '{}' },
          { type: 'text', text: 'checking' },
        ],
        source: { kind: 'model', provider: 'p', model: 'm' },
      },
      {
        id: 'a2',
        role: 'assistant',
        content: [{ type: 'tool-call', id: 'call_only', name: 'other', arguments: '{}' }],
        source: { kind: 'model', provider: 'p', model: 'm' },
      },
      {
        id: 't1',
        role: 'tool',
        toolCallId: 'call_closed',
        content: [{ type: 'text', text: 'done' }],
        source: { kind: 'tool', callId: 'call_closed' },
      },
    ]
    const btwEventsSnapshot = JSON.stringify(state.events)
    const btwMessagesSnapshot = JSON.stringify(state.messages)
    feature.pushReply([
      { type: 'block-start', index: 0, blockType: 'text' },
      { type: 'text-delta', index: 0, text: 'Part one ' },
      { type: 'block-start', index: 1, blockType: 'reasoning' },
      { type: 'reasoning-delta', index: 1, text: 'hidden' },
      { type: 'block-end', index: 1, block: { type: 'reasoning', text: 'hidden' } },
      { type: 'text-delta', index: 2, text: 'part two' },
      { type: 'block-end', index: 2, block: { type: 'text', text: 'part two' } },
      { type: 'finish', reason: { kind: 'stop' } },
    ])
    const btw = await peer.request('btw.ask', { sessionId: 'session-a', question: '  What is happening?  ' })
    assert.equal(btw.error, undefined, `btw failed: ${JSON.stringify(btw.error)}`)
    assert.deepEqual(btw.result, { answer: 'Part one part two' })
    assert.equal(calls.streams.length, streamCountBeforeCancel + 2)
    const btwOptions = calls.streams.at(-1).options
    assert.equal(btwOptions.provider, 'test-provider')
    assert.equal(btwOptions.model, 'test-model')
    assert.equal(btwOptions.reasoningEffort, 'high')
    assert.equal(btwOptions.temperature, 0.2)
    assert.equal(btwOptions.maxTokens, 321)
    assert.deepEqual(btwOptions.stop, ['END'])
    assert.equal(btwOptions.sessionId, 'session-a')
    assert.equal(Object.hasOwn(btwOptions, 'system'), false)
    assert.equal(Object.hasOwn(btwOptions, 'tools'), false)
    assert.equal(btwOptions.messages.length, 5)
    assert.equal(btwOptions.messages[2].id, 'a1')
    assert.deepEqual(btwOptions.messages[2].content, [
      { type: 'tool-call', id: 'call_closed', name: 'read', arguments: '{}' },
      { type: 'text', text: 'checking' },
    ])
    assert.equal(btwOptions.messages.find(message => message.id === 'a2'), undefined)
    const btwMessage = btwOptions.messages.at(-1)
    assert.equal(btwMessage.role, 'user')
    assert.equal(Object.isFrozen(btwMessage), true)
    assert.deepEqual(btwMessage.source, { kind: 'dsh-tui-btw' })
    const btwPrompt = btwMessage.content[0].text
    assert.ok(btwPrompt.startsWith('<side-question-context>\n'))
    assert.ok(btwPrompt.includes('The main task is still executing these tool calls; their results are not available yet:\n- bash {"command":"sleep 10"} --flag\n</side-question-context>'))
    assert.ok(btwPrompt.endsWith('\n\nWhat is happening?'))
    assert.ok(!btwPrompt.includes('<side-thread-context>'))
    assert.equal(calls.withInitiator.length, 1)
    assert.equal(calls.withInitiator[0].sessionId, 'session-a-btw-3-7')
    assert.equal(calls.withInitiator[0].header.parentSession, 'session-a')
    assert.equal(calls.withInitiator[0].header.isSeeded, true)
    assert.equal(session.id, 'session-a')
    assert.equal(session.header.isSeeded, false)
    assert.equal(Object.hasOwn(session.header, 'parentSession'), false)
    assert.equal(JSON.stringify(state.events), btwEventsSnapshot)
    assert.equal(JSON.stringify(state.messages), btwMessagesSnapshot)
    assert.equal(calls.sessionWrites.length, 0)
    assert.equal(calls.mainOps.length, 0)

    // Long pending tool arguments collapse to one line and clip at 400 chars.
    state.events = [
      {
        type: 'assistant/message',
        seq: 0,
        time: 1,
        data: {
          message: {
            role: 'assistant',
            content: [{ type: 'tool-call', id: 'call-long', name: 'write', arguments: `{\n "data": "${'x'.repeat(500)}"\n}` }],
            source: { kind: 'model', provider: 'p', model: 'm' },
          },
        },
      },
    ]
    state.messages = [{
      id: 'a-long',
      role: 'assistant',
      content: [{ type: 'tool-call', id: 'call-long', name: 'write', arguments: `{\n "data": "${'x'.repeat(500)}"\n}` }],
      source: { kind: 'model', provider: 'p', model: 'm' },
    }]
    feature.pushReply(textChunks('clipped'))
    const btwClipped = await peer.request('btw.ask', { sessionId: 'session-a', question: 'Long args?' })
    assert.deepEqual(btwClipped.result, { answer: 'clipped' })
    const clippedPrompt = calls.streams.at(-1).options.messages.at(-1).content[0].text
    const pendingLine = clippedPrompt.split('\n').find(line => line.startsWith('- write '))
    assert.ok(pendingLine !== undefined)
    assert.ok(!pendingLine.includes('\n'))
    const clippedArgs = pendingLine.slice('- write '.length)
    assert.equal(clippedArgs.length, 401, 'clipped args keep 400 code units plus ellipsis')
    assert.ok(clippedArgs.endsWith('…'))
    assert.ok(!btwClipped.result.answer.includes('hidden'))

    // ── btw follow-up history: window, omitted count, budgets/clipping ──────
    state.events = []
    state.messages = []
    feature.pushReply(textChunks('followup answer'))
    const history = Array.from({ length: 6 }, (_, index) => ({
      question: `q${index}`,
      answer: `a${index}`,
    }))
    const followup = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'follow-up question',
      history,
    })
    assert.deepEqual(followup.result, { answer: 'followup answer' })
    const followupPrompt = calls.streams.at(-1).options.messages.at(-1).content[0].text
    assert.ok(followupPrompt.includes('<side-thread-context>'))
    assert.ok(followupPrompt.includes('2 earlier pair(s) of this thread are omitted here to stay within the context budget.'))
    assert.ok(followupPrompt.includes('<side-thread-pair n="1">\nQ: q2\nA: a2\n</side-thread-pair>'))
    assert.ok(followupPrompt.includes('<side-thread-pair n="4">\nQ: q5\nA: a5\n</side-thread-pair>'))
    assert.ok(!followupPrompt.includes('Q: q0'))
    assert.ok(!followupPrompt.includes('Q: q1'))
    assert.ok(followupPrompt.endsWith('\n\nfollow-up question'))
    const followupOptions = calls.streams.at(-1).options
    assert.equal(followupOptions.messages.length, 1)
    assert.equal(Object.hasOwn(followupOptions, 'system'), false)
    assert.equal(JSON.stringify(history), JSON.stringify(Array.from({ length: 6 }, (_, index) => ({
      question: `q${index}`,
      answer: `a${index}`,
    }))), 'history input must not be mutated')

    feature.pushReply(textChunks('clipped history'))
    const clippedHistory = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'Big answer?',
      history: [{ question: 'big', answer: 'Y'.repeat(9000) }],
    })
    assert.deepEqual(clippedHistory.result, { answer: 'clipped history' })
    const clippedHistoryPrompt = calls.streams.at(-1).options.messages.at(-1).content[0].text
    assert.ok(clippedHistoryPrompt.includes(`A: ${'Y'.repeat(8000)}…`))
    assert.ok(!clippedHistoryPrompt.includes('Y'.repeat(8002)))
    assert.ok(!clippedHistoryPrompt.includes('earlier pair(s)'))

    const budgetedHistory = Array.from({ length: 5 }, (_, index) => ({
      question: `question-${index}`,
      answer: `a${index}${'Z'.repeat(6998)}`,
    }))
    feature.pushReply(textChunks('budgeted history'))
    const budgeted = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'Budget?',
      history: budgetedHistory,
    })
    assert.deepEqual(budgeted.result, { answer: 'budgeted history' })
    const budgetedPrompt = calls.streams.at(-1).options.messages.at(-1).content[0].text
    assert.ok(budgetedPrompt.includes('2 earlier pair(s) of this thread are omitted here to stay within the context budget.'))
    assert.ok(budgetedPrompt.includes('Q: question-2'))
    assert.ok(budgetedPrompt.includes('Q: question-4'))
    assert.ok(!budgetedPrompt.includes('Q: question-0'))
    assert.ok(!budgetedPrompt.includes('Q: question-1'))

    // ── btw.cancel by requestId / session and $/cancel_request by RPC id ────
    state.events = []
    state.messages = []
    const streamsBeforeBtwCancel = calls.streams.length
    feature.pushSlowReply('btw-1')
    const ask1 = peer.startRequest('btw.ask', {
      sessionId: 'session-a',
      question: 'First slow?',
      requestId: 'req-1',
    })
    feature.pushSlowReply('btw-2')
    const ask2 = peer.startRequest('btw.ask', {
      sessionId: 'session-a',
      question: 'Second slow?',
      requestId: 'req-2',
    })
    await waitFor(
      () => calls.slowSignals.some(entry => entry.marker === 'btw-1')
        && calls.slowSignals.some(entry => entry.marker === 'btw-2'),
      'both btw streams start',
    )
    assert.equal(calls.streams.length, streamsBeforeBtwCancel + 2)
    const cancelOne = await peer.request('btw.cancel', { sessionId: 'session-a', requestId: 'req-1' })
    assert.deepEqual(cancelOne.result, { cancelled: true, count: 1 })
    const ask1Error = assertRpcError(await ask1.response, -32006, 'btw ask1 cancelled')
    assert.equal(ask1Error.data?.code, 'CANCELLED')
    const btw1Signal = calls.slowSignals.find(entry => entry.marker === 'btw-1').signal
    const btw2Signal = calls.slowSignals.find(entry => entry.marker === 'btw-2').signal
    assert.equal(btw1Signal.aborted, true)
    assert.equal(btw2Signal.aborted, false)
    assert.equal(peer.messages.some(message => message.id === ask2.id), false)
    const cancelUnknown = await peer.request('btw.cancel', { sessionId: 'session-a', requestId: 'missing' })
    assert.deepEqual(cancelUnknown.result, { cancelled: false, count: 0 })
    const cancelAll = await peer.request('btw.cancel', { sessionId: 'session-a' })
    assert.deepEqual(cancelAll.result, { cancelled: true, count: 1 })
    const ask2Error = assertRpcError(await ask2.response, -32006, 'btw ask2 cancelled')
    assert.equal(ask2Error.data?.code, 'CANCELLED')
    assert.equal(btw2Signal.aborted, true)
    assert.deepEqual((await peer.request('btw.cancel', { sessionId: 'session-a' })).result, {
      cancelled: false,
      count: 0,
    })

    feature.pushSlowReply('btw-rpc-cancel')
    const askRpc = peer.startRequest('btw.ask', {
      sessionId: 'session-a',
      question: 'Cancel by RPC id?',
      requestId: 'req-rpc',
    })
    await waitFor(() => calls.slowSignals.some(entry => entry.marker === 'btw-rpc-cancel'), 'btw rpc-cancel start')
    await peer.notify('$/cancel_request', { id: askRpc.id })
    const askRpcError = assertRpcError(await askRpc.response, -32006, 'btw ask rpc cancelled')
    assert.equal(askRpcError.data?.code, 'CANCELLED')
    assert.deepEqual((await peer.request('btw.cancel', { sessionId: 'session-a' })).result, {
      cancelled: false,
      count: 0,
    })

    // ── btw errors: invalid params, empty answer, absent session ────────────
    const blankQuestion = await peer.request('btw.ask', { sessionId: 'session-a', question: '   ' })
    const blankQuestionError = assertRpcError(blankQuestion, -32602, 'btw blank question')
    assert.equal(blankQuestionError.data?.field, 'question')
    const missingBtwSession = await peer.request('btw.ask', { question: 'Why?' })
    assert.equal(assertRpcError(missingBtwSession, -32602, 'btw missing session').data?.field, 'sessionId')
    const badHistory = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'Why?',
      history: 'not-an-array',
    })
    assert.equal(assertRpcError(badHistory, -32602, 'btw bad history').data?.field, 'history')
    const badHistoryEntry = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'Why?',
      history: [{ question: 'q' }],
    })
    assert.equal(assertRpcError(badHistoryEntry, -32602, 'btw bad history entry').data?.field, 'history')
    const badRequestId = await peer.request('btw.ask', {
      sessionId: 'session-a',
      question: 'Why?',
      requestId: '',
    })
    assert.equal(assertRpcError(badRequestId, -32602, 'btw bad requestId').data?.field, 'requestId')
    const btwAbsentSession = await peer.request('btw.ask', { sessionId: 'missing-session', question: 'Why?' })
    const btwAbsentSessionError = assertRpcError(btwAbsentSession, -32005, 'btw absent session')
    assert.equal(btwAbsentSessionError.data?.code, 'SESSION_NOT_LIVE')
    const cancelMissingSessionId = await peer.request('btw.cancel', {})
    assert.equal(assertRpcError(cancelMissingSessionId, -32602, 'btw.cancel missing session').data?.field, 'sessionId')
    const cancelAbsentSession = await peer.request('btw.cancel', { sessionId: 'missing-session' })
    const cancelAbsentSessionError = assertRpcError(cancelAbsentSession, -32005, 'btw.cancel absent session')
    assert.equal(cancelAbsentSessionError.data?.code, 'SESSION_NOT_LIVE')
    const cancelBadRequestId = await peer.request('btw.cancel', { sessionId: 'session-a', requestId: 5 })
    assert.equal(assertRpcError(cancelBadRequestId, -32602, 'btw.cancel bad requestId').data?.field, 'requestId')

    feature.pushReply([
      { type: 'block-start', index: 0, blockType: 'text' },
      { type: 'text-delta', index: 0, text: '   ' },
      { type: 'finish', reason: { kind: 'stop' } },
    ])
    const emptyBtw = await peer.request('btw.ask', { sessionId: 'session-a', question: 'Empty?' })
    const emptyBtwError = assertRpcError(emptyBtw, -32603, 'btw empty answer')
    assert.equal(emptyBtwError.data?.code, 'EMPTY_RESPONSE')
    assert.equal(emptyBtwError.message, 'No response received')

    feature.pushReply([
      { type: 'finish', reason: { kind: 'error', failure: { message: 'upstream failure', code: 'AUTH' } } },
    ])
    const failedBtw = await peer.request('btw.ask', { sessionId: 'session-a', question: 'Fail?' })
    const failedBtwError = assertRpcError(failedBtw, -32603, 'btw finish error')
    assert.equal(failedBtwError.data?.code, 'AUTH')
    assert.equal(failedBtwError.message, 'upstream failure')

    assert.equal(calls.sessionWrites.length, 0)
    assert.equal(calls.mainOps.length, 0)
    assert.equal(agent.id, 'session-a')

    await mock.dispose()
    for (const event of [
      'agent/assistant-stream', 'session/event', 'llm/stream',
      'user-questions/request', 'approval/request',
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

async function runUnavailableScenario(root, name, buildServices, expectedServices) {
  const socketPath = path.join(root, `aux-${name}.sock`)
  const discoveryFile = path.join(root, `aux-${name}-discovery.json`)
  const token = `aux-${name}-token`
  let capturedStdout = ''
  const originalWrite = process.stdout.write
  process.stdout.write = function (chunk) {
    capturedStdout += String(chunk)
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
    assert.equal(initialized.features.recap.state, 'ready')
    assert.equal(initialized.features.recap.servicesAvailable, false, `${name} recap servicesAvailable`)
    assert.equal(initialized.features.btw.state, 'ready')
    assert.equal(initialized.features.btw.servicesAvailable, false, `${name} btw servicesAvailable`)

    const cases = [
      ['recap.generate', { sessionId: 'session-a' }, 'recap'],
      ['btw.ask', { sessionId: 'session-a', question: 'Why?' }, 'btw'],
      ['btw.cancel', { sessionId: 'session-a' }, 'btw'],
    ]
    for (const [method, params, featureName] of cases) {
      const response = await peer.request(method, params)
      const error = assertRpcError(response, -32003, `${name} ${method} unavailable`)
      assert.equal(error.data?.code, 'FEATURE_UNAVAILABLE', `${name} ${method} code`)
      assert.equal(error.data?.feature, featureName, `${name} ${method} feature`)
      assert.deepEqual(error.data?.services, expectedServices, `${name} ${method} services`)
      assert.equal(error.message, `Feature unavailable: ${featureName}`)
    }
    await mock.dispose()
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

const root = await mkdtemp(path.join(os.tmpdir(), 'dsh-acp-completion-aux-'))
try {
  await runMainScenario(root)
  await runUnavailableScenario(root, 'no-llm', () => ({
    acpAppStartup: { accepted: true },
    agents: { get: () => undefined, list: () => [] },
  }), ['llm'])
  await runUnavailableScenario(root, 'llm-no-stream', () => ({
    acpAppStartup: { accepted: true },
    llm: {},
    agents: { get: () => undefined, list: () => [] },
  }), ['llm'])
  await runUnavailableScenario(root, 'no-agents', () => ({
    acpAppStartup: { accepted: true },
    llm: { stream() { throw new Error('must not stream') } },
  }), ['agents'])
  await runUnavailableScenario(root, 'no-services', () => ({
    acpAppStartup: { accepted: true },
  }), ['llm', 'agents'])
  console.log('dsh-acp-completion aux: PASS (recap activity/prompt/parse/errors/cancel, btw history/split/tools/cancel, services, cleanup, stdout silent)')
} finally {
  await rm(root, { recursive: true, force: true })
}
