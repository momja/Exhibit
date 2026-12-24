// The Modify message field and its dictation, driven through the shipped source
// files: the send gate that needs words and nothing else, the mark chips that
// name a mark in the sentence, and the browser speech recognition with a
// stand-in recogniser.
import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const modulePath = fileURLToPath(new URL("./modify-composer.js", import.meta.url));
const settle = () => new Promise(resolve => setTimeout(resolve, 0));

// ---------------------------------------------------------------- a small DOM
// Enough of an element for the composer's bindings: a tree, class list,
// attributes, listeners, a caret and a template clone. children/parent make the
// querySelector calls a page would make against real markup work here.
function createElement(tag) {
  const element = {
    tagName: String(tag).toUpperCase(),
    children: [],
    parent: null,
    dataset: {},
    attributes: {},
    attributeNames: new Set(),
    style: { values: {}, setProperty(key, value) { this.values[key] = value; } },
    listeners: {},
    value: "",
    textContent: "",
    hidden: false,
    disabled: false,
    focused: false,
    className: "",
    classList: {
      set: new Set(),
      add(...names) { names.forEach(name => this.set.add(name)); },
      remove(...names) { names.forEach(name => this.set.delete(name)); },
      contains(name) { return this.set.has(name); },
      toggle(name, on) { if (on === undefined) on = !this.set.has(name); if (on) this.set.add(name); else this.set.delete(name); }
    },
    addEventListener(type, handler) { (element.listeners[type] ||= []).push(handler); },
    removeEventListener(type, handler) {
      element.listeners[type] = (element.listeners[type] || []).filter(fn => fn !== handler);
    },
    dispatchEvent(event) {
      event.target ??= element;
      event.preventDefault ??= () => { event.defaultPrevented = true; };
      event.stopPropagation ??= () => { event.propagationStopped = true; };
      return Promise.all((element.listeners[event.type] || []).map(handler => handler(event)));
    },
    click() { return element.dispatchEvent({ type: "click" }); },
    blur() {
      element.focused = false;
      return element.dispatchEvent({ type: "blur" });
    },
    focus() {
      element.focused = true;
      return element.dispatchEvent({ type: "focus" });
    },
    setSelectionRange(start, end) { element.selectionStart = start; element.selectionEnd = end; },
    setAttribute(name, value) { element.attributeNames.add(name); element.attributes[name] = String(value); },
    getAttribute(name) { return name in element.attributes ? element.attributes[name] : null; },
    removeAttribute(name) { element.attributeNames.delete(name); delete element.attributes[name]; },
    appendChild(child) { return element.insertBefore(child, null); },
    insertBefore(child, before) {
      child.parent?.removeChild(child);
      child.parent = element;
      child.parentNode = element;
      const index = before ? element.children.indexOf(before) : -1;
      if (index < 0) element.children.push(child); else element.children.splice(index, 0, child);
      return child;
    },
    removeChild(child) {
      const index = element.children.indexOf(child);
      if (index >= 0) element.children.splice(index, 1);
      if (child.parent === element) child.parent = null;
      if (child.parentNode === element) child.parentNode = null;
      return child;
    },
    remove() { element.parent?.removeChild(element); },
    querySelector(selector) { return element.querySelectorAll(selector)[0] ?? null; },
    querySelectorAll(selector) { return descendants(element).filter(node => matches(node, selector)); },
    closest(selector) {
      for (let node = element; node; node = node.parent) if (matches(node, selector)) return node;
      return null;
    },
    cloneNode() { return cloneElement(element); }
  };
  return element;
}

function descendants(element) {
  const found = [];
  for (const child of element.children) found.push(child, ...descendants(child));
  return found;
}

function matches(element, selector) {
  if (selector.startsWith("[")) {
    const name = selector.slice(1, -1).split("=")[0];
    return element.attributeNames.has(name);
  }
  if (selector.startsWith(".")) return element.classList.contains(selector.slice(1));
  return element.tagName === selector.toUpperCase();
}

function cloneElement(source) {
  const copy = createElement(source.tagName);
  copy.textContent = source.textContent;
  copy.value = source.value;
  copy.className = source.className;
  for (const name of source.classList.set) copy.classList.add(name);
  for (const name of source.attributeNames) copy.setAttribute(name, source.attributes[name]);
  for (const child of source.children) copy.appendChild(cloneElement(child));
  return copy;
}

// ------------------------------------------------------- the speech stand-in
// Mirrors the shape the page reads: continuous/interim flags, `onresult` with
// resultIndex, and the stop/abort pair. `speak` republishes one result slot.
class FakeRecognition {
  constructor() {
    this.results = [];
    this.started = false;
    this.stopped = false;
    this.aborted = false;
    this.onresult = null;
    this.onerror = null;
    this.onend = null;
    this.onsoundstart = null;
    FakeRecognition.instances.push(this);
  }
  start() { this.started = true; }
  stop() { this.stopped = true; this.onend?.(); }
  abort() { this.aborted = true; this.onend?.(); }
  speak(index, transcript, isFinal = false) {
    const result = Object.assign([{ transcript }], { isFinal });
    this.results[index] = result;
    this.onresult?.({ resultIndex: index, results: this.results });
  }
  fail(error) { this.onerror?.({ error }); }
}
FakeRecognition.instances = [];

// ---------------------------------------------------------------- the fixture
// The chip the template ships: a number to name the mark with, and a cross to
// drop it. Same shape as internal/api/templates/modify.tmpl's #modify-mark-chip.
function chipTemplate() {
  const chip = createElement("span");
  chip.classList.add("modify-chip");
  const label = createElement("button");
  label.setAttribute("data-mark-label", "");
  const remove = createElement("button");
  remove.setAttribute("data-mark-remove", "");
  chip.appendChild(label);
  chip.appendChild(remove);
  return chip;
}

function deferred() {
  let resolve;
  const promise = new Promise(yes => { resolve = yes; });
  return { promise, resolve };
}

function makeURLStub() {
  const created = [];
  const revoked = [];
  return {
    created, revoked,
    URL: {
      createObjectURL(blob) { created.push(blob); return "blob:test-" + created.length; },
      revokeObjectURL(url) { revoked.push(url); }
    }
  };
}

function fakeFile(name, type, size = 5) {
  return { name, type, size };
}

