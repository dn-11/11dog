import type {
  AdminBatchUpdateResponse,
  AdminCreateNodeRequest,
  AdminNodeInfo,
  AdminOverview,
  AdminTriggerUpdateRequest,
  AdminUpdateNodeRequest,
  AdminUpdateNodeResult,
  CreateTaskRequest,
  MetaInfo,
  PublicNodeInfo,
  TargetPolicy,
  TaskEvent,
  TaskSnapshot
} from '@/types/api'
import { ApiError, type FriendlyError } from '@/utils/errors'

async function parseErrorResponse(resp: Response): Promise<ApiError> {
  let rawMessage = ''
  try {
    const data = (await resp.json()) as { error?: string }
    if (data?.error) {
      rawMessage = data.error
    }
  } catch {
    // ignore JSON decode error
  }
  const fallback = `HTTP ${resp.status}${resp.statusText ? ` ${resp.statusText}` : ''}`
  return new ApiError(rawMessage || fallback, {
    status: resp.status,
    rawMessage: rawMessage || fallback
  })
}

async function apiFetch(input: string, init?: RequestInit): Promise<Response> {
  let resp: Response
  try {
    resp = await fetch(input, init)
  } catch (err) {
    const msg = err instanceof Error ? err.message : 'Network request failed'
    throw new ApiError(msg, { isNetworkError: true, rawMessage: msg })
  }
  if (!resp.ok) {
    throw await parseErrorResponse(resp)
  }
  return resp
}

export async function fetchMeta(): Promise<MetaInfo> {
  const resp = await apiFetch('/api/v1/meta')
  return (await resp.json()) as MetaInfo
}

export async function fetchNodes(): Promise<PublicNodeInfo[]> {
  const resp = await apiFetch('/api/v1/nodes')
  const data = (await resp.json()) as { nodes: PublicNodeInfo[] }
  return data.nodes ?? []
}

export async function fetchAdminOverview(adminToken: string): Promise<AdminOverview> {
  const resp = await apiFetch('/api/v1/admin/overview', {
    headers: { 'X-Admin-Token': adminToken }
  })
  return (await resp.json()) as AdminOverview
}

export async function fetchAdminNodes(adminToken: string): Promise<AdminNodeInfo[]> {
  const resp = await apiFetch('/api/v1/admin/nodes', {
    headers: { 'X-Admin-Token': adminToken }
  })
  const data = (await resp.json()) as { nodes: AdminNodeInfo[] }
  return data.nodes ?? []
}

export async function disconnectAdminNode(adminToken: string, nodeID: string): Promise<void> {
  await apiFetch(`/api/v1/admin/nodes/${encodeURIComponent(nodeID)}/disconnect`, {
    method: 'POST',
    headers: { 'X-Admin-Token': adminToken }
  })
}

export async function createAdminNode(
  adminToken: string,
  req: AdminCreateNodeRequest
): Promise<AdminNodeInfo> {
  const resp = await apiFetch('/api/v1/admin/nodes', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Admin-Token': adminToken
    },
    body: JSON.stringify(req)
  })
  return (await resp.json()) as AdminNodeInfo
}

export async function updateAdminNode(
  adminToken: string,
  nodeID: string,
  req: AdminUpdateNodeRequest
): Promise<AdminNodeInfo> {
  const resp = await apiFetch(`/api/v1/admin/nodes/${encodeURIComponent(nodeID)}`, {
    method: 'PUT',
    headers: {
      'Content-Type': 'application/json',
      'X-Admin-Token': adminToken
    },
    body: JSON.stringify(req)
  })
  return (await resp.json()) as AdminNodeInfo
}

export async function rotateAdminNodeCreds(adminToken: string, nodeID: string): Promise<AdminNodeInfo> {
  const resp = await apiFetch(`/api/v1/admin/nodes/${encodeURIComponent(nodeID)}/rotate-creds`, {
    method: 'POST',
    headers: { 'X-Admin-Token': adminToken }
  })
  return (await resp.json()) as AdminNodeInfo
}

export async function deleteAdminNode(adminToken: string, nodeID: string): Promise<void> {
  await apiFetch(`/api/v1/admin/nodes/${encodeURIComponent(nodeID)}`, {
    method: 'DELETE',
    headers: { 'X-Admin-Token': adminToken }
  })
}

