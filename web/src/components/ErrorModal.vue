<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  closeErrorModal,
  hasErrorModalRetry,
  triggerErrorModalRetry,
  useErrorModal
} from '@/composables/useErrorModal'

const { currentError, retryLabel } = useErrorModal()

const showDetail = ref(false)
const copied = ref(false)

const canRetry = computed(() => Boolean(currentError.value?.retryable && hasErrorModalRetry()))

watch(currentError, () => {
  showDetail.value = false
  copied.value = false
})

function handleKeydown(ev: KeyboardEvent) {
  if (ev.key === 'Escape' && currentError.value) {
    closeErrorModal()
  }
}

async function copyDetail() {
  if (!currentError.value?.detail) return
  try {
    await navigator.clipboard.writeText(currentError.value.detail)
    copied.value = true
    window.setTimeout(() => {
      copied.value = false
    }, 1800)
  } catch {
    // ignore clipboard errors
  }
}

onMounted(() => {
  window.addEventListener('keydown', handleKeydown)
})

onUnmounted(() => {
  window.removeEventListener('keydown', handleKeydown)
})
</script>

<template>
  <Teleport to="body">
    <Transition name="err-modal-fade">
      <div
        v-if="currentError"
        class="err-modal-backdrop"
        role="dialog"
        aria-modal="true"
        :aria-labelledby="'err-modal-title'"
        @click.self="closeErrorModal"
      >
        <div class="err-modal-card" :class="`err-modal-card--${currentError.severity}`">
          <div class="err-modal-header">
            <div class="err-modal-icon" aria-hidden="true">
              <svg v-if="currentError.severity === 'error'" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fill-rule="evenodd"
                  d="M10 18a8 8 0 100-16 8 8 0 000 16zM8.28 7.22a.75.75 0 00-1.06 1.06L8.94 10l-1.72 1.72a.75.75 0 101.06 1.06L10 11.06l1.72 1.72a.75.75 0 101.06-1.06L11.06 10l1.72-1.72a.75.75 0 00-1.06-1.06L10 8.94 8.28 7.22z"
                  clip-rule="evenodd"
                />
              </svg>
              <svg v-else-if="currentError.severity === 'warning'" viewBox="0 0 20 20" fill="currentColor">
                <path
                  fill-rule="evenodd"
                  d="M8.485 2.495c.673-1.167 2.357-1.167 3.03 0l6.28 10.875c.673 1.167-.17 2.625-1.516 2.625H3.72c-1.347 0-2.189-1.458-1.515-2.625L8.485 2.495zM10 5a.75.75 0 01.75.75v3.5a.75.75 0 01-1.5 0v-3.5A.75.75 0 0110 5zm0 9a1 1 0 100-2 1 1 0 000 2z"
                  clip-rule="evenodd"
                />
              </svg>
              <svg v-else viewBox="0 0 20 20" fill="currentColor">
                <path
                  fill-rule="evenodd"
                  d="M18 10a8 8 0 11-16 0 8 8 0 0116 0zm-7-4a1 1 0 11-2 0 1 1 0 012 0zM9 9a.75.75 0 000 1.5h.253a.25.25 0 01.244.304l-.459 2.066A1.75 1.75 0 0010.747 15H11a.75.75 0 000-1.5h-.253a.25.25 0 01-.244-.304l.459-2.066A1.75 1.75 0 009.253 9H9z"
                  clip-rule="evenodd"
                />
              </svg>
            </div>
            <h3 id="err-modal-title" class="err-modal-title">{{ currentError.title }}</h3>
            <button
              type="button"
              class="err-modal-close"
              title="关闭"
              aria-label="关闭弹窗"
              @click="closeErrorModal"
            >
              ×
            </button>
          </div>

          <div class="err-modal-body">
            <p class="err-modal-msg">{{ currentError.message }}</p>

            <div v-if="currentError.suggestion" class="err-modal-suggestion">
              <strong>处理建议：</strong>{{ currentError.suggestion }}
            </div>

            <div v-if="currentError.detail" class="err-modal-detail-wrap">
              <button
                type="button"
                class="err-modal-detail-toggle"
                @click="showDetail = !showDetail"
              >
                {{ showDetail ? '收起技术详情' : '查看技术详情' }}
              </button>
              <div v-if="showDetail" class="err-modal-detail-box">
                <code class="mono">{{ currentError.detail }}</code>
                <button type="button" class="err-modal-copy-btn" @click="copyDetail">
                  {{ copied ? '已复制' : '复制' }}
                </button>
              </div>
            </div>
          </div>

          <div class="err-modal-footer">
            <template v-if="canRetry">
              <button type="button" class="btn btn-outline btn-sm err-modal-btn" @click="closeErrorModal">
                知道了
              </button>
              <button type="button" class="btn btn-primary btn-sm err-modal-btn" @click="triggerErrorModalRetry">
                {{ retryLabel }}
              </button>
            </template>
            <button
              v-else
              type="button"
              class="btn btn-primary btn-sm err-modal-btn"
              @click="closeErrorModal"
            >
              我知道了
            </button>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.err-modal-backdrop {
  position: fixed;
  inset: 0;
  z-index: 1000;
  background: rgba(15, 23, 42, 0.48);
  backdrop-filter: blur(2px);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}

