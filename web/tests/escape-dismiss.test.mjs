import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTypeScript } from './source-loader.mjs'

test('Escape dismisses the newest dialog, restores focus and yields to fullscreen', () => {
  const doc = new EventTarget()
  class Element {
    constructor(parent = null) { this.parent = parent }
    ownerDocument = doc
    isConnected = true
    querySelector() { return null }
    hasAttribute() { return false }
    focus() { doc.activeElement = this }
    contains(element) { return element === this || (element ? this.contains(element.parent) : false) }
  }
  const { escapeDismiss } = loadTypeScript('src/escapeDismiss.ts', { HTMLElement: Element })
  const opener = new Element(), first = new Element(), innerOpener = new Element(first), second = new Element()
  const dismissals = []
  function open(dialog, label) {
    escapeDismiss.mounted(dialog, { value() {
      dismissals.push(label)
      escapeDismiss.beforeUnmount(dialog)
    } })
  }
  function escape(options = {}) {
    return doc.dispatchEvent(Object.assign(new Event('keydown', { cancelable: true }), { key: 'Escape', ...options }))
  }

  opener.focus()
  open(first, 'first')
  assert.equal(doc.activeElement, first)
  innerOpener.focus()
  open(second, 'second')
  doc.fullscreenElement = second
  assert.equal(escape(), true)
  doc.fullscreenElement = null
  assert.equal(escape({ repeat: true }), true)
  assert.deepEqual(dismissals, [])
  assert.equal(escape(), false)
  assert.deepEqual(dismissals, ['second'])
  assert.equal(doc.activeElement, innerOpener)
  assert.equal(escape(), false)
  assert.deepEqual(dismissals, ['second', 'first'])
  assert.equal(doc.activeElement, opener)
  assert.equal(escape(), true, 'the handler is removed when no dialogs are open')
})