function textOf(node) {
  let out = String(node?.textContent || "");
  for (const child of node?.children || []) out += " " + textOf(child);
  return out.replace(/\s+/g, " ").trim();
}

function mark(id, number, extra = {}) {
  return { id, number, generation: 3, versionSeq: 7, gesture: "arrow", rect: { x: 0, y: 0, width: 10, height: 10 },
    elements: [], detached: false, ...extra };
}

async function fixture({ secure = true, recognition = FakeRecognition, connectionId, ResizeObserver,
  attachments = false, attachmentsEnabled = true } = {}) {
  FakeRecognition.instances = [];
  const urlStub = makeURLStub();
  const elements = new Map();
  const element = id => {
    if (!elements.has(id)) elements.set(id, createElement("div"));
    return elements.get(id);
  };
  const named = (tag, id) => {
    const node = createElement(tag);
    node.id = id;
    elements.set(id, node);
    return node;
  };

  // #modify-pill > #modify-compose (the field) and #modify-draft (what floats
  // above the pill, where the listening caption goes).
  const form = createElement("form");
  form.id = "modify-compose";
  elements.set("modify-compose", form);
  const notes = createElement("div");
  notes.id = "modify-notes";
  form.appendChild(notes);
  const row = createElement("div");
  row.className = "modify-field-row";
  form.appendChild(row);
  const request = createElement("textarea");
  request.id = "modify-request";
  const connection = createElement("button");
  if (connectionId) {
    connection.dataset.connectionId = connectionId;
    elements.set("modify-connection", connection);
    row.appendChild(connection);
    elements.set("modify-reply-text", createElement("textarea"));
  }
  row.appendChild(request);
  const micButton = createElement("button");
  micButton.id = "modify-mic";
  row.appendChild(micButton);
  const sendButton = createElement("button");
  sendButton.id = "modify-send";
  sendButton.setAttribute("aria-label", "Send");
  sendButton.disabled = true;
  row.appendChild(sendButton);
  const template = createElement("template");
  template.id = "modify-mark-chip";
  template.content = { firstElementChild: chipTemplate() };
  form.appendChild(template);
  elements.set("modify-request", request);
  elements.set("modify-notes", notes);
  elements.set("modify-mic", micButton);
  elements.set("modify-send", sendButton);
  elements.set("modify-mark-chip", template);

  let attachmentNodes = null;
  if (attachments) {
    const bar = named("div", "modify-attachments");
    const list = named("div", "modify-attachment-list");
    const empty = named("p", "modify-attachments-empty");
    const clear = named("button", "modify-clear-attachments");
    const disclosure = named("p", "modify-attachments-disclosure");
    bar.appendChild(list);
    bar.appendChild(empty);
    bar.appendChild(clear);
    bar.appendChild(disclosure);
    form.appendChild(bar);
    const attach = named("button", "modify-attach");
    const input = named("input", "modify-file-input");
    const dropHint = named("p", "modify-drop-hint");
    row.appendChild(attach);
    form.appendChild(input);
    form.appendChild(dropHint);
    const replyForm = named("form", "modify-reply");
    const replyBar = named("div", "modify-reply-attachments");
    const replyList = named("div", "modify-reply-attachment-list");
    const replyEmpty = named("p", "modify-reply-attachments-empty");
    const replyClear = named("button", "modify-reply-clear-attachments");
    const replyDisclosure = named("p", "modify-reply-attachments-disclosure");
    replyBar.appendChild(replyList);
    replyBar.appendChild(replyEmpty);
    replyBar.appendChild(replyClear);
    replyBar.appendChild(replyDisclosure);
    replyForm.appendChild(replyBar);
    const replyAttach = named("button", "modify-reply-attach");
    const replyInput = named("input", "modify-reply-file-input");
    const replyDropHint = named("p", "modify-reply-drop-hint");
    replyForm.appendChild(replyAttach);
    replyForm.appendChild(replyInput);
    replyForm.appendChild(replyDropHint);
    const replyText = named("textarea", "modify-reply-text");
    replyForm.appendChild(replyText);
    if (attachmentsEnabled) {
      form.dataset.attachmentsEnabled = "true";
      replyForm.dataset.attachmentsEnabled = "true";
    }
    attachmentNodes = {
      bar, list, empty, clear, attach, input, dropHint, replyForm,
      replyBar, replyList, replyEmpty, replyClear, replyAttach, replyInput, replyDropHint, replyText
    };
  }
  const above = element("modify-draft");
  const status = element("modify-draft-status");
  const disclosure = element("modify-voice-disclosure");
  disclosure.hidden = true;
  const listening = element("modify-listening");
  listening.hidden = true;
  above.appendChild(listening);
  const captionPart = name => element("modify-listening-" + name);
  captionPart("idle").textContent = "Listening";
  for (const name of ["idle", "stop", "cancel"]) captionPart(name).hidden = true;
  for (const name of ["idle", "text", "stop", "cancel"]) listening.appendChild(captionPart(name));

  const storage = new Map();
  const page = loadPageScript([], {
    URL: urlStub.URL,
    ...(ResizeObserver && { ResizeObserver }),
    SpeechRecognition: recognition,
    isSecureContext: secure,
    navigator: { language: "en-US" },
    localStorage: {
      getItem: key => (storage.has(key) ? storage.get(key) : null),
      setItem: (key, value) => storage.set(key, String(value))
    }
  });
  page.document.getElementById = id => elements.get(id) ?? null;
  page.document.createElement = tag => createElement(tag);

  const marks = {
    state: { generation: 3, versionSeq: 7, resolving: false, marks: [] },
    removed: [],
    highlighted: [],
    getState() { return this.state; },
    setEnabled() {},
    setVisible() {},
    clear() {},
    dispose() {},
    highlight(id) { marks.highlighted.push(id); },
    held: new Set(),
    hold(ids) { for (const id of ids) marks.held.add(id); },
    release(ids) { for (const id of ids) marks.held.delete(id); },
    remove(id) {
      marks.held.delete(id);
      marks.removed.push(id);
      marks.state = { ...marks.state, marks: marks.state.marks.filter(item => item.id !== id) };
      marks.onChange?.();
    },
    transport(state) {
      marks.state = { ...marks.state, ...state };
      composer.setMarks(marks.state);
    }
  };

  const submissions = [];
  let submitImpl = async () => ({ kind: "accepted" });
  const submit = draft => {
    submissions.push(draft);
    return submitImpl(draft);
  };
  const pens = [];
  const openings = [];
  const pulses = [];

  const { connectModifyComposer } = await page.loadModule(modulePath);
  const composer = connectModifyComposer({
    root: form,
    marks,
    setPen: on => pens.push(on),
    submit,
    openComposer: () => { openings.push(true); },
    pulseMark: id => pulses.push(id)
  });
  marks.onChange = () => composer.setMarks(marks.state);
  composer.setMarks(marks.state);

  const chips = () => notes.children.filter(child => child.classList.contains("modify-chip"));
  const caption = () => listening;
  const cue = async (text, type = "input") => {
    request.value = text;
    await request.dispatchEvent({ type });
  };
  return {
    ...page,
    ...(attachmentNodes || {}),
    urlStub,
    composer, marks, form, request, notes, row, micButton, sendButton, status, above, disclosure, template, connection,
    submissions, pens, openings, pulses, chips, caption, captionPart, cue,
    // A browser turns a press on the submit button into the form's submit
    // event; the form is the only thing that listens, so that is what a send is.
    pressSend: async () => {
      await form.dispatchEvent({ type: "submit" });
      await settle();
    },
    setMarks: state => { marks.state = { ...marks.state, ...state }; composer.setMarks(marks.state); },
    setSubmit: implementation => { submitImpl = implementation; },
    recognitions: () => FakeRecognition.instances,
    lastRecognition: () => FakeRecognition.instances[FakeRecognition.instances.length - 1],
    storage
  };
}

