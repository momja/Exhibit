import { modalFor } from './modal.js';
/* Account administration page script (av-utap). Served from the app origin at
 * /assets/gallery/settings.js. The page's inline bootstrap <script> defines
 * the per-request globals this file reads before it loads:
 *   TOKEN / READ_ONLY - this visitor's API credential, decided server-side
 *                       per request (av-5imk); spent via api.js's apiFetch
 *   SELF_ID           - the viewer's own account id, so the page can warn
 *                       before they switch themselves off
 *
 * It also carries the entitlement editor (av-2p8z) — what an owner is allowed.
 * That control lives on this page and on no other: /profile reaches your own
 * account with a session as the whole authorization, and an entitlement a
 * person can raise on themselves is not a limit.
 *
 * Everything here goes through /api/admin/users, which is the single write
 * path and where the admin check actually lives (internal/api/admin.go). This
 * script guards nothing: it is a client, and hiding a button is a courtesy to
 * the person clicking, never a control. The server refuses the same requests
 * whether or not this file ran.
 *
 * After a successful change that the table shows, the page reloads rather than
 * patching it in place. The server already renders this list, the refusals
 * (last admin) can change what the *other* rows may do, and reloading is how
 * the page stays one source of truth instead of two.
 */
import { apiFetch } from './api-module.js';
import { msg } from './messages.js';
import { recoverFocus } from './focus-reveal.js';

