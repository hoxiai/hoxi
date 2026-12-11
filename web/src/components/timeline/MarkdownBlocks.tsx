import { createMemo, For, Index, Match, Show, Switch } from "solid-js";
import { ChevronRight } from "lucide-solid";
import {
  type AlertKind,
  type BlockToken,
  computeHeadingSlugList,
  parseMarkdownBlocks,
  parseNestedBlockquote,
} from "./markdown-parser";
import { t } from "../../i18n";
import { Icon } from "../icons";
import {
  isAnyPortalMode,
  isChartCodeBlockLang,
  isMermaidCodeBlockLang,
  isRichCardsCodeBlockLang,
  isRichMetricsCodeBlockLang,
  isSubtaskPlanCodeBlockLang,
  isSvgCodeBlockLang,
} from "../../store/workspace";
import ChartBlockCard from "./ChartBlockCard";
import CodeBlockCard from "./CodeBlockCard";
import InlineSubtaskPlanCard from "./InlineSubtaskPlanCard";
import MarkdownInline from "./MarkdownInline";
import MarkdownTableCard from "./MarkdownTableCard";
import MediaGalleryView from "./MediaGalleryView";
import MermaidBlockCard from "./MermaidBlockCard";
import RichBlockCard from "./RichBlockCard";
import SvgBlockCard from "./SvgBlockCard";
import {
  extractMarkdownParagraphGallery,
  extractSingleMarkdownImage,
} from "./rich-view-spec";
import {
  createRevealBirths,
  revealBlock,
  StreamCursor,
  useMarkdownPortalMode,
  useMarkdownStreaming,
} from "./stream-reveal";

function alertStyle(alert?: AlertKind): { border: string; badgeBg: string; label: string } {
  switch (alert) {
    case "warning":
    case "caution":
      return {
        border: "border-[var(--warn-border)] bg-[var(--warn-surface)]/40",
        badgeBg: "bg-[var(--warn-surface)] text-[var(--warn-text)]",
        label: alert.toUpperCase(),
      };
    case "tip":
      return {
        border: "border-[var(--ok-border)] bg-[var(--ok-surface)]/35",
        badgeBg: "bg-[var(--ok-surface)] text-[var(--ok-text)]",
        label: "TIP",
      };
    default:
      return {
        border: "border-[var(--accent-border)] bg-[var(--bg-inset)]",
        badgeBg: "bg-[var(--accent-surface)] text-[var(--accent-primary)]",
        label: (alert || "NOTE").toUpperCase(),
      };
  }
}

