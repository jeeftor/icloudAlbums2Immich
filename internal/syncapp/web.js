let previewPending = false;

document.addEventListener('submit', async (event) => {
  const form = event.target;
  if (!form.matches('form[data-run]')) return;
  if (previewPending) {
    event.preventDefault();
    return;
  }
  if (form.dataset.run !== 'preview') return;

  event.preventDefault();
  previewPending = true;
  const body = new URLSearchParams(new FormData(form));
  const main = form.closest('main');
  const feedback = main.querySelector('#run-feedback');
  const buttons = main.querySelectorAll('form[data-run] button:enabled');
  const submitter = event.submitter || form.querySelector('button');
  const label = submitter.textContent;
  buttons.forEach((button) => { button.disabled = true; });
  submitter.textContent = 'Checking…';
  feedback.className = 'notice notice-info pending';
  feedback.textContent = 'Checking iCloud and Immich for the next sync…';

  try {
    const response = await fetch(form.action, { method: 'POST', body });
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const updated = page.querySelector('main');
    if (!updated) throw new Error('Preview response did not contain a dashboard');

    main.replaceWith(updated);
    const result = updated.querySelector('#sync-preview, [role="alert"]');
    if (result) result.focus();
  } catch {
    feedback.className = 'notice notice-error';
    feedback.textContent = 'Preview could not finish. Try again.';
  } finally {
    previewPending = false;
    if (main.isConnected) {
      buttons.forEach((button) => { button.disabled = false; });
      submitter.textContent = label;
    }
  }
});