// -------------------------------------------------------------------- drafts

test("the linked app follows a queued draft, survives a refusal and leaves with the accepted request", async () => {
  const f = await fixture({ connectionId: "calendar" });
  assert.equal(f.composer.hasConnection(), true);
  assert.equal(f.composer.restoreDraft({ text: "An earlier reply" }), false);
  await f.pressSend();
  assert.equal(f.submissions.length, 0);
  assert.equal(f.sendButton.disabled, true);
  await f.cue("Show my meetings");
  f.setSubmit(() => ({ kind: "queued" }));
  await f.pressSend();
  assert.equal(f.submissions[0].connectionId, "calendar");
  assert.equal(f.connection.hidden, true);
  assert.equal(f.composer.restoreDraft(f.submissions[0]), true);
  assert.equal(f.connection.hidden, false);
  f.setSubmit(() => ({ kind: "rejected" }));
  await f.pressSend();
  assert.equal(f.connection.hidden, false);
  assert.equal(f.request.value, "Show my meetings");
  f.setSubmit(() => ({ kind: "accepted" }));
  await f.pressSend();
  assert.equal(f.submissions[2].connectionId, "calendar");
  assert.equal(f.connection.hidden, true);
  assert.equal(f.composer.hasConnection(), false);
  await f.cue("Change the heading");
  await f.pressSend();
  assert.equal(f.submissions[3].connectionId, undefined);
});

test("neither the cross nor Backspace can drop a connection while the send is in flight", async () => {
  const f = await fixture({ connectionId: "calendar" });
  const pending = deferred();
  f.setSubmit(() => pending.promise);
  await f.cue("Show my meetings");
  const send = f.composer.sendDraft();
  assert.equal(f.connection.disabled, true);
  await f.connection.click();
  f.request.setSelectionRange(0, 0);
  await f.request.dispatchEvent({ type: "keydown", key: "Backspace" });
  assert.equal(f.connection.hidden, false);
  pending.resolve({ kind: "rejected" });
  await send;
  assert.equal(f.connection.hidden, false);
  assert.equal(f.connection.disabled, false);
  assert.equal(f.request.value, "Show my meetings");
});

test("a typed request sends the draft shape and is cleared only once it is accepted", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  assert.equal(f.sendButton.getAttribute("aria-label"), "Send");
  assert.equal(f.sendButton.disabled, false);

  await f.pressSend();
  assert.equal(f.submissions.length, 1);
  const draft = f.submissions[0];
  assert.deepEqual(Object.keys(draft).sort(), ["frameGeneration", "frameVersionSeq", "id", "marks", "text"]);
  assert.equal(draft.text, "Rename the heading");
  assert.deepEqual(draft.marks, []);
  assert.equal(draft.frameGeneration, 3);
  assert.equal(draft.frameVersionSeq, 7);
  assert.match(draft.id, /^draft-/);
  assert.equal(f.request.value, "");
  assert.equal(f.sendButton.disabled, true, "nothing left to send");
});

// A textarea's scrollHeight is never less than the height it was given, so
// growing has to start from 'auto' or an emptied field keeps its old size.
test("the field shrinks back to one line once its message is sent", async () => {
  const f = await fixture();
  const LINE = 24;
  Object.defineProperty(f.request, "scrollHeight", {
    configurable: true,
    get() {
      const content = LINE * Math.max(1, f.request.value.split("\n").length);
      const set = parseInt(f.request.style.height, 10);
      return f.request.style.height === "auto" || !Number.isFinite(set) ? content : Math.max(set, content);
    },
  });
  await f.cue("one\ntwo\nthree");
  assert.equal(f.request.style.height, LINE * 3 + "px");

  await f.pressSend();
  assert.equal(f.request.value, "");
  assert.equal(f.request.style.height, LINE + "px", "the field is one line again");
});

test("the field grows when it narrows and its words wrap", async () => {
  const observers = [];
  const f = await fixture({ ResizeObserver: class {
    constructor(callback) { this.callback = callback; observers.push(this); }
    observe(target) { this.target = target; }
    disconnect() { this.target = null; }
  } });
  Object.defineProperty(f.request, "scrollHeight", { get: () => (f.request.clientWidth < 300 ? 48 : 24) });
  const observer = observers.find(each => each.target === f.request);
  f.request.clientWidth = 400;
  observer.callback();
  assert.equal(f.request.style.height, "24px");
  f.request.clientWidth = 280;
  observer.callback();
  assert.equal(f.request.style.height, "48px", "the second line is not left hidden");
});

test("a rejected send keeps the draft and says why", async () => {
  const f = await fixture();
  f.setSubmit(async () => ({ kind: "rejected", message: "Could not start the agent." }));
  await f.cue("Rename the heading");
  await f.pressSend();
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.status.textContent, "Could not start the agent.");
});

