import { computed, onMounted, onUnmounted, ref } from 'vue'
import { fetchMeta, fetchNodes } from '@/api/client'
import { showErrorModal } from '@/composables/useErrorModal'
import type { MetaInfo, PublicNodeInfo } from '@/types/api'
import { toFriendlyError, type FriendlyError } from '@/utils/errors'

const nodes = ref<PublicNodeInfo[]>([])
const meta = ref<MetaInfo | null>(null)
const loading = ref(false)
const loadError = ref<FriendlyError | null>(null)
let hasNotifiedLoadError = false
let refCount = 0
let timer: number | undefined

async function refresh(manual = false) {
  loading.value = true
  try {
    const [nodeList, metaData] = await Promise.all([fetchNodes(), fetchMeta()])
    nodes.value = nodeList
    meta.value = metaData
    loadError.value = null
    hasNotifiedLoadError = false
  } catch (err) {
    const friendly = toFriendlyError(err, { action: '获取监测点列表' })
    loadError.value = friendly
    // Only pop modal on first failure or explicit manual retry to avoid 10s polling spam
    if (manual || !hasNotifiedLoadError) {
      hasNotifiedLoadError = true
      const isAdminPath = typeof window !== 'undefined' && window.location.pathname.startsWith('/admin')
      if (!isAdminPath) {
        showErrorModal(friendly, {
          retryLabel: '重新连接',
          onRetry: () => {
            void refresh(true)
          }
        })
      }
    }
  } finally {
    loading.value = false
  }
}

function clearLoadError() {
  loadError.value = null
}

export function useNodes() {
  onMounted(() => {
    refCount++
    if (refCount === 1) {
      void refresh()
      timer = window.setInterval(() => {
        void refresh()
      }, 10000)
    }
  })

  onUnmounted(() => {
    refCount--
    if (refCount <= 0 && timer !== undefined) {
      window.clearInterval(timer)
      timer = undefined
      refCount = 0
    }
  })

  const onlineNodes = computed(() => nodes.value.filter((n) => n.status === 'online'))

  const regions = computed(() => {
    const set = new Set<string>()
    for (const n of onlineNodes.value) {
      if (n.region) set.add(n.region)
    }
    return Array.from(set).sort()
  })

  const groups = computed(() => {
    const set = new Set<string>()
    for (const n of onlineNodes.value) {
      if (n.group) set.add(n.group)
    }
    return Array.from(set).sort()
  })

  return {
    nodes,
    onlineNodes,
    meta,
    regions,
    groups,
    loading,
    loadError,
    clearLoadError,
    refresh
  }
}
