import { requestJSON } from './client'

export interface StreamDiagnostics {
  stream_id: string
  source_type: string
  source: string
  model?: string
  subtype: string
  running: boolean
  mock_mode: boolean
  producers: number
  consumers: number
  source_tracks: Array<{ kind: string; codec: string; clock_rate?: number; channels?: number }>
  output_tracks: Array<{ kind: string; codec: string; clock_rate?: number; channels?: number }>
  received_bytes: number
  sent_bytes: number
  warnings: string[]
  relay_video: { codec_name: string; profile: string; width: number; height: number; pix_fmt: string; avg_frame_rate: string; bit_rate: string } | null
  probe_status: string
  mp4_mode: string
}

export type QualityProbeState = 'queued' | 'running' | 'completed' | 'failed' | 'cancelling' | 'cancelled'
export type QualityProbeCandidateStatus = 'queued' | 'running' | 'success' | 'connect_failed' | 'timeout' | 'no_video' | 'probe_unavailable' | 'cancelled' | 'internal_error'

export interface QualityProbeOptions { channel: string; subdid: string }
export interface QualityProbeResult {
  subtype: string
  status: QualityProbeCandidateStatus
  probe_status: string
  video: {
    codec_name: string
    profile: string
    width: number
    height: number
    pix_fmt: string
    avg_frame_rate: string
    declared_bit_rate_bps: number | null
  } | null
  average_receive_bitrate_bps: number | null
  measurement_window_seconds: number | null
  audio_tracks: string[]
}
export interface QualityProbeTask {
  probe_id: string
  stream_id: string
  state: QualityProbeState
  candidate_count: number
  completed_candidates: number
  current_candidate: string | null
  created_at: string
  started_at: string | null
  finished_at: string | null
  results: QualityProbeResult[]
  warnings: string[]
}

export const streamDiagnosticsAPI = {
  get: (id: string) => requestJSON<StreamDiagnostics>(`/streams/${encodeURIComponent(id)}/diagnostics`),
  setQuality: (id: string, settings: { subtype: string; channel: string; subdid: string }) =>
    requestJSON<{ ok: boolean; reconnected: boolean; subtype: string; channel: string; subdid: string }>(
      `/streams/${encodeURIComponent(id)}/quality`, { method: 'POST', body: JSON.stringify(settings) },
    ),
  startProbe: (id: string, options: QualityProbeOptions) =>
    requestJSON<QualityProbeTask>(`/streams/${encodeURIComponent(id)}/quality-probes`, { method: 'POST', body: JSON.stringify(options) }),
  getProbe: (id: string, probeID: string) =>
    requestJSON<QualityProbeTask>(`/streams/${encodeURIComponent(id)}/quality-probes/${encodeURIComponent(probeID)}`),
  cancelProbe: (id: string, probeID: string) =>
    requestJSON<{ ok: boolean; state: QualityProbeState }>(`/streams/${encodeURIComponent(id)}/quality-probes/${encodeURIComponent(probeID)}`, { method: 'DELETE' }),
}
