// The compact Modify composer and its dictation, driven through the shipped
// source files: typed drafts, chips and notes, the send gate, and the browser
// speech recognition with a stand-in recogniser.
import { test } from "node:test";
import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import { loadPageScript } from "./testdom.mjs";

const modulePath = fileURLToPath(new URL("./modify-composer.js", import.meta.url));
const settle = () => new Promise(resolve => setTimeout(resolve, 0));

// ---------------------------------------------------------------- a small DOM
// Enough of an element for the composer's bindings: a tree, class list,
// attributes, listeners and a template clone. children/parent make the
// querySelector calls a page would make against real markup work here.
function createElement(tag) {
  const element = {
    tagName: String(tag).toUpperCase(),
    children: [],
    parent: null,
    dataset: {},
    attributes: {},
    attributeNames: new Set(),
    style: {},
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
    focus() {
      element.focused = true;
      return element.dispatchEvent({ type: "focus" });
    },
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
const CHIP_MARKUP = ["data-mark-label", "data-mark-note", "data-mark-remove"];

function chipTemplate() {
  const root = createElement("span");
  root.className = "modify-chip-shell";
  for (const hook of CHIP_MARKUP) {
    const node = createElement(hook === "data-mark-remove" ? "button" : "span");
    node.setAttribute(hook, "");
    root.appendChild(node);
  }
  return root;
}

function deferred() {
  let resolve;
  const promise = new Promise(yes => { resolve = yes; });
  return { promise, resolve };
}

function mark(id, number, extra = {}) {
  return { id, number, generation: 3, versionSeq: 7, gesture: "arrow", rect: { x: 0, y: 0, width: 10, height: 10 },
    elements: [], detached: false, ...extra };
}

async function fixture({ secure = true, recognition = FakeRecognition } = {}) {
  FakeRecognition.instances = [];
  const elements = new Map();
  const element = id => {
    if (!elements.has(id)) elements.set(id, createElement(id === "modify-compose" ? "form" : "div"));
    return elements.get(id);
  };
  const form = element("modify-compose");
  const request = createElement("textarea");
  request.id = "modify-request";
  form.appendChild(request);
  const notes = createElement("div");
  notes.id = "modify-notes";
  form.appendChild(notes);
  const noteField = createElement("textarea");
  noteField.id = "modify-note";
  notes.appendChild(noteField);
  const typeButton = element("modify-type");
  const micButton = element("modify-mic");
  const sendButton = createElement("button");
  sendButton.id = "modify-send";
  const sendLabel = createElement("span");
  sendLabel.setAttribute("data-send-label", "");
  sendButton.appendChild(sendLabel);
  form.appendChild(typeButton);
  form.appendChild(micButton);
  form.appendChild(sendButton);
  const status = element("modify-draft-status");
  const template = element("modify-mark-chip");
  template.content = { firstElementChild: chipTemplate() };
  elements.set("modify-request", request);
  elements.set("modify-notes", notes);
  elements.set("modify-send", sendButton);

  const storage = new Map();
  const page = loadPageScript([], {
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
    getState() { return this.state; },
    setEnabled() {},
    setVisible() {},
    clear() {},
    dispose() {},
    remove(id) {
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

  const { connectModifyComposer } = await page.loadModule(modulePath);
  const composer = connectModifyComposer({
    root: form,
    marks,
    setPen: on => pens.push(on),
    submit,
    openComposer: () => { openings.push(true); form.hidden = false; }
  });
  marks.onChange = () => composer.setMarks(marks.state);
  composer.setMarks(marks.state);

  const chips = () => notes.children.filter(child => child.classList.contains("modify-chip"));
  const caption = () => form.children.find(child => child.id === "modify-listening") ?? null;
  const captionPart = name => caption()?.children.find(child => child.className === "modify-listening-" + name) ?? null;
  const cue = async (text, type = "input") => {
    request.value = text;
    await request.dispatchEvent({ type });
  };
  return {
    ...page,
    composer, marks, form, request, notes, noteField, typeButton, micButton, sendButton, sendLabel, status, template,
    submissions, pens, openings, chips, caption, captionPart, cue,
    typeNote: async text => {
      noteField.value = text;
      await noteField.dispatchEvent({ type: "input" });
    },
    pressSend: async () => {
      await sendButton.click();
      await settle();
    },
    setSubmit: implementation => { submitImpl = implementation; },
    recognitions: () => FakeRecognition.instances,
    lastRecognition: () => FakeRecognition.instances[FakeRecognition.instances.length - 1],
    storage
  };
}

// -------------------------------------------------------------------- drafts

test("a typed request sends the draft shape and is cleared only once it is accepted", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  assert.equal(f.sendLabel.textContent, "Send");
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
  assert.equal(f.sendLabel.textContent, "Send");
});

test("a rejected send keeps the draft and says why", async () => {
  const f = await fixture();
  f.setSubmit(async () => ({ kind: "rejected", message: "Could not start the agent." }));
  await f.cue("Rename the heading");
  await f.pressSend();
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.status.textContent, "Could not start the agent.");
});

test("a held send is recoverable: text and notes stay", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);
  f.chips()[0].click();
  await f.typeNote("Rename it");
  f.setSubmit(async () => ({ kind: "held" }));
  await f.pressSend();
  assert.equal(f.chips().length, 1);
  assert.equal(f.noteField.value, "Rename it");
  assert.deepEqual(f.marks.removed, []);
  assert.match(f.status.textContent, /held/i);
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

test("one chip per mark shows its number and the first words of its note", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1), mark("m2", 2)] };
  f.composer.setMarks(f.marks.state);
  const chips = f.chips();
  assert.equal(chips.length, 2);
  assert.equal(chips[0].querySelector("[data-mark-label]").textContent, "1");
  assert.equal(chips[1].querySelector("[data-mark-label]").textContent, "2");
  assert.equal(chips[0].querySelector("[data-mark-note]").textContent, "No note yet");

  await chips[0].click();
  assert.equal(f.noteField.focused, true, "tapping a chip focuses its note");
  assert.equal(chips[0].classList.contains("is-selected"), true);
  await f.typeNote("Rename this to \u201cTo read\u201d");
  assert.match(f.chips()[0].querySelector("[data-mark-note]").textContent, /^Rename this to/);
  assert.equal(f.noteField.value, "Rename this to \u201cTo read\u201d");
});

