<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'
import ErrorModal from '@/components/ErrorModal.vue'

const route = useRoute()
const isAdminRoute = computed(() => route.path.startsWith('/admin'))
</script>

<template>
  <div class="app-shell">
    <header class="top-nav">
      <div class="top-nav-inner">
        <div class="nav-left">
          <RouterLink to="/" class="brand">
            <span class="brand-logo">11DOG</span>
          </RouterLink>

          <nav v-if="!isAdminRoute" class="nav-tabs">
            <RouterLink to="/" class="nav-tab">Ping 测试</RouterLink>
            <RouterLink to="/tcping" class="nav-tab">TCPing</RouterLink>
            <RouterLink to="/http" class="nav-tab">HTTP 测速</RouterLink>
            <RouterLink to="/traceroute" class="nav-tab">路由追踪</RouterLink>
            <RouterLink to="/dns" class="nav-tab">DNS 查询</RouterLink>
          </nav>

          <nav v-else class="nav-tabs">
            <span class="nav-tab router-link-active">运维管理后台</span>
            <RouterLink to="/" class="nav-tab">返回测速前台</RouterLink>
          </nav>
        </div>
      </div>
    </header>

    <main class="container">
      <RouterView />
    </main>

    <ErrorModal />
  </div>
</template>
