import { defineStore } from 'pinia'
import { api, subscribeEvents, type BusinessEvent, type StreamItem } from '../api/client'

function matchesEvent(ev: BusinessEvent, params: Record<string, string>) {
  return (!params.stream_id || ev.stream_id === params.stream_id)
    && (!params.type || ev.event_type === params.type)
    && (!params.from || ev.occurred_at >= Number(params.from))
    && (!params.to || ev.occurred_at <= Number(params.to))
}

export const useButlerStore = defineStore('butler', {
  state: () => ({
    streams: [] as StreamItem[],
    activeStreamId: 'cam1',
    events: [] as BusinessEvent[],
    toasts: [] as BusinessEvent[],
    systemStatus: null as any,
    sseConnected: false,
    _unsubSSE: null as null | (() => void),
    _sessionGeneration: 0,
    _streamSequence: 0,
    _eventsSequence: 0,
    _statusSequence: 0,
    _eventParams: {} as Record<string, string>,
  }),
  getters: {
    activeStream(state): StreamItem | undefined {
      return state.streams.find((s) => s.id === state.activeStreamId) || state.streams[0]
    },
  },
  actions: {
    async loadStreams() {
      const generation = this._sessionGeneration
      const sequence = ++this._streamSequence
      const res = await api.getStreams()
      if (generation !== this._sessionGeneration || sequence !== this._streamSequence) return
      this.streams = res.streams || []
      if (this.streams.length && !this.streams.some((s) => s.id === this.activeStreamId)) {
        this.activeStreamId = this.streams[0].id
      }
      if (!this.streams.length) this.activeStreamId = ''
    },
    async loadEvents(params: Record<string, string> = {}) {
      const generation = this._sessionGeneration
      const sequence = ++this._eventsSequence
      this._eventParams = { ...params }
      const res = await api.getEvents(params)
      if (generation !== this._sessionGeneration || sequence !== this._eventsSequence) return
      this.events = res.events || []
    },
    async loadStatus() {
      const generation = this._sessionGeneration
      const sequence = ++this._statusSequence
      const status = await api.getSystemStatus()
      if (generation === this._sessionGeneration && sequence === this._statusSequence) this.systemStatus = status
    },
    startSSE() {
      if (this._unsubSSE) return
      const generation = this._sessionGeneration
      this._unsubSSE = subscribeEvents((ev) => {
        if (generation !== this._sessionGeneration) return
        const previous = this.events.find((x) => x.id === ev.id)
        const merged = { ...previous, ...ev }
        if (matchesEvent(merged, this._eventParams)) {
          if (previous) this.events = this.events.map((x) => x.id === ev.id ? merged : x)
          else this.events = [merged, ...this.events].slice(0, 100)
        }
        const toastIndex = this.toasts.findIndex((t) => t.id === ev.id)
        if (toastIndex >= 0) this.toasts[toastIndex] = { ...this.toasts[toastIndex], ...ev }
        // A clip becoming ready updates the existing event; it is not a new alarm.
        if (previous || toastIndex >= 0 || ev.clip_status === 'ready' || ev.clip_status === 'failed') return
        this.toasts = [merged, ...this.toasts]
        setTimeout(() => {
          if (generation !== this._sessionGeneration) return
          this.toasts = this.toasts.filter((t) => t.id !== ev.id)
        }, 6000)
      }, (connected) => {
        if (generation === this._sessionGeneration) this.sseConnected = connected
      })
    },
    stopSSE() {
      this._unsubSSE?.()
      this._unsubSSE = null
      this.sseConnected = false
    },
    clearSession() {
      this._sessionGeneration++
      this.stopSSE()
      this.streams = []
      this.activeStreamId = ''
      this.events = []
      this._eventParams = {}
      this.toasts = []
      this.systemStatus = null
    },
  },
})
