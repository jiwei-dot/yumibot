import { Monitor, Moon, Sun } from "lucide-react"
import { useTheme, type Mode } from "@/components/layout/Theme"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { SettingsGroup, SettingsRow, SettingsSection } from "./SettingsLayout"

export function GeneralSettings() {
  const { mode, setTheme } = useTheme()
  return (
    <SettingsSection title="Appearance">
      <SettingsGroup>
        <SettingsRow title="Theme" target="theme" htmlFor="theme" description="Choose how YumiBot looks on this device."
          control={<Select value={mode} onValueChange={value => setTheme(value as Mode)}>
            <SelectTrigger className="w-40" id="theme"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="system"><Monitor />System</SelectItem>
              <SelectItem value="light"><Sun />Light</SelectItem>
              <SelectItem value="dark"><Moon />Dark</SelectItem>
            </SelectContent>
          </Select>} />
      </SettingsGroup>
    </SettingsSection>
  )
}