export default function MarkdownBlocks(props: {
  blocks: BlockToken[];
  density?: "chat" | "compact" | "document";
  depth?: number;
  readOnly?: boolean;
  blockScopeKey?: string;
  isTail?: boolean;
}) {
  const depth = () => props.depth ?? 0;
  const scopedBlockKey = (idx: number) =>
    props.blockScopeKey ? `${props.blockScopeKey}:b${idx}` : `b${idx}`;
  const compact = () => props.density === "compact";
  const isDoc = () => props.density === "document";
  const markdownPortal = useMarkdownPortalMode();
  const isPortal = () => isAnyPortalMode() || markdownPortal();
  const streaming = useMarkdownStreaming();
  const isTailScope = () => props.isTail !== false;
  const isLiveTailBlock = (idx: number) =>
    streaming() && isTailScope() && idx === props.blocks.length - 1;
  const blockBirth = createRevealBirths();
  const headingSlugs = createMemo(
    () => computeHeadingSlugList(props.blocks),
    [],
    {
      equals: (a, b) => a.length === b.length && a.every((v, i) => v === b[i]),
    }
  );

  return (
    <>
    <Show when={streaming() && depth() === 0 && isTailScope() && props.blocks.length === 0}>
      <p class="leading-[1.7]">
        <StreamCursor />
      </p>
    </Show>
    <Index each={props.blocks}>
      {(block, blockIdx) => (
        <Switch>
          <Match when={block().type === "frontmatter"}>
            <div
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              class="my-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 px-3.5 py-2.5 text-[0.9em]"
            >
              <dl class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1.5 items-baseline">
                <For each={(block() as Extract<BlockToken, { type: "frontmatter" }>).entries}>
                  {(entry) => (
                    <>
                      <dt class="font-mono text-[11px] font-medium text-[var(--text-muted)] select-none">
                        {entry.key}
                      </dt>
                      <dd class="min-w-0 text-[var(--text-secondary)] break-words">
                        <MarkdownInline text={entry.value || "—"} />
                      </dd>
                    </>
                  )}
                </For>
              </dl>
            </div>
          </Match>
          <Match
            when={
              block().type === "code" &&
              !isPortal() &&
              !props.readOnly &&
              !isDoc() &&
              isSubtaskPlanCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang)
            }
          >
            <InlineSubtaskPlanCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
              blockScopeKey={scopedBlockKey(blockIdx)}
            />
          </Match>
          <Match
            when={
              block().type === "code" &&
              isMermaidCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang)
            }
          >
            <MermaidBlockCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
            />
          </Match>
          <Match
            when={
              block().type === "code" &&
              isChartCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang)
            }
          >
            <ChartBlockCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
            />
          </Match>
          <Match
            when={
              block().type === "code" &&
              (isRichCardsCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang) ||
                isRichMetricsCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang))
            }
          >
            <RichBlockCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              lang={(block() as Extract<BlockToken, { type: "code" }>).lang}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
            />
          </Match>
          <Match
            when={
              block().type === "code" &&
              isSvgCodeBlockLang((block() as Extract<BlockToken, { type: "code" }>).lang)
            }
          >
            <SvgBlockCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
            />
          </Match>
          <Match when={block().type === "code"}>
            <CodeBlockCard
              ref={(el) => revealBlock(el, blockBirth(blockIdx))}
              lang={(block() as Extract<BlockToken, { type: "code" }>).lang}
              code={(block() as Extract<BlockToken, { type: "code" }>).code}
              isLiveTail={isLiveTailBlock(blockIdx)}
            />
          </Match>
          <Match
            when={
              block().type === "heading" &&
              (block() as Extract<BlockToken, { type: "heading" }>).level === 1
            }
          >
            <h1
              id={headingSlugs()[blockIdx] ? `hoxi-md-${headingSlugs()[blockIdx]}` : undefined}
              data-heading-slug={headingSlugs()[blockIdx]}
              ref={(el) =>
                revealBlock(el, blockBirth(blockIdx), { startOpacity: 0.45, translateY: 2 })
              }
              class={`first:mt-0 font-semibold tracking-tight text-[var(--text-primary)] scroll-mt-12 ${
                isDoc()
                  ? "mt-4 -mb-1 text-[1.32em] border-b border-[var(--border-subtle)] pb-2 mb-0.5"
                  : "mt-2.5 -mb-0.5 text-[1.16em]"
              }`}
            >
              <MarkdownInline
                text={(block() as Extract<BlockToken, { type: "heading" }>).text || "\u00A0"}
              />
              <Show when={isLiveTailBlock(blockIdx)}>
                <StreamCursor />
              </Show>
            </h1>
          </Match>
          <Match
            when={
              block().type === "heading" &&
              (block() as Extract<BlockToken, { type: "heading" }>).level === 2
            }
          >
            <h2
              id={headingSlugs()[blockIdx] ? `hoxi-md-${headingSlugs()[blockIdx]}` : undefined}
              data-heading-slug={headingSlugs()[blockIdx]}
              ref={(el) =>
                revealBlock(el, blockBirth(blockIdx), { startOpacity: 0.45, translateY: 2 })
              }
              class={`first:mt-0 font-semibold tracking-tight text-[var(--text-primary)] scroll-mt-12 ${
                isDoc()
                  ? "mt-3.5 -mb-1 text-[1.16em] border-b border-[var(--border-subtle)]/70 pb-1.5 mb-0.5"
                  : "mt-2 -mb-0.5 text-[1.08em]"
              }`}
            >
              <MarkdownInline
                text={(block() as Extract<BlockToken, { type: "heading" }>).text || "\u00A0"}
              />
              <Show when={isLiveTailBlock(blockIdx)}>
                <StreamCursor />
              </Show>
            </h2>
          </Match>
          <Match
            when={
              block().type === "heading" &&
              (block() as Extract<BlockToken, { type: "heading" }>).level === 3
            }
          >
            <h3
              id={headingSlugs()[blockIdx] ? `hoxi-md-${headingSlugs()[blockIdx]}` : undefined}
              data-heading-slug={headingSlugs()[blockIdx]}
              ref={(el) =>
                revealBlock(el, blockBirth(blockIdx), { startOpacity: 0.45, translateY: 2 })
              }
              class={`first:mt-0 font-semibold text-[var(--text-primary)] scroll-mt-12 ${
                isDoc() ? "mt-2.5 -mb-1 text-[1.05em]" : "mt-1.5 -mb-0.5 text-[1.02em]"
              }`}
            >
              <MarkdownInline
                text={(block() as Extract<BlockToken, { type: "heading" }>).text || "\u00A0"}
              />
              <Show when={isLiveTailBlock(blockIdx)}>
                <StreamCursor />
              </Show>
            </h3>
          </Match>
          <Match when={block().type === "heading"}>
            <h4
              id={headingSlugs()[blockIdx] ? `hoxi-md-${headingSlugs()[blockIdx]}` : undefined}
              data-heading-slug={headingSlugs()[blockIdx]}
              ref={(el) =>
                revealBlock(el, blockBirth(blockIdx), { startOpacity: 0.45, translateY: 2 })
              }
              class={`first:mt-0 font-semibold text-[var(--text-secondary)] scroll-mt-12 ${
                isDoc() ? "mt-2 -mb-1 text-[0.98em]" : "mt-1 -mb-0.5 text-[0.96em]"
              }`}
            >
              <MarkdownInline
                text={(block() as Extract<BlockToken, { type: "heading" }>).text || "\u00A0"}
              />
              <Show when={isLiveTailBlock(blockIdx)}>
                <StreamCursor />
              </Show>
            </h4>
          </Match>
          <Match when={block().type === "list"}>
            {(_) => {
              const listBlock = () => block() as Extract<BlockToken, { type: "list" }>;
              const itemBirth = createRevealBirths();
              return (
                <div class={`my-0.5 text-[var(--text-primary)] ${ isDoc() ? "space-y-2" : "space-y-1.5"}`}>
                  <Index each={listBlock().items}>
                    {(item, itemIdx) => {
                      const taskMatch = () => item().text.match(/^\[([ xX])\]\s+([\s\S]*)$/);
                      const padLeft = () => `${item().indent * 1.25}rem`;
                      return (
                        <Show
                          when={taskMatch()}
                          fallback={
                            <div
                              ref={(el) =>
                                revealBlock(el, itemBirth(itemIdx), {
                                  startOpacity: 0.35,
                                  translateY: 2,
                                })
                              }
                              class="flex items-start gap-2 leading-[1.68]"
                              style={{ "padding-left": padLeft() }}
                            >
                              <span
                                class="shrink-0 select-none font-mono text-[0.9em] text-[var(--text-muted)] min-w-[1.25rem] text-right"
                              >
                                {item().kind === "ordered"
                                  ? `${item().orderNumber ?? 1}.`
                                  : item().indent > 0
                                    ? "◦"
                                    : "•"}
                              </span>
                              <div class="min-w-0 flex-1 whitespace-pre-wrap break-words">
                                <MarkdownInline
                                  text={item().text || "\u00A0"}
                                />
                                <Show when={isLiveTailBlock(blockIdx) && itemIdx === listBlock().items.length - 1}>
                                  <StreamCursor />
                                </Show>
                              </div>
                            </div>
                          }
                        >
                          {(tm) => {
                            const checked = () => tm()[1].toLowerCase() === "x";
                            return (
                              <div
                                ref={(el) =>
                                  revealBlock(el, itemBirth(itemIdx), {
                                    startOpacity: 0.35,
                                    translateY: 2,
                                  })
                                }
                                class="flex items-start gap-2 leading-[1.68]"
                                style={{ "padding-left": padLeft() }}
                              >
                                <span
                                  class={`mt-1 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded border ${
                                    checked()
                                      ? "border-[var(--ok-border)] bg-[var(--ok-surface)] text-[var(--ok-text)]"
                                      : "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-transparent"
                                  }`}
                                >
                                  <Show when={checked()}>
                                    <Icon name="check-small" size="small" />
                                  </Show>
                                </span>
                                <div
                                  class={`min-w-0 flex-1 whitespace-pre-wrap break-words ${
                                    checked() ? "text-[var(--text-secondary)]" : ""
                                  }`}
                                >
                                  <MarkdownInline text={tm()[2]} />
                                  <Show when={isLiveTailBlock(blockIdx) && itemIdx === listBlock().items.length - 1}>
                                    <StreamCursor />
                                  </Show>
                                </div>
                              </div>
                            );
                          }}
                        </Show>
                      );
                    }}
                  </Index>
                </div>
              );
            }}
          </Match>
          <Match when={block().type === "blockquote"}>
            {(_) => {
              const bq = () => block() as Extract<BlockToken, { type: "blockquote" }>;
              const st = () => alertStyle(bq().alert);
              const nested = createMemo(() => {
                if (depth() >= 2) return null;
                return parseNestedBlockquote(bq().text);
              });
              return (
                <blockquote
                  ref={(el) => revealBlock(el, blockBirth(blockIdx))}
                  class={`my-0.5 border-l-2 px-3.5 py-2.5 text-[0.95em] leading-[1.68] text-[var(--text-secondary)] rounded-r-lg ${
                    nested() ? "" : "whitespace-pre-wrap break-words"
                  } ${st().border}`}
                >
                  <Show when={bq().alert}>
                    <div class="mb-1 flex items-center gap-1.5">
                      <span
                        class={`inline-flex items-center rounded px-1.5 py-0.5 font-mono text-[11px] font-semibold tracking-wider ${st().badgeBg}`}
                      >
                        {st().label}
                      </span>
                    </div>
                  </Show>
                  <Show
                    when={nested()}
                    fallback={
                      <>
                        <MarkdownInline text={bq().text} />
                        <Show when={isLiveTailBlock(blockIdx)}>
                          <StreamCursor />
                        </Show>
                      </>
                    }
                  >
                    {(inner) => (
                      <div class={`flex flex-col ${compact() ? "gap-y-2" : "gap-y-3"}`}>
                        <MarkdownBlocks
                          blocks={inner()}
                          density="compact"
                          depth={depth() + 1}
                          readOnly={props.readOnly}
                          blockScopeKey={scopedBlockKey(blockIdx)}
                          isTail={isLiveTailBlock(blockIdx)}
                        />
                      </div>
                    )}
                  </Show>
                </blockquote>
              );
            }}
          </Match>
          <Match when={block().type === "details"}>
            {(_) => {
              const det = () => block() as Extract<BlockToken, { type: "details" }>;
              const nestedBlocks = createMemo(() =>
                depth() < 2 && det().body ? parseMarkdownBlocks(det().body) : null
              );
              return (
                <details
                  open={Boolean(det().open)}
                  ref={(el) => revealBlock(el, blockBirth(blockIdx))}
                  class="group/details my-1 overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)]/55"
                >
                  <summary class="flex items-center gap-1.5 px-3 py-2 text-[0.94em] font-medium text-[var(--text-primary)] cursor-pointer select-none list-none hover:bg-[var(--bg-hover)]/50 transition-colors [&::-webkit-details-marker]:hidden">
                    <ChevronRight
                      size={13}
                      class="shrink-0 text-[var(--text-muted)] transition-transform duration-150 group-open/details:rotate-90"
                    />
                    <span class="min-w-0 flex-1">
                      <MarkdownInline text={det().summary || t("timeline.detailsDefaultSummary")} />
                    </span>
                  </summary>
                  <Show when={det().body}>
                    <div class="border-t border-[var(--border-subtle)]/75 px-3.5 py-2.5">
                      <Show
                        when={nestedBlocks()}
                        fallback={
                          <div class="whitespace-pre-wrap break-words text-[0.94em] leading-[1.68] text-[var(--text-secondary)]">
                            <MarkdownInline text={det().body} />
                          </div>
                        }
                      >
                        {(inner) => (
                          <div class={`flex flex-col ${compact() ? "gap-y-2" : "gap-y-2.5"}`}>
                            <MarkdownBlocks
                              blocks={inner()}
                              density="compact"
                              depth={depth() + 1}
                              readOnly={props.readOnly}
                              blockScopeKey={scopedBlockKey(blockIdx)}
                              isTail={isLiveTailBlock(blockIdx)}
                            />
                          </div>
                        )}
                      </Show>
                    </div>
                  </Show>
                </details>
              );
            }}
          </Match>
          <Match when={block().type === "table"}>
            {(_) => {
              const tb = () => block() as Extract<BlockToken, { type: "table" }>;
              const tableAt = () => blockBirth(blockIdx);
              return (
                <MarkdownTableCard
                  ref={(el) => revealBlock(el, tableAt())}
                  headers={tb().headers}
                  aligns={tb().aligns}
                  rows={tb().rows}
                  tableBirth={tableAt()}
                  isLiveTail={isLiveTailBlock(blockIdx)}
                />
              );
            }}
          </Match>
          <Match when={block().type === "hr"}>
            <Show when={isDoc() || props.blocks[blockIdx + 1]?.type !== "heading"}>
              <hr
                ref={(el) => revealBlock(el, blockBirth(blockIdx))}
                class={
                  isDoc()
                    ? "my-2 border-[var(--border-subtle)]"
                    : "my-1 border-[var(--border-subtle)]/45"
                }
              />
            </Show>
          </Match>
          <Match when={block().type === "paragraph"}>
            {(_) => {
              const paraText = () => (block() as Extract<BlockToken, { type: "paragraph" }>).text;
              const galleryResolution = createMemo(() => {
                const inlineGallery = extractMarkdownParagraphGallery(paraText());
                if (inlineGallery) return { kind: "gallery" as const, images: inlineGallery };
                const selfImg = extractSingleMarkdownImage(paraText());
                if (!selfImg) return { kind: "paragraph" as const };
                const prev = props.blocks[blockIdx - 1];
                if (prev?.type === "paragraph" && extractSingleMarkdownImage(prev.text)) {
                  return { kind: "absorbed" as const };
                }
                const run = [selfImg];
                for (let j = blockIdx + 1; j < props.blocks.length; j++) {
                  const next = props.blocks[j];
                  if (next?.type !== "paragraph") break;
                  const nextImg = extractSingleMarkdownImage(next.text);
                  if (!nextImg) break;
                  run.push(nextImg);
                }
                return run.length >= 2
                  ? { kind: "gallery" as const, images: run }
                  : { kind: "paragraph" as const };
              });
              return (
                <Switch>
                  <Match when={galleryResolution().kind === "absorbed"}>{null}</Match>
                  <Match when={galleryResolution().kind === "gallery"}>
                    <MediaGalleryView
                      ref={(el) => revealBlock(el, blockBirth(blockIdx))}
                      images={
                        (
                          galleryResolution() as Extract<
                            ReturnType<typeof galleryResolution>,
                            { kind: "gallery" }
                          >
                        ).images
                      }
                    />
                  </Match>
                  <Match when={galleryResolution().kind === "paragraph"}>
                    <p
                      ref={(el) =>
                        revealBlock(el, blockBirth(blockIdx), { startOpacity: 0.5, translateY: 2 })
                      }
                      class="whitespace-pre-wrap break-words leading-[1.7]"
                    >
                      <MarkdownInline text={paraText()} />
                      <Show when={isLiveTailBlock(blockIdx)}>
                        <StreamCursor />
                      </Show>
                    </p>
                  </Match>
                </Switch>
              );
            }}
          </Match>
        </Switch>
      )}
    </Index>
    </>
  );
}
