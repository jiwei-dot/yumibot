import assert from "node:assert/strict"
import test from "node:test"
import { active, mergeTurn, socketURL } from "../src/api/events.ts"

const answer = (sequence, text) => ({ turn_id: "a", kind: "answer", sequence, text })
const turn = { turn_id: "a", status: "running", prompt: "Hello", events: [answer(2, "there")] }

test("overlapping replays preserve the prompt and order each answer fragment once", () => {
  const update = { turn_id: "a", status: "succeeded", events: [
    answer(2, "there"), answer(1, "Hi "), { ...answer(3, "other"), turn_id: "b" },
  ] }
  const next = mergeTurn(turn, update)
  assert.equal(next.prompt, turn.prompt)
  assert.equal(next.events.map(e => e.text).join(""), "Hi there")
  assert.deepEqual(mergeTurn(next, update), next)
  assert.equal(turn.events.length, 1)
})

test("unrelated or stale updates cannot change a turn's identity or restart it", () => {
  assert.equal(mergeTurn(turn, { turn_id: "b", status: "failed" }), turn)
  assert.equal(mergeTurn(turn, { turn_id: "a", status: "pending" }).status, "running")
  for (const status of ["canceled", "failed", "succeeded"]) {
    assert.equal(active(status), false)
    assert.equal(mergeTurn({ ...turn, status }, turn).status, status)
  }
})

test("the event and desktop sockets share the page origin and TLS setting", () => {
  for (const [http, ws] of [["https", "wss"], ["http", "ws"]]) {
    globalThis.location = new URL(http + "://localhost:5173/")
    assert.equal(socketURL("/api/events"), ws + "://localhost:5173/api/events")
    assert.equal(socketURL("/api/sandbox/vnc"), ws + "://localhost:5173/api/sandbox/vnc")
  }
  delete globalThis.location
})
