import { requestJSON, type AlertSeverity, type AlertRuleConfig, type VisitEvidence } from './client'

export type RuleTrigger = 'detection.match' | 'zone.entered' | 'zone.exited' | 'zone.dwell_threshold' | 'window.count_reached' | 'attribute.threshold' | 'presence.started' | 'zone.visit_recorded' | 'presence.accumulated_dwell' | 'legacy.builtin'
export type RuleStatisticsScope = 'overall' | 'track'
export type RuleCooldownScope = 'once_per_visit' | 'rule_camera' | 'rule_entity_session' | 'rule_zone'

export interface RuleDefinition {
  schema_version: 1 | 2
  name: string
  description?: string
  enabled: boolean
  scope: { stream_ids: string[]; modes?: string[]; schedule?: { start: string; end: string; timezone: string } }
  when: {
    event: RuleTrigger
    entity: { capability: string; attributes?: Record<string, string> }
    zone_id?: string
    confirmation?: { inside_hits: number; outside_hits: number; lost_grace_ms: number; max_observation_gap_ms?: number }
    duration_ms?: number
    statistics_scope?: RuleStatisticsScope
    accumulation_window_ms?: number
    window?: { window_ms: number; min_hits: number; trigger_mode?: 'threshold_crossing' | 'every_hit'; count_scope?: 'camera' | 'target' }
    confidence_threshold?: number
    attribute?: { name: string; operator: string; value: number }
  }
  legacy?: AlertRuleConfig
  then: {
    action?: 'record_only' | 'record_and_alert'
    event_type?: string
    severity?: AlertSeverity | ''
    channels?: 'inherit' | ''
    deduplication?: RuleCooldownScope | ''
    cooldown_seconds?: number
    repeat_every_seconds?: number
  }
}
export interface AlertCapability {
  id: string; label: string; attributes?: Record<string, unknown>; supports: string[]; spatial: boolean
  status: string; reason?: string
  frame_triggers?: RuleTrigger[]
  streams?: { stream_id: string; status: string; reason?: string; analysis_frame_version?: number }[]
}
export interface AlertRuleRecord {
  id: string; revision: number; builtin_key?: string; definition: RuleDefinition; summary: string
  runtime_status: string; reason?: string; created_at?: number; updated_at?: number
}
export interface RuleValidation {
  valid: boolean; errors: Array<{ field: string; message: string }>; summary: string
  runtime_status?: string; reason?: string; warnings?: string[]
}
export interface RuleSimulationStep {
  event_id: string
  wall_time_ms: number
  matched: boolean
  reason: string
  evidence?: VisitEvidence & {
    zone_name?: string
    track_id?: string
    transition?: string
  }
}

export interface RuleSimulation {
  matches: RuleSimulationStep[]
  steps: RuleSimulationStep[]
  known_detections?: {
    event_id: string
    stream_id: string
    session_id: string
    track_id: string
    wall_time_ms: number
    raw_species?: string
  }[]
  history_incomplete: boolean
  truncated?: boolean
  limitations: string[]
  from: number
  to: number
  observation_count: number
}
export const alertRulesAPI = {
  capabilities: (streamId = '') => requestJSON<{ capabilities: AlertCapability[]; confidence_threshold: number }>(`/alert-capabilities${streamId ? `?stream_id=${encodeURIComponent(streamId)}` : ''}`),
  list: () => requestJSON<{ rules: AlertRuleRecord[] }>('/alert-rules'),
  get: (id: string) => requestJSON<AlertRuleRecord>(`/alert-rules/${encodeURIComponent(id)}`),
  create: (definition: RuleDefinition) => requestJSON<AlertRuleRecord>('/alert-rules', { method: 'POST', body: JSON.stringify({ definition }) }),
  update: (id: string, revision: number, definition: RuleDefinition) => requestJSON<AlertRuleRecord>(`/alert-rules/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify({ definition, revision }) }),
  archive: (id: string, revision: number) => requestJSON<{ deleted: boolean }>(`/alert-rules/${encodeURIComponent(id)}?revision=${revision}`, { method: 'DELETE' }),
  validate: (definition: RuleDefinition) => requestJSON<RuleValidation>('/alert-rules/validate', { method: 'POST', body: JSON.stringify({ definition }) }),
  simulate: (id: string, from: number, to: number, signal?: AbortSignal) => requestJSON<RuleSimulation>(`/alert-rules/${encodeURIComponent(id)}/simulate`, { method: 'POST', signal, body: JSON.stringify({ from, to, limit: 1000 }) }),
  simulateDraft: (definition: RuleDefinition, from: number, to: number, signal?: AbortSignal) => requestJSON<RuleSimulation>('/alert-rules/simulate', { method: 'POST', signal, body: JSON.stringify({ definition, from, to, limit: 1000 }) }),
}
