import { authSession, handleUnauthorized, type SessionTiming } from '../auth/session'

const API_BASE = import.meta.env.VITE_API_BASE || '/api'

export interface AuthResponse extends SessionTiming {
  authenticated: boolean
  username: string
  auth_optional: boolean
  must_change_password: boolean
}

export interface LoginResponse extends SessionTiming {
  ok: boolean
  username: string
  must_change_password: boolean
}

export interface StreamItem {
  id: string
  name: string
  mi_device_id: string
  internal_rtsp_url: string
  mode: 'away' | 'home' | 'pet' | 'night'
  enabled: boolean
  calibration_stale: boolean
  calibration_version?: number
  analysis_active?: boolean
  analysis_resolution: 'original' | '1080p' | '720p' | '480p' | '360p'
  analysis_fps: number
}

export interface StreamPreset {
  id?: number
  stream_id: string
  preset_id: number
  name: string
  created_at?: number
}

export interface CalibrationVersion {
  id: number
  stream_id: string
  version: number
  preset_id: number
  resolution_w: number
  resolution_h: number
  polygons: Record<string, Array<{ id?: string; name: string; points: number[][]; enabled?: boolean }>>
  snapshot_ref: string
  snapshot_url: string | null
  created_at: number
}

export interface BusinessEvent {
  id: string
  stream_id: string
  event_type: string
  severity: 'high' | 'medium' | 'low'
  dedup_key?: string
  detection_event_ids?: string[]
  summary: string
  status: string
  snapshot_url?: string
  clip_url?: string
  clip_mime_type?: string
  clip_status?: 'pending' | 'processing' | 'failed' | 'ready'
  clip_start_wall_ms?: number
  clip_end_wall_ms?: number
  occurred_at: number
  bbox?: { x: number; y: number; w: number; h: number } | null
  bbox_type?: string
  rule_id?: string
  rule_name?: string
  rule_version?: number
  trigger_evidence?: {
    capability?: string; species?: string; track_id?: string; session_id?: string
    zone_id?: string; zone_name?: string; transition?: string; visit_id?: string
    entry_wall_ms?: number; exit_wall_ms?: number; exit_confirmed_wall_ms?: number; observed_duration_ms?: number | null
    detection_event_ids?: string[]; [key: string]: unknown
  } | null
}

export interface RecordingSegment {
  segment_id: string
  stream_id: string
  start_wall_ms: number
  end_wall_ms: number
  codec: string
  media_url: string
  mime_type?: string
}

export interface EventStats {
  total: number
  pending: number
  acked: number
  false_positive: number
  high: number
}

export interface EventListResponse {
  events: BusinessEvent[]
  page?: number
  page_size?: number
  has_more?: boolean
}

export interface DetectionEvent {
  event_id: string
  session_id?: string
  type: string
  confidence: number
  bbox?: { x: number; y: number; w: number; h: number } | null
  track_id?: string
  wall_time_ms: number
}

export interface LiveDetectionsResp {
  stream_id: string
  session_id: string
  analysis_active: boolean
  wall_time_ms: number | null
  frame_age_ms: number | null
  frame_width: number
  frame_height: number
  confidence_threshold: number
  detections: DetectionEvent[]
}

export interface RecordingCleanupPreview {
  preview_token: string
  expires_at: number
  retain_hours: number
  stream_id: string
  before_ms: number
  candidates_count: number
  protected_count: number
  size_bytes: number
  total_candidates_count?: number
  total_size_bytes?: number
  all_batches?: boolean
  partial: boolean
}

export interface RecordingCleanupResult {
  deleted_count: number
  deleted_refs: number
  skipped_count: number
  failed_count: number
  freed_bytes: number
  next_preview_token?: string
  remaining_count?: number
  partial: boolean
}

export interface RecordingStorageStatus {
  storage_mode: 'local' | 's3'
  archive_retention_days: number
  local_cache_minutes: number
  archived_count: number
  pending_count: number
  unavailable_count: number
  archived_bytes: number
  last_upload_error?: string
}

export interface RecordingArchiveResult {
  uploaded_count: number
  failed_count: number
  pending_count: number
  partial: boolean
}

