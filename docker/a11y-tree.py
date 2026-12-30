#!/usr/bin/python3 -I
"""Emit a bounded snapshot of the sandbox's live AT-SPI2 desktop."""

import argparse
import json
import multiprocessing
import os
import subprocess
import time

MAX_VISITED = 2500
MAX_DEPTH = 12
ROLES = {
    "push button", "toggle button", "menu item", "check box", "radio button",
    "text", "entry", "password text", "combo box", "link", "page tab",
    "list item", "tree item", "table cell", "spin button", "slider", "heading",
    "document web", "terminal", "icon",
}
# GTK menu headings and Chromium's menu buttons are also clickable.
ALIASES = {"menu": "menu item", "check menu item": "menu item",
           "radio menu item": "menu item", "push button menu": "push button"}


def x11(*commands):
    result = subprocess.run(["xdotool", *commands], capture_output=True, timeout=0.05)
    return result.stdout.decode(errors="replace").splitlines()


def inspect(args, deadline):
    if not os.environ.get("DBUS_SESSION_BUS_ADDRESS"):
        with open(os.path.join(os.environ["XDG_RUNTIME_DIR"], "dbus.addr")) as f:
            os.environ["DBUS_SESSION_BUS_ADDRESS"] = f.readline(4096).strip()

    import gi
    gi.require_version("Atspi", "2.0")
    from gi.repository import Atspi, GLib

    width, height = map(int, x11("getdisplaygeometry")[0].split())
    if not (args.window_pid or args.window_title):
        focus = x11("getactivewindow", "getwindowpid", "%1", "getwindowname", "%1")
        # In a command chain getactivewindow pushes the ID onto xdotool's
        # stack. Only the PID and name are printed.
        if focus and focus[0].isdigit():
            args.window_pid = int(focus[0])
            args.window_title = " ".join(focus[1:])

    Atspi.set_timeout(30, 30)
    if Atspi.init() != 0:
        return {"available": False, "reason": "AT-SPI2 initialization failed"}
    root = Atspi.get_desktop(0)
    state = Atspi.StateType
    elements = []
    tree = {"available": True, "elements": elements, "truncated": False}
    visited = 0

    def children(node):
        nonlocal visited
        try:
            for i in range(node.get_child_count()):
                if visited >= MAX_VISITED or time.monotonic() >= deadline:
                    tree["truncated"] = True
                    return
                visited += 1
                child = node.get_child_at_index(i)
                if child is not None:
                    yield child
        except GLib.Error:
            # Applications and individual widgets may disappear mid-snapshot.
            tree["truncated"] = True

    def bounds(node):
        rect = node.get_extents(Atspi.CoordType.SCREEN)
        if rect is None:
            return
        x, y, w, h = rect.x, rect.y, rect.width, rect.height
        if w >= 4 and h >= 4 and x < width and y < height and x + w > 0 and y + h > 0:
            return [x, y, w, h]

    def value(node, role):
        if role in ("text", "entry", "terminal", "combo box", "spin button"):
            if node.get_text_iface():
                return (Atspi.Text.get_text(node, 0, 120) or "")[:120]
        if role in ("slider", "spin button") and node.get_value_iface():
            return str(node.get_current_value())[:120]
        return ""

    def sensitive(node, role):
        if role == "password text":
            return True
        # AT-SPI's SENSITIVE state means enabled. Only use privacy attributes.
        attrs = node.get_attributes() or {}
        return (any(attrs.get(k, "").lower() in ("true", "1", "yes")
                    for k in ("sensitive", "password", "protected"))
                or any(attrs.get(k, "").lower() == "password"
                       for k in ("type", "input-type", "text-input-type")))

    def add_element(node, role, focused, private):
        # Keep looking for private controls even after the ordinary sample fills.
        if len(elements) >= args.max_elements:
            tree["truncated"] = True
            if not private:
                return
            for i in reversed(range(len(elements))):
                if not elements[i].get("sensitive"):
                    elements.pop(i)
                    break
            else:
                # No room to report every sensitive box. Block the capture.
                elements[-1]["bounds"] = [0, 0, 0, 0]
                elements[-1]["focused"] |= focused
                return
        try:
            box = bounds(node)
        except (GLib.Error, AttributeError):
            box = None
        if not box:
            if not private:
                return
            box = [0, 0, 0, 0]  # Unlocatable controls must reach the guard.
        x, y, w, h = box
        item = {
            "id": f"e{visited}", "role": role,
            "name": "" if private else (node.get_name() or "")[:120],
            "value": "", "focused": focused, "bounds": box,
            "cx": (max(0, x) + min(width, x + w)) // 2,
            "cy": (max(0, y) + min(height, y + h)) // 2,
        }
        elements.append(item)
        if private:
            item["sensitive"] = True
        else:
            item["value"] = value(node, role)

    def visit(node, depth):
        try:
            states = node.get_state_set()
            if states.contains(state.DEFUNCT) or states.contains(state.ICONIFIED):
                return
            role = Atspi.role_get_name(node.get_role())
            role = ALIASES.get(role, role)
            focused = states.contains(state.FOCUSED)
            visible = states.contains(state.SHOWING) and states.contains(state.VISIBLE)
            if visible or focused:
                if sensitive(node, role):
                    add_element(node, role, focused, True)
                    return  # Never read text descendants of a private widget.
                if visible and role in ROLES:
                    add_element(node, role, focused, False)
            if depth >= MAX_DEPTH:
                if node.get_child_count():
                    tree["truncated"] = True
                return
            for child in children(node):
                visit(child, depth + 1)
        except GLib.Error:
            tree["truncated"] = True

    def applications():
        # PID lookup goes to the bus. Even reading the name of an unrelated
        # application can block while its toolkit builds a large widget cache.
        pending = []
        for app in children(root):
            try:
                if args.window_pid and app.get_process_id() == args.window_pid:
                    yield app, True
                else:
                    pending.append(app)
            except GLib.Error:
                tree["truncated"] = True
        for app in pending:
            yield app, False

    def inspect_window(windows):
        _, tree["window"], window = max(windows, key=lambda entry: entry[0])
        visit(window, 0)

    windows, panels = [], []
    for app, pid_match in applications():
        # Leave room for an unresponsive background app's D-Bus timeout.
        if len(elements) >= args.max_elements or time.monotonic() + 0.035 >= deadline:
            tree["truncated"] = True
            break
        try:
            name = app.get_name() or ""
            panel = name.lower() in ("xfce4-panel", "xfdesktop", "xfdesktop4")
            if "window" in tree and not panel:
                continue
            for window in children(app):
                states = window.get_state_set()
                if states.contains(state.ICONIFIED) or not states.contains(state.SHOWING):
                    continue
                title = window.get_name() or ""
                box = bounds(window)
                if not box:
                    continue
                info = {"app": name[:120], "title": title[:120], "bounds": box}
                active = states.contains(state.ACTIVE) or states.contains(state.FOCUSED)
                title_match = bool(title and title == args.window_title)
                if not (panel or pid_match or title_match or active) and (args.window_pid or args.window_title):
                    # A stalled foreground app shouldn't expose an arbitrary
                    # background window as the target for a click.
                    continue
                score = (title_match, active)
                target = panels if panel else windows
                target.append((score, info, window))
            if pid_match and windows:
                inspect_window(windows)
        except GLib.Error:
            tree["truncated"] = True

    if windows and "window" not in tree:
        inspect_window(windows)
    for _, info, panel in panels:
        if len(elements) >= args.max_elements or time.monotonic() >= deadline:
            tree["truncated"] = True
            break
        tree.setdefault("window", info)
        visit(panel, 0)
    if "window" not in tree:
        return {"available": False, "reason": "no accessible windows"}
    return tree


