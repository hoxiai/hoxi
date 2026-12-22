#!/usr/bin/env python3
"""Isolated Xvfb + AT-SPI2 + xdotool + ImageMagick + Tesseract helper for Hoxi Virtual Desktop.

Reads one JSON request from stdin and emits one JSON object to stdout.
Never opens network ports or accesses host resources outside the container.
"""
import base64
import json
import math
import os
import re
import subprocess
import sys
import time

os.environ.setdefault("DISPLAY", ":99")
if os.path.exists("/tmp/hoxi-dbus-addr"):
    try:
        addr = open("/tmp/hoxi-dbus-addr", "r", encoding="utf-8").read().strip()
        if addr:
            os.environ["DBUS_SESSION_BUS_ADDRESS"] = addr
    except OSError:
        pass

try:
    import gi
    gi.require_version("Atspi", "2.0")
    from gi.repository import Atspi
    HAS_ATSPI = True
except Exception:
    HAS_ATSPI = False

INTERACTIVE_ROLES = {
    "push button", "toggle button", "check box", "radio button", "text",
    "password text", "entry", "combo box", "menu item", "check menu item",
    "radio menu item", "page tab", "link", "slider", "spin button",
    "list item", "tree item", "switch", "menu", "tool bar button",
}

CONTAINER_ROLES = {
    "frame", "window", "dialog", "panel", "filler", "scroll pane",
    "split pane", "viewport", "document frame", "document web", "section",
    "list", "table", "tree", "tree table", "page tab list", "tool bar",
    "menu bar", "scroll bar", "application", "grouping", "unknown",
}


def screen_size():
    w = int(os.environ.get("HOXI_VD_WIDTH", "1280"))
    h = int(os.environ.get("HOXI_VD_HEIGHT", "800"))
    return w, h


def atspi_extents(node):
    try:
        if "Component" not in (node.get_interfaces() or []):
            return None
        r = Atspi.Component.get_extents(node, Atspi.CoordType.SCREEN)
        if r.width > 0 and r.height > 0:
            return {"x": float(r.x), "y": float(r.y), "width": float(r.width), "height": float(r.height)}
    except Exception:
        pass
    return None


def rects_intersect(a, b):
    return (
        a["x"] < b["x"] + b["width"]
        and a["x"] + a["width"] > b["x"]
        and a["y"] < b["y"] + b["height"]
        and a["y"] + a["height"] > b["y"]
    )


def atspi_text_value(node):
    ifaces = node.get_interfaces() or []
    if "Text" in ifaces:
        try:
            cnt = Atspi.Text.get_character_count(node)
            if cnt > 0:
                txt = Atspi.Text.get_text(node, 0, min(cnt, 4096)) or ""
                if len(txt) > 1000:
                    return txt[:496] + " [...] " + txt[-497:]
                return txt
        except Exception:
            pass
    if "Value" in ifaces:
        try:
            return str(Atspi.Value.get_current_value(node))
        except Exception:
            pass
    return ""


def list_atspi_windows():
    w, h = screen_size()
    root_win = {
        "id": "root",
        "title": "Virtual Desktop",
        "bounds": {"x": 0.0, "y": 0.0, "width": float(w), "height": float(h)},
    }
    windows = [root_win]
    win_nodes = {}
    if not HAS_ATSPI:
        return windows, win_nodes
    try:
        desktop = Atspi.get_desktop(0)
        n_apps = desktop.get_child_count()
        for ai in range(n_apps):
            app = desktop.get_child_at_index(ai)
            if app is None:
                continue
            n_wins = app.get_child_count()
            for wi in range(n_wins):
                wnode = app.get_child_at_index(wi)
                if wnode is None:
                    continue
                ext = atspi_extents(wnode)
                if not ext:
                    continue
                try:
                    st = wnode.get_state_set()
                    if not (st.contains(Atspi.StateType.SHOWING) or st.contains(Atspi.StateType.VISIBLE)):
                        continue
                except Exception:
                    pass
                title = (wnode.get_name() or "").strip()[:256]
                wid = f"vd:{ai}:{wi}"
                windows.append({"id": wid, "title": title or (app.get_name() or "Window"), "bounds": ext})
                win_nodes[wid] = (ai, wi, wnode, ext)
                if len(windows) >= 64:
                    return windows, win_nodes
    except Exception:
        pass
    return windows, win_nodes


