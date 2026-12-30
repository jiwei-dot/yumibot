import assert from "node:assert/strict"
import { readdirSync, readFileSync } from "node:fs"
import { dirname, join, normalize, relative, sep } from "node:path"
import test from "node:test"
import { fileURLToPath } from "node:url"

const root = fileURLToPath(new URL("../", import.meta.url))
const read = file => readFileSync(join(root, file), "utf8")
const files = readdirSync(join(root, "src"), { recursive: true, withFileTypes: true })
  .filter(entry => entry.isFile())
  .map(entry => relative(root, join(entry.parentPath, entry.name)).split(sep).join("/"))
  .sort()
const components = files.filter(file => file.startsWith("src/components/"))
const business = /^src\/components\/(settings|admin|chat|providers|sandbox|auth|layout)(?:\/|$)/

function checkLength(file, limit) {
  const lines = read(file).split(/\r?\n/)
  const count = lines.length - (lines.at(-1) === "" ? 1 : 0)
  assert.ok(count <= limit, `${file} has ${count} lines (limit ${limit})`)
}

test("ui-boundaries: shadcn uses the shared stylesheet and UI directory", () => {
  const config = JSON.parse(read("components.json"))
  assert.equal(config.tailwind.css, "src/styles/globals.css")
  assert.equal(config.aliases.ui, "@/components/ui")
})

test("ui-boundaries: one small global stylesheet", () => {
  assert.deepEqual(files.filter(file => /\.css$/i.test(file)), ["src/styles/globals.css"])
  checkLength("src/styles/globals.css", 120)
})

test("ui-boundaries: use the registry Select", () => {
  for (const file of files) assert.doesNotMatch(read(file), /<\s*select\b/, file)
})

test("ui-boundaries: primitives never import business components or API modules", () => {
  const imports = /\b(?:from\s*|import\s*(?:\(\s*)?|require\s*\(\s*)["'`]([^"'`]+)["'`]/g
  for (const file of components.filter(file => file.startsWith("src/components/ui/"))) {
    for (const [, specifier] of read(file).matchAll(imports)) {
      const path = specifier.startsWith(".") ? join(dirname(file), specifier) : specifier.replace(/^@\//, "src/")
      const target = normalize(path).split(sep).join("/")
      assert.doesNotMatch(target, /^src\/(?:components\/)?api(?:[./]|$)/, `${file} imports ${specifier}`)
      assert.doesNotMatch(target, business, `${file} imports ${specifier}`)
    }
  }
})

test("ui-boundaries: business components stay within 250 lines", () => {
  for (const file of components.filter(file => business.test(file))) checkLength(file, 250)
})

test("ui-boundaries: chat and other business components use semantic colors", () => {
  const checked = components.filter(file => business.test(file))
  assert.ok(checked.includes("src/components/chat/AgentTrace.tsx"))
  for (const file of checked) {
    assert.doesNotMatch(read(file), /#(?:[\da-f]{3,4}|[\da-f]{6}|[\da-f]{8})\b|oklch\s*\(/i, file)
  }
})

test("ui-boundaries: settings pages use shared page primitives", () => {
  const pages = new Set(["PolicySwitches", "UserQuotas", "RuntimeSettings", "NetworkSettings", "LiveRealtimeSettings", "UsageOverview",
    "ProviderModelsSection", "ProviderHub", "ProviderDetail", "AutoRoutingSection", "GeneralSettings"])
  for (const file of components.filter(path => /^src\/components\/(settings|admin|chat|providers)\//.test(path))) {
    const source = read(file)
    const name = file.split("/").at(-1).replace(/\.tsx$/, "")
    if (pages.delete(name)) {
      assert.match(source, /from\s+["'][^"']*\/SettingsLayout["']/, file)
      assert.match(source, /<Settings(?:Group|Section|Row)\b/, file)
      assert.doesNotMatch(source, /["'][^"']*\/ui\/card["']/, file)
    }
  }
  assert.deepEqual([...pages], [], "Missing settings pages")
})

test("ui-boundaries: primary provider rows hide internal identifiers and routing priority", () => {
  for (const file of components.filter(path => /\/admin\/(?:Provider|AccountRow)/.test(path))) {
    assert.doesNotMatch(read(file), /account\s*\.\s*id\s*\.\s*slice|Priority\s/, file)
  }
})

test("ui-boundaries: shared providers and chat never depend on admin", () => {
  for (const file of components.filter(path => /^src\/components\/(chat|providers)\//.test(path))) {
    assert.doesNotMatch(read(file), /["'][^"']*\/admin\//, file)
  }
})

test("ui-boundaries: every backend EngineKind is registered in web providers, icons and types", () => {
  const source = file => read(file).replace(/\/\*[\s\S]*?\*\/|^\s*\/\/.*$/gm, "")
  const domain = source("../internal/contract/domain.go")
  const constants = new Map([...domain.matchAll(/^\s*(Engine\w+)\s+EngineKind\s*=\s*"([^"]+)"/gm)]
    .map(([, name, value]) => [name, value]))
  const catalog = source("../internal/modelcatalog/catalog.go")
  const list = catalog.match(/func\s+Engines\(\)\s*\[\]contract\.EngineKind\s*\{\s*return\s+\[\]contract\.EngineKind\s*\{([^}]*)\}/)?.[1]
  assert.ok(list, "Cannot read modelcatalog.Engines()")
  const engines = list.split(",").map(item => item.trim()).filter(Boolean).map(item => {
    const name = item.match(/^contract\.(Engine\w+)$/)?.[1]
    assert.ok(constants.has(name), `Unknown EngineKind in modelcatalog.Engines(): ${item}`)
    return constants.get(name)
  }).sort()
  assert.ok(engines.length && engines.length === new Set(engines).size, "Expected unique catalog engines")
  assert.deepEqual([...constants.values()].sort(), engines, "contract.EngineKind and modelcatalog.Engines() differ")

  const union = source("src/api/types.ts").match(/export\s+type\s+Engine\s*=\s*((?:\s*\|?\s*["'][\w-]+["'])+)/)?.[1]
  const providers = source("src/components/providers/providers.ts").match(/export\s+const\s+providers\b[^=]*=\s*\[([^\]]*)\]/)?.[1]
  const icons = source("src/components/providers/ProviderIcons.tsx").match(/export\s+const\s+providerIcons\b[^=]*=\s*\{([^}]*)\}/)?.[1]
  const values = (body, pattern) => [...(body ?? "").matchAll(pattern)].map(match => match[1]).sort()
  assert.deepEqual(values(union, /["']([\w-]+)["']/g), engines, "types.ts Engine union")
  assert.deepEqual(values(providers, /\bengine\s*:\s*["']([\w-]+)["']/g), engines, "providers.ts providers")
  assert.deepEqual(values(icons, /(?:^|,)\s*["']?([\w-]+)["']?\s*:/g), engines, "ProviderIcons.tsx providerIcons")
})
