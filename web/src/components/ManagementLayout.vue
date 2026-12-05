<template>
  <div class="management-layout">
    <header class="management-heading">
      <h1>{{ title }}</h1>
      <p>{{ description }}</p>
    </header>
    <nav class="management-tabs" :aria-label="`${title}功能`">
      <RouterLink v-for="tab in tabs" :key="tab.routeName" :to="{ name: tab.routeName }">
        <span aria-hidden="true">{{ tab.icon }}</span>
        {{ tab.label }}
      </RouterLink>
    </nav>
    <RouterView />
  </div>
</template>

<script setup lang="ts">
import { RouterLink, RouterView } from 'vue-router'

defineProps<{
  title: string
  description: string
  tabs: { routeName: string; label: string; icon: string }[]
}>()
</script>

<style scoped>
.management-layout { display: grid; gap: 24px; min-width: 0; }
.management-heading h1 { margin: 0; font-size: clamp(22px, 2.2vw, 28px); line-height: 1.4; }
.management-heading p { margin: 6px 0 0; color: var(--muted); font-size: 13px; }
.management-tabs {
  display: flex; flex-wrap: wrap; gap: 6px; padding: 6px;
  background: var(--panel); border: 1px solid var(--border); border-radius: 12px;
}
.management-tabs a {
  display: flex; align-items: center; justify-content: center; gap: 8px;
  min-height: 44px; padding: 10px 20px; border-radius: 8px;
  color: var(--muted); font-size: 14px;
}
.management-tabs a:hover { background: var(--panel-alt); color: var(--text); }
.management-tabs a.router-link-exact-active {
  background: var(--panel-alt); color: var(--accent); font-weight: 600;
  box-shadow: inset 0 0 0 1px var(--border);
}
@media (max-width: 640px) {
  .management-layout { gap: 18px; }
  .management-tabs { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 4px; }
  .management-tabs a { gap: 6px; padding: 10px 4px; font-size: 13px; }
}
</style>
