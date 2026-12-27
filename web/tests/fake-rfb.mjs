export default class FakeRFB extends EventTarget {
  static clients = []

  constructor(screen, url) {
    super()
    this.screen = screen
    this.url = url
    this.canvas = document.createElement("canvas")
    this.canvas.tabIndex = 0
    screen.appendChild(this.canvas)
    FakeRFB.clients.push(this)
  }

  focus() { this.canvas.focus() }

  disconnect() {
    this.canvas.remove()
    this.dispatchEvent(new Event("disconnect"))
  }
}
