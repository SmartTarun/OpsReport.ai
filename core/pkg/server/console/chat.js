// Corner chat: the engagement assistant in the lower-left corner of every
// page. It follows the engagement on screen; elsewhere the user picks one.
// Same conversation and API as the Assistant tab, where the button is hidden.
// Uses h(), api() from app.js and chatBox(), aiBadge() from fde.js.
"use strict";

function mountChat() {
  let list = [], current = "", loading = 0, box = null;
  const onPage = () => { const m = location.hash.match(/^#\/engagements\/([^/?]+)(?:\/([^/?]+))?/); return m ? { id: decodeURIComponent(m[1]), tab: m[2] } : {}; };

  const badge = h("span", {}), body = h("div", { class: "chatbody" });
  const pick = h("select", { "aria-label": "Engagement to ask about", onchange: () => show(pick.value) });
  const panel = h("section", { class: "chatpop", id: "chatpop", role: "dialog", "aria-label": "Engagement assistant", hidden: true, onkeydown: (ev) => { if (ev.key === "Escape") toggle(false); } },
    h("div", { class: "row" }, h("b", { class: "grow" }, "Assistant"), badge, h("button", { class: "chatx", type: "button", "aria-label": "Close the chat", onclick: () => toggle(false) }, "×")), pick, body);
  const NS = "http://www.w3.org/2000/svg", icon = document.createElementNS(NS, "svg"), path = document.createElementNS(NS, "path");
  icon.setAttribute("viewBox", "0 0 24 24"); icon.setAttribute("aria-hidden", "true");
  path.setAttribute("d", "M4 4h16a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H9l-5 4v-4a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2z"); path.setAttribute("fill", "currentColor");
  icon.append(path);
  const fab = h("button", { class: "chatfab", type: "button", "aria-expanded": "false", "aria-controls": "chatpop", onclick: () => toggle(panel.hidden), title: "Ask the assistant", "aria-label": "Ask the assistant" }, icon, h("span", { class: "lbl" }, "Ask the assistant"));
  document.body.append(panel, fab);

  // show loads one engagement's conversation; a newer call wins.
  async function show(id) {
    const turn = ++loading, e = list.find((x) => x.id === id);
    current = id; pick.value = id; box = null;
    body.replaceChildren(h("div", { class: "empty" }, "Loading…"));
    try {
      const msgs = await api(`/api/engagements/${encodeURIComponent(id)}/chat`);
      if (turn !== loading) return;
      box = chatBox(e, msgs);
      body.replaceChildren(box.log, box.sugg, box.form);
      box.end(); if (!panel.hidden) box.input.focus();
    } catch (err) { if (turn === loading) { current = ""; body.replaceChildren(h("div", { class: "empty" }, "The chat could not load: " + err.message)); } }
  }
  async function refresh() {
    const turn = ++loading;
    api("/api/assistant/status").then((st) => badge.replaceChildren(aiBadge(st))).catch(() => {});
    try { list = await api("/api/engagements"); } catch (err) { body.replaceChildren(h("div", { class: "empty" }, "The chat could not load: " + err.message)); return; }
    if (turn !== loading) return;
    pick.replaceChildren(...list.map((e) => h("option", { value: e.id }, `${e.customer} · ${e.name}`)));
    pick.hidden = !list.length;
    if (!list.length) { body.replaceChildren(h("div", { class: "empty" }, "Create an engagement first, then ask about it here. ", h("a", { href: "#/engagements?new=1" }, "New engagement"))); return; }
    const want = [onPage().id, current, list[0].id].find((id) => list.some((e) => e.id === id));
    await show(want);
  }
  function toggle(open) {
    panel.hidden = !open; fab.setAttribute("aria-expanded", String(open));
    if (open) refresh(); else fab.focus();
  }
  function follow() {
    const { id, tab } = onPage(), own = tab === "assistant"; // that tab is this chat, full size
    fab.hidden = own;
    if (own) { panel.hidden = true; fab.setAttribute("aria-expanded", "false"); return; }
    if (panel.hidden || !id || id === current) return;
    if (list.some((e) => e.id === id)) show(id); else refresh();
  }
  window.addEventListener("hashchange", follow);
  follow();
}
