import { computed, onUnmounted, ref } from 'vue'
import { cancelTask, createTask, subscribeTaskStream } from '@/api/client'
import { closeErrorModal, showErrorModal } from '@/composables/useErrorModal'
import type {
  CreateTaskRequest,
  DN11Match,
  NodeTaskResult,
  ProbeParams,
  ProbeType,
  TaskSnapshot,
  TaskStatus
} from '@/types/api'
import { toFriendlyError, type FriendlyError } from '@/utils/errors'
import { extractPrimaryLatencyMs } from '@/utils/format'

export interface ContinuousTickPoint {
  round: number
  ts: number
  ms: number | null
  status: TaskStatus
  ttl?: number
}

export interface ContinuousNodeStats {
  node_id: string
  node_name: string
  region: string
  group: string
  node_asn: number
  resolved_ip?: string
  resolved_dn11?: DN11Match
  sent: number
  received: number
  lost: number
  busy: number
  loss_percent: number
  last_ms: number | null
  last_status: TaskStatus
  last_ttl?: number
  last_error?: string
  min_ms: number | null
  max_ms: number | null
  avg_ms: number | null
  jitter_ms: number | null
  samples: ContinuousTickPoint[]
  // Internal accumulators
  _sumMs: number
  _lastValidMs: number | null
  _sumJitter: number
  _jitterCount: number
}

export interface ContinuousSession {
  probeType: ProbeType
  target: string
  active: boolean
  paused: boolean
  round: number
  intervalSec: number
  startedAt: number
  elapsedSec: number
  timestamps: { round: number; ts: number }[]
  nodes: Record<string, ContinuousNodeStats>
}

const MAX_HISTORY_TICKS = 120
const CONTINUOUS_INTERVAL_SEC = 1
const TERMINAL_STATUSES: TaskStatus[] = ['completed', 'timeout', 'error', 'overloaded', 'expired', 'cancelled']

function round2(n: number): number {
  return Math.round(n * 100) / 100
}