export interface RecordingExport {
  export_id: string
  stream_id: string
  start_wall_ms: number
  end_wall_ms: number
  filename: string
  size_bytes: number
  download_url: string
  expires_at: number
}

export interface PlaybackDetectionsResp {
  detections: DetectionEvent[]
  confidence_threshold?: number
  has_more: boolean
  next_cursor: string
}

export interface LiveTokenResp {
  stream_id: string
  token: string
  expires_at: number
  webrtc_url: string
  mp4_url: string
  mjpeg_url: string
  frame_url: string
}

export interface MiLoginResp {
  status: 'ok' | 'need_2fa' | 'need_browser_confirm' | 'error'
  message?: string
  masked_target?: string
  notification_url?: string
  user_id?: string
}

export type AlertSeverity = 'low' | 'medium' | 'high'

export interface AlertRuleConfig {
  enabled: boolean
  severity: AlertSeverity
  cooldown_seconds: number
  window_seconds?: number
  min_hits?: number
  duration_seconds?: number
  still_seconds?: number
  lying_seconds?: number
  min_signals?: number
  energy_threshold?: number
  stgcn_threshold?: number
}

export interface AlertSettings {
  rules: Record<string, AlertRuleConfig>
}

export interface DatabaseTableInfo {
  name: string
  label: string
  description: string
  row_count: number
  oldest_at: number | null
  newest_at: number | null
}

export interface DatabaseOverview {
  driver: string
  size_bytes: number
  size_kind: string
  tables: DatabaseTableInfo[]
  retain_days: number
  notes: string[]
}

export interface DatabaseTablePage {
  table: string
  columns: string[]
  rows: Record<string, unknown>[]
  total: number
  page: number
  page_size: number
}

export type DatabaseCleanupScope = 'detections' | 'history'
export interface DatabaseCleanupPreview {
  scope: DatabaseCleanupScope
  retain_hours: number
  before_ms: number
  counts: Record<string, number>
}

export interface RedisKeyInfo {
  key: string
  type: string
  ttl_ms: number
  length: number
  category: string
  protected: boolean
}

export interface RedisOverview {
  available: boolean
  mode: 'embedded' | 'external'
  db: number
  total_keys: number
  scope: string
  cleanup_scopes: string[]
  categories: Array<{ category: string; count: number }>
  scan_complete: boolean
  warnings: string[]
}

export interface RedisKeyPage { items: RedisKeyInfo[]; next_cursor: string; limit: number }
export interface RedisKeyDetail extends RedisKeyInfo { value_preview: string; redacted: boolean }
export interface RedisCleanupPreview {
  preview_token: string
  expires_at: string
  scope: 'cache'
  keys: RedisKeyInfo[]
  count: number
  truncated: boolean
  next_cursor: string
  warnings: string[]
}

export interface StorageObject {
  key: string
  size_bytes: number
  last_modified: number
  kind: 'snapshot' | 'event' | 'clip' | 'basemap' | 'segment' | 'recording' | 'unknown'
  protected: boolean
  referenced: boolean
  protection_reason: string
}

export interface StorageOverview {
  driver: 'local' | 's3'
  bucket: string
  prefix: string
  objects_count: number
  size_bytes: number
  protected_count: number
  referenced_count: number
  scanned_count: number
  partial: boolean
  scope: string
  cleanup_supported: boolean
}

export interface StorageObjectPage {
  driver: 'local' | 's3'
  bucket: string
  prefix: string
  directory: string
  directories: StorageDirectory[]
  objects: StorageObject[]
  next_cursor: string
  partial: boolean
}

export interface StorageDirectory {
  key: string
  name: string
  size_bytes: number
  objects_count: number
  last_modified: number
  size_partial: boolean
  size_error: boolean
}

export interface StorageCleanupPreview {
  preview_token: string
  expires_at: number
  retain_days: number
  cutoff: number
  candidates_count: number
  size_bytes: number
  protected_count: number
  referenced_count: number
  scanned_count: number
  partial: boolean
  next_cursor: string
  objects: StorageObject[]
}

export type ModelProfile = 'auto' | 'macos' | 'linux' | 'windows' | 'fp32'