// New's build hand-off submits the brief it restored on the artifact page's
// behalf (Exh-xj41), so the send has to answer with the admission decision and
// not only act on it.
test("sendDraft answers with the admission decision", async () => {
  const f = await fixture();
  await f.cue("Build a session timer");
  f.setSubmit(async () => ({ kind: "queued" }));
  assert.equal((await f.composer.sendDraft()).kind, "queued");

  await f.cue("And a break timer");
  f.setSubmit(async () => ({ kind: "rejected", message: "No API key is set up yet." }));
  const refused = await f.composer.sendDraft();
  assert.equal(refused.kind, "rejected");
  assert.equal(refused.message, "No API key is set up yet.");
  assert.equal(f.request.value, "And a break timer", "a refusal leaves the words where they were");

  await f.cue("");
  assert.equal((await f.composer.sendDraft()).kind, "skipped", "an empty field has nothing to admit");
});

test("a held send is recoverable: the words stay", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1)] });
  await f.cue("Rename it");
  f.setSubmit(async () => ({ kind: "held" }));
  await f.pressSend();
  assert.equal(f.chips().length, 1);
  assert.equal(f.request.value, "Rename it");
  assert.deepEqual(f.marks.removed, []);
  assert.equal(f.status.textContent, "Message not sent. Review your draft and try again.");
});

test("text typed while the send is in flight survives it", async () => {
  const f = await fixture();
  const pending = deferred();
  f.setSubmit(() => pending.promise);
  await f.cue("Rename the heading");
  await f.pressSend();
  assert.equal(f.status.textContent, "Sending…");
  assert.equal(f.sendButton.disabled, true);
  await f.cue("Also swap the label");
  pending.resolve({ kind: "accepted" });
  await settle();
  assert.equal(f.request.value, "Also swap the label");
});

// --------------------------------------------------------------------- marks

test("a mark is context: it never enables Send and never produces a message", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1), mark("m2", 2)] });
  assert.equal(f.sendButton.disabled, true, "marks without words are not a request");
  assert.equal(f.status.textContent, "", "nothing tells the person off before they have said anything");
  assert.equal(f.notes.hidden, false, "the chips are on their own line above the text");

  await f.cue("Make them match");
  assert.equal(f.sendButton.disabled, false, "the words alone are enough");
  assert.equal(f.status.textContent, "");

  await f.cue("");
  f.setMarks({ marks: [] });
  assert.equal(f.sendButton.disabled, true);
  assert.equal(f.notes.hidden, true, "no marks, no chip row");
});

test("one chip per mark shows its number and carries its own removal", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1), mark("m2", 2)] });
  const chips = f.chips();
  assert.equal(chips.length, 2);
  assert.equal(chips[0].querySelector("[data-mark-label]").textContent, "1");
  assert.equal(chips[1].querySelector("[data-mark-label]").textContent, "2");
  assert.equal(chips[0].querySelector("[data-mark-remove]").getAttribute("aria-label"), "Remove mark 1");

  await chips[1].querySelector("[data-mark-remove]").click();
  assert.deepEqual(f.marks.removed, ["m2"]);
  assert.equal(f.chips().length, 1);
});

test("tapping a chip writes the mark's name into the sentence once and pulses it", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1), mark("m2", 2)] });
  const label = f.chips()[1].querySelector("[data-mark-label]");
  await f.cue("Rename this");

  await label.click();
  assert.equal(f.request.value, "Rename this mark 2 ", "the phrase lands at the caret");
  assert.deepEqual(f.pulses, ["m2"], "the shell's light points at the mark");
  assert.deepEqual(f.marks.highlighted, ["m2"], "and the pen outlines it");
  assert.equal(f.sendButton.disabled, false);

  await label.click();
  assert.equal(f.request.value, "Rename this mark 2 ", "a second tap does not say it twice");
});

test("the phrase lands where the caret is", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m3", 3)] });
  f.request.value = "Make ";
  f.request.selectionStart = 5;
  await f.chips()[0].querySelector("[data-mark-label]").click();
  assert.equal(f.request.value, "Make mark 3 ");
  assert.equal(f.request.selectionStart, 12);
});

test("a stale mark still says it needs re-marking, and blocks the send it would poison", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1, { detached: true })] });
  assert.equal(f.chips()[0].classList.contains("is-stale"), true);
  assert.match(f.status.textContent, /Mark it again/);
  await f.cue("Rename it");
  await f.pressSend();
  assert.equal(f.submissions[0].marks[0].detached, true);
  assert.equal(f.submissions[0].marks[0].note, "");
});

test("a queued send clears the words and keeps its marks in the pen", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1)] });
  await f.cue("Rename it");
  f.setSubmit(async () => ({ kind: "queued" }));

  await f.pressSend();

  assert.equal(f.request.value, "", "the queued request took the words");
  assert.equal(f.chips().length, 1, "its mark stays for the send it still has to pass");
  assert.deepEqual(f.marks.removed, [], "the session removes a queued request's marks, not the composer");
  assert.equal(f.status.textContent, "", "the queue card says it is waiting; the field line stays quiet");
});

test("a send holds its marks: a queued one keeps them, a refused or held one and a restored draft give them back", async () => {
  const f = await fixture();
  const ids = () => [...f.marks.held].sort();
  let resolve;
  f.setSubmit(() => new Promise(done => { resolve = done; }));
  f.setMarks({ marks: [mark("m1", 1), mark("m2", 2)] });
  await f.cue("Make these blue");
  const sending = f.composer.sendDraft();
  assert.deepEqual(ids(), ["m1", "m2"], "in flight, undo cannot take them");
  resolve({ kind: "queued" });
  await sending;
  assert.deepEqual(ids(), ["m1", "m2"], "the queued request still carries them");
  const queuedDraft = f.submissions[0];
  assert.equal(f.composer.restoreDraft(queuedDraft), true);
  assert.deepEqual(ids(), [], "restored to the composer, they are the person's again");

  for (const kind of ["held", "rejected"]) {
    f.setSubmit(async () => ({ kind, message: "no" }));
    await f.cue("Make these blue");
    await f.composer.sendDraft();
    assert.deepEqual(ids(), [], kind + ": handed back");
  }

  f.setSubmit(async () => ({ kind: "accepted" }));
  await f.cue("Make these blue");
  await f.composer.sendDraft();
  assert.deepEqual(ids(), []);
  assert.deepEqual(f.marks.state.marks, [], "accepted: the send took them away");
});

