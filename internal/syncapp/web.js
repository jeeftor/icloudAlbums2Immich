let previewPending = false;
let pollTimer;
let syncObserved = false;

function activePanel() {
  return document.querySelector('[data-activity]:not([hidden])');
}

function activitySlot(scope) {
  const album = scope && document.querySelector('[data-album="' + CSS.escape(scope) + '"] .album-activity');
  return album || document.querySelector('#batch-activity');
}

function showElapsed(panel) {
  const seconds = Math.max(0, Math.floor((Date.now() - Number(panel.dataset.started)) / 1000));
  const minutes = Math.floor(seconds / 60);
  panel.querySelector('[data-elapsed]').textContent = 'Elapsed ' + minutes + ':' + String(seconds % 60).padStart(2, '0');
}

function showActivity(run) {
  const slot = activitySlot(run.scope);
  let panel = activePanel();
  if (!panel) {
    panel = document.querySelector('#activity-template').content.firstElementChild.cloneNode(true);
  }
  if (panel.parentElement !== slot) slot.append(panel);
  panel.hidden = false;
  panel.dataset.started = new Date(run.started).getTime();
  panel.dataset.preview = String(run.preview);
  const stage = panel.querySelector('[data-stage]');
  const label = run.stopping ? 'Stopping sync…' : run.stage;
  if (stage.textContent !== label) stage.textContent = label;
  const details = [];
  if (run.album && !run.scope) details.push(run.album);
  const hasProgress = Number.isInteger(run.percent);
  if (run.total) {
    const total = run.total.toLocaleString();
    details.push(hasProgress
      ? run.done.toLocaleString() + ' of ' + total + ' items'
      : total + ' items');
  }
  panel.querySelector('[data-work]').textContent = details.length ? details.join(' · ') + ' · ' : '';
  const progress = panel.querySelector('[data-progress]');
  progress.hidden = !hasProgress;
  if (hasProgress) {
    progress.querySelector('progress').value = run.percent;
    progress.querySelector('[data-percent]').textContent = run.percent + '%';
  }
  const stop = panel.querySelector('form');
  stop.hidden = run.preview || !run.id;
  stop.elements.run_id.value = run.id || '';
  stop.querySelector('button').disabled = Boolean(run.stopping);
  showElapsed(panel);
  return panel;
}

function watchActivity() {
  if (pollTimer) return;
  pollTimer = setTimeout(pollActivity, 1000);
}

async function pollActivity() {
  const main = document.querySelector('main');
  try {
    const response = await fetch('/api/run');
    if (response.ok && main.isConnected) {
      const run = await response.json();
      if (main.isConnected && run) {
        showActivity(run);
        if (!run.preview) {
          syncObserved = true;
          main.querySelectorAll('form[data-run] button').forEach((button) => { button.disabled = true; });
        }
      } else if (main.isConnected && !previewPending) {
        if (syncObserved) window.location.assign('/');
        else activePanel()?.remove();
      }
    }
  } catch {
    if (activePanel()) showElapsed(activePanel());
  } finally {
    pollTimer = undefined;
    if (previewPending || activePanel()) watchActivity();
  }
}

function watchRenderedActivity() {
  const panel = activePanel();
  if (!panel) return;
  syncObserved = panel.dataset.preview === 'false';
  showElapsed(panel);
  if (syncObserved) {
    document.querySelectorAll('form[data-run] button').forEach((button) => { button.disabled = true; });
  }
  watchActivity();
}

watchRenderedActivity();

document.addEventListener('submit', async (event) => {
  const form = event.target;
  if (!form.matches('form[data-run]')) return;
  if (previewPending || syncObserved) {
    event.preventDefault();
    return;
  }
  if (form.dataset.run !== 'preview') return;

  event.preventDefault();
  previewPending = true;
  const formData = new FormData(form);
  const scope = formData.get('album') || '';
  const main = form.closest('main');
  const buttons = main.querySelectorAll('form[data-run] button:enabled');
  const submitter = event.submitter || form.querySelector('button');
  const label = submitter.textContent;
  buttons.forEach((button) => { button.disabled = true; });
  submitter.textContent = 'Checking…';
  activitySlot(scope).querySelector('[data-preview-error]')?.remove();
  showActivity({scope, preview: true, stage: 'Preparing preview…', started: Date.now()});
  watchActivity();

  try {
    const response = await fetch(form.action, {method: 'POST', body: new URLSearchParams(formData)});
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const updated = page.querySelector('main');
    if (!updated) throw new Error('Preview response did not contain a dashboard');

    main.replaceWith(updated);
    const result = updated.querySelector('#sync-preview, [role="alert"]');
    if (result) result.focus();
    watchRenderedActivity();
  } catch {
    const error = document.createElement('p');
    error.className = 'notice notice-error';
    error.dataset.previewError = '';
    error.setAttribute('role', 'alert');
    error.textContent = 'Preview could not finish. Try again.';
    activitySlot(scope).append(error);
  } finally {
    previewPending = false;
    if (main.isConnected) {
      activePanel()?.remove();
      buttons.forEach((button) => { button.disabled = false; });
      submitter.textContent = label;
    }
  }
});
