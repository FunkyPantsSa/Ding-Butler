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

export interface CalibrationSaveResponse {
  stream_id: string
  version: number
  preset_id: number
  resolution_w: number
  resolution_h: number
  polygons: Record<string, unknown>
  snapshot_url: string | null
  stale: boolean
  retry_pending: boolean
  configuration_saved: boolean
}

export interface VisitObservationCounts {
  frames: number
  cat: number
  dog: number
  unknown: number
}

interface VisitFramePosition {
  frame_id: string
  wall_time_ms: number
}

export interface VisitEvidence {
  visit_id?: string
  observation_counts?: VisitObservationCounts
  counts?: VisitObservationCounts
  statistics_scope?: 'overall' | 'track'
  cooldown_seconds?: number
  cooldown_scope?: string
  cooldown_until_ms?: number
  minimum_duration_ms?: number
  accumulation_window_ms?: number
  hit_count?: number
  min_hits?: number
  window_ms?: number
  entry_wall_ms?: number
  exit_wall_ms?: number
  last_observed_wall_ms?: number
  observed_duration_ms?: number | null
  start_reason?: string
  end_reason?: string
  stable_species?: string
  short_occlusion?: boolean
  track_evidence_truncated?: boolean
  segments?: { visit_id: string; start_ms: number; end_ms: number; duration_ms: number }[]
  tracks?: Record<string, { first: VisitFramePosition; last: VisitFramePosition; counts: VisitObservationCounts;
    target: { stable_species?: string; bbox?: BusinessEvent['bbox'] } }>
  frame?: VisitFramePosition
  trigger?: string
  entry_confirmed_wall_ms?: number
  same_frame?: VisitFramePosition
  same_frame_targets?: { track_id: string }[]
  decisions?: { wall_time_ms: number; reason: string; cooldown_until_ms?: number; suppressed_by?: string }[]
}

