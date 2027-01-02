const transcript = document.querySelector('#conversation');
const jump = document.querySelector('.jump-unread');
const interactions = document.querySelector('#interactions');
const later = document.querySelector('#later-messages');
const query = new URLSearchParams(location.search);
const viewingHistory = () => query.has('before') || !later.hidden;
const completedSteps = '.inline-steps .steps[data-attempt]:not([data-running])';
const divider = () => transcript.querySelector('.unread-divider');
let saving = false;
let frame = 0;
let jumpTarget;
let refreshTimer;
let refreshRequest;

function scrollToMessage(node) {
  transcript.scrollTop += node.getBoundingClientRect().top - transcript.getBoundingClientRect().top;
}

const source = query.get('source');
if (source || query.has('after')) {
  const id = source || query.get('after');
  const anchor = Array.from(transcript.querySelectorAll('article')).find(node => node.dataset.messageId === id);
  if (anchor && source) {
    anchor.classList.add('source');
    scrollToMessage(anchor);
  } else if (anchor) {
    const next = anchor.nextElementSibling;
    scrollToMessage(next?.matches('article, .unread-divider') ? next : anchor);
  }
} else if (divider()) {
  scrollToMessage(divider());
} else if (!query.has('before')) {
  transcript.scrollTop = transcript.scrollHeight;
}

// Touch keyboards may have no Shift+Enter, so keep Return available for new lines.
if (window.matchMedia('(hover: hover) and (pointer: fine)').matches) {
  const composer = document.querySelector('#chat-message');
  const hint = document.querySelector('#chat-shortcuts');
  hint.hidden = false;
  composer.setAttribute('aria-describedby', hint.id);
  composer.addEventListener('keydown', event => {
    if (event.key !== 'Enter' || event.shiftKey) return;
    // Some browsers end composition before firing the Enter that confirms an IME candidate.
    if (event.isComposing || event.keyCode === 229) return;
    event.preventDefault();
    if (!event.repeat && composer.value.trim()) composer.form.requestSubmit();
  });
}

jump.addEventListener('click', () => {
  if (jumpTarget) scrollToMessage(jumpTarget);
});
for (const event of ['scroll', 'resize', 'focus']) {
  window.addEventListener(event, scheduleReadCheck);
}
transcript.addEventListener('scroll', scheduleReadCheck);
document.addEventListener('visibilitychange', scheduleReadCheck);
scheduleReadCheck();
scheduleRefresh();

