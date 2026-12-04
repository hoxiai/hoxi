// web/src/components/icons/inline-svg-sprite.ts
// Parses, validates, and namespaces internal non-<symbol> IDs in an SVG sprite
// before inlining it into document.body so WKWebView does not create external
// CachedSVGDocument instances and sprite gradients/clipPaths cannot collide
// with other inline SVGs (charts, Mermaid diagrams, or sibling symbols).

export function parseAndScopeSvgSprite(raw: string, idPrefix: string): SVGElement | null {
  if (typeof DOMParser !== "function") return null
  const doc = new DOMParser().parseFromString(raw, "image/svg+xml")
  if (doc.querySelector("parsererror")) return null
  const root = doc.documentElement
  if (!root || root.localName !== "svg") return null
  const symbols = root.querySelectorAll("symbol")
  if (symbols.length === 0) return null

  const rewriteScope = (container: Element, scopePrefix: string) => {
    const renameMap = new Map<string, string>()
    for (const el of container.querySelectorAll("[id]")) {
      if (el.localName === "symbol") continue
      const oldId = el.getAttribute("id")
      if (!oldId) continue
      const nextId = `${scopePrefix}${oldId}`
      renameMap.set(oldId, nextId)
      el.setAttribute("id", nextId)
    }
    if (renameMap.size > 0) {
      const rewriteUrlRefs = (val: string) =>
        val.replace(/url\(#([^)]+)\)/g, (m, id: string) => {
          const mapped = renameMap.get(id)
          return mapped ? `url(#${mapped})` : m
        })
      for (const el of container.querySelectorAll("*")) {
        for (const attr of Array.from(el.attributes)) {
          if ((attr.name === "href" || attr.name === "xlink:href") && attr.value.startsWith("#")) {
            const mapped = renameMap.get(attr.value.slice(1))
            if (mapped) {
              if (attr.namespaceURI) el.setAttributeNS(attr.namespaceURI, attr.name, `#${mapped}`)
              else el.setAttribute(attr.name, `#${mapped}`)
            }
          } else if (attr.value.includes("url(#")) {
            const updated = rewriteUrlRefs(attr.value)
            if (updated !== attr.value) el.setAttribute(attr.name, updated)
          }
        }
      }
    }
    // Namespace any inline <style> class selectors (e.g. Illustrator `.st0`) so
    // they cannot leak globally into document SVGs after inlining.
    const classMap = new Map<string, string>()
    for (const styleEl of container.querySelectorAll("style")) {
      const css = styleEl.textContent || ""
      const rewritten = css.replace(/\.([a-zA-Z_-][a-zA-Z0-9_-]*)/g, (_m, cls: string) => {
        let mapped = classMap.get(cls)
        if (!mapped) {
          mapped = `${scopePrefix}${cls}`
          classMap.set(cls, mapped)
        }
        return `.${mapped}`
      })
      if (rewritten !== css) styleEl.textContent = rewritten
    }
    if (classMap.size > 0) {
      for (const el of container.querySelectorAll("[class]")) {
        const rawCls = el.getAttribute("class")
        if (!rawCls) continue
        const nextCls = rawCls
          .split(/\s+/)
          .map((token) => classMap.get(token) ?? token)
          .join(" ")
        if (nextCls !== rawCls) el.setAttribute("class", nextCls)
      }
    }
  }

  let idx = 0
  for (const sym of symbols) {
    const symScope = (sym.getAttribute("id") || String(idx++)).replace(/[^a-zA-Z0-9_-]/g, "_")
    rewriteScope(sym, `${idPrefix}${symScope}-`)
  }
  return root as unknown as SVGElement
}

export function mountInlineSvgSprite(containerId: string, svg: SVGElement): boolean {
  if (typeof document === "undefined" || !document.body) return false
  if (document.getElementById(containerId)) return true
  const wrapper = document.createElement("div")
  wrapper.id = containerId
  wrapper.setAttribute("aria-hidden", "true")
  wrapper.style.position = "absolute"
  wrapper.style.width = "0"
  wrapper.style.height = "0"
  wrapper.style.overflow = "hidden"
  wrapper.style.pointerEvents = "none"
  wrapper.appendChild(document.importNode(svg, true))
  document.body.insertBefore(wrapper, document.body.firstChild)
  return true
}
