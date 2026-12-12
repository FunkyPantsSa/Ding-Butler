<template>
  <div class="management-layout" :class="{ 'detail-open': activeEntry }">
    <header class="workspace-heading">
      <ParentLink v-if="activeEntry" mobile-only :to="directory" :label="`返回${directoryTitle}`" />
      <ParentLink v-else mobile-only to="/more" label="返回更多" />
      <h1 ref="heading" class="page-title" tabindex="-1">{{ title }}</h1>
    </header>

    <nav class="card workspace-directory" :aria-label="directoryTitle">
      <h2>{{ directoryTitle }}</h2>
      <div v-for="group in groups" :key="group.label || directoryTitle" class="directory-group">
        <h3 v-if="group.label">{{ group.label }}</h3>
        <ul>
          <li v-for="entry in group.entries" :key="entry.section || entry.routeName">
            <RouterLink :to="entryTarget(entry)" custom v-slot="{ href, navigate }">
              <a :href="href" :aria-current="activeEntry === entry ? 'page' : undefined" @click="navigate">
                <span>
                  <strong>{{ entry.label }}</strong>
                  <small>{{ (entry.section && settingsValues[entry.section]) || entry.description }}</small>
                </span>
                <NavIcon path="m10 6 6 6-6 6" />
              </a>
            </RouterLink>
          </li>
        </ul>
      </div>
    </nav>

    <div v-show="activeEntry" ref="panel" class="workspace-detail" role="region" :aria-label="activeEntry?.label" tabindex="-1">
      <RouterView v-slot="{ Component }">
        <KeepAlive include="AlertRulesView">
          <component :is="Component" v-bind="route.name === 'settings' ? { onDirectoryValues: updateSettingsValues } : {}" />
        </KeepAlive>
      </RouterView>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, RouterView, useRoute, useRouter, type RouteLocationNamedRaw } from 'vue-router'
import { mobileViewport, type SettingsSection } from '../router/navigation'
import NavIcon from './NavIcon.vue'
import ParentLink from './ParentLink.vue'

type DirectoryEntry = { routeName: string; section?: SettingsSection; label: string; description: string }
type DirectoryGroup = { label?: string; entries: DirectoryEntry[] }

const props = defineProps<{
  title: string
  directoryName: string
  directoryTitle: string
  defaultEntry: RouteLocationNamedRaw
  groups: DirectoryGroup[]
}>()

const route = useRoute()
const router = useRouter()
const heading = ref<HTMLElement>()
const panel = ref<HTMLElement>()
const settingsValues = ref<Partial<Record<SettingsSection, string>>>({})
const activeEntry = computed(() => props.groups.flatMap(group => group.entries)
  .find(entry => entry.routeName === route.name && (!entry.section || entry.section === route.query.section)))
const directory = computed(() => {
  const { section, ...query } = route.query
  return { name: props.directoryName, query: route.name === 'settings' ? query : undefined }
})

function entryTarget(entry: DirectoryEntry): RouteLocationNamedRaw {
  return entry.section
    ? { name: entry.routeName, query: { ...directory.value.query, section: entry.section } }
    : { name: entry.routeName }
}

function updateSettingsValues(values: Partial<Record<SettingsSection, string>>) {
  settingsValues.value = values
}

const viewport = window.matchMedia(mobileViewport)
function openDesktopDefault() {
  if (!viewport.matches && !activeEntry.value && route.name === props.directoryName) {
    void router.replace({
      ...props.defaultEntry,
      query: { ...route.query, ...props.defaultEntry.query },
      hash: route.hash,
    })
  }
}

onMounted(() => {
  viewport.addEventListener('change', openDesktopDefault)
  openDesktopDefault()
})
onUnmounted(() => viewport.removeEventListener('change', openDesktopDefault))

watch(() => route.fullPath, () => {
  openDesktopDefault()
  if (viewport.matches && !route.hash) (activeEntry.value ? panel.value : heading.value)?.focus({ preventScroll: true })
}, { flush: 'post' })
</script>

<style scoped>
.management-layout {
  display: grid; grid-template-columns: clamp(164px, 18vw, 244px) minmax(0, 1fr);
  align-items: start; gap: 20px clamp(16px, 2vw, 30px); min-width: 0;
}
.workspace-heading { display: grid; grid-column: 1 / -1; gap: 8px; }
.workspace-directory { padding: clamp(12px, 1.4vw, 20px); }
.workspace-directory h2 { margin: 0 0 14px; font-size: 18px; }
.directory-group + .directory-group { margin-top: 16px; }
.directory-group h3 { margin: 0 0 8px; color: var(--muted); font-size: 13px; font-weight: 600; }
.directory-group ul { display: grid; gap: 6px; margin: 0; padding: 0; list-style: none; }
.directory-group a {
  display: flex; align-items: center; justify-content: space-between; gap: 8px; min-height: 56px;
  padding: 9px 11px; border: 1px solid transparent; border-radius: var(--radius-control); background: var(--panel-alt); line-height: 1.4;
}
.directory-group a:hover { border-color: var(--accent); }
.directory-group a[aria-current] { color: var(--accent); background: var(--selected); border-color: transparent; }
.directory-group strong { font-size: 15px; font-weight: 650; }
.directory-group small { display: block; margin-top: 3px; color: var(--muted); font-size: 12px; }
.directory-group svg { width: 16px; height: 16px; color: var(--muted); }
.workspace-detail { min-width: 0; container: management-panel / inline-size; }
.workspace-detail:focus, .workspace-heading h1:focus { outline: none; }

@media (max-width: 760px), (orientation: landscape) and (max-height: 500px) and (pointer: coarse) {
  .management-layout { grid-template-columns: minmax(0, 1fr); gap: 12px; }
  .detail-open .workspace-directory { display: none; }
  .detail-open .page-title { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  .directory-group a { min-height: 58px; }
}
</style>
