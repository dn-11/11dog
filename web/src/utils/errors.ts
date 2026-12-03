import type { TaskStatus } from '@/types/api'

export type ErrorSeverity = 'error' | 'warning' | 'info'

export type ErrorCode =
  | 'NETWORK'
  | 'TIMEOUT'
  | 'RATE_LIMIT'
  | 'AUTH'
  | 'POLICY_BLOCKED'
  | 'NO_NODES'
  | 'VALIDATION'
  | 'NOT_FOUND'
  | 'CONFLICT'
  | 'SERVER'
  | 'STREAM'
  | 'UNKNOWN'

export interface FriendlyError {
  code: ErrorCode
  severity: ErrorSeverity
  title: string
  message: string
  suggestion?: string
  detail?: string
  retryable?: boolean
}

export interface ErrorContext {
  /** Human-readable action name, e.g. '创建探测任务', '加载节点列表', '登录管理后台' */
  action?: string
  /** Optional probe type for more specific hints */
  probeType?: string
}

export class ApiError extends Error {
  readonly status: number
  readonly rawMessage: string
  readonly isNetworkError: boolean

  constructor(message: string, options: { status?: number; rawMessage?: string; isNetworkError?: boolean } = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = options.status ?? 0
    this.rawMessage = options.rawMessage ?? message
    this.isNetworkError = Boolean(options.isNetworkError)
  }
}

export function createValidationError(title: string, message: string, suggestion?: string): FriendlyError {
  return {
    code: 'VALIDATION',
    severity: 'warning',
    title,
    message,
    suggestion,
    retryable: false
  }
}

/**
 * Strip technical Go error prefixes like "invalid task request: " from backend messages.
 */
function stripBackendPrefix(raw: string): string {
  return raw
    .replace(/^invalid task request:\s*/i, '')
    .replace(/^请求参数解析失败:\s*/i, '')
    .replace(/^请求参数 JSON 解析失败:\s*/i, '')
    .trim()
}

function isFetchNetworkError(err: unknown, raw: string): boolean {
  if (err instanceof ApiError && err.isNetworkError) return true
  if (err instanceof TypeError) return true
  return /failed to fetch|networkerror|load failed|network request failed|err_connection|err_network/i.test(raw)
}

/**
 * Convert any thrown error (ApiError, TypeError, Error, string) into a structured FriendlyError.
 */
