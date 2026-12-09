<template>
  <RouterLink :to="to" custom v-slot="{ href }">
    <a :href="href" class="parent-link" :class="{ 'mobile-only': mobileOnly }" @click="goUp">
      <NavIcon path="m14 6-6 6 6 6" />
      {{ label }}
    </a>
  </RouterLink>
</template>

<script setup lang="ts">
import { RouterLink, useRouter, type RouteLocationRaw } from 'vue-router'
import NavIcon from './NavIcon.vue'

const props = defineProps<{ to: RouteLocationRaw; label: string; mobileOnly?: boolean }>()
const router = useRouter()

function goUp(event: MouseEvent) {
  if (event.defaultPrevented || event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
  event.preventDefault()
  if (router.options.history.state.back === router.resolve(props.to).fullPath) {
    router.back()
  } else {
    void router.replace(props.to)
  }
}
</script>

<style scoped>
.parent-link {
  display: inline-flex; align-items: center; justify-self: start; gap: 5px;
  min-height: 44px; padding: 6px 12px 6px 7px; border: 1px solid var(--border);
  border-radius: 8px; background: var(--panel); color: var(--accent); font-size: 14px; font-weight: 600;
}
.parent-link:hover { background: var(--selected); }
.mobile-only { display: none; }
@media (max-width: 760px), (orientation: landscape) and (max-height: 500px) and (pointer: coarse) {
  .mobile-only { display: inline-flex; }
}
</style>
