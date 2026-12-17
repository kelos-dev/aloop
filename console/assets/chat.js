const transcript = document.querySelector('#conversation');
const jump = document.querySelector('.jump-unread');
const later = document.querySelector('#later-messages');
const query = new URLSearchParams(location.search);
const divider = () => transcript.querySelector('.unread-divider');
let saving = false;
let frame = 0;
let jumpTarget;

function scrollToMessage(node) {
  transcript.scrollTop += node.getBoundingClientRect().top - transcript.getBoundingClientRect().top;
}

if (query.has('after')) {
  const anchor = Array.from(transcript.querySelectorAll('article')).find(node => node.dataset.messageId === query.get('after'));
  if (anchor) scrollToMessage(anchor.nextElementSibling || anchor);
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
if (!query.has('before') && later.hidden) window.setTimeout(refreshChat, 4000);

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
  try {
    if (document.visibilityState !== 'visible') return;
    const url = new URL('/chat', location.origin);
    const last = transcript.querySelector('article:last-of-type');
    if (last) url.searchParams.set('after', last.dataset.messageId);
    const response = await fetch(url, {cache: 'no-store'});
    document.querySelector('#chat-sign-in').hidden = response.status !== 401;
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#conversation');
    if (next) {
      const learning = document.querySelector('#learning');
      const status = page.querySelector('#learning');
      if (learning && status && learning.innerHTML !== status.innerHTML) learning.replaceWith(status);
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
    if (later.hidden) window.setTimeout(refreshChat, 4000);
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
      if (marker) transcript.append(marker);
      transcript.append(incoming);
      if (!firstArrival && incoming.hasAttribute('data-unread')) {
        firstArrival = marker || incoming;
      }
      continue;
    }
    if (!incoming.hasAttribute('data-unread')) delete current.dataset.unread;
    if (!incoming.querySelector(':scope > small')) finishQuestion(current);
  }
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
