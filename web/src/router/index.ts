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
const StorageView = () => import('../views/StorageView.vue')
const RedisView = () => import('../views/RedisView.vue')
const AnalysisStatusView = () => import('../views/AnalysisStatusView.vue')
const StreamRelayView = () => import('../views/StreamRelayView.vue')

export default createRouter({
  history: createWebHistory(),
  scrollBehavior(to, _from, savedPosition) {
    if (savedPosition) return savedPosition
    if (to.hash === '#analysis-runtime') return { el: to.hash, top: 18 }
  },
  routes: [
    { path: '/', name: 'live', component: LiveView },
    { path: '/cameras', name: 'cameras', component: CamerasView },
    { path: '/events', name: 'events', component: EventsView },
    { path: '/playback', name: 'playback', component: PlaybackView },
    { path: '/report', name: 'report', component: ReportView },
    {
      path: '/settings',
      component: ManagementLayout,
      props: {
        title: '设置与状态',
        description: '管理告警通知、登录安全和设备接入。',
        tabs: [
          { routeName: 'settings', label: '系统设置', icon: '⚙️' },
          { routeName: 'analysis-service', label: '分析服务', icon: '📈' },
          { routeName: 'stream-relay', label: '摄像头中转', icon: '🔄' },
        ],
      },
      children: [
        { path: '', name: 'settings', component: SettingsView },
        { path: 'analysis-service', name: 'analysis-service', component: AnalysisStatusView },
        { path: 'stream-relay', name: 'stream-relay', component: StreamRelayView },
      ],
    },
    {
      path: '/intelligence',
      component: ManagementLayout,
      redirect: { name: 'alert-rules' },
      props: {
        title: '智能配置',
        description: '配置告警规则、标定看护区域，管理分析模型。',
        tabs: [
          { routeName: 'alert-rules', label: '自定义规则', icon: '🔔' },
          { routeName: 'alerts', label: '内置告警', icon: '📋' },
          { routeName: 'calibration', label: '区域标定', icon: '📐' },
          { routeName: 'models', label: '模型管理', icon: '🧠' },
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
        description: '查看后台清理进度，管理历史数据、媒体对象与 Redis 缓存。',
        tabs: [
          { routeName: 'cleanup', label: '清理中心', icon: '🧹' },
          { routeName: 'database', label: '数据库', icon: '🗄️' },
          { routeName: 'storage', label: '对象存储', icon: '🪣' },
          { routeName: 'redis', label: 'Redis', icon: '⚡' },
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