def walk_atspi_roots(roots, clip_rect, window_id):
    deadline = time.monotonic() + 1.4
    visited = 0
    max_visited = 3000
    complete = True
    interactive = []
    content = []

    def walk(node, path_str, depth):
        nonlocal visited, complete
        if depth > 30 or visited >= max_visited or time.monotonic() >= deadline:
            complete = False
            return
        visited += 1
        try:
            role = (node.get_role_name() or "").strip()
        except Exception:
            return
        low_role = role.lower()
        if low_role == "scroll bar":
            return
        secure = low_role == "password text"
        try:
            st = node.get_state_set()
            showing = st.contains(Atspi.StateType.SHOWING) and st.contains(Atspi.StateType.VISIBLE)
            focused = st.contains(Atspi.StateType.FOCUSED)
            enabled = st.contains(Atspi.StateType.ENABLED) and st.contains(Atspi.StateType.SENSITIVE)
            checked = st.contains(Atspi.StateType.CHECKED)
            selected = st.contains(Atspi.StateType.SELECTED)
            expanded = st.contains(Atspi.StateType.EXPANDED)
        except Exception:
            showing, focused, enabled, checked, selected, expanded = True, False, True, False, False, False

        bounds = atspi_extents(node)
        has_size = bounds is not None
        visible = showing and has_size and rects_intersect(bounds, clip_rect)
        has_action = False
        try:
            if "Action" in (node.get_interfaces() or []):
                has_action = Atspi.Action.get_n_actions(node) > 0
        except Exception:
            pass

        is_inter = secure or (low_role in INTERACTIVE_ROLES) or (has_action and has_size and low_role not in CONTAINER_ROLES)
        name, val = "", ""
        if not secure:
            try:
                name = (node.get_name() or "").strip()[:256]
            except Exception:
                name = ""
            val = atspi_text_value(node)
            if name and name == val:
                val = ""

        thin = is_inter and not secure and not name and not val and has_size and (bounds["width"] <= 12 or bounds["height"] <= 12)
        should_emit = secure or (is_inter and visible and not thin) or (low_role not in CONTAINER_ROLES and visible and (name or val))
        if should_emit:
            el = {
                "windowID": window_id,
                "nativeID": path_str,
                "role": role,
                "name": name,
                "value": val,
                "bounds": bounds or {"x": 0.0, "y": 0.0, "width": 0.0, "height": 0.0},
                "depth": depth,
                "secure": secure,
                "focused": focused,
                "disabled": is_inter and not enabled,
            }
            if not secure:
                if any(k in low_role for k in ("check", "toggle", "switch", "radio")):
                    el["checked"] = checked
                if selected:
                    el["selected"] = True
                if expanded:
                    el["expanded"] = True
            if is_inter:
                interactive.append(el)
            elif len(content) < 900:
                content.append(el)
            else:
                complete = False

        if secure:
            return
        if depth > 0 and has_size and not visible and low_role not in ("menu", "dialog"):
            return
        try:
            count = node.get_child_count()
        except Exception:
            count = 0
        for idx in range(count):
            if visited >= max_visited or time.monotonic() >= deadline:
                complete = False
                break
            try:
                child = node.get_child_at_index(idx)
            except Exception:
                child = None
            if child is not None:
                walk(child, f"{path_str}/{idx}", depth + 1)

    for prefix, root_node in roots:
        walk(root_node, prefix, 0)

    merged = []
    regular = []
    for el in interactive:
        if el.get("secure") or el.get("focused"):
            merged.append(el)
        else:
            regular.append(el)
    if len(merged) > 300:
        merged = merged[:300]
    if len(merged) < 300 and regular:
        remain = 300 - len(merged)
        if len(regular) <= remain:
            merged.extend(regular)
        else:
            step = len(regular) / float(remain)
            for i in range(remain):
                merged.append(regular[int(i * step)])
    if len(merged) < 300 and content:
        remain = 300 - len(merged)
        merged.extend(content[-remain:])
    for i, el in enumerate(merged):
        el["id"] = i + 1
    return merged, complete and (len(interactive) + len(content) <= 300)


