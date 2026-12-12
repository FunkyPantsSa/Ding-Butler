<template>
  <div class="more-view">
    <h1 class="page-title">更多</h1>
    <div class="more-groups">
      <section v-for="group in moreGroups" :key="group.id" class="card">
        <h2 v-if="group.links.length > 1">{{ group.id === 'nav-configuration' ? '设备与智能' : group.label }}</h2>
        <RouterLink v-for="link in group.links" :key="link.to" :to="link.to">
          <NavIcon :path="link.icon" />{{ link.label }} <span aria-hidden="true">›</span>
        </RouterLink>
      </section>
    </div>
    <div class="session card">
      <span>实时连接 · {{ connected ? '在线' : '重连中' }}</span>
      <button v-if="canLogout" type="button" class="btn" :disabled="authBusy" @click="$emit('logout')">退出登录</button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { RouterLink } from 'vue-router'
import NavIcon from '../components/NavIcon.vue'
import { moreGroups } from '../router/navigation'

defineProps<{ connected: boolean; canLogout: boolean; authBusy: boolean }>()
defineEmits<{ logout: [] }>()
</script>

<style scoped>
.more-view { display: grid; gap: 16px; max-width: 720px; }
.more-groups { display: grid; gap: 16px; }
.more-groups .card { padding: 8px 16px; }
.more-groups h2 { margin: 8px 0 4px; font-size: 14px; color: var(--muted); }
.more-groups a { display: flex; align-items: center; gap: 12px; min-height: 48px; }
.more-groups a + a { border-top: 1px solid var(--border); }
.more-groups a svg { color: var(--accent); }
.more-groups a span { margin-left: auto; color: var(--muted); }
.session { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; }
</style>
