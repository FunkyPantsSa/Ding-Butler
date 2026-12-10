const binaryByteUnits = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
const recordingByteUnits = ['B', 'KB', 'MB', 'GB', 'TB']

export function formatBytes(bytes?: number, missing = '—', units = binaryByteUnits) {
  if (bytes === undefined || !Number.isFinite(bytes) || bytes < 0) return missing
  if (bytes < 1024) return `${bytes} B`
  let value = bytes / 1024
  let unit = 1
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit++
  }
  return `${value.toFixed(1)} ${units[unit]}`
}

export function formatRecordingBytes(bytes: number) {
  return formatBytes(bytes, '—', recordingByteUnits)
}

export function formatLocalDateTime(ms: number) {
  return new Date(ms).toLocaleString('zh-CN', { hour12: false })
}

export function toLocalInput(date: Date) {
  const pad = (value: number) => String(value).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`
}

export function recentTimeRange(minutes: number) {
  const end = Math.floor(Date.now() / 1000) * 1000
  return { from: toLocalInput(new Date(end - minutes * 60_000)), to: toLocalInput(new Date(end)) }
}
