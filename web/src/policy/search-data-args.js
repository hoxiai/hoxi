// Literal search/exclude/test data-argument masking. Mirrors
// internal/runner/shellpolicy/search_data_args.go.

const setOf = (...items) => new Set(items);
const MASKED_DATA_ARGUMENT = "Q";

const RG_VALUE_FLAGS = setOf("-A", "-B", "-C", "-m", "-g", "-t", "-T", "-M", "-j", "-d", "-E", "-r",
  "--glob", "--iglob", "--type", "--type-not", "--type-add", "--type-clear", "--max-count",
  "--context", "--after-context", "--before-context", "--max-columns", "--threads",
  "--max-depth", "--maxdepth", "--sort", "--sortr", "--color", "--colors", "--encoding",
  "--replace", "--max-filesize", "--path-separator", "--context-separator", "--engine",
  "--pre", "--pre-glob", "--dfa-size-limit", "--regex-size-limit", "--field-match-separator");
const GREP_VALUE_FLAGS = setOf("-A", "-B", "-C", "-m", "-d", "-D", "--include", "--exclude",
  "--exclude-dir", "--exclude-from", "--max-count", "--context", "--after-context",
  "--before-context", "--color", "--colour", "--label", "--binary-files", "--devices",
  "--directories", "--group-separator");
const GIT_GREP_VALUE_FLAGS = setOf("-A", "-B", "-C", "-m", "--max-count", "--max-depth", "--threads",
  "--after-context", "--before-context", "--context", "--parent-basename");
const GIT_GREP_SWITCHES = setOf("--cached", "--untracked", "--no-index", "--no-exclude-standard",
  "--exclude-standard", "--recurse-submodules", "--text", "--textconv", "--no-textconv",
  "--ignore-case", "--word-regexp", "--invert-match", "--full-name", "--extended-regexp",
  "--basic-regexp", "--perl-regexp", "--fixed-strings", "--line-number", "--column",
  "--files-with-matches", "--name-only", "--files-without-match", "--null", "--count",
  "--all-match", "--quiet", "--heading", "--break", "--show-function", "--function-context",
  "--only-matching", "--and", "--or", "--not", "--no-color", "--color");
const CARGO_TEST_SWITCHES = setOf("--lib", "--bins", "--tests", "--benches", "--examples", "--all-targets",
  "--all-features", "--no-default-features", "--workspace", "--all", "--release", "--no-run",
  "--no-fail-fast", "--quiet", "-q", "--verbose", "-v", "--offline", "--frozen", "--locked", "--doc");
const CARGO_TEST_VALUE_FLAGS = setOf("-p", "--package", "--bin", "--test", "--bench", "--example",
  "-F", "--features", "--target", "--profile", "-j", "--jobs", "--color", "--message-format");
const HOXI_CODE_INDEX_QUERY_SUBS = setOf("search", "callers", "callees", "impact", "context");
const POSITIVE_INT_RE = /^[1-9]\d*$/;
const XARGS_SEARCH_ATTACHED_FLAG_RE = /^-(?:[nLPs][1-9]\d*|-max-(?:args|lines|procs)=[1-9]\d*)$/;
const RG_EXEC_FLAG_RE = /^--(pre|hostname-bin)/;
const CASE_INTRO_KEYWORDS = setOf("{", "!", "if", "then", "else", "elif", "do", "while", "until", "time", "coproc", "noglob");

const SEARCH_SWITCHES = setOf("--line-number", "--no-line-number", "--ignore-case", "--case-sensitive", "--smart-case",
  "--fixed-strings", "--word-regexp", "--line-regexp", "--invert-match", "--only-matching",
  "--with-filename", "--no-filename", "--hidden", "--no-ignore", "--no-heading",
  "--heading", "--count", "--count-matches", "--files-with-matches", "--files-without-match", "--multiline",
  "--multiline-dotall", "--no-messages", "--json", "--column", "--no-column", "--vimgrep",
  "--stats", "--pcre2", "--trim", "--byte-offset", "--passthru", "--text", "--search-zip");
const DIFF_SEARCH_SWITCHES = setOf("--cached", "--staged", "--stat", "--name-only", "--name-status", "--patch", "--pickaxe-all", "--pickaxe-regex");

function baseName(word) {
  const slash = word.lastIndexOf("/");
  return slash === -1 ? word : word.slice(slash + 1);
}

function appendFlagValueMask(out, seg, idx, flag, attached, appendWholeWordMask) {
  if (idx <= 0 || idx >= seg.length || !seg[idx].literal || /[<>]/.test(seg[idx - 1].value)) return;
  if (attached) {
    out.push({ start: seg[idx].start, end: seg[idx].end, text: `${flag}=${MASKED_DATA_ARGUMENT}` });
    return;
  }
  appendWholeWordMask(out, seg, idx);
}

