<template>
  <div class="management-layout">
    <header class="section-switcher">
      <h1 class="page-title">{{ title }}</h1>
      <nav class="management-tabs" :aria-label="`${title}功能`">
        <RouterLink v-for="tab in tabs" :key="tab.routeName" :to="{ name: tab.routeName }">
          {{ tab.label }}
        </RouterLink>
      </nav>
    </header>
    <RouterView />
  </div>
</template>

<script setup lang="ts">
import { RouterLink, RouterView } from 'vue-router'

defineProps<{
  title: string
  tabs: { routeName: string; label: string }[]
}>()
</script>

<style scoped>
.management-layout { display: grid; grid-template-columns: minmax(0, 1fr); gap: 22px; min-width: 0; }
.section-switcher { display: grid; gap: 12px; border-bottom: 1px solid var(--border); }
.management-tabs { display: flex; flex-wrap: wrap; gap: 4px; min-width: 0; }
.management-tabs a {
  display: grid; place-items: center; min-height: 44px; padding: 7px 14px;
  border-bottom: 2px solid transparent; border-radius: 7px 7px 0 0;
  color: var(--muted); font-size: 14px; text-align: center; overflow-wrap: anywhere;
}
.management-tabs a:hover { color: var(--text); background: var(--panel); }
.management-tabs a.router-link-exact-active {
  color: var(--accent); border-bottom-color: currentColor; background: var(--panel-alt); font-weight: 650;
}
.management-tabs a:focus-visible { outline-offset: -3px; }
@media (max-width: 640px) {
  .section-switcher { gap: 8px; }
  .management-layout { gap: 14px; }
  .management-tabs { display: grid; grid-auto-flow: column; grid-auto-columns: minmax(0, 1fr); gap: 0; }
  .management-tabs a { padding: 6px 2px; font-size: 13px; }
}
</style>