test("an accepted send clears the submitted marks and keeps a draft written since", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1), mark("m2", 2)] });
  await f.cue("Make both of these bigger");

  const pending = deferred();
  f.setSubmit(() => pending.promise);
  await f.pressSend();
  assert.deepEqual(f.submissions[0].marks.map(item => item.id), ["m1", "m2"]);

  await f.cue("Something else entirely");
  pending.resolve({ kind: "accepted" });
  await settle();
  assert.deepEqual(f.marks.removed, ["m1", "m2"], "the marks went with the request");
  assert.equal(f.request.value, "Something else entirely");
});

// ------------------------------------------------------------------ keyboard

test("Enter sends, Shift+Enter and IME composition do not", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  const key = async (properties) => {
    const event = { type: "keydown", key: "Enter", ...properties };
    await f.request.dispatchEvent(event);
    await settle();
    return event;
  };
  const shift = await key({ shiftKey: true });
  assert.equal(shift.defaultPrevented, undefined);
  assert.equal(f.submissions.length, 0);
  const composing = await key({ isComposing: true });
  assert.equal(composing.defaultPrevented, undefined);
  assert.equal(f.submissions.length, 0);
  const plain = await key({});
  assert.equal(plain.defaultPrevented, true);
  assert.equal(f.submissions.length, 1);
});

// ---------------------------------------------------------------------- runs

test("the send button queues while a turn is running, and says so where it is read", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  f.composer.setRun({ phase: "working" });
  assert.equal(f.sendButton.getAttribute("aria-label"), "Queue change");
  assert.equal(f.sendButton.getAttribute("title"), "Queue change");
  assert.equal(f.sendButton.classList.contains("is-queued"), true);
  assert.equal(f.sendButton.disabled, false);
  f.composer.setRun({ phase: "asking" });
  assert.equal(f.sendButton.getAttribute("aria-label"), "Queue change");
  f.composer.setRun({ phase: "sending" });
  assert.equal(f.sendButton.disabled, true);
  f.composer.setRun({ phase: "idle" });
  assert.equal(f.sendButton.getAttribute("aria-label"), "Send");
  assert.equal(f.sendButton.classList.contains("is-queued"), false);
  assert.equal(f.sendButton.disabled, false);
});

test("an occupied queue slot holds the next request", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  f.composer.setRun({ phase: "working", queued: true });
  assert.equal(f.sendButton.disabled, true);
  await f.pressSend();
  assert.equal(f.submissions.length, 0);
  f.composer.setRun({ phase: "idle", queued: false });
  assert.equal(f.sendButton.disabled, false);
});

// -------------------------------------------------------------------- drafts

test("restoreDraft restores the words but never overwrites an unrelated draft", async () => {
  const f = await fixture();
  f.setMarks({ marks: [mark("m1", 1)] });
  const held = { id: "draft-9", text: "Rename the heading", marks: [{ ...mark("m1", 1), note: "" }],
    frameGeneration: 3, frameVersionSeq: 7 };

  assert.equal(f.composer.restoreDraft(held), true);
  assert.equal(f.request.value, "Rename the heading");

  // A different draft the person has started writing wins over an unrelated one.
  await f.cue("Something I am writing now");
  assert.equal(f.composer.restoreDraft({ ...held, id: "draft-10", text: "Older held text" }), false);
  assert.equal(f.request.value, "Something I am writing now");
  // The same draft may be restored over itself.
  assert.equal(f.composer.restoreDraft({ ...held, id: "draft-9" }), true);
});

// ----------------------------------------------------------------- dictation

test("the microphone is hidden where the browser cannot dictate", async () => {
  const unsupported = await fixture({ recognition: null });
  assert.equal(unsupported.micButton.hidden, true);
  assert.equal(unsupported.micButton.disabled, true);
  assert.match(unsupported.micButton.getAttribute("title"), /cannot recognize speech/);

  const insecure = await fixture({ secure: false });
  assert.equal(insecure.micButton.hidden, true);
  assert.match(insecure.micButton.getAttribute("title"), /HTTPS/);

  const supported = await fixture();
  assert.equal(supported.micButton.hidden, false);
  assert.equal(supported.micButton.disabled, false);

  // Typing remains the complete path where dictation is missing.
  await unsupported.cue("Rename the heading");
  await unsupported.pressSend();
  assert.equal(unsupported.submissions.length, 1);
  assert.equal(unsupported.request.value, "");
});

test("dictation fills the field, says the speech-service line once, and can stop", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  assert.equal(recognition.started, true);
  assert.equal(recognition.continuous, true);
  assert.equal(recognition.interimResults, true);
  assert.equal(f.micButton.getAttribute("aria-pressed"), "true", "the control says the microphone is open");
  assert.equal(f.disclosure.hidden, false, "the one-time disclosure is a line above the pill");
  assert.equal(f.caption().hidden, false);
  assert.equal(f.captionPart("idle").hidden, false, "the template's Listening label appears before speech");
  assert.equal(f.captionPart("stop").hidden, false);
  assert.equal(f.caption().parent, f.above, "the caption floats above the pill, not inside the field");

  recognition.speak(0, "rename the heading", false);
  assert.equal(f.request.value, "rename the heading");
  assert.equal(f.captionPart("idle").hidden, true);
  recognition.speak(0, "Rename the heading.", true);
  assert.equal(f.request.value, "Rename the heading.");

  await f.captionPart("stop").click();
  assert.equal(recognition.stopped, true);
  assert.equal(f.micButton.getAttribute("aria-pressed"), "false");
  assert.equal(f.caption().hidden, true);
  assert.equal(f.request.value, "Rename the heading.");
  assert.equal(f.disclosure.hidden, true, "the notice goes once it has been read");

  // Second use: the disclosure is not repeated.
  await f.micButton.click();
  assert.equal(f.disclosure.hidden, true);
  assert.equal(f.storage.get("exhibit.modifySpeechNotice"), "shown");
});