export function gitDiffSearchArguments(seg, start, appendWholeWordMask) {
  const out = [];
  for (let i = start; i < seg.length; i++) {
    const { value, literal } = seg[i];
    if (!literal) break;
    if (DIFF_SEARCH_SWITCHES.has(value)) continue;
    if (!value.startsWith("-G") && !value.startsWith("-S")) break;
    if (value.length === 2) i++;
    appendWholeWordMask(out, seg, i);
  }
  return out;
}

export function searchDataArguments(seg, appendWholeWordMask) {
  const out = [];
  let explicit = false;
  let positional = -1;
  const grep = baseName(seg[0].value) !== "rg";
  const valueFlags = grep ? GREP_VALUE_FLAGS : RG_VALUE_FLAGS;
  const shortSwitches = grep ? "abcEFGHiIhlLnoPqRrsvVwxZ" : ".0abcFhHiIlLnNopPqsSuUvVwxz";
  for (let i = 1; i < seg.length; i++) {
    const { value, literal } = seg[i];
    if (value === "--" && literal) {
      if (positional < 0) positional = i + 1;
      break;
    }
    if (!value.startsWith("-") || value === "-") {
      if (positional < 0) positional = i;
      continue;
    }
    if (!literal || (grep && positional >= 0)) return out;
    let flag = value;
    let valPart = "";
    let attached = false;
    if (value.startsWith("--")) {
      const eq = value.indexOf("=");
      if (eq >= 0) {
        flag = value.slice(0, eq);
        valPart = value.slice(eq + 1);
        attached = true;
      }
    } else {
      let j = 1;
      while (j < value.length && shortSwitches.includes(value[j])) j++;
      if (j === value.length) continue;
      flag = "-" + value[j];
      valPart = value.slice(j + 1);
      attached = j + 1 < value.length;
    }
    if (SEARCH_SWITCHES.has(flag)) continue;
    if (grep && !attached && ["-C", "--context", "--color", "--colour"].includes(flag)) return out;
    const pattern = flag === "-e" || flag === "--regexp";
    const file = flag === "-f" || flag === "--file";
    if (positional >= 0 && (pattern || file)) return out;
    if (!pattern && !file && !valueFlags.has(flag)) return out;
    if (!attached) {
      i++;
      if (!seg[i]?.literal) return out;
      valPart = seg[i].value;
    }
    if (pattern || file) explicit = true;
    if (pattern) {
      appendWholeWordMask(out, seg, i);
    } else if (grep && (flag === "--exclude" || flag === "--exclude-dir")) {
      appendFlagValueMask(out, seg, i, flag, attached, appendWholeWordMask);
    } else if (!grep && (flag === "-g" || flag === "--glob" || flag === "--iglob") && valPart.startsWith("!")) {
      if (attached) {
        if (flag.startsWith("--")) {
          appendFlagValueMask(out, seg, i, flag, true, appendWholeWordMask);
        } else {
          out.push({ start: seg[i].start, end: seg[i].end, text: `${flag} ${MASKED_DATA_ARGUMENT}` });
        }
      } else {
        appendWholeWordMask(out, seg, i);
      }
    }
  }
  if (!explicit) appendWholeWordMask(out, seg, positional);
  return out;
}

export function gitGrepDataArguments(seg, start, appendWholeWordMask) {
  const out = [];
  let explicit = false;
  let positional = -1;
  const shortSwitches = "aIiwhvEFGPnlLzcoqpW";
  for (let i = start; i < seg.length; i++) {
    const { value, literal } = seg[i];
    if (value === "--" && literal) {
      if (positional < 0) positional = i + 1;
      break;
    }
    if (!value.startsWith("-") || value === "-") {
      if (positional < 0) positional = i;
      continue;
    }
    if (!literal || positional >= 0) return out;
    let flag = value;
    let attached = false;
    if (value.startsWith("--")) {
      const eq = value.indexOf("=");
      if (eq >= 0) {
        flag = value.slice(0, eq);
        attached = true;
      }
    } else {
      let j = 1;
      while (j < value.length && shortSwitches.includes(value[j])) j++;
      if (j === value.length) continue;
      flag = "-" + value[j];
      attached = j + 1 < value.length;
    }
    if (GIT_GREP_SWITCHES.has(flag)) continue;
    const pattern = flag === "-e" || flag === "--regexp";
    const file = flag === "-f";
    if (!pattern && !file && !GIT_GREP_VALUE_FLAGS.has(flag)) return out;
    if (!attached) {
      i++;
      if (!seg[i]?.literal) return out;
    }
    if (pattern || file) explicit = true;
    if (pattern) appendWholeWordMask(out, seg, i);
  }
  if (!explicit) appendWholeWordMask(out, seg, positional);
  return out;
}

