const MODIFIER_FLAGS = { Alt: 1, Control: 2, Meta: 4, Shift: 8 };

const NAMED_KEYS = {
  Enter: { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 },
  Tab: { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 },
  Backspace: { key: "Backspace", code: "Backspace", windowsVirtualKeyCode: 8 },
  Escape: { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 },
  Delete: { key: "Delete", code: "Delete", windowsVirtualKeyCode: 46 },
  Insert: { key: "Insert", code: "Insert", windowsVirtualKeyCode: 45 },
  ArrowLeft: { key: "ArrowLeft", code: "ArrowLeft", windowsVirtualKeyCode: 37 },
  ArrowUp: { key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
  ArrowRight: { key: "ArrowRight", code: "ArrowRight", windowsVirtualKeyCode: 39 },
  ArrowDown: { key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40 },
  Home: { key: "Home", code: "Home", windowsVirtualKeyCode: 36 },
  End: { key: "End", code: "End", windowsVirtualKeyCode: 35 },
  PageUp: { key: "PageUp", code: "PageUp", windowsVirtualKeyCode: 33 },
  PageDown: { key: "PageDown", code: "PageDown", windowsVirtualKeyCode: 34 },
  Space: { key: " ", code: "Space", windowsVirtualKeyCode: 32 },
  " ": { key: " ", code: "Space", windowsVirtualKeyCode: 32 },
  F1: { key: "F1", code: "F1", windowsVirtualKeyCode: 112 },
  F2: { key: "F2", code: "F2", windowsVirtualKeyCode: 113 },
  F3: { key: "F3", code: "F3", windowsVirtualKeyCode: 114 },
  F4: { key: "F4", code: "F4", windowsVirtualKeyCode: 115 },
  F5: { key: "F5", code: "F5", windowsVirtualKeyCode: 116 },
  F6: { key: "F6", code: "F6", windowsVirtualKeyCode: 117 },
  F7: { key: "F7", code: "F7", windowsVirtualKeyCode: 118 },
  F8: { key: "F8", code: "F8", windowsVirtualKeyCode: 119 },
  F9: { key: "F9", code: "F9", windowsVirtualKeyCode: 120 },
  F10: { key: "F10", code: "F10", windowsVirtualKeyCode: 121 },
  F11: { key: "F11", code: "F11", windowsVirtualKeyCode: 122 },
  F12: { key: "F12", code: "F12", windowsVirtualKeyCode: 123 },
};

const PUNCTUATION_KEYS = {
  ")": { code: "Digit0", windowsVirtualKeyCode: 48 },
  "!": { code: "Digit1", windowsVirtualKeyCode: 49 },
  "@": { code: "Digit2", windowsVirtualKeyCode: 50 },
  "#": { code: "Digit3", windowsVirtualKeyCode: 51 },
  "$": { code: "Digit4", windowsVirtualKeyCode: 52 },
  "%": { code: "Digit5", windowsVirtualKeyCode: 53 },
  "^": { code: "Digit6", windowsVirtualKeyCode: 54 },
  "&": { code: "Digit7", windowsVirtualKeyCode: 55 },
  "*": { code: "Digit8", windowsVirtualKeyCode: 56 },
  "(": { code: "Digit9", windowsVirtualKeyCode: 57 },
  ";": { code: "Semicolon", windowsVirtualKeyCode: 186 },
  ":": { code: "Semicolon", windowsVirtualKeyCode: 186 },
  "=": { code: "Equal", windowsVirtualKeyCode: 187 },
  "+": { code: "Equal", windowsVirtualKeyCode: 187 },
  ",": { code: "Comma", windowsVirtualKeyCode: 188 },
  "<": { code: "Comma", windowsVirtualKeyCode: 188 },
  "-": { code: "Minus", windowsVirtualKeyCode: 189 },
  "_": { code: "Minus", windowsVirtualKeyCode: 189 },
  ".": { code: "Period", windowsVirtualKeyCode: 190 },
  ">": { code: "Period", windowsVirtualKeyCode: 190 },
  "/": { code: "Slash", windowsVirtualKeyCode: 191 },
  "?": { code: "Slash", windowsVirtualKeyCode: 191 },
  "`": { code: "Backquote", windowsVirtualKeyCode: 192 },
  "~": { code: "Backquote", windowsVirtualKeyCode: 192 },
  "[": { code: "BracketLeft", windowsVirtualKeyCode: 219 },
  "{": { code: "BracketLeft", windowsVirtualKeyCode: 219 },
  "\\": { code: "Backslash", windowsVirtualKeyCode: 220 },
  "|": { code: "Backslash", windowsVirtualKeyCode: 220 },
  "]": { code: "BracketRight", windowsVirtualKeyCode: 221 },
  "}": { code: "BracketRight", windowsVirtualKeyCode: 221 },
  "'": { code: "Quote", windowsVirtualKeyCode: 222 },
  '"': { code: "Quote", windowsVirtualKeyCode: 222 },
};

export function resolveKeyChord(chord) {
  if (typeof chord !== "string" || !chord) throw new Error("Unsupported key");
  const parts = chord === "+" ? ["+"] : chord.endsWith("++") ? [...chord.slice(0, -2).split("+"), "+"] : chord.split("+");
  const name = parts.pop();
  if (!name) throw new Error("Unsupported key");
  let modifiers = 0;
  for (const part of parts) {
    const flag = Object.hasOwn(MODIFIER_FLAGS, part) ? MODIFIER_FLAGS[part] : 0;
    if (!flag || (modifiers & flag)) throw new Error("Invalid key modifier");
    modifiers |= flag;
  }
  let mapped = Object.hasOwn(NAMED_KEYS, name) ? NAMED_KEYS[name] : null;
  if (!mapped) {
    if (/^[a-zA-Z]$/.test(name)) {
      const upper = name.toUpperCase();
      mapped = { key: name, code: `Key${upper}`, windowsVirtualKeyCode: upper.charCodeAt(0) };
    } else if (/^[0-9]$/.test(name)) {
      mapped = { key: name, code: `Digit${name}`, windowsVirtualKeyCode: name.charCodeAt(0) };
    } else if (Object.hasOwn(PUNCTUATION_KEYS, name)) {
      mapped = { key: name, ...PUNCTUATION_KEYS[name] };
    }
  }
  if (!mapped) throw new Error("Unsupported key");
  const lower = mapped.key.toLowerCase();
  let commands;
  if ((modifiers === 2 || modifiers === 4) && lower === "a") {
    commands = ["selectAll"];
  } else if ((modifiers === 2 || modifiers === 4) && lower === "z") {
    commands = ["undo"];
  } else if ((modifiers === (2 | 8) || modifiers === (4 | 8)) && lower === "z") {
    commands = ["redo"];
  }
  const hasNonShiftModifier = (modifiers & (1 | 2 | 4)) !== 0;
  const text = !hasNonShiftModifier && (mapped.key.length === 1 || mapped.key === "Enter")
    ? (mapped.key === "Enter" ? "\r" : mapped.key)
    : undefined;
  return {
    key: mapped.key,
    code: mapped.code,
    modifiers,
    windowsVirtualKeyCode: mapped.windowsVirtualKeyCode,
    ...(text !== undefined ? { text } : {}),
    ...(commands ? { commands } : {}),
  };
}
