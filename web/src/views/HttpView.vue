<script setup lang="ts">
import { ref, watch } from 'vue'
import LatencyVisual from '@/components/LatencyVisual.vue'
import NodeFilterBar from '@/components/NodeFilterBar.vue'
import ResultTable from '@/components/ResultTable.vue'
import SummaryStatsBar from '@/components/SummaryStatsBar.vue'
import { useNodes } from '@/composables/useNodes'
import { useProbeTask } from '@/composables/useProbeTask'
import { validateProbeTarget } from '@/utils/errors'
import { exportSnapshotCSV, exportSnapshotJSON } from '@/utils/export'

const { nodes, onlineNodes } = useNodes()
const { snapshot, resultsList, running, setError, clearError, startSingle } = useProbeTask()

const target = ref('')
const method = ref('GET')
const selectedNodeIDs = ref<string[]>([])
const ipFilter = ref('')
const initializedSelection = ref(false)

watch(
  onlineNodes,
  (list) => {
    if (!initializedSelection.value && list.length > 0) {
      selectedNodeIDs.value = list.map((n) => n.id)
      initializedSelection.value = true
    }
  },
  { immediate: true }
)

function buildReq() {
  return {
    type: 'http' as const,
    target: target.value.trim(),
    node_ids: selectedNodeIDs.value.length > 0 ? selectedNodeIDs.value : undefined,
    mode: 'single' as const,
    params: {
      http: {
        method: method.value
      }
    }
  }
}

function validateBeforeSubmit(): boolean {
  const err = validateProbeTarget('http', target.value, {
    selectedNodeCount: selectedNodeIDs.value.length,
    onlineNodeCount: onlineNodes.value.length
  })
  if (err) {
    setError(err)
    return false
  }
  clearError()
  return true
}

function handleSingle() {
  if (!validateBeforeSubmit()) return
  ipFilter.value = ''
  void startSingle(buildReq())
}
</script>

<template>
  <div>
    <div class="card">
      <div class="card-body">
        <form class="probe-form-row" @submit.prevent="handleSingle">
          <div class="target-input-wrap">
            <span class="target-prefix">HTTP(S)</span>
            <input
              v-model="target"
              type="text"
              class="target-input"
              placeholder="https://service.dn11"
            />
          </div>

          <div class="inline-field">
            <label>方法</label>
            <select v-model="method">
              <option value="GET">GET</option>
              <option value="HEAD">HEAD</option>
            </select>
          </div>

          <button type="submit" class="btn btn-primary" :disabled="!target.trim() || running">
            {{ running ? '测速中...' : '单次测速' }}
          </button>
        </form>

        <NodeFilterBar v-model:selected-ids="selectedNodeIDs" :nodes="nodes" />
      </div>
    </div>

    <template v-if="snapshot">
      <SummaryStatsBar
        :snapshot="snapshot"
        v-model:selected-i-p-filter="ipFilter"
        @export-csv="exportSnapshotCSV(snapshot)"
        @export-json="exportSnapshotJSON(snapshot)"
      />
      <LatencyVisual :results="resultsList" />
      <ResultTable probe-type="http" :results="resultsList" :ip-filter="ipFilter" @clear-ip-filter="ipFilter = ''" />
    </template>
  </div>
</template>