.err-modal-card {
  width: 100%;
  max-width: 440px;
  background: #ffffff;
  border-radius: 12px;
  border: 1px solid var(--border-color);
  box-shadow:
    0 20px 25px -5px rgba(15, 23, 42, 0.16),
    0 8px 10px -6px rgba(15, 23, 42, 0.1);
  overflow: hidden;
}

.err-modal-header {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 16px 18px 12px;
  border-bottom: 1px solid #f1f5f9;
}

.err-modal-icon {
  flex-shrink: 0;
  width: 24px;
  height: 24px;
}

.err-modal-icon svg {
  width: 100%;
  height: 100%;
  display: block;
}

.err-modal-card--error .err-modal-icon {
  color: #dc2626;
}

.err-modal-card--warning .err-modal-icon {
  color: #d97706;
}

.err-modal-card--info .err-modal-icon {
  color: #2563eb;
}

.err-modal-title {
  flex: 1;
  margin: 0;
  font-size: 15.5px;
  font-weight: 700;
  color: var(--text-primary);
  line-height: 1.35;
}

.err-modal-close {
  flex-shrink: 0;
  border: none;
  background: transparent;
  color: var(--text-muted);
  font-size: 20px;
  line-height: 1;
  width: 28px;
  height: 28px;
  border-radius: 6px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  transition: all 0.12s ease;
}

.err-modal-close:hover {
  background: #f1f5f9;
  color: var(--text-primary);
}

.err-modal-body {
  padding: 14px 18px 16px;
  font-size: 13.5px;
  line-height: 1.6;
  color: var(--text-secondary);
}

.err-modal-msg {
  margin: 0;
  color: var(--text-primary);
  word-break: break-word;
}

.err-modal-suggestion {
  margin-top: 10px;
  padding: 9px 11px;
  border-radius: 7px;
  font-size: 12.5px;
  line-height: 1.5;
}

.err-modal-card--error .err-modal-suggestion {
  background: #fef2f2;
  border: 1px solid #fecaca;
  color: #991b1b;
}

.err-modal-card--warning .err-modal-suggestion {
  background: #fffbeb;
  border: 1px solid #fde68a;
  color: #92400e;
}

.err-modal-card--info .err-modal-suggestion {
  background: #eff6ff;
  border: 1px solid #bfdbfe;
  color: #1e40af;
}

.err-modal-detail-wrap {
  margin-top: 10px;
}

.err-modal-detail-toggle {
  border: none;
  background: none;
  padding: 0;
  font-size: 12px;
  color: var(--text-muted);
  text-decoration: underline;
  text-underline-offset: 2px;
  cursor: pointer;
}

.err-modal-detail-toggle:hover {
  color: var(--text-primary);
}

.err-modal-detail-box {
  margin-top: 6px;
  padding: 8px 10px;
  border-radius: 6px;
  background: #f8fafc;
  border: 1px solid var(--border-color);
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  font-size: 11.5px;
  color: var(--text-secondary);
  word-break: break-all;
  max-height: 140px;
  overflow-y: auto;
}

.err-modal-copy-btn {
  flex-shrink: 0;
  border: 1px solid var(--border-strong);
  background: #fff;
  color: var(--text-secondary);
  border-radius: 4px;
  padding: 2px 8px;
  font-size: 11px;
  cursor: pointer;
}

.err-modal-copy-btn:hover {
  border-color: var(--brand-blue);
  color: var(--brand-blue);
}

.err-modal-footer {
  padding: 12px 18px;
  background: #f8fafc;
  border-top: 1px solid #f1f5f9;
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}

.err-modal-btn {
  min-width: 76px;
  height: 34px;
  padding: 0 14px;
  font-size: 13px;
}

.err-modal-fade-enter-active,
.err-modal-fade-leave-active {
  transition: opacity 0.16s ease;
}

.err-modal-fade-enter-active .err-modal-card,
.err-modal-fade-leave-active .err-modal-card {
  transition: transform 0.16s ease, opacity 0.16s ease;
}

.err-modal-fade-enter-from,
.err-modal-fade-leave-to {
  opacity: 0;
}

.err-modal-fade-enter-from .err-modal-card,
.err-modal-fade-leave-to .err-modal-card {
  opacity: 0;
  transform: scale(0.95) translateY(-6px);
}
</style>
