import { useEffect, useMemo, useState } from "react"
import type { Bootstrap, Engine, ModelOption, WorkspaceKind } from "@/api/types"

export interface PickerModel extends ModelOption {
  textOnly: boolean
  engine: Engine
  key: string
}

function read(key: string) {
  try {
    return JSON.parse(localStorage.getItem(key) ?? "null")
  } catch {
    return null
  }
}

function write(key: string, value: unknown) {
  try {
    localStorage.setItem(key, JSON.stringify(value))
  } catch { /* Keep preferences in memory when storage is unavailable. */ }
}

function preferences(user: string) {
  const favorites = read("yumibot.favorites." + user)
  const efforts = read("yumibot.effort." + user)
  return {
    user,
    favorites: new Set<string>(Array.isArray(favorites) ? favorites : []),
    efforts: (efforts && typeof efforts === "object" && !Array.isArray(efforts) ? efforts : {}) as Record<string, string>,
    key: "",
  }
}

export function useModelSelection({ policy, model_catalog, user }: Bootstrap, kind?: WorkspaceKind) {
  const [prefs, setPrefs] = useState(() => preferences(user.id))
  if (prefs.user !== user.id) setPrefs(preferences(user.id))

  const providers = useMemo(() => policy.allow_model_selection
    ? (model_catalog ?? []).filter(provider => provider.available !== false).map(provider => {
      const textOnly = (kind === "cloud" && provider.supports_cloud_files === false)
        || (kind === "local" && provider.supports_local_mcp === false)
      return {
        ...provider, textOnly,
        models: provider.models.filter(model => !model.hidden).map(model => ({
          ...model, textOnly, engine: provider.engine, key: `${provider.engine}:${model.id}`,
        })),
      }
    }) : [], [policy.allow_model_selection, model_catalog, kind])
  const models = providers.flatMap(provider => provider.models)
  const selected = models.find(model => !model.textOnly && model.key === prefs.key)
  const favorites = new Set(models.filter(model => prefs.favorites.has(model.key)).map(model => model.key))
  const effort = selected && [prefs.efforts[selected.key], selected.default_effort]
    .find(value => value && selected.efforts?.includes(value))

  // Derive the outgoing fields synchronously, then forget invalidated selections.
  useEffect(() => {
    if (prefs.key && !selected) setPrefs(current => ({ ...current, key: "" }))
  }, [prefs.key, selected])

  function toggleFavorite(key: string) {
    const next = new Set(favorites)
    if (next.has(key)) next.delete(key)
    else next.add(key)
    setPrefs({ ...prefs, favorites: next })
    write("yumibot.favorites." + user.id, [...next])
  }

  function chooseEffort(value: string) {
    if (!selected?.efforts?.includes(value)) return
    const efforts = { ...prefs.efforts, [selected.key]: value }
    setPrefs({ ...prefs, efforts })
    write("yumibot.effort." + user.id, efforts)
  }

  return {
    providers, models, selected, effort, favorites, toggleFavorite, chooseEffort,
    choose: (model?: PickerModel) => {
      if (!model?.textOnly) setPrefs({ ...prefs, key: model?.key ?? "" })
    },
  }
}

export type ModelSelection = ReturnType<typeof useModelSelection>
