import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'
import { transformSync } from 'esbuild'

const require = createRequire(import.meta.url)
const root = fileURLToPath(new URL('../', import.meta.url))

// Load the real TypeScript module graph in one isolated browser-like context.
export function createSourceLoader(globals = {}) {
  const modules = new Map()
  const context = vm.createContext({ console, URL, URLSearchParams, AbortController, setTimeout, clearTimeout, ...globals })
  function load(file) {
    const path = resolve(root, file)
    if (modules.has(path)) return modules.get(path).exports
    const module = { exports: {} }
    modules.set(path, module)
    const code = transformSync(readFileSync(path, 'utf8'), { loader: 'ts', format: 'cjs', define: { 'import.meta.env': '{}' } }).code
    const run = vm.runInContext(`(function(require, module, exports) {\n${code}\n})`, context, { filename: path })
    run(id => id.startsWith('.') ? load(resolve(dirname(path), id.endsWith('.ts') ? id : `${id}.ts`)) : require(id), module, module.exports)
    return module.exports
  }
  return { load }
}

export function loadTypeScript(file, globals = {}) {
  return createSourceLoader(globals).load(file)
}


// Vue harnesses stub service imports and load shared display logic from source.
export function requireViewModule(id) {
  if (/^\.\.?\/(?:utils\/|router\/navigation$|theme$)/.test(id)) {
    return loadTypeScript(`src/${id.replace(/^\.\.?\//, '')}.ts`)
  }
  return require(id)
}
