import { useEffect, useLayoutEffect, useRef, useState } from "react"
import { phaseDuration, type VisualPhase } from "@/components/ui/iridescent-frame"
import { working } from "./liveEvents"
import type { LiveDrive } from "./useLiveDrive"

export function useTheaterPhase(live: LiveDrive, chat: VisualPhase) {
  const [motion, setMotion] = useState<"launching" | "completing">()
  const [input, setInput] = useState<"focused" | "typing">()
  const settle = useRef<ReturnType<typeof setTimeout>>(undefined)
  const acting = working(live.state)
  const waiting = !!live.ask || live.state === "waiting" || live.state === "paused"
  const talking = live.level > 0.08 || !!live.transcript
  const completed = useRef(0)
  const success = live.delivery === "complete"

  useLayoutEffect(() => {
    const done = live.completion > completed.current
    completed.current = live.completion
    if (acting || waiting || !live.active) {
      clearTimeout(settle.current)
      setInput(undefined)
    }
    if (acting) setMotion("launching")
    else if (success && done) setMotion("completing")
    else setMotion(undefined)
  }, [acting, waiting, live.active, live.completion, success])
  useEffect(() => {
    if (!motion) return
    const timer = setTimeout(() => setMotion(undefined), phaseDuration[motion])
    return () => clearTimeout(timer)
  }, [motion])
  useEffect(() => () => clearTimeout(settle.current), [])

  function interact(value?: "focused" | "typing") {
    clearTimeout(settle.current)
    setInput(value)
    if (value && motion === "completing") setMotion(undefined)
    if (value === "typing") settle.current = setTimeout(() => setInput("focused"), 650)
  }
  function currentPhase(): VisualPhase {
    if (waiting) return "waiting"
    if (acting) return motion === "launching" ? motion : "working"
    if (chat === "working" || chat === "launching" || chat === "waiting") return chat
    if (talking || input === "typing" || live.speaking || live.state === "speaking") return "typing"
    if (motion === "completing" && success && !live.error) return motion
    if (chat !== "ready") return chat
    return input || !live.muted || live.pushing ? "focused" : "ready"
  }
  const phase = currentPhase()
  return { phase, interact, done: phase === "completing" && motion === "completing" }
}