(function() {
  const status = document.getElementById('admin-status');

  function say(message, isError, action) {
    status.textContent = message;
    if (action) status.append(' ', action);
    status.classList.toggle('is-error', !!isError);
    status.hidden = false;
    if (isError) status.scrollIntoView({block: 'nearest'});
  }

  // The server's own words, whichever shape it used. writeError sends JSON,
  // http.Error sends text, and a refusal an admin can act on (the last-admin
  // 409) is worth reading in full — so nothing here substitutes a generic
  // message for one the server took the trouble to write.
  async function failureText(response) {
    const body = await response.text();
    try {
      const parsed = JSON.parse(body);
      if (parsed && parsed.error) return parsed.error;
    } catch (e) { /* not JSON — use the text as-is */ }
    return body.trim() || msg('settings.requestFailed', { status: response.status });
  }

  async function patchUser(id, changes, progress) {
    say(progress, false);
    const r = await apiFetch('/api/admin/users/' + encodeURIComponent(id), {
      method: 'PATCH',
      body: JSON.stringify(changes)
    });
    if (!r.ok) { say(await failureText(r), true); return; }
    window.location.reload();
  }

  // One delegated listener for the whole table, so a row added by a reload
  // needs no re-wiring and the actions stay declared in the markup. By id
  // rather than by class: the entitlements card carries a second
  // .settings-table, and "the first one on the page" is not a thing this
  // listener should depend on.
  document.getElementById('accounts').addEventListener('click', function(event) {
    const button = event.target.closest('button[data-action]');
    if (!button) return;
    const id = button.dataset.userId;
    const name = button.dataset.userName;

    if (button.dataset.action === 'password') {
      openPassword?.(button);
      return;
    }
    if (button.dataset.action === 'role') {
      (button.dataset.admin === 'true' ? openDemote : openPromote)(button);
      return;
    }
    if (button.dataset.action === 'enable') {
      patchUser(id, {disabled: false}, msg('settings.enabling', { name }));
      return;
    }
    if (button.dataset.action === 'entitlement') {
      openEntitlement(button);
      return;
    }
    if (button.dataset.action === 'disable') {
      // Disabling ends the account's sessions at once, so it is confirmed.
      const mine = String(SELF_ID) === String(id);
      const warning = mine
        ? msg('settings.disableSelf')
        : msg('settings.disableOther', { name });
      if (!window.confirm(warning)) return;
      patchUser(id, {disabled: true}, msg('settings.disabling', { name }));
    }
  });

  // --- row dialogs -------------------------------------------------------
  //
  // accountDialog wires one <dialog> that every row shares and returns the
  // function that opens it for a row's button. `read` turns the fields into the
  // PATCH body, or into a `refusal` to show instead of sending; `saved` runs
  // once the server has accepted it. Every refusal is shown inside the dialog,
  // which stays open so the person can correct what they typed. Closing it by
  // any route empties the fields.
  function accountDialog(dialog, { fill, read, saved }) {
    const editor = modalFor(dialog);
    const form = dialog.querySelector('form');
    const error = dialog.querySelector('.modal-error');
    let account = null;

    function complain(message) {
      error.textContent = message;
      error.hidden = !message;
    }

    // Emptied here as well as on open, so a typed password does not stay in
    // the page after its dialog has gone.
    dialog.addEventListener('modal:closed', () => { account = null; form.reset(); });

    form.addEventListener('submit', async function(event) {
      event.preventDefault();
      if (!account || editor.pending) return;
      const { changes, refusal } = read();
      complain(refusal || '');
      if (refusal) return;
      const submitted = account;
      const accepted = await editor.run(async () => {
        try {
          const response = await apiFetch('/api/admin/users/' + encodeURIComponent(submitted.id), {
            method: 'PATCH', body: JSON.stringify(changes)
          });
          if (!response.ok) { complain(await failureText(response)); return; }
          return true;
        } catch {
          complain(msg('settings.unreachable'));
        }
      });
      if (accepted) {
        editor.close();
        saved(submitted);
      }
    });

    return function open(button) {
      if (editor.pending || dialog.open) return;
      account = { id: button.dataset.userId, name: button.dataset.userName };
      form.reset();
      complain('');
      dialog.querySelector('[data-account-name]').textContent = account.name;
      fill?.(button);
      editor.show(button);
    };
  }

  // --- role changes ------------------------------------------------------

  function roleDialog(id, isAdmin, fill) {
    return accountDialog(document.getElementById(id), {
      fill,
      read: () => ({ changes: { is_admin: isAdmin } }),
      saved: () => window.location.reload()
    });
  }

  const openPromote = roleDialog('promote-dialog', true);
  // Your own demotion is the one you cannot undo, so it says so instead.
  const openDemote = roleDialog('demote-dialog', false, button => {
    const mine = String(SELF_ID) === button.dataset.userId;
    document.querySelector('[data-demote-self]').hidden = !mine;
    document.querySelector('[data-demote-other]').hidden = mine;
  });

  // --- password reset ----------------------------------------------------
  //
  // Absent on a hosted deployment, where no account has a password here.
  // Only the mismatch is checked in the page: the length rules belong to the
  // server, whose refusal already names them.
  const passwordDialog = document.getElementById('password-dialog');
  const openPassword = passwordDialog && accountDialog(passwordDialog, {
    fill(button) {
      // Tells a password manager whose password this is, so it does not file
      // the new one under the admin who is typing it.
      document.getElementById('password-username').value = button.dataset.userName;
    },
    read() {
      const password = document.getElementById('password-new').value;
      if (password !== document.getElementById('password-confirm').value) {
        return { refusal: msg('settings.passwordMismatch') };
      }
      return { changes: { password } };
    },
    saved({ id, name }) {
      // A new password ends every session of its account. Reloading after
      // your own reset lands on sign-in rather than leaving a page whose
      // controls no longer work.
      if (String(SELF_ID) === String(id)) {
        window.location.reload();
        return;
      }
      // Nothing in the table changes, so there is no reload to wipe this.
      say(msg('settings.passwordSaved', { name }), false);
      status.scrollIntoView({block: 'nearest'});
    }
  });

  // --- entitlements (av-2p8z) -------------------------------------------
  //
  // One dialog for every row, filled from the row button's data- attributes
  // and read back on save. It is the admin surface for what an owner is
  // allowed, and it exists only here: /profile has no equivalent, because an
  // entitlement a person can raise on themselves is not a limit.
  //
  // The storage field's empty state is a real value, not a blank. Empty sends
  // `null`, which clears this account's own ceiling and puts it back on the
  // instance default — which is what a downgrade is, and is why the request
  // shape distinguishes an absent field from a null one at all.
  const planInput = document.getElementById('entitlement-plan');
  const storageInput = document.getElementById('entitlement-storage');
  const refInput = document.getElementById('entitlement-ref');

  // storageLimit reads the ceiling field as one of three answers: a number,
  // `null` for "put this account back on the instance default", or the string
  // `invalid`.
  //
  // The third one is why the field is type="text" and not type="number". A
  // number input sanitizes its own value — anything that is not a valid
  // floating-point number reads back as "" — so `12e`, a lone `-` or a pasted
  // `5,000` would arrive here indistinguishable from a field deliberately left
  // blank. Blank is a *meaningful* answer that clears this account's ceiling,
  // so an admin adjusting a 10 GiB limit who mistyped would be told their
  // downgrade succeeded. Keeping the raw text is what makes the two tellable
  // apart, and `validity.badInput` is not a substitute: it is about how the
  // control was typed into, which is not something this can depend on.
  //
  // Digits only, because the column is a whole number of bytes: a fraction
  // would otherwise reach the server and come back as a generic "invalid
  // request body" that names no field.
  function storageLimit() {
    const raw = storageInput.value.trim();
    if (raw === '') return null;
    if (!/^[0-9]+$/.test(raw)) return 'invalid';
    const bytes = Number(raw);
    return Number.isSafeInteger(bytes) ? bytes : 'invalid';
  }

  const openEntitlement = accountDialog(document.getElementById('entitlement-dialog'), {
    fill(button) {
      planInput.value = button.dataset.plan || '';
      storageInput.value = button.dataset.storageLimit || '';
      refInput.value = button.dataset.ref || '';
    },
    read() {
      const limit = storageLimit();
      // Not a guard — the server refuses a negative ceiling with a sentence of
      // its own, and this file is a client.
      if (limit === 'invalid') return { refusal: msg('settings.storageInvalid') };
      return { changes: {
        plan: planInput.value.trim(), storage_limit_bytes: limit, entitlement_ref: refInput.value.trim()
      } };
    },
    saved({ name }) {
      say(msg('settings.entitlementSaved', { name }), false);
      window.location.reload();
    }
  });

  // With no answer the account may or may not exist, so offer the list rather
  // than inviting a blind retry.
  function sayUnanswered() {
    const refresh = document.createElement('button');
    refresh.type = 'button';
    refresh.className = 'btn btn-sec';
    refresh.textContent = msg('settings.refreshAccounts');
    refresh.addEventListener('click', () => window.location.reload());
    say(msg('settings.createUnanswered'), true, refresh);
  }

  // While a request is out the submit button is disabled, which also stops
  // Enter from submitting the form again.
  document.getElementById('create-account')?.addEventListener('submit', async function(event) {
    event.preventDefault();
    const button = document.getElementById('create-user');
    const username = document.getElementById('new-username').value.trim();
    const password = document.getElementById('new-password').value;
    if (!username) { say(msg('settings.loginRequired'), true); return; }
    say(msg('settings.creatingAccount'), false);
    button.disabled = true;
    try {
      const r = await apiFetch('/api/admin/users', {
        method: 'POST',
        body: JSON.stringify({
          username: username,
          password: password,
          is_admin: document.getElementById('new-is-admin').checked
        })
      });
      // Stays disabled until the reloaded page replaces it.
      if (r.ok) { window.location.reload(); return; }
      say(await failureText(r), true);
    } catch (e) {
      sayUnanswered();
    }
    button.disabled = false;
    // Disabling dropped focus, so hand it back.
    recoverFocus(button, null, button, status);
  });
})();
