import { requestJSON } from './client'

export interface PatrolBox { x: number; y: number; w: number; h: number }
export interface PatrolPosition {
  provider: string
  token: string
  name: string
  region?: PatrolBox
  question?: string
  reference_version?: string
  view_ref?: string
  reset_reference?: boolean
}
export interface PatrolPlan {
  revision: number
  enabled: boolean
  interval_seconds: number
  settle_seconds: number
  comparison_mode?: 'latest' | 'fixed'
  next_at: number
  provider_binding?: string
  home: PatrolPosition
  points: PatrolPosition[]
}
export interface PatrolPoint {
  ordinal: number
  capture_state: string
  vision_state: string
  model_state: string
  image_ref?: string
  previous_ref?: string
  image_expired?: boolean
  previous_expired?: boolean
  previous_at?: number
  reason?: string
  frame: { captured_at: number; session: string; sequence: number }
  comparison: { area_ratio: number; boxes?: PatrolBox[]; previous_boxes?: PatrolBox[]; algorithm_version?: string; reason?: string }
  model: { answer?: string; reason?: string; queue_ms?: number; runtime_ms?: number }
}
export interface PatrolRun {
  run_id: string
  trigger: 'manual' | 'scheduled'
  plan: PatrolPlan
  created_at: number
  finished_at: number
  phase: string
  current_ordinal: number
  return_state: string
  calibration_state: string
  stop_requested: boolean
  reason?: string
  summary?: PatrolRunSummary
  points?: PatrolPoint[]
}

export interface PatrolRunSummary {
  captured: number
  changed: number
  unchanged: number
  references: number
  failed: number
  skipped: number
  awaiting_confirmation: number
  pending: number
  review_pending: number
}

const path = (stream: string) => `/streams/${encodeURIComponent(stream)}`
const detail = (stream: string, run: string) => `${path(stream)}/patrol-runs/${encodeURIComponent(run)}`
export const patrolAPI = {
  plan: (stream: string) => requestJSON<{plan: PatrolPlan | null}>(`${path(stream)}/patrol-plan`),
  save: (stream: string, plan: PatrolPlan) => requestJSON<{plan: PatrolPlan}>(`${path(stream)}/patrol-plan`, {
    method: 'PUT', body: JSON.stringify(plan),
  }),
  run: (stream: string, key: string) => requestJSON<{run_id: string}>(`${path(stream)}/patrol-runs`, {
    method: 'POST', headers: { 'Idempotency-Key': key },
  }),
  history: (stream: string, filter: string, cursor = '') => requestJSON<{runs: PatrolRun[]; next_cursor: string}>(
    `${path(stream)}/patrol-runs?${new URLSearchParams({filter, cursor})}`,
  ),
  detail: (stream: string, run: string) => requestJSON<PatrolRun>(detail(stream, run)),
  stop: (stream: string, run: string) => requestJSON<PatrolRun>(`${detail(stream, run)}/stop`, { method: 'POST' }),
  confirm: (stream: string, run: string, ordinal: number) =>
    requestJSON<PatrolRun>(`${detail(stream, run)}/points/${ordinal}/confirm`, { method: 'POST' }),
  image: (ref: string) => `${import.meta.env.VITE_API_BASE || '/api'}/media/${encodeURIComponent(ref)}`,
}

export const patrolLabels: Record<string, string> = {
  queued: '等待开始', capturing: '正在采集', returning: '正在归位', done: '采集结束',
  pending: '等待处理', captured: '已拍摄', failed: '失败', skipped: '已跳过', off: '关闭',
  awaiting_confirmation: '等待确认视角', reference: '已建立参考图', changed: '有变化',
  unchanged: '无明显变化', unclear: '无法判断', verified: '已核验',
  confirmed_by_user: '由用户确认', not_required: '未离开看护位', unconfirmed: '归位待确认',
  manual_override: '人工接管', view_stale: '区域规则暂停', restored: '标定已恢复',
  calibration_pending: '标定待确认', calibration_changed: '巡视期间标定已修改',
  calibration_analysis_off: '实时分析已停用，区域规则待恢复', calibration_was_stale: '离位前的标定未生效',
  calibration_view_mismatch: '看护视角与标定底图不匹配', not_configured: '未配置区域看护',
  device_busy: '设备已有控制任务', manual_takeover: '人工接管', stopped: '已请求停止',
  interrupted: '服务中断后恢复', preset_missing: '预置位已删除，请重新绑定',
  preset_unavailable: '无法读取预置位', binding_changed: '接入绑定已变化，请重新绑定',
  configuration_changed: '预置位列表已变化', position_unconfirmed: '点位视角未确认',
  movement_unconfirmed: '转动指令结果未知', frame_timeout: '未取得真实新帧',
  frame_unstable: '画面仍在移动', exposure_unstable: '曝光尚未稳定', frame_corrupt: '画面花屏，未用作参考图',
  alignment_failed: '无法对齐背景', infrared_switch: '疑似昼夜红外切换',
  archive_unavailable: '图片归档失败', image_unavailable: '本次图片不可用',
  reference_unavailable: '参考图不可用', analyzer_unavailable: '图像分析服务暂不可用',
  reference_newer: '参考图晚于本次采样', insufficient_overlap: '有效关注区域过小',
  invalid_image: '图片无法解码', return_unconfirmed: '无法核验看护位',
  model_queue_full: '模型复核队列已满', model_unavailable: '模型未启用或不可用',
  model_timeout: '模型复核超时', model_invalid_output: '模型回答无法解析',
  model_configuration: '模型服务配置无效', no_change: '画面无明显变化',
  no_reference: '已建立参考图', crop_too_small: '变化区域图片过小',
  crop_unavailable: '变化区域无法裁剪', control_lost: '设备控制权已变更',
}
