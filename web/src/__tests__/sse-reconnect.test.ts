// web/src/__tests__/sse-reconnect.test.ts
import { connectEventStream } from "../services/sse";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

class FakeEventSource {
  static instances: FakeEventSource[] = [];
  readyState = 0;
  closed = false;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onmessage: ((msg: { data: string }) => void) | null = null;

  constructor(public url: string) {
    FakeEventSource.instances.push(this);
  }

  close(): void {
    this.closed = true;
    this.readyState = 2;
  }

  emit(type: string, properties: unknown = {}): void {
    this.onmessage?.({ data: JSON.stringify({ type, properties }) });
  }

  delta(sessionID: string, delta: string): void {
    this.emit("message.part.delta", { sessionID, messageID: "m", partID: "p", field: "text", delta });
  }
}

type Timer = { at: number; fn: () => void };

// Runs the stream against fake EventSource and timers; `advance` moves the clock.
function withFakes(body: (advance: (ms: number) => void) => void): void {
  const g = globalThis as Record<string, unknown>;
  const originals = { EventSource: g.EventSource, setTimeout: g.setTimeout, clearTimeout: g.clearTimeout,
    requestAnimationFrame: g.requestAnimationFrame, cancelAnimationFrame: g.cancelAnimationFrame };
  const timers = new Map<number, Timer>();
  let now = 0;
  let seq = 0;
  g.EventSource = FakeEventSource;
  g.setTimeout = (fn: () => void, ms = 0) => {
    timers.set(++seq, { at: now + ms, fn });
    return seq;
  };
  g.clearTimeout = (id: number) => {
    timers.delete(id);
  };
  g.requestAnimationFrame = (fn: () => void) => setTimeout(fn, 16);
  g.cancelAnimationFrame = g.clearTimeout;
  const advance = (ms: number) => {
    const end = now + ms;
    for (;;) {
      const due = [...timers.entries()].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!due) break;
      timers.delete(due[0]);
      now = due[1].at;
      due[1].fn();
    }
    now = end;
  };
  FakeEventSource.instances = [];
  try {
    body(advance);
  } finally {
    Object.assign(g, originals);
  }
}

describe("SSE foreground and background scheduling", () => {
  it("does not pull eight background sessions into every foreground animation frame", () => {
    withFakes((advance) => {
      const frames: string[][] = [];
      const stop = connectEventStream({
        isFocusedSession: (id) => id === "current",
        onFrameBatch: ({ deltas }) => frames.push(deltas.map((d) => `${d.sessionID}:${d.delta}`)),
        onEvent: () => {}, onDeltaBatch: () => {},
      });
      const source = FakeEventSource.instances[0];
      for (let i = 0; i < 10; i++) {
        for (let j = 0; j < 8; j++) source.delta(`bg${j}`, String(i));
        source.delta("current", "x");
        advance(16);
        assertEqual(frames[i].join(","), "current:x");
      }
      advance(19);
      assertEqual(frames.length, 10);
      source.delta("current", "y");
      advance(1);
      assertEqual(frames[10].length, 8);
      frames[10].forEach((entry, i) => assertEqual(entry, `bg${i}:0123456789`));
      advance(15);
      assertEqual(frames[11].join(","), "current:y");
      stop();
    });
  });

  it("moves a session's pending snapshots and deltas together when focus changes", () => {
    withFakes((advance) => {
      let focused = "a";
      const seen: string[] = [];
      const stop = connectEventStream({
        isFocusedSession: (id) => id === focused,
        onFrameBatch: ({ infos, parts, deltas }) => {
          for (const i of infos) seen.push(`info:${i.sessionID}`);
          for (const p of parts) if (p.type === "text") seen.push(`part:${p.text}`);
          for (const d of deltas) seen.push(`${d.sessionID}:${d.delta}`);
        },
        onEvent: (evt) => seen.push(evt.type), onDeltaBatch: () => {},
        onResync: () => seen.push("resync"),
      });
      const source = FakeEventSource.instances[0];
      source.delta("c", "wait");
      source.emit("message.updated", { info: { id: "m", sessionID: "b" } });
      source.delta("b", "superseded");
      focused = "b";
      source.emit("message.part.updated", { part: { id: "p", messageID: "m", sessionID: "b", type: "text", text: "reset" } });
      source.delta("b", "1");
      focused = "a";
      source.delta("b", "2");
      advance(16);
      assertEqual(seen.join(","), "info:b,part:reset,b:12");
      source.emit("session.deleted", { sessionID: "c" });
      assertEqual(seen.slice(-2).join(","), "c:wait,session.deleted");
      source.delta("b", "before");
      source.emit("hoxi.stream.resync");
      assertEqual(seen.slice(-2).join(","), "b:before,resync");
      source.delta("b", "drop");
      source.delta("a", "drop");
      stop();
      advance(500);
      assertEqual(seen.length, 7);
    });
  });

  it("flushes only the affected session before its status event", () => {
    withFakes((advance) => {
      const seen: string[] = [];
      const stop = connectEventStream({
        isFocusedSession: (id) => id === "current",
        onFrameBatch: ({ deltas }) => seen.push(...deltas.map((d) => `${d.sessionID}:${d.delta}`)),
        onEvent: (evt) => seen.push(evt.type),
        onDeltaBatch: () => {},
      });
      const source = FakeEventSource.instances[0];
      source.delta("current", "foreground");
      source.delta("background", "first");
      source.delta("ending", "last");
      source.emit("session.status", { sessionID: "ending", status: { type: "idle" } });
      assertEqual(seen.join(","), "ending:last,session.status");
      source.delta("background", " second");
      advance(16);
      assertEqual(seen.at(-1), "current:foreground");
      advance(164);
      assertEqual(seen.at(-1), "background:first second");
      stop();
    });
  });

  it("keeps interleaved task notifications off the transcript queues until a global snapshot", () => {
    withFakes((advance) => {
      const seen: string[] = [];
      const stop = connectEventStream({
        isFocusedSession: () => false,
        onDeltaBatch: (deltas) => seen.push(...deltas.map((d) => d.delta)),
        onEvent: (evt) => seen.push(evt.type),
      });
      const source = FakeEventSource.instances[0];
      for (let i = 0; i < 8; i++) {
        for (let j = 0; j < 8; j++) source.delta(`bg${j}`, String(i));
        source.emit("session.diff", { sessionID: "other", diff: [] });
        source.emit("hoxi.orchestration.updated", { planID: "plan", parentSessionID: "other" });
      }
      assertEqual(seen.length, 16, "only notifications should have fired");
      advance(180);
      assertEqual(seen.length, 24);
      assertTrue(seen.slice(16).every((text) => text === "01234567"));
      source.delta("a", "A");
      source.delta("b", "B");
      source.emit("session.deleted", { info: { id: "b" } });
      source.emit("hoxi.status.snapshot", { scope: "managed", busy: [] });
      assertEqual(seen.slice(24).join(","), "B,session.deleted,A,hoxi.status.snapshot");
      stop();
    });
  });
});