export interface ModelDownloadJob {
  id: string
  model_id: string
  profile: string
  variant: string
  status: 'queued' | 'downloading' | 'verifying' | 'completed' | 'failed'
  downloaded_bytes: number
  total_bytes: number
  error: string
  filename: string
  created_at: number
  updated_at: number
}

export interface AnalyzerModel {
  id: string
  name: string
  description: string
  filename: string
  downloadable: boolean
  installed: boolean
  size_bytes: number
  variant: string
  source: string
  sha256: string
  download_size_bytes: number
  license: string
  manual_reason?: string
  installed_variant?: string
}

export interface AnalyzerModelsResponse {
  environment: {
    system: string
    architecture: string
    providers: string[]
    recommended_profile: string
    model_dir: string
  }
  selected_profile: string
  profiles: Array<{ id: string; label: string; description: string }>
  models: AnalyzerModel[]
  jobs: ModelDownloadJob[]
}

export interface AnalyzerSessionStatus {
  session_id: string
  status: 'running' | 'stalled' | string
  decode_fps: number
  inference_fps: number
  infer_latency_ms: number
  queue_depth: number
  queue_capacity: number
  frames_processed: number
  frames_dropped: number
  events_emitted: number
  last_detection_at?: number | null
  has_frame: boolean
  last_frame_age_sec?: number | null
  target_fps: number
  frame_width: number
  frame_height: number
  analysis_width?: number
  analysis_height?: number
  analysis_resolution?: string
  input_fps: number
  input_codec: string
  decoder_backend: string
  source_kind: string
  synthetic_fallback: boolean
  enabled_detectors: string[]
  loaded_detectors: string[]
  model_version: string
  audio_listener_active: boolean
  degraded: boolean
}

export interface AnalyzerRuntimeStatus {
  status: string
  service: string
  instance_id: string
  uptime_sec: number
  redis_ok: boolean
  degraded: boolean
  sessions: Record<string, AnalyzerSessionStatus>
}