export function cargoTestDataArguments(seg, appendWholeWordMask) {
  if (seg.length < 3 || seg[1].value !== "test") return [];
  for (let i = 2; i < seg.length; i++) {
    const w = seg[i].value;
    if (w === "--") return [];
    if (!w.startsWith("-")) {
      const out = [];
      if (seg[i].literal) appendWholeWordMask(out, seg, i);
      return out;
    }
    if (!seg[i].literal) return [];
    const eq = w.indexOf("=");
    const flag = eq >= 0 ? w.slice(0, eq) : w;
    if (CARGO_TEST_SWITCHES.has(flag)) continue;
    if (CARGO_TEST_VALUE_FLAGS.has(flag)) {
      if (eq < 0) {
        i++;
        if (i >= seg.length || !seg[i].literal) return [];
      }
      continue;
    }
    return [];
  }
  return [];
}

export function hoxiCodeIndexDataArguments(seg, flagValueReplacements, appendWholeWordMask) {
  if (seg.length < 4 || (seg[1].value !== "code-index" && seg[1].value !== "codeindex")) return [];
  const sub = seg[2].value;
  const out = flagValueReplacements(seg, 3, setOf("-q", "--q", "-query", "--query", "-symbol", "--symbol"), false);
  if (!HOXI_CODE_INDEX_QUERY_SUBS.has(sub)) return out;
  const valFlags = setOf("-dir", "--dir", "-path", "--path", "-limit", "--limit", "-depth", "--depth", "-q", "--q", "-query", "--query", "-symbol", "--symbol");
  for (let i = 3; i < seg.length; i++) {
    const w = seg[i].value;
    if (w === "--") {
      if (i + 1 < seg.length && seg[i + 1].literal) appendWholeWordMask(out, seg, i + 1);
      break;
    }
    if (w.startsWith("-")) {
      if (!w.includes("=") && i + 1 < seg.length && valFlags.has(w)) i++;
      continue;
    }
    appendWholeWordMask(out, seg, i);
    break;
  }
  return out;
}

export function xargsSearchInnerSeg(seg) {
  if (seg.length < 2 || baseName(seg[0].value) !== "xargs") return null;
  let i = 1;
  while (i < seg.length) {
    if (!seg[i].literal) return null;
    const a = seg[i].value;
    if (a === "--") {
      i++;
      break;
    }
    if (["-0", "--null", "-r", "--no-run-if-empty", "-t", "--verbose"].includes(a)) {
      i++;
      continue;
    }
    if (["-n", "-L", "-P", "-s"].includes(a)) {
      if (i + 1 >= seg.length || !seg[i + 1].literal || !POSITIVE_INT_RE.test(seg[i + 1].value)) return null;
      i += 2;
      continue;
    }
    if (XARGS_SEARCH_ATTACHED_FLAG_RE.test(a)) {
      i++;
      continue;
    }
    if (a.startsWith("-")) return null;
    break;
  }
  if (i >= seg.length || !seg[i].literal) return null;
  const base = baseName(seg[i].value);
  if (!["grep", "egrep", "fgrep", "rg"].includes(base)) return null;
  if (base === "rg") {
    for (let k = i + 1; k < seg.length; k++) {
      if (RG_EXEC_FLAG_RE.test(seg[k].value)) return null;
    }
  }
  return seg.slice(i);
}