describe("SSE client heartbeat watchdog & resync", () => {
  it("replaces a silent connection and reports the drop", () => {
    withFakes((advance) => {
      const changes: boolean[] = [];
      const stop = connectEventStream({
        onEvent: () => {},
        onDeltaBatch: () => {},
        onConnectionChange: (c) => changes.push(c),
      });
      const first = FakeEventSource.instances[0];
      first.onopen?.();
      advance(20_000);
      first.emit("server.heartbeat");
      advance(20_000);
      assertEqual(FakeEventSource.instances.length, 1, "heartbeats keep the connection");
      advance(15_000);
      assertTrue(first.closed, "a silent connection must be closed");
      advance(300);
      assertEqual(FakeEventSource.instances.length, 2, "a fresh connection must be opened");
      FakeEventSource.instances[1].onopen?.();
      assertEqual(changes.join(","), "true,false,true");
      stop();
      assertTrue(FakeEventSource.instances[1].closed);
    });
  });

  it("retries itself once EventSource gives up, with backoff", () => {
    withFakes((advance) => {
      const stop = connectEventStream({ onEvent: () => {}, onDeltaBatch: () => {} });
      for (const expected of [2, 3, 4]) {
        const latest = FakeEventSource.instances[FakeEventSource.instances.length - 1];
        latest.readyState = 2;
        latest.onerror?.();
        advance(5_000);
        assertEqual(FakeEventSource.instances.length, expected);
      }
      stop();
      advance(60_000);
      assertEqual(FakeEventSource.instances.length, 4, "no reconnect after disposal");
    });
  });

  it("routes resync and swallows heartbeats", () => {
    withFakes(() => {
      const seen: string[] = [];
      let resyncs = 0;
      const stop = connectEventStream({
        onEvent: (evt) => seen.push(evt.type),
        onDeltaBatch: () => {},
        onResync: () => resyncs++,
      });
      const source = FakeEventSource.instances[0];
      source.emit("server.heartbeat");
      source.emit("hoxi.stream.resync");
      source.emit("session.idle");
      assertEqual(resyncs, 1);
      assertEqual(seen.join(","), "session.idle");
      stop();
    });
  });

  it("deduplicates by seq, reconnects with after_seq cursor, and resets cursor on server restart resync", () => {
    withFakes((advance) => {
      const deltas: string[] = [];
      let resyncs = 0;
      const stop = connectEventStream({
        onEvent: () => {},
        onDeltaBatch: (batch) => deltas.push(...batch.map((b) => b.delta)),
        onResync: () => resyncs++,
      });
      const first = FakeEventSource.instances[0];
      assertEqual(first.url, "/api/hoxi/event");
      first.onopen?.();

      // Bootstrap cursor from hoxi.status.snapshot seq=10
      first.onmessage?.({
        data: JSON.stringify({
          type: "hoxi.status.snapshot",
          properties: { scope: "managed", seq: 10, busy: [] },
        }),
      });
      // Emit seq=11, duplicate seq=11, and seq=12
      for (const [seq, text] of [[11, "Hello"], [11, "DUP"], [12, " world"]] as const) {
        first.onmessage?.({
          data: JSON.stringify({
            seq,
            type: "message.part.delta",
            properties: { sessionID: "s1", messageID: "m1", partID: "p1", field: "text", delta: text },
          }),
        });
      }
      advance(150);
      assertEqual(deltas.join(""), "Hello world", "duplicate seq=11 must be suppressed");

      // Mid-stream socket drop (readyState=0) reopens with ?after_seq=12
      first.onerror?.();
      advance(300);
      assertEqual(FakeEventSource.instances.length, 2);
      const second = FakeEventSource.instances[1];
      assertEqual(second.url, "/api/hoxi/event?after_seq=12");

      // Simulate server restart where server seq reset to 2 via hoxi.stream.resync
      second.onmessage?.({
        data: JSON.stringify({
          seq: 2,
          type: "hoxi.stream.resync",
          properties: { seq: 2 },
        }),
      });
      assertEqual(resyncs, 1);
      second.onmessage?.({
        data: JSON.stringify({
          seq: 3,
          type: "message.part.delta",
          properties: { sessionID: "s1", messageID: "m1", partID: "p1", field: "text", delta: "!" },
        }),
      });
      advance(150);
      assertEqual(deltas.join(""), "Hello world!");
      stop();
    });
  });
});
