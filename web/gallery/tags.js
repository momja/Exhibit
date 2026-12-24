/* Tag APIs persist independently of page Save. Templates own all markup;
 * htmx refreshes the list/forms, while these handlers retain local feedback.
 */
import { apiFetch } from './api-module.js';
import { modalFor } from './modal.js';
import { recoverFocus } from './focus-reveal.js';
import { msg } from './messages.js';

const panel = document.getElementById('tags-panel');
if (panel) connectTags(panel);

function connectTags(panel) {
  const artifactID = panel.dataset.artifactId;
  const byId = id => panel.querySelector('#' + id);
  const modal = byId('tag-edit-modal');
  const editor = modalFor(modal);
  const fields = byId('tags-body');
  const refreshNotice = byId('tag-refresh-notice');
  const retainedErrors = new Map();
  let panelPending = false;
  let needsRefresh = false;
  let editingTagID = null;
  let originalName = '';
  let originalColor = '';
  let focusTagID = null;
  let focusStarter = null;
  let refreshActive = null;

  function status(message = msg('tags.statusHint')) {
    byId('tag-status').textContent = message;
  }

  function setError(id, message) {
    if (id === 'tag-add-error' || id === 'tag-list-error') {
      if (message) retainedErrors.set(id, message);
      else retainedErrors.delete(id);
    }
    const element = byId(id);
    if (!element) return;
    element.textContent = message;
    element.hidden = !message;
  }

  function clearPanelErrors() {
    for (const id of ['tag-add-error', 'tag-list-error', 'tag-create-error']) setError(id, '');
  }

  function refresh(tagID, starter) {
    focusTagID = tagID;
    focusStarter = starter || document.activeElement;
    needsRefresh = true;
    setPanelPending(true);
    document.body.dispatchEvent(new CustomEvent('jigsmith:tags-changed'));
  }

  function setPanelPending(pending) {
    panelPending = pending;
    fields.disabled = pending || needsRefresh;
    byId('tag-refresh').disabled = pending;
    if (pending) panel.setAttribute('aria-busy', 'true');
    else panel.removeAttribute('aria-busy');
    syncAdd();
    syncCreate();
  }

  // A refresh swaps the whole body, form fields included: capture the
  // half-typed new tag (name and colour) before the swap and put it back
  // after, whatever operation triggered the refresh.
  let createDraft = null;
  panel.addEventListener('htmx:before:request', event => {
    if (event.target !== fields) return;
    refreshActive = document.activeElement;
    needsRefresh = true;
    createOpen = !!byId('tag-create-details')?.open;
    const nameEl = byId('tag-add-name');
    createDraft = nameEl ? {
      name: nameEl.value,
      color: byId('tag-add-color-hex')?.value || '',
      picker: byId('tag-add-color-picker')?.value || ''
    } : null;
    setPanelPending(true);
  });
  let createOpen = false;
  function refreshFailed() {
    needsRefresh = true;
    setPanelPending(false);
    refreshNotice.hidden = false;
    recoverFocus(byId('tag-refresh'), panel.querySelector('h2'), focusStarter || refreshActive);
  }
  panel.addEventListener('htmx:error', event => {
    if (event.target === fields) refreshFailed();
  });
  panel.addEventListener('htmx:after:swap', event => {
    if (event.target !== fields) return;
    // Let htmx honor session-recovery headers and render server error fragments.
    // A server failure offers a GET retry after its notice has replaced the body.
    if (event.detail.ctx.response.status >= 500) { refreshFailed(); return; }
    needsRefresh = false;
    setPanelPending(false);
    const retried = !refreshNotice.hidden;
    refreshNotice.hidden = true;
    if (!byId('tag-add-name')) {
      retainedErrors.clear();
      focusTagID = null;
      status('');
      return;
    }
    if (createOpen) { const details = byId('tag-create-details'); if (details) details.open = true; }
    if (createDraft) {
      const nameEl = byId('tag-add-name');
      if (nameEl) {
        nameEl.value = createDraft.name;
        const hex = byId('tag-add-color-hex');
        if (hex && createDraft.color) hex.value = createDraft.color;
        const picker = byId('tag-add-color-picker');
        if (picker) picker.value = createDraft.picker || createDraft.color;
        byId('tag-add-color-controls')?.dispatchEvent(new CustomEvent('color-picker:refresh'));
      }
      createDraft = null;
      syncCreate();
    }
    if (retried) status(msg('tags.refreshed'));
    else if (focusTagID && !modal.open) status();
    for (const [id, message] of retainedErrors) setError(id, message);
    if (!focusTagID || modal.open) return;
    const pencil = [...panel.querySelectorAll('[data-action="edit-tag"]')]
      .find(button => button.dataset.tagId === focusTagID);
    const select = byId('tag-add-select');
    if (!pencil && [...(select?.options || [])].some(option => option.value === focusTagID)) select.value = focusTagID;
    syncAdd();
    const starter = focusStarter;
    focusStarter = null;
    recoverFocus(pencil || select || byId('tag-add-name'), panel.querySelector('h2'), starter);
    focusTagID = null;
  });

  async function errorOf(response, fallback) {
    const data = await response?.json().catch(() => ({}));
    return data?.error || fallback;
  }

  async function request(path, method, body) {
    return apiFetch(path, {
      method, ...(body ? { body: JSON.stringify(body) } : {})
    }).catch(() => null);
  }

  function validColor(value) { return /^#[0-9a-f]{6}$/i.test(value.trim()); }

  function nameError(inputID, errorID, message) {
    byId(inputID).setAttribute('aria-invalid', String(!!message));
    setError(errorID, message);
    const hint = byId(errorID.replace(/-error$/, '-hint'));
    if (hint) hint.hidden = !!message;
  }

  function readDetails(kind) {
    const editing = kind === 'edit';
    const nameID = editing ? 'tag-edit-name' : 'tag-add-name';
    const errorID = editing ? 'tag-edit-name-error' : 'tag-create-name-error';
    const prefix = editing ? 'tag-edit' : 'tag-add';
    const name = byId(nameID).value.trim();
    const color = byId(prefix + '-color-hex').value.trim();
    nameError(nameID, errorID, name ? '' : msg('tags.nameRequired'));
    if (!name) { byId(nameID).focus(); return null; }
    if (!validColor(color)) {
      byId(prefix + '-color-controls').dispatchEvent(new CustomEvent('color-picker:refresh'));
      byId(prefix + '-color-hex').focus();
      return null;
    }
    return { name, color: color.toLowerCase() };
  }

  function syncAdd() {
    const button = byId('tag-add-confirm');
    if (button) button.disabled = panelPending || !byId('tag-add-select')?.value;
  }

  function syncCreate() {
    const name = byId('tag-add-name');
    if (!name) return; // A missing-artifact/error fragment has no creation form.
    byId('tag-create-confirm').disabled = panelPending || !name.value.trim() || !validColor(byId('tag-add-color-hex').value) || name.getAttribute('aria-invalid') === 'true';
  }

  async function runPanel(message, operation) {
    if (panelPending || needsRefresh || editor.pending) return;
    clearPanelErrors();
    setPanelPending(true);
    status(message);
    try { await operation(); }
    finally { if (!needsRefresh) setPanelPending(false); }
  }

  async function detach(tagID, starterBtn) {
    let failed = false;
    await runPanel(msg('tags.removing'), async () => {
      const response = await request('/api/tags/' + encodeURIComponent(tagID) + '/artifacts/' + encodeURIComponent(artifactID), 'DELETE');
      if (!response?.ok) {
        failed = true;
        setError('tag-list-error', await errorOf(response, msg('tags.removeFailed')));
        status();
        return;
      }
      status(msg('tags.removed'));
      refresh(tagID, starterBtn);
    });
    // The panel lock disabled the remove button mid-flight and reset
    // it on failure: put focus back on it (with its error, if any) —
    // for the press that started this alone.
    if (failed) {
      recoverFocus(
        panel.querySelector(`[data-action="detach-tag"][data-tag-id="${tagID}"]`),
        panel.querySelector('h2'), starterBtn, byId('tag-list-error'));
    }
  }

  async function attach(tagID) {
    return request('/api/tags/' + encodeURIComponent(tagID) + '/artifacts/' + encodeURIComponent(artifactID), 'POST');
  }

  async function addExisting() {
    if (panelPending) return;
    const confirmBtn = byId('tag-add-confirm');
    const tagID = byId('tag-add-select')?.value;
    if (!tagID) {
      setError('tag-add-error', msg('tags.chooseExisting'));
      byId('tag-add-select')?.focus();
      return;
    }
    let failed = false;
    await runPanel(msg('tags.adding'), async () => {
      const response = await attach(tagID);
      if (!response?.ok) {
        failed = true;
        setError('tag-add-error', await errorOf(response, msg('tags.addFailed')));
        status();
        return;
      }
      status(msg('tags.added'));
      refresh(tagID, confirmBtn);
    });
    if (failed) recoverFocus(confirmBtn, panel.querySelector('h2'), confirmBtn, byId('tag-add-error'));
  }

  async function createAndAdd() {
    if (panelPending) return;
    const confirmBtn = byId('tag-create-confirm');
    const name = byId('tag-add-name');
    if (name.value.trim() && name.getAttribute('aria-invalid') === 'true') { name.focus(); return; }
    setError('tag-create-error', '');
    const details = readDetails('create');
    if (!details) return;
    let focusName = false;
    await runPanel(msg('tags.creating'), async () => {
      byId('tag-create-label').textContent = msg('tags.creatingLabel');
      try {
        const response = await request('/api/tags', 'POST', details);
        if (!response?.ok) {
          if (response?.status === 409) {
            nameError('tag-add-name', 'tag-create-name-error', await errorOf(response, msg('tags.exists')));
            focusName = true;
          } else setError('tag-create-error', await errorOf(response, msg('tags.createFailed')));
          status();
          return;
        }
        const created = await response.json();
        byId('tag-add-name').value = '';
        const attached = await attach(created.id);
        if (!attached?.ok) {
          const error = await errorOf(attached, '');
          setError('tag-add-error', error ? msg('tags.createdNotAdded', { error }) : msg('tags.chooseToRetry'));
          status('');
          // The new tag must become available, and the nearby error must survive.
          refresh(created.id, confirmBtn);
          return;
        }
        status(msg('tags.createdAdded'));
        refresh(created.id, confirmBtn);
      } finally { byId('tag-create-label').textContent = msg('tags.createAndAdd'); }
    });
    if (focusName) recoverFocus(byId('tag-add-name'), null, confirmBtn);
  }

  function syncSave() {
    const name = byId('tag-edit-name').value.trim();
    const color = byId('tag-edit-color-hex').value.trim().toLowerCase();
    const dirty = name !== originalName || color !== originalColor;
    byId('tag-edit-save').disabled = editor.pending || !dirty || !name || !validColor(color) || byId('tag-edit-name').getAttribute('aria-invalid') === 'true';
  }

  function deleteView(deleting, focus = true) {
    if (deleting) setError('tag-delete-error', '');
    byId('tag-edit-fields').hidden = deleting;
    byId('tag-delete-fields').hidden = !deleting;
    byId('tag-edit-cancel').hidden = deleting;
    byId('tag-edit-save').hidden = deleting;
    byId('tag-delete-cancel').hidden = !deleting;
    byId('tag-edit-confirm-delete').hidden = !deleting;
    byId('tag-edit-title').textContent = deleting ? msg('tags.deleteTitle') : msg('tags.editTitle');
    modal.setAttribute('aria-describedby', deleting ? 'tag-delete-help' : 'tag-edit-scope');
    if (focus) byId(deleting ? 'tag-delete-cancel' : 'tag-edit-delete').focus();
  }

  function openEditModal(tagID, name, color, trigger) {
    if (modal.open || panelPending || needsRefresh) return;
    editingTagID = tagID;
    originalName = name;
    originalColor = color.toLowerCase();
    byId('tag-edit-name').value = name;
    byId('tag-edit-color-hex').value = color;
    byId('tag-edit-color-picker').value = color;
    byId('tag-delete-name').textContent = name;
    deleteView(false, false);
    nameError('tag-edit-name', 'tag-edit-name-error', '');
    setError('tag-edit-error', '');
    setError('tag-delete-error', '');
    byId('tag-edit-status').textContent = '';
    modal.querySelector('[data-controller~=color-picker]').dispatchEvent(new CustomEvent('color-picker:refresh'));
    syncSave();
    editor.show(trigger);
  }

  async function mutateTag(method, details) {
    if (!modal.open || editor.pending) return;
    const starter = document.activeElement;
    const deleting = method === 'DELETE';
    const labelID = deleting ? 'tag-delete-label' : 'tag-edit-save-label';
    const errorID = deleting ? 'tag-delete-error' : 'tag-edit-error';
    setError(errorID, '');
    byId(labelID).textContent = deleting ? msg('tags.deletingLabel') : msg('tags.savingLabel');
    byId('tag-edit-status').textContent = deleting ? msg('tags.deleting') : msg('tags.saving');
    modal.setAttribute('aria-busy', 'true');
    let focusName = false;
    try {
      const saved = await editor.run(async () => {
        const response = await request('/api/tags/' + encodeURIComponent(editingTagID), method, details);
        if (!response?.ok) {
          const message = await errorOf(response, deleting ? msg('tags.deleteFailed') : msg('tags.saveFailed'));
          if (!deleting && response?.status === 409) {
            nameError('tag-edit-name', 'tag-edit-name-error', message);
            focusName = true;
          } else setError(errorID, message);
          byId('tag-edit-status').textContent = '';
          return false;
        }
        return true;
      });
      if (saved) {
        status(deleting ? msg('tags.deleted') : msg('tags.saved'));
        editor.close();
        refresh(editingTagID, starter);
      } else if (focusName) recoverFocus(byId('tag-edit-name'), null, starter);
    } finally {
      modal.removeAttribute('aria-busy');
      byId(labelID).textContent = deleting ? msg('tags.deleteButton') : msg('tags.saveButton');
      syncSave();
    }
  }

  function saveTag() {
    if (editor.pending) return;
    const name = byId('tag-edit-name');
    if (name.value.trim() && name.getAttribute('aria-invalid') === 'true') { name.focus(); return; }
    const details = readDetails('edit');
    if (!details || details.name === originalName && details.color === originalColor) return;
    return mutateTag('PATCH', details);
  }

  panel.addEventListener('click', event => {
    const action = event.target.closest?.('[data-action]');
    if (action?.dataset.action === 'detach-tag') return detach(action.dataset.tagId, action);
    if (action?.dataset.action === 'edit-tag') return openEditModal(action.dataset.tagId, action.dataset.tagName, action.dataset.tagColor, action);
    if (event.target.closest?.('#tag-add-confirm')) return addExisting();
    if (event.target.closest?.('#tag-create-confirm')) return createAndAdd();
  });

  panel.addEventListener('change', event => {
    if (event.target.id === 'tag-add-select') { setError('tag-add-error', ''); syncAdd(); }
  });
  panel.addEventListener('input', event => {
    if (event.target.id === 'tag-add-name') {
      nameError('tag-add-name', 'tag-create-name-error', event.target.value.trim() ? '' : msg('tags.nameRequired'));
      setError('tag-create-error', '');
      syncCreate();
    }
    if (event.target.id === 'tag-edit-name') {
      nameError('tag-edit-name', 'tag-edit-name-error', event.target.value.trim() ? '' : msg('tags.nameRequired'));
      setError('tag-edit-error', '');
      syncSave();
    }
  });
  panel.addEventListener('color-picker:change', event => {
    if (modal.contains(event.target)) { setError('tag-edit-error', ''); syncSave(); }
    else syncCreate();
  });
  panel.addEventListener('keydown', event => {
    if (event.key === 'Enter' && ['tag-add-name', 'tag-add-color-hex'].includes(event.target.id)) {
      event.preventDefault();
      return createAndAdd();
    }
    if (event.key === 'Enter' && ['tag-edit-name', 'tag-edit-color-hex'].includes(event.target.id)) {
      event.preventDefault();
      return saveTag();
    }
  });
  modal.addEventListener('click', event => {
    if (event.target.closest?.('#tag-edit-save')) return saveTag();
    if (event.target.closest?.('#tag-edit-delete') && !editor.pending) return deleteView(true);
    if (event.target.closest?.('#tag-delete-cancel') && !editor.pending) return deleteView(false);
    if (event.target.closest?.('#tag-edit-confirm-delete')) return mutateTag('DELETE');
  });
  syncAdd();
  syncCreate();
}
