import { connectModifyMarks } from './modify-marks.js';
import { connectModifyComposer } from './modify-composer.js';
import { connectModifySession } from './modify-session.js';
import { connectModifyOutcome } from './modify-outcome.js';

/* Where Modify's four feature modules are wired to each other (Exh-64uv,
 * design §5). The shell connects first, so each module can be handed a
 * callback that points back at it; this is the only file that knows how the
 * pen, the composer, the agent session and the outcome toasts talk.
 *
 *   pen marks ──► shell ──► composer ──submit──► session ──beforeSend──► outcome
 *                    ▲                              │
 *                    └──────── run, questions ──────┘──onFinished──► outcome
 */
export function createModifyServices({ root, frame, artifactId, shell }) {
  let markCount = 0;
  const marks = connectModifyMarks({
    root,
    frame,
    onChange(snapshot) {
      if (snapshot.marks.length > markCount) {
        // A new mark asks what should happen to it, so the note is one tap away.
        shell.pulseMark();
        shell.openComposer();
      }
      markCount = snapshot.marks.length;
      shell.setMarks(snapshot);
    }
  });
  const outcome = connectModifyOutcome({
    root, frame, artifactId, marks,
    openConversation: options => shell.openConversation(options)
  });
  let composer = null;
  const session = connectModifySession({
    root,
    artifactId,
    beforeSend: draft => outcome.beforeSend(draft),
    onRun: run => shell.setRun(run),
    onFinished: result => outcome.showResult(result),
    onRestoreDraft: draft => composer?.restoreDraft(draft),
    onQuestionReady: ready => shell.questionReady(ready)
  });
  composer = connectModifyComposer({
    root,
    marks,
    setPen: enabled => shell.setPen(enabled),
    submit: draft => session.submit(draft)
  });
  return {
    marks, composer, session, outcome,
    dispose() {
      composer.dispose();
      session.dispose();
      outcome.dispose();
      marks.dispose();
    }
  };
}
