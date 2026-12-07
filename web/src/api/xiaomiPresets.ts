import { requestJSON } from './client'

export type XiaomiPresetCommand = 'goto' | 'save' | 'rename' | 'remove' | 'up' | 'down' | 'left' | 'right' | 'stop'

export interface XiaomiPreset {
  token: string
  name: string
}

export interface XiaomiPresetResult {
  provider: 'xiaomi_miot' | 'onvif' | ''
  reason: string
  revision?: string
  binding?: string
  presets: XiaomiPreset[]
  can_goto: boolean
  can_save: boolean
  can_rename: boolean
  can_remove: boolean
  can_move: boolean
  calibration_stale: boolean
  message?: string
}

function path(id: string) {
  return `/streams/${encodeURIComponent(id)}/xiaomi-presets`
}

export const xiaomiPresetsAPI = {
  list: (id: string, signal: AbortSignal) => requestJSON<XiaomiPresetResult>(path(id), { signal }),
  apply: (id: string, body: { command: XiaomiPresetCommand; revision: string; token?: string; name?: string }) =>
    requestJSON<XiaomiPresetResult>(path(id), { method: 'POST', body: JSON.stringify(body) }),
}
