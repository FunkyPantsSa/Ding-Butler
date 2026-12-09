export const navigation = [
  { id: 'nav-care', label: '日常看护', links: [
    { to: '/', label: '实时看护', short: '看护', icon: 'M2 12s3.5-6 10-6 10 6 10 6-3.5 6-10 6S2 12 2 12Z M15 12a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z' },
    { to: '/patrol', label: '智能巡视', short: '巡视', icon: 'M4 9V4h5m6 0h5v5m0 6v5h-5m-6 0H4v-5m5-3a3 3 0 1 0 6 0 3 3 0 1 0-6 0Z' },
    { to: '/events', label: '事件时间线', short: '事件', icon: 'M5 3v18 M9 6h10 M9 12h7 M9 18h10' },
    { to: '/playback', label: '录像回放', short: '回放', icon: 'M3 5h18v14H3Z M10 9l5 3-5 3Z' },
    { to: '/report', label: '看护日报', short: '日报', icon: 'M4 4v16h16 M8 16v-4 M13 16V8 M18 16V5' },
  ] },
  { id: 'nav-configuration', label: '设备与配置', links: [
    { to: '/cameras', label: '摄像头管理', short: '摄像头', icon: 'M3 7h12v10H3Z M15 10l6-3v10l-6-3' },
    { to: '/intelligence', label: '智能配置', short: '智能', icon: 'M12 2 4 6v6c0 4 3.5 7 8 10 4.5-3 8-6 8-10V6l-8-4Z M9 12l2 2 4-4' },
  ] },
  { id: 'nav-data', label: '数据与存储', links: [
    { to: '/data', label: '数据与存储', short: '数据', icon: 'M20 6c0 1.7-3.6 3-8 3S4 7.7 4 6s3.6-3 8-3 8 1.3 8 3Z M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6 M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3' },
  ] },
  { id: 'nav-settings', label: '设置与状态', links: [
    { to: '/settings', label: '设置与状态', short: '设置', icon: 'M4 6h5m4 0h7M4 12h10m4 0h2M4 18h2m4 0h10M9 3v6m5 0v6m-8 0v6' },
  ] },
]
const careLinks = navigation[0].links
export const bottomLinks = [
  ...['/', '/events', '/playback'].map(path => careLinks.find(item => item.to === path)!),
  { to: '/more', label: '更多', short: '更多', icon: 'M5 12h.01M12 12h.01M19 12h.01' },
]
export const moreGroups = navigation.map(group => ({
  ...group,
  links: group.links.filter(link => !bottomLinks.some(item => item.to === link.to)),
}))

export const settingsSections = [
  { id: 'appearance', label: '外观', description: '主题' },
  { id: 'notifications', label: '通知渠道', description: 'Webhook、飞书和 QQ' },
  { id: 'security', label: '登录安全', description: '会话有效期与管理员密码' },
  { id: 'media-access', label: '媒体访问', description: '实时画面、快照和录像' },
  { id: 'mijia', label: '米家接入', description: '小米账号与摄像头' },
] as const

export const defaultSettingsSection = 'notifications'
export type SettingsSection = typeof settingsSections[number]['id']

export function eventLink(id: string) {
  return { name: 'event-detail', params: { eventId: id } }
}

export const mobileViewport = '(max-width: 760px), (orientation: landscape) and (max-height: 500px) and (pointer: coarse)'