export function useProbeTask() {
  const mode = ref<'single' | 'continuous'>('single')
  const snapshot = ref<TaskSnapshot | null>(null)
  const continuousSession = ref<ContinuousSession | null>(null)
  const running = ref(false)
  const continuous = ref(false)
  const error = ref<FriendlyError | null>(null)

  let closeStream: (() => void) | null = null
  let nextRunTimer: number | undefined
  let elapsedTimer: number | undefined
  let lastReq: CreateTaskRequest | null = null
  let activeTaskID = ''
  let continuousErrorNotified = false
  let tickInFlight = false
  let continuousEpoch = 0
  let singleEpoch = 0

  function presentError(err: FriendlyError, withRetry = false) {
    error.value = err
    showErrorModal(err, {
      onRetry: withRetry && err.retryable ? () => void retryLast() : undefined
    })
  }

  function setError(err: FriendlyError | null) {
    error.value = err
    if (err) {
      showErrorModal(err)
    } else {
      closeErrorModal()
    }
  }

  function clearError() {
    error.value = null
  }

  function cleanupStream() {
    if (closeStream) {
      closeStream()
      closeStream = null
    }
    activeTaskID = ''
  }

  function clearTimers() {
    if (nextRunTimer !== undefined) {
      window.clearTimeout(nextRunTimer)
      nextRunTimer = undefined
    }
    if (elapsedTimer !== undefined) {
      window.clearInterval(elapsedTimer)
      elapsedTimer = undefined
    }
  }

  function markSnapshotCancelled(snap: TaskSnapshot) {
    snap.cancelled = true
    for (const r of Object.values(snap.results)) {
      if (!TERMINAL_STATUSES.includes(r.status)) {
        r.status = 'cancelled'
        if (!r.error_message) {
          r.error_message = '用户已手动取消探测'
        }
      }
    }
    recalcSnapshotCounts(snap)
  }

  function stopContinuousLoop() {
    continuousEpoch++
    tickInFlight = false
    continuous.value = false
    clearTimers()
    if (continuousSession.value) {
      continuousSession.value.active = false
      continuousSession.value.paused = false
    }
  }

  async function stopAll() {
    const cancelEpoch = ++singleEpoch
    stopContinuousLoop()
    const pendingTaskID = activeTaskID
    cleanupStream()
    running.value = false
    if (mode.value === 'single' && snapshot.value) {
      markSnapshotCancelled(snapshot.value)
    }
    if (pendingTaskID) {
      try {
        const cancelled = await cancelTask(pendingTaskID)
        if (mode.value === 'single' && cancelEpoch === singleEpoch) {
          markSnapshotCancelled(cancelled)
          snapshot.value = cancelled
        }
      } catch {
        // ignore cancel error
      }
    }
  }

  function buildAllowedParams(base: CreateTaskRequest): ProbeParams | undefined {
    if (base.type === 'tcping') {
      return { tcping: { port: base.params?.tcping?.port ?? 80 } }
    }
    if (base.type === 'http') {
      return base.params?.http?.method ? { http: { method: base.params.http.method } } : undefined
    }
    if (base.type === 'dns') {
      const recordType = base.params?.dns?.record_type?.trim()
      const dnsServer = base.params?.dns?.dns_server?.trim()
      if (!recordType && !dnsServer) return undefined
      return {
        dns: {
          ...(recordType ? { record_type: recordType } : {}),
          ...(dnsServer ? { dns_server: dnsServer } : {})
        }
      }
    }
    return undefined
  }

  function buildSingleReq(base: CreateTaskRequest): CreateTaskRequest {
    const params = buildAllowedParams(base)
    return {
      type: base.type,
      target: base.target,
      node_ids: base.node_ids ? [...base.node_ids] : undefined,
      regions: base.regions ? [...base.regions] : undefined,
      groups: base.groups ? [...base.groups] : undefined,
      mode: 'single',
      ...(params ? { params } : {})
    }
  }

  async function startSingle(req: CreateTaskRequest) {
    stopContinuousLoop()
    mode.value = 'single'
    const sanitized = buildSingleReq(req)
    lastReq = sanitized
    await executeSingleOnce(sanitized)
  }

  async function executeSingleOnce(req: CreateTaskRequest) {
    cleanupStream()
    const epoch = ++singleEpoch
    error.value = null
    running.value = true

    try {
      const created = await createTask(req)
      if (epoch !== singleEpoch) {
        void cancelTask(created.task_id).catch(() => {})
        return
      }
      snapshot.value = created
      activeTaskID = created.task_id

      closeStream = subscribeTaskStream(created.task_id, {
        onSnapshot(snap) {
          if (epoch !== singleEpoch) return
          snapshot.value = snap
        },
        onProgress(ev) {
          if (epoch !== singleEpoch || !snapshot.value || !ev.node_id) return
          const cur = snapshot.value.results[ev.node_id]
          if (!cur) return
          if (
            ev.status &&
            !TERMINAL_STATUSES.includes(cur.status)
          ) {
            cur.status = ev.status
          }
          if (ev.resolved_ip && !cur.resolved_ip) {
            cur.resolved_ip = ev.resolved_ip
          }
          if (ev.resolved_dn11 && !cur.resolved_dn11) {
            cur.resolved_dn11 = ev.resolved_dn11
          }
          if (ev.progress?.traceroute_hop) {
            if (!cur.traceroute) {
              cur.traceroute = { reached: false, hops: [] }
            }
            const hop = ev.progress.traceroute_hop
            const idx = cur.traceroute.hops.findIndex((h) => h.hop === hop.hop)
            if (idx >= 0) {
              cur.traceroute.hops[idx] = hop
            } else {
              cur.traceroute.hops.push(hop)
              cur.traceroute.hops.sort((a, b) => a.hop - b.hop)
            }
          }
          if (ev.progress?.ping_packet) {
            if (!cur.ping) {
              cur.ping = {
                sent: 0,
                received: 0,
                loss_percent: 0,
                min_rtt_ms: 0,
                avg_rtt_ms: 0,
                max_rtt_ms: 0,
                mdev_rtt_ms: 0,
                ttl: 0,
                packets: []
              }
            }
            cur.ping.packets.push(ev.progress.ping_packet)
          }
        },
        onResult(ev) {
          if (epoch !== singleEpoch || !snapshot.value || !ev.node_id) return
          if (ev.result) {
            const prev = snapshot.value.results[ev.node_id]
            snapshot.value.results[ev.node_id] = {
              ...prev,
              ...ev.result,
              node_name: ev.result.node_name || prev?.node_name || '',
              region: ev.result.region || prev?.region || '',
              group: ev.result.group || prev?.group || '',
              node_asn: ev.result.node_asn || prev?.node_asn || 0,
              resolved_ip: ev.result.resolved_ip || ev.resolved_ip || prev?.resolved_ip,
              resolved_dn11: ev.result.resolved_dn11 || ev.resolved_dn11 || prev?.resolved_dn11
            }
          }
          recalcSnapshotCounts(snapshot.value)
        },
        onDone(doneSnap) {
          if (epoch !== singleEpoch) return
          snapshot.value = doneSnap
          running.value = false
          cleanupStream()
        },
        onError(friendlyErr) {
          if (epoch !== singleEpoch) return
          presentError(friendlyErr, true)
          running.value = false
        }
      })
    } catch (err) {
      if (epoch !== singleEpoch) return
      presentError(toFriendlyError(err, { action: '发起探测任务', probeType: req.type }), true)
      running.value = false
    }
  }

  function buildContinuousTickReq(base: CreateTaskRequest): CreateTaskRequest {
    const req: CreateTaskRequest = {
      type: base.type,
      target: base.target,
      node_ids: base.node_ids ? [...base.node_ids] : undefined,
      regions: base.regions ? [...base.regions] : undefined,
      groups: base.groups ? [...base.groups] : undefined,
      mode: 'continuous'
    }

    if (base.type === 'tcping') {
      req.params = {
        tcping: {
          port: base.params?.tcping?.port ?? 80
        }
      }
    }
    return req
  }

  function ensureContinuousNode(session: ContinuousSession, r: NodeTaskResult): ContinuousNodeStats {
    let entry = session.nodes[r.node_id]
    if (!entry) {
      entry = {
        node_id: r.node_id,
        node_name: r.node_name,
        region: r.region,
        group: r.group,
        node_asn: r.node_asn,
        sent: 0,
        received: 0,
        lost: 0,
        busy: 0,
        loss_percent: 0,
        last_ms: null,
        last_status: r.status,
        min_ms: null,
        max_ms: null,
        avg_ms: null,
        jitter_ms: null,
        samples: [],
        _sumMs: 0,
        _lastValidMs: null,
        _sumJitter: 0,
        _jitterCount: 0
      }
      session.nodes[r.node_id] = entry
    }
    if (r.node_name) entry.node_name = r.node_name
    if (r.region) entry.region = r.region
    if (r.group) entry.group = r.group
    if (r.node_asn) entry.node_asn = r.node_asn
    return entry
  }

  function recordNodeTick(session: ContinuousSession, r: NodeTaskResult, round: number, ts: number) {
    const entry = ensureContinuousNode(session, r)
    if (r.resolved_ip) entry.resolved_ip = r.resolved_ip
    if (r.resolved_dn11) entry.resolved_dn11 = r.resolved_dn11

    const ms = extractPrimaryLatencyMs(r)
    entry.sent++
    entry.last_status = r.status
    entry.last_error = r.error_message
    if (r.ping?.ttl) entry.last_ttl = r.ping.ttl

    if (ms !== null) {
      entry.received++
      entry._sumMs += ms
      entry.avg_ms = round2(entry._sumMs / entry.received)
      entry.min_ms = entry.min_ms === null ? ms : Math.min(entry.min_ms, ms)
      entry.max_ms = entry.max_ms === null ? ms : Math.max(entry.max_ms, ms)
      if (entry._lastValidMs !== null) {
        entry._sumJitter += Math.abs(ms - entry._lastValidMs)
        entry._jitterCount++
        entry.jitter_ms = round2(entry._sumJitter / entry._jitterCount)
      }
      entry._lastValidMs = ms
      entry.last_ms = ms
    } else {
      entry.lost++
      if (r.status === 'overloaded' || r.status === 'expired') {
        entry.busy++
      }
      entry.last_ms = null
    }

    entry.loss_percent = entry.sent > 0 ? round2((entry.lost / entry.sent) * 100) : 0
    entry.samples.push({
      round,
      ts,
      ms,
      status: r.status,
      ttl: r.ping?.ttl
    })
    if (entry.samples.length > MAX_HISTORY_TICKS) {
      entry.samples.shift()
    }
  }

  async function startContinuous(req: CreateTaskRequest) {
    if (req.type !== 'ping' && req.type !== 'tcping') {
      presentError({
        code: 'VALIDATION',
        severity: 'warning',
        title: '不支持持续测试',
        message: '仅 Ping 和 TCPing 支持持续测试。',
        retryable: false
      })
      return
    }

    stopContinuousLoop()
    cleanupStream()

    mode.value = 'continuous'
    error.value = null
    continuousErrorNotified = false
    running.value = true
    continuous.value = true
    lastReq = buildContinuousTickReq(req)

    continuousSession.value = {
      probeType: req.type,
      target: req.target,
      active: true,
      paused: false,
      round: 0,
      intervalSec: CONTINUOUS_INTERVAL_SEC,
      startedAt: Date.now(),
      elapsedSec: 0,
      timestamps: [],
      nodes: {}
    }

    elapsedTimer = window.setInterval(() => {
      if (continuousSession.value?.active && !continuousSession.value.paused) {
        continuousSession.value.elapsedSec++
      }
    }, 1000)

    await runContinuousTick()
  }

  async function runContinuousTick() {
    if (nextRunTimer !== undefined) {
      window.clearTimeout(nextRunTimer)
      nextRunTimer = undefined
    }
    const session = continuousSession.value
    if (!session || !session.active || session.paused || !lastReq) return
    if (tickInFlight) return

    const epoch = continuousEpoch
    tickInFlight = true
    cleanupStream()
    const tickReq = buildContinuousTickReq(lastReq)
    const roundNum = session.round + 1
    const tickStartMs = Date.now()
    session.round = roundNum
    session.timestamps.push({ round: roundNum, ts: tickStartMs })
    if (session.timestamps.length > MAX_HISTORY_TICKS) {
      session.timestamps.shift()
    }

    const recordedNodes = new Set<string>()
    let finished = false

    const scheduleNext = () => {
      if (epoch !== continuousEpoch || !session.active || session.paused) return
      if (nextRunTimer !== undefined) {
        window.clearTimeout(nextRunTimer)
        nextRunTimer = undefined
      }
      const elapsed = Date.now() - tickStartMs
      const delay = Math.max(200, CONTINUOUS_INTERVAL_SEC * 1000 - elapsed)
      nextRunTimer = window.setTimeout(() => {
        nextRunTimer = undefined
        if (epoch === continuousEpoch) {
          void runContinuousTick()
        }
      }, delay)
    }

    try {
      const created = await createTask(tickReq)
      if (epoch !== continuousEpoch || !session.active || session.paused) {
        void cancelTask(created.task_id).catch(() => {})
        if (session === continuousSession.value) {
          tickInFlight = false
          if (session.active && !session.paused) {
            void runContinuousTick()
          }
        }
        return
      }
      tickInFlight = false
      activeTaskID = created.task_id
      error.value = null
      continuousErrorNotified = false

      for (const r of Object.values(created.results)) {
        ensureContinuousNode(session, r)
      }

      closeStream = subscribeTaskStream(created.task_id, {
        onSnapshot(snap) {
          if (epoch !== continuousEpoch || !session.active) return
          for (const r of Object.values(snap.results)) {
            ensureContinuousNode(session, r)
            if (
              TERMINAL_STATUSES.includes(r.status) &&
              !recordedNodes.has(r.node_id)
            ) {
              recordedNodes.add(r.node_id)
              recordNodeTick(session, r, roundNum, tickStartMs)
            }
          }
        },
        onProgress() {
          // Single packet per tick doesn't need incremental packet updates
        },
        onResult(ev) {
          if (epoch !== continuousEpoch || !session.active || !ev.result) return
          if (!recordedNodes.has(ev.result.node_id)) {
            recordedNodes.add(ev.result.node_id)
            recordNodeTick(session, ev.result, roundNum, tickStartMs)
          }
        },
        onDone(doneSnap) {
          if (finished || epoch !== continuousEpoch) return
          finished = true
          for (const r of Object.values(doneSnap.results)) {
            if (!recordedNodes.has(r.node_id)) {
              recordedNodes.add(r.node_id)
              recordNodeTick(session, r, roundNum, tickStartMs)
            }
          }
          cleanupStream()
          scheduleNext()
        },
        onError(friendlyErr) {
          if (finished || epoch !== continuousEpoch) return
          finished = true
          const enriched: FriendlyError = {
            ...friendlyErr,
            suggestion: friendlyErr.suggestion
              ? `${friendlyErr.suggestion} 持续测试将自动尝试下一轮。`
              : '持续测试将自动尝试下一轮探测。'
          }
          error.value = enriched
          if (!continuousErrorNotified) {
            continuousErrorNotified = true
            showErrorModal(enriched, {
              retryLabel: '立即重试',
              onRetry: () => void runContinuousTick()
            })
          }
          cleanupStream()
          scheduleNext()
        }
      })
    } catch (err) {
      if (epoch !== continuousEpoch) {
        if (session === continuousSession.value) {
          tickInFlight = false
          if (session.active && !session.paused) {
            void runContinuousTick()
          }
        }
        return
      }
      tickInFlight = false
      if (!session.active || session.paused) return
      const friendly = toFriendlyError(err, { action: '持续探测', probeType: tickReq.type })
      cleanupStream()
      // Stop loop immediately for non-retryable validation or policy errors
      if (friendly.code === 'VALIDATION' || friendly.code === 'POLICY_BLOCKED') {
        presentError(friendly, false)
        stopContinuousLoop()
        running.value = false
        return
      }
      const retryDelaySec = 2
      const enriched: FriendlyError = {
        ...friendly,
        suggestion: friendly.suggestion
          ? `${friendly.suggestion}（将在 ${retryDelaySec} 秒后自动重试）`
          : `系统将在 ${retryDelaySec} 秒后自动重试下一轮。`
      }
      error.value = enriched
      if (!continuousErrorNotified) {
        continuousErrorNotified = true
        showErrorModal(enriched, {
          retryLabel: '立即重试',
          onRetry: () => void runContinuousTick()
        })
      }
      if (nextRunTimer !== undefined) {
        window.clearTimeout(nextRunTimer)
        nextRunTimer = undefined
      }
      if (epoch === continuousEpoch && session.active && !session.paused) {
        nextRunTimer = window.setTimeout(() => {
          nextRunTimer = undefined
          if (epoch === continuousEpoch) {
            void runContinuousTick()
          }
        }, retryDelaySec * 1000)
      }
    }
  }

  async function retryLast() {
    if (!lastReq) return
    if (mode.value === 'continuous') {
      await startContinuous(lastReq)
    } else {
      await startSingle(lastReq)
    }
  }

  function pauseContinuous() {
    if (!continuousSession.value || !continuousSession.value.active) return
    continuousEpoch++
    continuousSession.value.paused = true
    if (nextRunTimer !== undefined) {
      window.clearTimeout(nextRunTimer)
      nextRunTimer = undefined
    }
    cleanupStream()
  }

  function resumeContinuous() {
    if (!continuousSession.value || !continuousSession.value.active || !continuousSession.value.paused) return
    continuousSession.value.paused = false
    void runContinuousTick()
  }

  function clearContinuous() {
    if (!continuousSession.value) return
    continuousSession.value.round = 0
    continuousSession.value.elapsedSec = 0
    continuousSession.value.startedAt = Date.now()
    continuousSession.value.timestamps = []
    for (const n of Object.values(continuousSession.value.nodes)) {
      n.sent = 0
      n.received = 0
      n.lost = 0
      n.busy = 0
      n.loss_percent = 0
      n.last_ms = null
      n.min_ms = null
      n.max_ms = null
      n.avg_ms = null
      n.jitter_ms = null
      n.samples = []
      n._sumMs = 0
      n._lastValidMs = null
      n._sumJitter = 0
      n._jitterCount = 0
    }
  }

  function recalcSnapshotCounts(snap: TaskSnapshot) {
    let completed = 0
    let overloaded = 0
    for (const r of Object.values(snap.results)) {
      if (['completed', 'timeout', 'error', 'overloaded', 'expired', 'cancelled'].includes(r.status)) {
        completed++
      }
      if (r.status === 'overloaded') {
        overloaded++
      }
    }
    snap.completed_nodes = completed
    snap.overloaded_nodes = overloaded
  }

  const resultsList = computed<NodeTaskResult[]>(() => {
    if (!snapshot.value) return []
    return Object.values(snapshot.value.results)
  })

  onUnmounted(() => {
    stopContinuousLoop()
    cleanupStream()
  })

  return {
    mode,
    snapshot,
    continuousSession,
    resultsList,
    running,
    continuous,
    error,
    setError,
    clearError,
    retryLast,
    startSingle,
    startContinuous,
    pauseContinuous,
    resumeContinuous,
    clearContinuous,
    stopAll
  }
}