def resolve_atspi_path(native_id):
    if not HAS_ATSPI or not native_id:
        return None
    parts = native_id.split("/")
    if len(parts) < 2:
        return None
    try:
        desktop = Atspi.get_desktop(0)
        node = desktop
        for seg in parts:
            node = node.get_child_at_index(int(seg))
            if node is None:
                return None
        return node
    except Exception:
        return None


def focused_is_password():
    if not HAS_ATSPI:
        return False
    deadline = time.monotonic() + 0.35
    visited = 0

    def walk(node, depth):
        nonlocal visited
        if depth > 24 or visited >= 1500 or time.monotonic() >= deadline:
            return False
        visited += 1
        try:
            st = node.get_state_set()
            if st.contains(Atspi.StateType.FOCUSED):
                return (node.get_role_name() or "").strip().lower() == "password text"
            count = node.get_child_count()
        except Exception:
            return False
        for i in range(count):
            try:
                ch = node.get_child_at_index(i)
            except Exception:
                ch = None
            if ch is not None and walk(ch, depth + 1):
                return True
        return False

    try:
        desktop = Atspi.get_desktop(0)
        for ai in range(desktop.get_child_count()):
            app = desktop.get_child_at_index(ai)
            if app is not None and walk(app, 0):
                return True
    except Exception:
        pass
    return False


def capture_jpeg(bounds, region=None):
    x = int(round(bounds["x"]))
    y = int(round(bounds["y"]))
    w = max(1, int(round(bounds["width"])))
    h = max(1, int(round(bounds["height"])))
    if region:
        x += max(0, int(round(region["x"])))
        y += max(0, int(round(region["y"])))
        w = max(1, int(round(region["width"])))
        h = max(1, int(round(region["height"])))
    if x < 0:
        w = max(1, w + x)
        x = 0
    if y < 0:
        h = max(1, h + y)
        y = 0
    cmd = ["import", "-window", "root", "-crop", f"{w}x{h}+{x}+{y}", "+repage", "jpeg:-"]
    proc = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=8)
    if proc.returncode != 0 or not proc.stdout:
        return None
    return base64.b64encode(proc.stdout).decode("ascii")


def op_inspect(req):
    wanted = req.get("windowID") or ""
    capture = bool(req.get("capture"))
    windows, win_nodes = list_atspi_windows()
    selected = windows[0]
    if wanted:
        match = [w for w in windows if w["id"] == wanted]
        if not match:
            return {"error": "no_visible_target_window"}
        selected = match[0]
    elif len(windows) > 1:
        # Default to root so all open virtual desktop windows remain visible.
        selected = windows[0]

    roots = []
    if selected["id"] == "root":
        for _, (ai, wi, node, _) in win_nodes.items():
            roots.append((f"{ai}/{wi}", node))
    elif selected["id"] in win_nodes:
        ai, wi, node, _ = win_nodes[selected["id"]]
        roots.append((f"{ai}/{wi}", node))

    elements, complete = walk_atspi_roots(roots, selected["bounds"], selected["id"])
    out = {
        "windows": windows,
        "windowID": selected["id"],
        "elements": elements,
        "elementsComplete": complete,
    }
    if capture:
        img = capture_jpeg(selected["bounds"])
        if not img:
            return {"error": "screen_capture_unavailable"}
        out["image"] = img
    return out


def op_capture_region(req):
    bounds = req.get("windowBounds") or {}
    region = req.get("region") or {}
    img = capture_jpeg(bounds, region)
    if not img:
        return {"error": "screen_capture_unavailable"}
    return {"image": img}


def atspi_raw_text(node, max_chars=16384):
    try:
        if "Text" in (node.get_interfaces() or []):
            count = Atspi.Text.get_character_count(node)
            if count > 0:
                return Atspi.Text.get_text(node, 0, min(count, max_chars)) or ""
    except Exception:
        pass
    return ""