def worker(pipe, args, start, deadline):
    # Native libraries may write diagnostics to stdout. Only the parent emits JSON.
    os.dup2(2, 1)
    try:
        tree = inspect(args, deadline)
        tree["elapsed_ms"] = round((time.monotonic() - start) * 1000)
        pipe.send_bytes(json.dumps(tree).encode())
    except Exception:
        pipe.send_bytes(b'{"available":false,"reason":"AT-SPI2 unavailable"}')


def main():
    start = time.monotonic()
    parser = argparse.ArgumentParser()
    parser.add_argument("--timeout-ms", type=int, default=250)
    parser.add_argument("--max-elements", type=int, default=80)
    parser.add_argument("--window-pid", type=int)
    parser.add_argument("--window-title")
    args = parser.parse_args()
    args.max_elements = max(1, min(args.max_elements, MAX_VISITED))
    deadline = start + max(1, min(args.timeout_ms, 500)) / 1000

    # A synchronous native D-Bus call can outlive both a Python alarm and the
    # traversal deadline. Keep a separate watchdog and reserve time to serialize.
    ctx = multiprocessing.get_context("fork")
    reader, writer = ctx.Pipe(duplex=False)
    process = ctx.Process(target=worker, args=(writer, args, start, deadline - 0.015))
    process.start()
    writer.close()
    try:
        if reader.poll(max(0, deadline - time.monotonic())):
            print(reader.recv_bytes().decode())
        else:
            print('{"available":false,"reason":"AT-SPI2 timeout"}')
    finally:
        process.kill()
        process.join()


if __name__ == "__main__":
    try:
        main()
    except Exception:
        print('{"available":false,"reason":"AT-SPI2 unavailable"}')
