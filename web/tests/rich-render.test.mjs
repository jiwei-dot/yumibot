import assert from "node:assert/strict"
import test from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

const fence = (language, code) => ["```" + language, code, "```"].join("\n")
const svg = '<svg xmlns="http://www.w3.org/2000/svg"><circle><animate attributeName="r" values="0;5" dur="1s"/></circle></svg>'
const html = '<!doctype html><canvas></canvas><script>document.title = "Running"</script>'
const csp = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; object-src 'none'; frame-src 'none'; worker-src 'none'; base-uri 'none'; form-action 'none'"

function checkFrame(frame, source) {
  assert.ok(frame)
  assert.equal(frame.getAttribute("sandbox"), "allow-scripts")
  assert.equal(frame.getAttribute("referrerpolicy"), "no-referrer")
  assert.ok(frame.srcdoc.startsWith(`<!doctype html><meta http-equiv="Content-Security-Policy" content="${csp}">`))
  assert.ok(frame.srcdoc.includes(source))
}

test("mounted rich rendering", async t => {
  const { window, createRoot, server, find, byName, press, key, action } = await mounted(t)
  const { default: MarkdownAnswer } = await server.ssrLoadModule("/src/components/chat/MarkdownAnswer.tsx")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  const dialog = () => find('[role="dialog"]')
  const escape = () => key(document, "Escape")
  const frame = () => find("iframe")
  const mount = (t, Component = MarkdownAnswer) => {
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    return props => act(async () => app.render(props ? createElement(Component, props) : null))
  }
  async function waitFor(selector) {
    for (let i = 0; i < 100 && !find(selector); i++) await act(async () => { await delay(40) })
    assert.ok(find(selector), `Missing ${selector} in ${document.body.textContent}`)
    return find(selector)
  }

  await t.test("SVG defers Blob creation until complete, preserves animation and revokes the URL", async t => {
    const render = mount(t)
    const create = t.mock.method(URL, "createObjectURL", () => "blob:live-svg")
    const revoke = t.mock.method(URL, "revokeObjectURL", () => {})
    await render({ text: "```svg\n" + svg, live: true })
    assert.equal(find("img"), null)
    assert.match(find("pre").textContent, /animate/)
    assert.equal(create.mock.callCount(), 0)
    await render({ text: fence("svg", svg), live: false })
    assert.equal(find("img").src, "blob:live-svg")
    const blob = create.mock.calls[0].arguments[0]
    assert.equal(blob.type, "image/svg+xml")
    assert.equal((await blob.text()).trim(), svg)
    await press(byName("Zoom in"))
    assert.equal(find("img").style.width, "125%")
    await press(action("Code"))
    assert.equal(find("img"), null)
    assert.match(find("pre").textContent, /animate/)
    const copy = find('[data-streamdown="code-block-copy-button"]')
    assert.equal(copy.parentElement, byName("Download original").parentElement)
    assert.equal(find('[data-streamdown="code-block-actions"]'), null)
    await press(action("Preview"))
    assert.equal(find('[data-streamdown="code-block-copy-button"]'), null)
    assert.equal(find("img").src, "blob:live-svg")
    assert.equal(create.mock.callCount(), 1)
    await render(null)
    assert.deepEqual(revoke.mock.calls.map(c => c.arguments), [["blob:live-svg"]])
  })

  await t.test("SVG scripts are off until explicitly run and Stop restores the image", async t => {
    const source = "<svg><script>window.test = 1</script></svg>"
    await mount(t)({ text: fence("svg", source), live: false })
    assert.ok(find("img").src.startsWith("blob:"))
    assert.equal(frame(), null)
    await press(action("Run interactive"))
    checkFrame(frame(), source)
    await press(action("Stop"))
    assert.equal(frame(), null)
    assert.ok(find("img"))
  })

  await t.test("HTML runs on demand in one restricted frame and loses approval on Stop, Code, close or edit", async t => {
    const render = mount(t)
    await render({ text: fence("html", html), live: false })
    assert.equal(frame(), null)
    for (const label of ["Stop", "Code"]) {
      await press(action("Run preview"))
      checkFrame(frame(), html)
      await press(action(label))
      assert.equal(frame(), null)
    }
    await press(action("Run preview"))
    await press(byName("Fullscreen"))
    assert.equal(document.querySelectorAll("iframe").length, 1)
    checkFrame(dialog().querySelector("iframe"), html)
    await escape()
    assert.equal(frame(), null)
    await press(action("Run preview"))
    await render({ text: fence("html", html + "<p>Edited</p>"), live: false })
    assert.equal(frame(), null)
  })

  await t.test("JavaScript fences are opt-in and run only inside the sandbox", async t => {
    await mount(t)({ text: fence("js", "document.body.append(42)"), live: false })
    assert.equal(frame(), null)
    await press(action("Run preview"))
    checkFrame(frame(), "<script>document.body.append(42)")
  })

  await t.test("workspace images keep the original media, zoom, reset, download and close on Escape", async t => {
    const render = mount(t)
    for (const ext of ["svg", "gif", "png", "jpg", "webp", "avif"]) {
      await render({ text: `![Ride](sandbox:/workspace/sub/a%20b.${ext})`, live: false })
      const src = "/api/sandbox/preview?path=sub%2Fa+b." + ext
      assert.equal(find("img").getAttribute("src"), src)
      await press(find("img"))
      const image = dialog().querySelector("img")
      assert.equal(image.getAttribute("src"), src)
      await press(byName("Zoom in"))
      assert.equal(image.style.width, "125%")
      await press(byName("Fit"))
      assert.equal(image.style.width, "100%")
      await press(byName("Zoom out"))
      assert.equal(image.style.width, "75%")
      assert.equal(dialog().querySelector("a[download]").getAttribute("href"), "/api/sandbox/download?path=sub%2Fa+b." + ext)
      await escape()
      assert.equal(dialog(), null)
    }
  })

  await t.test("workspace Markdown scopes inline images, downloads and linked previews to the same root", async t => {
    const workspace = { kind: "local", device_id: "a", root_id: "b", online: true }
    await mount(t)({ workspace, text: "![Map](./map.png) [Movie](./movie.mp4)", live: false })
    assert.equal(find("img").getAttribute("src"), api.preview("map.png", workspace))
    assert.equal(byName("Download original").getAttribute("href"), api.download("map.png", workspace))
    assert.equal(find("a[download]:not([aria-label])").getAttribute("href"), api.download("movie.mp4", workspace))
    await press(byName("Preview movie.mp4"))
    assert.equal(dialog().querySelector("video").getAttribute("src"), api.media("movie.mp4", workspace))
  })

  await t.test("workspace links retain downloads alongside media previews", async t => {
    await mount(t)({ text: "[Movie](sandbox:/workspace/ride.mp4)", live: false })
    assert.equal(find("a[download]").getAttribute("href"), api.download("ride.mp4"))
    await press(byName("Preview ride.mp4"))
    assert.equal(dialog().querySelector("video[controls]").getAttribute("src"), api.media("ride.mp4"))
  })

  await t.test("file explorer routes images, media, source and markdown to the correct viewers", async t => {
    const { FileExplorer } = await server.ssrLoadModule("/src/components/sandbox/FileExplorer.tsx")
    const names = ["a.svg", "a.mp4", "a.mp3", "a.html", "a.json", "a.csv", "a.md", "a.txt", "a.bin"]
    t.mock.method(api, "files", async () => ({ entries: names.map(name => ({ name, size_bytes: 1 })) }))
    const fetch = t.mock.method(globalThis, "fetch", async url => new Response(url.endsWith(".md") ? "**Hello**" : html))
    await mount(t, FileExplorer)({})
    assert.equal(action("a.bin"), undefined)
    for (const [name, tag, endpoint] of [["a.svg", "img", "preview"], ["a.mp4", "video[controls]", "media"], ["a.mp3", "audio[controls]", "media"]]) {
      assert.equal(byName("Download " + name).getAttribute("href"), api.download(name))
      await press(action(name))
      assert.equal(dialog().querySelector(tag).getAttribute("src"), `/api/sandbox/${endpoint}?path=${name}`)
      await escape()
    }
    assert.equal(fetch.mock.callCount(), 0)
    for (const name of ["a.html", "a.json", "a.csv", "a.txt", "a.md"]) {
      await press(action(name))
      assert.equal(fetch.mock.calls.at(-1).arguments[0], "/api/sandbox/source?path=" + name)
      assert.equal(frame(), null)
      if (name === "a.md") assert.equal((await waitFor('[data-streamdown="strong"]')).textContent, "Hello")
      else assert.equal(dialog().querySelector("pre").textContent, html)
      if (name === "a.html") {
        await press(action("Run preview"))
        checkFrame(frame(), html)
      }
      await escape()
      assert.equal(frame(), null)
    }
  })

  await t.test("attachment cards use thread and attachment IDs, with the legacy path fallback", async t => {
    const { AssistantTurn } = await server.ssrLoadModule("/src/components/chat/AssistantTurn.tsx")
    const render = mount(t, AssistantTurn)
    const file = { name: "a.svg", size_bytes: 32, attachment_id: "a/b" }
    const turn = { turn_id: "a", status: "succeeded", events: [{ sequence: 1, kind: "file", file }] }
    await render({ turn, threadId: "t 1", details: false })
    const base = "/api/threads/t%201/attachments/a%2Fb/"
    assert.equal(find("img").getAttribute("src"), base + "preview")
    assert.equal(find('a[download="a.svg"]').getAttribute("href"), base + "download")
    await render({ turn, details: false })
    assert.equal(find('a[download="a.svg"]').getAttribute("href"), api.download(file.name))
  })

  await t.test("linked thumbnails preserve their link without nesting controls", async t => {
    await mount(t)({ text: "[![Ride](sandbox:/workspace/ride.gif)](https://example.org/info)", live: false })
    assert.equal(find("a img").getAttribute("src"), api.preview("ride.gif"))
    assert.equal(find("a button, a a"), null)
  })

  await t.test("document errors keep the download available and closing cancels a pending request", async t => {
    const { FilePreview } = await server.ssrLoadModule("/src/components/sandbox/FilePreview.tsx")
    const render = mount(t, FilePreview)
    const fetch = t.mock.method(globalThis, "fetch", async () => new Response("private failure", { status: 403 }))
    await render({ path: "denied.txt", close() {} })
    assert.doesNotMatch(find('[role="alert"]').textContent, /private failure/)
    assert.equal(dialog().querySelector("a[download]").getAttribute("href"), api.download("denied.txt"))
    const pending = Promise.withResolvers()
    fetch.mock.mockImplementation(() => pending.promise)
    await render({ path: "pending.html", close() {} })
    const { signal } = fetch.mock.calls.at(-1).arguments[1]
    assert.equal(signal.aborted, false)
    await render(null)
    assert.equal(signal.aborted, true)
    pending.resolve(new Response(html))
  })

  await t.test("ordinary code fences and tables retain native Streamdown controls", async t => {
    const text = fence("python", "print(1)") + "\n\n| A | B |\n|---|---|\n| 1 | 2 |"
    await mount(t)({ text, live: false })
    assert.ok(find('[data-streamdown="code-block-copy-button"]'))
    assert.ok(find('[data-streamdown="code-block-download-button"]'))
    await waitFor('[data-streamdown="code-block-body"] pre span[style*="--shiki-dark"]')
    for (const title of ["Copy table", "Download table", "View fullscreen"]) assert.ok(find(`button[title="${title}"]`))
    await press(find('button[title="View fullscreen"]'))
    const fullscreen = find('[data-streamdown="table-fullscreen"] table')
    assert.ok(fullscreen)
    assert.equal(fullscreen.closest(".markdown-answer"), null)
  })

  await t.test("long inline tables grow with the answer during and after streaming", async t => {
    const render = mount(t)
    const rows = Array.from({ length: 50 }, (_, i) => `| ${i} | ${i + 1} |`)
    const text = ["| A | B |", "|---|---|", ...rows].join("\n")
    for (const live of [true, false]) {
      await render({ text, live })
      const table = find('.markdown-answer [data-streamdown="table-wrapper"] > div:last-child > table')
      assert.equal(table.tBodies[0].rows.length, rows.length)
      assert.equal(table.parentElement.style.maxHeight, "")
    }
  })

  await t.test("CJK emphasis, inline math, display math and math fences render with KaTeX trust disabled", async t => {
    const text = ["这是**「强调」**文本。 $x^2$", "$$\ny = 1\n$$", fence("math", "z^3"), "$\\href{https://example.org}{unsafe}$"].join("\n\n")
    await mount(t)({ text, live: false })
    await waitFor(".katex-display")
    assert.equal(find('[data-streamdown="strong"]').textContent, "「强调」")
    assert.equal(document.querySelectorAll(".katex-display").length, 2)
    assert.ok(document.querySelectorAll(".katex").length >= 3)
    assert.equal(find(".katex a"), null)
  })

  await t.test("Mermaid renders a diagram through the official plugin", async t => {
    // Supply only browser layout and visibility APIs missing from jsdom.
    for (const key of ["CSSStyleSheet", "CSS", "DOMParser", "XMLSerializer", "SVGGraphicsElement"]) {
      globalThis[key] = window[key]
      t.after(() => { delete globalThis[key] })
    }
    window.SVGElement.prototype.getBBox = () => ({ x: 0, y: 0, width: 50, height: 20 })
    window.SVGElement.prototype.getComputedTextLength = () => 50
    globalThis.IntersectionObserver = class {
      constructor(callback) { this.callback = callback }
      observe() { this.callback([{ isIntersecting: true }]) }
      takeRecords() { return [] }
      disconnect() {}
    }
    t.after(() => { delete globalThis.IntersectionObserver })
    await mount(t)({ text: fence("mermaid", "graph TD\nA-->B"), live: false })
    const diagram = await waitFor('[data-streamdown="mermaid"] [role="img"] svg')
    assert.match(diagram.textContent, /A/)
    assert.match(diagram.textContent, /B/)
    assert.ok(find('[data-streamdown="mermaid-block-actions"] button[title="View fullscreen"]'))
    assert.ok(byName("Zoom in"))
    assert.ok(byName("Reset zoom and pan"))
  })
})
