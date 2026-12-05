import { requestJSON } from './client'

export type PresetCapabilityState = 'supported' | 'unsupported' | 'unknown'

export interface PresetProbeResult {
  stream_id: string
  checked_at: string
  source: 'xiaomi_miot'
  status: PresetCapabilityState
  reason: string
  message: string
  model: string
  presets: Array<{ token: string; name: string }>
  capabilities: Record<'list' | 'goto' | 'set' | 'remove', PresetCapabilityState>
  warnings: string[]
}

export const presetProbeAPI = {
  check: (id: string, signal?: AbortSignal) => requestJSON<PresetProbeResult>(
    `/streams/${encodeURIComponent(id)}/preset-probe`,
    { method: 'POST', body: '{}', signal },
  ),
}