test("removing a mark asks the mark service, never deletes anything itself", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);
  const remove = f.chips()[0].querySelector("[data-mark-remove]");
  assert.equal(remove.getAttribute("aria-label"), "Remove mark 1");
  await remove.click();
  assert.deepEqual(f.marks.removed, ["m1"]);
  assert.equal(f.chips().length, 0);
});

test("a mark without a note blocks Send until the request or the note has words", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1), mark("m2", 2)] };
  f.composer.setMarks(f.marks.state);
  assert.equal(f.sendButton.disabled, true);
  assert.equal(f.status.textContent, "Mark 1 needs a note or a request.");

  await f.chips()[0].click();
  await f.typeNote("Rename it");
  assert.equal(f.sendButton.disabled, true, "mark 2 still has no note");
  await f.chips()[1].click();
  await f.typeNote("Drop it");
  assert.equal(f.sendButton.disabled, false);

  await f.chips()[0].click();
  await f.typeNote("");
  assert.equal(f.sendButton.disabled, true);
  await f.cue("Rewrite both headings");
  assert.equal(f.sendButton.disabled, false, "a global request carries the words");
});

test("a queued send clears the words and notes but keeps its marks in the pen", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);
  await f.chips()[0].click();
  await f.typeNote("Rename it");
  await f.cue("And keep the rest");
  f.setSubmit(async () => ({ kind: "queued" }));

  await f.pressSend();

  assert.equal(f.request.value, "", "the queued request took the words");
  assert.equal(f.chips().length, 1, "its mark stays for the send it still has to pass");
  assert.deepEqual(f.marks.removed, [], "the session removes a queued request's marks, not the composer");
  assert.equal(f.chips()[0].querySelector("[data-mark-note]").textContent, "No note yet",
    "the note went with the request it was written for");
  assert.match(f.status.textContent, /Queued/i);
});

