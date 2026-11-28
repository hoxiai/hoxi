import {
  appSettings,
  playNotificationSound,
  setAppSettings,
  triggerDesktopNotification,
} from "../store/settings";
import { assertEqual, describe, it } from "./test-harness";

class FakeParam {
  setValueAtTime() {}
  exponentialRampToValueAtTime() {}
}

class FakeNode {
  disconnected = false;
  connect() {}
  disconnect() {
    this.disconnected = true;
  }
}

class FakeOscillator extends FakeNode {
  type = "";
  frequency = new FakeParam();
  onended: (() => void) | null = null;
  start() {}
  stop() {}
}

class FakeGain extends FakeNode {
  gain = new FakeParam();
}

class FakeAudioContext {
  static created: FakeAudioContext[] = [];
  state: "running" | "suspended" = "running";
  currentTime = 0;
  destination = new FakeNode();
  oscillators: FakeOscillator[] = [];
  gains: FakeGain[] = [];
  suspendCalls = 0;
  resumeCalls = 0;

  constructor() {
    FakeAudioContext.created.push(this);
  }
  createOscillator() {
    const node = new FakeOscillator();
    this.oscillators.push(node);
    return node;
  }
  createGain() {
    const node = new FakeGain();
    this.gains.push(node);
    return node;
  }
  suspend() {
    this.suspendCalls++;
    this.state = "suspended";
    return Promise.resolve();
  }
  resume() {
    this.resumeCalls++;
    this.state = "running";
    return Promise.resolve();
  }
}

describe("notification sound", () => {
  it("releases the audio output once the last chime ends and resumes for the next one", () => {
    const g = globalThis as unknown as { window?: unknown };
    const prevWindow = g.window;
    g.window = { AudioContext: FakeAudioContext };
    try {
      playNotificationSound(true);
      playNotificationSound(true);
      assertEqual(FakeAudioContext.created.length, 1, "one shared context");
      const ctx = FakeAudioContext.created[0];
      assertEqual(ctx.oscillators.length, 2, "two chimes scheduled");
      assertEqual(ctx.state, "running", "context runs while chimes play");

      ctx.oscillators[0].onended?.();
      assertEqual(ctx.suspendCalls, 0, "still playing the second chime");
      assertEqual(ctx.oscillators[0].disconnected && ctx.gains[0].disconnected, true, "finished chime is disconnected");

      ctx.oscillators[1].onended?.();
      assertEqual(ctx.suspendCalls, 1, "suspended after the last chime");
      assertEqual(ctx.state, "suspended", "output released");

      const resumesBefore = ctx.resumeCalls;
      playNotificationSound(true);
      assertEqual(ctx.resumeCalls, resumesBefore + 1, "next chime resumes the context");
      assertEqual(ctx.state, "running", "context runs again");
      ctx.oscillators[2].onended?.();
      assertEqual(ctx.suspendCalls, 2, "suspended again afterwards");
    } finally {
      if (prevWindow === undefined) {
        delete g.window;
      } else {
        g.window = prevWindow;
      }
    }
  });

  it("plays sound without banner when desktopNotifications is false and notificationSound is true", async () => {
    const g = globalThis as unknown as {
      window?: unknown;
      document?: unknown;
      fetch?: typeof fetch;
    };
    const prevWindow = g.window;
    const prevDoc = g.document;
    const prevFetch = g.fetch;
    const prevSettings = {
      desktopNotifications: appSettings.desktopNotifications,
      notificationSound: appSettings.notificationSound,
      notifyOnComplete: appSettings.notifyOnComplete,
    };
    const notifyCalls: string[] = [];
    g.window = { AudioContext: FakeAudioContext };
    g.document = { hasFocus: () => false };
    g.fetch = (async (input: RequestInfo | URL) => {
      notifyCalls.push(String(input));
      return new Response(JSON.stringify({ ok: true }));
    }) as typeof fetch;
    try {
      const ctxBefore = FakeAudioContext.created[0];
      const countOsc = () => FakeAudioContext.created.reduce((sum, c) => sum + c.oscillators.length, 0);
      const startCount = countOsc();

      // Sound only: plays chime, skips desktop banner delivery
      setAppSettings({ desktopNotifications: false, notificationSound: true, notifyOnComplete: true });
      triggerDesktopNotification("SoundOnly", "done", { sessionID: "ses_sound_only", kind: "complete" });
      await Promise.resolve();
      assertEqual(countOsc(), startCount + 1, "sound plays even when desktopNotifications is disabled");
      assertEqual(notifyCalls.length, 0, "desktop notification is not delivered when disabled");
      const lastCtx = FakeAudioContext.created[FakeAudioContext.created.length - 1] ?? ctxBefore;
      lastCtx.oscillators[lastCtx.oscillators.length - 1]?.onended?.();

      // Both off: neither sound nor banner
      setAppSettings({ desktopNotifications: false, notificationSound: false, notifyOnComplete: true });
      triggerDesktopNotification("SilentBothOff", "done", { sessionID: "ses_both_off", kind: "complete" });
      await Promise.resolve();
      assertEqual(countOsc(), startCount + 1, "no chime when both toggles are off");
      assertEqual(notifyCalls.length, 0, "no banner when both toggles are off");

      // Banner only: delivers desktop notification, skips chime
      setAppSettings({ desktopNotifications: true, notificationSound: false, notifyOnComplete: true });
      triggerDesktopNotification("BannerOnly", "done", { sessionID: "ses_banner_only", kind: "complete" });
      await Promise.resolve();
      assertEqual(countOsc(), startCount + 1, "no chime when notificationSound is disabled");
      assertEqual(notifyCalls.length, 1, "desktop notification delivered when desktopNotifications is enabled");
    } finally {
      setAppSettings(prevSettings);
      if (prevWindow === undefined) delete g.window;
      else g.window = prevWindow;
      if (prevDoc === undefined) delete g.document;
      else g.document = prevDoc;
      if (prevFetch === undefined) delete g.fetch;
      else g.fetch = prevFetch;
    }
  });
});
