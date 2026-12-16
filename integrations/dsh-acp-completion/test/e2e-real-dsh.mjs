#!/usr/bin/env node
/**
 * Real-DSH end-to-end test for the ACP-completion sideband bundle.
 *
 * Creates an isolated DSH_HOME/profile (base + acp-app + this bundle + a
 * test-only probe bundle that snapshots the live tool catalog), an isolated
 * XDG_RUNTIME_DIR, and a private HOME under the system temp directory,
 * checks `--dump-config` and `--help` gating, launches `dsh --profile acp`
 * over stdio, and drives both the ACP stdio channel and the sideband Unix
 * socket. It never reads or writes the user's real ~/.dsh profile, runtime
 * directory, or store.
 *
 * Requirements: Node 22+ and a local DSH 0.2.2-rc.5+ installation.
 * Usage:
 *   DSH_BIN=/path/to/dsh node integrations/dsh-acp-completion/test/e2e-real-dsh.mjs
 * Without DSH_BIN, `dsh` is resolved from PATH.
 */

import assert from 'node:assert/strict'
import { spawn, spawnSync } from 'node:child_process'
import { access, chmod, mkdir, mkdtemp, readFile, rm, stat, symlink, writeFile } from 'node:fs/promises'
import net from 'node:net'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const scriptDir = path.dirname(fileURLToPath(import.meta.url))
const bundleDir = path.resolve(scriptDir, '..')
const bundleName = '@local/dsh-acp-completion'
const dshBin = process.env.DSH_BIN || 'dsh'
const READY_FEATURES = [
  'streaming', 'session-events', 'resync', 'commands', 'user-questions',
  'permissions', 'subagents', 'compaction', 'goals', 'plan', 'sessions', 'queue', 'jobs',
  'recap', 'btw', 'session-cut',
]
const SERVICE_BACKED_READY = [
  'resync', 'commands', 'user-questions', 'permissions',
  'subagents', 'compaction', 'goals', 'plan', 'sessions', 'queue', 'jobs', 'recap', 'btw',
  'session-cut',
]
const PLANNED_FEATURES = []
const CHANNELS = [
  'stream', 'session', 'commands', 'user-questions', 'permissions', 'jobs',
  'subagents', 'compaction', 'session-meta', 'goals', 'queue', 'plan',
]

const delay = ms => new Promise(resolve => setTimeout(resolve, ms))

function timeout(ms, label) {
  let timer
  const promise = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(`timed out after ${ms}ms: ${label}`)), ms)
  })
  promise.catch(() => {})
  return { promise, cancel: () => clearTimeout(timer) }
}

async function waitFor(predicate, ms, label) {
  const deadline = Date.now() + ms
  for (;;) {
    const value = await predicate()
    if (value) return value
    if (Date.now() >= deadline) throw new Error(`timed out after ${ms}ms: ${label}`)
    await delay(50)
  }
}

async function readProbeNames(file) {
  try {
    const parsed = JSON.parse(await readFile(file, 'utf8'))
    return Array.isArray(parsed.names) ? parsed.names : []
  } catch {
    return []
  }
}

function lineSplitter(onLine) {
  let buffer = ''
  return {
    feed(chunk) {
      buffer += chunk
      for (;;) {
        const index = buffer.indexOf('\n')
        if (index < 0) return
        const line = buffer.slice(0, index).replace(/\r$/u, '')
        buffer = buffer.slice(index + 1)
        if (line !== '') onLine(line)
      }
    },
    flush() {
      const line = buffer.replace(/\r$/u, '')
      buffer = ''
      if (line !== '') onLine(line)
    },
  }
}

function createRpcPeer(writeLine) {
  let nextId = 1
  const pending = new Map()
  return {
    messages: [],
    request(method, params, timeoutMs = 15000) {
      const id = nextId++
      const line = JSON.stringify({ jsonrpc: '2.0', id, method, ...(params === undefined ? {} : { params }) })
      writeLine(line)
      const { promise: timer, cancel } = timeout(timeoutMs, `RPC ${method}`)
      const response = new Promise((resolve, reject) => {
        pending.set(id, { resolve, reject })
      })
      timer.then(() => {
        const entry = pending.get(id)
        if (entry !== undefined) {
          pending.delete(id)
          entry.reject(new Error(`timed out waiting for response to ${method}`))
        }
      }).catch(() => {})
      return response.finally(cancel)
    },
    handle(line) {
      let message
      try {
        message = JSON.parse(line)
      } catch {
        throw new Error(`non-JSON line on JSON-RPC channel: ${JSON.stringify(line)}`)
      }
      assert.equal(message.jsonrpc, '2.0', 'JSON-RPC frame has jsonrpc 2.0')
      this.messages.push(message)
      if (message.id !== undefined && pending.has(message.id)) {
        const entry = pending.get(message.id)
        pending.delete(message.id)
        entry.resolve(message)
      }
    },
  }
}

async function connectUnix(socketPath) {
  return await new Promise((resolve, reject) => {
    const socket = net.createConnection(socketPath)
    socket.once('connect', () => resolve(socket))
    socket.once('error', reject)
  })
}

function writeRpc(socket, line) {
  socket.write(`${line}\n`)
}