test("restoring the queued draft brings its notes back to the marks that are still there", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1), mark("m2", 2)] };
  f.composer.setMarks(f.marks.state);
  await f.chips()[0].click();
  await f.typeNote("Rename it");
  f.setSubmit(async () => ({ kind: "queued" }));
  await f.cue("Keep the rest");
  await f.pressSend();
  assert.equal(f.chips()[0].querySelector("[data-mark-note]").textContent, "No note yet");

  // The preview reloaded while it waited: one mark is gone with the document.
  f.marks.state = { ...f.marks.state, generation: 4, marks: [mark("m2", 2, { generation: 4 })] };
  f.composer.setMarks(f.marks.state);
  const held = { id: f.submissions[0].id, text: "Keep the rest",
    marks: [{ ...mark("m1", 1), note: "Rename it" }, { ...mark("m2", 2), note: "Drop it" }],
    frameGeneration: 3, frameVersionSeq: 7 };

  assert.equal(f.composer.restoreDraft(held), true);
  assert.equal(f.request.value, "Keep the rest");
  assert.equal(f.chips().length, 1);
  assert.equal(f.chips()[0].querySelector("[data-mark-note]").textContent, "Drop it",
    "a note whose mark is no longer on screen has nothing to attach to");
});

test("an accepted send clears the submitted notes and marks, and keeps edits made since", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1), mark("m2", 2)] };
  f.composer.setMarks(f.marks.state);
  await f.chips()[0].click();
  await f.typeNote("Rename it");
  await f.chips()[1].click();
  await f.typeNote("Drop it");

  const pending = deferred();
  f.setSubmit(() => pending.promise);
  await f.pressSend();
  assert.deepEqual(f.submissions[0].marks.map(item => [item.id, item.note]), [["m1", "Rename it"], ["m2", "Drop it"]]);

  // Changed while the send was in flight: the edit is a new draft, not part of
  // the one that was submitted.
  await f.chips()[0].click();
  await f.typeNote("Rename it to Later");
  pending.resolve({ kind: "accepted" });
  await settle();
  assert.deepEqual(f.marks.removed, ["m2"], "the untouched mark is cleared");
  assert.equal(f.chips().length, 1);
  assert.match(f.chips()[0].querySelector("[data-mark-note]").textContent, /^Rename it to Later/);
});

test("a stale mark keeps its note and says it needs re-marking", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1, { detached: true })] };
  f.composer.setMarks(f.marks.state);
  await f.chips()[0].click();
  await f.typeNote("Rename it");
  assert.equal(f.chips()[0].classList.contains("is-stale"), true);
  assert.match(f.status.textContent, /needs re-marking|older version/);
  await f.pressSend();
  assert.equal(f.submissions[0].marks[0].detached, true);
  assert.equal(f.submissions[0].marks[0].note, "Rename it");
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

test("Type opens the request box and gives up the pen, and a click that closes it changes nothing", async () => {
  const f = await fixture();
  // The shell owns the toggle: it has already shown the box when the composer's
  // own listener runs.
  f.form.hidden = false;
  await f.typeButton.click();
  assert.equal(f.request.focused, true);
  assert.deepEqual(f.pens, [false]);

  // The same click, closing it: there is nothing to type into, so the pen the
  // person raised is theirs to keep.
  f.form.hidden = true;
  await f.typeButton.click();
  assert.deepEqual(f.pens, [false], "closing the composer must not drop the pen");
});

// ---------------------------------------------------------------------- runs

