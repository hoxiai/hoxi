// web/src/__tests__/format-units.test.ts
//
// Expected strings are read from the active dictionary instead of being
// written out as literals: the i18n guard treats any Chinese literal in
// source as a hardcoded UI string, and test assertions are no exception.
import { formatSessionNavTime } from "../components/layout/session-time-helpers";
import { formatCompletedDurationSeconds } from "../components/timeline/duration-label";
import { dictionaries, setLocale } from "../i18n";
import {
  formatCompactNumber,
  formatExactDateTime,
  formatExactNumber,
  formatSimpleDateTime,
  formatUsd,
} from "../i18n/format";
import {
  formatCompactTokenCount,
  formatQuotaResetTime,
  getLocalCLIStatusForProvider,
  setLocalCLIStatusItems,
} from "../store/workspace";
import { assertEqual, describe, it } from "./test-harness";

function unit(locale: "zh-CN" | "en-US", key: "unitK" | "unitM" | "unitB" | "unitT" | "unitWan" | "unitYi" | "unitWanYi"): string {
  return dictionaries[locale].common[key];
}

describe("locale-aware compact units", () => {
  it("uses the Chinese ten-thousand and hundred-million scales", () => {
    setLocale("zh-CN");
    const wan = unit("zh-CN", "unitWan");
    const yi = unit("zh-CN", "unitYi");
    const wanYi = unit("zh-CN", "unitWanYi");

    assertEqual(formatCompactNumber(9_500), "9500");
    assertEqual(formatCompactNumber(12_000), `1.2${wan}`);
    assertEqual(formatCompactNumber(95_000), `9.5${wan}`);
    assertEqual(formatCompactNumber(1_280_000), `128${wan}`);
    assertEqual(formatCompactNumber(81_600_000), `8160${wan}`);
    assertEqual(formatCompactNumber(128_136_000), `1.28${yi}`);
    assertEqual(formatCompactNumber(1_281_360_000), `12.81${yi}`);
    assertEqual(formatCompactNumber(8_160_000_000), `81.6${yi}`);
    assertEqual(formatCompactNumber(309_290_000_000), `3093${yi}`);
    assertEqual(formatCompactNumber(1_500_000_000_000), `1.5${wanYi}`);
  });

  it("keeps k/M/B/T in English", () => {
    setLocale("en-US");
    assertEqual(formatCompactNumber(9_500), `9.5${unit("en-US", "unitK")}`);
    assertEqual(formatCompactNumber(1_280_000), `1.28${unit("en-US", "unitM")}`);
    assertEqual(formatCompactNumber(1_281_360_000), `1.28${unit("en-US", "unitB")}`);
    assertEqual(formatCompactNumber(1_500_000_000_000), `1.5${unit("en-US", "unitT")}`);
  });

  it("never shows a fraction of a unit when the value is huge", () => {
    setLocale("zh-CN");
    const yi = unit("zh-CN", "unitYi");
    assertEqual(formatCompactNumber(816_000_000), `8.16${yi}`);
    assertEqual(formatCompactNumber(81_600_000_000), `816${yi}`);

    setLocale("en-US");
    const million = unit("en-US", "unitM");
    const billion = unit("en-US", "unitB");
    assertEqual(formatCompactNumber(816_000_000), `816${million}`);
    assertEqual(formatCompactNumber(81_600_000_000), `81.6${billion}`);
  });

  it("falls back to a plain integer below the smallest unit", () => {
    setLocale("zh-CN");
    assertEqual(formatCompactNumber(0), "0");
    assertEqual(formatCompactNumber(-5), "0");
    assertEqual(formatCompactNumber(1_200), "1200");

    setLocale("en-US");
    assertEqual(formatCompactNumber(1_200), `1.2${unit("en-US", "unitK")}`);
  });

  it("honours a decimal ceiling for dense UI", () => {
    setLocale("zh-CN");
    assertEqual(formatCompactNumber(128_136_000, { maxDecimals: 1 }), `1.3${unit("zh-CN", "unitYi")}`);

    setLocale("en-US");
    assertEqual(formatCompactNumber(1_281_360_000, { maxDecimals: 1 }), `1.3${unit("en-US", "unitB")}`);
  });

  it("formats exact counts and USD without locale units", () => {
    setLocale("zh-CN");
    assertEqual(formatExactNumber(1_281_360_000), "1,281,360,000");
    assertEqual(formatExactNumber(999), "999");
    assertEqual(formatExactNumber(-1234), "-1,234");
    assertEqual(formatUsd(0), "$0.00");
    assertEqual(formatUsd(0.0004), "<$0.001");
    assertEqual(formatUsd(12.345), "$12.35");
    assertEqual(formatUsd(1234.5), "$1235");
  });

  it("formats local CLI quota tokens, reset countdowns, and provider status lookup", () => {
    assertEqual(formatCompactTokenCount(850), "850");
    assertEqual(formatCompactTokenCount(14_500), "14.5K");
    assertEqual(formatCompactTokenCount(245_000), "245K");
    assertEqual(formatCompactTokenCount(3_400_000), "3.4M");

    const nowMs = 1_762_800_000_000;
    assertEqual(formatQuotaResetTime(nowMs - 1000, nowMs), "");
    assertEqual(formatQuotaResetTime(nowMs + 45 * 60_000, nowMs), "45m");
    assertEqual(formatQuotaResetTime(nowMs + (3 * 60 + 20) * 60_000, nowMs), "3h 20m");
    const farTs = nowMs + (2 * 24 + 5) * 3_600_000;
    const farDate = new Date(farTs);
    const expectedFar = `${String(farDate.getMonth() + 1).padStart(2, "0")}-${String(farDate.getDate()).padStart(2, "0")} ${String(farDate.getHours()).padStart(2, "0")}:${String(farDate.getMinutes()).padStart(2, "0")}`;
    assertEqual(formatQuotaResetTime(farTs, nowMs), expectedFar);

    setLocalCLIStatusItems([
      {
        id: "codex",
        name: "OpenAI Codex CLI",
        installed: true,
        authenticated: true,
        connected: true,
        sessionCount: 3,
        providerID: "openai",
        quota: {
          planType: "pro",
          primary: {
            windowMinutes: 300,
            usedPercent: 18,
            remainingPercent: 82,
            resetsAt: nowMs + 3_600_000,
          },
          secondary: {
            windowMinutes: 10080,
            usedPercent: 40,
            remainingPercent: 60,
            resetsAt: nowMs + 86_400_000,
          },
          weeklyTokens: 120_000,
          weeklyTurns: 15,
        },
      },
    ]);

    const codexStatus = getLocalCLIStatusForProvider("openai");
    assertEqual(codexStatus?.quota?.planType, "pro");
    assertEqual(codexStatus?.quota?.primary?.remainingPercent, 82);
    assertEqual(codexStatus?.quota?.secondary?.remainingPercent, 60);
    assertEqual(getLocalCLIStatusForProvider("gemini-antigravity"), undefined);
    setLocalCLIStatusItems([]);
  });

  it("formats simple and exact date-times consistently across same-year and cross-year inputs", () => {
    const nowMs = new Date(2026, 11, 1, 10, 35, 0).getTime();
    const sameYearMs = new Date(2026, 11, 1, 9, 5, 42).getTime();
    const crossYearMs = new Date(2025, 11, 30, 18, 10, 7).getTime();

    assertEqual(formatSimpleDateTime(sameYearMs, nowMs), "12-01 09:05");
    assertEqual(formatSimpleDateTime(Math.floor(sameYearMs / 1000), nowMs), "12-01 09:05");
    assertEqual(formatSimpleDateTime(crossYearMs, nowMs), "2025-12-30 18:10");
    assertEqual(formatSimpleDateTime(0, nowMs), "");
    assertEqual(formatSimpleDateTime(undefined, nowMs), "");
    assertEqual(formatExactDateTime(sameYearMs), "2026-12-01 09:05:42");
    assertEqual(formatExactDateTime(crossYearMs), "2025-12-30 18:10:07");
    assertEqual(formatExactDateTime(0), "");
  });

  it("shows dates in sidebar session times only when older than 1 day", () => {
    const nowMs = new Date(2026, 11, 1, 10, 35, 0).getTime();
    const todayMs = new Date(2026, 11, 1, 9, 5, 42).getTime();
    const withinDayMs = new Date(2026, 10, 30, 22, 15, 0).getTime();
    const exactOneDayMs = new Date(2026, 10, 30, 10, 35, 0).getTime();
    const overOneDayMs = new Date(2026, 10, 30, 10, 34, 59).getTime();
    const olderSameYearMs = new Date(2026, 10, 28, 18, 10, 7).getTime();
    const crossYearMs = new Date(2025, 11, 30, 18, 10, 7).getTime();

    assertEqual(formatSessionNavTime(todayMs, nowMs), "09:05");
    assertEqual(formatSessionNavTime(Math.floor(todayMs / 1000), nowMs), "09:05");
    assertEqual(formatSessionNavTime(withinDayMs, nowMs), "22:15");
    assertEqual(formatSessionNavTime(exactOneDayMs, nowMs), "10:35");
    assertEqual(formatSessionNavTime(overOneDayMs, nowMs), "11-30 10:34");
    assertEqual(formatSessionNavTime(olderSameYearMs, nowMs), "11-28 18:10");
    assertEqual(formatSessionNavTime(Math.floor(olderSameYearMs / 1000), nowMs), "11-28 18:10");
    assertEqual(formatSessionNavTime(crossYearMs, nowMs), "2025-12-30 18:10");
    assertEqual(formatSessionNavTime(0, nowMs), "");
    assertEqual(formatSessionNavTime(undefined, nowMs), "");
  });

  it("rounds completed duration summaries >= 10s to whole seconds cleanly", () => {
    assertEqual(formatCompletedDurationSeconds(0.4), "0.4s");
    assertEqual(formatCompletedDurationSeconds(9.94), "9.9s");
    assertEqual(formatCompletedDurationSeconds(9.96), "10s");
    assertEqual(formatCompletedDurationSeconds(12.4), "12s");
    assertEqual(formatCompletedDurationSeconds(14.6), "15s");
    assertEqual(formatCompletedDurationSeconds(59.4), "59s");
    assertEqual(formatCompletedDurationSeconds(59.6), "1m 0s");
    assertEqual(formatCompletedDurationSeconds(123.4), "2m 3s");
    assertEqual(formatCompletedDurationSeconds(3723), "1h 2m");
  });
});
