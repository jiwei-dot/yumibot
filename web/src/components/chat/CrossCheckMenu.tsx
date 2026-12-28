import { ListChecks } from "lucide-react"
import type { Turn } from "@/api/types"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import type { ComposerDraft } from "./useComposerDraft"
import type { ModelSelection } from "./useModelSelection"

export interface CrossCheckProps {
  turn: Turn
  providers?: ModelSelection["providers"]
  disabled?: boolean
  onSend?: ComposerDraft["sendAction"]
}

export function CrossCheckMenu({ turn, providers, disabled, onSend }: CrossCheckProps) {
  if (!onSend || turn.parent_turn_id || turn.status !== "succeeded" || !turn.engine) return null
  // The shared model picker has already applied policy, availability and hidden-model filters.
  const alternatives = providers?.filter(provider => !provider.textOnly && provider.engine !== turn.engine && provider.models.length)
  if (!alternatives?.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="xs" disabled={disabled} title="Review with another engine">
          <ListChecks />Cross-check
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" className="max-w-xs">
        {alternatives.map(provider => (
          <DropdownMenuGroup key={provider.engine}>
            <DropdownMenuLabel className="text-xs text-muted-foreground">{provider.name}</DropdownMenuLabel>
            {provider.models.map(model => (
              <DropdownMenuItem key={model.key} disabled={disabled} onSelect={() => void onSend({
                prompt: "Cross-check the previous response and verify workspace outputs.",
                model: model.key, review_of_turn_id: turn.turn_id,
              })}>
                <span className="truncate">{model.name}</span>
              </DropdownMenuItem>
            ))}
          </DropdownMenuGroup>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
