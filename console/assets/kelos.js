(() => {
  const filter = document.querySelector('.k-sessions input');
  if (!filter) return;
  const list = document.querySelector('.k-list');
  const items = list.querySelectorAll('.k-item');
  const current = list.querySelector('.k-item:has([aria-current])');
  if (current) {
    const row = current.getBoundingClientRect();
    const box = list.getBoundingClientRect();
    if (row.bottom > box.bottom) list.scrollTop = row.bottom - box.bottom + 6;
    if (row.right > box.right) list.scrollLeft = row.right - box.right + 6;
  }
  filter.addEventListener('input', () => {
    const term = filter.value.trim().toLowerCase();
    for (const item of items) {
      const link = item.querySelector('a');
      const text = [link.title, link.textContent, item.dataset.pr].join(' ');
      item.hidden = !text.toLowerCase().includes(term);
    }
    for (const item of list.querySelectorAll('li:has(.k-item:not([hidden])) > .k-item')) {
      item.hidden = false;
    }
    list.querySelector('p').hidden = !!list.querySelector('.k-item:not([hidden])');
  });
  const timeline = document.querySelector('.k-timeline');
  if (!timeline) return;
  const {name, uid} = timeline.dataset;
  const status = timeline.querySelector('[role=status]');
  const change = timeline.querySelector('[data-action]');
  const toggle = timeline.querySelector('[aria-controls]');
  const form = document.querySelector('#k-compose');
  const text = document.querySelector('#k-text');

  async function submit(action) {
    const buttons = timeline.querySelectorAll('button, textarea');
    for (const button of buttons) button.disabled = true;
    status.textContent = 'Sending request…';
    try {
      const result = await fetch('/kelos/' + encodeURIComponent(name) + '/' + action, {
        method: 'POST', redirect: 'error',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify({uid, text: action === 'messages' ? text.value : undefined}),
      });
      if (result.status === 202) {
        if (action === 'messages') {
          text.value = '';
          form.hidden = true;
          toggle.setAttribute('aria-expanded', 'false');
          status.textContent = 'Message accepted. Refresh to see updates.';
        } else {
          location.replace('/kelos?session=' + encodeURIComponent(name));
          return;
        }
      } else if (result.status === 401) {
        status.textContent = 'Sign in again to manage sessions.';
      } else if (result.status === 409) {
        status.textContent = 'Session changed. Refresh before trying again.';
      } else {
        status.textContent = 'Request unconfirmed. Refresh before trying again.';
      }
    } catch {
      status.textContent = 'Request unconfirmed. Refresh before trying again.';
    }
    for (const button of buttons) button.disabled = false;
  }

  change?.addEventListener('click', () => {
    const warning = change.dataset.action === 'suspend' ? ' This may interrupt ongoing work.' : '';
    if (confirm(change.textContent + ' ' + name + '?' + warning)) submit(change.dataset.action);
  });
  toggle?.addEventListener('click', () => {
    form.hidden = !form.hidden;
    toggle.setAttribute('aria-expanded', String(!form.hidden));
    if (!form.hidden) text.focus();
  });
  form?.addEventListener('submit', event => {
    event.preventDefault();
    if (text.value.trim()) submit('messages');
    else text.focus();
  });
})();