export function toFriendlyError(err: unknown, ctx: ErrorContext = {}): FriendlyError {
  if (isFriendlyError(err)) {
    return err
  }

  const actionLabel = ctx.action || '请求'
  const status = err instanceof ApiError ? err.status : 0
  const raw =
    err instanceof ApiError
      ? err.rawMessage
      : err instanceof Error
        ? err.message
        : typeof err === 'string'
          ? err
          : ''
  const cleaned = stripBackendPrefix(raw)

  // 1. Network connectivity / offline / CORS / server unreachable
  if (isFetchNetworkError(err, raw)) {
    const offline = typeof navigator !== 'undefined' && navigator.onLine === false
    return {
      code: 'NETWORK',
      severity: 'error',
      title: offline ? '当前设备处于离线状态' : '无法连接到服务端',
      message: offline
        ? `无法执行${actionLabel}，您的浏览器似乎已断开网络连接。`
        : `${actionLabel}失败，无法与 11Dog 控制面建立连接。`,
      suggestion: offline
        ? '请检查本地网络连接恢复后重试。'
        : '请确认服务端正在运行、网络通畅，或稍后点击重试。',
      detail: raw || undefined,
      retryable: true
    }
  }

  // 2. HTTP 429 Rate Limit
  if (status === 429 || /请求过于频繁|too many requests|rate limit/i.test(raw)) {
    return {
      code: 'RATE_LIMIT',
      severity: 'warning',
      title: '操作过于频繁',
      message: '您的请求速率触发了系统限流保护，请稍作等待后再试。',
      suggestion: '请稍作等待后重试；若正在进行持续测试，可先点击暂停后再继续。',
      detail: raw || undefined,
      retryable: true
    }
  }

  // 3. HTTP 401 Unauthorized (Admin auth)
  if (status === 401 || /管理员认证失败|unauthorized/i.test(raw)) {
    return {
      code: 'AUTH',
      severity: 'error',
      title: '管理员认证失败',
      message: '输入的 Admin Token 不正确或已失效，无法访问管理后台。',
      suggestion: '请核对服务端配置的 admin_token（或环境变量 DOG_ADMIN_TOKEN）后重新输入。',
      detail: raw || undefined,
      retryable: false
    }
  }

  // 4. Admin not enabled
  if (/后台管理未启用|未配置 admin_token/i.test(raw)) {
    return {
      code: 'AUTH',
      severity: 'warning',
      title: '后台管理功能未启用',
      message: '当前服务端未配置 admin_token，管理接口处于关闭状态。',
      suggestion: '请在服务端配置文件或环境变量中设置 admin_token 并重启服务。',
      detail: raw || undefined,
      retryable: false
    }
  }

  // 5. No online nodes available
  if (/没有可用的在线探测节点|no matching online nodes/i.test(raw)) {
    return {
      code: 'NO_NODES',
      severity: 'warning',
      title: '暂无可用探测节点',
      message: '当前没有匹配条件且处于在线状态的监测点，无法下发探测任务。',
      suggestion: '请放宽区域/网络组筛选条件，或稍等节点重新上线后重试。',
      detail: raw || undefined,
      retryable: true
    }
  }

  // 6. Target policy blocked
  if (/命中全局禁止规则|不在全局允许的测试范围内/i.test(cleaned)) {
    const isDnsServerPolicy = /dns[\s_]?server|DNS\s*服务器/i.test(cleaned)
    return {
      code: 'POLICY_BLOCKED',
      severity: 'warning',
      title: isDnsServerPolicy ? 'DNS 服务器受访问策略限制' : '目标地址受访问策略限制',
      message: cleaned,
      suggestion: isDnsServerPolicy
        ? '请更换在允许范围内的 DN11 DNS 服务器 IP（或留空使用默认服务器），或联系站点管理员调整目标访问策略。'
        : '请更换在允许范围内的 DN11 测试目标，或联系站点管理员调整目标访问策略。',
      detail: raw !== cleaned ? raw : undefined,
      retryable: false
    }
  }

  // 7. Validation errors from backend orchestrator / HTTP handlers
  if (status === 400 || /^invalid task request:/i.test(raw)) {
    return mapValidationBackendMessage(cleaned, raw)
  }

  // 8. HTTP 404 Not Found
  if (status === 404 || /任务不存在|节点不存在|not found/i.test(raw)) {
    if (/任务不存在|已过期/i.test(raw)) {
      return {
        code: 'NOT_FOUND',
        severity: 'warning',
        title: '探测任务已过期或不存在',
        message: '该探测任务可能已完成并被清理，请重新发起测试。',
        detail: raw || undefined,
        retryable: true
      }
    }
    if (/节点不存在或已离线/i.test(raw)) {
      return {
        code: 'NOT_FOUND',
        severity: 'warning',
        title: '节点当前不在线',
        message: '目标节点可能已离线或被移除，无法执行该操作。',
        suggestion: '请刷新节点列表查看最新在线状态。',
        detail: raw || undefined,
        retryable: true
      }
    }
    return {
      code: 'NOT_FOUND',
      severity: 'warning',
      title: '请求的资源不存在',
      message: cleaned || '未找到对应的数据记录，可能已被删除。',
      suggestion: '请刷新页面获取最新数据。',
      detail: raw !== cleaned ? raw : undefined,
      retryable: false
    }
  }

  // 9. HTTP 409 Conflict
  if (status === 409 || /已存在/i.test(raw)) {
    return {
      code: 'CONFLICT',
      severity: 'warning',
      title: '资源冲突',
      message: cleaned || '提交的数据与现有记录冲突，请修改后重试。',
      detail: raw !== cleaned ? raw : undefined,
      retryable: false
    }
  }

  // 10. HTTP 502 / 503 / 504 Gateway / Service Unavailable
  if (status === 502 || status === 503 || status === 504) {
    return {
      code: 'SERVER',
      severity: 'error',
      title: '服务暂时不可用',
      message: cleaned || `服务端正在重启或负载较高（HTTP ${status}），暂时无法响应${actionLabel}。`,
      suggestion: '请稍等几秒后重试。',
      detail: raw || `HTTP ${status}`,
      retryable: true
    }
  }

  // 11. HTTP 5xx Internal Server Error
  if (status >= 500) {
    return {
      code: 'SERVER',
      severity: 'error',
      title: `${actionLabel}失败`,
      message: cleaned || '服务端处理请求时遇到内部异常。',
      suggestion: '请稍后重试；若问题持续，请展开技术详情反馈给管理员。',
      detail: raw || `HTTP ${status}`,
      retryable: true
    }
  }

  // 12. Fallback
  return {
    code: 'UNKNOWN',
    severity: 'error',
    title: `${actionLabel}失败`,
    message: cleaned || '发生未知错误，请稍后重试。',
    detail: raw && raw !== cleaned ? raw : undefined,
    retryable: true
  }
}

