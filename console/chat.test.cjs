const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const {test} = require('node:test');
const {runInNewContext} = require('node:vm');

function loadChat({desktop}) {
  const composer = new EventTarget();
  composer.form = {submissions: 0, requestSubmit() { this.submissions++; }};
  composer.setAttribute = (name, value) => { composer[name] = value; };
  const hint = {id: 'chat-shortcuts', hidden: true};
  const window = new EventTarget();
  window.matchMedia = () => ({matches: desktop});
  const document = new EventTarget();
  document.querySelector = selector => {
    if (selector === '#chat-message') return composer;
    if (selector === '#chat-shortcuts') return hint;
    return Object.assign(new EventTarget(), {querySelector: () => null});
  };
  runInNewContext(readFileSync(__dirname + '/assets/chat.js', 'utf8'), {
    document, window, location: {search: ''}, URLSearchParams, requestAnimationFrame() {}
  });

  function press(options = {}) {
    const event = new Event('keydown', {cancelable: true});
    Object.assign(event, {key: 'Enter'}, options);
    composer.dispatchEvent(event);
    return event.defaultPrevented;
  }

  return {composer, hint, press};
}

test('touch keyboards keep Return for new lines', () => {
  const {composer, hint, press} = loadChat({desktop: false});
  composer.value = 'First line';
  assert.equal(press(), false);
  assert.equal(composer.form.submissions, 0);
  assert.equal(hint.hidden, true);
  assert.equal(composer['aria-describedby'], undefined);
});

test('chat composer keyboard shortcuts', () => {
  const {composer, hint, press} = loadChat({desktop: true});
  assert.equal(hint.hidden, false);
  assert.equal(composer['aria-describedby'], hint.id);
  composer.value = 'First line';
  assert.equal(press({shiftKey: true}), false);
  assert.equal(press({key: 'a'}), false);
  assert.equal(press({isComposing: true}), false);
  assert.equal(press({keyCode: 229}), false);
  assert.equal(composer.form.submissions, 0);

  composer.value += '\nSecond line';
  assert.equal(press(), true);
  assert.equal(composer.form.submissions, 1);
  assert.equal(press({repeat: true}), true);
  composer.value = '  \n';
  assert.equal(press(), true);
  assert.equal(composer.form.submissions, 1);
});
