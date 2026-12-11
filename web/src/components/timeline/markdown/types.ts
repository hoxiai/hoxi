// Re-export pure markdown AST types from store/ (single source of truth).
export type {
  AlertKind,
  BlockToken,
  FrontmatterEntry,
  InlineSpan,
  ListItemEntry,
  MarkdownHeadingItem,
  TableAlign,
} from "../../../store/markdown-types";
