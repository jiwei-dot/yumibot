const sampleRate = 16000
const chunkSize = 1920 // 120 ms

interface Capture {
  onSpeechStart: () => void
  onSpeechEnd: () => void
  onAudio: (data: ArrayBuffer) => void
  onLevel: (level: number) => void
  onError: (message: string) => void
}

// Keep fractional sample time between callbacks (in particular at 44.1 kHz).
export function pcmCapture(rate: number, events: Capture) {
  let phase = 0, sum = 0, count = 0, used = 0
  let chunk = new Int16Array(chunkSize)
  let speaking = false, quiet = 0, meter = 0

  function finish(commit: boolean) {
    if (speaking && commit) {
      if (used) events.onAudio(chunk.slice(0, used).buffer)
      events.onSpeechEnd()
    }
    speaking = false
    phase = sum = count = used = quiet = meter = 0
    events.onLevel(0)
  }

  function push(samples: Float32Array) {
    let energy = 0
    for (const value of samples) energy += value * value
    const rms = Math.sqrt(energy / samples.length)
    meter += samples.length
    if (meter >= rate / 12) {
      events.onLevel(Math.min(1, rms * 10))
      meter = 0
    }
    if (rms > 0.018) {
      quiet = 0
      if (!speaking) events.onSpeechStart()
      speaking = true
    } else {
      if (!speaking) return
      quiet += samples.length
    }

    for (const value of samples) {
      sum += value
      count++
      phase += sampleRate
      if (phase < rate) continue
      phase -= rate
      chunk[used++] = Math.max(-32768, Math.min(32767, Math.round(sum / count * 32768)))
      sum = count = 0
      if (used === chunk.length) {
        events.onAudio(chunk.buffer)
        chunk = new Int16Array(chunkSize)
        used = 0
      }
    }
    if (quiet >= rate * 0.75) finish(true)
  }
  return { push, finish }
}

// Batch four render quanta for low-latency RMS detection without a message per quantum.
const worklet = `
class Microphone extends AudioWorkletProcessor {
  constructor() { super(); this.samples = new Float32Array(512); this.used = 0 }
  process(inputs) {
    const mono = inputs[0][0]
    if (mono) for (const sample of mono) {
      this.samples[this.used++] = sample
      if (this.used === this.samples.length) {
        this.port.postMessage(this.samples)
        this.used = 0
      }
    }
    return true
  }
}
registerProcessor("microphone", Microphone)`

async function processor(context: AudioContext, push: (samples: Float32Array) => void) {
  if (context.audioWorklet && window.AudioWorkletNode) {
    let url: string | undefined
    try {
      url = URL.createObjectURL(new Blob([worklet], { type: "text/javascript" }))
      await context.audioWorklet.addModule(url)
      const node = new window.AudioWorkletNode(context, "microphone")
      node.port.onmessage = event => push(event.data)
      return node
    } catch {
      // Some browsers expose AudioWorklet but disallow blob modules.
    } finally {
      if (url) URL.revokeObjectURL(url)
    }
  }
  const node = context.createScriptProcessor(512, 1, 1)
  node.onaudioprocess = event => push(event.inputBuffer.getChannelData(0))
  return node
}

