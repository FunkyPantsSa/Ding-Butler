import { createRouter, createWebHistory } from 'vue-router'
import { defaultSettingsSection, mobileViewport, settingsSections } from './navigation'
import MoreView from '../views/MoreView.vue'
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
    if (from.name === 'event-detail' && to.name === 'event-detail') return
    if (from.name === 'events' && to.name === 'event-detail' && !window.matchMedia(mobileViewport).matches) return
    if (to.hash) {
      const target = document.getElementById(to.hash.slice(1))
      if (target) return { el: target, top: 18 }
    }
    if (to.path !== from.path || (to.name === 'settings' && to.query.section !== from.query.section)) return { top: 0 }
  },
  routes: [
    { path: '/', name: 'live', component: LiveView },
    { path: '/patrol', name: 'patrol', component: PatrolView, meta: { fromMore: true } },
    { path: '/cameras', name: 'cameras', component: CamerasView, meta: { fromMore: true } },
    { path: '/events', name: 'events', component: EventsView },
    { path: '/events/:eventId', name: 'event-detail', component: EventsView },
    { path: '/more', name: 'more', component: MoreView },
    { path: '/playback', name: 'playback', component: PlaybackView },
    { path: '/report', name: 'report', component: ReportView, meta: { fromMore: true } },
    {
      path: '/settings',
      component: ManagementLayout,
      props: {
        title: '设置与状态',
        directoryName: 'settings',
        directoryTitle: '设置目录',
        defaultEntry: { name: 'settings', query: { section: defaultSettingsSection } },
        groups: [
          { label: '系统设置', entries: settingsSections.map(({ id, label, description }) => ({ routeName: 'settings', section: id, label, description })) },
          { label: '服务状态', entries: [
            { routeName: 'analysis-service', label: '分析服务', description: '检测器、分析帧率与会话' },
            { routeName: 'stream-relay', label: '摄像头中转', description: '连接状态与实测诊断' },
            { routeName: 'media-processing', label: '媒体处理', description: '录像配置、进程与取帧' },
          ] },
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
      name: 'intelligence',
      component: ManagementLayout,
      props: {
        title: '智能配置',
        directoryName: 'intelligence',
        directoryTitle: '配置目录',
        defaultEntry: { name: 'alert-rules' },
        groups: [{ entries: [
          { routeName: 'alert-rules', label: '自定义规则', description: '创建、编辑与试运行' },
          { routeName: 'alerts', label: '内置告警', description: '场景开关与触发阈值' },
          { routeName: 'calibration', label: '区域标定', description: '摄像头区域与底图' },
          { routeName: 'models', label: '模型管理', description: '检测模型与运行环境' },
        ] }],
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
      name: 'data',
      component: ManagementLayout,
      props: {
        title: '数据与存储',
        directoryName: 'data',
        directoryTitle: '数据目录',
        defaultEntry: { name: 'cleanup' },
        groups: [{ entries: [
          { routeName: 'cleanup', label: '清理中心', description: '保留策略、清理预览与后台任务' },
          { routeName: 'database', label: '数据库', description: '表占用、业务数据与历史清理' },
          { routeName: 'storage', label: '对象存储', description: '用量、录像归档与文件回收' },
          { routeName: 'redis', label: 'Redis', description: '实例指标、项目键与缓存清理' },
        ] }],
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