def op_semantic(req):
    el = req.get("element") or {}
    act = req.get("action") or {}
    node = resolve_atspi_path(el.get("nativeID") or "")
    if node is None:
        return {"error": "semantic_action_unsupported"}
    role = (node.get_role_name() or "").strip()
    if role.lower() == "password text":
        return {"error": "secure_field_requires_manual_input"}
    try:
        st = node.get_state_set()
        if not (st.contains(Atspi.StateType.ENABLED) and st.contains(Atspi.StateType.SENSITIVE)):
            return {"error": "element_disabled"}
    except Exception:
        pass
    ext = atspi_extents(node)
    want_b = el.get("bounds") or {}
    if (
        not ext
        or abs(ext["x"] - want_b.get("x", 0)) > 3.0
        or abs(ext["y"] - want_b.get("y", 0)) > 3.0
        or abs(ext["width"] - want_b.get("width", 0)) > 3.0
        or abs(ext["height"] - want_b.get("height", 0)) > 3.0
    ):
        return {"error": "element_changed_requires_observation"}

    op = act.get("action")
    ifaces = node.get_interfaces() or []
    if op == "click":
        btn = act.get("button") or ""
        if (btn and btn != "left") or (act.get("clickCount") or 0) > 1 or act.get("modifiers"):
            return {"error": "semantic_action_unsupported"}
        if "Action" not in ifaces or Atspi.Action.get_n_actions(node) < 1 or not Atspi.Action.do_action(node, 0):
            return {"error": "semantic_action_unsupported"}
        return {"ok": True}
    if op == "type":
        if act.get("key"):
            return {"error": "semantic_action_unsupported"}
        if "EditableText" not in ifaces:
            return {"error": "semantic_action_unsupported"}
        orig = atspi_raw_text(node)
        if not act.get("clear") and orig:
            return {"error": "semantic_action_unsupported"}
        text = act.get("text") or ""
        if not Atspi.EditableText.set_text_contents(node, text):
            return {"error": "semantic_action_unsupported"}
        after = atspi_raw_text(node)
        if after == text:
            return {"ok": True}
        if after == orig:
            return {"error": "semantic_action_unsupported"}
        return {"error": "semantic_type_partial_mutation"}
    return {"error": "semantic_action_unsupported"}