transcript.addEventListener('click', event => {
  if (!event.target.matches('.steps-link') || event.button || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
  event.preventDefault();
  toggleSteps(event.target);
});

function toggleSteps(link) {
  const message = link.closest('article');
  if (link.ariaExpanded === 'true') {
    link.ariaExpanded = 'false';
    message.nextElementSibling.remove();
    return;
  }
  link.ariaExpanded = 'true';
  const panel = document.createElement('div');
  panel.className = 'inline-steps';
  panel.setAttribute('aria-live', 'off');
  message.after(panel);
  return loadSteps(panel, link.href);
}

async function loadSteps(panel, url) {
  if (!panel.isConnected) return;
  const refresh = () => loadSteps(panel, url);
  if (document.hidden) return window.setTimeout(refresh, 4000);
  const opening = !panel.querySelector('.steps');
  if (opening) panel.textContent = 'Loading steps…';
  let error = 'Couldn’t load steps.';
  try {
    const response = await fetch(url, {cache: 'no-store'});
    if (response.status === 401 || response.status === 403) error = 'Sign in again to see steps.';
    if (!response.ok) throw new Error();
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    if (!panel.isConnected) return;
    const next = page.querySelector('.steps');
    if (!next) throw new Error();
    updateSteps(panel, next);
    if (opening) (next.querySelector('summary') || next).scrollIntoView({block: 'nearest'});
    if (next.hasAttribute('data-running')) {
      window.setTimeout(refresh, 4000);
    } else if (viewingHistory()) {
      scheduleRefresh();
    }
  } catch {
    const retry = document.createElement('button');
    retry.textContent = 'Retry';
    retry.addEventListener('click', () => loadSteps(panel, url));
    panel.replaceChildren(error + ' ', retry);
  }
}

// Within one attempt, only the last call can finish and new calls can follow.
// Keep the original details and input fields so focus and scroll stay put.
function updateSteps(panel, next) {
  const current = panel.querySelector('.steps');
  if (!next.dataset.attempt || current?.dataset.attempt !== next.dataset.attempt || !current.querySelector('details')) {
    panel.replaceChildren(next);
    return;
  }
  current.toggleAttribute('data-running', next.hasAttribute('data-running'));
  current.querySelector('.step-question').replaceWith(next.querySelector('.step-question'));
  const calls = current.querySelectorAll('details');
  next.querySelectorAll('details').forEach((call, index) => {
    const prior = calls[index];
    if (!prior) {
      current.append(call);
    } else if (prior.hasAttribute('data-running') && !call.hasAttribute('data-running')) {
      prior.removeAttribute('data-running');
      prior.firstElementChild.replaceChildren(...call.firstElementChild.childNodes);
      prior.append(...Array.from(call.children).slice(prior.children.length));
    }
  });
}

interactions.addEventListener('click', event => {
  if (!event.target.matches('.memory-link') || event.ctrlKey || event.metaKey || event.shiftKey) return;
  event.preventDefault();
  if (query.has('facts')) query.delete('facts');
  else query.set('facts', '');
  refreshChat();
});

interactions.addEventListener('submit', async event => {
  const form = event.target;
  if (!form.matches('form[action="/chat/action"]')) return;
  event.preventDefault();
  const button = event.submitter;
  if (!button) return;
  const error = document.querySelector('#action-error');
  error.hidden = true;
  const body = new URLSearchParams(new FormData(form));
  for (const option of form.querySelectorAll('button')) option.disabled = true;
  try {
    const response = await fetch(button.formAction, {method: 'POST', body});
    if (!response.ok) throw new Error();
  } catch {
    error.textContent = 'Couldn’t complete the action. Check the latest message and try again.';
    error.hidden = false;
  } finally {
    for (const option of form.querySelectorAll('button')) option.disabled = false;
    refreshChat();
  }
});

function scheduleRefresh() {
  if (viewingHistory() && !interactions.querySelector('[data-running]') && !transcript.querySelector(completedSteps)) return;
  window.clearTimeout(refreshTimer);
  refreshTimer = window.setTimeout(refreshChat, 4000);
}

function scheduleReadCheck() {
  if (!frame) frame = requestAnimationFrame(checkVisibleMessages);
}

async function checkVisibleMessages() {
  frame = 0;
  if (document.visibilityState !== 'visible' || !document.hasFocus()) return;
  const bounds = transcript.getBoundingClientRect();
  const top = Math.max(bounds.top, 0);
  const bottom = Math.min(bounds.bottom, window.innerHeight);
  let seen;
  jumpTarget = null;
  const unread = Array.from(transcript.querySelectorAll('[data-unread]'));
  for (const message of unread) {
    const rect = message.getBoundingClientRect();
    if (rect.bottom > top && rect.bottom <= bottom) seen = message;
    if (!jumpTarget && rect.top >= bounds.bottom) jumpTarget = message;
  }
  jump.hidden = !jumpTarget;
  if (!seen || saving) return;
  saving = true;
  try {
    const response = await fetch('/chat/read', {
      method: 'POST',
      body: new URLSearchParams({message: seen.dataset.messageId}),
      keepalive: true
    });
    if (!response.ok) return;
    for (const message of unread) {
      delete message.dataset.unread;
      if (message === seen) break;
    }
    scheduleReadCheck();
  } catch {
    // Retry a visible read position after a temporary network failure.
  } finally {
    saving = false;
    if (seen.hasAttribute('data-unread')) window.setTimeout(scheduleReadCheck, 4000);
  }
}

async function refreshChat() {
  window.clearTimeout(refreshTimer);
  refreshRequest?.abort();
  const request = new AbortController();
  refreshRequest = request;
  try {
    if (document.visibilityState !== 'visible') return;
    const url = new URL('/chat', location.origin);
    for (const key of ['connect', 'google', 'facts']) {
      if (query.has(key)) url.searchParams.set(key, query.get(key));
    }
    const last = transcript.querySelector('article:last-of-type');
    if (last) url.searchParams.set('after', last.dataset.messageId);
    const completed = transcript.querySelectorAll(completedSteps);
    const response = await fetch(url, {cache: 'no-store', signal: request.signal});
    document.querySelector('#chat-sign-in').hidden = response.status !== 401;
    if (response.status === 401 || response.status === 403) {
      for (const steps of completed) steps.replaceWith('Sign in again to see steps.');
    }
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#conversation');
    if (next) {
      discardMissingSteps(completed, next.dataset.attempts);
      if (viewingHistory()) {
        updateInteractions(next.querySelector('#interactions'));
        return;
      }
      updateTranscript(next);
      const nextLink = page.querySelector('#later-messages');
      if (!nextLink.hidden) {
        later.href = nextLink.href;
        later.hidden = false;
      }
      scheduleReadCheck();
    }
  } catch {
    // A subsequent poll can recover from a temporary network failure.
  } finally {
    if (request === refreshRequest) scheduleRefresh();
  }
}

// Completed calls stop polling. The Chat refresh carries only opaque IDs.
function discardMissingSteps(completed, attempts) {
  const retained = new Set(attempts?.split(' '));
  for (const steps of completed) {
    if (!retained.has(steps.dataset.attempt)) steps.replaceWith('Steps are no longer available.');
  }
}

function updateTranscript(next) {
  const atEnd = transcript.scrollHeight - transcript.clientHeight - transcript.scrollTop < 32;
  const existing = new Map(Array.from(transcript.querySelectorAll('article'), node => [node.dataset.messageId, node]));
  let firstArrival;
  for (const incoming of next.querySelectorAll('article')) {
    const current = existing.get(incoming.dataset.messageId);
    if (!current) {
      transcript.querySelector('.empty')?.remove();
      const marker = incoming.previousElementSibling?.matches('.unread-divider') && !divider()
        ? incoming.previousElementSibling : null;
      if (marker) interactions.before(marker);
      interactions.before(incoming);
      if (incoming.dataset.answerTo) finishQuestion(existing.get(incoming.dataset.answerTo), incoming);
      if (!firstArrival && incoming.hasAttribute('data-unread')) {
        firstArrival = marker || incoming;
      }
      continue;
    }
    if (!incoming.hasAttribute('data-unread')) delete current.dataset.unread;
    if (!incoming.querySelector(':scope > small')) finishQuestion(current);
  }
  updateInteractions(next.querySelector('#interactions'));
  if (atEnd && document.hasFocus() && !transcript.querySelector('.inline-steps')) {
    if (firstArrival) scrollToMessage(firstArrival);
    else transcript.scrollTop = transcript.scrollHeight;
  }
}

function finishQuestion(question, answer) {
  const pending = question?.querySelector(':scope > small');
  if (!pending) return;
  const open = pending.querySelector('[aria-expanded="true"]');
  // A poll can include the updated question before its answer.
  if (open && !answer) return;
  const panel = open && question.nextElementSibling;
  const bounds = panel?.getBoundingClientRect();
  const focus = document.activeElement;
  pending.remove();
  question.querySelector(':scope > a').hidden = false;
  if (!panel) return;
  const link = answer.querySelector('.steps-link');
  if (!link) {
    panel.remove();
    return;
  }
  const offsets = Array.from(panel.querySelectorAll('pre'), field => [field, field.scrollTop]);
  link.ariaExpanded = 'true';
  answer.after(panel);
  for (const [field, offset] of offsets) field.scrollTop = offset;
  if (focus === open) link.focus({preventScroll: true});
  if (panel.contains(focus)) focus.focus({preventScroll: true});
  const viewport = transcript.getBoundingClientRect();
  if (bounds.top < viewport.bottom && bounds.bottom > viewport.top) {
    transcript.scrollTop += panel.getBoundingClientRect().top - bounds.top;
  }
}

// Keep in-progress selections, expanded details and focus across ordinary polls.
function updateInteractions(next) {
  const current = new Map(Array.from(interactions.children, node => [node.dataset.interaction, node]));
  for (const incoming of Array.from(next.children)) {
    const prior = current.get(incoming.dataset.interaction);
    current.delete(incoming.dataset.interaction);
    if (!prior) {
      transcript.querySelector('.empty')?.remove();
      interactions.append(incoming);
      continue;
    }
    const settings = prior.querySelector('#connections');
    const replacement = incoming.querySelector('#connections');
    if (settings && replacement && settings.innerHTML === replacement.innerHTML) {
      replacement.open = settings.open;
      if (prior.isEqualNode(incoming)) continue;
      replacement.replaceWith(settings);
    }
    if (!prior.isEqualNode(incoming)) prior.replaceWith(incoming);
  }
  for (const removed of current.values()) removed.remove();
  const empty = next.parentElement.querySelector('.empty');
  if (empty && !transcript.querySelector('.empty, article')) interactions.before(empty);
}
