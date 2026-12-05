import { createRouter, createWebHistory } from 'vue-router'
import LiveView from '../views/LiveView.vue'
import CamerasView from '../views/CamerasView.vue'
import EventsView from '../views/EventsView.vue'
import PlaybackView from '../views/PlaybackView.vue'
import CalibrationView from '../views/CalibrationView.vue'
import ReportView from '../views/ReportView.vue'
import SettingsView from '../views/SettingsView.vue'
import AlertsView from '../views/AlertsView.vue'
import AlertRulesView from '../views/AlertRulesView.vue'
import DatabaseView from '../views/DatabaseView.vue'
import ModelsView from '../views/ModelsView.vue'
import StorageView from '../views/StorageView.vue'
import RedisView from '../views/RedisView.vue'
import AnalysisStatusView from '../views/AnalysisStatusView.vue'
import StreamRelayView from '../views/StreamRelayView.vue'
import ManagementLayout from '../components/ManagementLayout.vue'

export default createRouter({
  history: createWebHistory(),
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
        description: '管理系统配置、接入账号，查看分析服务与摄像头中转状态。',
        tabs: [
          { routeName: 'settings', label: '系统设置', icon: '⚙️' },
          { routeName: 'analysis-service', label: '分析服务', icon: '📈' },
          { routeName: 'stream-relay', label: 'go2rtc 与米家', icon: '🔄' },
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
      redirect: { name: 'database' },
      props: {
        title: '数据与存储',
        description: '管理业务数据、媒体对象与 Redis 缓存，查看占用并清理历史数据。',
        tabs: [
          { routeName: 'database', label: '数据库', icon: '🗄️' },
          { routeName: 'storage', label: '对象存储', icon: '🪣' },
          { routeName: 'redis', label: 'Redis', icon: '⚡' },
        ],
      },
      children: [
        { path: '/database', name: 'database', component: DatabaseView },
        { path: '/storage', name: 'storage', component: StorageView },
        { path: '/redis', name: 'redis', component: RedisView },
      ],
    },
  ],
})
