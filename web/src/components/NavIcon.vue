<template>
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.65"
    stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path :d="path" /></svg>
</template>

<script setup lang="ts">
defineProps<{ path: string }>()
</script>

<style scoped>
svg { width: 20px; height: 20px; flex: none; }
</style>
