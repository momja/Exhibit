/* Where Modify's four feature modules are wired to each other (Exh-64uv).
 *
 * THIS FILE IS A STUB. It returns inert doubles of the interfaces in design §5
 * so the shell, its markup and its controller can be built and tested without
 * the four packages that implement them. The integration pass replaces the
 * bodies below with the real modules and leaves this shape, and every caller of
 * createModifyServices, unchanged.
 *
 * The wiring has one circular-looking step and it is deliberate: every feature
 * module wants a callback that points at the shell, so the shell connects first
 * (modify-shell-controller.js) and the handle it returns is passed in here.
 *
 *   marks    connectModifyMarks({root, frame, onChange: state => shell.setMarks(state)})
 *   composer connectModifyComposer({root, marks, setPen: shell.setPen, submit})
 *   session  connectModifySession({root, artifactId, beforeSend, onRun: shell.setRun,
 *                                  onFinished, onRestoreDraft, onQuestionReady: shell.questionReady})
 *   outcome  connectModifyOutcome({root, frame, artifactId, marks,
 *                                  openConversation: shell.openConversation})
 */
export function createModifyServices({ root, frame, artifactId, shell }) {
  return {
    marks: inertMarks(),
    composer: inertComposer(),
    session: inertSession(),
    outcome: inertOutcome()
  };
}

function inertMarks() {
  const state = { generation: 0, versionSeq: null, resolving: false, marks: [] };
  return {
    setEnabled() {},
    setVisible() {},
    getState: () => ({ ...state }),
    remove() {},
    clear() {},
    dispose() {}
  };
}

function inertComposer() {
  return {
    setLayout() {},
    setMarks() {},
    setRun() {},
    restoreDraft() {},
    dispose() {}
  };
}

function inertSession() {
  return {
    prepare() {},
    submit: () => Promise.resolve({ kind: 'held', message: 'Modify is not available yet.' }),
    dispose() {}
  };
}

function inertOutcome() {
  return {
    beforeSend: () => Promise.resolve({ headSeq: 0, frameCurrent: true }),
    setRun() {},
    showResult: () => Promise.resolve(),
    dispose() {}
  };
}