function mapValidationBackendMessage(cleaned: string, raw: string): FriendlyError {
  if (/target is required/i.test(cleaned)) {
    return createValidationError('请输入测试目标', '目标域名或 IP 地址不能为空。')
  }
  if (/暂不支持 IPv6/i.test(cleaned)) {
    return createValidationError(
      '暂不支持 IPv6 地址',
      cleaned,
      '当前 DN11 测速仅支持 IPv4 地址或可解析到 IPv4 的域名，请更换为 IPv4 目标。'
    )
  }
  if (/tcping port must be between/i.test(cleaned)) {
    return createValidationError('端口号无效', 'TCPing 端口必须在 1 到 65535 之间。', '请检查端口输入，常见端口如 80、443、22。')
  }
  if (/invalid http url/i.test(cleaned)) {
    return createValidationError(
      'URL 格式不正确',
      '请输入完整的 HTTP 或 HTTPS 地址。',
      '例如 https://service.dn11 或 http://172.16.0.1:8080。'
    )
  }
  if (/http method must be/i.test(cleaned)) {
    return createValidationError('不支持的 HTTP 方法', '仅支持 GET 或 HEAD 请求方法。')
  }
  if (/unsupported dns record type/i.test(cleaned)) {
    return createValidationError('不支持的 DNS 记录类型', '请从下拉列表中选择有效的记录类型（如 A、CNAME、MX、TXT）。')
  }
  if (/dns[\s_]?server|DNS\s*服务器/i.test(cleaned)) {
    const hasChinese = /[\u4e00-\u9fff]/.test(cleaned)
    return {
      ...createValidationError(
        'DNS 服务器 IP 无效',
        hasChinese ? cleaned : '指定的 DNS 服务器必须是合法的 IPv4 地址（不支持域名、端口、IPv6 或 CIDR）。',
        '请输入合法的 IPv4 地址（例如 172.16.255.53），或留空使用默认 DNS 服务器。'
      ),
      detail: raw !== cleaned ? raw : undefined
    }
  }
  if (/target exceeds maximum length/i.test(cleaned)) {
    return createValidationError('目标地址过长', '输入的目标长度超出系统限制，请精简后重试。')
  }
  if (/invalid control characters/i.test(cleaned)) {
    return createValidationError('目标包含非法字符', '输入内容中存在不可见控制字符或换行符，请清理后重试。')
  }
  if (/unable to extract host/i.test(cleaned)) {
    return createValidationError(
      '无法识别目标主机名',
      '请检查输入的目标格式是否正确，确保不包含多余的空格或非法符号。'
    )
  }
  if (/unsupported probe type/i.test(cleaned)) {
    return createValidationError('不支持的探测类型', '请刷新页面后重试。')
  }
  if (/包含无效 CIDR 规则|包含无效域名通配符规则/i.test(cleaned)) {
    return {
      code: 'VALIDATION',
      severity: 'warning',
      title: '访问策略规则格式有误',
      message: cleaned,
      suggestion: '每行一条规则，支持 IPv4（如 172.16.0.1）、CIDR（如 172.16.0.0/16）或域名通配符（如 *.dn11）。',
      detail: raw !== cleaned ? raw : undefined,
      retryable: false
    }
  }
  return {
    code: 'VALIDATION',
    severity: 'warning',
    title: '输入参数有误',
    message: cleaned || '请检查输入的参数格式是否正确。',
    detail: raw !== cleaned ? raw : undefined,
    retryable: false
  }
}

export function isFriendlyError(val: unknown): val is FriendlyError {
  return (
    typeof val === 'object' &&
    val !== null &&
    'code' in val &&
    'severity' in val &&
    'title' in val &&
    'message' in val
  )
}

export interface FriendlyProbeError {
  /** Short, user-friendly Chinese summary */
  summary: string
  /** Optional raw technical error for hover/expand diagnostics */
  detail?: string
}

/**
 * Translate raw Go/OS probe error_message from an agent node into concise, readable Chinese.
 */
