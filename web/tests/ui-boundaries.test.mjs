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
const business = /^src\/components\/(admin|chat|sandbox|auth|layout)(?:\/|$)/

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
  for (const file of components) assert.doesNotMatch(read(file), /<\s*select\b/, file)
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
