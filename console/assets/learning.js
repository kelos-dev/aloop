async function refreshLearning() {
  const current = document.querySelector('#learning[data-running]');
  if (!current) return;
  try {
    if (document.visibilityState !== 'visible') return;
    const response = await fetch(location.href, {cache: 'no-store'});
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#learning');
    if (!next) return;
    if (current.outerHTML !== next.outerHTML) current.replaceWith(next);
    const facts = page.querySelector('#memory-facts');
    if (facts) document.querySelector('#memory-facts').replaceWith(facts);
  } catch {
    // Retry temporary failures while the initial review is running.
  } finally {
    if (document.querySelector('#learning[data-running]')) window.setTimeout(refreshLearning, 2000);
  }
}
window.setTimeout(refreshLearning, 2000);