export interface BusinessEvent {
  record_type?: 'visit'
  visit_group?: {
    count: number; duration_ms: number; start_ms: number; end_ms: number
    visits?: { id: string; start_ms: number; end_ms: number; active?: boolean }[]
  }
  visit?: VisitEvidence
  suppressed_visits?: { id: string; start_ms: number }[]
  notification_delivery?: { channel: string; status: string }[]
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
  trigger_evidence?: VisitEvidence & {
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

export type RecentReportEvent = Pick<BusinessEvent,
  'id' | 'stream_id' | 'occurred_at' | 'event_type' | 'rule_name' | 'severity' | 'summary' | 'snapshot_url'
>

export interface DailyReport {
  date: string
  total_events: number
  by_type: Record<string, number>
  hourly_active: number[]
  hourly_alerts?: number[]
  detection_count?: number
  event_breakdown?: { event_type: string; rule_name?: string; severity: string; count: number }[]
  heatmap: number[][]
  routine_insights: string[]
  recent_events?: RecentReportEvent[]
  markdown: string
  generated_at_ms: number
}

export interface EventStats {
  timeline_count?: number
  visit_count?: number
  total: number
  pending: number
  acked: number
  false_positive: number
  high: number
  severity?: BusinessEvent['severity']
}

export interface EventListResponse {
  events: BusinessEvent[]
  page?: number
  page_size?: number
  has_more?: boolean
  severity?: BusinessEvent['severity']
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
  frame_id?: string
  jpeg?: string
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

export type RecordingCleanupJobState = 'queued' | 'running' | 'cancelling' | 'completed' | 'completed_with_errors' | 'cancelled' | 'interrupted' | 'failed'

export interface RecordingCleanupJob {
  id: string
  state: RecordingCleanupJobState
  stream_id: string
  retain_hours: number
  before_ms: number
  created_at: number
  updated_at: number
  finished_at: number
  total_count: number
  processed_count: number
  remaining_count: number
  deleted_count: number
  deleted_refs: number
  skipped_count: number
  failed_count: number
  freed_bytes: number
  error?: string
}

export interface RecordingCachePolicy {
  local_cache_minutes: number
  local_cache_managed_by_unified: boolean
}

export interface RecordingProcessingSettings {
  segment_seconds: number
  video_mode: 'original' | 'h264'
}

export interface RecordingProcessingStatus {
  settings: RecordingProcessingSettings
  ffmpeg_available: boolean
  ffprobe_available: boolean
  h264_encoder: string
  relay_running: boolean
  workers: Array<{
    stream_id: string
    mode: string
    video: string
    audio: string
    segment_seconds: number
    last_closed_ms?: number
  }>
  preview_frames: { analyzer: number; relay: number; mock: number; unavailable: number }
}

export interface RecordingStorageStatus extends RecordingCachePolicy {
  storage_mode: 'local' | 's3'
  archive_retention_days: number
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

export interface QQNotificationSettings {
  app_id: string
  target_type: string
  target_openid: string
  include_snapshot: boolean
  include_detection_boxes?: boolean
  wait_for_snapshot?: boolean
}

export interface QuietHours { mode: 'off' | 'pause_analysis' | 'mute_alerts'; start: string; end: string }
export interface NotificationSettings {
  quiet_hours?: QuietHours
  channels?: string[]
  webhook_url_configured?: boolean
  feishu_webhook_configured?: boolean
  qq_bot?: QQNotificationSettings & { app_secret_configured?: boolean }
  analysis_fps?: number
  enabled_detectors?: string[]
  confidence_threshold?: number
  retain_days?: number
}

export interface NotificationSettingsUpdate {
  quiet_hours?: QuietHours
  channels?: string[]
  webhook_url?: string
  feishu_webhook?: string
  qq_bot?: QQNotificationSettings & { app_secret?: string }
  analysis_fps?: number
  enabled_detectors?: string[]
  confidence_threshold?: number
}

export interface NotificationOutboxItem {
  id: string
  business_event_id: string
  channel: string
  status: string
  last_error?: string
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
  storage?: {
    table_bytes: number
    index_bytes: number
    total_bytes: number
    dead_rows_estimate: number
    last_autovacuum_at?: number
  }
}

export interface DatabaseOverview {
  driver: string
  size_bytes: number
  size_kind: string
  tables: DatabaseTableInfo[]
  retain_days: number
  notes: string[]
  postgres?: {
    version: string
    connections: number
    committed: number
    rolled_back: number
    blocks_read: number
    blocks_hit: number
    deadlocks: number
    temp_bytes: number
    stats_reset_at?: number
  }
  sqlite?: { page_size: number; page_count: number; free_bytes: number }
}

export interface DatabaseTablePage {
  table: string
  columns: string[]
  rows: Record<string, unknown>[]
  total: number
  page: number
  page_size: number
}

export interface RetentionTotals {
  candidates: number
  bytes: number
  protected: number
  deleted: number
  freed_bytes: number
}

export interface RetentionPolicy {
  enabled: boolean
  retain_hours: number
  next_run_at: number
  last_issue: string
}

export interface RetentionJob {
  id: string
  state: 'preview' | 'running' | 'completed' | 'completed_with_errors' | 'failed' | 'interrupted'
  trigger: 'manual' | 'scheduled'
  retain_hours: number
  before_ms: number
  expires_at: number
  database: RetentionTotals
  local: RetentionTotals
  rustfs: RetentionTotals
  rustfs_active: boolean
  remaining: number
  skipped: number
  failed: number
  issues: { area: string; key: string; reason: string }[] | null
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
  runtime?: {
    ping_ms: number
    redis_version?: string
    uptime_in_seconds?: number
    connected_clients?: number
    blocked_clients?: number
    used_memory?: number
    used_memory_peak?: number
    maxmemory?: number
    maxmemory_policy?: string
    instantaneous_ops_per_sec?: number
    keyspace_hits?: number
    keyspace_misses?: number
    expired_keys?: number
    evicted_keys?: number
  }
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
  scan_limited?: boolean
  unverified_count?: number
  kinds?: {
    kind: string
    objects_count: number
    size_bytes: number
    protected_count: number
    referenced_count: number
    newest_at: number
  }[]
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

export type InferenceDevice = 'auto' | 'cpu' | 'gpu'

export interface AnalyzerModelDevices {
  default_device: InferenceDevice
  model_devices: Partial<Record<string, InferenceDevice>>
}

export interface AnalyzerModelsResponse {
  environment: {
    system: string
    architecture: string
    providers: string[]
    recommended_profile: string
    model_dir: string
    gpu_name?: string
    auto_device?: InferenceDevice
  }
  selected_profile: string
  profiles: Array<{ id: string; label: string; description: string }>
  models: AnalyzerModel[]
  jobs: ModelDownloadJob[]
  devices?: AnalyzerModelDevices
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
  model_backends?: Record<string, string>
  loaded_detectors: string[]
  model_version: string
  audio_listener_active: boolean
  audio_source_available?: boolean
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
const diagnosticSegments = new Set(('auth login logout me password settings security streams export import reconnect ptz mode analysis-settings presets goto live-token snapshot segments calibration analysis detections live-detections calibrations restore cameras discover mi creds devices send-code verify start events stream outbox retry media reports daily notifications test-notify alert-capabilities alert-rules alert-rule-matches validate simulate zone-types alerts system status analyzer database tables cleanup preview storage retention policy jobs resume objects recordings archive exports quality quality-probes diagnostics preset-probe xiaomi-presets redis keys key models downloads reload').split(' '))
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
    let payload: { error?: string; code?: string; configuration_saved?: boolean; retry_pending?: boolean; version?: number; stale?: boolean; errors?: Array<{field: string; message: string}> } = {}
    try { payload = JSON.parse(txt) } catch {}
    throw Object.assign(new Error(payload.error || txt || `HTTP ${res.status}`), {
      status: res.status, configurationSaved: Boolean(payload.configuration_saved), retryPending: Boolean(payload.retry_pending),
      version: Number.isInteger(payload.version) ? payload.version : undefined, stale: Boolean(payload.stale), errors: payload.errors || [],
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

function verifyEventSeverity(requested?: string, applied?: string) {
  if (requested && requested !== applied) throw new Error('请重启后端服务后使用风险筛选。')
}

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
  getMediaAccess: () => req<{ proxy_enabled: boolean }>('/settings/media-access'),
  putMediaAccess: (proxy_enabled: boolean) =>
    req<{ proxy_enabled: boolean }>('/settings/media-access', { method: 'PUT', body: JSON.stringify({ proxy_enabled }) }),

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
  getLiveDetections: (id: string, signal?: AbortSignal, after?: string) => {
    const query = after === undefined ? '' : '?' + new URLSearchParams({ image: '1', after })
    return req<LiveDetectionsResp>(`/streams/${encodeURIComponent(id)}/live-detections${query}`, { signal })
  },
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
  getSegments: (id: string, from?: number, to?: number, signal?: AbortSignal) => {
    const qs = new URLSearchParams()
    if (from) qs.set('from', String(from))
    if (to) qs.set('to', String(to))
    const q = qs.toString()
    return req<{ segments: RecordingSegment[] }>(`/streams/${encodeURIComponent(id)}/segments${q ? '?' + q : ''}`, { signal })
  },
  getCalibration: (id: string, signal?: AbortSignal) => req<any>(`/streams/${id}/calibration`, { signal }),
  putCalibration: (id: string, body: any) =>
    req<CalibrationSaveResponse>(`/streams/${id}/calibration`, { method: 'PUT', body: JSON.stringify(body) }),
  getCalibrations: (signal?: AbortSignal) => req<{ items: any[] }>('/calibrations', { signal }),
  getStreamCalibrations: (id: string, signal?: AbortSignal) =>
    req<{ items: CalibrationVersion[] }>(`/streams/${encodeURIComponent(id)}/calibrations`, { signal }),
  restoreCalibrationVersion: (id: string, version: number, currentVersion: number) =>
    req<CalibrationSaveResponse>(`/streams/${encodeURIComponent(id)}/calibrations/${version}/restore`, {
      method: 'POST', body: JSON.stringify({ current_version: currentVersion }),
    }),
  deleteCalibrationVersion: (id: string, version: number) =>
    req<{ deleted: boolean }>(`/streams/${encodeURIComponent(id)}/calibrations/${version}`, { method: 'DELETE' }),
  cleanupCalibrationVersions: (id: string, beforeVersion: number) =>
    req<{ deleted_count: number }>(`/streams/${encodeURIComponent(id)}/calibrations/cleanup`, {
      method: 'POST', body: JSON.stringify({ before_version: beforeVersion }),
    }),

  getEvents: async (params: Record<string, string> = {}, signal?: AbortSignal) => {
    const qs = new URLSearchParams(params).toString()
    const result = await req<EventListResponse>(`/events${qs ? '?' + qs : ''}`, { signal })
    if ((params.page || params.page_size) && (!Number.isInteger(result.page) || !Number.isInteger(result.page_size) || typeof result.has_more !== 'boolean')) {
      throw new Error('后端服务版本尚未更新，暂不支持事件分页，请重启服务后刷新页面。')
    }
    verifyEventSeverity(params.severity, result.severity)
    return result
  },
  getEventStats: async (params: Record<string, string> = {}, signal?: AbortSignal) => {
    const qs = new URLSearchParams(params).toString()
    try {
      const result = await req<EventStats>(`/events/stats${qs ? '?' + qs : ''}`, { signal })
      verifyEventSeverity(params.severity, result.severity)
      return result
    } catch (error) {
      if ((error as { status?: number })?.status === 404) {
        throw Object.assign(new Error('后端服务版本尚未更新，事件统计接口不可用，请重启服务后刷新页面。'), { status: 404, requestId: (error as { requestId?: string }).requestId })
      }
      throw error
    }
  },
  getEventDetail: (id: string, signal?: AbortSignal, range?: { from: string; to: string }) => {
    const query = new URLSearchParams()
    if (range?.from) query.set('from', range.from)
    if (range?.to) query.set('to', range.to)
    const suffix = query.size ? `?${query.toString()}` : ''
    return req<BusinessEvent>(`/events/${encodeURIComponent(id)}${suffix}`, { signal })
  },
  updateEventStatus: (id: string, status: string) =>
    req(`/events/${encodeURIComponent(id)}`, { method: 'POST', body: JSON.stringify({ status }) }),

  getOutbox: () => req<{ items: NotificationOutboxItem[] }>('/outbox'),
  retryOutbox: (id: string) => req(`/outbox/${encodeURIComponent(id)}/retry`, { method: 'POST' }),
  getDailyReport: (date: string, signal?: AbortSignal) => req<DailyReport>(`/reports/daily?date=${encodeURIComponent(date)}`, { signal }),
  getSettings: () => req<NotificationSettings>('/settings/notifications'),
  updateNotificationSettings: (body: NotificationSettingsUpdate) => req<{ ok: boolean; settings: NotificationSettings }>('/settings/notifications', { method: 'PATCH', body: JSON.stringify(body) }),
  bindQQTarget: (body: { app_id: string; app_secret?: string; target_type: string; code: string }, signal: AbortSignal) =>
    req<{ target_openid: string }>('/settings/notifications/qq/bind', { method: 'POST', body: JSON.stringify(body), signal }),
  testQQImage: () => req('/settings/notifications/qq/test-image', { method: 'POST', body: '{}' }),
  getAlertSettings: () => req<AlertSettings>('/settings/alerts'),
  putAlertSettings: (body: AlertSettings) => req<{ ok: boolean; settings?: AlertSettings }>('/settings/alerts', { method: 'PUT', body: JSON.stringify(body) }),
  testNotify: () => req('/settings/test-notify', { method: 'POST', body: '{}' }),
  getSystemStatus: () => req<any>('/system/status'),
  getDatabase: (signal?: AbortSignal) => req<DatabaseOverview>('/database', { signal }),
  getDatabaseTable: (table: string, page = 1, pageSize = 25, signal?: AbortSignal) =>
    req<DatabaseTablePage>(`/database/tables/${encodeURIComponent(table)}?page=${page}&page_size=${pageSize}`, { signal }),
  retryRuleMatch: (id: string) => req<{ queued: boolean }>(`/alert-rule-matches/${encodeURIComponent(id)}/retry`, { method: 'POST' }),
  retentionPolicy: (signal?: AbortSignal) => req<RetentionPolicy>('/storage/retention/policy', { signal }),
  saveRetentionPolicy: (enabled: boolean, retainHours: number) => req<RetentionPolicy>('/storage/retention/policy', {
    method: 'POST', body: JSON.stringify({ enabled, retain_hours: retainHours }),
  }),
  previewRetention: (retainHours: number) => req<RetentionJob>('/storage/retention/preview', {
    method: 'POST', body: JSON.stringify({ retain_hours: retainHours }),
  }),
  startRetention: (previewId: string) => req<RetentionJob>('/storage/retention/jobs', {
    method: 'POST', body: JSON.stringify({ preview_id: previewId, confirm: true }),
  }),
  latestRetention: (signal?: AbortSignal) => req<RetentionJob | null>('/storage/retention/jobs', { signal }),
  getRetention: (id: string, signal?: AbortSignal) => req<RetentionJob>(`/storage/retention/jobs/${encodeURIComponent(id)}`, { signal }),
  resumeRetention: (id: string) => req<RetentionJob>(`/storage/retention/jobs/${encodeURIComponent(id)}/resume`, {
    method: 'POST', body: JSON.stringify({ confirm: true }),
  }),
  previewDatabaseCleanup: (body: { scope: DatabaseCleanupScope; retain_hours: number }, signal?: AbortSignal) =>
    req<DatabaseCleanupPreview>('/database/cleanup/preview', { method: 'POST', body: JSON.stringify(body), signal }),
  cleanupDatabase: (body: { scope: DatabaseCleanupScope; retain_hours: number; before_ms: number; confirm: true }) =>
    req<{ deleted: Record<string, number>; before_ms: number; scope: DatabaseCleanupScope }>('/database/cleanup', {
      method: 'POST', body: JSON.stringify(body),
    }),
  getRedis: (signal?: AbortSignal) => req<RedisOverview>('/redis', { signal }),
  getRedisKeys: (cursor = '0', prefix = '', limit = 50, signal?: AbortSignal) =>
    req<RedisKeyPage>(`/redis/keys?${new URLSearchParams({ cursor, prefix, limit: String(limit) })}`, { signal }),
  getRedisKey: (key: string, signal?: AbortSignal) => req<RedisKeyDetail>(`/redis/key?${new URLSearchParams({ key })}`, { signal }),
  previewRedisCleanup: (body: { scope: 'cache'; prefix?: string; cursor?: string }, signal?: AbortSignal) =>
    req<RedisCleanupPreview>('/redis/cleanup/preview', { method: 'POST', body: JSON.stringify(body), signal }),
  cleanupRedis: (body: { preview_token: string; confirm: true }) =>
    req<{ scope: 'cache'; deleted: number; skipped: number; error_count?: number; warnings?: string[]; deleted_keys: string[]; skipped_keys: string[] }>('/redis/cleanup', { method: 'POST', body: JSON.stringify(body) }),
  getStorage: (signal?: AbortSignal) => req<StorageOverview>('/storage', { signal }),
  getStorageObjects: (cursor = '', limit = 50, directory = '', signal?: AbortSignal) =>
    req<StorageObjectPage>(`/storage/objects?${new URLSearchParams({ directory, cursor, limit: String(limit) })}`, { signal }),
  previewStorageCleanup: (body: { retain_days: number; cursor?: string }, signal?: AbortSignal) =>
    req<StorageCleanupPreview>('/storage/cleanup/preview', { method: 'POST', body: JSON.stringify(body), signal }),
  previewRecordingCleanup: (body: { retain_hours: number; stream_id: string; all_batches?: boolean }) =>
    req<RecordingCleanupPreview>('/recordings/cleanup/preview', { method: 'POST', body: JSON.stringify(body) }),
  cleanupRecordings: (body: { preview_token: string; confirm: true }) =>
    req<RecordingCleanupResult>('/recordings/cleanup', { method: 'POST', body: JSON.stringify(body) }),
  startRecordingCleanupJob: (body: { preview_token: string; confirm: true }) =>
    req<RecordingCleanupJob>('/recordings/cleanup/jobs', { method: 'POST', body: JSON.stringify(body) }),
  getRecordingCleanupJobs: (signal?: AbortSignal) => req<{ items: RecordingCleanupJob[] }>('/recordings/cleanup/jobs', { signal }),
  getRecordingCleanupJob: (id: string, signal?: AbortSignal) => req<RecordingCleanupJob>(`/recordings/cleanup/jobs/${encodeURIComponent(id)}`, { signal }),
  cancelRecordingCleanupJob: (id: string) =>
    req<RecordingCleanupJob>(`/recordings/cleanup/jobs/${encodeURIComponent(id)}/cancel`, { method: 'POST', body: '{}' }),
  getRecordingStorage: (signal?: AbortSignal) => req<RecordingStorageStatus>('/recordings/storage', { signal }),
  getRecordingProcessing: () => req<RecordingProcessingStatus>('/recordings/processing'),
  saveRecordingProcessing: (settings: RecordingProcessingSettings) =>
    req<RecordingProcessingStatus>('/recordings/processing', { method: 'POST', body: JSON.stringify(settings) }),
  saveRecordingCache: (minutes: number) => req<RecordingCachePolicy>('/recordings/storage/cache', {
    method: 'POST', body: JSON.stringify({ local_cache_minutes: minutes }),
  }),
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
  saveAnalyzerModelDevices: (settings: AnalyzerModelDevices, signal?: AbortSignal) =>
    req<AnalyzerModelDevices>('/analyzer/models/devices', {
      method: 'POST', body: JSON.stringify(settings), signal,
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
