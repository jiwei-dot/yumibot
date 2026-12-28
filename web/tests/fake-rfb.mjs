export default class FakeRFB extends EventTarget {
  static clients = []
  disconnects = 0
  changes = []

  constructor(screen, url) {
    super()
    this.screen = screen
    this.url = url
    this.canvas = document.createElement("canvas")
    this.canvas.tabIndex = 0
    screen.appendChild(this.canvas)
    FakeRFB.clients.push(this)
  }

  set viewOnly(value) {
    this.changes.push(["viewOnly", value])
    this.view = value
  }
  get viewOnly() { return this.view }
  set resizeSession(value) {
    this.changes.push(["resizeSession", value])
    this.resize = value
  }
  get resizeSession() { return this.resize }

  focus() { this.canvas.focus() }
  connect() { this.dispatchEvent(new Event("connect")) }

  disconnect() {
    this.disconnects++
    this.canvas.remove()
    this.dispatchEvent(new Event("disconnect"))
  }
}