def run_xdotool(args):
    proc = subprocess.run(["xdotool"] + args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
    if proc.returncode != 0:
        raise RuntimeError((proc.stderr or b"xdotool_failed").decode("utf-8", "replace").strip())


def op_input(req):
    bounds = req.get("windowBounds") or {"x": 0.0, "y": 0.0}
    act = req.get("action") or {}
    op = act.get("action") or ""
    abs_x = str(int(round(bounds.get("x", 0.0) + float(act.get("x", 0.0)))))
    abs_y = str(int(round(bounds.get("y", 0.0) + float(act.get("y", 0.0)))))

    if op == "focus":
        win_id = req.get("windowID") or act.get("windowID") or ""
        if win_id and win_id != "root":
            windows, win_nodes = list_atspi_windows()
            entry = win_nodes.get(win_id)
            if entry is not None:
                _, _, node, _ = entry
                title = ""
                try:
                    title = (node.get_name() or "").strip()
                except Exception:
                    pass
                if not title:
                    for w in windows:
                        if w.get("id") == win_id:
                            title = str(w.get("title") or "").strip()
                            break
                try:
                    Atspi.Component.grab_focus(node)
                except Exception:
                    pass
                if title:
                    escaped = re.sub(r"([.^$*+?{}\[\]\\|()])", r"\\\1", title)
                    proc = subprocess.run(
                        ["xdotool", "search", "--name", "--", "^" + escaped + "$"],
                        stdout=subprocess.PIPE,
                        stderr=subprocess.DEVNULL,
                        timeout=4,
                    )
                    wids = [line.strip() for line in (proc.stdout or b"").decode("utf-8", "replace").splitlines() if line.strip()]
                    if wids:
                        subprocess.run(["xdotool", "windowactivate", "--sync", wids[0]], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=4)
        return {"ok": True}
    if op == "move":
        run_xdotool(["mousemove", "--sync", abs_x, abs_y])
        return {"ok": True}
    if op == "click":
        btn = {"right": "3", "middle": "2"}.get(act.get("button") or "", "1")
        mods = req.get("x11Modifiers") or []
        run_xdotool(["mousemove", "--sync", abs_x, abs_y])
        held = []
        try:
            for m in mods:
                run_xdotool(["keydown", m])
                held.append(m)
            count = str(max(1, int(act.get("clickCount") or 1)))
            run_xdotool(["click", "--repeat", count, "--delay", "20", btn])
        finally:
            for m in reversed(held):
                subprocess.run(["xdotool", "keyup", m], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        return {"ok": True}
    if op == "drag":
        ex = str(int(round(bounds.get("x", 0.0) + float(act.get("endX", 0.0)))))
        ey = str(int(round(bounds.get("y", 0.0) + float(act.get("endY", 0.0)))))
        run_xdotool(["mousemove", "--sync", abs_x, abs_y, "mousedown", "1", "mousemove", "--sync", ex, ey, "mouseup", "1"])
        return {"ok": True}
    if op == "scroll":
        run_xdotool(["mousemove", "--sync", abs_x, abs_y])
        dy = int(act.get("deltaY") or 0)
        dx = int(act.get("deltaX") or 0)
        if dy != 0:
            ticks = str(max(1, min(15, int(abs(dy) / 60))))
            run_xdotool(["click", "--repeat", ticks, "4" if dy < 0 else "5"])
        if dx != 0:
            ticks = str(max(1, min(15, int(abs(dx) / 60))))
            run_xdotool(["click", "--repeat", ticks, "6" if dx < 0 else "7"])
        return {"ok": True}
    if op == "type":
        if act.get("pointProvided") or (act.get("elementID") or 0) > 0:
            run_xdotool(["mousemove", "--sync", abs_x, abs_y, "click", "1"])
            time.sleep(0.06)
        if focused_is_password():
            return {"error": "secure_field_requires_manual_input"}
        if act.get("clear"):
            run_xdotool(["key", "--clearmodifiers", "ctrl+a"])
            time.sleep(0.04)
            run_xdotool(["key", "--clearmodifiers", "BackSpace"])
            time.sleep(0.04)
        text = (act.get("text") or "").replace("\r\n", "\n").replace("\r", "\n")
        lines = text.split("\n")
        for idx, line in enumerate(lines):
            if idx > 0:
                run_xdotool(["key", "shift+Return"])
            if line:
                run_xdotool(["type", "--clearmodifiers", "--delay", "2", "--", line])
        trail = req.get("x11TrailingKey") or ""
        if trail:
            time.sleep(0.05)
            if focused_is_password():
                return {"error": "secure_field_requires_manual_input"}
            run_xdotool(["key", "--clearmodifiers", trail])
        return {"ok": True}
    if op == "key":
        if focused_is_password():
            return {"error": "secure_field_requires_manual_input"}
        sym = req.get("x11Key") or ""
        if not sym:
            return {"error": "unsupported_key"}
        run_xdotool(["key", "--clearmodifiers", sym])
        return {"ok": True}
    return {"error": "unsupported_computer_action"}


def op_ocr(req):
    raw = base64.b64decode(req.get("image") or "")
    if not raw:
        return {"tsv": ""}
    proc = subprocess.run(["tesseract", "stdin", "stdout", "tsv"], input=raw, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=15)
    if proc.returncode != 0:
        return {"tsv": ""}
    return {"tsv": proc.stdout.decode("utf-8", "replace")}


def op_launch_app(req):
    argv = req.get("argv")
    if not isinstance(argv, list) or not argv or not all(isinstance(x, str) and x for x in argv):
        return {"error": "invalid_command"}
    env = os.environ.copy()
    env["GTK_MODULES"] = "gail:atk-bridge"
    env["NO_AT_BRIDGE"] = "0"
    env["QT_LINUX_ACCESSIBILITY_ALWAYS_ON"] = "1"
    proc = subprocess.Popen(
        argv,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        stdin=subprocess.DEVNULL,
        env=env,
        start_new_session=True,
    )
    return {"pid": proc.pid}


def main():
    try:
        req = json.loads(sys.stdin.read() or "{}")
    except Exception as exc:
        print(json.dumps({"error": f"invalid_json: {exc}"}))
        return
    op = req.get("operation")
    try:
        if op == "inspect":
            res = op_inspect(req)
        elif op == "capture_region":
            res = op_capture_region(req)
        elif op == "semantic_input":
            res = op_semantic(req)
        elif op == "input":
            res = op_input(req)
        elif op == "ocr":
            res = op_ocr(req)
        elif op == "launch_app":
            res = op_launch_app(req)
        else:
            res = {"error": "unsupported_operation"}
    except Exception as exc:
        res = {"error": str(exc)}
    print(json.dumps(res))


if __name__ == "__main__":
    main()
