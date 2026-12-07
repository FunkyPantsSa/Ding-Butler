import { createRouter, createWebHistory } from 'vue-router'
import ManagementLayout from '../components/ManagementLayout.vue'

const LiveView = () => import('../views/LiveView.vue')
const CamerasView = () => import('../views/CamerasView.vue')
const EventsView = () => import('../views/EventsView.vue')
const PlaybackView = () => import('../views/PlaybackView.vue')
const CalibrationView = () => import('../views/CalibrationView.vue')
const ReportView = () => import('../views/ReportView.vue')
const SettingsView = () => import('../views/SettingsView.vue')
const AlertsView = () => import('../views/AlertsView.vue')
const AlertRulesView = () => import('../views/AlertRulesView.vue')
const DatabaseView = () => import('../views/DatabaseView.vue')
const CleanupView = () => import('../views/CleanupView.vue')
const ModelsView = () => import('../views/ModelsView.vue')
const PatrolView = () => import('../views/PatrolView.vue')
const StorageView = () => import('../views/StorageView.vue')
const RedisView = () => import('../views/RedisView.vue')
const AnalysisStatusView = () => import('../views/AnalysisStatusView.vue')
const StreamRelayView = () => import('../views/StreamRelayView.vue')
const MediaProcessingView = () => import('../views/MediaProcessingView.vue')

export default createRouter({
  history: createWebHistory(),
  scrollBehavior(to, from, savedPosition) {
    if (savedPosition) return savedPosition
    if (to.hash) {
      const target = document.getElementById(to.hash.slice(1))
      if (target) return { el: target, top: 18 }
    }
    if (to.path !== from.path) return { top: 0 }
  },
  routes: [
    { path: '/', name: 'live', component: LiveView },
    { path: '/patrol', name: 'patrol', component: PatrolView },
    { path: '/cameras', name: 'cameras', component: CamerasView },
    { path: '/events', name: 'events', component: EventsView },
    { path: '/playback', name: 'playback', component: PlaybackView },
    { path: '/report', name: 'report', component: ReportView },
    {
      path: '/settings',
      component: ManagementLayout,
      props: {
        title: '设置与状态',
        tabs: [
          { routeName: 'settings', label: '系统设置' },
          { routeName: 'analysis-service', label: '分析服务' },
          { routeName: 'stream-relay', label: '摄像头中转' },
          { routeName: 'media-processing', label: '媒体处理' },
        ],
      },
      children: [
        { path: '', name: 'settings', component: SettingsView, props: route => ({ section: typeof route.query.section === 'string' ? route.query.section : undefined }) },
        { path: 'analysis-service', name: 'analysis-service', component: AnalysisStatusView },
        { path: 'stream-relay', name: 'stream-relay', component: StreamRelayView },
        { path: 'media-processing', name: 'media-processing', component: MediaProcessingView },
      ],
    },
    {
      path: '/intelligence',
      component: ManagementLayout,
      redirect: { name: 'alert-rules' },
      props: {
        title: '智能配置',
        tabs: [
          { routeName: 'alert-rules', label: '自定义规则' },
          { routeName: 'alerts', label: '内置告警' },
          { routeName: 'calibration', label: '区域标定' },
          { routeName: 'models', label: '模型管理' },
        ],
      },
      children: [
        { path: '/alert-rules', name: 'alert-rules', component: AlertRulesView },
        { path: '/alerts', name: 'alerts', component: AlertsView },
        { path: '/calibration', name: 'calibration', component: CalibrationView },
        { path: '/models', name: 'models', component: ModelsView },
      ],
    },
    {
      path: '/data',
      component: ManagementLayout,
      redirect: { name: 'cleanup' },
      props: {
        title: '数据与存储',
        tabs: [
          { routeName: 'cleanup', label: '清理中心' },
          { routeName: 'database', label: '数据库' },
          { routeName: 'storage', label: '对象存储' },
          { routeName: 'redis', label: 'Redis' },
        ],
      },
      children: [
        { path: '/cleanup', name: 'cleanup', component: CleanupView },
        { path: '/database', name: 'database', component: DatabaseView },
        { path: '/storage', name: 'storage', component: StorageView },
        { path: '/redis', name: 'redis', component: RedisView },
      ],
    },
  ],
})
