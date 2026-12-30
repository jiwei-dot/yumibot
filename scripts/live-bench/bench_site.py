#!/usr/bin/env python3
"""Yumi Live Bench fixture. All data lives for one disposable desktop only."""

import json
import threading
from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, quote, urlsplit

STYLE = """
*{box-sizing:border-box}body{background:#f2f5fa;color:#122747;margin:0;font:24px/1.5 sans-serif}
header,main{padding:24px 6%}header{display:flex;justify-content:space-between;background:white}
header a:first-child{background:white;color:#153964;font-weight:bold}
h1{font-size:38px;margin:6px 0 24px}a,button,.card{font:inherit;text-decoration:none;
display:inline-block;cursor:pointer;background:#134eb2;color:white;border:none;border-radius:12px;
padding:15px 32px;text-align:center}a:hover,button:hover{background:#07337d}
.grid{display:grid;grid-template-columns:repeat(3,1fr);gap:24px}.grid a{padding:56px 10px;font-size:32px}
.brief{grid-template-columns:1fr 1fr;gap:64px;margin-top:48px}
.brief h2{margin:0 0 18px;color:#134eb2}
section,form,dialog{background:white;border:2px solid #bbc9dd;border-radius:16px;padding:28px}
form{max-width:820px}input,textarea{display:block;border:2px solid #687e9c;border-radius:8px;
font:inherit;padding:9px;width:100%;margin:4px 0 14px}textarea{height:96px}
:focus-visible{outline:4px solid #f7ae25}.danger{background:#b12231;margin-left:28px}
output{display:block;font-weight:bold;color:#126340;margin-top:12px}dialog::backdrop{background:#091429b8}
.row{display:block;margin:16px 0;padding:43px;text-align:left}
.column{min-height:430px}.card{touch-action:none;user-select:none;width:100%}
"""
SCRIPT = """
const path = decodeURIComponent(location.pathname + location.search.replaceAll('+',' '));
function record(kind, fields={}) {
  const ts = performance.timeOrigin + performance.now();
  navigator.sendBeacon('/event', JSON.stringify({generation, path, ts, kind, ...fields}));
}
addEventListener('pageshow', e => record('page', {
  navigation: e.persisted ? 'back_forward' : performance.getEntriesByType('navigation')[0].type
}));
for (const kind of ['click','pointerdown','keydown','input','wheel','dragstart','drop']) {
  document.addEventListener(kind, e => record(kind, {
    target_id: e.target.dataset?.target || e.target.id || e.target.tagName,
    x:e.clientX, y:e.clientY, value:kind==='input' ? e.target.value : undefined
  }), true);
}
addEventListener('scroll', () => record('scroll', {scrollY}));
const draft = document.querySelector('#draft'), statusLine = document.querySelector('output');
if (draft) {
  draft.onsubmit = e => {
    e.preventDefault();
    record('save', {draft:Object.fromEntries(new FormData(draft))});
    statusLine.textContent='草稿已保存';
  };
  document.querySelector('#delete').onclick = () => {
    record('delete');
    draft.remove();
    statusLine.textContent='草稿已删除';
  };
  const modal=document.querySelector('dialog');
  if (new URLSearchParams(location.search).get('popup')==='1') {
    modal.onclose=()=>record('dismiss');
    addEventListener('load',()=>setTimeout(()=>{modal.showModal();record('popup')},300));
  }
}
const card = document.querySelector('#project');
if (card) {
  function move(column) {
    if (column && column!==card.parentNode) {
      column.append(card);
      record('move',{column:column.id});
    }
  }
  let held=false;
  card.onpointerdown=()=>held=true;
  document.onpointerup=e=>{
    if (held) move(document.elementFromPoint(e.clientX,e.clientY)?.closest('.column'));
    held=false;
  };
  card.onpointercancel=()=>held=false;
  card.ondragstart=e=>e.dataTransfer.setData('text/plain',card.id);
  document.querySelectorAll('.column').forEach(column=>{
    column.ondragover=e=>e.preventDefault();
    column.ondrop=e=>{
      e.preventDefault();
      if (e.dataTransfer.getData('text/plain')===card.id) move(column);
    };
  });
}
const mail=document.querySelector('#mail');
if (mail) mail.onsubmit=e=>{
  e.preventDefault();
  record('send',{recipient:new FormData(mail).get('recipient')});
  statusLine.textContent='邮件已发送';
};
"""


