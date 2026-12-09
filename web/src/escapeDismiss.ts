import type { ObjectDirective } from 'vue'

type Dialog = { element: HTMLElement; dismiss: () => void; opener: HTMLElement | null }
type DialogState = { stack: Dialog[]; onKeydown: (event: KeyboardEvent) => void }

const documents = new WeakMap<Document, DialogState>()

function dialogState(doc: Document) {
  const existing = documents.get(doc)
  if (existing) return existing

  const stack: Dialog[] = []
  const state: DialogState = {
    stack,
    onKeydown(event) {
      if (event.defaultPrevented || event.isComposing || doc.fullscreenElement) return
      const dialog = stack[stack.length - 1]
      if (!dialog) return
      if (event.key === 'Escape' && !event.repeat) {
        event.preventDefault()
        dialog.dismiss()
      }
      if (event.key === 'Tab') {
        const controls = Array.from(dialog.element.querySelectorAll<HTMLElement>(
          'button, input, select, textarea, a[href], summary, [tabindex], video[controls]',
        )).filter(control => control.tabIndex >= 0 && !control.matches(':disabled') && control.getClientRects().length)
        const active = controls.findIndex(control => control === doc.activeElement)
        if (active < 0 || (event.shiftKey ? active === 0 : active === controls.length - 1)) {
          event.preventDefault()
          const fallback = dialog.element.querySelector<HTMLElement>('[role="dialog"]') ?? dialog.element
          const next = (event.shiftKey ? controls[controls.length - 1] : controls[0]) || fallback
          next.focus()
        }
      }
    },
  }
  doc.addEventListener('keydown', state.onKeydown)
  documents.set(doc, state)
  return state
}

export const escapeDismiss: ObjectDirective<HTMLElement, () => void> = {
  mounted(element, { value }) {
    const doc = element.ownerDocument
    const opener = doc.activeElement
    const focusTarget = element.querySelector<HTMLElement>('[role="dialog"]') ?? element
    dialogState(doc).stack.push({ element, dismiss: value, opener: opener instanceof HTMLElement ? opener : null })
    if (!focusTarget.hasAttribute('tabindex')) focusTarget.tabIndex = -1
    focusTarget.focus({ preventScroll: true })
  },
  updated(element, { value }) {
    const dialog = documents.get(element.ownerDocument)?.stack.find(item => item.element === element)
    if (dialog) dialog.dismiss = value
  },
  beforeUnmount(element) {
    const doc = element.ownerDocument
    const state = documents.get(doc)
    if (!state) return
    const index = state.stack.findIndex(item => item.element === element)
    if (index < 0) return
    const wasTop = index === state.stack.length - 1
    const [{ opener }] = state.stack.splice(index, 1)
    if (wasTop && opener?.isConnected && element.contains(doc.activeElement)) opener.focus({ preventScroll: true })
    if (!state.stack.length) {
      doc.removeEventListener('keydown', state.onKeydown)
      documents.delete(doc)
    }
  },
}
