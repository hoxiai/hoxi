// web/src/services/sse.ts
import type { HoxiEvent, MessageInfo, MessagePart } from "./sse-types";

export interface StreamFrameBatch {
  infos: MessageInfo[];
  parts: MessagePart[];
  deltas: Array<{
    sessionID: string;
    messageID: string;
    partID: string;
    field: string;
    delta: string;
  }>;
}

export interface SSEHandlers {
  onEvent: (event: HoxiEvent, directory?: string) => void;
  onDeltaBatch: (batches: StreamFrameBatch["deltas"]) => void;
  onFrameBatch?: (batch: StreamFrameBatch) => void;
  onConnectionChange?: (connected: boolean) => void;
  /** Stream events may have been missed; reload anything event-driven. */
  onResync?: () => void;
  isFocusedSession?: (sessionID: string) => boolean;
}

interface PendingSessionFrame {
  infos: Map<string, MessageInfo>;
  parts: Map<string, MessagePart>;
  deltas: Map<string, StreamFrameBatch["deltas"][number]>;
  deltaChars: number;
}

const BACKGROUND_FLUSH_MS = 180;
const MAX_PENDING_SSE_DELTA_CHARS = 512 * 1024;
// The gateway sends `server.heartbeat` every 10s. EventSource never notices a
// half-dead socket on its own, so silence this long forces a fresh connection.
const HEARTBEAT_TIMEOUT_MS = 30_000;
const RECONNECT_MIN_MS = 250;
const RECONNECT_MAX_MS = 5_000;
const EVENT_SOURCE_CLOSED = 2;

