const transcript = document.querySelector('#conversation');
const jump = document.querySelector('.jump-unread');
const interactions = document.querySelector('#interactions');
const later = document.querySelector('#later-messages');
const query = new URLSearchParams(location.search);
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
  if ((query.has('before') || !later.hidden) && !interactions.querySelector('[data-running]')) return;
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
    const response = await fetch(url, {cache: 'no-store', signal: request.signal});
    document.querySelector('#chat-sign-in').hidden = response.status !== 401;
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#conversation');
    if (next) {
      if (query.has('before') || !later.hidden) {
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

function updateTranscript(next) {
  const atEnd = transcript.scrollHeight - transcript.clientHeight - transcript.scrollTop < 32;
  const existing = new Map(Array.from(transcript.querySelectorAll('article'), node => [node.dataset.messageId, node]));
  let firstArrival;
  for (const incoming of next.querySelectorAll('article')) {
    const current = existing.get(incoming.dataset.messageId);
    if (incoming.dataset.answerTo) finishQuestion(existing.get(incoming.dataset.answerTo));
    if (!current) {
      transcript.querySelector('.empty')?.remove();
      const marker = incoming.previousElementSibling?.matches('.unread-divider') && !divider()
        ? incoming.previousElementSibling : null;
      if (marker) interactions.before(marker);
      interactions.before(incoming);
      if (!firstArrival && incoming.hasAttribute('data-unread')) {
        firstArrival = marker || incoming;
      }
      continue;
    }
    if (!incoming.hasAttribute('data-unread')) delete current.dataset.unread;
    if (!incoming.querySelector(':scope > small')) finishQuestion(current);
  }
  updateInteractions(next.querySelector('#interactions'));
  if (atEnd && document.hasFocus()) {
    if (firstArrival) scrollToMessage(firstArrival);
    else transcript.scrollTop = transcript.scrollHeight;
  }
}

function finishQuestion(question) {
  const pending = question?.querySelector(':scope > small');
  if (pending) {
    pending.remove();
    question.querySelector(':scope > a').hidden = false;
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