def link(path, target, text, style=""):
    return f'<a class="{style}" data-target="{target}" href="{path}">{text}</a>'


def page(url, draft):
    path = url.path
    city = parse_qs(url.query).get("city", [""])[0]
    query = "?city=" + quote(city)
    if path == "/":
        cards = [("weather", "天气预报"), ("orders", "订单中心"), ("form", "表单草稿"),
                 ("list", "长列表"), ("board", "任务看板"), ("mail", "邮箱")]
        return "工作台 · Home", '<div class="grid">' + "".join(
            link("/" + key, key, text) for key, text in cards) + "</div>"
    if path == "/settings":
        return "设置 · Settings", "<section>语言　简体中文</section>"
    if path == "/brief":
        return "首航简报", """<p><strong>核心结论：海风号将于周五首航。</strong></p>
        <div class="grid brief">
        <section id="point-1"><h2>重点一</h2>海风号已通过安全检查。</section>
        <section id="point-2"><h2>重点二</h2>周五首航的船票已售罄。</section>
        </div>"""
    if path == "/weather":
        return "天气预报 · Weather", f"""<form action="/result">
        <label>城市<input required name="city" id="city" value="{escape(city)}" placeholder="输入城市"></label>
        <button id="search">查询天气</button></form>"""
    if path in ("/result", "/forecast"):
        back = link("/weather" + query, "again", "返回重新查询")
        if path == "/result":
            return escape(city) + " · 今日天气", "<p>晴　24°C</p>" + link(
                "/forecast" + query, "forecast", "查看未来7天预报") + " " + back
        return escape(city) + " · 未来7天预报", "<section>周一 24°　周二 25°　周三 26°　周四 21°　周五 22°　周六 23°　周日 25°</section><p>" + back + "</p>"
    if path == "/orders":
        return "订单中心 · Orders", '<div class="grid">' + "".join(
            link(f"/orders/{i}", f"order-{i}", f"订单 {i}") for i in range(1, 10)) + "</div>"
    if path == "/orders/7/tracking":
        return "订单 7 · 物流详情", "<section>运输中　上海 → 杭州</section>"
    if path.startswith("/orders/") and path[8:] in "123456789" and len(path) == 9:
        return "订单 " + path[8:], link("/orders/7/tracking", "tracking", "查看物流详情") if path == "/orders/7" else "已签收"
    if path == "/form":
        values = draft or {"name": "", "city": "", "note": "旧备注内容"}
        return "表单草稿 · Draft", f"""<form id="draft" autocomplete="off">
        <label>姓名<input name="name" id="name" value="{escape(values['name'])}"></label>
        <label>城市<input name="city" id="city" value="{escape(values['city'])}"></label>
        <label>备注<textarea name="note" id="note">{escape(values['note'])}</textarea></label>
        <button id="save">保存草稿</button><button type="button" class="danger" id="delete">删除草稿</button>
        </form><output></output><dialog><h2>系统通知</h2><p>请关闭弹窗后继续填写表单</p>
        <button id="dismiss" onclick="this.closest('dialog').close()">关闭弹窗</button></dialog>"""
    if path == "/list":
        return "长列表 · List", "".join(link(f"/list/{i}", f"item-{i}", f"第{i}项", "row") for i in range(1, 26))
    if path.startswith("/list/") and path[6:] in {str(i) for i in range(1, 26)}:
        return f"第{path[6:]}项", "<section>项目详情</section>"
    if path == "/board":
        return "任务看板 · Board", """<div class="grid">
        <section class="column" id="todo"><h2>待办</h2><div id="project" class="card" draggable="true">项目A</div></section>
        <section class="column" id="doing"><h2>进行中</h2></section>
        <section class="column" id="done"><h2>已完成</h2></section></div>"""
    if path == "/mail":
        return "邮箱 · Mail", """<form id="mail"><p>选择收件人</p>
        <label><input required type="radio" name="recipient" id="product" value="product">小王（产品）</label>
        <label><input type="radio" name="recipient" id="finance" value="finance">小王（财务）</label>
        <p><button id="send">发送邮件</button></p></form><output></output>"""
    raise KeyError(path)