test("a late final lands in the field even after the person has moved on", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "rename", false);
  assert.equal(f.request.value, "rename");

  // A mark is drawn while the first phrase is still being finalised.
  f.setMarks({ marks: [mark("m1", 1)] });
  recognition.speak(0, "Rename the heading", true);
  assert.equal(f.request.value, "Rename the heading");
});

test("'scratch that' drops only the unsubmitted spoken words", async () => {
  const f = await fixture();
  await f.cue("Rename");
  await f.micButton.click();
  const recognition = f.lastRecognition();
  f.request.value = "Rename";
  recognition.speak(0, "this heading and the label", true);
  assert.equal(f.request.value, "Rename this heading and the label");

  recognition.speak(1, "Scratch that", true);
  assert.equal(f.request.value, "Rename", "typed text is kept, spoken words are not");
  assert.equal(f.submissions.length, 0);
  assert.equal(f.captionPart("text").textContent, "Removed only the words you spoke.");
});

test("cancelling dictation takes back a spoken send and closes the microphone", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "Rename the heading", true);
  recognition.speak(1, "send it", true);
  await settle();

  f.composer.cancelDictation();
  recognition.speak(2, "send it", true);
  await new Promise(resolve => setTimeout(resolve, 1100));
  assert.equal(f.submissions.length, 0);
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.micButton.getAttribute("aria-pressed"), "false");
});

test("'send it' sends through the same gate after a cancellable pause", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "Rename the heading", true);
  recognition.speak(1, "send it", true);
  await settle();

  assert.equal(f.submissions.length, 0, "nothing is sent inside the window");
  assert.match(f.captionPart("text").textContent, /Sending in a second/);
  assert.equal(f.captionPart("cancel").hidden, false);
  assert.equal(f.captionPart("idle").hidden, true);
  await new Promise(resolve => setTimeout(resolve, 1100));
  assert.equal(f.submissions.length, 1);
  assert.equal(f.submissions[0].text, "Rename the heading");
  assert.equal(f.request.value, "");
});

test("Cancel inside the window keeps the request", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "send it", true);
  await settle();
  assert.equal(f.captionPart("cancel").hidden, false);

  await f.captionPart("cancel").click();
  await new Promise(resolve => setTimeout(resolve, 1100));
  assert.equal(f.submissions.length, 0);
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.captionPart("cancel").hidden, true);
});

test("a refused microphone keeps the half-heard words and says why", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "rename the", false);
  recognition.fail("not-allowed");
  await settle();
  assert.equal(f.request.value, "rename the");
  assert.match(f.captionPart("text").textContent, /Microphone blocked/);
  assert.equal(f.captionPart("stop").hidden, true);
  assert.equal(recognition.aborted, true);
});

test("leaving the Modify artifact layout stops dictation and keeps the draft", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "rename the heading", true);
  f.composer.setLayout({ intent: "modify", surface: "conversation" });
  assert.equal(recognition.aborted, true);
  assert.equal(f.request.value, "rename the heading");
  f.composer.setLayout({ intent: "use", surface: "artifact" });
  assert.equal(f.request.value, "rename the heading");
});

test("dispose stops dictation and deafens the manual controls", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  await f.micButton.click();
  const recognition = f.lastRecognition();
  f.composer.dispose();
  assert.equal(recognition.aborted, true);
  await f.pressSend();
  assert.equal(f.submissions.length, 0);
  assert.equal(f.caption().hidden, true);
  await f.captionPart("stop").click();
  assert.equal(recognition.stopped, false);
});

// --------------------------------------------------------------- attachments

test("the file picker is gated by the opt-in, and text paste stays untouched", async () => {
  const off = await fixture({ attachments: true, attachmentsEnabled: false });
  assert.equal(off.attach.hidden, true);
  assert.equal(off.attach.disabled, true);
  assert.equal(off.input.disabled, true);
  const pasted = { type: "paste", clipboardData: { files: [fakeFile("shot.png", "image/png", 12)] } };
  await off.request.dispatchEvent(pasted);
  assert.notEqual(pasted.defaultPrevented, true, "uploads off: paste is not intercepted");
  assert.equal(off.list.children.length, 0);

  // Already active files stay readable and removable with uploads off.
  off.composer.setAttachments({
    attachments: [{ id: "a1", name: "shot.png", mime_type: "image/png", size: 12 }],
    attachment_revision: 1
  });
  assert.equal(off.bar.hidden, false);
  assert.equal(off.list.children.length, 1);
  await off.list.children[0].children.at(-1).click();
  assert.equal(off.list.children.length, 0);
  off.composer.dispose();

  const on = await fixture({ attachments: true });
  assert.equal(on.attach.hidden, false);
  assert.equal(on.attach.disabled, false);
  await on.cue("Match this layout");
  const textPaste = { type: "paste", clipboardData: { files: [] } };
  await on.request.dispatchEvent(textPaste);
  assert.notEqual(textPaste.defaultPrevented, true, "ordinary text paste is never prevented");
  const filePaste = { type: "paste", clipboardData: { files: [fakeFile("shot.png", "image/png", 12)] } };
  await on.request.dispatchEvent(filePaste);
  assert.equal(filePaste.defaultPrevented, true);
  assert.equal(on.list.children.length, 1);
  assert.match(textOf(on.list.children[0]), /shot\.png/);
  on.composer.dispose();
});

test("picked and dropped files show previews, keep metadata and release URLs once", async () => {
  const f = await fixture({ attachments: true });
  await f.cue("Make the header smaller");
  f.input.files = [fakeFile("shot.png", "image/png", 2048), fakeFile("data.csv", "text/csv", 14),
    fakeFile("other.png", "image/png", 64)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.list.children.length, 3);
  assert.match(textOf(f.list.children[0]), /shot\.png/);
  assert.match(textOf(f.list.children[0]), /2 KiB/);
  assert.equal(f.list.children[0].children[0].src, "blob:test-1");
  assert.match(textOf(f.list.children[1]), /data\.csv/);
  assert.equal(f.list.children[2].children[0].src, "blob:test-2");

  const drop = { type: "drop", dataTransfer: { files: [fakeFile("notes.md", "text/markdown", 30)] } };
  await f.form.dispatchEvent(drop);
  assert.equal(drop.defaultPrevented, true);
  assert.equal(f.list.children.length, 4);
  assert.equal(f.submissions.length, 0, "files stay in browser memory until Send");

  await f.list.children[0].children.at(-1).click();
  assert.deepEqual(f.urlStub.revoked, ["blob:test-1"], "removing a file releases its preview once");
  await f.clear.click();
  assert.equal(f.list.children.length, 0);
  assert.deepEqual(f.urlStub.revoked.sort(), ["blob:test-1", "blob:test-2"]);
  f.composer.dispose();
  assert.equal(f.urlStub.revoked.length, 2);
});

