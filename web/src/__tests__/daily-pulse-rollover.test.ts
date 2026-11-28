// web/src/__tests__/daily-pulse-rollover.test.ts
import { hoxiAPI } from "../services/api";
import {
  computeDailyDevPulseStats,
  getDateKeyForDate,
  getTodayDateKey,
  msUntilNextLocalMidnight,
  refreshDailyDevPulse,
  syncDailyPulseDay,
} from "../store/daily-pulse";
import { deriveCompanionSnapshot } from "../store/companion";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

describe("daily pulse local midnight rollover", () => {
  it("computes remaining milliseconds until the next local midnight", () => {
    const sample = new Date(2026, 10, 28, 23, 59, 30, 0);
    assertEqual(msUntilNextLocalMidnight(sample), 30_000, "30s before midnight");
    const justBefore = new Date(2026, 10, 28, 23, 59, 59, 900);
    assertTrue(msUntilNextLocalMidnight(justBefore) >= 1000, "clamps to at least 1s");
  });

  it("resets stale cached daily pulse totals across local midnight and discards prior-day responses", async () => {
    const origGet = hoxiAPI.getGitDailyPulse;
    const savedActive = workspace.activeSessionID;
    const savedMessages = workspace.messagesBySession;
    const savedSessions = workspace.sessions;
    const savedIndex = workspace.sessionIndex;
    const now = new Date();
    const todayKey = getTodayDateKey();
    const yesterday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - 1, 12, 0, 0);
    const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1, 0, 0, 5);
    const tomorrowKey = getDateKeyForDate(tomorrow);
    try {
      hoxiAPI.getGitDailyPulse = async () => ({
        dateKey: todayKey,
        todayCommits: 2,
        committedAdditions: 42,
        committedDeletions: 7,
        committedFiles: 3,
        uncommittedAdditions: 10,
        uncommittedDeletions: 2,
        uncommittedFiles: 1,
        changedFiles: 4,
        dbTurnsCount: 2,
        dbSessionsCount: 1,
        dbInputTokens: 4000,
        dbOutputTokens: 1000,
        dbTotalTokens: 5000,
        dbLatestTurnTs: now.getTime() - 1000,
        dbModels: [
          {
            providerID: "openai",
            modelID: "gpt-5.4",
            turns: 2,
            totalTokens: 5000,
            inputTokens: 4000,
            outputTokens: 1000,
            reasoningTokens: 0,
            cacheReadTokens: 0,
            cacheWriteTokens: 0,
            cost: 0,
          },
        ],
      });

      setWorkspace({
        activeSessionID: "ses_rollover",
        sessions: [
          { id: "ses_rollover", title: "Rollover", time: { created: now.getTime() - 5000, updated: now.getTime() } },
        ],
        sessionIndex: {},
        messagesBySession: {
          ses_rollover: [
            {
              info: {
                id: "msg_a_today_old",
                sessionID: "ses_rollover",
                role: "assistant",
                providerID: "openai",
                modelID: "gpt-5.4",
                time: { created: now.getTime() - 2000 },
                tokens: { input: 2000, output: 500, reasoning: 0, cache: { read: 0, write: 0 } },
              },
              parts: [],
            },
            {
              info: {
                id: "msg_a_tomorrow_live",
                sessionID: "ses_rollover",
                role: "assistant",
                providerID: "openai",
                modelID: "gpt-5.4",
                time: { created: tomorrow.getTime() + 1000 },
                tokens: { input: 120, output: 30, reasoning: 0, cache: { read: 0, write: 0 } },
              },
              parts: [],
            },
          ],
        },
      });

      await refreshDailyDevPulse(true);
      const todayStats = computeDailyDevPulseStats(now);
      assertEqual(todayStats.dateKey, todayKey);
      assertEqual(todayStats.totalAdditions, 52, "today shows committed + uncommitted");
      assertEqual(todayStats.totalDeletions, 9, "today shows deletions");

      // After crossing local midnight, yesterday's cached DB & git totals must
      // not carry over; only turns created on or after tomorrow 00:00 count.
      const tomorrowStats = computeDailyDevPulseStats(tomorrow);
      assertEqual(tomorrowStats.dateKey, tomorrowKey);
      assertEqual(tomorrowStats.totalTokens, 150, "only tomorrow's live turn counts after midnight");
      assertEqual(tomorrowStats.totalAdditions, 0, "prior day's additions must reset at midnight");
      assertEqual(tomorrowStats.totalDeletions, 0, "prior day's deletions must reset at midnight");
      assertEqual(tomorrowStats.todayTurnsCount, 1, "only tomorrow's live turn counted");

      const companionSnap = deriveCompanionSnapshot(tomorrow.getTime());
      assertEqual(companionSnap.todayTokens, 150, "companion snapshot uses tomorrow's local day");

      assertEqual(syncDailyPulseDay(tomorrow), true, "syncDailyPulseDay detects rollover");
      assertEqual(syncDailyPulseDay(new Date()), true, "syncDailyPulseDay restores current day");

      // A late backend response stamped with yesterday's dateKey must be dropped.
      hoxiAPI.getGitDailyPulse = async () => ({
        dateKey: getDateKeyForDate(yesterday),
        todayCommits: 9,
        committedAdditions: 999,
        committedDeletions: 111,
        committedFiles: 5,
        uncommittedAdditions: 50,
        uncommittedDeletions: 5,
        uncommittedFiles: 2,
        dbTurnsCount: 8,
        dbInputTokens: 90_000,
        dbOutputTokens: 10_000,
        dbTotalTokens: 100_000,
        dbModels: [],
      });
      await refreshDailyDevPulse(true);
      setWorkspace({ messagesBySession: {} });
      const afterStale = computeDailyDevPulseStats(now);
      assertEqual(afterStale.totalTokens, 0, "prior-day backend response must not leak into today");
      assertEqual(afterStale.totalAdditions, 0, "prior-day git additions must be discarded");
    } finally {
      syncDailyPulseDay(new Date());
      hoxiAPI.getGitDailyPulse = origGet;
      setWorkspace({
        activeSessionID: savedActive,
        messagesBySession: savedMessages,
        sessions: savedSessions,
        sessionIndex: savedIndex,
      });
    }
  });
});
