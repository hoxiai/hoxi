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
  onDeltaBatch: (
    batches: Array<{
      sessionID: string;
      messageID: string;
      partID: string;
      field: string;
      delta: string;
    }>
  ) => void;
  onFrameBatch?: (batch: StreamFrameBatch) => void;
  onConnectionChange?: (connected: boolean) => void;
  /** Stream events may have been missed; reload anything event-driven. */
  onResync?: () => void;
  isFocusedSession?: (sessionID: string) => boolean;
}

const BACKGROUND_FLUSH_MS = 180;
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

  const infoMap = new Map<string, MessageInfo>();
  const partMap = new Map<string, MessagePart>();
  const deltaMap = new Map<
    string,
    { sessionID: string; messageID: string; partID: string; field: string; delta: string }
  >();
  let rafID: number | null = null;
  let flushTimer: ReturnType<typeof setTimeout> | null = null;
  let bgFlushTimer: ReturnType<typeof setTimeout> | null = null;

  const isFocused = (sessionID: string): boolean =>
    handlers.isFocusedSession ? handlers.isFocusedSession(sessionID) : true;

  const scheduleFlush = (focused = true) => {
    if (focused) {
      if (bgFlushTimer !== null) {
        clearTimeout(bgFlushTimer);
        bgFlushTimer = null;
      }
      if (rafID === null && flushTimer === null) {
        if (typeof requestAnimationFrame === "function") {
          rafID = requestAnimationFrame(flushFrame);
        }
        // WebViews may suspend rAF while hidden (and Node/Workers lack rAF); keep draining in batches.
        flushTimer = setTimeout(flushFrame, 100);
      }
      return;
    }
    if (rafID === null && flushTimer === null && bgFlushTimer === null) {
      bgFlushTimer = setTimeout(flushFrame, BACKGROUND_FLUSH_MS);
    }
  };

  const flushFrame = () => {
    if (rafID !== null && typeof cancelAnimationFrame === "function") {
      cancelAnimationFrame(rafID);
    }
    if (flushTimer !== null) clearTimeout(flushTimer);
    if (bgFlushTimer !== null) clearTimeout(bgFlushTimer);
    rafID = null;
    flushTimer = null;
    bgFlushTimer = null;
    if (infoMap.size === 0 && partMap.size === 0 && deltaMap.size === 0) return;

    const infos = Array.from(infoMap.values());
    const parts = Array.from(partMap.values());
    const deltas = Array.from(deltaMap.values());
    infoMap.clear();
    partMap.clear();
    deltaMap.clear();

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
        flushFrame();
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
        infoMap.set(`${info.sessionID}:${info.id}`, info);
        scheduleFlush(isFocused(info.sessionID));
        return;
      }

      if (evt.type === "message.part.updated") {
        const part = evt.properties.part;
        partMap.set(`${part.sessionID}:${part.messageID}:${part.id}`, part);
        // A full snapshot supersedes earlier deltas, including when text is reset
        // or an aborted reasoning part is discarded before an in-step retry.
        if (
          (part.type === "text" || part.type === "reasoning") &&
          (typeof part.text === "string" ||
            (part.type === "reasoning" && part.metadata?.discarded === true))
        ) {
          deltaMap.delete(`${part.sessionID}:${part.messageID}:${part.id}:text`);
        }
        scheduleFlush(isFocused(part.sessionID));
        return;
      }

      if (evt.type === "message.part.delta") {
        const { sessionID, messageID, partID, field, delta } = evt.properties;
        const key = `${sessionID}:${messageID}:${partID}:${field}`;
        const existing = deltaMap.get(key);
        if (existing) {
          existing.delta += delta;
        } else {
          deltaMap.set(key, { sessionID, messageID, partID, field, delta });
        }
        scheduleFlush(isFocused(sessionID));
        return;
      }

      // Preserve stream ordering before status/removal events observe the store.
      flushFrame();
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
    if (rafID !== null) {
      cancelAnimationFrame(rafID);
    }
    if (flushTimer !== null) clearTimeout(flushTimer);
    if (bgFlushTimer !== null) clearTimeout(bgFlushTimer);
    if (reconnectTimer !== null) clearTimeout(reconnectTimer);
    clearWatchdog();
    infoMap.clear();
    partMap.clear();
    deltaMap.clear();
    source?.close();
    source = null;
  };
}