test("file validation reports unsupported types and each limit", async () => {
  const f = await fixture({ attachments: true });
  await f.cue("Change it");
  f.input.files = [fakeFile("archive.zip", "application/zip", 100)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.list.children.length, 0);
  assert.equal(f.status.textContent, "Only PNG, JPEG, WebP, TXT, Markdown, CSV and JSON files can be attached.");

  f.input.files = [fakeFile("huge.png", "image/png", 5 * 1024 * 1024 + 1)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.status.textContent, "Each image can be up to 5 MiB.");

  f.input.files = [fakeFile("huge.txt", "text/plain", 64 * 1024 + 1)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.status.textContent, "Text files can add up to 64 KiB.");

  f.input.files = Array.from({ length: 9 }, (_, i) => fakeFile(`f${i}.txt`, "text/plain", 1));
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.list.children.length, 8);
  assert.equal(f.status.textContent, "You can attach up to 8 files.");
  f.composer.dispose();
});

test("active saved files are followed explicitly, and removing or clearing edits the next selection", async () => {
  const a1 = { id: "a1", name: "shot.png", mime_type: "image/png", size: 2048 };
  const a2 = { id: "a2", name: "data.csv", mime_type: "text/csv", size: 14 };
  const f = await fixture({ attachments: true });
  f.composer.setAttachments({ attachments: [a1, a2], revision: 3 });
  assert.equal(f.list.children.length, 2);
  await f.cue("Use fewer files");

  let captured = null;
  f.setSubmit(draft => { captured = draft; return { kind: "rejected", message: "no" }; });
  await f.composer.sendDraft();
  assert.deepEqual(JSON.parse(JSON.stringify(captured.attachments)), [a1, a2],
    "a follow-up explicitly includes the active saved selection");
  assert.equal(captured.attachmentRevision, 3);

  await f.list.children[0].children.at(-1).click();
  await f.composer.sendDraft();
  assert.deepEqual(JSON.parse(JSON.stringify(captured.attachments)), [a2]);
  assert.equal(captured.attachmentRevision, 3);
  f.composer.dispose();

  const g = await fixture({ attachments: true });
  g.composer.setAttachments({ attachments: [a1], revision: 1 });
  await g.cue("Nothing new");
  await g.clear.click();
  assert.equal(g.empty.hidden, false);
  assert.equal(g.empty.textContent, "No files will be sent with your next message.");
  g.setSubmit(draft => { captured = draft; return { kind: "rejected", message: "no" }; });
  await g.composer.sendDraft();
  assert.deepEqual(JSON.parse(JSON.stringify(captured.attachments)), [], "clear is an explicit empty selection");
  assert.equal(captured.attachmentRevision, 1);
  g.composer.dispose();

  const h = await fixture({ attachments: true });
  h.composer.setAttachments({ attachments: [a1], revision: 1 });
  await h.cue("New shot");
  h.input.files = [fakeFile("new.png", "image/png", 10)];
  await h.input.dispatchEvent({ type: "change" });
  assert.equal(h.list.children.length, 1, "a new selection replaces the inherited active set");
  assert.match(textOf(h.list.children[0]), /new\.png/);
  await h.list.children[0].children.at(-1).click();
  assert.match(textOf(h.list.children[0]), /shot\.png/, "removing every new file returns to the inherited set");
  h.composer.dispose();
});

test("an unavailable active file blocks Send until it is removed", async () => {
  const f = await fixture({ attachments: true });
  f.composer.setAttachments({
    attachments: [{ id: "a1", name: "gone.png", mime_type: "image/png", size: 10, unavailable: true }],
    attachment_revision: 2
  });
  await f.cue("Use the logo");
  assert.equal(f.sendButton.disabled, true);
  assert.match(f.status.textContent, /no longer available/);
  const blocked = await f.composer.sendDraft();
  assert.equal(blocked.kind, "rejected");
  assert.equal(f.submissions.length, 0);

  await f.list.children[0].children.at(-1).click();
  assert.equal(f.sendButton.disabled, false);
  f.setSubmit(draft => { f.captured = draft; return { kind: "accepted" }; });
  assert.equal((await f.composer.sendDraft()).kind, "accepted");
  assert.deepEqual(JSON.parse(JSON.stringify(f.captured.attachments)), []);
  f.composer.dispose();
});

test("server active changes do not overwrite an unsent draft; stale sends hold for review", async () => {
  const f = await fixture({ attachments: true });
  const a1 = { id: "a1", name: "one.png", mime_type: "image/png", size: 10 };
  const a2 = { id: "a2", name: "two.csv", mime_type: "text/csv", size: 20 };
  const a3 = { id: "a3", name: "three.txt", mime_type: "text/plain", size: 30 };
  f.composer.setAttachments({ attachments: [a1, a2], revision: 2 });
  await f.cue("Compare these");
  await f.list.children[0].children.at(-1).click();

  f.composer.setAttachments({ attachments: [a3], revision: 3 });
  assert.match(textOf(f.list.children[0]), /two\.csv/, "the explicit draft is kept");
  assert.equal(f.request.value, "Compare these");

  let first = null;
  f.setSubmit(draft => { first = draft; return { kind: "held", message: "The attached files changed." }; });
  const held = await f.composer.sendDraft();
  assert.equal(held.kind, "held");
  assert.deepEqual(JSON.parse(JSON.stringify(first.attachments)), [a2]);
  assert.equal(first.attachmentRevision, 2, "the stale draft was sent against the revision it was drafted at");
  assert.match(f.list.children[0] && textOf(f.list.children[0]), /two\.csv/);
  assert.equal(f.request.value, "Compare these");

  let second = null;
  f.setSubmit(draft => { second = draft; return { kind: "rejected", message: "no" }; });
  await f.composer.sendDraft();
  assert.equal(second.attachmentRevision, 3, "after review, the next explicit send uses the current revision");
  assert.deepEqual(JSON.parse(JSON.stringify(second.attachments)), [a2]);
  f.composer.dispose();
});

