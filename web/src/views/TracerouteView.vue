<script setup lang="ts">
import { ref, watch } from 'vue'
import NodeFilterBar from '@/components/NodeFilterBar.vue'
import SummaryStatsBar from '@/components/SummaryStatsBar.vue'
import TracerouteResult from '@/components/TracerouteResult.vue'
import { useNodes } from '@/composables/useNodes'
import { useProbeTask } from '@/composables/useProbeTask'
import { validateProbeTarget } from '@/utils/errors'
import { exportSnapshotCSV, exportSnapshotJSON } from '@/utils/export'

const { nodes, onlineNodes } = useNodes()
const { snapshot, resultsList, running, setError, clearError, startSingle, stopAll } = useProbeTask()

const target = ref('')
const selectedNodeIDs = ref<string[]>([])
const ipFilter = ref('')
const initializedSelection = ref(false)

watch(
  onlineNodes,
  (list) => {
    if (!initializedSelection.value && list.length > 0) {
      // Default select up to first 5 online nodes for traceroute to avoid overwhelming nodes, user can select all.
      selectedNodeIDs.value = list.slice(0, 5).map((n) => n.id)
      initializedSelection.value = true
    }
  },
  { immediate: true }
)

function handleStart() {
  const err = validateProbeTarget('traceroute', target.value, {
    selectedNodeCount: selectedNodeIDs.value.length,
    onlineNodeCount: onlineNodes.value.length
  })
  if (err) {
    setError(err)
    return
  }
  clearError()
  ipFilter.value = ''
  void startSingle({
    type: 'traceroute',
    target: target.value.trim(),
    node_ids: selectedNodeIDs.value.length > 0 ? selectedNodeIDs.value : undefined,
    mode: 'single'
  })
}
</script>

<template>
  <div>
    <div class="card">
      <div class="card-body">
        <form class="probe-form-row" @submit.prevent="handleStart">
          <div class="target-input-wrap">
            <span class="target-prefix">Traceroute</span>
            <input
              v-model="target"
              type="text"
              class="target-input"
              placeholder="172.16.20.1"
            />
          </div>

          <button v-if="!running" type="submit" class="btn btn-primary" :disabled="!target.trim()">
            开始追踪
          </button>
          <button v-else type="button" class="btn btn-danger" @click="stopAll">
            取消追踪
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
      <TracerouteResult :results="resultsList" />
    </template>
  </div>
</template>
