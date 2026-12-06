import { requestJSON, type AlertSeverity, type AlertRuleConfig } from './client'

export type RuleTrigger = 'detection.match' | 'zone.entered' | 'zone.exited' | 'zone.dwell_threshold' | 'window.count_reached' | 'attribute.threshold' | 'legacy.builtin'
export interface RuleDefinition {
  schema_version: 1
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
    window?: { window_ms: number; min_hits: number; trigger_mode?: 'threshold_crossing' | 'every_hit'; count_scope?: 'camera' | 'target' }
    confidence_threshold?: number
    attribute?: { name: string; operator: string; value: number }
  }
  legacy?: AlertRuleConfig
  then: {
    event_type: string
    severity: AlertSeverity
    channels: 'inherit'
    deduplication: 'once_per_visit' | 'rule_camera' | 'rule_entity_session' | 'rule_zone'
    cooldown_seconds: number
    repeat_every_seconds?: number
  }
}
export interface AlertCapability {
  id: string; label: string; attributes?: Record<string, unknown>; supports: string[]; spatial: boolean
  status: string; reason?: string
}
export interface AlertRuleRecord {
  id: string; revision: number; builtin_key?: string; definition: RuleDefinition; summary: string
  runtime_status: string; reason?: string; created_at?: number; updated_at?: number
}
export interface RuleValidation {
  valid: boolean; errors: Array<{ field: string; message: string }>; summary: string
  runtime_status?: string; reason?: string; warnings?: string[]
}
export interface RuleSimulation {
  matches: Array<Record<string, unknown>>; steps: Array<Record<string, unknown>>; history_incomplete: boolean
  truncated?: boolean
  limitations: string[]; from: number; to: number; observation_count: number
}
export const alertRulesAPI = {
  capabilities: (streamId = '') => requestJSON<{ capabilities: AlertCapability[]; confidence_threshold: number }>(`/alert-capabilities${streamId ? `?stream_id=${encodeURIComponent(streamId)}` : ''}`),
  list: () => requestJSON<{ rules: AlertRuleRecord[] }>('/alert-rules'),
  get: (id: string) => requestJSON<AlertRuleRecord>(`/alert-rules/${encodeURIComponent(id)}`),
  create: (definition: RuleDefinition) => requestJSON<AlertRuleRecord>('/alert-rules', { method: 'POST', body: JSON.stringify({ definition }) }),
  update: (id: string, revision: number, definition: RuleDefinition) => requestJSON<AlertRuleRecord>(`/alert-rules/${encodeURIComponent(id)}`, { method: 'PUT', body: JSON.stringify({ definition, revision }) }),
  archive: (id: string, revision: number) => requestJSON<{ deleted: boolean }>(`/alert-rules/${encodeURIComponent(id)}?revision=${revision}`, { method: 'DELETE' }),
  validate: (definition: RuleDefinition) => requestJSON<RuleValidation>('/alert-rules/validate', { method: 'POST', body: JSON.stringify({ definition }) }),
  simulate: (id: string, from: number, to: number) => requestJSON<RuleSimulation>(`/alert-rules/${encodeURIComponent(id)}/simulate`, { method: 'POST', body: JSON.stringify({ from, to, limit: 1000 }) }),
  simulateDraft: (definition: RuleDefinition, from: number, to: number) => requestJSON<RuleSimulation>('/alert-rules/simulate', { method: 'POST', body: JSON.stringify({ definition, from, to, limit: 1000 }) }),
}