test("refusals keep files and queued drafts restore with previews kept alive until release", async () => {
  const f = await fixture({ attachments: true });
  await f.cue("Check this file");
  f.input.files = [fakeFile("shot.png", "image/png", 12)];
  await f.input.dispatchEvent({ type: "change" });

  f.setSubmit(() => ({ kind: "rejected", message: "Try again." }));
  await f.composer.sendDraft();
  assert.equal(f.request.value, "Check this file");
  assert.equal(f.list.children.length, 1);
  assert.deepEqual(f.urlStub.revoked, [], "a refusal keeps the draft preview alive");

  f.setSubmit(() => ({ kind: "queued" }));
  await f.composer.sendDraft();
  const queued = f.submissions.at(-1);
  assert.equal(f.list.children.length, 0);
  assert.deepEqual(f.urlStub.revoked, [], "the queue still owns the preview");
  assert.equal(queued.attachments[0].name, "shot.png");

  await f.cue("Something else");
  f.input.files = [fakeFile("old.png", "image/png", 10)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.composer.restoreDraft(queued), false, "a newer draft is never overwritten");
  await f.list.children[0].children.at(-1).click();
  await f.cue("");
  assert.equal(f.composer.restoreDraft(queued), true);
  assert.equal(f.request.value, "Check this file");
  assert.match(textOf(f.list.children[0]), /shot\.png/);
  assert.equal(f.list.children[0].children[0].src, "blob:test-1");
  assert.deepEqual(f.urlStub.revoked, ["blob:test-2"], "only the replaced local preview was released");
  f.composer.dispose();
  assert.deepEqual(f.urlStub.revoked.sort(), ["blob:test-1", "blob:test-2"]);

  const g = await fixture({ attachments: true });
  await g.cue("Accepted file");
  g.input.files = [fakeFile("ok.png", "image/png", 8)];
  await g.input.dispatchEvent({ type: "change" });
  await g.composer.sendDraft();
  assert.equal(g.list.children.length, 0);
  assert.deepEqual(g.urlStub.revoked, ["blob:test-1"]);
  g.composer.dispose();
});

test("a pending question keeps the attachment draft out of the answer field", async () => {
  const f = await fixture({ attachments: true });
  await f.cue("Pending change");
  f.input.files = [fakeFile("shot.png", "image/png", 10)];
  await f.input.dispatchEvent({ type: "change" });
  f.composer.setRun({ phase: "asking" });
  assert.equal(f.list.children.length, 1, "the draft selection is preserved");
  assert.equal(f.replyBar.hidden, true, "the answer field is text-only while asking");
  assert.equal(f.replyAttach.disabled, true);
  f.composer.setRun({ phase: "idle" });
  assert.equal(f.replyBar.hidden, false);
  assert.equal(f.replyAttach.disabled, false);
  assert.match(textOf(f.replyList.children[0]), /shot\.png/);
  f.composer.dispose();
});

test("reusing saved summaries is explicit, drops saved choices on conversation switch, and honors removal", async () => {
  const f = await fixture({ attachments: true });
  await f.document.dispatchEvent({
    type: "jigsmith:agent-session-changed",
    detail: { sessionId: "sess-a", previousSessionId: null }
  });
  f.composer.setAttachments({ attachments: [], revision: 1 });
  await f.cue("Keep this");
  f.input.files = [fakeFile("local.csv", "text/csv", 4)];
  await f.input.dispatchEvent({ type: "change" });
  const saved = { id: "att-b", name: "b.png", mime_type: "image/png", size: 20 };
  assert.equal(f.composer.reuseAttachments([saved]), true);
  assert.equal(f.list.children.length, 2);
  assert.match(textOf(f.list.children[0]), /b\.png/);
  assert.match(textOf(f.list.children[1]), /local\.csv/);

  await f.document.dispatchEvent({
    type: "jigsmith:agent-session-changed",
    detail: { sessionId: "sess-b", previousSessionId: "sess-a" }
  });
  f.composer.setAttachments({ attachments: [], revision: 0 });
  assert.equal(f.list.children.length, 1, "saved choices belong to their conversation; local files stay");
  assert.match(textOf(f.list.children[0]), /local\.csv/);
  assert.equal(f.request.value, "Keep this");

  const g = await fixture({ attachments: true });
  g.composer.setAttachments({ attachments: [], revision: 1 });
  assert.equal(g.composer.reuseAttachments([saved]), true);
  await g.cue("Use this screenshot");
  await g.document.dispatchEvent({
    type: "jigsmith:attachment-removed",
    detail: { attachmentId: "att-b" }
  });
  assert.match(g.status.textContent, /no longer available/);
  assert.equal(g.sendButton.disabled, true);
  assert.match(g.list.children[0].className, /is-unavailable/);
  g.composer.dispose();

  const off = await fixture({ attachments: true, attachmentsEnabled: false });
  assert.equal(off.composer.reuseAttachments([saved]), false);
  off.composer.dispose();
});


test("hasDraftAttachments reports explicit draft selections, not inherited active files", async () => {
  const f = await fixture({ attachments: true });
  const active = { id: "a1", name: "shot.png", mime_type: "image/png", size: 12 };
  assert.equal(f.composer.hasDraftAttachments(), false);
  f.composer.setAttachments({ attachments: [active], revision: 1 });
  assert.equal(f.composer.hasDraftAttachments(), false, "an active follow-up is not a draft selection");
  await f.cue("Use these");
  f.input.files = [fakeFile("local.csv", "text/csv", 4)];
  await f.input.dispatchEvent({ type: "change" });
  assert.equal(f.composer.hasDraftAttachments(), true);
  await f.list.children[0].children.at(-1).click();
  assert.equal(f.composer.hasDraftAttachments(), false, "removing the only new file returns to the active set");
  assert.equal(f.composer.reuseAttachments([active]), true);
  assert.equal(f.composer.hasDraftAttachments(), true, "reusing saved files is an explicit draft selection");
  await f.clear.click();
  assert.equal(f.composer.hasDraftAttachments(), true, "clearing the inherited set is a draft choice");
  f.composer.dispose();
});