async function main() {
  const runDir = await mkdtemp(path.join(os.tmpdir(), 'dsh-sideband-e2e-'))
  const dshHome = path.join(runDir, 'dsh-home')
  const profileDir = path.join(dshHome, 'profiles', 'acp')
  const runtimeDir = path.join(runDir, 'run')
  const workspace = path.join(runDir, 'workspace')
  const envHome = path.join(runDir, 'home')
  const agentsHome = path.join(runDir, 'agents')
  const probeDir = path.join(runDir, 'ask-user-probe')
  const probeName = '@local/dsh-ask-user-probe'
  const probeHelpFile = path.join(runDir, 'help-tool-catalog.json')
  const probeFile = path.join(runDir, 'tool-catalog.json')
  const socketPath = path.join(runtimeDir, 'sideband.sock')
  const discoveryPath = path.join(runtimeDir, 'sideband.json')
  let child
  let socket
  let acpPeer
  let exited = false
  let exitPromise
  const stderrChunks = []

  try {
    await mkdir(workspace, { recursive: true })
    await mkdir(envHome, { recursive: true })
    await mkdir(agentsHome, { recursive: true })
    await mkdir(runtimeDir, { recursive: true, mode: 0o700 })
    await chmod(runtimeDir, 0o700)
    const localScope = path.join(profileDir, 'node_modules', '@local')
    await mkdir(localScope, { recursive: true })
    await mkdir(probeDir, { recursive: true })
    await writeFile(path.join(probeDir, 'package.json'), JSON.stringify({
      name: probeName,
      version: '0.0.0',
      private: true,
      type: 'module',
      main: './index.js',
      dsh: { bundle: { patch: './cordis.patch.yml' } },
    }, null, 2) + '\n')
    await writeFile(path.join(probeDir, 'cordis.patch.yml'), [
      '- insert:',
      '    - id: acp-completion-ask-user-probe',
      `      name: '${probeName}'`,
      '      inject: [tools]',
      '      config: {}',
      '',
    ].join('\n'))
    // Test-only bundle that snapshots the global tool catalog when tools change.
    await writeFile(path.join(probeDir, 'index.js'), [
      "import { renameSync, writeFileSync } from 'node:fs'",
      "export const name = 'acp-completion-ask-user-probe'",
      "export const inject = ['tools']",
      'export function apply(ctx) {',
      '  const target = process.env.DSH_ASK_USER_PROBE_FILE',
      '  if (!target) return',
      '  const write = () => {',
      '    try {',
      '      const names = ctx.tools.schemas().map(schema => schema.name).sort()',
      '      const temp = `${target}.${process.pid}.tmp`',
      '      writeFileSync(temp, JSON.stringify({ names }, null, 2) + "\\n")',
      '      renameSync(temp, target)',
      '    } catch {}',
      '  }',
      "  ctx.on('tools/change', write)",
      '  write()',
      '}',
      '',
    ].join('\n'))
    await symlink(bundleDir, path.join(localScope, 'dsh-acp-completion'))
    await symlink(probeDir, path.join(localScope, 'dsh-ask-user-probe'))
    await writeFile(path.join(profileDir, 'package.json'), JSON.stringify({
      name: 'dsh-profile-acp',
      private: true,
      dependencies: {
        [bundleName]: `file:${bundleDir}`,
        [probeName]: `file:${probeDir}`,
      },
      dsh: { profile: { bundles: ['@deepseek-ai/dsh-base', '@deepseek-ai/dsh-acp-app', bundleName, probeName] } },
    }, null, 2) + '\n')
    await writeFile(path.join(profileDir, 'cordis.yml'), '[]\n')
    await writeFile(path.join(profileDir, 'cordis.patch.yml'), '[]\n')
    await writeFile(path.join(profileDir, 'pnpm-workspace.yaml'), 'packages:\n  - .\n\nnodeLinker: hoisted\nautoInstallPeers: false\n')

    // Config dump exposes the ask-user row before any process starts.
    const baseEnv = {
      DSH_HOME: dshHome,
      XDG_RUNTIME_DIR: runtimeDir,
      DSH_AGENTS_HOME: agentsHome,
      DSH_SIDEBAND_SOCKET: socketPath,
      DSH_SIDEBAND_DISCOVERY: discoveryPath,
      HOME: envHome,
    }
    const dump = spawnSync(dshBin, ['--profile', 'acp', '--dump-config'], {
      cwd: workspace,
      env: { ...childEnv(baseEnv), DSH_ASK_USER_PROBE_FILE: probeHelpFile },
      encoding: 'utf8',
    })
    assert.equal(dump.error, undefined, `dump-config spawn failed: ${dump.error?.message}`)
    assert.equal(dump.status, 0, `dump-config exited ${dump.status}: ${dump.stderr}`)
    assert.equal(dump.stderr, '', `dump-config wrote stderr: ${dump.stderr}`)
    assert.match(
      dump.stdout,
      /- id: acp-completion-tool-ask-user\n {2}name: '@deepseek-ai\/dsh-tool-ask-user'\n {2}inject:\n {4}- acpAppStartup/u,
      'dump-config includes acp-completion-tool-ask-user row gated on acpAppStartup',
    )
    assert.equal(await access(probeHelpFile).then(() => true, () => false), false, 'dump-config activates no plugins')
    console.log('PASS --dump-config shows acp-completion-tool-ask-user row')

    // --help exits before acpAppStartup: no sideband and no ask_user_question.
    const help = spawnSync(dshBin, ['--profile', 'acp', '--help'], {
      cwd: workspace,
      env: { ...childEnv(baseEnv), DSH_ASK_USER_PROBE_FILE: probeHelpFile },
      encoding: 'utf8',
    })
    assert.equal(help.error, undefined, `--help spawn failed: ${help.error?.message}`)
    assert.equal(help.status, 0, `--help exited ${help.status}: ${help.stderr}`)
    assert.equal(help.stderr, '', `--help wrote stderr: ${help.stderr}`)
    assert.equal(await access(discoveryPath).then(() => true, () => false), false, '--help binds no sideband')
    const helpNames = await readProbeNames(probeHelpFile)
    assert.equal(helpNames.includes('ask_user_question'), false, '--help does not register ask_user_question')
    await rm(probeHelpFile, { force: true })
    console.log('PASS --help skips sideband and ask_user_question (acpAppStartup gate)')

    child = spawn(dshBin, ['--profile', 'acp'], {
      cwd: workspace,
      env: childEnv({
        ...baseEnv,
        DSH_ASK_USER_PROBE_FILE: probeFile,
      }),
      stdio: ['pipe', 'pipe', 'pipe'],
    })
    exitPromise = new Promise(resolve => {
      child.once('error', error => {
        exited = true
        stderrChunks.push(`spawn error (${dshBin}): ${error.message}\n`)
        resolve({ code: null, signal: null, error })
      })
      child.once('exit', (code, signal) => {
        exited = true
        resolve({ code, signal })
      })
    })
    child.stderr.setEncoding('utf8')
    child.stderr.on('data', chunk => stderrChunks.push(chunk))

    const acpLines = []
    const acpSplitter = lineSplitter(line => {
      acpLines.push(line)
      acpPeer.handle(line)
    })
    child.stdout.setEncoding('utf8')
    child.stdout.on('data', chunk => acpSplitter.feed(chunk))
    acpPeer = createRpcPeer(line => child.stdin.write(`${line}\n`))

    // ACP stdio initialize verifies the real ACP bridge starts and responds.
    const initResponse = await acpPeer.request('initialize', { protocolVersion: 1, clientCapabilities: {} })
    assert.equal(initResponse.error, undefined, `ACP initialize failed: ${JSON.stringify(initResponse.error)}`)
    assert.equal(initResponse.result.protocolVersion, 1)
    assert.equal(initResponse.result.agentInfo?.name, 'deepseek-harness-acp')
    console.log('PASS ACP stdio initialize (deepseek-harness-acp protocol 1)')

    // Discovery file appears after acpAppStartup activates the sideband row.
    await waitFor(async () => access(discoveryPath).then(() => true, () => false), 20000, 'sideband discovery file')
    const discoveryRaw = await readFile(discoveryPath, 'utf8')
    const discovery = JSON.parse(discoveryRaw)
    assert.equal(discovery.schemaVersion, 1)
    assert.equal(discovery.protocolVersion, 1)
    assert.equal(discovery.server?.name, bundleName)
    assert.equal(discovery.server?.version, '0.1.0')
    assert.equal(discovery.pid, child.pid)
    assert.equal(discovery.transport, 'unix')
    assert.equal(discovery.socketPath, socketPath)
    assert.equal(typeof discovery.token, 'string')
    assert.ok(discovery.token.length >= 32)
    assert.equal((await stat(discoveryPath)).mode & 0o777, 0o600, 'discovery file mode')
    assert.equal((await stat(socketPath)).mode & 0o777, 0o600, 'sideband socket mode')
    console.log(`PASS sideband discovery pid=${discovery.pid} transport=unix mode=0600`)

    // The mounted ask-user row registers the model-facing tool in the global
    // catalog once acpAppStartup activates it (no model request needed).
    const toolNames = await waitFor(
      async () => {
        const names = await readProbeNames(probeFile)
        return names.includes('ask_user_question') ? names : undefined
      },
      20000,
      'ask_user_question tool catalog',
    )
    assert.ok(toolNames.includes('ask_user_question'))
    assert.ok(toolNames.includes('exit_plan_mode'))
    console.log(`PASS ask_user_question registered in agent tool catalog (${toolNames.length} tools)`)

    // A wrong token is rejected and the connection closes.
    const wrongSocket = await connectUnix(socketPath)
    try {
      const wrongPeer = createRpcPeer(line => writeRpc(wrongSocket, line))
      const wrongSplitter = lineSplitter(line => wrongPeer.handle(line))
      wrongSocket.setEncoding('utf8')
      wrongSocket.on('data', chunk => wrongSplitter.feed(chunk))
      const closed = new Promise(resolve => wrongSocket.once('close', resolve))
      const wrong = await wrongPeer.request('initialize', {
        protocolVersion: 1,
        auth: { scheme: 'bearer', token: `${discovery.token}-wrong` },
      })
      assert.equal(wrong.error?.code, -32001)
      assert.equal(wrong.error?.data?.code, 'UNAUTHENTICATED')
      await Promise.race([closed, delay(2000)])
    } finally {
      wrongSocket.destroy()
    }
    console.log('PASS sideband rejects wrong bearer token (-32001 UNAUTHENTICATED)')

    socket = await connectUnix(socketPath)
    const sbMessages = []
    const sbRequests = []
    let sbId = 1
    const sbPending = new Map()
    const sbSplitter = lineSplitter(line => {
      let message
      try {
        message = JSON.parse(line)
      } catch {
        throw new Error(`non-JSON sideband line: ${JSON.stringify(line)}`)
      }
      assert.equal(message.jsonrpc, '2.0')
      sbMessages.push(message)
      if (message.id !== undefined && sbPending.has(message.id)) {
        const entry = sbPending.get(message.id)
        sbPending.delete(message.id)
        entry.resolve(message)
      } else if (message.id !== undefined) {
        sbRequests.push(message)
      }
    })
    socket.setEncoding('utf8')
    socket.on('data', chunk => sbSplitter.feed(chunk))
    const sbRequest = (method, params, timeoutMs = 10000) => {
      const id = sbId++
      socket.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, ...(params === undefined ? {} : { params }) })}\n`)
      const { promise: timer, cancel } = timeout(timeoutMs, `sideband ${method}`)
      const response = new Promise((resolve, reject) => sbPending.set(id, { resolve, reject }))
      const timeoutError = new Error(`timed out waiting for sideband ${method}`)
      timer.then(() => {
        if (sbPending.has(id)) {
          sbPending.delete(id)
          reject(timeoutError)
        }
      }).catch(() => {})
      return response.finally(cancel)
    }
    const sbResult = async (method, params) => {
      const message = await sbRequest(method, params)
      assert.equal(message.error, undefined, `${method} failed: ${JSON.stringify(message.error)}`)
      return message.result
    }

    // Handshake requesting every ready feature.
    const handshake = await sbRequest('initialize', {
      protocolVersion: 1,
      auth: { scheme: 'bearer', token: discovery.token },
      client: { name: 'crush-e2e', version: '0.1.0' },
      requestedFeatures: [...READY_FEATURES, ...PLANNED_FEATURES],
    })
    assert.equal(handshake.error, undefined, `sideband initialize failed: ${JSON.stringify(handshake.error)}`)
    const hello = handshake.result
    assert.equal(hello.protocolVersion, 1)
    assert.equal(hello.authenticated, true)
    assert.deepEqual(hello.server, { name: bundleName, version: '0.1.0' })
    assert.deepEqual(hello.negotiatedFeatures, READY_FEATURES)
    assert.equal(hello.limits.maxMessageBytes, 16 * 1024 * 1024)
    for (const name of READY_FEATURES) {
      assert.equal(hello.features[name]?.state, 'ready', `${name} state`)
      assert.ok(Array.isArray(hello.features[name]?.methods), `${name} methods`)
      if (SERVICE_BACKED_READY.includes(name)) {
        assert.ok(Array.isArray(hello.features[name].services), `${name} services`)
        assert.equal(typeof hello.features[name].servicesAvailable, 'boolean', `${name} servicesAvailable`)
        // The isolated ACP profile mounts every optional DSH service.
        assert.equal(hello.features[name].servicesAvailable, true, `${name} servicesAvailable`)
      }
    }
    for (const name of PLANNED_FEATURES) {
      assert.equal(hello.features[name]?.state, 'planned', `${name} state`)
      assert.equal(typeof hello.features[name]?.servicesAvailable, 'boolean', `${name} servicesAvailable`)
    }
    assert.deepEqual(hello.features.streaming.methods, ['assistant/stream'])
    assert.deepEqual(hello.features['session-events'].methods, ['session/event'])
    assert.deepEqual(hello.features.resync.methods, ['resync', 'session/resync'])
    assert.deepEqual(hello.features.resync.services, ['sessions', 'sessionQuery'])
    assert.deepEqual(hello.features.commands.methods, ['commands.list', 'commands.execute', 'commands/changed'])
    assert.deepEqual(hello.features.permissions.methods, [
      'permissions.catalog', 'permissions.current', 'permissions.set',
      'permissions/catalog-changed', 'permissions/changed', 'approval/request',
    ])
    assert.deepEqual(hello.features.subagents.methods, [
      'subagents.list', 'subagents.transcript', 'subagents.prompt',
      'subagents.interrupt', 'subagents/update',
    ])
    assert.deepEqual(hello.features.subagents.services, ['subagents', 'sessionQuery', 'sessions'])
    assert.deepEqual(hello.features.compaction.methods, [
      'compaction.summary', 'compaction/update', 'compaction/summaryChunk',
    ])
    assert.deepEqual(hello.features.compaction.services, ['compaction', 'sessionQuery'])
    assert.deepEqual(hello.features.goals.methods, [
      'goals.get', 'goals.control', 'goals/update', 'goals/activation',
    ])
    assert.deepEqual(hello.features.goals.services, ['goals'])
    assert.deepEqual(hello.features.plan.methods, ['plan.get', 'plan.set', 'plan/update'])
    assert.deepEqual(hello.features.plan.services, ['planMode'])
    assert.deepEqual(hello.features.sessions.methods, [
      'sessions.list', 'sessions.metadata', 'sessions.rename',
      'sessions.transcript', 'sessions/updated',
    ])
    assert.deepEqual(hello.features.sessions.services, ['sessions', 'sessionQuery', 'sessionTitle'])
    assert.deepEqual(hello.features.queue.methods, [
      'queue.list', 'queue.submit', 'queue.update', 'queue.clear', 'queue/updated',
    ])
    assert.deepEqual(hello.features.queue.services, ['agents', 'attachments'])
    assert.deepEqual(hello.features.jobs.methods, ['jobs.list', 'jobs.get', 'jobs.output', 'jobs.kill', 'jobs/event'])
    assert.deepEqual(hello.features.recap.methods, ['recap.generate'])
    assert.deepEqual(hello.features.recap.services, ['llm', 'agents'])
    assert.deepEqual(hello.features.btw.methods, ['btw.ask', 'btw.cancel'])
    assert.deepEqual(hello.features.btw.services, ['llm', 'agents'])
    assert.deepEqual(hello.features['session-cut'].methods, ['sessions.cut'])
    assert.deepEqual(hello.features['session-cut'].services, [
      'sessions', 'agents', 'sessionPersistence',
    ])
    console.log('PASS sideband initialize + feature manifest (16 ready, 14 ready servicesAvailable=true)')

    const pong = await sbResult('ping', { echo: 'e2e-ping' })
    assert.equal(pong.pong, true)
    assert.equal(pong.protocolVersion, 1)
    assert.equal(pong.echo, 'e2e-ping')
    const live = await sbResult('features')
    assert.equal(live.protocolVersion, 1)
    assert.equal(live.features.commands.state, 'ready')
    assert.equal(live.features.permissions.servicesAvailable, true)
    for (const name of READY_FEATURES) {
      assert.equal(live.features[name].state, 'ready', `live ${name} state`)
    }
    for (const name of ['resync', 'subagents', 'compaction', 'goals', 'plan', 'sessions', 'queue', 'jobs', 'recap', 'btw', 'session-cut']) {
      assert.equal(live.features[name].servicesAvailable, true, `live ${name} servicesAvailable`)
    }
    for (const name of PLANNED_FEATURES) {
      assert.equal(live.features[name].state, 'planned', `live ${name} state`)
    }
    console.log('PASS sideband ping + live features')

    const subscription = await sbResult('subscribe', { sessions: ['*'], channels: CHANNELS })
    assert.ok(typeof subscription.subscriptionId === 'string' && subscription.subscriptionId.length > 0)
    assert.deepEqual(subscription.channels, CHANNELS)
    assert.deepEqual(subscription.sessions, ['*'])
    console.log(`PASS sideband subscribe (${subscription.subscriptionId}, channels=${CHANNELS.join(',')})`)

    // Unknown channels are rejected without disturbing the live subscription.
    const rejectedSubscription = await sbRequest('subscribe', { sessions: ['*'], channels: ['bogus'] })
    assert.equal(rejectedSubscription.error?.code, -32602)
    assert.deepEqual(rejectedSubscription.error?.data?.supported, CHANNELS)
    console.log('PASS sideband rejects unknown subscribe channel (bogus)')

    // Create a live ACP session (no model request is sent).
    const newSession = await acpPeer.request('session/new', { cwd: workspace, mcpServers: [] })
    assert.equal(newSession.error, undefined, `ACP session/new failed: ${JSON.stringify(newSession.error)}`)
    const sessionId = newSession.result.sessionId
    assert.equal(typeof sessionId, 'string')
    assert.ok(sessionId.length > 0)
    console.log(`PASS ACP session/new sessionId=${sessionId}`)

    // Creating a session emits durable events and sideband permission notifications.
    const eventMessage = await waitFor(
      () => sbMessages.find(message => message.method === 'session/event' && message.params?.sessionId === sessionId),
      5000,
      'sideband session/event',
    )
    assert.equal(typeof eventMessage.params.event?.type, 'string')
    const permissionMessage = await waitFor(
      () => sbMessages.find(message => message.method === 'permissions/changed' && message.params?.sessionId === sessionId),
      5000,
      'sideband permissions/changed',
    )
    assert.equal(typeof permissionMessage.params.current, 'string')
    const sessionEvents = sbMessages.filter(message => message.method === 'session/event' && message.params?.sessionId === sessionId)
    const permissionEvents = sbMessages.filter(message => message.method === 'permissions/changed' && message.params?.sessionId === sessionId)
    assert.ok(sessionEvents.length >= 1)
    assert.ok(permissionEvents.length >= 1)
    const metaMessage = await waitFor(
      () => sbMessages.find(message => message.method === 'sessions/updated' && message.params?.sessionId === sessionId),
      5000,
      'sideband sessions/updated',
    )
    assert.equal(typeof metaMessage.params.kind, 'string')
    console.log(`PASS live sideband forwarding (${sessionEvents.length} session/event, ${permissionEvents.length} permissions/changed, sessions/updated kind=${metaMessage.params.kind})`)

    // Commands list on the live session, plus a harmless unmatched execute.
    const commands = await sbResult('commands.list', { sessionId })
    assert.equal(commands.sessionId, sessionId)
    assert.ok(Array.isArray(commands.commands))
    const names = commands.commands.map(command => command.name)
    for (const expected of ['compact', 'feedback', 'goal', 'permission', 'plan']) {
      assert.ok(names.includes(expected), `commands.list includes ${expected}; got ${names.join(',')}`)
    }
    const permissionCommand = commands.commands.find(command => command.name === 'permission')
    assert.equal(permissionCommand.source, '@deepseek-ai/dsh-permission-presets')
    assert.equal(permissionCommand.inputHint, '<preset>')
    const unmatched = await sbResult('commands.execute', { sessionId, line: '/definitely-not-a-command-e2e' })
    assert.equal(unmatched.matched, false)
    console.log(`PASS sideband commands.list (${commands.commands.length} commands) + unmatched commands.execute`)

    // Permission catalog and current state for the live session.
    const catalog = await sbResult('permissions.catalog', { sessionId })
    assert.deepEqual(catalog.options.map(option => option.value), ['read-only', 'workspace-write', 'danger-full-access'])
    assert.deepEqual(catalog.defaultOptions.map(option => option.value), ['read-only', 'workspace-write', 'danger-full-access'])
    assert.equal(catalog.defaultPreset, 'workspace-write')
    assert.equal(catalog.current, 'workspace-write')
    const globalCatalog = await sbResult('permissions.catalog', {})
    assert.ok(Array.isArray(globalCatalog.options))
    assert.equal('current' in globalCatalog, false)
    const current = await sbResult('permissions.current', { sessionId })
    assert.equal(current.sessionId, sessionId)
    assert.equal(current.current, 'workspace-write')
    assert.equal(current.sandbox, 'workspace-write')
    assert.equal(current.approval, 'ask')
    assert.equal(current.option?.value, 'workspace-write')
    const rejectedSet = await sbRequest('permissions.set', { sessionId, preset: 'custom' })
    assert.equal(rejectedSet.error?.code, -32602)
    assert.equal(rejectedSet.error?.data?.code, 'UNKNOWN_PRESET')
    console.log('PASS sideband permissions.catalog + permissions.current + UNKNOWN_PRESET rejection')

    // P2 read-only goals/queue snapshots on a fresh live session.
    const goalState = await sbResult('goals.get', { sessionId })
    assert.deepEqual(goalState, { sessionId, goal: null })
    const badGoalAction = await sbRequest('goals.control', { sessionId, action: 'bogus' })
    assert.equal(badGoalAction.error?.code, -32602)
    const queueList = await sbResult('queue.list', { sessionId })
    assert.deepEqual(queueList, {
      sessionId,
      running: false,
      nextTurn: [],
      nextStep: [],
      items: [],
    })
    const missingQueueItem = await sbRequest('queue.update', {
      sessionId,
      itemId: 'missing-e2e-item',
      action: { kind: 'remove' },
    })
    assert.equal(missingQueueItem.error?.code, -32005)
    assert.equal(missingQueueItem.error?.data?.code, 'QUEUE_ITEM_NOT_FOUND')
    console.log('PASS sideband goals.get + queue.list + missing queue item error')

    // Jobs list (empty is expected without a tool-created background job).
    const jobsForSession = await sbResult('jobs.list', { sessionId })
    assert.ok(Array.isArray(jobsForSession.jobs))
    const jobsGlobal = await sbResult('jobs.list', {})
    assert.ok(Array.isArray(jobsGlobal.jobs))
    console.log(`PASS sideband jobs.list (session=${jobsForSession.jobs.length}, global=${jobsGlobal.jobs.length})`)

    // P1 sessions: list, metadata, detail, transcript, rename + notifications.
    const listed = await sbResult('sessions.list', {})
    assert.ok(Array.isArray(listed.sessions))
    const listedSession = listed.sessions.find(summary => summary.sessionId === sessionId)
    assert.ok(listedSession, 'sessions.list includes the live session')
    assert.equal(listedSession.live, true)
    assert.equal(listedSession.running, false)
    assert.equal(listedSession.blank, true)
    assert.equal(listedSession.cwd, workspace)
    assert.equal(typeof listedSession.createdAt, 'number')
    assert.equal(typeof listedSession.updatedAt, 'number')
    const filteredSessions = await sbResult('session/list', { cwd: workspace })
    assert.ok(filteredSessions.sessions.some(summary => summary.sessionId === sessionId))
    const metadata = await sbResult('sessions.metadata', { sessionIds: [sessionId] })
    assert.equal(metadata.sessions.length, 1)
    assert.equal(metadata.sessions[0].sessionId, sessionId)
    assert.equal(metadata.sessions[0].live, true)
    const detail = await sbResult('session/metadata', { sessionId })
    assert.equal(detail.sessionId, sessionId)
    assert.equal(detail.header.id, sessionId)
    assert.equal(detail.live, true)
    assert.equal(detail.liveAgent, true)
    assert.equal(detail.summary.sessionId, sessionId)
    const missingMetadata = await sbRequest('sessions.metadata', { sessionIds: ['missing-e2e-session'] })
    assert.equal(missingMetadata.error?.code, -32005)
    assert.equal(missingMetadata.error?.data?.code, 'SESSION_NOT_FOUND')
    const transcript = await sbResult('sessions.transcript', { sessionId })
    assert.equal(transcript.sessionId, sessionId)
    assert.equal(transcript.live, true)
    assert.ok(Array.isArray(transcript.events))
    assert.ok(transcript.events.length >= 3)
    assert.equal(transcript.hasMore, false)
    assert.equal(typeof transcript.cursor, 'number')
    for (let index = 1; index < transcript.events.length; index += 1) {
      assert.ok(transcript.events[index].seq > transcript.events[index - 1].seq, 'transcript events ascending')
    }
    const firstSeq = transcript.events[0].seq
    const afterTranscript = await sbResult('sessions.transcript', { sessionId, afterSeq: firstSeq })
    assert.ok(afterTranscript.events.length >= 1)
    assert.ok(afterTranscript.events.every(event => event.seq > firstSeq))
    const surface = await sbResult('session/transcript', { sessionId, view: 'surface' })
    assert.equal(surface.sessionId, sessionId)
    assert.ok(Array.isArray(surface.events))
    const renamed = await sbResult('sessions.rename', { sessionId, title: 'E2E Sideband Title' })
    assert.equal(renamed.sessionId, sessionId)
    assert.equal(renamed.title, 'E2E Sideband Title')
    assert.equal(typeof renamed.seq, 'number')
    assert.equal(renamed.metadata?.title, 'E2E Sideband Title')
    const titleUpdate = await waitFor(
      () => sbMessages.find(message => (
        message.method === 'sessions/updated'
        && message.params?.sessionId === sessionId
        && message.params?.kind === 'title'
        && message.params?.title === 'E2E Sideband Title'
      )),
      5000,
      'sideband sessions/updated title',
    )
    assert.equal(titleUpdate.params.session?.title, 'E2E Sideband Title')
    const titleEvent = await waitFor(
      () => sbMessages.find(message => (
        message.method === 'session/event'
        && message.params?.sessionId === sessionId
        && message.params?.event?.type === 'session/title'
      )),
      5000,
      'sideband session/title event',
    )
    assert.equal(titleEvent.params.event.data?.title, 'E2E Sideband Title')
    const badRename = await sbRequest('sessions.rename', { sessionId, title: '   ' })
    assert.equal(badRename.error?.code, -32602)
    assert.equal(badRename.error?.data?.code, 'SESSION_TITLE_INVALID')
    console.log('PASS sideband sessions.list/metadata/transcript + rename/title notifications')

    // P1 compaction: no compaction on a fresh session stays silent.
    const compactionSummary = await sbResult('compaction.summary', { sessionId })
    assert.deepEqual(compactionSummary, { sessionId, active: false, compactionId: null })
    console.log('PASS sideband compaction.summary (no compaction: active=false, compactionId=null)')

    // P1 subagents: a fresh session has no children.
    const subagents = await sbResult('subagents.list', { parentSessionId: sessionId })
    assert.equal(subagents.sessionId, sessionId)
    assert.equal(subagents.parentSessionId, sessionId)
    assert.deepEqual(subagents.entries, [])
    const subagentsShallow = await sbResult('subagents/list', { sessionId, recursive: false })
    assert.deepEqual(subagentsShallow.entries, [])
    console.log('PASS sideband subagents.list + subagents/list alias (0 children)')

    // Plan mode: read state, enter and leave through native planMode, and
    // observe durable plan/mode events and plan/update notifications.
    const planInitial = await sbResult('plan.get', { sessionId })
    assert.deepEqual(planInitial, { sessionId, active: false })
    const planEntered = await sbResult('plan.set', { sessionId, active: true })
    assert.equal(planEntered.sessionId, sessionId)
    assert.equal(planEntered.active, true)
    assert.equal(planEntered.outcome, 'committed')
    await waitFor(
      () => sbMessages.find(message => (
        message.method === 'plan/update'
        && message.params?.sessionId === sessionId
        && message.params?.active === true
      )),
      5000,
      'sideband plan/update enter',
    )
    await waitFor(
      () => sbMessages.find(message => (
        message.method === 'session/event'
        && message.params?.sessionId === sessionId
        && message.params?.event?.type === 'plan/mode'
        && message.params?.event?.data?.active === true
      )),
      5000,
      'sideband session/event plan/mode enter',
    )
    const planActive = await sbResult('plan.get', { sessionId })
    assert.deepEqual(planActive, { sessionId, active: true })
    const planOff = await sbResult('plan.set', { sessionId, active: false })
    assert.equal(planOff.active, false)
    assert.equal(planOff.outcome, 'committed')
    await waitFor(
      () => sbMessages.find(message => (
        message.method === 'plan/update'
        && message.params?.sessionId === sessionId
        && message.params?.active === false
      )),
      5000,
      'sideband plan/update exit',
    )
    const planInactive = await sbResult('plan.get', { sessionId })
    assert.deepEqual(planInactive, { sessionId, active: false })
    console.log('PASS sideband plan.get/plan.set + plan/mode events + plan/update')

    // P1 resync: all-channel and filtered snapshots plus per-session resync.
    const resync = await sbResult('resync', { sessions: [sessionId] })
    assert.match(resync.resyncId, /^rs-\d+$/u)
    assert.equal(typeof resync.generatedAt, 'number')
    assert.deepEqual(resync.sessions, [sessionId])
    assert.deepEqual(Object.keys(resync.channels).sort(), ['compaction', 'plan', 'session-meta', 'subagents'])
    assert.deepEqual(resync.channels.subagents.entries, [])
    assert.deepEqual(resync.channels.compaction.snapshots, [])
    const metaSnapshot = resync.channels['session-meta'].sessions.find(summary => summary.sessionId === sessionId)
    assert.equal(metaSnapshot?.title, 'E2E Sideband Title')
    assert.deepEqual(
      resync.channels.plan.states.find(state => state.sessionId === sessionId),
      { sessionId, active: false },
    )
    assert.equal(typeof resync.cursors[sessionId], 'number')
    assert.deepEqual(resync.limits, {
      snapshotOnly: true,
      fullJournalReplay: false,
      assistantStreamBaseline: false,
    })
    const filteredResync = await sbResult('resync', { channels: ['session-meta'] })
    assert.deepEqual(filteredResync.sessions, ['*'])
    assert.deepEqual(Object.keys(filteredResync.channels), ['session-meta'])
    assert.ok(filteredResync.channels['session-meta'].sessions.some(summary => summary.sessionId === sessionId))
    const badResync = await sbRequest('resync', { channels: ['stream'] })
    assert.equal(badResync.error?.code, -32602)
    assert.deepEqual(badResync.error?.data?.supported, ['subagents', 'compaction', 'session-meta', 'plan'])
    const sessionResync = await sbResult('session/resync', { sessionId, afterSeq: 0 })
    assert.equal(sessionResync.sessionId, sessionId)
    assert.equal(sessionResync.header.id, sessionId)
    assert.equal(sessionResync.title, 'E2E Sideband Title')
    assert.equal(sessionResync.titleSnapshot?.title, 'E2E Sideband Title')
    assert.ok(sessionResync.events.length >= 1)
    assert.ok(sessionResync.events.every(event => event.seq > 0))
    assert.equal(sessionResync.hasMore, false)
    assert.equal(typeof sessionResync.cursor, 'number')
    assert.equal(sessionResync.metadata?.sessionId, sessionId)
    assert.deepEqual(sessionResync.channels.subagents.entries, [])
    assert.deepEqual(sessionResync.channels.compaction.snapshot, { sessionId, active: false, compactionId: null })
    assert.equal(sessionResync.channels['session-meta'].session?.sessionId, sessionId)
    assert.deepEqual(sessionResync.channels.plan.state, { sessionId, active: false })
    assert.deepEqual(sessionResync.limits, resync.limits)
    console.log(`PASS sideband resync (${resync.channels['session-meta'].sessions.length} session-meta, plan snapshot, snapshot-only) + session/resync afterSeq`)

    // Streaming handshake was part of subscribe; no assistant/stream frame is
    // expected without a model request.
    assert.equal(sbMessages.some(message => message.method === 'assistant/stream'), false)

    const unsubscribe = await sbResult('unsubscribe')
    assert.equal(unsubscribe.subscriptionId, null)

    const closeResult = await acpPeer.request('session/close', { sessionId })
    assert.equal(closeResult.error, undefined, `ACP session/close failed: ${JSON.stringify(closeResult.error)}`)
    console.log('PASS ACP session/close + sideband unsubscribe')

    socket.end()
    socket.destroy()
    socket = undefined
    child.stdin.end()
    const exit = await Promise.race([exitPromise, delay(10000).then(() => ({ timeout: true }))])
    assert.equal(exit.timeout, undefined, 'dsh exited after stdin EOF')
    assert.equal(exit.code, 0, `dsh exited with code ${exit.code} signal ${exit.signal}`)
    assert.equal(await access(discoveryPath).then(() => true, () => false), false, 'discovery file removed on exit')
    assert.equal(await access(socketPath).then(() => true, () => false), false, 'socket removed on exit')
    console.log('PASS clean shutdown (exit 0, discovery/socket removed)')

    // Stdout purity: every line was JSON-RPC 2.0 ACP and no plugin data leaked.
    assert.ok(acpLines.length >= 3, `expected at least 3 ACP frames, got ${acpLines.length}`)
    for (const line of acpLines) {
      const parsed = JSON.parse(line)
      assert.equal(parsed.jsonrpc, '2.0')
      assert.equal(line.includes(discovery.token), false, 'discovery token not on ACP stdout')
      assert.equal(line.includes(bundleName), false, 'plugin name not on ACP stdout')
      assert.equal(line.includes(socketPath), false, 'socket path not on ACP stdout')
    }
    assert.equal(acpLines.some(line => line.includes('sideband')), false, 'no sideband text on ACP stdout')
    console.log(`PASS ACP stdout pure NDJSON (${acpLines.length} frames, no plugin bytes)`)

    const stderr = stderrChunks.join('')
    if (stderr.trim() !== '') {
      console.log(`NOTE dsh stderr (${stderr.length} bytes): ${stderr.slice(-500)}`)
    } else {
      console.log('PASS dsh stderr empty')
    }

    console.log('dsh-acp-completion real-DSH e2e: PASS (isolated DSH 0.2.2-rc.5; dump-config/help-gate/ask_user_question-catalog/handshake/features/ping/subscribe/events/commands/permissions/goals/plan/queue/jobs/subagents/compaction/sessions/resync/recap-btw-manifest/stdout-purity/cleanup)')
  } catch (error) {
    if (acpPeer?.messages) {
      console.error(`ACP frames observed: ${acpPeer.messages.length}`)
    }
    console.error(`dsh stderr tail:\n${stderrChunks.join('').slice(-3000)}`)
    throw error
  } finally {
    socket?.destroy()
    if (child !== undefined && !exited) {
      child.stdin.end()
      child.kill('SIGTERM')
      await Promise.race([exitPromise, delay(5000).then(() => undefined)])
      if (!exited) {
        child.kill('SIGKILL')
        await Promise.race([exitPromise, delay(2000)])
      }
    }
    // Remove only the temp directory this test created.
    assert.ok(runDir.startsWith(path.join(os.tmpdir(), 'dsh-sideband-e2e-')))
    await rm(runDir, { recursive: true, force: true })
  }
}

function childEnv(overrides) {
  const env = { ...process.env }
  for (const key of Object.keys(env)) {
    if (key.startsWith('DSH_') || key.startsWith('XDG_RUNTIME_DIR')) delete env[key]
  }
  return {
    ...env,
    XDG_CONFIG_HOME: path.join(path.dirname(overrides.HOME), 'config'),
    XDG_CACHE_HOME: path.join(path.dirname(overrides.HOME), 'cache'),
    XDG_DATA_HOME: path.join(path.dirname(overrides.HOME), 'data'),
    XDG_STATE_HOME: path.join(path.dirname(overrides.HOME), 'state'),
    ...overrides,
  }
}

main().then(() => {
  process.exitCode = 0
}).catch(error => {
  console.error(error?.stack || String(error))
  process.exitCode = 1
})
