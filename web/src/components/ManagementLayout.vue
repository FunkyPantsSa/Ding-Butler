<template>
  <div class="management-layout">
    <header class="management-heading">
      <h1>{{ title }}</h1>
      <p>{{ description }}</p>
    </header>
    <nav class="management-tabs" :class="{ 'three-tabs': tabs.length === 3, 'four-tabs': tabs.length === 4 }" :aria-label="`${title}功能`">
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
.management-layout {
  display: grid; grid-template-columns: minmax(0, 1fr); gap: 24px;
  width: 100%; max-width: var(--management-width); min-width: 0; margin-inline: auto;
}
.management-heading { min-width: 0; }
.management-heading h1 { margin: 0; font-size: clamp(24px, 2.4vw, 32px); line-height: 1.3; letter-spacing: -.025em; }
.management-heading p { max-width: 76ch; margin: 8px 0 0; color: var(--muted); font-size: 14px; line-height: 1.65; }
.management-tabs {
  display: flex; flex-wrap: wrap; gap: 8px; min-width: 0;
  padding: 4px; border: 1px solid var(--border); border-radius: 12px;
  background: rgba(255, 255, 255, .018);
}
.management-tabs a {
  position: relative; display: flex; align-items: center; justify-content: center; gap: 8px;
  min-width: 0; min-height: 42px; padding: 8px 14px;
  border: 1px solid transparent; border-radius: 9px; color: var(--muted); font-size: 14px;
  transition: background .16s ease, color .16s ease, border-color .16s ease;
}
.management-tabs a > span { flex-shrink: 0; }
.management-tabs a:hover { color: var(--text); background: rgba(255, 255, 255, .035); }
.management-tabs a.router-link-exact-active {
  color: #b9eaff; font-weight: 600; background: rgba(56, 189, 248, .12);
  border-color: rgba(56, 189, 248, .2);
}
.management-tabs a.router-link-exact-active::after { content: none; }
@media (max-width: 640px) {
  .management-layout { gap: 18px; }
  .management-tabs { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 5px; }
  .management-tabs.three-tabs { grid-template-columns: repeat(3, minmax(0, 1fr)); }
  .management-tabs a { gap: 6px; padding: 8px 6px; font-size: 13px; }
}
@media (max-width: 360px) {
  .management-tabs.three-tabs a { gap: 3px; padding-inline: 3px; font-size: 12px; }
}
</style>