export function formatProbeError(raw?: string, status?: TaskStatus): FriendlyProbeError {
  const text = (raw ?? '').trim()
  if (!text) {
    switch (status) {
      case 'timeout':
        return { summary: '目标响应超时' }
      case 'overloaded':
        return { summary: '节点并发已满，请稍后重试' }
      case 'expired':
        return { summary: '任务排队超时，节点较忙' }
      case 'cancelled':
        return { summary: '已取消探测' }
      case 'error':
        return { summary: '探测执行失败' }
      default:
        return { summary: '' }
    }
  }

  // Already clean Chinese messages from server/orchestrator
  if (/^(任务全局等待超时|用户已手动取消探测|节点并发队列已满|节点已离线)/.test(text)) {
    return { summary: text }
  }
  if (/DN11 暂不支持 IPv6/i.test(text)) {
    return { summary: '不支持 IPv6 目标地址', detail: text }
  }

  // Queue / overload
  if (/queue is full|queue full|overloaded/i.test(text)) {
    return { summary: '节点队列已满，暂时繁忙', detail: text }
  }

  // DNS resolution errors
  if (/no such host/i.test(text)) {
    return { summary: '域名无法解析（域名不存在）', detail: text }
  }
  if (/no IPv4 addresses found/i.test(text)) {
    return { summary: '该域名未配置 IPv4 (A) 记录', detail: text }
  }
  if (/server misbehaving|SERVFAIL|REFUSED/i.test(text)) {
    return { summary: 'DNS 上游解析异常', detail: text }
  }
  if (/resolve .+:.*(timeout|deadline exceeded)/i.test(text) || /lookup .+:.*i\/o timeout/i.test(text)) {
    return { summary: 'DNS 解析超时', detail: text }
  }

  // Connection & routing errors
  if (/connection refused/i.test(text)) {
    return { summary: '目标端口拒绝连接（未开放）', detail: text }
  }
  if (/connection reset by peer|broken pipe/i.test(text)) {
    return { summary: '连接被目标主机重置', detail: text }
  }
  if (/network is unreachable/i.test(text)) {
    return { summary: '目标网络不可达', detail: text }
  }
  if (/no route to host|host is down/i.test(text)) {
    return { summary: '无可用路由到达目标主机', detail: text }
  }

  // TLS / HTTPS errors
  if (/x509:|certificate|tls:/i.test(text)) {
    if (/unknown authority|self-signed|not trusted/i.test(text)) {
      return { summary: 'TLS 证书不受信任（证书无效或为自签证书）', detail: text }
    }
    if (/expired/i.test(text)) {
      return { summary: '目标 HTTPS 证书已过期', detail: text }
    }
    if (/doesn't match|not valid for/i.test(text)) {
      return { summary: 'TLS 证书域名不匹配', detail: text }
    }
    return { summary: 'TLS 安全握手失败', detail: text }
  }

  // HTTP specific errors
  if (/stopped after \d+ redirects/i.test(text)) {
    return { summary: 'HTTP 重定向次数过多（超过 10 次）', detail: text }
  }
  if (/malformed HTTP response|server gave HTTP response to HTTPS client/i.test(text)) {
    return { summary: '目标返回的不是有效的 HTTP/HTTPS 响应', detail: text }
  }
  if (/\bEOF\b/.test(text)) {
    return { summary: '目标提前关闭了连接（无响应内容）', detail: text }
  }

  // Timeout
  if (/context deadline exceeded|i\/o timeout|Client\.Timeout|timed out/i.test(text)) {
    return { summary: '连接或响应超时', detail: text }
  }

  // Agent permission / capability errors
  if (/CAP_NET_RAW|operation not permitted|icmp listen failed/i.test(text)) {
    return { summary: '该节点缺少 ICMP 权限，无法执行探测', detail: text }
  }

  // Context cancelled
  if (/context canceled/i.test(text)) {
    return { summary: '探测已取消', detail: text }
  }

  // Fallback: if message is long or mostly ASCII technical text, keep concise summary + detail
  if (text.length > 48) {
    return { summary: `${text.slice(0, 44)}…`, detail: text }
  }
  return { summary: text }
}

/**
 * Lightweight client-side input validation helpers for probe forms.
 */