export function microphone(events: Capture) {
  let stream: MediaStream | undefined
  let context: AudioContext | undefined
  let source: MediaStreamAudioSourceNode | undefined
  let node: AudioWorkletNode | ScriptProcessorNode | undefined
  let capture: ReturnType<typeof pcmCapture> | undefined
  let enabled = true, closed = false

  function disconnect() {
    node?.disconnect()
    if (node && "port" in node) node.port.close()
    else if (node) node.onaudioprocess = null
  }

  function stop() {
    if (closed) return
    closed = true
    stream?.getTracks().forEach(track => track.stop())
    source?.disconnect()
    disconnect()
    void context?.close()
  }

  async function start() {
    if (!window.AudioContext || !window.navigator.mediaDevices?.getUserMedia) {
      events.onError("Microphone unavailable")
      return
    }
    try {
      context = new window.AudioContext()
      if (context.state === "suspended") await context.resume()
      if (closed) return
      stream = await window.navigator.mediaDevices.getUserMedia({
        audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 },
      })
      if (closed) {
        stream.getTracks().forEach(track => track.stop())
        return
      }
      stream.getTracks().forEach(track => { track.enabled = enabled })
      capture = pcmCapture(context.sampleRate, events)
      source = context.createMediaStreamSource(stream)
      node = await processor(context, samples => { if (enabled && !closed) capture?.push(samples) })
      if (closed) return disconnect()
      source.connect(node)
      node.connect(context.destination) // Both processors leave the output silent.
    } catch (error) {
      if (closed) return
      stop()
      events.onError((error as Error).name === "NotAllowedError" ? "Microphone access denied" : "Microphone unavailable")
    }
  }
  void start()
  return {
    stop,
    setEnabled(value: boolean, commit = false) {
      enabled = value
      stream?.getTracks().forEach(track => { track.enabled = value })
      if (!value) capture?.finish(commit)
    },
  }
}

interface Recognition {
  lang: string
  continuous: boolean
  interimResults: boolean
  onspeechstart: () => void
  onresult: (e: { resultIndex: number; results: SpeechRecognitionResultList }) => void
  onerror: (e: { error: string }) => void
  onend: () => void
  start(): void
  stop(): void
  abort(): void
}

export function browserRecognition(events: Pick<Capture, "onSpeechStart" | "onError"> & {
  onText: (text: string, final: boolean) => void
}) {
  const api = window as Window & { SpeechRecognition?: new () => Recognition; webkitSpeechRecognition?: new () => Recognition }
  const Constructor = api.SpeechRecognition ?? api.webkitSpeechRecognition
  let current: Recognition | undefined
  let restart: number | undefined
  let enabled = false

  function listen() {
    if (!Constructor) {
      events.onError("Speech recognition unavailable")
      return
    }
    try {
      const recognition = current = new Constructor()
      recognition.lang = "zh-CN"
      recognition.continuous = recognition.interimResults = true
      recognition.onspeechstart = () => { if (current === recognition && enabled) events.onSpeechStart() }
      recognition.onresult = ({ resultIndex, results }) => {
        if (current !== recognition) return
        let interim = "", final = ""
        for (let i = resultIndex; i < results.length; i++) {
          const result = results[i]
          if (result.isFinal) final += result[0].transcript
          else interim += result[0].transcript
        }
        if (final.trim()) events.onText(final.trim(), true)
        if (interim && enabled) events.onText(interim, false)
      }
      recognition.onerror = ({ error }) => {
        if (current !== recognition || error === "no-speech" || error === "aborted") return
        enabled = false
        events.onError(error === "not-allowed" ? "Microphone access denied" : "Speech recognition unavailable")
      }
      recognition.onend = () => {
        if (current !== recognition) return
        current = undefined
        if (enabled) restart = window.setTimeout(listen, 250)
      }
      recognition.start()
    } catch {
      enabled = false
      events.onError("Speech recognition unavailable")
    }
  }

  return (value: boolean, commit = false) => {
    enabled = value
    window.clearTimeout(restart)
    if (current && commit && !value) {
      current.stop() // Allow the final push-to-talk result to arrive.
      return
    }
    const previous = current
    current = undefined
    previous?.abort()
    if (enabled) listen()
  }
}

export function speak(text: string) {
  const synth = window.speechSynthesis
  if (!synth || !window.SpeechSynthesisUtterance) return false
  const utterance = new window.SpeechSynthesisUtterance(text)
  utterance.lang = /[\p{Script=Han}\p{Script=Hiragana}\p{Script=Katakana}\p{Script=Hangul}]/u.test(text) ? "zh-CN" : "en-US"
  const voices = synth.getVoices?.() ?? []
  utterance.voice = voices.find(v => v.lang === utterance.lang) ??
    voices.find(v => v.lang.startsWith(utterance.lang.slice(0, 2))) ?? null
  synth.speak(utterance)
  return true
}

export function cancelSpeech() {
  window.speechSynthesis?.cancel()
}
