import type { Component, JSX } from "solid-js"
import { createMemo, createSignal, onMount, Show, splitProps } from "solid-js"
import { mountInlineSvgSprite, parseAndScopeSvgSprite } from "./inline-svg-sprite"
import sprite from "./provider-icons/sprite.svg"
import { iconNames, type IconName } from "./provider-icons/types"

const PROVIDER_SPRITE_ID = "hoxi-provider-icon-sprite"
const [providerSpriteInlined, setProviderSpriteInlined] = createSignal(false)
const [providerSpriteFallback, setProviderSpriteFallback] = createSignal(false)
let providerSpriteLoading = false

function ensureProviderIconSprite() {
  if (providerSpriteInlined() || providerSpriteFallback() || providerSpriteLoading) return
  if (typeof document === "undefined") return
  if (document.getElementById(PROVIDER_SPRITE_ID)) {
    setProviderSpriteInlined(true)
    return
  }
  if (typeof fetch !== "function") {
    setProviderSpriteFallback(true)
    return
  }
  providerSpriteLoading = true
  void fetch(sprite)
    .then((res) => {
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      return res.text()
    })
    .then((raw) => {
      if (document.getElementById(PROVIDER_SPRITE_ID)) {
        setProviderSpriteInlined(true)
        return
      }
      const svg = parseAndScopeSvgSprite(raw, "hoxi-pi-")
      if (!svg || !mountInlineSvgSprite(PROVIDER_SPRITE_ID, svg)) {
        throw new Error("invalid provider icon sprite")
      }
      setProviderSpriteInlined(true)
    })
    .catch(() => {
      providerSpriteLoading = false
      setProviderSpriteFallback(true)
    })
}

export type ProviderIconProps = JSX.SVGElementTags["svg"] & {
  id: string
}

const ICON_ALIASES: Record<string, IconName> = {
  antigravity: "google",
  "gemini-cli": "google",
  "claude-code": "anthropic",
  "grok-cli": "xai",
  qoder: "alibaba",
}

export const ProviderIcon: Component<ProviderIconProps> = (props) => {
  const [local, rest] = splitProps(props, ["id", "class", "classList"])
  ensureProviderIconSprite()
  onMount(ensureProviderIconSprite)
  const resolved = createMemo(() => {
    const alias = ICON_ALIASES[local.id]
    if (alias) return alias
    return iconNames.includes(local.id as IconName) ? local.id : "synthetic"
  })
  const href = createMemo(() => {
    if (providerSpriteInlined()) return `#${resolved()}`
    if (providerSpriteFallback()) return `${sprite}#${resolved()}`
    return ""
  })
  return (
    <svg
      data-component="provider-icon"
      {...rest}
      classList={{
        ...local.classList,
        [local.class ?? ""]: !!local.class,
      }}
    >
      <Show when={href()}>
        {(target) => <use href={target()} />}
      </Show>
    </svg>
  )
}