export function maskCasePatternLiterals(s) {
  if (!s.includes("case") || !s.includes("esac") || s.includes("<<")) return s;
  const EXPECT_WORD = 1, SCAN_WORD = 2, EXPECT_IN = 3, IN_PATTERN = 4, IN_BODY = 5;
  const cStack = [];
  const sStack = [];
  const spans = [];
  let quote = "";
  let atSegStart = true;

  const top = () => (cStack.length > 0 && cStack[cStack.length - 1].sub === sStack.length ? cStack[cStack.length - 1] : null);
  const readWord = (start) => {
    let j = start;
    while (j < s.length) {
      const c = s[j];
      if (" \t\r\n;&|()".includes(c)) break;
      if ("'\"\\$`".includes(c)) return null;
      j++;
    }
    return j === start ? null : { word: s.slice(start, j), end: j };
  };

  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    const next = i + 1 < s.length ? s[i + 1] : "";
    const curF = top();
    if (curF && curF.state === IN_PATTERN && (c === "$" || c === "`")) curF.hasExp = true;
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === "$" && next === "(") {
        sStack.push({ kind: "(", depth: 1, fromDQ: true });
        quote = "";
        atSegStart = true;
        i++;
      } else if (c === "`") {
        sStack.push({ kind: "`", fromDQ: true });
        quote = "";
        atSegStart = true;
      } else if (c === '"') {
        quote = "";
      }
      continue;
    }

    const f = top();
    if (f) {
      if (f.state === EXPECT_WORD) {
        if (" \t\r\n".includes(c)) continue;
        f.state = SCAN_WORD;
      } else if (f.state === SCAN_WORD) {
        if (" \t\r\n".includes(c)) {
          f.state = EXPECT_IN;
          continue;
        }
      } else if (f.state === EXPECT_IN) {
        if (" \t\r\n".includes(c)) continue;
        const w = readWord(i);
        if (w && w.word === "in") {
          f.state = IN_PATTERN;
          f.pStart = w.end;
          f.hasExp = false;
          i = w.end - 1;
          continue;
        }
        return s;
      } else if (f.state === IN_PATTERN) {
        if (s.slice(f.pStart, i).trim() === "") {
          if (" \t\r\n".includes(c)) continue;
          if (c === "(") {
            f.pStart = i + 1;
            continue;
          }
          const w = readWord(i);
          if (w && w.word === "esac") {
            spans.push(...f.pending);
            cStack.pop();
            atSegStart = false;
            i = w.end - 1;
            continue;
          }
        }
        if (c === ")") {
          if (!f.hasExp) {
            let p0 = f.pStart, p1 = i;
            while (p0 < p1 && " \t\r\n".includes(s[p0])) p0++;
            while (p1 > p0 && " \t\r\n".includes(s[p1 - 1])) p1--;
            if (p0 < p1 && s.slice(p0, p1) !== "esac") f.pending.push([p0, p1]);
          }
          f.state = IN_BODY;
          atSegStart = true;
          continue;
        }
      }
    }

    if (c === "#" && atSegStart) {
      while (i < s.length && s[i] !== "\n") i++;
      atSegStart = true;
      continue;
    }
    if (c === " " || c === "\t" || c === "\r") continue;
    if (atSegStart && (!f || f.state === IN_BODY)) {
      const w = readWord(i);
      if (w) {
        if (w.word === "case") {
          cStack.push({ state: EXPECT_WORD, sub: sStack.length, pStart: 0, hasExp: false, pending: [] });
          atSegStart = false;
          i = w.end - 1;
          continue;
        }
        if (w.word === "esac" && f && f.state === IN_BODY) {
          spans.push(...f.pending);
          cStack.pop();
          atSegStart = false;
          i = w.end - 1;
          continue;
        }
        if (CASE_INTRO_KEYWORDS.has(w.word)) {
          i = w.end - 1;
          continue;
        }
      }
      if (c !== "\n" && c !== ";") atSegStart = false;
    }

    if (c === "'" || c === '"') {
      quote = c;
    } else if (f && f.state === IN_BODY && c === ";" && next === ";") {
      i++;
      if (i + 1 < s.length && s[i + 1] === "&") i++;
      f.state = IN_PATTERN;
      f.pStart = i + 1;
      f.hasExp = false;
      atSegStart = true;
    } else if (f && f.state === IN_BODY && c === ";" && next === "&") {
      i++;
      f.state = IN_PATTERN;
      f.pStart = i + 1;
      f.hasExp = false;
      atSegStart = true;
    } else if (c === "$" && next === "(") {
      sStack.push({ kind: "(", depth: 1, fromDQ: false });
      atSegStart = true;
      i++;
    } else if (c === "(") {
      if (sStack.length > 0 && sStack[sStack.length - 1].kind === "(") sStack[sStack.length - 1].depth++;
    } else if (c === ")") {
      if (sStack.length > 0 && sStack[sStack.length - 1].kind === "(") {
        const topS = sStack[sStack.length - 1];
        topS.depth--;
        if (topS.depth === 0) {
          sStack.pop();
          if (topS.fromDQ) quote = '"';
          atSegStart = !topS.fromDQ;
        }
      }
    } else if (c === "`") {
      if (sStack.length > 0 && sStack[sStack.length - 1].kind === "`") {
        const topS = sStack.pop();
        if (topS.fromDQ) quote = '"';
        atSegStart = !topS.fromDQ;
      } else {
        sStack.push({ kind: "`", fromDQ: false });
        atSegStart = true;
      }
    } else if ((c === "&" && next === "&") || (c === "|" && (next === "|" || next === "&"))) {
      atSegStart = true;
      i++;
    } else if (c === "|" || c === ";" || c === "\n") {
      atSegStart = true;
    } else if (c === "&" && (i === 0 || s[i - 1] !== ">") && next !== ">") {
      atSegStart = true;
    }
  }
  if (cStack.length !== 0 || sStack.length !== 0 || quote !== "" || spans.length === 0) return s;
  let out = "";
  let last = 0;
  for (const [p0, p1] of spans) {
    if (p0 < last || p1 > s.length) return s;
    out += s.slice(last, p0) + MASKED_DATA_ARGUMENT;
    last = p1;
  }
  return out + s.slice(last);
}