// Retain the API operation while excluding query values and resource identifiers.
const diagnosticSegments = new Set(('auth login logout me password settings security streams export import reconnect ptz mode analysis-settings presets goto live-token snapshot segments calibration analysis detections live-detections calibrations cameras discover mi creds devices send-code verify start events stream outbox retry media reports daily notifications test-notify alert-capabilities alert-rules validate simulate zone-types alerts system status analyzer database tables cleanup preview storage objects recordings archive exports quality quality-probes diagnostics preset-probe redis keys key models downloads reload').split(' '))
function diagnosticRoute(path: string): string {
  return path.split(/[?#]/, 1)[0]
    .split('/').map(segment => segment === '' || diagnosticSegments.has(segment) ? segment : ':id').join('/')
}

export async function requestJSON<T>(path: string, init?: RequestInit): Promise<T> {
  const generation = authSession.generation
  const revision = authSession.revision
  const started = Date.now()
  const diagnostic = () => ({ method: init?.method || 'GET', route: diagnosticRoute(path), elapsed_ms: Date.now() - started })
  let res: Response
  try {
    res = await fetch(`${API_BASE}${path}`, {
      ...init,
      headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
      credentials: 'include',
    })
  } catch (error) {
    // View switches routinely abort polling. Raw network errors may contain URLs.
    if (!init?.signal?.aborted && (error as { name?: string })?.name !== 'AbortError') {
      console.warn('[web.api] request_failed', { ...diagnostic(), reason: 'network_error' })
    }
    throw error
  }
  const requestId = res.headers?.get('X-Request-ID') || ''
  if (!res.ok) {
    console.warn('[web.api] request_failed', { ...diagnostic(), status: res.status, request_id: requestId })
    handleUnauthorized(res.status, revision, path === '/auth/login')
    const txt = await res.text()
    let payload: { error?: string; code?: string; configuration_saved?: boolean; errors?: Array<{field: string; message: string}> } = {}
    try { payload = JSON.parse(txt) } catch {}
    throw Object.assign(new Error(payload.error || txt || `HTTP ${res.status}`), {
      status: res.status, configurationSaved: Boolean(payload.configuration_saved), errors: payload.errors || [],
      requestId,
      ...(typeof payload.code === 'string' ? { code: payload.code } : {}),
    })
  }
  let data
  try {
    data = await res.json()
  } catch (error) {
    if (!init?.signal?.aborted && (error as { name?: string })?.name !== 'AbortError') {
      console.warn('[web.api] invalid_response', { ...diagnostic(), status: res.status, request_id: requestId, reason: 'invalid_json' })
    }
    throw error
  }
  if (generation !== authSession.generation) throw new Error('登录状态已改变，请重试。')
  if (path === '/auth/me') {
    // A response for the previous cookie must not overwrite the replacement's
    // deadline or report it signed out. This GET is safe to repeat.
    if (revision !== authSession.revision) return requestJSON<T>(path, init)
    if (data.authenticated || data.auth_optional) {
      if (!authSession.accept(data, Boolean(data.auth_optional))) throw new Error('登录已过期，请重新登录。')
    } else if (authSession.authenticated) authSession.invalidate('unauthorized')
  } else if (path === '/auth/login' || path === '/auth/password'
    || (path === '/settings/security' && init?.method === 'PUT')) {
    if (!authSession.accept(data, authSession.optional, true, { newLogin: path === '/auth/login' })) throw new Error('登录已过期，请重新登录。')
  }
  return data as T
}

const req = requestJSON

export const api = {
  getZoneTypes: () => req<{ types: Array<{ key: string; label: string; builtin: boolean }> }>('/settings/zone-types'),
  putZoneTypes: (types: Array<{ key: string; label: string; builtin: boolean }>) => req<{ types: Array<{ key: string; label: string; builtin: boolean }> }>('/settings/zone-types', { method: 'PUT', body: JSON.stringify({ types }) }),
  authMe: () => req<AuthResponse>('/auth/me'),
  login: (username: string, password: string) =>
    req<LoginResponse>('/auth/login', { method: 'POST', body: JSON.stringify({ username, password }) }),
  logout: () => req('/auth/logout', { method: 'POST' }),
  changePassword: (currentPassword: string, newPassword: string) =>
    req<SessionTiming & { ok: boolean; must_change_password: false }>('/auth/password', {
      method: 'PUT', body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
    }),
  getSecuritySettings: () => req<{ session_timeout_minutes: number }>('/settings/security'),
  putSecuritySettings: (session_timeout_minutes: number) =>
    req<SessionTiming>('/settings/security', { method: 'PUT', body: JSON.stringify({ session_timeout_minutes }) }),

  getStreams: () => req<{ streams: StreamItem[] }>('/streams'),
  createStream: (body: { id: string; name: string; internal_rtsp_url: string; mode: string; mi_device_id?: string; enabled?: boolean }) =>
    req<StreamItem>('/streams', { method: 'POST', body: JSON.stringify(body) }),
  updateStream: (id: string, body: { name?: string; internal_rtsp_url?: string; mode?: string; mi_device_id?: string; enabled?: boolean }) =>
    req<StreamItem>(`/streams/${id}`, { method: 'PUT', body: JSON.stringify(body) }),
  setAnalysisSettings: (id: string, body: { analysis_resolution: string; analysis_fps: number }) =>
    req<{ ok: boolean; stream: StreamItem; analysis_active: boolean }>(`/streams/${encodeURIComponent(id)}/analysis-settings`, { method: 'POST', body: JSON.stringify(body) }),
  deleteStream: (id: string) => req(`/streams/${id}`, { method: 'DELETE' }),
  reconnectStream: (id: string) => req(`/streams/${id}/reconnect`, { method: 'POST', body: '{}' }),
  exportStreams: () => req<{ streams: any[]; exported_at: number }>('/streams/export'),
  importStreams: (streams: any[]) => req<{ ok: boolean; imported: number }>('/streams/import', { method: 'POST', body: JSON.stringify({ streams }) }),
  getPresets: (id: string) => req<{ presets: StreamPreset[] }>(`/streams/${id}/presets`),
  upsertPreset: (id: string, preset_id: number, name: string, capture_onvif = false) =>
    req<{ ok: boolean; presets: StreamPreset[] }>(`/streams/${id}/presets`, {
      method: 'PUT',
      body: JSON.stringify({ preset_id, name, capture_onvif }),
    }),
  deletePreset: (id: string, preset_id: number) =>
    req<{ ok: boolean; presets: StreamPreset[] }>(`/streams/${id}/presets/${preset_id}`, { method: 'DELETE' }),
  gotoPreset: (id: string, preset_id: number) =>
    req<{ ok: boolean; message: string; calibration_stale: boolean }>(`/streams/${id}/presets/${preset_id}/goto`, {
      method: 'POST',
      body: '{}',
    }),

  discoverCameras: () => req<{ cameras: Array<{ ip: string; mac?: string; device_id?: string; vendor: string; source: string }> }>('/cameras/discover'),
  getMiCreds: () => req<{ configured: boolean; user_id?: string }>('/mi/creds'),
  saveMiCreds: (body: { userId: string; serviceToken: string; ssecurity: string; passToken?: string }) =>
    req('/mi/creds', { method: 'POST', body: JSON.stringify(body) }),
  clearMiCreds: () => req('/mi/creds', { method: 'DELETE' }),
  miLoginStart: (username: string, password: string, force = false) =>
    req<MiLoginResp>('/mi/login/start', { method: 'POST', body: JSON.stringify({ username, password, force }) }),
  miSendCode: () => req<MiLoginResp>('/mi/login/send-code', { method: 'POST', body: '{}' }),
  miVerifyCode: (code: string) => req<MiLoginResp>('/mi/login/verify', { method: 'POST', body: JSON.stringify({ code }) }),
  miDevices: () => req<{ devices: Array<{ name: string; model: string; did: string; localip: string; isOnline: boolean }>; error?: string }>('/mi/devices'),

  setMode: (id: string, mode: string) =>
    req(`/streams/${id}/mode`, { method: 'POST', body: JSON.stringify({ mode }) }),
  ptz: (id: string, command: string, preset_id = 0) =>
    req<{ ok: boolean; message: string; calibration_stale: boolean }>(`/streams/${id}/ptz`, {
      method: 'POST',
      body: JSON.stringify({ command, preset_id, duration_sec: 0.8 }),
    }),
  getLiveToken: (id: string, signal?: AbortSignal) => req<LiveTokenResp>(`/streams/${id}/live-token`, { signal }),
  getLiveDetections: (id: string, signal?: AbortSignal) => req<LiveDetectionsResp>(`/streams/${encodeURIComponent(id)}/live-detections`, { signal }),
  getSnapshot: (id: string, purpose?: 'snapshot' | 'calibration') =>
    req<{ ref_id: string; snapshot_url: string }>(`/streams/${id}/snapshot${purpose ? `?purpose=${purpose}` : ''}`),
  setAnalysis: (id: string, enabled: boolean) =>
    req<{ ok: boolean; stream_id: string; analysis_active: boolean }>(`/streams/${id}/analysis`, {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  getDetections: (id: string, type?: string, windowMs = 5000, limit = 10) => {
    const qs = new URLSearchParams()
    if (type) qs.set('type', type)
    qs.set('window_ms', String(windowMs))
    qs.set('limit', String(limit))
    return req<{ detections: any[]; analysis_active: boolean; confidence_threshold?: number }>(`/streams/${id}/detections?${qs}`)
  },
  getPlaybackDetections: (id: string, from: number, to: number, cursor = '', signal?: AbortSignal) => {
    const qs = new URLSearchParams({ from: String(from), to: String(to), limit: '10000' })
    if (cursor) qs.set('cursor', cursor)
    return req<PlaybackDetectionsResp>(`/streams/${encodeURIComponent(id)}/detections?${qs}`, { signal })
  },
  getSegments: (id: string, from?: number, to?: number) => {
    const qs = new URLSearchParams()
    if (from) qs.set('from', String(from))
    if (to) qs.set('to', String(to))
    const q = qs.toString()
    return req<{ segments: RecordingSegment[] }>(`/streams/${id}/segments${q ? '?' + q : ''}`)
  },
  getCalibration: (id: string, signal?: AbortSignal) => req<any>(`/streams/${id}/calibration`, { signal }),
  putCalibration: (id: string, body: any) =>
    req<any>(`/streams/${id}/calibration`, { method: 'PUT', body: JSON.stringify(body) }),
  getCalibrations: () => req<{ items: any[] }>('/calibrations'),
  getStreamCalibrations: (id: string, signal?: AbortSignal) =>
    req<{ items: CalibrationVersion[] }>(`/streams/${encodeURIComponent(id)}/calibrations`, { signal }),

  getEvents: async (params: Record<string, string> = {}, signal?: AbortSignal) => {
    const qs = new URLSearchParams(params).toString()
    const result = await req<EventListResponse>(`/events${qs ? '?' + qs : ''}`, { signal })
    if ((params.page || params.page_size) && (!Number.isInteger(result.page) || !Number.isInteger(result.page_size) || typeof result.has_more !== 'boolean')) {
      throw new Error('后端服务版本尚未更新，暂不支持事件分页，请重启服务后刷新页面。')
    }
    return result
  },
  getEventStats: async (params: Record<string, string> = {}, signal?: AbortSignal) => {
    const qs = new URLSearchParams(params).toString()
    try {
      return await req<EventStats>(`/events/stats${qs ? '?' + qs : ''}`, { signal })
    } catch (error) {
      if ((error as { status?: number })?.status === 404) {
        throw Object.assign(new Error('后端服务版本尚未更新，事件统计接口不可用，请重启服务后刷新页面。'), { status: 404, requestId: (error as { requestId?: string }).requestId })
      }
      throw error
    }
  },
  clearEvents: () => req<{ ok: boolean; deleted: Record<string, number> }>('/events/clear', { method: 'POST', body: '{}' }),
  getEventDetail: (id: string, signal?: AbortSignal) => req<BusinessEvent>(`/events/${encodeURIComponent(id)}`, { signal }),
  updateEventStatus: (id: string, status: string) =>
    req(`/events/${encodeURIComponent(id)}`, { method: 'POST', body: JSON.stringify({ status }) }),

  getOutbox: () => req<{ items: any[] }>('/outbox'),
  retryOutbox: (id: string) => req(`/outbox/${id}/retry`, { method: 'POST' }),
  getDailyReport: (date: string) => req<any>(`/reports/daily?date=${encodeURIComponent(date)}`),
  getSettings: () => req<any>('/settings/notifications'),
  putSettings: (body: any) => req<any>('/settings/notifications', { method: 'PUT', body: JSON.stringify(body) }),
  getAlertSettings: () => req<AlertSettings>('/settings/alerts'),
  putAlertSettings: (body: AlertSettings) => req<{ ok: boolean; settings?: AlertSettings }>('/settings/alerts', { method: 'PUT', body: JSON.stringify(body) }),
  testNotify: () => req('/settings/test-notify', { method: 'POST', body: '{}' }),
  getSystemStatus: () => req<any>('/system/status'),
  getDatabase: () => req<DatabaseOverview>('/database'),
  getDatabaseTable: (table: string, page = 1, pageSize = 25) =>
    req<DatabaseTablePage>(`/database/tables/${encodeURIComponent(table)}?page=${page}&page_size=${pageSize}`),
  previewDatabaseCleanup: (body: { scope: DatabaseCleanupScope; retain_hours: number }) =>
    req<DatabaseCleanupPreview>('/database/cleanup/preview', { method: 'POST', body: JSON.stringify(body) }),
  cleanupDatabase: (body: { scope: DatabaseCleanupScope; retain_hours: number; before_ms: number; confirm: true }) =>
    req<{ deleted: Record<string, number>; before_ms: number; scope: DatabaseCleanupScope }>('/database/cleanup', {
      method: 'POST', body: JSON.stringify(body),
    }),
  getRedis: () => req<RedisOverview>('/redis'),
  getRedisKeys: (cursor = '0', prefix = '', limit = 50) =>
    req<RedisKeyPage>(`/redis/keys?${new URLSearchParams({ cursor, prefix, limit: String(limit) })}`),
  getRedisKey: (key: string) => req<RedisKeyDetail>(`/redis/key?${new URLSearchParams({ key })}`),
  previewRedisCleanup: (body: { scope: 'cache'; prefix?: string; cursor?: string }) =>
    req<RedisCleanupPreview>('/redis/cleanup/preview', { method: 'POST', body: JSON.stringify(body) }),
  cleanupRedis: (body: { preview_token: string; confirm: true }) =>
    req<{ scope: 'cache'; deleted: number; skipped: number; error_count?: number; warnings?: string[]; deleted_keys: string[]; skipped_keys: string[] }>('/redis/cleanup', { method: 'POST', body: JSON.stringify(body) }),
  getStorage: () => req<StorageOverview>('/storage'),
  getStorageObjects: (cursor = '', limit = 50, directory = '') =>
    req<StorageObjectPage>(`/storage/objects?${new URLSearchParams({ directory, cursor, limit: String(limit) })}`),
  previewStorageCleanup: (body: { retain_days: number; cursor?: string }) =>
    req<StorageCleanupPreview>('/storage/cleanup/preview', { method: 'POST', body: JSON.stringify(body) }),
  previewRecordingCleanup: (body: { retain_hours: number; stream_id: string; all_batches?: boolean }) =>
    req<RecordingCleanupPreview>('/recordings/cleanup/preview', { method: 'POST', body: JSON.stringify(body) }),
  cleanupRecordings: (body: { preview_token: string; confirm: true }) =>
    req<RecordingCleanupResult>('/recordings/cleanup', { method: 'POST', body: JSON.stringify(body) }),
  getRecordingStorage: () => req<RecordingStorageStatus>('/recordings/storage'),
  archiveRecordings: () => req<RecordingArchiveResult>('/recordings/archive', { method: 'POST', body: '{}' }),
  exportRecordings: (body: { stream_id: string; start_wall_ms: number; end_wall_ms: number }) =>
    req<RecordingExport>('/recordings/exports', { method: 'POST', body: JSON.stringify(body) }),
  cleanupStorage: (body: { preview_token: string; confirm: true }) =>
    req<{ deleted_count: number; skipped_count: number; failed_count: number; freed_bytes: number; partial: boolean }>('/storage/cleanup', { method: 'POST', body: JSON.stringify(body) }),
  getAnalyzerModels: (profile: ModelProfile = 'auto', signal?: AbortSignal) =>
    req<AnalyzerModelsResponse>(`/analyzer/models?profile=${encodeURIComponent(profile)}`, { signal }),
  getAnalyzerStatus: (signal?: AbortSignal) => req<AnalyzerRuntimeStatus>('/analyzer/status', { signal }),
  downloadAnalyzerModels: (profile: ModelProfile, model_ids: string[], force = false, signal?: AbortSignal) =>
    req<{ jobs: ModelDownloadJob[]; skipped: string[] }>('/analyzer/models/downloads', {
      method: 'POST', body: JSON.stringify({ profile, model_ids, force }), signal,
    }),
  reloadAnalyzerModels: (signal?: AbortSignal) =>
    req<{ ok: boolean; reloaded: number; failed: Array<{ stream_id: string; error: string }> }>('/analyzer/models/reload', {
      method: 'POST', body: '{}', signal,
    }),
}

export function subscribeEvents(onEvent: (ev: BusinessEvent) => void, onStatus?: (connected: boolean) => void): () => void {
  const es = new EventSource(`${API_BASE}/events/stream`, { withCredentials: true })
  let closed = false
  let checkingAuth = false
  es.onopen = () => onStatus?.(true)
  es.onerror = () => {
    onStatus?.(false)
    if (closed || checkingAuth) return
    checkingAuth = true
    // EventSource hides HTTP statuses. Check the ordinary session endpoint so
    // a rejected reconnect cannot leave private views visible indefinitely.
    void api.authMe().catch(() => {
      // Network errors keep EventSource's normal reconnect behavior; a 401 is
      // handled centrally by requestJSON.
    }).finally(() => { checkingAuth = false })
  }
  es.addEventListener('business_event', (e: MessageEvent) => {
    try {
      const msg = JSON.parse(e.data)
      onEvent(msg)
    } catch {
      // ignore malformed
    }
  })
  return () => {
    closed = true
    es.close()
    onStatus?.(false)
  }
}
