import { readonly, ref } from 'vue'
import type { FriendlyError } from '@/utils/errors'

export interface ErrorModalOptions {
  onRetry?: () => void
  retryLabel?: string
}

const currentError = ref<FriendlyError | null>(null)
const retryLabel = ref('重试')
let retryHandler: (() => void) | null = null

export function showErrorModal(err: FriendlyError, options: ErrorModalOptions = {}) {
  currentError.value = err
  retryHandler = options.onRetry ?? null
  retryLabel.value = options.retryLabel ?? '重试'
}

export function closeErrorModal() {
  currentError.value = null
  retryHandler = null
  retryLabel.value = '重试'
}

export function triggerErrorModalRetry() {
  const fn = retryHandler
  closeErrorModal()
  if (fn) {
    fn()
  }
}

export function hasErrorModalRetry(): boolean {
  return retryHandler !== null
}

export function useErrorModal() {
  return {
    currentError: readonly(currentError),
    retryLabel: readonly(retryLabel),
    showErrorModal,
    closeErrorModal,
    triggerErrorModalRetry,
    hasErrorModalRetry
  }
}
