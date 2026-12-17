async function refreshMemory() {
  const current = document.querySelector('#memory-facts[data-running]');
  if (!current) return;
  try {
    if (document.visibilityState !== 'visible') return;
    const response = await fetch(location.href, {cache: 'no-store'});
    if (!response.ok) return;
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const next = page.querySelector('#memory-facts');
    if (next && !next.hasAttribute('data-running')) current.replaceWith(next);
  } catch {
    // Retry temporary failures while the initial review is running.
  } finally {
    if (document.querySelector('#memory-facts[data-running]')) window.setTimeout(refreshMemory, 2000);
  }
}
window.setTimeout(refreshMemory, 2000);