test("the send button queues while a turn is running and waits during sending", async () => {
  const f = await fixture();
  await f.cue("Rename the heading");
  f.composer.setRun({ phase: "working" });
  assert.equal(f.sendLabel.textContent, "Queue change");
  assert.equal(f.sendButton.disabled, false);
  f.composer.setRun({ phase: "asking" });
  assert.equal(f.sendLabel.textContent, "Queue change");
  f.composer.setRun({ phase: "sending" });
  assert.equal(f.sendButton.disabled, true);
  f.composer.setRun({ phase: "idle" });
  assert.equal(f.sendLabel.textContent, "Send");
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

test("restoreDraft restores text and notes but never overwrites an unrelated draft", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);
  const held = { id: "draft-9", text: "Rename the heading", marks: [{ ...mark("m1", 1), note: "To read" }],
    frameGeneration: 3, frameVersionSeq: 7 };

  assert.equal(f.composer.restoreDraft(held), true);
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.chips()[0].querySelector("[data-mark-note]").textContent, "To read");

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
  assert.match(unsupported.micButton.getAttribute("title"), /cannot transcribe/);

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

test("the chips sit before the note field they feed", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1), mark("m2", 2)] };
  f.composer.setMarks(f.marks.state);
  const order = f.notes.children.map(child => child.id || child.dataset.markId || child.className);
  assert.deepEqual(order, ["m1", "m2", "modify-note"]);
});

test("dictation fills the request, tells the speech-service notice once, and can stop", async () => {
  const f = await fixture();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  assert.equal(recognition.started, true);
  assert.equal(recognition.continuous, true);
  assert.equal(recognition.interimResults, true);
  assert.equal(f.micButton.getAttribute("aria-pressed"), "true", "the control says the microphone is open");
  assert.match(f.status.textContent, /speech service/);
  assert.equal(f.caption().hidden, false);

  recognition.speak(0, "rename the heading", false);
  assert.equal(f.request.value, "rename the heading");
  recognition.speak(0, "Rename the heading.", true);
  assert.equal(f.request.value, "Rename the heading.");

  await f.captionPart("stop").click();
  assert.equal(recognition.stopped, true);
  assert.equal(f.micButton.getAttribute("aria-pressed"), "false");
  assert.equal(f.caption().hidden, true);
  assert.equal(f.request.value, "Rename the heading.");

  // Second use: the notice is not repeated.
  await f.micButton.click();
  assert.equal(f.status.textContent, "");
  assert.equal(f.storage.get("exhibit.modifySpeechNotice"), "shown");
});

test("pressing Mic with the composer shut opens it before it listens", async () => {
  const f = await fixture();
  // The pill renders the composer closed; the listening caption lives inside it.
  f.form.hidden = true;

  await f.micButton.click();

  assert.deepEqual(f.openings, [true], "the shell is asked to show the box");
  assert.equal(f.form.hidden, false);
  assert.equal(f.lastRecognition().started, true);
  assert.equal(f.caption().hidden, false, "and the listening UI is on screen");
});

test("a late final lands where it was spoken, not where the pen moved on", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);

  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "rename", false);
  assert.equal(f.request.value, "rename");

  // The person now marks a heading and talks into its note.
  await f.chips()[0].click();
  recognition.speak(1, "to read", false);
  assert.equal(f.noteField.value, "to read");

  // The request's result is finalised after the move: it stays with the request.
  recognition.speak(0, "Rename the heading", true);
  assert.equal(f.request.value, "Rename the heading");
  assert.equal(f.noteField.value, "to read");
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
  assert.match(f.captionPart("text").textContent + f.status.textContent, /Scratched|scratch/i);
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
  assert.equal(f.caption(), null);
});

// --------------------------------------------------------------- spoken chips
// A note dictated into a mark writes the mark's note, not the request.

test("dictation into a mark writes that mark's note", async () => {
  const f = await fixture();
  f.marks.state = { ...f.marks.state, marks: [mark("m1", 1)] };
  f.composer.setMarks(f.marks.state);
  f.chips()[0].click();
  await settle();
  await f.micButton.click();
  const recognition = f.lastRecognition();
  recognition.speak(0, "rename this to later", true);
  await settle();
  assert.equal(f.noteField.value, "rename this to later");
  assert.equal(f.request.value, "");
  assert.match(f.chips()[0].querySelector("[data-mark-note]").textContent, /^rename this to later/);
  assert.equal(f.sendButton.disabled, false, "a dictated note makes the mark sendable");
});