export function connectEventStream(handlers: SSEHandlers, directory?: string, wsBaseURL = ""): () => void {
  // Wails' macOS scheme handler has no http.Flusher; use the existing loopback server.
  const base = wsBaseURL.replace(/^ws:/, "http:").replace(/^wss:/, "https:").replace(/\/$/, "");
  let lastSeenSeq = 0;
  const buildStreamURL = (): string => {
    const params = new URLSearchParams();
    if (directory) params.set("directory", directory);
    if (lastSeenSeq > 0) params.set("after_seq", String(lastSeenSeq));
    const qs = params.toString();
    return `${base}/api/hoxi/event${qs ? `?${qs}` : ""}`;
  };

  const foreground = new Map<string, PendingSessionFrame>();
  const background = new Map<string, PendingSessionFrame>();
  let rafID: number | null = null;
  let flushTimer: ReturnType<typeof setTimeout> | null = null;
  let bgFlushTimer: ReturnType<typeof setTimeout> | null = null;

  const cancelForeground = () => {
    if (rafID !== null && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(rafID);
    }
    if (flushTimer !== null) clearTimeout(flushTimer);
    rafID = null;
    flushTimer = null;
  };
  const cancelBackground = () => {
    if (bgFlushTimer !== null) clearTimeout(bgFlushTimer);
    bgFlushTimer = null;
  };

  const flushFrame = (scope: "foreground" | "background" | "all" | { sessionID: string }) => {
    const frames: PendingSessionFrame[] = [];
    if (typeof scope === "object") {
      const queue = foreground.has(scope.sessionID) ? foreground : background;
      const frame = queue.get(scope.sessionID);
      if (!frame) return;
      queue.delete(scope.sessionID);
      frames.push(frame);
    } else {
      if (scope !== "background") {
        for (const frame of foreground.values()) frames.push(frame);
        foreground.clear();
      }
      if (scope !== "foreground") {
        for (const frame of background.values()) frames.push(frame);
        background.clear();
      }
    }
    if (foreground.size === 0) cancelForeground();
    if (background.size === 0) cancelBackground();
    if (!frames.length) return;

    const infos: MessageInfo[] = [];
    const parts: MessagePart[] = [];
    const deltas: StreamFrameBatch["deltas"] = [];
    for (const frame of frames) {
      for (const info of frame.infos.values()) infos.push(info);
      for (const part of frame.parts.values()) parts.push(part);
      for (const delta of frame.deltas.values()) deltas.push(delta);
    }

    if (handlers.onFrameBatch) {
      handlers.onFrameBatch({ infos, parts, deltas });
    } else {
      for (const info of infos) {
        handlers.onEvent({ type: "message.updated", properties: { info } });
      }
      for (const part of parts) {
        handlers.onEvent({ type: "message.part.updated", properties: { part } });
      }
      if (deltas.length > 0) {
        handlers.onDeltaBatch(deltas);
      }
    }
  };

  const flushForeground = () => flushFrame("foreground");
  const flushBackground = () => flushFrame("background");

  // Keep one buffer per session. A focus change can promote the whole buffer,
  // never split a snapshot and its deltas between two independently timed flushes.
  const pendingFrame = (sessionID: string): PendingSessionFrame => {
    const pending = foreground.get(sessionID);
    if (pending) return pending;
    const frame = background.get(sessionID) ?? { infos: new Map(), parts: new Map(), deltas: new Map(), deltaChars: 0 };
    if (handlers.isFocusedSession?.(sessionID) ?? true) {
      if (background.delete(sessionID) && background.size === 0) cancelBackground();
      foreground.set(sessionID, frame);
      if (flushTimer === null) {
        if (typeof requestAnimationFrame === "function") rafID = requestAnimationFrame(flushForeground);
        // WebViews may suspend rAF while hidden (and Node/Workers lack rAF).
        flushTimer = setTimeout(flushForeground, 100);
      }
    } else {
      background.set(sessionID, frame);
      if (bgFlushTimer === null) bgFlushTimer = setTimeout(flushBackground, BACKGROUND_FLUSH_MS);
    }
    return frame;
  };

  const handleMessage = (msg: MessageEvent, streamDirectory?: string) => {
    if (!msg.data) return;
    try {
      const parsed = JSON.parse(msg.data);
      // `/global/event` wraps events in `{ directory, payload: { type, properties } }`
      const wrapped = parsed?.payload && typeof parsed.payload.type === "string";
      const eventDirectory = wrapped
        ? (typeof parsed.directory === "string" ? parsed.directory : undefined)
        : streamDirectory;
      const frameSeq =
        !wrapped && typeof parsed?.seq === "number" && parsed.seq > 0 ? parsed.seq : 0;
      const evt = (wrapped
        ? parsed.payload
        : parsed) as HoxiEvent;
      if (!evt || typeof evt.type !== "string") return;
      if (evt.type === "server.heartbeat") return;
      if (evt.type === "hoxi.stream.resync") {
        if (typeof evt.properties?.seq === "number" && evt.properties.seq >= 0) {
          lastSeenSeq = evt.properties.seq;
        } else if (frameSeq > 0) {
          lastSeenSeq = frameSeq;
        }
        flushFrame("all");
        handlers.onResync?.();
        return;
      }
      if (frameSeq > 0) {
        if (frameSeq <= lastSeenSeq) return;
        lastSeenSeq = frameSeq;
      } else if (
        evt.type === "hoxi.status.snapshot" &&
        lastSeenSeq === 0 &&
        typeof evt.properties?.seq === "number" &&
        evt.properties.seq > 0
      ) {
        lastSeenSeq = evt.properties.seq;
      }

      if (evt.type === "message.updated") {
        const info = evt.properties.info;
        pendingFrame(info.sessionID).infos.set(info.id, info);
        return;
      }

      if (evt.type === "message.part.updated") {
        const part = evt.properties.part;
        const frame = pendingFrame(part.sessionID);
        const key = `${part.messageID}:${part.id}`;
        frame.parts.set(key, part);
        // A full snapshot supersedes earlier deltas, including when text is reset
        // or an aborted reasoning part is discarded before an in-step retry.
        if (
          (part.type === "text" || part.type === "reasoning") &&
          (typeof part.text === "string" ||
            (part.type === "reasoning" && part.metadata?.discarded === true))
        ) {
          frame.deltas.delete(`${key}:text`);
        }
        return;
      }

      if (evt.type === "message.part.delta") {
        const { sessionID, messageID, partID, field, delta } = evt.properties;
        const frame = pendingFrame(sessionID);
        const deltaMap = frame.deltas;
        const key = `${messageID}:${partID}:${field}`;
        const existing = deltaMap.get(key);
        if (existing) {
          existing.delta += delta;
        } else {
          deltaMap.set(key, { sessionID, messageID, partID, field, delta });
        }
        frame.deltaChars += delta.length;
        if (frame.deltaChars >= MAX_PENDING_SSE_DELTA_CHARS) {
          flushFrame({ sessionID });
        }
        return;
      }

      // These notifications refresh separate lists and never read the transcript.
      if (evt.type === "hoxi.orchestration.updated" || evt.type === "hoxi.schedule.updated" ||
          evt.type === "hoxi.mcp.guard.updated" || evt.type === "hoxi.intake.updated" ||
          evt.type === "hoxi.collab.updated") {
        handlers.onEvent(evt, eventDirectory);
        return;
      }

      // A status or removal observes its own pending output. Global snapshots
      // and unscoped events still observe all pending sessions in stream order.
      const props = evt.properties;
      const sessionID = (props && "sessionID" in props && props.sessionID) ||
        (props && "info" in props && props.info?.id);
      flushFrame(sessionID ? { sessionID } : "all");
      handlers.onEvent(evt, eventDirectory);
    } catch {
      // Ignore malformed keepalive frames
    }
  };

  let source: EventSource | null = null;
  let disposed = false;
  let connected = false;
  let watchdog: ReturnType<typeof setTimeout> | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let reconnectDelay = RECONNECT_MIN_MS;

  const setConnected = (next: boolean) => {
    if (connected === next) return;
    connected = next;
    handlers.onConnectionChange?.(next);
  };

  const clearWatchdog = () => {
    if (watchdog !== null) clearTimeout(watchdog);
    watchdog = null;
  };

  const armWatchdog = () => {
    clearWatchdog();
    watchdog = setTimeout(reopen, HEARTBEAT_TIMEOUT_MS);
  };

  // Replaces a dead or abandoned connection, backing off while the gateway is down.
  function reopen() {
    source?.close();
    source = null;
    clearWatchdog();
    setConnected(false);
    if (disposed || reconnectTimer !== null) return;
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      open();
    }, reconnectDelay);
    reconnectDelay = Math.min(reconnectDelay * 2, RECONNECT_MAX_MS);
  }

  function open() {
    if (disposed) return;
    const es = new EventSource(buildStreamURL());
    source = es;
    armWatchdog();
    es.onopen = () => {
      if (source !== es) return;
      reconnectDelay = RECONNECT_MIN_MS;
      armWatchdog();
      setConnected(true);
    };
    es.onerror = () => {
      if (source !== es) return;
      // Reopen explicitly when closed or once sequenced events were seen so
      // reconnects carry the latest `?after_seq=<N>` cursor.
      if (es.readyState === EVENT_SOURCE_CLOSED || lastSeenSeq > 0) {
        reopen();
        return;
      }
      setConnected(false);
    };
    es.onmessage = (msg) => {
      if (source !== es) return;
      armWatchdog();
      handleMessage(msg, directory);
    };
  }

  open();

  return () => {
    disposed = true;
    cancelForeground();
    cancelBackground();
    if (reconnectTimer !== null) clearTimeout(reconnectTimer);
    clearWatchdog();
    foreground.clear();
    background.clear();
    source?.close();
    source = null;
  };
}
