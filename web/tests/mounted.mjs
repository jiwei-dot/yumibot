import { fileURLToPath } from "node:url"
import { JSDOM } from "jsdom"
import { createServer } from "vite"
import { act } from "react"

export async function mounted(t, aliases = {}) {
  const dom = new JSDOM("<!doctype html><div id='root'></div>", { pretendToBeVisual: true, url: "https://example.org" })
  const { window } = dom
  window.WebSocket = class { close() {} }
  window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} })
  window.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} }
  window.HTMLElement.prototype.scrollIntoView = () => {}
  window.HTMLElement.prototype.scrollTo ??= function (options) { this.scrollTop = options.top ?? this.scrollTop }
  window.HTMLElement.prototype.hasPointerCapture = () => false
  const globals = ["window", "document", "DocumentFragment", "HTMLElement", "HTMLSelectElement",
    "EventTarget", "location", "WebSocket", "NodeFilter", "Element", "HTMLInputElement", "SVGElement", "HTMLButtonElement", "KeyboardEvent", "PointerEvent",
    "ResizeObserver", "matchMedia", "localStorage", "MouseEvent", "FocusEvent", "MutationObserver", "Node",
    "Event", "CustomEvent", "FormData", "getComputedStyle", "requestAnimationFrame", "cancelAnimationFrame"]
  for (const key of globals) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: window[key] })
    t.after(() => previous ? Object.defineProperty(globalThis, key, previous) : delete globalThis[key])
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true
  t.after(() => { window.close(); delete globalThis.IS_REACT_ACT_ENVIRONMENT })
  const { createRoot } = await import("react-dom/client")
  const root = fileURLToPath(new URL("../", import.meta.url))
  const server = await createServer({
    root, configFile: false, resolve: { alias: { "@": root + "src", ...aliases } },
    server: { middlewareMode: true, hmr: false, ws: false, watch: null }, optimizeDeps: { noDiscovery: true },
  })
  t.after(() => server.close())
  const input = (node, value) => act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(node), "value").set.call(node, value)
    node.dispatchEvent(new window.Event("input", { bubbles: true }))
  })
  const find = selector => document.querySelector(selector)
  const byName = label => find(`[aria-label="${label}"]`)
  const action = text => [...document.querySelectorAll("button")].find(b => b.textContent.trim() === text)
  const press = node => act(async () => node.click())
  const key = (node, key, options) => act(async () => {
    node.dispatchEvent(new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...options }))
  })
  return { dom, window, createRoot, server, input, find, byName, action, press, key }
}
