const transcript = document.querySelector('#conversation');
if (!new URLSearchParams(location.search).has('before')) {
  transcript.scrollTop = transcript.scrollHeight;
  window.setTimeout(refreshChat, 4000);
}

async function refreshChat() {
  try {
    if (document.visibilityState !== 'visible') return;
    const response = await fetch(location.href, {cache: 'no-store'});
    document.querySelector('#chat-sign-in').hidden = response.status !== 401;
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#conversation');
    if (next) updateTranscript(next);
    const saved = document.querySelector('#saved-preferences');
    const incoming = page.querySelector('#saved-preferences');
    if (incoming && !saved.isEqualNode(incoming)) saved.replaceWith(incoming);
  } catch {
    // A subsequent poll can recover from a temporary network failure.
  } finally {
    window.setTimeout(refreshChat, 4000);
  }
}

function updateTranscript(next) {
  const atEnd = transcript.scrollHeight - transcript.clientHeight - transcript.scrollTop < 32;
  const existing = new Map(Array.from(transcript.children, node => [node.dataset.messageId, node]));
  for (const incoming of Array.from(next.children)) {
    const id = incoming.dataset.messageId;
    const current = existing.get(id);
    if (!current) {
      transcript.append(incoming);
      continue;
    }
    existing.delete(id);
    if (current.isEqualNode(incoming)) continue;

    const reply = incoming.querySelector(':scope > a');
    if (reply) current.querySelector('small')?.replaceWith(reply);
    // When the preceding question scrolls out of the history window, its answer gains a quote.
    const quote = incoming.querySelector(':scope > blockquote');
    if (quote && !current.querySelector(':scope > blockquote')) current.querySelector(':scope > .markdown').before(quote);
  }
  for (const removed of existing.values()) removed.remove();
  if (atEnd) transcript.scrollTop = transcript.scrollHeight;
}