export function isLikelyIPv6(input: string): boolean {
  const trimmed = input.trim()
  if (!trimmed) return false
  // Bracketed IPv6 in URL like http://[::1]/ or bare IPv6 with at least two colons
  if (/^\[[0-9a-fA-F:]+\]/.test(trimmed)) return true
  if (trimmed.includes('://')) {
    try {
      const u = new URL(trimmed)
      return u.hostname.startsWith('[') || u.hostname.includes(':')
    } catch {
      return false
    }
  }
  // Bare IPv6 has >= 2 colons (host:port only has 1 colon)
  return (trimmed.match(/:/g)?.length ?? 0) >= 2
}

const STRICT_IPV4_RE = /^(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(?:\.(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/

export function isValidIPv4(input: string): boolean {
  return STRICT_IPV4_RE.test(input)
}

export function validateProbeTarget(
  probeType: 'ping' | 'tcping' | 'http' | 'traceroute' | 'dns',
  rawTarget: string,
  options: { port?: number; dnsServer?: string; selectedNodeCount?: number; onlineNodeCount?: number } = {}
): FriendlyError | null {
  const target = rawTarget.trim()
  if (!target) {
    return createValidationError('请输入测试目标', '目标地址不能为空，请输入域名或 IPv4 地址后再开始测试。')
  }

  if (/\s/.test(target)) {
    return createValidationError('目标地址包含空格', '目标地址中不能包含空格或换行符，请检查输入内容。')
  }

  if (isLikelyIPv6(target)) {
    return createValidationError(
      '暂不支持 IPv6 目标',
      'DN11 测速网络当前仅支持 IPv4 地址及可解析为 IPv4 的域名。',
      '请改用对应的 IPv4 地址或域名重新测试。'
    )
  }

  if (probeType === 'tcping') {
    const port = options.port
    if (port === undefined || !Number.isInteger(port) || port < 1 || port > 65535) {
      return createValidationError('端口号无效', '请输入 1 到 65535 之间的有效 TCP 端口号。', '例如 80、443、22 或 3306。')
    }
  }

  if (probeType === 'http') {
    let urlCandidate = target
    if (!/^https?:\/\//i.test(urlCandidate)) {
      return createValidationError(
        'URL 缺少协议头',
        'HTTP 测速需要包含 http:// 或 https:// 前缀的完整地址。',
        `例如：https://${target} 或 http://${target}`
      )
    }
    try {
      const parsed = new URL(urlCandidate)
      if (!parsed.hostname) {
        return createValidationError('URL 格式不完整', '无法从输入的 URL 中识别主机名，请检查拼写。')
      }
    } catch {
      return createValidationError(
        'URL 格式不正确',
        '请输入合法的 HTTP/HTTPS 网址。',
        '例如：https://service.dn11 或 http://172.16.1.10:8080/health'
      )
    }
  }

  if (probeType === 'dns' && options.dnsServer !== undefined) {
    const dnsServer = options.dnsServer.trim()
    if (dnsServer !== '') {
      if (/\s/.test(dnsServer)) {
        return createValidationError(
          'DNS 服务器地址包含空格',
          'DNS 服务器 IP 地址中不能包含空格或换行符。',
          '请输入合法的 IPv4 地址（例如 172.16.255.53），或留空使用默认 DNS 服务器。'
        )
      }
      if (isLikelyIPv6(dnsServer)) {
        return createValidationError(
          '暂不支持 IPv6 DNS 服务器',
          'DN11 DNS 查询目前仅支持 IPv4 地址作为 DNS 服务器。',
          '请输入合法的 IPv4 地址（例如 172.16.255.53），或留空使用默认 DNS 服务器。'
        )
      }
      if (!isValidIPv4(dnsServer)) {
        return createValidationError(
          'DNS 服务器 IP 格式无效',
          `“${dnsServer}”不是有效的 IPv4 地址（不支持域名、端口号、CIDR 或前导零）。`,
          '请输入合法的 IPv4 地址（例如 172.16.255.53），或留空使用默认 DNS 服务器。'
        )
      }
    }
  }

  if (options.onlineNodeCount !== undefined && options.onlineNodeCount === 0) {
    return {
      code: 'NO_NODES',
      severity: 'warning',
      title: '当前没有在线监测点',
      message: '全网暂无在线的探测节点，暂时无法发起测试。',
      suggestion: '请稍等节点恢复上线后重试。',
      retryable: true
    }
  }

  if (options.selectedNodeCount !== undefined && options.selectedNodeCount === 0 && (options.onlineNodeCount ?? 0) > 0) {
    return createValidationError(
      '未选择探测节点',
      '请至少勾选一个在线监测点，或点击节点栏中的「全选」。'
    )
  }

  return null
}
