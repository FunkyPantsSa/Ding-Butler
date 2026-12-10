import type { ObjectDirective } from 'vue'

type MenuState = {
  menus: Set<HTMLDetailsElement>
  onClick: (event: MouseEvent) => void
  onKeydown: (event: KeyboardEvent) => void
}

const documents = new WeakMap<Document, MenuState>()

function closeMenu(menu: HTMLDetailsElement, restoreFocus: boolean) {
  menu.open = false
  if (restoreFocus) menu.querySelector('summary')?.focus({ preventScroll: true })
}

function menuState(doc: Document) {
  const existing = documents.get(doc)
  if (existing) return existing

  const menus = new Set<HTMLDetailsElement>()
  const state: MenuState = {
    menus,
    onClick(event) {
      const path = event.composedPath()
      const action = event.target instanceof Element ? event.target.closest('button:not(:disabled), a[href]') : null
      for (const menu of menus) {
        if (!menu.open) continue
        if (!path.includes(menu)) closeMenu(menu, false)
        else if (action && menu.contains(action)) closeMenu(menu, true)
      }
    },
    onKeydown(event) {
      if (event.key !== 'Escape' || event.defaultPrevented || event.repeat || event.isComposing || doc.fullscreenElement) return
      const focused = doc.activeElement
      for (const menu of menus) {
        if (!menu.open) continue
        if (menu.isConnected) event.preventDefault()
        closeMenu(menu, menu.contains(focused))
      }
    },
  }
  // Close in the click phase so an inline menu collapsing cannot shift the outside click's target.
  doc.addEventListener('click', state.onClick, true)
  doc.addEventListener('keydown', state.onKeydown)
  documents.set(doc, state)
  return state
}

export const dismissActionMenu: ObjectDirective<HTMLDetailsElement> = {
  mounted(menu) {
    menuState(menu.ownerDocument).menus.add(menu)
  },
  beforeUnmount(menu) {
    const doc = menu.ownerDocument
    const state = documents.get(doc)
    if (!state) return
    state.menus.delete(menu)
    if (!state.menus.size) {
      doc.removeEventListener('click', state.onClick, true)
      doc.removeEventListener('keydown', state.onKeydown)
      documents.delete(doc)
    }
  },
}
