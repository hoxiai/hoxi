import type { Component, JSX } from "solid-js"
import { createMemo, createSignal, createUniqueId, onMount, splitProps, Show } from "solid-js"
import { mountInlineSvgSprite, parseAndScopeSvgSprite } from "./inline-svg-sprite"
import sprite from "./file-icons/sprite.svg"
import type { IconName } from "./file-icons/types"
import { ICON_MAPS } from "./file-icons/icon-maps"

const FILE_SPRITE_ID = "hoxi-file-icon-sprite"
const [fileSpriteInlined, setFileSpriteInlined] = createSignal(false)
const [fileSpriteFallback, setFileSpriteFallback] = createSignal(false)
let fileSpriteLoading = false

function ensureFileIconSprite() {
  if (fileSpriteInlined() || fileSpriteFallback() || fileSpriteLoading) return
  if (typeof document === "undefined") return
  if (document.getElementById(FILE_SPRITE_ID)) {
    setFileSpriteInlined(true)
    return
  }
  if (typeof fetch !== "function") {
    setFileSpriteFallback(true)
    return
  }
  fileSpriteLoading = true
  void fetch(sprite)
    .then((res) => {
      if (!res.ok) throw new Error(`HTTP ${res.status}`)
      return res.text()
    })
    .then((raw) => {
      if (document.getElementById(FILE_SPRITE_ID)) {
        setFileSpriteInlined(true)
        return
      }
      const svg = parseAndScopeSvgSprite(raw, "hoxi-fi-")
      if (!svg || !mountInlineSvgSprite(FILE_SPRITE_ID, svg)) {
        throw new Error("invalid file icon sprite")
      }
      setFileSpriteInlined(true)
    })
    .catch(() => {
      fileSpriteLoading = false
      setFileSpriteFallback(true)
    })
}

export type FileIconProps = JSX.GSVGAttributes<SVGSVGElement> & {
  node: { path: string; type: "file" | "directory" }
  expanded?: boolean
  mono?: boolean
}

export const FileIcon: Component<FileIconProps> = (props) => {
  const [local, rest] = splitProps(props, ["node", "class", "classList", "expanded", "mono"])
  ensureFileIconSprite()
  onMount(ensureFileIconSprite)
  const name = createMemo(() => chooseIconName(local.node.path, local.node.type, local.expanded || false))
  const href = createMemo(() => {
    if (fileSpriteInlined()) return `#${name()}`
    if (fileSpriteFallback()) return `${sprite}#${name()}`
    return ""
  })
  const id = `file-icon-mono-${createUniqueId()}`
  return (
    <svg
      data-component="file-icon"
      {...rest}
      classList={{
        ...local.classList,
        [local.class ?? ""]: !!local.class,
      }}
    >
      <Show when={href()}>
        {(target) => (
          <Show when={local.mono} fallback={<use href={target()} />}>
            <defs>
              <mask id={id} mask-type="alpha">
                <use href={target()} />
              </mask>
            </defs>
            <rect width="100%" height="100%" fill="currentColor" mask={`url(#${id})`} />
          </Show>
        )}
      </Show>
    </svg>
  )
}

const toOpenVariant = (icon: IconName): IconName => {
  if (!icon.startsWith("Folder")) return icon
  if (icon.endsWith("_light")) return icon.replace("_light", "Open_light") as IconName
  if (!icon.endsWith("Open")) return (icon + "Open") as IconName
  return icon
}

const basenameOf = (p: string) => p.split("\\").join("/").split("/").filter(Boolean).pop() ?? ""

const folderNameVariants = (name: string) => {
  const n = name.toLowerCase()
  return [n, `.${n}`, `_${n}`, `__${n}__`]
}

const dottedSuffixesDesc = (name: string) => {
  const n = name.toLowerCase()
  const idxs: number[] = []
  for (let i = 0; i < n.length; i++) if (n[i] === ".") idxs.push(i)
  const out = new Set<string>()
  out.add(n) // allow exact whole-name "extensions" like "dockerfile"
  for (const i of idxs) if (i + 1 < n.length) out.add(n.slice(i + 1))
  return Array.from(out).sort((a, b) => b.length - a.length) // longest first
}

export function chooseIconName(path: string, type: "directory" | "file", expanded: boolean): IconName {
  const base = basenameOf(path)
  const baseLower = base.toLowerCase()

  if (type === "directory") {
    for (const cand of folderNameVariants(baseLower)) {
      const icon = ICON_MAPS.folderNames[cand]
      if (icon) return expanded ? toOpenVariant(icon) : icon
    }
    return expanded ? ICON_MAPS.defaults.folderOpen : ICON_MAPS.defaults.folder
  }

  const byName = ICON_MAPS.fileNames[baseLower]
  if (byName) return byName

  for (const ext of dottedSuffixesDesc(baseLower)) {
    const icon = ICON_MAPS.fileExtensions[ext]
    if (icon) return icon
  }

  return ICON_MAPS.defaults.file
}