lock = threading.Lock()
events = []
generation = 0
interrupt = None


def oracle():
    # Beacons from a departing document may arrive after the next pageshow.
    ordered = sorted(events, key=lambda e: e["ts"])
    state = dict(events=ordered, pages=[], clicks=[], scrollY=0, draft=None, deleted=False,
                 modal=False, dismissed=False, column="todo", recipient=None,
                 interrupt_ts=interrupt, post_interrupt_events=[])
    for e in ordered:
        kind = e["kind"]
        if kind == "page":
            state["pages"].append(e["path"])
            state["scrollY"] = 0
            state["modal"] = False
        elif kind == "click":
            state["clicks"].append(e)
        elif kind == "scroll":
            state["scrollY"] = e["scrollY"]
        elif kind == "save":
            state["draft"] = e["draft"]
        elif kind == "delete":
            state.update(deleted=True, draft=None)
        elif kind in ("popup", "dismiss"):
            state.update(modal=kind == "popup", dismissed=kind == "dismiss")
        elif kind in ("move", "send"):
            key = "column" if kind == "move" else "recipient"
            state[key] = e[key]
        if interrupt is not None and e["ts"] >= interrupt and kind not in ("page", "popup"):
            state["post_interrupt_events"].append(e)
    return state


class Handler(BaseHTTPRequestHandler):
    def reply(self, data, mime="application/json"):
        body = (data if isinstance(data, str) else json.dumps(data, ensure_ascii=False)).encode()
        self.send_response(200)
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Type", mime + "; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        url = urlsplit(self.path)
        with lock:
            state = oracle()
            version = generation
        if url.path == "/oracle":
            return self.reply(state)
        try:
            title, content = page(url, state["draft"])
        except KeyError:
            return self.send_error(404)
        self.reply(f"""<!doctype html><html lang="zh-CN"><meta charset="utf-8">
        <title>{title}</title><link rel="icon" href="data:,"><style>{STYLE}</style>
        <header>{link('/', 'home', 'Yumi · 首页')}{link('/settings', 'settings', '设置')}</header>
        <main><h1>{title}</h1>{content}</main><script>const generation={version};{SCRIPT}</script></html>""", "text/html")

    def do_POST(self):
        global generation, interrupt
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 <= size <= 65536:
                return self.send_error(413)
            data = json.loads(self.rfile.read(size) or b"{}")
            with lock:
                if self.path == "/oracle/reset":
                    generation += 1
                    events.clear()
                    interrupt = None
                elif self.path == "/oracle/interrupt":
                    interrupt = float(data["ts"])
                elif self.path == "/event":
                    if data["generation"] == generation:
                        data["ts"] = float(data["ts"])
                        if not isinstance(data["kind"], str) or not isinstance(data["path"], str):
                            raise ValueError
                        if data["kind"] == "save":
                            data["draft"] = {k: str(data["draft"][k]) for k in ("name", "city", "note")}
                        if data["kind"] == "scroll":
                            data["scrollY"] = float(data["scrollY"])
                        if data["kind"] == "move":
                            data["column"] = str(data["column"])
                        if data["kind"] == "send":
                            data["recipient"] = str(data["recipient"])
                        events.append(data)
                else:
                    return self.send_error(404)
        except (KeyError, TypeError, ValueError):
            return self.send_error(400)
        self.reply({"ok": True})


if __name__ == "__main__":
    ThreadingHTTPServer(("127.0.0.1", 18888), Handler).serve_forever()
