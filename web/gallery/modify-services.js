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
        // A new mark is worth pointing at: the light pulses where it landed, and
        // a fine pointer is put in the field that will describe it. Nothing
        // focuses on touch, where the keyboard would cover the mark.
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
    onQuestionReady: ready => shell.questionReady(ready),
    // A queued request keeps its marks in the pen while it waits, because a
    // marked send has to re-check them against the head before it goes. When it
    // leaves the queue — sent, or removed — it gives them up, and the composer
    // has already dropped their notes.
    onAdmitted: draft => {
      for (const mark of Array.isArray(draft?.marks) ? draft.marks : []) marks.remove?.(mark.id);
    }
  });
  composer = connectModifyComposer({
    root,
    marks,
    setPen: enabled => shell.setPen(enabled),
    submit: draft => session.submit(draft),
    // A chip names a mark so a sentence can point at it: the shell's light and
    // the chip's own gesture both say which one.
    pulseMark: () => shell.pulseMark(),
    // The field is always on screen; this is the shell pointing a fine pointer
    // at it, never a keyboard on a phone.
    openComposer: () => shell.openComposer()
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
