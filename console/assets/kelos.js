(() => {
  const filter = document.querySelector('.k-sessions input');
  if (!filter) return;
  const list = document.querySelector('.k-list');
  const roots = list.querySelector('.k-roots');
  const items = roots.querySelectorAll('.k-item');
  const current = roots.querySelector('.k-item:has([aria-current])');
  const modes = document.querySelector('.k-modes');
  const [mapButton, listButton] = modes.querySelectorAll('button');

  // Measure the rendered cards so wrapped names and filtered branches keep their connections.
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('aria-hidden', 'true');
  svg.classList.add('k-lines');
  roots.before(svg);

  function draw() {
    if (!list.classList.contains('k-map')) return;
    const origin = roots.getBoundingClientRect();
    const paths = [];
    for (const item of items) {
      const manager = item.closest('ul').previousElementSibling;
      if (item.hidden || !manager?.classList.contains('k-item')) continue;
      const from = manager.getBoundingClientRect();
      const to = item.getBoundingClientRect();
      const x = from.right - origin.left;
      const y = from.top - origin.top + from.height / 2;
      const endX = to.left - origin.left;
      const endY = to.top - origin.top + to.height / 2;
      const path = document.createElementNS(svg.namespaceURI, 'path');
      if (to.left < from.right) {
        const startX = from.left - origin.left + 13;
        const startY = from.bottom - origin.top;
        const lane = endX - 14;
        path.setAttribute('d', `M${startX} ${startY} Q${lane} ${startY} ${lane} ${startY + 8} V${endY - 6} Q${lane} ${endY} ${endX - 9} ${endY}`);
      } else if (Math.abs(endY - y) > 120) {
        const turn = Math.sign(endY - y) * 8;
        path.setAttribute('d', `M${x} ${y} h8 q8 0 8 ${turn} V${endY - turn} q0 ${turn} 8 ${turn} H${endX - 9}`);
      } else {
        const bend = (endX - x) * .38;
        path.setAttribute('d', `M${x} ${y} C${x + bend} ${y}, ${x + bend} ${endY}, ${endX - 9} ${endY}`);
      }
      paths.push(path);
    }
    svg.setAttribute('width', origin.width);
    svg.setAttribute('height', origin.height);
    svg.replaceChildren(...paths);
  }

  function layout(map) {
    list.classList.toggle('k-map', map);
    mapButton.setAttribute('aria-pressed', String(map));
    listButton.setAttribute('aria-pressed', String(!map));
    list.scrollTop = list.scrollLeft = 0;
    draw();
    if (!current || current.hidden) return;
    const row = current.getBoundingClientRect();
    const box = list.getBoundingClientRect();
    list.scrollTop = Math.max(0, row.bottom - box.bottom + 10);
    list.scrollLeft = Math.max(0, row.right - box.right + 10);
  }

  mapButton.addEventListener('click', () => layout(true));
  listButton.addEventListener('click', () => layout(false));
  modes.hidden = false;
  layout(true);
  const observer = new ResizeObserver(draw);
  observer.observe(roots);
  for (const item of items) observer.observe(item);

  filter.addEventListener('input', () => {
    const term = filter.value.trim().toLowerCase();
    for (const item of items) {
      const link = item.querySelector('.k-name');
      const text = [link.title, link.querySelector('strong').textContent, link.querySelector('.k-state').textContent, item.dataset.pr].join(' ');
      item.hidden = !text.toLowerCase().includes(term);
    }
    for (const item of roots.querySelectorAll('li:has(.k-item:not([hidden])) > .k-item')) {
      item.hidden = false;
    }
    list.querySelector('p').hidden = !!roots.querySelector('.k-item:not([hidden])');
    list.scrollTop = list.scrollLeft = 0;
    draw();
  });
})();