export async function triggerAdminNodeUpdate(
  adminToken: string,
  nodeID: string,
  req: AdminTriggerUpdateRequest = {}
): Promise<AdminUpdateNodeResult> {
  const resp = await apiFetch(`/api/v1/admin/nodes/${encodeURIComponent(nodeID)}/update`, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Admin-Token': adminToken
    },
    body: JSON.stringify(req)
  })
  return (await resp.json()) as AdminUpdateNodeResult
}

export async function triggerAdminBatchUpdate(
  adminToken: string,
  req: AdminTriggerUpdateRequest = {}
): Promise<AdminBatchUpdateResponse> {
  const resp = await apiFetch('/api/v1/admin/nodes/update', {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Admin-Token': adminToken
    },
    body: JSON.stringify(req)
  })
  return (await resp.json()) as AdminBatchUpdateResponse
}

export async function fetchAdminTargetPolicy(adminToken: string): Promise<TargetPolicy> {
  const resp = await apiFetch('/api/v1/admin/target-policy', {
    headers: { 'X-Admin-Token': adminToken }
  })
  return (await resp.json()) as TargetPolicy
}

export async function updateAdminTargetPolicy(
  adminToken: string,
  policy: TargetPolicy
): Promise<TargetPolicy> {
  const resp = await apiFetch('/api/v1/admin/target-policy', {
    method: 'PUT',
    headers: {
      'Content-Type': 'application/json',
      'X-Admin-Token': adminToken
    },
    body: JSON.stringify(policy)
  })
  return (await resp.json()) as TargetPolicy
}

export async function createTask(req: CreateTaskRequest): Promise<TaskSnapshot> {
  const resp = await apiFetch('/api/v1/tasks', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(req)
  })
  return (await resp.json()) as TaskSnapshot
}

export async function fetchTask(taskID: string): Promise<TaskSnapshot> {
  const resp = await apiFetch(`/api/v1/tasks/${encodeURIComponent(taskID)}`)
  return (await resp.json()) as TaskSnapshot
}

export async function cancelTask(taskID: string): Promise<TaskSnapshot> {
  const resp = await apiFetch(`/api/v1/tasks/${encodeURIComponent(taskID)}/cancel`, {
    method: 'POST'
  })
  return (await resp.json()) as TaskSnapshot
}

export interface StreamCallbacks {
  onSnapshot: (snap: TaskSnapshot) => void
  onProgress: (ev: TaskEvent) => void
  onResult: (ev: TaskEvent) => void
  onDone: (snap: TaskSnapshot) => void
  onError?: (err: FriendlyError) => void
}

export function subscribeTaskStream(taskID: string, cb: StreamCallbacks): () => void {
  const es = new EventSource(`/api/v1/tasks/${encodeURIComponent(taskID)}/stream`)
  let finished = false

  es.addEventListener('snapshot', (ev) => {
    try {
      cb.onSnapshot(JSON.parse((ev as MessageEvent).data) as TaskSnapshot)
    } catch {
      // ignore malformed event
    }
  })

  es.addEventListener('progress', (ev) => {
    try {
      cb.onProgress(JSON.parse((ev as MessageEvent).data) as TaskEvent)
    } catch {
      // ignore
    }
  })

  es.addEventListener('result', (ev) => {
    try {
      cb.onResult(JSON.parse((ev as MessageEvent).data) as TaskEvent)
    } catch {
      // ignore
    }
  })

  es.addEventListener('done', (ev) => {
    finished = true
    try {
      const payload = JSON.parse((ev as MessageEvent).data) as TaskSnapshot & { snapshot?: TaskSnapshot }
      cb.onDone(payload.snapshot ?? payload)
    } catch {
      // ignore
    }
    es.close()
  })

  es.onerror = () => {
    if (!finished && es.readyState === EventSource.CLOSED) {
      const offline = typeof navigator !== 'undefined' && navigator.onLine === false
      cb.onError?.({
        code: 'STREAM',
        severity: 'warning',
        title: offline ? '网络连接已断开' : '实时结果流连接中断',
        message: offline
          ? '您的设备已离线，无法继续接收探测节点的实时返回数据。'
          : '与服务端的实时推送连接（SSE）意外中断，部分节点的后续结果可能未完整送达。',
        suggestion: '请检查网络状态后点击重试，重新发起探测。',
        retryable: true
      })
    }
  }

  return () => {
    finished = true
    es.close()
  }
}
