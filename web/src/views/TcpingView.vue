<script setup lang="ts">
import { ref, watch } from 'vue'
import ContinuousChart from '@/components/ContinuousChart.vue'
import ContinuousTable from '@/components/ContinuousTable.vue'
import LatencyVisual from '@/components/LatencyVisual.vue'
import NodeFilterBar from '@/components/NodeFilterBar.vue'
import ResultTable from '@/components/ResultTable.vue'
import SummaryStatsBar from '@/components/SummaryStatsBar.vue'
import { useNodes } from '@/composables/useNodes'
import { useProbeTask } from '@/composables/useProbeTask'
import { validateProbeTarget } from '@/utils/errors'
import { exportContinuousCSV, exportContinuousJSON, exportSnapshotCSV, exportSnapshotJSON } from '@/utils/export'

const { nodes, onlineNodes } = useNodes()
const {
  mode,
  snapshot,
  continuousSession,
  resultsList,
  running,
  continuous,
  setError,
  clearError,
  startSingle,
  startContinuous,
  pauseContinuous,
  resumeContinuous,
  clearContinuous,
  stopAll
} = useProbeTask()

const target = ref('')
const port = ref(80)
const selectedNodeIDs = ref<string[]>([])
const checkedChartIDs = ref<string[]>([])
const chartSelectionSeeded = ref(false)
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

watch(
  () => (continuousSession.value ? Object.keys(continuousSession.value.nodes) : []),
  (keys) => {
    if (!chartSelectionSeeded.value && keys.length > 0) {
      checkedChartIDs.value = keys.slice(0, 6)
      chartSelectionSeeded.value = true
    }
  }
)

function buildReq(taskMode: 'single' | 'continuous' = 'single') {
  return {
    type: 'tcping' as const,
    target: target.value.trim(),
    node_ids: selectedNodeIDs.value.length > 0 ? selectedNodeIDs.value : undefined,
    mode: taskMode,
    params: {
      tcping: {
        port: port.value
      }
    }
  }
}

function validateBeforeSubmit(): boolean {
  const err = validateProbeTarget('tcping', target.value, {
    port: port.value,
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
  void startSingle(buildReq('single'))
}

function handleContinuous() {
  if (!validateBeforeSubmit()) return
  ipFilter.value = ''
  chartSelectionSeeded.value = false
  checkedChartIDs.value = []
  void startContinuous(buildReq('continuous'))
}
</script>

<template>
  <div>
    <div class="card">
      <div class="card-body">
        <form class="probe-form-row" @submit.prevent="handleSingle">
          <div class="target-input-wrap">
            <span class="target-prefix">TCPing</span>
            <input
              v-model="target"
              type="text"
              class="target-input"
              placeholder="172.16.0.1"
            />
          </div>

          <div class="inline-field">
            <label>端口</label>
            <input v-model.number="port" type="number" min="1" max="65535" style="width: 68px" />
          </div>

          <button type="submit" class="btn btn-primary" :disabled="!target.trim() || (running && !continuous)">
            {{ running && !continuous ? '探测中...' : '单次测试' }}
          </button>

          <button
            v-if="!continuous"
            type="button"
            class="btn btn-success"
            :disabled="!target.trim() || (running && !continuous)"
            @click="handleContinuous"
          >
            持续测试
          </button>
          <button v-else type="button" class="btn btn-danger" @click="stopAll">
            停止测试
          </button>
        </form>

        <NodeFilterBar v-model:selected-ids="selectedNodeIDs" :nodes="nodes" />
      </div>
    </div>

    <!-- Continuous Test Mode (ITDog style) -->
    <template v-if="mode === 'continuous' && continuousSession">
      <ContinuousChart
        :session="continuousSession"
        v-model:checked-chart-i-ds="checkedChartIDs"
        @pause="pauseContinuous"
        @resume="resumeContinuous"
        @clear="clearContinuous"
        @export-csv="exportContinuousCSV(continuousSession)"
        @export-json="exportContinuousJSON(continuousSession)"
      />
      <ContinuousTable :session="continuousSession" v-model:checked-chart-i-ds="checkedChartIDs" />
    </template>

    <!-- Single-Shot Mode -->
    <template v-else-if="mode === 'single' && snapshot">
      <SummaryStatsBar
        :snapshot="snapshot"
        v-model:selected-i-p-filter="ipFilter"
        @export-csv="exportSnapshotCSV(snapshot)"
        @export-json="exportSnapshotJSON(snapshot)"
      />
      <LatencyVisual :results="resultsList" />
      <ResultTable probe-type="tcping" :results="resultsList" :ip-filter="ipFilter" @clear-ip-filter="ipFilter = ''" />
    </template>
  </div>
</template>
